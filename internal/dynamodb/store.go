package dynamodb

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	defaultStreamRetention = 24 * time.Hour
	streamShardID          = "shardId-000000000000"
	maxStreamRecords       = 10000
	ttlSweepInterval       = 5 * time.Second
)

var ttlIdentity = &types.StreamUserIdentity{Type: "Service", PrincipalID: "dynamodb.amazonaws.com"}

type Service struct{ *Store }

func NewService(cfg *config.Config) *Service { return &Service{Store: NewStore(cfg)} }

type ServiceError struct {
	Code, Message       string
	HTTPStatus          int
	Item                map[string]any
	CancellationReasons []CancellationReason
}

type CancellationReason struct {
	Code    string         `json:"Code"`
	Message string         `json:"Message,omitempty"`
	Item    map[string]any `json:"Item,omitempty"`
}

func (e *ServiceError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *ServiceError) StatusCode() int {
	if e == nil || e.HTTPStatus == 0 {
		return 400
	}
	return e.HTTPStatus
}

func svcErr(status int, code, f string, a ...any) *ServiceError {
	return &ServiceError{Code: code, Message: fmt.Sprintf(f, a...), HTTPStatus: status}
}

func validationError(f string, a ...any) *ServiceError {
	return svcErr(400, "ValidationException", f, a...)
}
func notFoundError(f string, a ...any) *ServiceError {
	return svcErr(400, "ResourceNotFoundException", f, a...)
}
func conditionalCheckFailed(f string, a ...any) *ServiceError {
	return svcErr(400, "ConditionalCheckFailedException", f, a...)
}
func resourceInUseError(f string, a ...any) *ServiceError {
	return svcErr(400, "ResourceInUseException", f, a...)
}

func transactionCanceled(reasons []CancellationReason) *ServiceError {
	codes := make([]string, len(reasons))
	for i, r := range reasons {
		codes[i] = r.Code
	}
	err := svcErr(400, "TransactionCanceledException", "Transaction cancelled, please refer cancellation reasons for specific reasons [%s]", strings.Join(codes, ", "))
	err.CancellationReasons = reasons
	return err
}

type Store struct {
	mu      sync.RWMutex
	dirty   persist.Dirty
	flusher *persist.Flusher
	cfg     *config.Config
	tables  map[string]*tableState
	wakes   map[string]chan struct{}
	stopTTL func()
}

type tableState struct {
	Table               *types.DynamoDBTable                `json:"table"`
	Items               map[string]itemState                `json:"items"`
	Stream              *streamState                        `json:"stream,omitempty"`
	TTL                 *ttlState                           `json:"ttl,omitempty"`
	ContinuousBackups   *continuousBackupsState             `json:"continuousBackups,omitempty"`
	ContributorInsights map[string]*contributorInsightState `json:"contributorInsights,omitempty"`
	KinesisDestinations []*kinesisStreamingDestinationState `json:"kinesisDestinations,omitempty"`
}

type itemState struct {
	Item map[string]any `json:"item"`
}
type streamState struct {
	ARN        string                `json:"arn"`
	Label      string                `json:"label"`
	ViewType   string                `json:"viewType"`
	NextSeq    int64                 `json:"nextSeq"`
	Records    []*types.StreamRecord `json:"records"`
	LastPruned time.Time             `json:"lastPruned"`
}
type ttlState struct {
	AttributeName string `json:"attributeName,omitempty"`
	Status        string `json:"status"`
}
type continuousBackupsState struct {
	PointInTimeRecoveryEnabled bool    `json:"pointInTimeRecoveryEnabled"`
	LastUpdated                float64 `json:"lastUpdated,omitempty"`
}
type contributorInsightState struct {
	Status      string  `json:"status"`
	LastUpdated float64 `json:"lastUpdated,omitempty"`
}
type kinesisStreamingDestinationState struct {
	StreamArn         string `json:"streamArn"`
	DestinationStatus string `json:"destinationStatus"`
}
type tableSnapshot struct {
	Tables map[string]*tableState `json:"tables"`
}

func NewStore(cfg *config.Config) *Store {
	return &Store{cfg: cfg, tables: make(map[string]*tableState), wakes: make(map[string]chan struct{})}
}

func (s *Store) Init() error {
	s.stopTTL = s.startTTLSweeper(ttlSweepInterval)
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.DynamoDBDir(), 0o755); err != nil {
		return fmt.Errorf("create dynamodb dir: %w", err)
	}
	var snapshot tableSnapshot
	ok, err := persist.LoadJSON(s.cfg.DynamoDBStatePath(), &snapshot)
	if err != nil || !ok {
		if err != nil {
			return fmt.Errorf("load dynamodb state: %w", err)
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tables = make(map[string]*tableState, len(snapshot.Tables))
	now := time.Now().UTC()
	for name, state := range snapshot.Tables {
		if state == nil || state.Table == nil {
			continue
		}
		normalizeTableCompatibility(state.Table)
		prepareIndexes(state.Table)
		rekeyItems(state)
		s.tables[name] = state
		s.pruneStreamLocked(state, now)
	}
	return nil
}

func (s *Store) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
		return
	}
	s.flushToDisk()
}

func (s *Store) Close() {
	if s.stopTTL != nil {
		s.stopTTL()
	}
	s.flusher.Close()
}

func (s *Store) flushToDisk() {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	s.mu.RLock()
	data, err := json.Marshal(tableSnapshot{Tables: s.tables})
	s.mu.RUnlock()
	if err == nil {
		_ = persist.SaveJSONAtomic(s.cfg.DynamoDBStatePath(), json.RawMessage(data), false)
	}
}

func rekeyItems(state *tableState) {
	items := make(map[string]itemState, len(state.Items))
	for _, stored := range state.Items {
		item, err := canonicalizeItem(stored.Item)
		if err != nil {
			item = stored.Item
		}
		if key, err := buildKeyMap(item, state.Table.KeySchema); err == nil {
			if id, err := serializeKey(key, state.Table.KeySchema); err == nil {
				items[id] = itemState{Item: item}
			}
		}
	}
	state.Items, state.Table.ItemCount = items, int64(len(items))
}

func (s *Store) sweepExpired(now time.Time) int {
	nowVal, deleted := new(big.Rat).SetInt64(now.Unix()), 0
	s.mu.Lock()
	for _, state := range s.tables {
		if state.TTL == nil || state.TTL.Status != "ENABLED" || state.TTL.AttributeName == "" {
			continue
		}
		for keyID, stored := range state.Items {
			epoch, ok := asNumber(stored.Item[state.TTL.AttributeName])
			if !ok || epoch.Cmp(nowVal) > 0 {
				continue
			}
			if key, err := buildKeyMap(stored.Item, state.Table.KeySchema); err == nil {
				s.commitLocked(&pendingWrite{state: state, keyID: keyID, key: key, old: stored.Item}, now, ttlIdentity)
				deleted++
			}
		}
	}
	s.mu.Unlock()
	if deleted > 0 {
		s.dirty.Store(true)
	}
	return deleted
}

func (s *Store) startTTLSweeper(interval time.Duration) func() {
	if interval <= 0 {
		return func() {}
	}
	ticker := time.NewTicker(interval)
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.sweepExpired(time.Now())
			case <-done:
				return
			}
		}
	}()
	return sync.OnceFunc(func() { close(done); <-exited })
}

func (s *Store) readTable(name string, fn func(*tableState) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, state, err := s.getTableLocked(name)
	if err != nil {
		return err
	}
	return fn(state)
}

func readTableVal[T any](s *Store, name string, fn func(*tableState) T) (T, error) {
	var out T
	return out, s.readTable(name, func(state *tableState) error { out = fn(state); return nil })
}

func (s *Store) mutate(fn func() error) error {
	s.mu.Lock()
	err := fn()
	s.mu.Unlock()
	if err == nil {
		s.dirty.Store(true)
	}
	return err
}

func (s *Store) mutateTable(name, field string, fn func(*tableState) error) error {
	if strings.TrimSpace(name) == "" {
		return validationError("%s is required", field)
	}
	return s.mutate(func() error {
		_, state, err := s.getTableLocked(name)
		if err != nil {
			return err
		}
		return fn(state)
	})
}

func (s *Store) getTableLocked(name string) (string, *tableState, error) {
	key := normalizeTableIdentifier(name)
	state, ok := s.tables[key]
	if !ok {
		return "", nil, notFoundError("Requested resource not found: Table: %s not found", name)
	}
	return key, state, nil
}

func normalizeTableIdentifier(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "arn:aws:dynamodb:") {
		if _, rest, ok := strings.Cut(trimmed, "table/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			return name
		}
	}
	return trimmed
}

func paginate[T any](items []T, limit int, exclusiveStart string, key func(T) string) ([]T, string) {
	start := 0
	if exclusiveStart != "" {
		start = sort.Search(len(items), func(i int) bool { return key(items[i]) > exclusiveStart })
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	end := min(start+limit, len(items))
	if end < len(items) && end > 0 {
		return items[start:end], key(items[end-1])
	}
	return items[start:end], ""
}

func (s *Store) ListStreams(tableName string, limit int, exclusiveStartArn string) ([]map[string]any, string, error) {
	filter := normalizeTableIdentifier(tableName)
	s.mu.RLock()
	streams := make([]map[string]any, 0)
	for _, state := range s.tables {
		if state.Stream != nil && state.Table != nil && (filter == "" || state.Table.TableName == filter) {
			streams = append(streams, map[string]any{
				"StreamArn": state.Stream.ARN, "TableName": state.Table.TableName, "StreamLabel": state.Stream.Label,
			})
		}
	}
	s.mu.RUnlock()
	arnOf := func(m map[string]any) string { return fmt.Sprint(m["StreamArn"]) }
	slices.SortFunc(streams, func(a, b map[string]any) int { return strings.Compare(arnOf(a), arnOf(b)) })
	out, last := paginate(streams, limit, exclusiveStartArn, arnOf)
	return out, last, nil
}

func (s *Store) DescribeStream(streamArn string, limit int, exclusiveStartShardID string) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, err := s.findStreamLocked(streamArn)
	if err != nil {
		return nil, err
	}
	var shards []map[string]any
	if exclusiveStartShardID == "" {
		shards = []map[string]any{{"ShardId": streamShardID, "SequenceNumberRange": map[string]any{"StartingSequenceNumber": "1"}}}
	}
	return map[string]any{"StreamDescription": map[string]any{
		"StreamArn": state.Stream.ARN, "StreamStatus": "ENABLED", "StreamViewType": state.Stream.ViewType,
		"TableName": state.Table.TableName, "Shards": shards, "LastEvaluatedShardId": nil,
		"CreationRequestDateTime": state.Table.CreationDateTime, "KeySchema": slices.Clone(state.Table.KeySchema),
	}}, nil
}

func (s *Store) GetShardIterator(streamArn, shardID, iteratorType, sequenceNumber string) (string, error) {
	s.mu.RLock()
	state, err := s.findStreamLocked(streamArn)
	var latestSeq int64
	if err == nil {
		latestSeq = state.Stream.NextSeq
	}
	s.mu.RUnlock()
	if err != nil {
		return "", err
	}
	if shardID != streamShardID {
		return "", validationError("Requested shard does not exist")
	}
	var startSeq int64
	switch strings.ToUpper(strings.TrimSpace(iteratorType)) {
	case "TRIM_HORIZON":
		startSeq = 1
	case "LATEST":
		startSeq = latestSeq + 1
	case "AT_SEQUENCE_NUMBER":
		startSeq, err = strconv.ParseInt(sequenceNumber, 10, 64)
	case "AFTER_SEQUENCE_NUMBER":
		startSeq, err = strconv.ParseInt(sequenceNumber, 10, 64)
		startSeq++
	default:
		return "", validationError("Invalid ShardIteratorType: %s", iteratorType)
	}
	if err != nil {
		return "", validationError("Invalid SequenceNumber")
	}
	return encodeShardIterator(streamArn, startSeq), nil
}

func (s *Store) GetRecords(iterator string, limit int) ([]*types.StreamRecord, string, error) {
	streamArn, startSeq, err := decodeShardIterator(iterator)
	if err != nil {
		return nil, "", validationError("Invalid ShardIterator")
	}
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	records, _, err := s.streamWindow(streamArn, startSeq, limit, false)
	if err != nil {
		return nil, "", err
	}
	if records == nil {
		records = []*types.StreamRecord{}
	}
	nextSeq := startSeq
	if len(records) > 0 {
		nextSeq = streamRecordSeq(records[len(records)-1]) + 1
	}
	return records, encodeShardIterator(streamArn, nextSeq), nil
}

func (s *Store) StreamBatch(streamArn, lastSequence string, limit int) ([]*types.StreamRecord, string, error) {
	return s.StreamBatchUntil(streamArn, lastSequence, limit, 0, nil)
}

// LatestStreamSequence returns the most recent sequence number written to streamArn
// (or "" when no records have been appended yet). Used by consumers starting at LATEST.
func (s *Store) LatestStreamSequence(streamArn string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, err := s.findStreamLocked(streamArn)
	if err != nil {
		return "", err
	}
	if state.Stream.NextSeq == 0 {
		return "", nil
	}
	return strconv.FormatInt(state.Stream.NextSeq, 10), nil
}

func (s *Store) StreamBatchUntil(streamArn, lastSequence string, limit, waitTimeSec int, cancel <-chan struct{}) ([]*types.StreamRecord, string, error) {
	startSeq := int64(1)
	if strings.TrimSpace(lastSequence) != "" {
		parsed, err := strconv.ParseInt(lastSequence, 10, 64)
		if err != nil {
			return nil, "", validationError("Invalid checkpoint sequence")
		}
		startSeq = parsed + 1
	}
	if limit <= 0 {
		limit = 100
	}
	if waitTimeSec <= 0 {
		records, _, err := s.streamWindow(streamArn, startSeq, limit, false)
		return records, lastStreamSeq(records), err
	}
	dur := time.Duration(waitTimeSec) * time.Second
	deadline, timer := time.Now().Add(dur), time.NewTimer(dur)
	defer timer.Stop()
	for {
		records, wake, err := s.streamWindow(streamArn, startSeq, limit, true)
		if err != nil || len(records) > 0 {
			return records, lastStreamSeq(records), err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return []*types.StreamRecord{}, "", nil
		}
		timer.Reset(remaining)
		select {
		case <-wake:
		case <-timer.C:
			return []*types.StreamRecord{}, "", nil
		case <-cancel:
			return []*types.StreamRecord{}, "", nil
		}
	}
}

func lastStreamSeq(records []*types.StreamRecord) string {
	if len(records) == 0 {
		return ""
	}
	return records[len(records)-1].Dynamodb.SequenceNumber
}

func (s *Store) signalStreamLocked(streamArn string) {
	if wake, ok := s.wakes[streamArn]; ok {
		delete(s.wakes, streamArn)
		close(wake)
	}
}

func (s *Store) streamWindow(streamArn string, startSeq int64, limit int, waitForWrite bool) ([]*types.StreamRecord, <-chan struct{}, error) {
	s.mu.Lock()
	state, err := s.findStreamLocked(streamArn)
	if err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	s.pruneStreamLocked(state, time.Now().UTC())
	records := state.Stream.Records
	start := sort.Search(len(records), func(i int) bool { return streamRecordSeq(records[i]) >= startSeq })
	if start >= len(records) {
		var wake <-chan struct{}
		if waitForWrite {
			if s.wakes == nil {
				s.wakes = make(map[string]chan struct{})
			}
			ch, ok := s.wakes[streamArn]
			if !ok {
				ch = make(chan struct{})
				s.wakes[streamArn] = ch
			}
			wake = ch
		}
		s.mu.Unlock()
		return nil, wake, nil
	}
	window := slices.Clone(records[start:min(start+limit, len(records))])
	s.mu.Unlock()
	out := make([]*types.StreamRecord, len(window))
	for i, r := range window {
		out[i] = cloneJSON(r)
	}
	return out, nil, nil
}

func (s *Store) findStreamLocked(streamArn string) (*tableState, error) {
	for _, state := range s.tables {
		if state.Stream != nil && state.Stream.ARN == streamArn {
			return state, nil
		}
	}
	return nil, notFoundError("Requested resource not found")
}

func (s *Store) appendStreamRecordLocked(state *tableState, eventName string, key, oldImage, newImage map[string]any, now time.Time, identity *types.StreamUserIdentity) {
	if state == nil || state.Stream == nil {
		return
	}
	state.Stream.NextSeq++
	seq := strconv.FormatInt(state.Stream.NextSeq, 10)
	d := types.StreamRecordData{
		ApproximateCreationDateTime: float64(now.Unix()), Keys: cloneItem(key),
		SequenceNumber: seq, StreamViewType: state.Stream.ViewType,
	}
	if state.Stream.ViewType == "NEW_IMAGE" || state.Stream.ViewType == "NEW_AND_OLD_IMAGES" {
		d.NewImage = cloneItem(newImage)
	}
	if state.Stream.ViewType == "OLD_IMAGE" || state.Stream.ViewType == "NEW_AND_OLD_IMAGES" {
		d.OldImage = cloneItem(oldImage)
	}
	d.SizeBytes = int64(itemSize(d.Keys) + itemSize(d.NewImage) + itemSize(d.OldImage))
	state.Stream.Records = append(state.Stream.Records, &types.StreamRecord{
		EventID: seq, EventName: eventName, EventVersion: "1.1", EventSource: "aws:dynamodb",
		AwsRegion: s.cfg.Region, EventSourceARN: state.Stream.ARN, Dynamodb: d, UserIdentity: identity,
	})
	if overflow := len(state.Stream.Records) - maxStreamRecords; overflow > 0 {
		clear(state.Stream.Records[:overflow])
		state.Stream.Records = state.Stream.Records[overflow:]
	}
	s.signalStreamLocked(state.Stream.ARN)
}

func (s *Store) pruneStreamLocked(state *tableState, now time.Time) {
	if state == nil || state.Stream == nil || (!state.Stream.LastPruned.IsZero() && now.Sub(state.Stream.LastPruned) < time.Minute) {
		return
	}
	keep := state.Stream.Records[:0]
	for _, r := range state.Stream.Records {
		if r != nil && now.Sub(time.Unix(int64(r.Dynamodb.ApproximateCreationDateTime), 0)) <= defaultStreamRetention {
			keep = append(keep, r)
		}
	}
	clear(state.Stream.Records[len(keep):])
	if overflow := len(keep) - maxStreamRecords; overflow > 0 {
		clear(keep[:overflow])
		keep = keep[overflow:]
	}
	state.Stream.Records, state.Stream.LastPruned = keep, now
}

func applyTableStreamUpdateLocked(cfg *config.Config, state *tableState, spec *types.DynamoDBStreamSpecification, now time.Time) {
	if state == nil || state.Table == nil || spec == nil {
		return
	}
	viewType := spec.StreamViewType
	if spec.StreamEnabled && viewType == "" {
		viewType = "NEW_AND_OLD_IMAGES"
	}
	state.Table.StreamSpecification = &types.DynamoDBStreamSpecification{StreamEnabled: spec.StreamEnabled, StreamViewType: viewType}
	if !spec.StreamEnabled {
		state.Table.LatestStreamArn, state.Table.LatestStreamLabel, state.Stream = "", "", nil
		return
	}
	if state.Stream != nil && state.Stream.ViewType == viewType {
		return
	}
	label := now.Format("2006-01-02T15:04:05.000")
	arn := streamARN(cfg, state.Table.TableName, label)
	state.Table.LatestStreamLabel, state.Table.LatestStreamArn = label, arn
	state.Stream = &streamState{ARN: arn, Label: label, ViewType: viewType, Records: []*types.StreamRecord{}}
}

func streamRecordSeq(r *types.StreamRecord) int64 {
	if r == nil {
		return 0
	}
	seq, _ := strconv.ParseInt(r.Dynamodb.SequenceNumber, 10, 64)
	return seq
}

type shardIter struct {
	StreamARN string `json:"streamArn"`
	StartSeq  int64  `json:"startSeq"`
}

func encodeShardIterator(streamArn string, startSeq int64) string {
	b, _ := json.Marshal(shardIter{StreamARN: streamArn, StartSeq: startSeq})
	return base64.StdEncoding.EncodeToString(b)
}

func decodeShardIterator(tok string) (string, int64, error) {
	data, err := base64.StdEncoding.DecodeString(tok)
	if err != nil {
		return "", 0, err
	}
	var p shardIter
	if err := json.Unmarshal(data, &p); err != nil {
		return "", 0, err
	}
	if p.StreamARN == "" {
		return "", 0, fmt.Errorf("missing stream ARN")
	}
	return p.StreamARN, max(p.StartSeq, 1), nil
}

func tableARN(cfg *config.Config, name string) string {
	return fmt.Sprintf("arn:aws:dynamodb:%s:%s:table/%s", cfg.Region, cfg.AccountID, name)
}
func streamARN(cfg *config.Config, name, label string) string {
	return tableARN(cfg, name) + "/stream/" + label
}
func nowEpoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000.0 }
