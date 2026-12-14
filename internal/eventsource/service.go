package eventsource

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	lambdasvc "github.com/aircwo-systems/tarn/internal/lambda"
	"github.com/aircwo-systems/tarn/internal/persist"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

type Store struct {
	mu       sync.RWMutex
	dirty    persist.Dirty
	flusher  *persist.Flusher
	cfg      *config.Config
	mappings map[string]*types.EventSourceMapping
}

func NewStore(cfg *config.Config) *Store {
	return &Store{cfg: cfg, mappings: map[string]*types.EventSourceMapping{}}
}

func cloneMapping(m *types.EventSourceMapping) *types.EventSourceMapping {
	cp := *m
	cp.Tags, cp.FunctionResponseTypes = maps.Clone(m.Tags), slices.Clone(m.FunctionResponseTypes)
	return &cp
}
func (s *Store) statePath() string { return filepath.Join(s.cfg.EventSourceDir(), "state.json") }
func (s *Store) Close()            { s.flusher.Close() }
func (s *Store) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
		return
	}
	s.flushToDisk()
}
func (s *Store) flushToDisk() {
	if s.cfg.PersistenceEnabled {
		_ = persist.SaveJSONAtomic(s.statePath(), s.List(), false)
	}
}

func (s *Store) Init() error {
	if !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.EventSourceDir(), 0o755); err != nil {
		return fmt.Errorf("create eventsource dir: %w", err)
	}
	var raw json.RawMessage
	ok, err := persist.LoadJSON(s.statePath(), &raw)
	if err != nil {
		return fmt.Errorf("read eventsource state: %w", err)
	}
	if !ok {
		return nil
	}
	var mappings []*types.EventSourceMapping
	if err := json.Unmarshal(raw, &mappings); err != nil {
		var legacy map[string]*types.EventSourceMapping
		if err2 := json.Unmarshal(raw, &legacy); err2 != nil {
			return fmt.Errorf("unmarshal eventsource state: %w", err2)
		}
		for _, m := range legacy {
			mappings = append(mappings, m)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range mappings {
		s.mappings[m.UUID] = m
	}
	log.Printf("[eventsource] loaded %d event source mapping(s) from disk", len(s.mappings))
	return nil
}

func (s *Store) Save(mapping *types.EventSourceMapping) error {
	cp := cloneMapping(mapping)
	s.mu.Lock()
	if cur := s.mappings[mapping.UUID]; cur != nil {
		cp.Tags = maps.Clone(cur.Tags)
	}
	s.mappings[mapping.UUID] = cp
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func (s *Store) Get(id string) (*types.EventSourceMapping, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.mappings[id]; ok {
		return cloneMapping(m), nil
	}
	return nil, fmt.Errorf("event source mapping %s not found", id)
}

func (s *Store) List() []*types.EventSourceMapping {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*types.EventSourceMapping, 0, len(s.mappings))
	for _, m := range s.mappings {
		out = append(out, cloneMapping(m))
	}
	return out
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	if _, ok := s.mappings[id]; !ok {
		s.mu.Unlock()
		return fmt.Errorf("event source mapping %s not found", id)
	}
	delete(s.mappings, id)
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func (s *Store) UpdateTags(id string, tags map[string]string, remove []string) error {
	s.mu.Lock()
	m := s.mappings[id]
	if m == nil {
		s.mu.Unlock()
		return fmt.Errorf("event source mapping %s not found", id)
	}
	if m.Tags == nil {
		m.Tags = map[string]string{}
	}
	maps.Copy(m.Tags, tags)
	for _, k := range remove {
		delete(m.Tags, k)
	}
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

type Service struct {
	cfg        *config.Config
	store      *Store
	lambda     LambdaInterface
	sqs        SQSInterface
	streams    StreamInterface
	traceStore *tracesvc.Store
	collector  *tracesvc.Collector
	mu         sync.Mutex
	pollers    map[string]*poller
	done       chan struct{}
}

type MappingOptions struct {
	FunctionResponseTypes []string
	Tags                  map[string]string
}

var ErrInvalidBatchingConfig = errors.New("invalid SQS batching configuration")

const defaultEventSourceBatchSize = 10

func NewService(cfg *config.Config, store *Store, lambdaSvc LambdaInterface, sqsSvc SQSInterface, streamsSvc StreamInterface) *Service {
	return &Service{
		cfg: cfg, store: store, lambda: lambdaSvc, sqs: sqsSvc, streams: streamsSvc,
		pollers: map[string]*poller{}, done: make(chan struct{}),
	}
}
func (s *Service) newPoller(m *types.EventSourceMapping) *poller {
	p := newPoller(m, s.sqs, s.streams, s.lambda, s.store, s.traceStore, s.collector)
	if s.cfg != nil {
		p.lambdaMaxConcurrency = s.cfg.LambdaMaxConcurrency
	}
	return p
}
func (s *Service) SetTraceStore(ts *tracesvc.Store)   { s.traceStore = ts }
func (s *Service) SetCollector(c *tracesvc.Collector) { s.collector = c }
func (s *Service) Close()                             { s.store.Close() }
func (s *Service) mappingARN(id string) string {
	return fmt.Sprintf("arn:aws:lambda:%s:%s:event-source-mapping:%s", s.cfg.Region, s.cfg.AccountID, id)
}

func (s *Service) Init() error {
	if err := s.store.Init(); err != nil {
		return err
	}
	all := s.store.List()
	if len(all) <= 1 {
		return nil
	}
	byKey := map[string]*types.EventSourceMapping{}
	var dups []*types.EventSourceMapping
	for _, m := range all {
		key := m.EventSourceArn + "|" + normalizeLambdaFunctionName(m.FunctionName)
		if cur, ok := byKey[key]; !ok {
			byKey[key] = m
		} else if m.LastModified.After(cur.LastModified) {
			dups, byKey[key] = append(dups, cur), m
		} else {
			dups = append(dups, m)
		}
	}
	for _, dup := range dups {
		if err := s.store.Delete(dup.UUID); err != nil {
			return fmt.Errorf("delete duplicate mapping %s: %w", dup.UUID, err)
		}
	}
	for _, m := range byKey {
		if norm := normalizeLambdaFunctionName(m.FunctionName); m.FunctionName != norm {
			m.FunctionName, m.LastModified = norm, time.Now().UTC()
			if err := s.store.Save(m); err != nil {
				return fmt.Errorf("normalize mapping %s function name: %w", m.UUID, err)
			}
		}
	}
	if len(dups) > 0 {
		log.Printf("[eventsource] removed %d duplicate event source mapping(s)", len(dups))
	}
	return nil
}

func (s *Service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.store.List() {
		if !m.Enabled && m.State == "Disabled" && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(m.LastProcessingResult)), "ERROR:") {
			m.Enabled, m.State = true, "Enabled"
			_ = s.store.Save(m)
		}
		if m.Enabled && m.State == "Enabled" {
			p := s.newPoller(m)
			p.start()
			s.pollers[m.UUID] = p
		}
	}
	log.Printf("[eventsource] service started with %d active pollers", len(s.pollers))
}

func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pollers {
		p.stop()
		delete(s.pollers, id)
	}
	close(s.done)
}

func parseMappingOptions(options []MappingOptions) (MappingOptions, error) {
	var opts MappingOptions
	if len(options) > 0 {
		opts = options[0]
	}
	if len(opts.FunctionResponseTypes) > 1 || (len(opts.FunctionResponseTypes) == 1 && opts.FunctionResponseTypes[0] != "ReportBatchItemFailures") {
		return opts, fmt.Errorf("FunctionResponseTypes must contain only ReportBatchItemFailures")
	}
	return opts, nil
}

func mappingState(enabled bool) string {
	if enabled {
		return "Enabled"
	}
	return "Disabled"
}

func mappingBatchSize(sourceType, sourceName string, batchSize, window int) (int, error) {
	if batchSize <= 0 {
		batchSize = defaultEventSourceBatchSize
	}
	if sourceType != "sqs" {
		return min(batchSize, defaultEventSourceBatchSize), nil
	}
	limit := 10_000
	if strings.HasSuffix(sourceName, ".fifo") {
		limit = sqsReceiveLimit
	}
	switch {
	case batchSize > limit:
		return 0, fmt.Errorf("%w: BatchSize must be at most %d for this queue", ErrInvalidBatchingConfig, limit)
	case window > 300:
		return 0, fmt.Errorf("%w: MaximumBatchingWindowInSeconds must be at most 300", ErrInvalidBatchingConfig)
	case batchSize > sqsReceiveLimit && window < 1:
		return 0, fmt.Errorf("%w: MaximumBatchingWindowInSeconds must be at least 1 when BatchSize exceeds %d", ErrInvalidBatchingConfig, sqsReceiveLimit)
	}
	return batchSize, nil
}

func (s *Service) CreateMapping(eventSourceArn, functionArn, functionName string, batchSize, maxBatchingWindow int, enabled bool, filterCriteria *types.FilterCriteria, scalingConfig *types.ScalingConfig, options ...MappingOptions) (*types.EventSourceMapping, error) {
	opts, err := parseMappingOptions(options)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(functionArn, "arn:") {
		functionArn = fmt.Sprintf("arn:aws:lambda:%s:%s:function:%s", s.cfg.Region, s.cfg.AccountID, functionArn)
	}
	sourceType, sourceName, err := parseSourceFromArn(eventSourceArn)
	if err != nil {
		return nil, err
	}
	maxBatchingWindow = max(maxBatchingWindow, 0)
	if batchSize, err = mappingBatchSize(sourceType, sourceName, batchSize, maxBatchingWindow); err != nil {
		return nil, err
	}
	normFn := normalizeLambdaFunctionName(functionName)
	var m types.EventSourceMapping
	for _, existing := range s.store.List() {
		if existing.EventSourceArn == eventSourceArn && normalizeLambdaFunctionName(existing.FunctionName) == normFn {
			s.stopPoller(existing.UUID)
			m = *existing
			break
		}
	}
	if m.UUID == "" {
		m.UUID, m.Tags = uuid.NewString(), maps.Clone(opts.Tags)
	} else if opts.Tags != nil {
		m.Tags = maps.Clone(opts.Tags)
	}
	m.EventSourceMappingArn, m.EventSourceArn = s.mappingARN(m.UUID), eventSourceArn
	m.FunctionArn, m.FunctionName = functionArn, normFn
	m.SourceType, m.SourceName, m.QueueName = sourceType, sourceName, sourceName
	m.BatchSize, m.MaximumBatchingWindowInSeconds = batchSize, maxBatchingWindow
	m.Enabled, m.State, m.LastModified = enabled, mappingState(enabled), time.Now().UTC()
	m.FilterCriteria, m.ScalingConfig = filterCriteria, scalingConfig
	m.FunctionResponseTypes = slices.Clone(opts.FunctionResponseTypes)
	if err := s.store.Save(&m); err != nil {
		return nil, err
	}
	s.reconcilePoller(&m)
	return &m, nil
}

func (s *Service) GetMapping(id string) (*types.EventSourceMapping, error) {
	m, err := s.store.Get(id)
	if err == nil && m.EventSourceMappingArn == "" {
		m.EventSourceMappingArn = s.mappingARN(m.UUID)
	}
	return m, err
}

func (s *Service) ListMappings(eventSourceArn, functionName string) []*types.EventSourceMapping {
	all := s.store.List()
	if eventSourceArn == "" && functionName == "" {
		return all
	}
	var out []*types.EventSourceMapping
	for _, m := range all {
		if (eventSourceArn == "" || m.EventSourceArn == eventSourceArn) && (functionName == "" || m.FunctionName == functionName) {
			out = append(out, m)
		}
	}
	return out
}

func (s *Service) UpdateMapping(id string, batchSize, maxBatchingWindow *int, enabled *bool, functionName *string, filterCriteria *types.FilterCriteria, scalingConfig *types.ScalingConfig, options ...MappingOptions) (*types.EventSourceMapping, error) {
	opts, err := parseMappingOptions(options)
	if err != nil {
		return nil, err
	}
	m, err := s.store.Get(id)
	if err != nil {
		return nil, err
	}
	if opts.FunctionResponseTypes != nil {
		m.FunctionResponseTypes = slices.Clone(opts.FunctionResponseTypes)
	}
	m.EventSourceMappingArn = s.mappingARN(id)
	if batchSize != nil {
		m.BatchSize = *batchSize
	}
	if maxBatchingWindow != nil {
		m.MaximumBatchingWindowInSeconds = max(*maxBatchingWindow, 0)
	}
	if batchSize != nil || maxBatchingWindow != nil {
		if m.BatchSize, err = mappingBatchSize(normalizeSourceType(m), m.QueueName, m.BatchSize, m.MaximumBatchingWindowInSeconds); err != nil {
			return nil, err
		}
	}
	if functionName != nil {
		m.FunctionName = normalizeLambdaFunctionName(*functionName)
		if strings.HasPrefix(*functionName, "arn:") {
			m.FunctionArn = *functionName
		}
	}
	if enabled != nil {
		m.Enabled, m.State = *enabled, mappingState(*enabled)
	}
	m.FilterCriteria = cmp.Or(filterCriteria, m.FilterCriteria)
	m.ScalingConfig = cmp.Or(scalingConfig, m.ScalingConfig)
	m.LastModified = time.Now().UTC()
	if err := s.store.Save(m); err != nil {
		return nil, err
	}
	s.reconcilePoller(m)
	return m, nil
}

func (s *Service) DeleteMapping(id string) error {
	s.stopPoller(id)
	return s.store.Delete(id)
}
func (s *Service) stopPoller(id string) {
	s.mu.Lock()
	if p, ok := s.pollers[id]; ok {
		p.stop()
		delete(s.pollers, id)
	}
	s.mu.Unlock()
}
func (s *Service) reconcilePoller(m *types.EventSourceMapping) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pollers[m.UUID]; ok {
		p.stop()
		delete(s.pollers, m.UUID)
	}
	ready := s.sqs != nil
	if normalizeSourceType(m) == "dynamodb-stream" {
		ready = s.streams != nil
	}
	if m.Enabled && s.lambda != nil && ready {
		p := s.newPoller(m)
		p.start()
		s.pollers[m.UUID] = p
	}
}

func parseSourceFromArn(arn string) (string, string, error) {
	parts := strings.Split(arn, ":")
	switch {
	case strings.HasPrefix(arn, "arn:aws:sqs:") && len(parts) >= 6 && parts[5] != "":
		return "sqs", parts[5], nil
	case strings.HasPrefix(arn, "arn:aws:sqs:"):
		return "", "", fmt.Errorf("invalid SQS ARN: %s", arn)
	case strings.HasPrefix(arn, "arn:aws:dynamodb:") && strings.Contains(arn, "/stream/"):
		if len(parts) >= 6 && parts[5] != "" {
			if res := strings.Split(parts[5], "/"); len(res) >= 2 && res[0] == "table" {
				return "dynamodb-stream", res[1], nil
			}
		}
		return "", "", fmt.Errorf("invalid DynamoDB stream ARN: %s", arn)
	default:
		return "", "", fmt.Errorf("unsupported event source ARN: %s", arn)
	}
}

func normalizeSourceType(m *types.EventSourceMapping) string {
	if m == nil {
		return "sqs"
	}
	if st := strings.TrimSpace(m.SourceType); st != "" {
		return st
	}
	if strings.HasPrefix(m.EventSourceArn, "arn:aws:dynamodb:") {
		return "dynamodb-stream"
	}
	return "sqs"
}

func normalizeLambdaFunctionName(reference string) string {
	name, qualifier, err := lambdasvc.ParseFunctionReference(reference, "")
	if err != nil {
		return strings.TrimSpace(reference)
	}
	if qualifier != "" {
		return name + ":" + qualifier
	}
	return name
}

func (s *Service) UpdateTags(arn string, tags map[string]string, remove []string) error {
	prefix := s.mappingARN("")
	if !strings.HasPrefix(arn, prefix) {
		return fmt.Errorf("invalid event source mapping ARN")
	}
	return s.store.UpdateTags(strings.TrimPrefix(arn, prefix), tags, remove)
}
