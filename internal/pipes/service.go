package pipes

import (
	"context"
	"fmt"
	"log"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/eventbridge"
	logssvc "github.com/aircwo-systems/tarn/internal/logs"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	defaultBatchSize          = 1
	maxBatchSize              = 10000
	maxBatchingWindowSec      = 300
	maxFilterCount            = 5
	defaultListLimit          = 100
	maxPutEventsBatch         = 10
	defaultMaxRetryAttempts   = -1
	defaultMaxRecordAgeSec    = -1
	defaultParallelization    = 1
	minRecordAgeSec           = 60
	maxRecordAgeSec           = 604800
	maxRetryAttemptsLimit     = 10000
	maxParallelizationFactor  = 10
	defaultDDBEventDetailType = "Event from aws:dynamodb"
)

var validPipeName = regexp.MustCompile(`^[.\-_A-Za-z0-9]{1,64}$`)

// StreamInterface reads records from a DynamoDB Stream.
type StreamInterface interface {
	StreamBatch(streamArn, lastSequence string, limit int) ([]*types.StreamRecord, string, error)
}

type waitingStreamReader interface {
	StreamBatchUntil(streamArn, lastSequence string, limit, waitTimeSec int, cancel <-chan struct{}) ([]*types.StreamRecord, string, error)
}

type latestStreamSequenceReader interface {
	LatestStreamSequence(streamArn string) (string, error)
}

// EventBusPutter delivers events to an EventBridge Event Bus.
type EventBusPutter interface {
	PutEvents(entries []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error)
}

// LambdaInvoker synchronously invokes a Lambda function for optional pipe enrichment.
type LambdaInvoker interface {
	Invoke(ctx context.Context, input *types.InvokeInput) (*types.InvokeOutput, error)
}

// SQSSender sends failed records to an optional SQS dead-letter queue.
type SQSSender interface {
	SendMessage(queueName, body string, delaySec int, attrs map[string]*types.MessageAttribute, groupId, dedupId string) (*types.SQSMessage, error)
}

// ServiceError carries an AWS REST-JSON error code and HTTP status.
type ServiceError struct {
	Code       string
	Message    string
	HTTPStatus int
}

func (e *ServiceError) Error() string { return e.Message }

func svcErr(code string, status int, format string, args ...any) *ServiceError {
	return &ServiceError{Code: code, Message: fmt.Sprintf(format, args...), HTTPStatus: status}
}
func validationError(format string, args ...any) *ServiceError {
	return svcErr("ValidationException", 400, format, args...)
}
func notFoundError(format string, args ...any) *ServiceError {
	return svcErr("NotFoundException", 404, format, args...)
}
func conflictError(format string, args ...any) *ServiceError {
	return svcErr("ConflictException", 409, format, args...)
}

// CreatePipeInput mirrors the AWS CreatePipe REST-JSON request body.
type CreatePipeInput struct {
	Name                 string                          `json:"-"`
	Description          string                          `json:"Description,omitempty"`
	DesiredState         string                          `json:"DesiredState,omitempty"`
	Source               string                          `json:"Source"`
	SourceParameters     *types.PipeSourceParameters     `json:"SourceParameters,omitempty"`
	Enrichment           string                          `json:"Enrichment,omitempty"`
	EnrichmentParameters *types.PipeEnrichmentParameters `json:"EnrichmentParameters,omitempty"`
	Target               string                          `json:"Target"`
	TargetParameters     *types.PipeTargetParameters     `json:"TargetParameters,omitempty"`
	RoleArn              string                          `json:"RoleArn"`
	KmsKeyIdentifier     string                          `json:"KmsKeyIdentifier,omitempty"`
	LogConfiguration     *types.PipeLogConfiguration     `json:"LogConfiguration,omitempty"`
	Tags                 map[string]string               `json:"Tags,omitempty"`
}

// UpdatePipeInput mirrors the AWS UpdatePipe REST-JSON request body.
type UpdatePipeInput struct {
	Name                 string                          `json:"-"`
	Description          *string                         `json:"Description,omitempty"`
	DesiredState         string                          `json:"DesiredState,omitempty"`
	SourceParameters     *types.PipeSourceParameters     `json:"SourceParameters,omitempty"`
	Enrichment           *string                         `json:"Enrichment,omitempty"`
	EnrichmentParameters *types.PipeEnrichmentParameters `json:"EnrichmentParameters,omitempty"`
	Target               string                          `json:"Target,omitempty"`
	TargetParameters     *types.PipeTargetParameters     `json:"TargetParameters,omitempty"`
	RoleArn              string                          `json:"RoleArn,omitempty"`
	KmsKeyIdentifier     *string                         `json:"KmsKeyIdentifier,omitempty"`
	LogConfiguration     *types.PipeLogConfiguration     `json:"LogConfiguration,omitempty"`
}

// ListPipesFilter holds optional AWS ListPipes query filters.
type ListPipesFilter struct {
	NamePrefix   string
	DesiredState string
	CurrentState string
	SourcePrefix string
	TargetPrefix string
	Limit        int
	NextToken    string
}

// Service manages EventBridge Pipes lifecycle, polling, and delivery.
type Service struct {
	cfg        *config.Config
	store      *Store
	streams    StreamInterface
	eventBus   EventBusPutter
	lambda     LambdaInvoker
	sqs        SQSSender
	logsSvc    *logssvc.Service
	traceStore *tracesvc.Store
	collector  *tracesvc.Collector

	mu      sync.Mutex
	pollers map[string]*poller
	started bool
}

func NewService(cfg *config.Config, store *Store, streams StreamInterface, eventBus EventBusPutter, lambdaSvc LambdaInvoker) *Service {
	if store == nil {
		store = NewStore(cfg)
	}
	return &Service{
		cfg:      cfg,
		store:    store,
		streams:  streams,
		eventBus: eventBus,
		lambda:   lambdaSvc,
		pollers:  map[string]*poller{},
	}
}

func (s *Service) SetSQSSender(sender SQSSender)      { s.sqs = sender }
func (s *Service) SetLogsService(l *logssvc.Service)  { s.logsSvc = l }
func (s *Service) SetTraceStore(ts *tracesvc.Store)   { s.traceStore = ts }
func (s *Service) SetCollector(c *tracesvc.Collector) { s.collector = c }
func (s *Service) Init() error                        { return s.store.Init() }
func (s *Service) Close()                             { s.store.Close() }
func (s *Service) AllPipes() []*types.Pipe            { return s.store.List() }

func (s *Service) pipeARN(name string) string {
	return fmt.Sprintf("arn:aws:pipes:%s:%s:pipe/%s", s.cfg.Region, s.cfg.AccountID, name)
}

// Start launches pollers for all persisted pipes whose DesiredState is RUNNING.
func (s *Service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = true
	for _, p := range s.store.List() {
		if p.DesiredState == types.PipeStateRunning {
			if p.CurrentState != types.PipeStateRunning {
				p.CurrentState = types.PipeStateRunning
				_ = s.store.Save(p)
			}
			s.startPollerLocked(p)
		}
	}
	log.Printf("[pipes] service started with %d active pipe(s)", len(s.pollers))
}

// Stop halts all active pipe pollers cleanly.
func (s *Service) Stop() {
	s.mu.Lock()
	s.started = false
	active := make([]*poller, 0, len(s.pollers))
	for name, pl := range s.pollers {
		active = append(active, pl)
		delete(s.pollers, name)
	}
	s.mu.Unlock()

	for _, pl := range active {
		pl.stop()
	}
}

func (s *Service) startPollerLocked(p *types.Pipe) {
	if existing, ok := s.pollers[p.Name]; ok {
		existing.stop()
		delete(s.pollers, p.Name)
	}
	pl := newPoller(p, s)
	s.pollers[p.Name] = pl
	pl.start()
}

func (s *Service) stopPollerLocked(name string) {
	if pl, ok := s.pollers[name]; ok {
		delete(s.pollers, name)
		pl.stop()
	}
}

func (s *Service) CreatePipe(in CreatePipeInput) (*types.Pipe, error) {
	if err := validatePipeName(in.Name); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.RoleArn) == "" {
		return nil, validationError("RoleArn is required")
	}
	if err := validateSource(in.Source, in.SourceParameters, true); err != nil {
		return nil, err
	}
	if err := validateEnrichment(in.Enrichment); err != nil {
		return nil, err
	}
	if err := validateTarget(in.Target); err != nil {
		return nil, err
	}
	desired, err := normalizeDesiredState(in.DesiredState, types.PipeStateRunning)
	if err != nil {
		return nil, err
	}
	if err := validateLogConfig(in.LogConfiguration); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.store.Get(in.Name); err == nil {
		return nil, conflictError("Pipe %s already exists.", in.Name)
	}

	srcParams := normalizeSourceParams(in.SourceParameters)
	lastSeq := ""
	if srcParams.DynamoDBStreamParameters.StartingPosition == "LATEST" && s.streams != nil {
		if tail, ok := s.streams.(latestStreamSequenceReader); ok {
			if seq, err := tail.LatestStreamSequence(in.Source); err == nil {
				lastSeq = seq
			}
		}
	}

	now := time.Now().UTC()
	var clonedTags map[string]string
	if len(in.Tags) > 0 {
		clonedTags = maps.Clone(in.Tags)
	}
	pipe := &types.Pipe{
		Name:                 in.Name,
		Arn:                  s.pipeARN(in.Name),
		Description:          in.Description,
		DesiredState:         desired,
		CurrentState:         desired,
		StateReason:          "USER_INITIATED",
		Source:               in.Source,
		SourceParameters:     srcParams,
		Enrichment:           strings.TrimSpace(in.Enrichment),
		EnrichmentParameters: in.EnrichmentParameters,
		Target:               in.Target,
		TargetParameters:     in.TargetParameters,
		RoleArn:              in.RoleArn,
		KmsKeyIdentifier:     in.KmsKeyIdentifier,
		LogConfiguration:     in.LogConfiguration,
		Tags:                 clonedTags,
		CreationTime:         now,
		LastModifiedTime:     now,
		LastStreamSequence:   lastSeq,
	}
	if err := s.store.Save(pipe); err != nil {
		return nil, svcErr("InternalException", 500, "save pipe: %v", err)
	}
	if desired == types.PipeStateRunning && s.started {
		s.startPollerLocked(pipe)
	}
	return clonePipe(pipe), nil
}

func (s *Service) DescribePipe(name string) (*types.Pipe, error) {
	if err := validatePipeName(name); err != nil {
		return nil, err
	}
	return s.store.Get(name)
}

func (s *Service) UpdatePipe(in UpdatePipeInput) (*types.Pipe, error) {
	if err := validatePipeName(in.Name); err != nil {
		return nil, err
	}
	if in.Target != "" {
		if err := validateTarget(in.Target); err != nil {
			return nil, err
		}
	}
	if in.Enrichment != nil {
		if err := validateEnrichment(*in.Enrichment); err != nil {
			return nil, err
		}
	}
	if in.SourceParameters != nil {
		if err := validateSourceParams(in.SourceParameters, false); err != nil {
			return nil, err
		}
	}
	if err := validateLogConfig(in.LogConfiguration); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	pipe, err := s.store.Get(in.Name)
	if err != nil {
		return nil, err
	}

	if in.Description != nil {
		pipe.Description = *in.Description
	}
	if in.RoleArn != "" {
		pipe.RoleArn = in.RoleArn
	}
	if in.Target != "" {
		pipe.Target = in.Target
	}
	if in.TargetParameters != nil {
		pipe.TargetParameters = in.TargetParameters
	}
	if in.Enrichment != nil {
		pipe.Enrichment = strings.TrimSpace(*in.Enrichment)
	}
	if in.EnrichmentParameters != nil {
		pipe.EnrichmentParameters = in.EnrichmentParameters
	}
	if in.KmsKeyIdentifier != nil {
		pipe.KmsKeyIdentifier = *in.KmsKeyIdentifier
	}
	if in.LogConfiguration != nil {
		pipe.LogConfiguration = in.LogConfiguration
	}
	if in.SourceParameters != nil {
		mergeSourceParams(pipe, in.SourceParameters)
	}
	if in.DesiredState != "" {
		desired, err := normalizeDesiredState(in.DesiredState, pipe.DesiredState)
		if err != nil {
			return nil, err
		}
		pipe.DesiredState = desired
		pipe.CurrentState = desired
		pipe.StateReason = "USER_INITIATED"
	}
	pipe.LastModifiedTime = time.Now().UTC()

	if err := s.store.Save(pipe); err != nil {
		return nil, svcErr("InternalException", 500, "update pipe: %v", err)
	}
	if s.started {
		if pipe.DesiredState == types.PipeStateRunning {
			s.startPollerLocked(pipe)
		} else {
			s.stopPollerLocked(pipe.Name)
		}
	}
	return clonePipe(pipe), nil
}

func (s *Service) DeletePipe(name string) (*types.Pipe, error) {
	if err := validatePipeName(name); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopPollerLocked(name)
	deleted, err := s.store.Delete(name)
	if err != nil {
		return nil, err
	}
	deleted.CurrentState = "DELETING"
	deleted.DesiredState = "DELETED"
	deleted.LastModifiedTime = time.Now().UTC()
	return deleted, nil
}

func (s *Service) StartPipe(name string) (*types.Pipe, error) {
	return s.setPipeState(name, types.PipeStateRunning)
}

func (s *Service) StopPipe(name string) (*types.Pipe, error) {
	return s.setPipeState(name, types.PipeStateStopped)
}

func (s *Service) setPipeState(name, desired string) (*types.Pipe, error) {
	if err := validatePipeName(name); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	pipe, err := s.store.Get(name)
	if err != nil {
		return nil, err
	}
	pipe.DesiredState = desired
	pipe.CurrentState = desired
	pipe.StateReason = "USER_INITIATED"
	pipe.LastModifiedTime = time.Now().UTC()
	if err := s.store.Save(pipe); err != nil {
		return nil, svcErr("InternalException", 500, "save pipe: %v", err)
	}
	if s.started {
		if desired == types.PipeStateRunning {
			s.startPollerLocked(pipe)
		} else {
			s.stopPollerLocked(pipe.Name)
		}
	}
	return clonePipe(pipe), nil
}

func (s *Service) ListPipes(f ListPipesFilter) ([]*types.Pipe, string, error) {
	if f.DesiredState != "" && f.DesiredState != types.PipeStateRunning && f.DesiredState != types.PipeStateStopped {
		return nil, "", validationError("Invalid DesiredState: %s", f.DesiredState)
	}
	limit := f.Limit
	if limit <= 0 || limit > defaultListLimit {
		limit = defaultListLimit
	}
	var filtered []*types.Pipe
	for _, p := range s.store.List() {
		if f.NamePrefix != "" && !strings.HasPrefix(p.Name, f.NamePrefix) {
			continue
		}
		if f.DesiredState != "" && p.DesiredState != f.DesiredState {
			continue
		}
		if f.CurrentState != "" && p.CurrentState != f.CurrentState {
			continue
		}
		if f.SourcePrefix != "" && !strings.HasPrefix(p.Source, f.SourcePrefix) {
			continue
		}
		if f.TargetPrefix != "" && !strings.HasPrefix(p.Target, f.TargetPrefix) {
			continue
		}
		filtered = append(filtered, p)
	}
	start := 0
	if f.NextToken != "" {
		for i, p := range filtered {
			if p.Name > f.NextToken {
				start = i
				break
			}
			start = len(filtered)
		}
	}
	if start >= len(filtered) {
		return []*types.Pipe{}, "", nil
	}
	end := min(start+limit, len(filtered))
	var next string
	if end < len(filtered) {
		next = filtered[end-1].Name
	}
	return filtered[start:end], next, nil
}

func (s *Service) ListTagsForResource(arn string) (map[string]string, error) {
	p, err := s.store.GetByARN(arn)
	if err != nil {
		return nil, err
	}
	if p.Tags == nil {
		return map[string]string{}, nil
	}
	return maps.Clone(p.Tags), nil
}

func (s *Service) TagResource(arn string, tags map[string]string) error {
	return s.store.UpdateTags(arn, tags, nil)
}

func (s *Service) UntagResource(arn string, keys []string) error {
	return s.store.UpdateTags(arn, nil, keys)
}

// Validation helpers

func validatePipeName(name string) error {
	if !validPipeName.MatchString(name) {
		return validationError("Pipe name %q must be 1-64 characters matching [.\\-_A-Za-z0-9]", name)
	}
	return nil
}

func normalizeDesiredState(state, fallback string) (string, error) {
	if strings.TrimSpace(state) == "" {
		return fallback, nil
	}
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case types.PipeStateRunning:
		return types.PipeStateRunning, nil
	case types.PipeStateStopped:
		return types.PipeStateStopped, nil
	default:
		return "", validationError("DesiredState must be RUNNING or STOPPED")
	}
}

func validateSource(source string, params *types.PipeSourceParameters, isCreate bool) error {
	if !isDynamoDBStreamARN(source) {
		return validationError("Unsupported pipe source %q: only DynamoDB Stream ARNs (arn:aws:dynamodb:...:table/.../stream/...) are currently supported", source)
	}
	return validateSourceParams(params, isCreate)
}

func validateSourceParams(params *types.PipeSourceParameters, isCreate bool) error {
	if params == nil || params.DynamoDBStreamParameters == nil {
		if isCreate {
			return validationError("SourceParameters.DynamoDBStreamParameters is required for a DynamoDB Stream source")
		}
		if params != nil && params.FilterCriteria != nil {
			return validateFilterCriteria(params.FilterCriteria)
		}
		return nil
	}
	if params.FilterCriteria != nil {
		if err := validateFilterCriteria(params.FilterCriteria); err != nil {
			return err
		}
	}
	ddb := params.DynamoDBStreamParameters
	if isCreate && strings.TrimSpace(ddb.StartingPosition) == "" {
		return validationError("DynamoDBStreamParameters.StartingPosition is required")
	}
	if ddb.StartingPosition != "" {
		switch ddb.StartingPosition {
		case "TRIM_HORIZON", "LATEST":
		case "AT_TIMESTAMP":
			if ddb.StartingPositionTimestamp == nil {
				return validationError("DynamoDBStreamParameters.StartingPositionTimestamp is required when StartingPosition is AT_TIMESTAMP")
			}
		default:
			return validationError("Invalid StartingPosition %q: must be TRIM_HORIZON, LATEST, or AT_TIMESTAMP", ddb.StartingPosition)
		}
	}
	if ddb.BatchSize != nil && (*ddb.BatchSize < 1 || *ddb.BatchSize > maxBatchSize) {
		return validationError("BatchSize must be between 1 and %d", maxBatchSize)
	}
	if ddb.MaximumBatchingWindowInSeconds != nil && (*ddb.MaximumBatchingWindowInSeconds < 0 || *ddb.MaximumBatchingWindowInSeconds > maxBatchingWindowSec) {
		return validationError("MaximumBatchingWindowInSeconds must be between 0 and %d", maxBatchingWindowSec)
	}
	if ddb.MaximumRecordAgeInSeconds != nil && *ddb.MaximumRecordAgeInSeconds != -1 && (*ddb.MaximumRecordAgeInSeconds < minRecordAgeSec || *ddb.MaximumRecordAgeInSeconds > maxRecordAgeSec) {
		return validationError("MaximumRecordAgeInSeconds must be -1 or between %d and %d", minRecordAgeSec, maxRecordAgeSec)
	}
	if ddb.MaximumRetryAttempts != nil && *ddb.MaximumRetryAttempts != -1 && (*ddb.MaximumRetryAttempts < 0 || *ddb.MaximumRetryAttempts > maxRetryAttemptsLimit) {
		return validationError("MaximumRetryAttempts must be -1 or between 0 and %d", maxRetryAttemptsLimit)
	}
	if ddb.ParallelizationFactor != nil && (*ddb.ParallelizationFactor < 1 || *ddb.ParallelizationFactor > maxParallelizationFactor) {
		return validationError("ParallelizationFactor must be between 1 and %d", maxParallelizationFactor)
	}
	if ddb.OnPartialBatchItemFailure != "" && ddb.OnPartialBatchItemFailure != "AUTOMATIC_BISECT" {
		return validationError("OnPartialBatchItemFailure must be AUTOMATIC_BISECT")
	}
	return nil
}

func validateFilterCriteria(fc *types.FilterCriteria) error {
	if len(fc.Filters) > maxFilterCount {
		return validationError("FilterCriteria may contain at most %d filters", maxFilterCount)
	}
	for i, f := range fc.Filters {
		if strings.TrimSpace(f.Pattern) == "" {
			continue
		}
		if err := eventbridge.ValidateEventPattern(f.Pattern); err != nil {
			return validationError("FilterCriteria.Filters[%d]: %v", i, err)
		}
	}
	return nil
}

func validateEnrichment(enrichment string) error {
	e := strings.TrimSpace(enrichment)
	if e == "" {
		return nil
	}
	if !strings.HasPrefix(e, "arn:aws:lambda:") {
		return validationError("Unsupported pipe enrichment %q: only Lambda function ARNs (arn:aws:lambda:...) are currently supported", e)
	}
	return nil
}

func validateTarget(target string) error {
	if _, ok := parseEventBusARN(target); !ok {
		return validationError("Unsupported pipe target %q: only EventBridge Event Bus ARNs (arn:aws:events:...:event-bus/...) are currently supported", target)
	}
	return nil
}

func validateLogConfig(lc *types.PipeLogConfiguration) error {
	if lc == nil || lc.Level == "" {
		return nil
	}
	switch strings.ToUpper(lc.Level) {
	case "OFF", "ERROR", "INFO", "TRACE":
		return nil
	default:
		return validationError("LogConfiguration.Level must be OFF, ERROR, INFO, or TRACE")
	}
}

func normalizeSourceParams(in *types.PipeSourceParameters) *types.PipeSourceParameters {
	out := &types.PipeSourceParameters{
		DynamoDBStreamParameters: &types.PipeSourceDynamoDBStreamParameters{},
	}
	if in != nil {
		out.FilterCriteria = in.FilterCriteria
		if in.DynamoDBStreamParameters != nil {
			cp := *in.DynamoDBStreamParameters
			out.DynamoDBStreamParameters = &cp
		}
	}
	ddb := out.DynamoDBStreamParameters
	if ddb.BatchSize == nil {
		v := defaultBatchSize
		ddb.BatchSize = &v
	}
	if ddb.MaximumBatchingWindowInSeconds == nil {
		v := 0
		ddb.MaximumBatchingWindowInSeconds = &v
	}
	if ddb.MaximumRetryAttempts == nil {
		v := defaultMaxRetryAttempts
		ddb.MaximumRetryAttempts = &v
	}
	if ddb.MaximumRecordAgeInSeconds == nil {
		v := defaultMaxRecordAgeSec
		ddb.MaximumRecordAgeInSeconds = &v
	}
	if ddb.ParallelizationFactor == nil {
		v := defaultParallelization
		ddb.ParallelizationFactor = &v
	}
	return out
}

func mergeSourceParams(pipe *types.Pipe, patch *types.PipeSourceParameters) {
	if pipe.SourceParameters == nil {
		pipe.SourceParameters = normalizeSourceParams(patch)
		return
	}
	if patch.FilterCriteria != nil {
		pipe.SourceParameters.FilterCriteria = patch.FilterCriteria
	}
	if patch.DynamoDBStreamParameters == nil {
		return
	}
	cur := pipe.SourceParameters.DynamoDBStreamParameters
	if cur == nil {
		pipe.SourceParameters.DynamoDBStreamParameters = normalizeSourceParams(patch).DynamoDBStreamParameters
		return
	}
	p := patch.DynamoDBStreamParameters
	if p.BatchSize != nil {
		cur.BatchSize = p.BatchSize
	}
	if p.DeadLetterConfig != nil {
		cur.DeadLetterConfig = p.DeadLetterConfig
	}
	if p.MaximumBatchingWindowInSeconds != nil {
		cur.MaximumBatchingWindowInSeconds = p.MaximumBatchingWindowInSeconds
	}
	if p.MaximumRecordAgeInSeconds != nil {
		cur.MaximumRecordAgeInSeconds = p.MaximumRecordAgeInSeconds
	}
	if p.MaximumRetryAttempts != nil {
		cur.MaximumRetryAttempts = p.MaximumRetryAttempts
	}
	if p.OnPartialBatchItemFailure != "" {
		cur.OnPartialBatchItemFailure = p.OnPartialBatchItemFailure
	}
	if p.ParallelizationFactor != nil {
		cur.ParallelizationFactor = p.ParallelizationFactor
	}
}

func isDynamoDBStreamARN(arn string) bool {
	return strings.HasPrefix(arn, "arn:aws:dynamodb:") && strings.Contains(arn, ":table/") && strings.Contains(arn, "/stream/")
}

func parseEventBusARN(arn string) (string, bool) {
	if !strings.HasPrefix(arn, "arn:aws:events:") {
		return "", false
	}
	_, name, ok := strings.Cut(arn, ":event-bus/")
	if !ok || strings.TrimSpace(name) == "" {
		return "", false
	}
	return name, true
}

func parseSQSQueueNameFromARN(arn string) (string, bool) {
	if !strings.HasPrefix(arn, "arn:aws:sqs:") {
		return "", false
	}
	parts := strings.Split(arn, ":")
	if len(parts) < 6 || parts[5] == "" {
		return "", false
	}
	return parts[5], true
}

func parseLogGroupFromARN(arn string) string {
	// arn:aws:logs:region:account:log-group:/aws/pipes/my-pipe:*
	_, rest, ok := strings.Cut(arn, ":log-group:")
	if !ok {
		return strings.TrimSpace(arn)
	}
	rest = strings.TrimSuffix(rest, ":*")
	return strings.TrimSuffix(rest, ":")
}

func tableNameFromStreamARN(arn string) string {
	_, rest, ok := strings.Cut(arn, ":table/")
	if !ok {
		return arn
	}
	name, _, _ := strings.Cut(rest, "/stream/")
	return name
}
