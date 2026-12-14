package eventbridge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aircwo-systems/tarn/internal/asyncqueue"
	"github.com/aircwo-systems/tarn/internal/config"
	lambdasvc "github.com/aircwo-systems/tarn/internal/lambda"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const (
	defaultEventBusName       = "default"
	maxTargetBatchSize        = 10
	defaultListLimit          = 100
	defaultECSRuleConcurrency = 10
	dlqErrorInvalidParameter  = "INVALID_PARAMETER"
	dlqErrorNoResource        = "NO_RESOURCE"
	dlqErrorSDKClient         = "SDK_CLIENT_ERROR"
	dlqErrorThrottling        = "THROTTLING"
	dlqErrorTimeout           = "TIMEOUT"
)

type LambdaInterface interface {
	Invoke(ctx context.Context, input *types.InvokeInput) (*types.InvokeOutput, error)
}

type TaskRunner = types.TaskRunner

type SQSSender interface {
	SendMessage(queueName, body string, delaySec int, attrs map[string]*types.MessageAttribute, groupId, dedupId string) (*types.SQSMessage, error)
}

type sqsQueueConfigReader interface {
	GetQueue(name string) (*types.QueueConfig, error)
}

type ServiceError struct {
	Code, Message string
	HTTPStatus    int
}

func (e *ServiceError) Error() string { return e.Message }
func (e *ServiceError) StatusCode() int {
	if e == nil || e.HTTPStatus == 0 {
		return 400
	}
	return e.HTTPStatus
}

func svcErr(code string, status int, f string, a ...any) *ServiceError {
	return &ServiceError{Code: code, Message: fmt.Sprintf(f, a...), HTTPStatus: status}
}
func validationError(f string, a ...any) *ServiceError {
	return svcErr("ValidationException", 400, f, a...)
}
func notFoundError(f string, a ...any) *ServiceError {
	return svcErr("ResourceNotFoundException", 400, f, a...)
}
func internalError(f string, a ...any) *ServiceError {
	return svcErr("InternalException", 500, f, a...)
}

type FailedEntry struct {
	TargetID     string `json:"TargetId,omitempty"`
	ErrorCode    string `json:"ErrorCode,omitempty"`
	ErrorMessage string `json:"ErrorMessage,omitempty"`
}

type FireResult struct {
	RuleName   string    `json:"ruleName"`
	TraceID    string    `json:"traceId,omitempty"`
	FiredAt    time.Time `json:"firedAt"`
	Targets    int       `json:"targets"`
	Successful int       `json:"successful"`
	Failed     int       `json:"failed"`
}

type RaceResult struct {
	SessionID   string    `json:"sessionId"`
	RuleName    string    `json:"ruleName"`
	Runs        int       `json:"runs"`
	Concurrency int       `json:"concurrency"`
	Successful  int       `json:"successful"`
	Failed      int       `json:"failed"`
	TraceIDs    []string  `json:"traceIds,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	FinishedAt  time.Time `json:"finishedAt"`
}

type Service struct {
	cfg           *config.Config
	store         *Store
	lambda        LambdaInterface
	dispatchQ     *asyncqueue.Queue
	depsMu        sync.RWMutex
	taskRunner    TaskRunner
	sqsSender     SQSSender
	traceStore    *tracesvc.Store
	collector     *tracesvc.Collector
	ecsLimitMu    sync.Mutex
	ecsInFlight   map[string]int
	ecsLimit      int
	schedulerDone chan struct{}
	schedulerWG   sync.WaitGroup
	mu            sync.Mutex
}

func NewService(cfg *config.Config, store *Store, lambda LambdaInterface) *Service {
	if store == nil {
		store = NewStore(cfg)
	}
	return &Service{
		cfg: cfg, store: store, lambda: lambda,
		schedulerDone: make(chan struct{}),
		ecsInFlight:   map[string]int{},
		ecsLimit:      defaultECSRuleConcurrency,
		dispatchQ:     asyncqueue.New("eventbridge", 16, 10000),
	}
}

func (s *Service) DrainDispatch()                                 { s.dispatchQ.Drain() }
func (s *Service) SetTraceStore(ts *tracesvc.Store)               { s.traceStore = ts }
func (s *Service) SetCollector(c *tracesvc.Collector)             { s.collector = c }
func (s *Service) Init() error                                    { return s.store.Init() }
func (s *Service) Close()                                         { s.store.Close() }
func (s *Service) AllRules() []*types.EventBridgeRule             { return s.store.ListRules() }
func (s *Service) CustomEventBuses() []*types.EventBridgeEventBus { return s.store.ListBuses() }
func (s *Service) EnableRule(name, bus string) error {
	return s.setRuleState(name, bus, types.EventBridgeRuleStateEnabled)
}
func (s *Service) DisableRule(name, bus string) error {
	return s.setRuleState(name, bus, types.EventBridgeRuleStateDisabled)
}

func (s *Service) SetTaskRunner(r TaskRunner) {
	s.depsMu.Lock()
	s.taskRunner = r
	s.depsMu.Unlock()
}

func (s *Service) SetSQSSender(sender SQSSender) {
	s.depsMu.Lock()
	s.sqsSender = sender
	s.depsMu.Unlock()
}

func (s *Service) Start() {
	s.schedulerWG.Add(1)
	go s.schedulerLoop()
}

func (s *Service) Stop() {
	close(s.schedulerDone)
	s.schedulerWG.Wait()
	s.dispatchQ.Close(30 * time.Second)
}

func (s *Service) schedulerLoop() {
	defer s.schedulerWG.Done()
	timer := time.NewTimer(untilNextMinute(time.Now()))
	defer timer.Stop()
	var lastMinute int64
	for {
		select {
		case <-s.schedulerDone:
			return
		case <-timer.C:
			if now := time.Now().UTC().Truncate(time.Minute); now.Unix() != lastMinute {
				lastMinute = now.Unix()
				s.executeDueRules(now)
			}
			timer.Reset(untilNextMinute(time.Now()))
		}
	}
}

func untilNextMinute(now time.Time) time.Duration {
	return now.Truncate(time.Minute).Add(time.Minute + 50*time.Millisecond).Sub(now)
}

func (s *Service) executeDueRules(now time.Time) {
	for _, rule := range s.store.ListRules() {
		if strings.ToUpper(rule.State) == types.EventBridgeRuleStateEnabled && rule.NextRunAt != nil && !rule.NextRunAt.After(now) {
			_, _ = s.fireRule(ruleBus(rule), rule.Name, true, nil)
		}
	}
}

func (s *Service) CreateEventBus(name, description string, tags map[string]string) (*types.EventBridgeEventBus, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return nil, validationError("Parameter Name is required")
	case name == defaultEventBusName:
		return nil, svcErr("ResourceAlreadyExistsException", 400, "Event bus default already exists.")
	case strings.Contains(name, "/") || !validIdent(name, 256, "_-./"):
		return nil, validationError("Parameter Name is not valid: %s", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.GetBus(name); err == nil {
		return nil, svcErr("ResourceAlreadyExistsException", 400, "Event bus %s already exists.", name)
	}
	now := time.Now().UTC()
	var clonedTags map[string]string
	if len(tags) > 0 {
		clonedTags = maps.Clone(tags)
	}
	bus := &types.EventBridgeEventBus{
		Name: name, Arn: eventBusARN(s.cfg, name), Description: description,
		Tags: clonedTags, CreatedAt: now, LastModifiedAt: now,
	}
	if err := s.store.SaveBus(bus); err != nil {
		return nil, internalError("failed to save event bus: %v", err)
	}
	return cloneJSON(bus), nil
}

func (s *Service) DescribeEventBus(eventBusName string) (*types.EventBridgeEventBus, error) {
	bus, err := normalizeEventBusName(eventBusName)
	if err != nil {
		return nil, err
	}
	return s.busByName(bus)
}

func (s *Service) DeleteEventBus(name string) error {
	bus, err := normalizeEventBusName(name)
	if err != nil {
		return err
	}
	if bus == defaultEventBusName {
		return validationError("Cannot delete event bus default.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.GetBus(bus); err != nil {
		return nil
	}
	if slices.ContainsFunc(s.store.ListRules(), func(r *types.EventBridgeRule) bool { return ruleBus(r) == bus }) {
		return validationError("Event bus %s cannot be deleted because it still has rules", bus)
	}
	if err := s.store.DeleteBus(bus); err != nil {
		return internalError("failed to delete event bus: %v", err)
	}
	return nil
}

func (s *Service) ListEventBuses(namePrefix string, limit int, nextToken string) ([]*types.EventBridgeEventBus, string, error) {
	all := append([]*types.EventBridgeEventBus{{Name: defaultEventBusName, Arn: eventBusARN(s.cfg, defaultEventBusName)}}, s.store.ListBuses()...)
	if namePrefix != "" {
		all = slices.DeleteFunc(all, func(b *types.EventBridgeEventBus) bool { return !strings.HasPrefix(b.Name, namePrefix) })
	}
	return paginate(all, limit, nextToken)
}

func (s *Service) busByName(bus string) (*types.EventBridgeEventBus, error) {
	if bus == defaultEventBusName {
		return &types.EventBridgeEventBus{Name: defaultEventBusName, Arn: eventBusARN(s.cfg, defaultEventBusName)}, nil
	}
	found, err := s.store.GetBus(bus)
	if err != nil {
		return nil, notFoundError("Event bus %s does not exist.", bus)
	}
	return found, nil
}

func eventBusNameFromResourceARN(resourceARN string) (string, bool) {
	if resourceARN = strings.TrimSpace(resourceARN); !strings.HasPrefix(resourceARN, "arn:aws:events:") {
		return "", false
	}
	_, name, ok := strings.Cut(resourceARN, ":event-bus/")
	return name, ok && name != ""
}

func (s *Service) PutRule(name, scheduleExpression, eventPattern, state, description, eventBusName string) (*types.EventBridgeRule, error) {
	name = strings.TrimSpace(name)
	hasSchedule, hasPattern := strings.TrimSpace(scheduleExpression) != "", strings.TrimSpace(eventPattern) != ""
	switch {
	case name == "":
		return nil, validationError("Parameter Name is required")
	case len(name) > 64:
		return nil, validationError("Parameter Name is too long")
	case !hasSchedule && !hasPattern:
		return nil, validationError("Either ScheduleExpression or EventPattern is required")
	case hasSchedule && hasPattern:
		return nil, validationError("ScheduleExpression and EventPattern are mutually exclusive")
	case hasSchedule:
		if err := validateScheduleExpression(scheduleExpression); err != nil {
			return nil, validationError("Parameter ScheduleExpression is not valid: %v", err)
		}
	default:
		if err := ValidateEventPattern(eventPattern); err != nil {
			return nil, validationError("Parameter EventPattern is not valid: %v", err)
		}
	}
	bus, err := s.resolveEventBus(eventBusName)
	if err != nil {
		return nil, err
	}
	if hasSchedule && bus != defaultEventBusName {
		return nil, validationError("ScheduleExpression is supported only on the default event bus.")
	}
	normState := cmp.Or(strings.ToUpper(strings.TrimSpace(state)), types.EventBridgeRuleStateEnabled)
	if normState != types.EventBridgeRuleStateEnabled && normState != types.EventBridgeRuleStateDisabled {
		return nil, validationError("Parameter State must be ENABLED or DISABLED")
	}

	now := time.Now().UTC().Truncate(time.Minute)
	s.mu.Lock()
	defer s.mu.Unlock()
	rule, err := s.store.GetRule(bus, name)
	if err != nil {
		rule = &types.EventBridgeRule{Name: name, CreatedAt: now}
	}
	prevExpr := rule.ScheduleExpression
	rule.Name, rule.EventBusName, rule.Description, rule.State = name, bus, description, normState
	rule.Arn, rule.LastModifiedAt = ruleARN(s.cfg, bus, name), now
	if hasSchedule {
		rule.ScheduleExpression, rule.EventPattern = scheduleExpression, ""
		if rule.ScheduleAnchor.IsZero() || !strings.EqualFold(prevExpr, scheduleExpression) {
			rule.ScheduleAnchor = now
		}
		if err := updateRuleNextRun(rule, now); err != nil {
			return nil, err
		}
	} else {
		rule.EventPattern, rule.ScheduleExpression, rule.NextRunAt, rule.ScheduleAnchor = eventPattern, "", nil, time.Time{}
	}
	if err := s.store.SaveRule(rule); err != nil {
		return nil, internalError("failed to save rule: %v", err)
	}
	return cloneJSON(rule), nil
}

func updateRuleNextRun(rule *types.EventBridgeRule, now time.Time) error {
	if rule.State != types.EventBridgeRuleStateEnabled || strings.TrimSpace(rule.ScheduleExpression) == "" {
		rule.NextRunAt = nil
		return nil
	}
	next, err := computeNextRun(rule.ScheduleExpression, rule.ScheduleAnchor, now)
	if err != nil {
		return validationError("Parameter ScheduleExpression is not valid: %v", err)
	}
	rule.NextRunAt = &next
	return nil
}

func (s *Service) resolveBusAndName(name, eventBusName string) (string, string, error) {
	if name = strings.TrimSpace(name); name == "" {
		return "", "", validationError("Parameter Name is required")
	}
	bus, err := s.resolveEventBus(eventBusName)
	return bus, name, err
}

func (s *Service) getRule(bus, name string) (*types.EventBridgeRule, error) {
	rule, err := s.store.GetRule(bus, name)
	if err != nil {
		return nil, notFoundError("Rule %s does not exist on EventBus %s.", name, bus)
	}
	return rule, nil
}

func (s *Service) updateRule(bus, name, errAction string, fn func(*types.EventBridgeRule) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rule, err := s.getRule(bus, name)
	if err != nil {
		return err
	}
	if err := fn(rule); err != nil {
		return err
	}
	rule.LastModifiedAt = time.Now().UTC()
	if err := s.store.SaveRule(rule); err != nil {
		return internalError("failed to %s: %v", errAction, err)
	}
	return nil
}

func (s *Service) DescribeRule(name, eventBusName string) (*types.EventBridgeRule, error) {
	bus, name, err := s.resolveBusAndName(name, eventBusName)
	if err != nil {
		return nil, err
	}
	return s.getRule(bus, name)
}

func (s *Service) ListRules(namePrefix, eventBusName string, limit int, nextToken string) ([]*types.EventBridgeRule, string, error) {
	bus, err := s.resolveEventBus(eventBusName)
	if err != nil {
		return nil, "", err
	}
	filtered := slices.DeleteFunc(s.store.ListRules(), func(r *types.EventBridgeRule) bool {
		return ruleBus(r) != bus || (namePrefix != "" && !strings.HasPrefix(r.Name, namePrefix))
	})
	return paginate(filtered, limit, nextToken)
}

func (s *Service) DeleteRule(name, eventBusName string, force bool) error {
	bus, name, err := s.resolveBusAndName(name, eventBusName)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rule, err := s.getRule(bus, name)
	if err != nil {
		return err
	}
	if len(rule.Targets) > 0 && !force {
		return validationError("Rule %s cannot be deleted because it still has targets", name)
	}
	if err := s.store.DeleteRule(bus, name); err != nil {
		return internalError("failed to delete rule: %v", err)
	}
	return nil
}

func (s *Service) setRuleState(name, eventBusName, state string) error {
	bus, name, err := s.resolveBusAndName(name, eventBusName)
	if err != nil {
		return err
	}
	return s.updateRule(bus, name, "update rule state", func(rule *types.EventBridgeRule) error {
		rule.State = state
		return updateRuleNextRun(rule, time.Now().UTC().Truncate(time.Minute))
	})
}

func validateBatchSize(n int, param string) error {
	if n == 0 {
		return validationError("Parameter %s must contain at least one entry", param)
	}
	if n > maxTargetBatchSize {
		return validationError("Parameter %s cannot exceed %d entries", param, maxTargetBatchSize)
	}
	return nil
}

func (s *Service) editTargets(ruleName, busName, param, errAction string, n int, fn func(*types.EventBridgeRule, *[]FailedEntry)) ([]FailedEntry, error) {
	if err := validateBatchSize(n, param); err != nil {
		return nil, err
	}
	bus, err := s.resolveEventBus(busName)
	if err != nil {
		return nil, err
	}
	failed := make([]FailedEntry, 0)
	err = s.updateRule(bus, ruleName, errAction, func(rule *types.EventBridgeRule) error {
		fn(rule, &failed)
		return nil
	})
	return failed, err
}

func (s *Service) PutTargets(ruleName, eventBusName string, targets []types.EventBridgeTarget) ([]FailedEntry, error) {
	return s.editTargets(ruleName, eventBusName, "Targets", "save targets", len(targets), func(rule *types.EventBridgeRule, failed *[]FailedEntry) {
		byID := make(map[string]types.EventBridgeTarget, len(rule.Targets))
		for _, t := range rule.Targets {
			byID[t.ID] = t
		}
		seen := make(map[string]bool, len(targets))
		for _, target := range targets {
			id := strings.TrimSpace(target.ID)
			switch {
			case id == "":
				*failed = append(*failed, FailedEntry{ErrorCode: "ValidationException", ErrorMessage: "Target Id is required"})
			case seen[id]:
				*failed = append(*failed, FailedEntry{TargetID: id, ErrorCode: "ValidationException", ErrorMessage: "Duplicate target Id in request"})
			default:
				seen[id] = true
				canonicalArn, err := canonicalEventBridgeTargetARN(s.cfg, &target)
				if err != nil {
					*failed = append(*failed, FailedEntry{TargetID: id, ErrorCode: "ValidationException", ErrorMessage: err.Error()})
					continue
				}
				next := cloneJSON(target)
				next.ID, next.Arn = id, canonicalArn
				if prev, ok := byID[id]; ok {
					next.LastInvokedAt, next.LastResult = prev.LastInvokedAt, prev.LastResult
				}
				byID[id] = next
			}
		}
		rule.Targets = slices.SortedFunc(maps.Values(byID), func(a, b types.EventBridgeTarget) int { return cmp.Compare(a.ID, b.ID) })
	})
}

func (s *Service) ListTargetsByRule(ruleName, eventBusName string, limit int, nextToken string) ([]types.EventBridgeTarget, string, error) {
	bus, err := s.resolveEventBus(eventBusName)
	if err != nil {
		return nil, "", err
	}
	rule, err := s.getRule(bus, ruleName)
	if err != nil {
		return nil, "", err
	}
	return paginate(rule.Targets, limit, nextToken)
}

func (s *Service) RemoveTargets(ruleName, eventBusName string, targetIDs []string) ([]FailedEntry, error) {
	return s.editTargets(ruleName, eventBusName, "Ids", "remove targets", len(targetIDs), func(rule *types.EventBridgeRule, failed *[]FailedEntry) {
		removeSet, existing := make(map[string]bool, len(targetIDs)), make(map[string]bool, len(rule.Targets))
		for _, id := range targetIDs {
			if id = strings.TrimSpace(id); id == "" {
				*failed = append(*failed, FailedEntry{ErrorCode: "ValidationException", ErrorMessage: "Target Id is required"})
			} else {
				removeSet[id] = true
			}
		}
		for _, t := range rule.Targets {
			existing[t.ID] = true
		}
		rule.Targets = slices.DeleteFunc(rule.Targets, func(t types.EventBridgeTarget) bool { return removeSet[t.ID] })
		for id := range removeSet {
			if !existing[id] {
				*failed = append(*failed, FailedEntry{TargetID: id, ErrorCode: "ResourceNotFoundException", ErrorMessage: "Target ID does not exist"})
			}
		}
	})
}

func (s *Service) ListRuleNamesByTarget(targetARN, eventBusName string, limit int, nextToken string) ([]string, string, error) {
	if strings.TrimSpace(targetARN) == "" {
		return nil, "", validationError("Parameter TargetArn is required")
	}
	bus, err := s.resolveEventBus(eventBusName)
	if err != nil {
		return nil, "", err
	}
	canonical, err := canonicalTargetARN(s.cfg, targetKind(targetARN), targetARN)
	if err != nil {
		return nil, "", validationError("Parameter TargetArn is invalid: %v", err)
	}
	names := make([]string, 0)
	for _, rule := range s.store.ListRules() {
		if ruleBus(rule) == bus && slices.ContainsFunc(rule.Targets, func(t types.EventBridgeTarget) bool { return t.Arn == canonical }) {
			names = append(names, rule.Name)
		}
	}
	slices.Sort(names)
	return paginate(names, limit, nextToken)
}

func (s *Service) ListTagsForResource(resourceARN string) (map[string]string, error) {
	var tags map[string]string
	if busName, ok := eventBusNameFromResourceARN(resourceARN); ok {
		bus, err := s.busByName(busName)
		if err != nil {
			return nil, err
		}
		tags = bus.Tags
	} else if rule, err := s.ruleByResourceARN(resourceARN); err != nil {
		return nil, err
	} else {
		tags = rule.Tags
	}
	if len(tags) == 0 {
		return map[string]string{}, nil
	}
	return maps.Clone(tags), nil
}

func (s *Service) TagResource(resourceARN string, tags map[string]string) error {
	return s.mutateResourceTags(resourceARN, "tag", false, func(cur map[string]string) {
		for k, v := range tags {
			if k = strings.TrimSpace(k); k != "" {
				cur[k] = v
			}
		}
	})
}

func (s *Service) UntagResource(resourceARN string, tagKeys []string) error {
	return s.mutateResourceTags(resourceARN, "untag", true, func(cur map[string]string) {
		for _, k := range tagKeys {
			delete(cur, strings.TrimSpace(k))
		}
	})
}

func (s *Service) mutateResourceTags(resourceARN, op string, skipEmptyRule bool, mutate func(map[string]string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var (
		tags *map[string]string
		mod  *time.Time
		save func() error
	)
	if busName, ok := eventBusNameFromResourceARN(resourceARN); ok {
		if busName == defaultEventBusName {
			return validationError("Tagging the default event bus is not supported")
		}
		bus, err := s.store.GetBus(busName)
		if err != nil {
			return notFoundError("Event bus %s does not exist.", busName)
		}
		tags, mod, save = &bus.Tags, &bus.LastModifiedAt, func() error { return s.store.SaveBus(bus) }
	} else if rule, err := s.ruleByResourceARN(resourceARN); err != nil {
		return err
	} else if skipEmptyRule && len(rule.Tags) == 0 {
		return nil
	} else {
		tags, mod, save = &rule.Tags, &rule.LastModifiedAt, func() error { return s.store.SaveRule(rule) }
	}
	if *tags == nil {
		*tags = map[string]string{}
	}
	mutate(*tags)
	*mod = time.Now().UTC()
	if err := save(); err != nil {
		return internalError("failed to %s resource: %v", op, err)
	}
	return nil
}

func (s *Service) PutEvents(entries []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error) {
	if err := validateBatchSize(len(entries), "Entries"); err != nil {
		return nil, 0, err
	}
	rules := s.store.ListRules()
	results := make([]types.PutEventsResultEntry, len(entries))
	failedCount := 0
	failEntry := func(i int, code, msg string) {
		results[i] = types.PutEventsResultEntry{ErrorCode: code, ErrorMessage: msg}
		failedCount++
	}
	type dispatch struct {
		entry     int
		bus       string
		eventJSON []byte
	}
	var dispatches []dispatch

	for i, entry := range entries {
		if strings.TrimSpace(entry.Source) == "" || strings.TrimSpace(entry.DetailType) == "" {
			failEntry(i, "ValidationException", "Source and DetailType are required")
			continue
		}
		bus, err := s.resolveEventBus(entry.EventBusName)
		if err != nil {
			code, msg := "ValidationException", err.Error()
			if se, ok := err.(*ServiceError); ok {
				code, msg = se.Code, se.Message
			}
			failEntry(i, code, msg)
			continue
		}
		var detailObj any = map[string]any{}
		if strings.TrimSpace(entry.Detail) != "" {
			if err := json.Unmarshal([]byte(entry.Detail), &detailObj); err != nil {
				failEntry(i, "ValidationException", "Detail must be valid JSON")
				continue
			}
		}
		resources := entry.Resources
		if resources == nil {
			resources = []string{}
		}
		eventID := uuid.NewString()
		eventJSON, _ := json.Marshal(map[string]any{
			"version": "0", "id": eventID, "detail-type": entry.DetailType, "source": entry.Source,
			"account": s.cfg.AccountID, "time": cmp.Or(strings.TrimSpace(entry.Time), time.Now().UTC().Format(time.RFC3339)),
			"region": s.cfg.Region, "resources": resources, "detail": detailObj,
		})
		dispatches = append(dispatches, dispatch{i, bus, eventJSON})
		results[i] = types.PutEventsResultEntry{EventId: eventID}
	}
	if len(dispatches) == 0 {
		return results, failedCount, nil
	}
	if err := s.dispatchQ.Submit(func(context.Context) {
		for _, d := range dispatches {
			for _, rule := range rules {
				if ruleBus(rule) != d.bus || strings.ToUpper(rule.State) != types.EventBridgeRuleStateEnabled || strings.TrimSpace(rule.EventPattern) == "" || len(rule.Targets) == 0 {
					continue
				}
				if ok, err := MatchEventPattern([]byte(rule.EventPattern), d.eventJSON); err == nil && ok {
					corrID := tracesvc.NewCorrelationID()
					meta := map[string]string{"rule": rule.Name, "ruleArn": rule.Arn, "trigger": "event-pattern", "correlationId": corrID}
					_, _, _, _ = s.executeRule(rule, d.eventJSON, targetDispatchOptions{
						ruleKey: rule.Name, ruleArn: rule.Arn, correlationID: corrID,
					}, meta, "/events/"+rule.Name, false, time.Now().UTC())
				}
			}
		}
	}); err != nil {
		log.Printf("[eventbridge] %d event(s) not delivered: %v", len(dispatches), err)
		for _, d := range dispatches {
			failEntry(d.entry, "ThrottlingException", "Event delivery backlog is full")
		}
	}
	return results, failedCount, nil
}

type targetDispatchOptions struct {
	ruleKey, correlationID, ruleArn    string
	invokedAt                          *time.Time
	earlyFailureSpans, errorDetailMeta bool
}

type deliveryFailure struct{ code, message string }

type targetOutcome struct {
	kind, name, detail string
	dur                int64
	meta               map[string]string
	extraSpans         []tracesvc.Span
	failure            *deliveryFailure
	skipSpan           bool
}

func (o targetOutcome) fail(code, detail string) targetOutcome {
	o.detail, o.failure = detail, &deliveryFailure{code, detail}
	if o.meta != nil {
		o.meta["error"] = detail
	}
	return o
}

func targetKind(arn string) string {
	arn = strings.TrimSpace(arn)
	if strings.HasPrefix(arn, "arn:aws:ecs:") {
		return "ecs"
	}
	if strings.HasPrefix(arn, "arn:aws:sqs:") {
		return "sqs"
	}
	return "lambda"
}

func stampTargetInvokedAt(target *types.EventBridgeTarget, invokedAt *time.Time) {
	if invokedAt != nil {
		target.LastInvokedAt = invokedAt
		return
	}
	now := time.Now().UTC()
	target.LastInvokedAt = &now
}

func classifyDeliveryError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return dlqErrorTimeout
	}
	if err == nil {
		return dlqErrorSDKClient
	}
	msg := strings.ToLower(err.Error())
	has := func(subs ...string) bool {
		return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(msg, sub) })
	}
	switch {
	case has("not found", "does not exist", "nonexistent"):
		return dlqErrorNoResource
	case has("throttl", "toomanyrequests", "rate exceeded"):
		return dlqErrorThrottling
	case has("timeout", "timed out"):
		return dlqErrorTimeout
	}
	return dlqErrorSDKClient
}

func (s *Service) dispatchTarget(target *types.EventBridgeTarget, eventPayload []byte, opts targetDispatchOptions) (bool, []tracesvc.Span) {
	if target == nil {
		return false, nil
	}
	kind := targetKind(target.Arn)
	if target.EcsParameters != nil {
		kind = "ecs"
	}
	var out targetOutcome
	switch kind {
	case "lambda":
		out = s.runLambdaTarget(target, eventPayload, opts)
	case "ecs":
		out = s.runECSTarget(target, eventPayload, opts)
	case "sqs":
		out = s.runSQSTarget(target, eventPayload, opts)
	default:
		out = targetOutcome{detail: "unsupported target kind", failure: &deliveryFailure{dlqErrorInvalidParameter, "unsupported target kind"}, skipSpan: true}
	}
	ok, status := out.detail == "", "ok"
	if ok {
		target.LastResult = "OK"
	} else {
		target.LastResult, status = "ERROR: "+out.detail, "error"
	}
	var spans []tracesvc.Span
	if !out.skipSpan {
		spans = append(spans, tracesvc.Span{Kind: out.kind, Name: out.name, DurationMs: out.dur, Status: status, Meta: out.meta})
	}
	spans = append(spans, out.extraSpans...)
	if out.failure != nil {
		spans = append(spans, s.forwardToDeadLetterQueue(target, eventPayload, opts, out.failure)...)
	}
	return ok, spans
}

func (s *Service) runLambdaTarget(target *types.EventBridgeTarget, eventPayload []byte, opts targetDispatchOptions) targetOutcome {
	early := func(name string, meta map[string]string, code, detail string) targetOutcome {
		return targetOutcome{kind: "lambda", name: name, detail: detail, meta: meta, failure: &deliveryFailure{code, detail}, skipSpan: !opts.earlyFailureSpans}
	}
	fnName, err := lambdaNameFromTarget(target.Arn)
	if err != nil {
		return early(target.Arn, nil, dlqErrorNoResource, "invalid target ARN")
	}
	meta := map[string]string{"targetId": target.ID}
	payload, err := buildTargetPayload(eventPayload, target)
	if err != nil {
		return early(fnName, meta, dlqErrorInvalidParameter, err.Error())
	}
	if s.lambda == nil {
		return early(fnName, meta, dlqErrorSDKClient, "lambda service unavailable")
	}

	start, inv := time.Now(), s.collector.Begin()
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
	invokeOut, invokeErr := s.lambda.Invoke(ctx, &types.InvokeInput{FunctionName: fnName, Payload: payload, InvocationType: "RequestResponse"})
	cancel()
	stampTargetInvokedAt(target, opts.invokedAt)

	out := targetOutcome{kind: "lambda", name: fnName, dur: time.Since(start).Milliseconds(), meta: meta, extraSpans: inv.Wait()}
	if invokeErr != nil {
		out.detail, out.failure = invokeErr.Error(), &deliveryFailure{classifyDeliveryError(invokeErr), invokeErr.Error()}
	} else if invokeOut != nil {
		out.detail = invokeOut.FunctionError
	}
	if out.detail != "" && opts.errorDetailMeta {
		meta["error"] = out.detail
	}
	return out
}

func (s *Service) sendSQS(queueName, body string, attrs map[string]*types.MessageAttribute, groupID, dedupID string, meta map[string]string) (int64, bool, error) {
	s.depsMu.RLock()
	sender := s.sqsSender
	s.depsMu.RUnlock()
	if sender == nil {
		return 0, false, errors.New("SQS service unavailable")
	}
	start := time.Now()
	msg, err := sender.SendMessage(queueName, body, 0, attrs, groupID, dedupID)
	dur := time.Since(start).Milliseconds()
	if err == nil && msg != nil {
		meta["messageId"] = msg.MessageId
	}
	return dur, true, err
}

func (s *Service) runSQSTarget(target *types.EventBridgeTarget, eventPayload []byte, opts targetDispatchOptions) targetOutcome {
	queueName, err := sqsQueueNameFromARN(target.Arn)
	queueName = cmp.Or(queueName, target.Arn)
	meta := map[string]string{"targetId": target.ID, "queueArn": target.Arn, "operation": "SendMessage"}
	if opts.correlationID != "" {
		meta["correlationId"] = opts.correlationID
	}
	out := targetOutcome{kind: "sqs", name: queueName, meta: meta}
	if err != nil {
		return out.fail(dlqErrorInvalidParameter, err.Error())
	}
	payload, err := buildTargetPayload(eventPayload, target)
	if err != nil {
		return out.fail(dlqErrorInvalidParameter, err.Error())
	}
	s.depsMu.RLock()
	sender := s.sqsSender
	s.depsMu.RUnlock()
	if sender == nil {
		return out.fail(dlqErrorSDKClient, "SQS service unavailable")
	}
	var groupID, dedupID string
	if isFIFOQueueARN(target.Arn) {
		if target.SqsParameters == nil || strings.TrimSpace(target.SqsParameters.MessageGroupId) == "" {
			return out.fail(dlqErrorInvalidParameter, "SqsParameters.MessageGroupId is required for a FIFO queue target")
		}
		groupID = target.SqsParameters.MessageGroupId
		meta["messageGroupId"] = groupID
		if r, ok := sender.(sqsQueueConfigReader); ok {
			if cfg, err := r.GetQueue(queueName); err == nil && cfg != nil && cfg.ContentBasedDeduplication {
				dedupID = sha256Hex(payload)
			}
		}
		if dedupID == "" {
			dedupID = sha256Hex([]byte(cmp.Or(opts.ruleArn, opts.ruleKey) + "\x00" + target.ID + "\x00" + resolveEventID(eventPayload)))
		}
	}
	dur, _, sendErr := s.sendSQS(queueName, string(payload), correlationAttributes(opts.correlationID), groupID, dedupID, meta)
	out.dur = dur
	stampTargetInvokedAt(target, opts.invokedAt)
	if sendErr != nil {
		return out.fail(classifyDeliveryError(sendErr), sendErr.Error())
	}
	return out
}

func (s *Service) forwardToDeadLetterQueue(target *types.EventBridgeTarget, eventPayload []byte, opts targetDispatchOptions, failure *deliveryFailure) []tracesvc.Span {
	if target == nil || failure == nil || target.DeadLetterConfig == nil {
		return nil
	}
	dlqArn := strings.TrimSpace(target.DeadLetterConfig.Arn)
	if dlqArn == "" {
		return nil
	}
	meta := map[string]string{"targetId": target.ID, "targetArn": target.Arn, "errorCode": failure.code, "operation": "DeadLetter"}
	dlqSpan := func(name, status string, dur int64) []tracesvc.Span {
		return []tracesvc.Span{{Kind: "dlq", Name: name, DurationMs: dur, Status: status, Meta: meta}}
	}
	queueName, err := sqsQueueNameFromARN(dlqArn)
	if err != nil {
		meta["error"] = err.Error()
		return dlqSpan(dlqArn, "error", 0)
	}
	msgText := failure.message
	if len(msgText) > 256 {
		msgText = msgText[:256]
	}
	attrs := correlationAttributes(opts.correlationID)
	if attrs == nil {
		attrs = map[string]*types.MessageAttribute{}
	}
	for k, v := range map[string]string{
		"ERROR_CODE": failure.code, "ERROR_MESSAGE": msgText,
		"EXHAUSTED_RETRY_CONDITION": "MaximumRetryAttempts", "RETRY_ATTEMPTS": "0",
		"RULE_ARN": opts.ruleArn, "TARGET_ARN": target.Arn,
	} {
		if v != "" {
			attrs[k] = &types.MessageAttribute{DataType: "String", StringValue: v}
		}
	}
	var groupID, dedupID string
	if isFIFOQueueARN(dlqArn) {
		groupID = target.ID
		dedupID = sha256Hex([]byte("dlq\x00" + opts.ruleArn + "\x00" + target.ID + "\x00" + resolveEventID(eventPayload)))
	}
	dur, _, sendErr := s.sendSQS(queueName, string(eventPayload), attrs, groupID, dedupID, meta)
	if sendErr != nil {
		meta["error"] = sendErr.Error()
		return dlqSpan(queueName, "error", dur)
	}
	return dlqSpan(queueName, "ok", dur)
}

func (s *Service) runECSTarget(target *types.EventBridgeTarget, eventPayload []byte, opts targetDispatchOptions) targetOutcome {
	params, family := target.EcsParameters, ""
	if params != nil {
		family = taskDefinitionFamily(params.TaskDefinitionArn)
	}
	meta := map[string]string{"targetId": target.ID, "taskDefinitionFamily": family}
	if target.Arn != "" {
		meta["clusterArn"] = target.Arn
	}
	out := targetOutcome{kind: "ecs", name: family, meta: meta}
	var payload []byte
	var runInput *types.RunTaskInput
	if err := validateECSParameters(params); err != nil {
		return out.fail(dlqErrorInvalidParameter, err.Error())
	} else if payload, err = buildTargetPayload(eventPayload, target); err != nil {
		return out.fail(dlqErrorInvalidParameter, err.Error())
	} else if runInput, err = buildECSTaskInput(target, payload, eventPayload); err != nil {
		return out.fail(dlqErrorInvalidParameter, err.Error())
	}
	runInput.CorrelationID = opts.correlationID

	ruleKey := cmp.Or(opts.ruleKey, strings.TrimSpace(target.ID), strings.TrimSpace(target.Arn), "<unknown-rule>")
	if limit, ok := s.ecsSlot(ruleKey, 1); !ok {
		return out.fail(dlqErrorThrottling, fmt.Sprintf("ThrottlingException: ECS target concurrency limit exceeded (limit %d)", limit))
	}
	defer s.ecsSlot(ruleKey, -1)

	s.depsMu.RLock()
	runner := s.taskRunner
	s.depsMu.RUnlock()
	if runner == nil {
		return out.fail(dlqErrorSDKClient, "ECS task runner is not configured")
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	runOut, runErr := runner.RunTask(ctx, runInput)
	cancel()
	out.dur = time.Since(start).Milliseconds()
	stampTargetInvokedAt(target, opts.invokedAt)

	meta["taskCount"] = strconv.Itoa(runInput.Count)
	if runOut != nil {
		var earliest, latest time.Time
		for _, t := range runOut.Tasks {
			if t.StartedAt != nil && (earliest.IsZero() || t.StartedAt.Before(earliest)) {
				earliest = *t.StartedAt
			}
			if t.StoppedAt != nil && (latest.IsZero() || t.StoppedAt.After(latest)) {
				latest = *t.StoppedAt
			}
		}
		if !earliest.IsZero() && !latest.IsZero() && !latest.Before(earliest) {
			out.dur = latest.Sub(earliest).Milliseconds()
		}
		meta["startedTasks"] = strconv.Itoa(len(runOut.Tasks))
		if len(runOut.Tasks) > 0 {
			meta["taskArn"] = runOut.Tasks[0].TaskArn
		}
	}
	switch {
	case runErr != nil:
		return out.fail(classifyDeliveryError(runErr), runErr.Error())
	case runOut == nil:
		return out.fail(dlqErrorSDKClient, "RunTask returned no output")
	case len(runOut.Failures) > 0:
		parts := make([]string, len(runOut.Failures))
		for i, f := range runOut.Failures {
			parts[i] = cmp.Or(strings.TrimSpace(f.Detail), strings.TrimSpace(f.Reason), "task failed to start")
		}
		return out.fail(dlqErrorSDKClient, "RunTask reported failure: "+strings.Join(parts, "; "))
	case len(runOut.Tasks) == 0:
		return out.fail(dlqErrorSDKClient, "RunTask returned no tasks")
	}
	for _, task := range runOut.Tasks {
		for _, c := range task.Containers {
			if c.ExitCode != nil && *c.ExitCode != 0 {
				out.detail = fmt.Sprintf("task %s container %s exited with code %d", task.TaskArn, c.Name, *c.ExitCode)
				meta["error"] = out.detail
				return out
			}
		}
	}
	return out
}

func (s *Service) ecsSlot(ruleKey string, delta int) (int, bool) {
	s.ecsLimitMu.Lock()
	defer s.ecsLimitMu.Unlock()
	if delta < 0 {
		if s.ecsInFlight[ruleKey] <= 1 {
			delete(s.ecsInFlight, ruleKey)
		} else {
			s.ecsInFlight[ruleKey]--
		}
		return 0, true
	}
	if s.ecsInFlight == nil {
		s.ecsInFlight = map[string]int{}
	}
	limit := s.ecsLimit
	if limit <= 0 {
		limit = defaultECSRuleConcurrency
	}
	if s.ecsInFlight[ruleKey] >= limit {
		return limit, false
	}
	s.ecsInFlight[ruleKey]++
	return limit, true
}

func buildECSTaskInput(target *types.EventBridgeTarget, payload, eventPayload []byte) (*types.RunTaskInput, error) {
	if target == nil || target.EcsParameters == nil {
		return nil, fmt.Errorf("EcsParameters are required for an ECS target")
	}
	params := target.EcsParameters
	var (
		overrideValues []types.ContainerOverride
		isOverrideDoc  bool
		err            error
	)
	if len(params.ContainerOverrides) > 0 {
		overrideValues = slices.Clone(params.ContainerOverrides)
	} else if overrideValues, isOverrideDoc, err = extractContainerOverrides(payload); err != nil {
		return nil, err
	}
	delivered := payload
	if isOverrideDoc {
		delivered = eventPayload
	}
	var taskOverrides *types.TaskOverride
	if len(overrideValues) > 0 {
		overrides := make([]types.ContainerOverride, len(overrideValues))
		for i, req := range overrideValues {
			if req.Name = strings.TrimSpace(req.Name); req.Name == "" {
				return nil, fmt.Errorf("ECS container override name is required")
			}
			if len(delivered) <= types.TaskEventPayloadEnvMaxBytes {
				env := slices.DeleteFunc(slices.Clone(req.Environment), func(kv types.KeyValuePair) bool { return kv.Name == "EVENT_PAYLOAD" })
				req.Environment = append(env, types.KeyValuePair{Name: "EVENT_PAYLOAD", Value: string(delivered)})
			}
			overrides[i] = req
		}
		taskOverrides = &types.TaskOverride{ContainerOverrides: overrides}
	}
	return &types.RunTaskInput{
		Cluster: target.Arn, TaskDefinition: params.TaskDefinitionArn,
		Count: max(params.TaskCount, 1), LaunchType: params.LaunchType,
		Overrides: taskOverrides, EventPayload: slices.Clone(delivered),
	}, nil
}

func extractContainerOverrides(payload []byte) ([]types.ContainerOverride, bool, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(payload, &object); err != nil {
		return nil, false, nil
	}
	for k, v := range object {
		if strings.EqualFold(k, "containerOverrides") {
			var overrides []types.ContainerOverride
			if err := json.Unmarshal(v, &overrides); err != nil {
				return nil, true, fmt.Errorf("invalid ECS containerOverrides in target input: %w", err)
			}
			return overrides, true, nil
		}
	}
	return nil, false, nil
}

func validateECSParameters(params *types.EcsParameters) error {
	if params == nil {
		return fmt.Errorf("EcsParameters are required for an ECS target")
	}
	if _, err := canonicalECSTaskDefinitionARN(params.TaskDefinitionArn); err != nil {
		return err
	}
	if params.TaskCount < 0 || params.TaskCount > maxTargetBatchSize {
		return fmt.Errorf("TaskCount must be between 1 and %d when specified", maxTargetBatchSize)
	}
	if lt := strings.ToUpper(strings.TrimSpace(params.LaunchType)); lt != "" && lt != types.LaunchTypeFargate && lt != types.LaunchTypeEC2 {
		return fmt.Errorf("unsupported ECS LaunchType %q", params.LaunchType)
	}
	if slices.ContainsFunc(params.ContainerOverrides, func(o types.ContainerOverride) bool { return strings.TrimSpace(o.Name) == "" }) {
		return fmt.Errorf("ECS container override name is required")
	}
	return nil
}

func (s *Service) executeRule(rule *types.EventBridgeRule, eventPayload []byte, opts targetDispatchOptions, meta map[string]string, tracePath string, scheduled bool, started time.Time) (int, int, string, error) {
	spans := make([]tracesvc.Span, 1, len(rule.Targets)+1)
	spans[0] = tracesvc.Span{Kind: "eventbridge", Name: rule.Name, Status: "ok", Meta: meta}
	var successful, failed int
	for i := range rule.Targets {
		ok, targetSpans := s.dispatchTarget(&rule.Targets[i], eventPayload, opts)
		if ok {
			successful++
		} else {
			failed++
		}
		spans = append(spans, targetSpans...)
	}
	rule.LastRunAt = &started
	if failed > 0 {
		rule.LastResult, spans[0].Status = fmt.Sprintf("ERROR: %d/%d targets failed", failed, len(rule.Targets)), "error"
	} else {
		rule.LastResult = "OK"
	}
	if scheduled && strings.ToUpper(rule.State) == types.EventBridgeRuleStateEnabled {
		if next, err := computeNextRun(rule.ScheduleExpression, rule.ScheduleAnchor, started); err == nil {
			rule.NextRunAt = &next
		}
	}
	if err := s.saveRuleRunMetadata(rule, scheduled); err != nil {
		return successful, failed, "", err
	}
	traceID := ""
	if s.traceStore != nil {
		traceID = uuid.NewString()[:8]
		status := 200
		if failed > 0 {
			status = 500
		}
		s.traceStore.Add(&tracesvc.Trace{
			ID: traceID, CorrelationID: opts.correlationID, StartedAt: started,
			DurationMs: time.Since(started).Milliseconds(), Status: status,
			Method: "EVENTBRIDGE", Path: tracePath, Spans: spans,
		})
	}
	return successful, failed, traceID, nil
}

func (s *Service) FireRuleNow(ruleName string, sessionMeta map[string]string) (*FireResult, error) {
	rule, err := s.findRuleByName(ruleName)
	if err != nil {
		return nil, err
	}
	return s.fireRule(ruleBus(rule), rule.Name, false, sessionMeta)
}

func (s *Service) FireRuleNowOnBus(eventBusName, ruleName string, sessionMeta map[string]string) (*FireResult, error) {
	bus, err := s.resolveEventBus(eventBusName)
	if err != nil {
		return nil, err
	}
	return s.fireRule(bus, ruleName, false, sessionMeta)
}

func (s *Service) findRuleByName(ruleName string) (*types.EventBridgeRule, error) {
	if rule, err := s.store.GetRule(defaultEventBusName, ruleName); err == nil {
		return rule, nil
	}
	for _, rule := range s.store.ListRules() {
		if rule.Name == ruleName {
			return rule, nil
		}
	}
	return nil, notFoundError("Rule %s does not exist", ruleName)
}

func (s *Service) saveRuleRunMetadata(ran *types.EventBridgeRule, withNextRun bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.store.GetRule(ruleBus(ran), ran.Name)
	if err != nil {
		return nil
	}
	current.LastRunAt, current.LastResult = ran.LastRunAt, ran.LastResult
	if withNextRun && strings.ToUpper(current.State) == types.EventBridgeRuleStateEnabled {
		current.NextRunAt = ran.NextRunAt
	}
	ranTargets := make(map[string]types.EventBridgeTarget, len(ran.Targets))
	for _, t := range ran.Targets {
		ranTargets[t.ID] = t
	}
	for i := range current.Targets {
		if t, ok := ranTargets[current.Targets[i].ID]; ok {
			current.Targets[i].LastInvokedAt, current.Targets[i].LastResult = t.LastInvokedAt, t.LastResult
		}
	}
	return s.store.SaveRule(current)
}

func (s *Service) fireRule(bus, ruleName string, scheduled bool, sessionMeta map[string]string) (*FireResult, error) {
	rule, err := s.getRule(bus, ruleName)
	if err != nil {
		return nil, err
	}
	started := time.Now().UTC()
	corrID := cmp.Or(tracesvc.CorrelationIDFromMap(sessionMeta), tracesvc.NewCorrelationID())
	meta := map[string]string{"rule": rule.Name, "ruleArn": rule.Arn, "scheduled": strconv.FormatBool(scheduled)}
	maps.Copy(meta, sessionMeta)
	meta["correlationId"] = corrID

	successful, failed, traceID, err := s.executeRule(
		rule, buildScheduledEventPayload(rule, started, sessionMeta, corrID),
		targetDispatchOptions{
			ruleKey: rule.Name, ruleArn: rule.Arn, invokedAt: &started,
			earlyFailureSpans: true, errorDetailMeta: true, correlationID: corrID,
		},
		meta, "/rules/"+rule.Name, scheduled, started,
	)
	if err != nil {
		return nil, internalError("failed to update rule run metadata: %v", err)
	}
	return &FireResult{
		RuleName: rule.Name, TraceID: traceID, FiredAt: started,
		Targets: len(rule.Targets), Successful: successful, Failed: failed,
	}, nil
}

func (s *Service) RunRuleRace(ruleName string, runs, concurrency int) (*RaceResult, error) {
	if runs <= 0 || runs > 500 {
		return nil, validationError("Parameter runs must be between 1 and 500")
	}
	if concurrency <= 0 || concurrency > 100 {
		return nil, validationError("Parameter concurrency must be between 1 and 100")
	}
	raceRule, err := s.findRuleByName(ruleName)
	if err != nil {
		return nil, err
	}
	raceBus, sessionID, started := ruleBus(raceRule), uuid.NewString()[:8], time.Now().UTC()
	var (
		wg                 sync.WaitGroup
		successful, failed atomic.Int64
		traceMu            sync.Mutex
		traceIDs           = make([]string, 0, runs)
		sem                = make(chan struct{}, concurrency)
	)
	for i := range runs {
		sem <- struct{}{}
		wg.Add(1)
		go func(n int) {
			defer func() {
				<-sem
				wg.Done()
			}()
			fire, err := s.fireRule(raceBus, ruleName, false, map[string]string{
				"raceSession": sessionID, "raceRun": strconv.Itoa(n + 1), "raceRuns": strconv.Itoa(runs),
			})
			if err != nil || fire.Failed > 0 {
				failed.Add(1)
			} else {
				successful.Add(1)
			}
			if err == nil && fire.TraceID != "" {
				traceMu.Lock()
				traceIDs = append(traceIDs, fire.TraceID)
				traceMu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	return &RaceResult{
		SessionID: sessionID, RuleName: ruleName, Runs: runs, Concurrency: concurrency,
		Successful: int(successful.Load()), Failed: int(failed.Load()),
		TraceIDs: traceIDs, StartedAt: started, FinishedAt: time.Now().UTC(),
	}, nil
}

func normalizeEventBusName(eventBusName string) (string, error) {
	n := strings.TrimSpace(eventBusName)
	if n == "" || n == defaultEventBusName {
		return defaultEventBusName, nil
	}
	if strings.HasPrefix(n, "arn:") {
		var ok bool
		if n, ok = eventBusNameFromResourceARN(n); !ok {
			return "", validationError("Parameter EventBusName is not valid: %s", eventBusName)
		}
	}
	if !validIdent(n, 256, "_-./") {
		return "", validationError("Parameter EventBusName is not valid: %s", eventBusName)
	}
	return n, nil
}

func (s *Service) resolveEventBus(eventBusName string) (string, error) {
	bus, err := normalizeEventBusName(eventBusName)
	if err != nil || bus == defaultEventBusName {
		return bus, err
	}
	if _, err := s.store.GetBus(bus); err != nil {
		return "", notFoundError("Event bus %s does not exist.", bus)
	}
	return bus, nil
}

func validIdent(s string, maxLen int, extra string) bool {
	return s != "" && len(s) <= maxLen && strings.IndexFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune(extra, r)
	}) < 0
}

func (s *Service) ruleByResourceARN(resourceARN string) (*types.EventBridgeRule, error) {
	if resourceARN = strings.TrimSpace(resourceARN); resourceARN == "" {
		return nil, validationError("Parameter ResourceARN is required")
	}
	bus, name := defaultEventBusName, resourceARN
	if strings.HasPrefix(resourceARN, "arn:aws:events:") {
		_, tail, ok := strings.Cut(resourceARN, ":rule/")
		if tail = strings.Trim(tail, "/"); !ok || tail == "" {
			return nil, validationError("Parameter ResourceARN is invalid")
		}
		if sep := strings.LastIndexByte(tail, '/'); sep >= 0 {
			bus, name = tail[:sep], strings.TrimSpace(tail[sep+1:])
		} else {
			name = strings.TrimSpace(tail)
		}
		if name == "" || bus == "" {
			return nil, validationError("Parameter ResourceARN is invalid")
		}
	}
	rule, err := s.store.GetRule(bus, name)
	if err != nil {
		return nil, notFoundError("Resource %s does not exist", resourceARN)
	}
	return rule, nil
}

func ruleARN(cfg *config.Config, bus, ruleName string) string {
	if bus != "" && bus != defaultEventBusName {
		ruleName = bus + "/" + ruleName
	}
	return fmt.Sprintf("arn:aws:events:%s:%s:rule/%s", cfg.Region, cfg.AccountID, ruleName)
}
func eventBusARN(cfg *config.Config, bus string) string {
	return fmt.Sprintf("arn:aws:events:%s:%s:event-bus/%s", cfg.Region, cfg.AccountID, bus)
}
func isFIFOQueueARN(arn string) bool { return strings.HasSuffix(strings.TrimSpace(arn), ".fifo") }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func correlationAttributes(correlationID string) map[string]*types.MessageAttribute {
	if strings.TrimSpace(correlationID) == "" {
		return nil
	}
	return map[string]*types.MessageAttribute{"correlationId": {DataType: "String", StringValue: correlationID}}
}

func resolveEventID(eventPayload []byte) string {
	var env struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(eventPayload, &env) == nil && strings.TrimSpace(env.ID) != "" {
		return strings.TrimSpace(env.ID)
	}
	return uuid.NewString()
}

func paginate[T any](items []T, limit int, nextToken string) ([]T, string, error) {
	if limit <= 0 || limit > defaultListLimit {
		limit = defaultListLimit
	}
	offset := 0
	if token := strings.TrimSpace(nextToken); token != "" {
		v, err := strconv.Atoi(token)
		if err != nil || v < 0 {
			return nil, "", validationError("Parameter NextToken is invalid")
		}
		offset = v
	}
	if offset >= len(items) {
		return []T{}, "", nil
	}
	end := min(offset+limit, len(items))
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	return items[offset:end], next, nil
}

func parseAWSARN(arn, service string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(arn), ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[1] != "aws" || parts[2] != service || parts[3] == "" || parts[4] == "" {
		return "", false
	}
	return parts[5], true
}

func sqsQueueNameFromARN(arn string) (string, error) {
	res, ok := parseAWSARN(arn, "sqs")
	if !ok {
		return "", fmt.Errorf("target Arn must be an SQS queue ARN (arn:aws:sqs:<region>:<account>:<queueName>)")
	}
	if len(res) > 80 || !validIdent(strings.TrimSuffix(res, ".fifo"), 80, "_-") {
		return "", fmt.Errorf("target Arn must reference a valid SQS queue name")
	}
	return res, nil
}

func canonicalTargetARN(cfg *config.Config, kind, target string) (string, error) {
	target = strings.TrimSpace(target)
	switch kind {
	case "ecs":
		res, ok := parseAWSARN(target, "ecs")
		cluster, hasPrefix := strings.CutPrefix(res, "cluster/")
		if !ok || !hasPrefix {
			return "", fmt.Errorf("target Arn must be an ECS cluster")
		}
		if !validIdent(cluster, 255, "_-") {
			return "", fmt.Errorf("target Arn must reference a valid ECS cluster")
		}
		return target, nil
	case "sqs":
		if _, err := sqsQueueNameFromARN(target); err != nil {
			return "", err
		}
		return target, nil
	default:
		switch {
		case target == "":
			return "", fmt.Errorf("target Arn is required")
		case strings.HasPrefix(target, "arn:aws:lambda:") && strings.Contains(target, ":function:"):
			return target, nil
		case strings.HasPrefix(target, "arn:aws:"):
			return "", fmt.Errorf("target Arn must be a Lambda function")
		default:
			return fmt.Sprintf("arn:aws:lambda:%s:%s:function:%s", cfg.Region, cfg.AccountID, target), nil
		}
	}
}

func canonicalEventBridgeTargetARN(cfg *config.Config, target *types.EventBridgeTarget) (string, error) {
	if target == nil {
		return "", fmt.Errorf("target is required")
	}
	kind := targetKind(target.Arn)
	if target.EcsParameters != nil {
		kind = "ecs"
	}
	if kind == "ecs" && target.EcsParameters == nil {
		return "", fmt.Errorf("EcsParameters are required for an ECS target")
	}
	canonical, err := canonicalTargetARN(cfg, kind, target.Arn)
	if err != nil {
		return "", err
	}
	switch kind {
	case "ecs":
		if err := cmp.Or(validateECSParameters(target.EcsParameters), validateECSInput(target.Input)); err != nil {
			return "", err
		}
	case "sqs":
		hasGroup := target.SqsParameters != nil && strings.TrimSpace(target.SqsParameters.MessageGroupId) != ""
		if isFIFOQueueARN(target.Arn) && !hasGroup {
			return "", fmt.Errorf("Parameter(s) SqsParameters must be specified for target: %s", target.ID)
		}
		if !isFIFOQueueARN(target.Arn) && hasGroup {
			return "", fmt.Errorf("Parameter MessageGroupId is not valid for target %s: MessageGroupId is only valid for FIFO queues", target.ID)
		}
	}
	if kind != "sqs" && target.SqsParameters != nil {
		return "", fmt.Errorf("SqsParameters are only valid for an SQS queue target: %s", target.ID)
	}
	if target.DeadLetterConfig != nil && strings.TrimSpace(target.DeadLetterConfig.Arn) != "" {
		if _, err := sqsQueueNameFromARN(target.DeadLetterConfig.Arn); err != nil {
			return "", fmt.Errorf("DeadLetterConfig Arn must be an SQS queue ARN: %s", target.DeadLetterConfig.Arn)
		}
	}
	return canonical, nil
}

func validateECSInput(input string) error {
	if strings.TrimSpace(input) == "" {
		return nil
	}
	var doc any
	if err := json.Unmarshal([]byte(input), &doc); err != nil {
		return fmt.Errorf("ECS target Input must be valid JSON: %w", err)
	}
	overrides, _, err := extractContainerOverrides([]byte(input))
	if err != nil {
		return err
	}
	if slices.ContainsFunc(overrides, func(o types.ContainerOverride) bool { return strings.TrimSpace(o.Name) == "" }) {
		return fmt.Errorf("ECS container override name is required")
	}
	return nil
}

func canonicalECSTaskDefinitionARN(target string) (string, error) {
	target = strings.TrimSpace(target)
	res, ok := parseAWSARN(target, "ecs")
	tail, hasPrefix := strings.CutPrefix(res, "task-definition/")
	if !ok || !hasPrefix {
		return "", fmt.Errorf("TaskDefinitionArn must be an ECS task definition ARN")
	}
	sep := strings.LastIndexByte(tail, ':')
	if sep <= 0 || sep == len(tail)-1 {
		return "", fmt.Errorf("TaskDefinitionArn must include a task definition revision")
	}
	if rev, err := strconv.Atoi(tail[sep+1:]); err != nil || rev <= 0 || !validIdent(tail[:sep], 255, "_-") {
		return "", fmt.Errorf("TaskDefinitionArn must include a valid family and revision")
	}
	return target, nil
}

func taskDefinitionFamily(arn string) string {
	_, tail, _ := strings.Cut(arn, "task-definition/")
	family, _, _ := strings.Cut(tail, ":")
	return family
}

func lambdaNameFromTarget(arn string) (string, error) {
	name, qualifier, err := lambdasvc.ParseFunctionReference(arn, "")
	if err != nil || qualifier == "" {
		return name, err
	}
	return name + ":" + qualifier, nil
}

func buildScheduledEventPayload(rule *types.EventBridgeRule, at time.Time, sessionMeta map[string]string, correlationID string) []byte {
	detail := map[string]any{}
	if len(sessionMeta) > 0 || correlationID != "" {
		tarnMeta := make(map[string]string, len(sessionMeta)+1)
		maps.Copy(tarnMeta, sessionMeta)
		if correlationID != "" {
			tarnMeta["correlationId"] = correlationID
		}
		detail["tarn"] = tarnMeta
	}
	arn, account, region := "", "000000000000", "us-east-1"
	if rule != nil {
		arn = rule.Arn
		if parts := strings.Split(arn, ":"); len(parts) >= 5 {
			region, account = cmp.Or(parts[3], region), cmp.Or(parts[4], account)
		}
	}
	body, _ := json.Marshal(map[string]any{
		"version": "0", "id": uuid.NewString(), "detail-type": "Scheduled Event",
		"source": "aws.events", "account": account, "time": at.Format(time.RFC3339),
		"region": region, "resources": []string{arn}, "detail": detail, "correlationId": correlationID,
	})
	return body
}

func buildTargetPayload(eventPayload []byte, target *types.EventBridgeTarget) ([]byte, error) {
	if target == nil {
		return nil, fmt.Errorf("target is nil")
	}
	switch {
	case strings.TrimSpace(target.Input) != "":
		return []byte(target.Input), nil
	case strings.TrimSpace(target.InputPath) != "":
		return extractInputPath(eventPayload, target.InputPath)
	case target.InputTransformer != nil && strings.TrimSpace(target.InputTransformer.InputTemplate) != "":
		tmpl := target.InputTransformer.InputTemplate
		for k, path := range target.InputTransformer.InputPathsMap {
			repl, err := extractInputPath(eventPayload, path)
			if err != nil {
				return nil, err
			}
			tmpl = strings.ReplaceAll(tmpl, "<"+k+">", string(repl))
		}
		return []byte(tmpl), nil
	}
	return eventPayload, nil
}

func extractInputPath(payload []byte, path string) ([]byte, error) {
	if path = strings.TrimSpace(path); path == "$" {
		return payload, nil
	}
	rest, ok := strings.CutPrefix(path, "$.")
	if !ok {
		return nil, fmt.Errorf("unsupported InputPath %q", path)
	}
	var cur any
	if err := json.Unmarshal(payload, &cur); err != nil {
		return nil, fmt.Errorf("invalid source payload")
	}
	for _, part := range strings.Split(rest, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return []byte("null"), nil
		}
		cur = obj[part]
	}
	if cur == nil {
		return []byte("null"), nil
	}
	return json.Marshal(cur)
}
