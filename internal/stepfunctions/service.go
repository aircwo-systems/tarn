package stepfunctions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aircwo-systems/tarn/internal/config"
	lambdasvc "github.com/aircwo-systems/tarn/internal/lambda"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/internal/stepfunctions/asl"
	"github.com/aircwo-systems/tarn/internal/stepfunctions/interpreter"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const maxExecutionsPerMachine = 100

type Store struct {
	mu         sync.RWMutex
	dirty      persist.Dirty
	flusher    *persist.Flusher
	cfg        *config.Config
	machines   map[string]*types.StateMachine
	executions map[string]*types.Execution
}

func NewStore(cfg *config.Config) *Store {
	return &Store{cfg: cfg, machines: map[string]*types.StateMachine{}, executions: map[string]*types.Execution{}}
}

type snapshot struct {
	StateMachines []*types.StateMachine `json:"stateMachines"`
	Executions    []*types.Execution    `json:"executions"`
}

func (s *Store) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.StepFunctionsDir(), 0o755); err != nil {
		return fmt.Errorf("create stepfunctions dir: %w", err)
	}
	var snap snapshot
	if ok, err := persist.LoadJSON(s.cfg.StepFunctionsStatePath(), &snap); err != nil || !ok {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sm := range snap.StateMachines {
		if sm != nil && sm.Arn != "" {
			s.machines[sm.Arn] = cloneStateMachine(sm)
		}
	}
	seen := map[string]struct{}{}
	for _, ex := range snap.Executions {
		if ex != nil && ex.Arn != "" {
			cp := cloneExecution(ex)
			if cp.Status == types.ExecutionStatusRunning {
				cp.Status = types.ExecutionStatusAborted
			}
			s.executions[cp.Arn] = cp
			seen[cp.StateMachineArn] = struct{}{}
		}
	}
	for smArn := range seen {
		s.evictExecutionsLocked(smArn)
	}
	return nil
}

func (s *Store) SaveStateMachine(sm *types.StateMachine) error {
	if sm == nil || sm.Arn == "" {
		return fmt.Errorf("state machine ARN is required")
	}
	s.mu.Lock()
	s.machines[sm.Arn] = cloneStateMachine(sm)
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func (s *Store) GetStateMachine(arn string) (*types.StateMachine, error) {
	return getCloned(&s.mu, s.machines, arn, "state machine", cloneStateMachine)
}

func (s *Store) DeleteStateMachine(arn string) error {
	s.mu.Lock()
	if _, ok := s.machines[arn]; !ok {
		s.mu.Unlock()
		return fmt.Errorf("state machine %s not found", arn)
	}
	delete(s.machines, arn)
	maps.DeleteFunc(s.executions, func(_ string, ex *types.Execution) bool { return ex.StateMachineArn == arn })
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func (s *Store) ListStateMachines() []*types.StateMachine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonedSorted(s.machines, cloneStateMachine, func(sm *types.StateMachine) string { return sm.Arn })
}

func (s *Store) SaveExecution(ex *types.Execution) error {
	if ex == nil || ex.Arn == "" {
		return fmt.Errorf("execution ARN is required")
	}
	s.mu.Lock()
	s.executions[ex.Arn] = cloneExecution(ex)
	s.evictExecutionsLocked(ex.StateMachineArn)
	s.mu.Unlock()
	s.dirty.Store(true)
	return nil
}

func (s *Store) evictExecutionsLocked(stateMachineArn string) {
	if strings.TrimSpace(stateMachineArn) == "" {
		return
	}
	owned := make([]*types.Execution, 0, maxExecutionsPerMachine+1)
	for _, ex := range s.executions {
		if ex.StateMachineArn == stateMachineArn {
			owned = append(owned, ex)
		}
	}
	if len(owned) <= maxExecutionsPerMachine {
		return
	}
	slices.SortFunc(owned, func(a, b *types.Execution) int { return a.StartDate.Compare(b.StartDate) })
	for rem, i := len(owned), 0; rem > maxExecutionsPerMachine && i < len(owned); i++ {
		if owned[i].Status != types.ExecutionStatusRunning {
			delete(s.executions, owned[i].Arn)
			rem--
		}
	}
}

func (s *Store) GetExecution(arn string) (*types.Execution, error) {
	return getCloned(&s.mu, s.executions, arn, "execution", cloneExecution)
}

func (s *Store) ListExecutions(stateMachineArn, status string, limit int) []*types.Execution {
	s.mu.RLock()
	matched := make([]*types.Execution, 0, min(len(s.executions), maxExecutionsPerMachine))
	for _, ex := range s.executions {
		if (stateMachineArn == "" || ex.StateMachineArn == stateMachineArn) && (status == "" || ex.Status == status) {
			matched = append(matched, ex)
		}
	}
	s.mu.RUnlock()
	slices.SortFunc(matched, func(a, b *types.Execution) int { return b.StartDate.Compare(a.StartDate) })
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	out := make([]*types.Execution, len(matched))
	for i, ex := range matched {
		out[i] = cloneExecution(ex)
	}
	return out
}

func (s *Store) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
		return
	}
	s.flushToDisk()
}

func (s *Store) Close() { s.flusher.Close() }

func (s *Store) flushToDisk() {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	s.mu.RLock()
	snap := snapshot{
		StateMachines: clonedSorted(s.machines, cloneStateMachine, func(sm *types.StateMachine) string { return sm.Arn }),
		Executions:    clonedSorted(s.executions, cloneExecution, func(ex *types.Execution) string { return ex.Arn }),
	}
	s.mu.RUnlock()
	_ = persist.SaveJSONAtomic(s.cfg.StepFunctionsStatePath(), snap, false)
}

func getCloned[T any](mu *sync.RWMutex, m map[string]*T, arn, kind string, clone func(*T) *T) (*T, error) {
	mu.RLock()
	defer mu.RUnlock()
	v, ok := m[arn]
	if !ok {
		return nil, fmt.Errorf("%s %s not found", kind, arn)
	}
	return clone(v), nil
}

func clonedSorted[T any](m map[string]*T, clone func(*T) *T, key func(*T) string) []*T {
	out := make([]*T, 0, len(m))
	for _, v := range m {
		out = append(out, clone(v))
	}
	slices.SortFunc(out, func(a, b *T) int { return cmp.Compare(key(a), key(b)) })
	return out
}

func cloneStateMachine(src *types.StateMachine) *types.StateMachine {
	dst := *src
	dst.Tags = maps.Clone(src.Tags)
	return &dst
}

func cloneExecution(src *types.Execution) *types.Execution {
	dst := *src
	if src.StopDate != nil {
		t := *src.StopDate
		dst.StopDate = &t
	}
	dst.History = slices.Clone(src.History)
	return &dst
}

type LambdaInterface interface {
	Invoke(ctx context.Context, input *types.InvokeInput) (*types.InvokeOutput, error)
}

type ECSTaskLookup interface {
	GetTask(taskRef string) (*types.Task, error)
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

func badReq(code, f string, a ...any) *ServiceError {
	return &ServiceError{Code: code, Message: fmt.Sprintf(f, a...), HTTPStatus: 400}
}

func internalErr(f string, a ...any) *ServiceError {
	return &ServiceError{Code: "InternalException", Message: fmt.Sprintf(f, a...), HTTPStatus: 500}
}

type runHandle struct {
	mu     sync.Mutex
	events []types.HistoryEvent
	cancel context.CancelFunc
}

func (h *runHandle) snapshot() []types.HistoryEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events)
}

type Service struct {
	cfg        *config.Config
	store      *Store
	lambda     LambdaInterface
	ecsRunner  types.TaskRunner
	ecsLookup  ECSTaskLookup
	traceStore *tracesvc.Store
	mu         sync.Mutex
	running    map[string]*runHandle
	wg         sync.WaitGroup
}

func NewService(cfg *config.Config, store *Store, lambda LambdaInterface) *Service {
	if store == nil {
		store = NewStore(cfg)
	}
	return &Service{cfg: cfg, store: store, lambda: lambda, running: map[string]*runHandle{}}
}

func (s *Service) SetTraceStore(ts *tracesvc.Store) { s.traceStore = ts }
func (s *Service) SetECSTaskRunner(r types.TaskRunner, lk ECSTaskLookup) {
	s.ecsRunner, s.ecsLookup = r, lk
}
func (s *Service) Init() error { return s.store.Init() }
func (s *Service) Start()      {}
func (s *Service) Close()      { s.store.Close() }

func (s *Service) Stop() {
	s.mu.Lock()
	for _, h := range s.running {
		h.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) getRunning(arn string) (*runHandle, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.running[arn]
	return h, ok
}

func (s *Service) statesARN(rest string) string {
	return fmt.Sprintf("arn:aws:states:%s:%s:%s", s.cfg.Region, s.cfg.AccountID, rest)
}

func (s *Service) CreateStateMachine(name, definition, roleArn, smType string, tags map[string]string) (*types.StateMachine, error) {
	smType = cmp.Or(smType, types.StateMachineTypeStandard)
	switch {
	case strings.TrimSpace(name) == "":
		return nil, badReq("ValidationException", "state machine name is required")
	case smType != types.StateMachineTypeStandard:
		return nil, badReq("ValidationException", "only STANDARD state machines are supported (got %q)", smType)
	}
	if err := s.ValidateStateMachineDefinition(definition); err != nil {
		return nil, err
	}
	arn := s.statesARN("stateMachine:" + name)
	if _, err := s.store.GetStateMachine(arn); err == nil {
		return nil, badReq("StateMachineAlreadyExists", "State Machine Already Exists: '%s'", arn)
	}
	sm := &types.StateMachine{
		Name: name, Arn: arn, Definition: definition, RoleArn: roleArn,
		Type: smType, Status: types.StateMachineStatusActive, Tags: tags, CreatedAt: time.Now().UTC(),
	}
	if err := s.store.SaveStateMachine(sm); err != nil {
		return nil, internalErr("save state machine: %v", err)
	}
	return sm, nil
}

func (s *Service) DescribeStateMachine(arn string) (*types.StateMachine, error) {
	sm, err := s.store.GetStateMachine(arn)
	if err != nil {
		return nil, badReq("StateMachineDoesNotExist", "State Machine Does Not Exist: '%s'", arn)
	}
	return sm, nil
}

func (s *Service) ValidateStateMachineDefinition(definition string) error {
	if strings.TrimSpace(definition) == "" {
		return badReq("InvalidDefinition", "state machine definition is required")
	}
	if _, err := asl.Parse(definition); err != nil {
		return badReq("InvalidDefinition", "%s", err)
	}
	return nil
}

func (s *Service) UpdateStateMachine(arn, definition, roleArn string) (*types.StateMachine, error) {
	sm, err := s.DescribeStateMachine(arn)
	if err != nil {
		return nil, err
	}
	if definition != "" {
		if err := s.ValidateStateMachineDefinition(definition); err != nil {
			return nil, err
		}
		sm.Definition = definition
	}
	if roleArn != "" {
		sm.RoleArn = roleArn
	}
	if err := s.store.SaveStateMachine(sm); err != nil {
		return nil, internalErr("update state machine: %v", err)
	}
	return sm, nil
}

func (s *Service) DeleteStateMachine(arn string) error {
	_ = s.store.DeleteStateMachine(arn)
	return nil
}

func (s *Service) ListStateMachines() []*types.StateMachine { return s.store.ListStateMachines() }

func (s *Service) updateTags(arn string, fn func(*types.StateMachine)) error {
	sm, err := s.DescribeStateMachine(arn)
	if err != nil {
		return err
	}
	fn(sm)
	return s.store.SaveStateMachine(sm)
}

func (s *Service) TagResource(arn string, tags map[string]string) error {
	return s.updateTags(arn, func(sm *types.StateMachine) {
		if sm.Tags == nil {
			sm.Tags = map[string]string{}
		}
		maps.Copy(sm.Tags, tags)
	})
}

func (s *Service) UntagResource(arn string, keys []string) error {
	return s.updateTags(arn, func(sm *types.StateMachine) {
		for _, k := range keys {
			delete(sm.Tags, k)
		}
	})
}

func (s *Service) ListTagsForResource(arn string) (map[string]string, error) {
	sm, err := s.DescribeStateMachine(arn)
	if err != nil {
		return nil, err
	}
	return sm.Tags, nil
}

func (s *Service) StartExecution(stateMachineArn, name, input string) (*types.Execution, error) {
	sm, err := s.DescribeStateMachine(stateMachineArn)
	if err != nil {
		return nil, err
	}
	machine, perr := asl.Parse(sm.Definition)
	if perr != nil {
		return nil, badReq("InvalidDefinition", "%s", perr)
	}
	if strings.TrimSpace(name) == "" {
		name = uuid.NewString()
	}
	if strings.TrimSpace(input) == "" {
		input = "{}"
	}
	if !json.Valid([]byte(input)) {
		return nil, badReq("InvalidExecutionInput", "execution input is not valid JSON")
	}
	execArn := s.statesARN("execution:" + sm.Name + ":" + name)
	if _, err := s.store.GetExecution(execArn); err == nil {
		return nil, badReq("ExecutionAlreadyExists", "Execution Already Exists: '%s'", execArn)
	}
	exec := &types.Execution{
		Arn: execArn, Name: name, StateMachineArn: stateMachineArn,
		Status: types.ExecutionStatusRunning, Input: input, StartDate: time.Now().UTC(),
	}
	if err := s.store.SaveExecution(exec); err != nil {
		return nil, internalErr("save execution: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	h := &runHandle{cancel: cancel}
	s.mu.Lock()
	s.running[execArn] = h
	s.mu.Unlock()
	s.wg.Go(func() { s.runExecution(ctx, h, execArn, sm, machine, input) })
	return cloneExecution(exec), nil
}

func (s *Service) runExecution(ctx context.Context, h *runHandle, execArn string, sm *types.StateMachine, machine *asl.Machine, input string) {
	start := time.Now()
	var correlationID, traceID string
	if s.traceStore != nil {
		correlationID, traceID = tracesvc.NewCorrelationID(), uuid.NewString()[:8]
	}
	output, runErr := interpreter.Run{
		Machine:  machine,
		Input:    json.RawMessage(input),
		Executor: &taskExecutor{cfg: s.cfg, lambda: s.lambda, ecsRunner: s.ecsRunner, ecsLookup: s.ecsLookup, correlationID: correlationID},
		Clock:    interpreter.SystemClock,
		Emit: func(ev types.HistoryEvent) {
			h.mu.Lock()
			h.events = append(h.events, ev)
			h.mu.Unlock()
		},
	}.Execute(ctx)
	events := h.snapshot()

	exec, err := s.store.GetExecution(execArn)
	if err == nil {
		now := time.Now().UTC()
		exec.StopDate, exec.History, exec.TraceID = &now, events, traceID
		switch {
		case runErr == nil:
			exec.Status, exec.Output = types.ExecutionStatusSucceeded, string(output)
		case errors.Is(runErr, interpreter.ErrAborted):
			exec.Status = types.ExecutionStatusAborted
		default:
			exec.Status = types.ExecutionStatusFailed
			var se *interpreter.StateError
			if errors.As(runErr, &se) {
				exec.Error, exec.Cause = se.Name, se.Cause
				if se.Name == interpreter.ErrTimeout {
					exec.Status = types.ExecutionStatusTimedOut
				}
			}
		}
		_ = s.store.SaveExecution(exec)
	}
	s.mu.Lock()
	delete(s.running, execArn)
	s.mu.Unlock()
	if err != nil || s.traceStore == nil {
		return
	}
	status, rootStatus := 200, "ok"
	if exec.Status != types.ExecutionStatusSucceeded {
		status, rootStatus = 500, "error"
	}
	dur := time.Since(start).Milliseconds()
	spans := []tracesvc.Span{{
		Kind: "stepfunctions", Name: sm.Name, DurationMs: dur, Status: rootStatus,
		Meta: map[string]string{"execution": exec.Name, "status": exec.Status},
	}}
	for _, ev := range events {
		if strings.HasSuffix(ev.Type, "StateEntered") {
			name, _ := ev.Details["name"].(string)
			spans = append(spans, tracesvc.Span{Kind: "stepfunctions", Name: name, Status: "ok", Meta: map[string]string{"event": ev.Type}})
		}
	}
	s.traceStore.Add(&tracesvc.Trace{
		ID: cmp.Or(traceID, uuid.NewString()[:8]), CorrelationID: correlationID, StartedAt: start, DurationMs: dur,
		Status: status, Method: "STEPFUNCTIONS", Path: "/execution/" + exec.Name, Spans: spans,
	})
}

func (s *Service) DescribeExecution(arn string) (*types.Execution, error) {
	ex, err := s.store.GetExecution(arn)
	if err != nil {
		return nil, badReq("ExecutionDoesNotExist", "Execution Does Not Exist: '%s'", arn)
	}
	return ex, nil
}

func (s *Service) StopExecution(arn string) (*types.Execution, error) {
	ex, err := s.DescribeExecution(arn)
	if err != nil {
		return nil, err
	}
	if h, ok := s.getRunning(arn); ok {
		h.cancel()
	}
	return ex, nil
}

func (s *Service) ListExecutions(stateMachineArn, statusFilter string, limit int) ([]*types.Execution, error) {
	return s.store.ListExecutions(stateMachineArn, statusFilter, limit), nil
}

func (s *Service) GetExecutionHistory(arn string) ([]types.HistoryEvent, error) {
	if h, ok := s.getRunning(arn); ok {
		return h.snapshot(), nil
	}
	ex, err := s.DescribeExecution(arn)
	if err != nil {
		return nil, err
	}
	return ex.History, nil
}

const (
	ecsRunTaskSyncResource = "arn:aws:states:::ecs:runTask.sync"
	httpInvokeResource     = "arn:aws:states:::http:invoke"
)

type taskExecutor struct {
	cfg           *config.Config
	lambda        LambdaInterface
	ecsRunner     types.TaskRunner
	ecsLookup     ECSTaskLookup
	correlationID string
}

func taskErr(name, cause string) (interpreter.TaskResult, error) {
	return interpreter.TaskResult{}, &interpreter.StateError{Name: name, Cause: cause}
}

func ecsErr(cause string) (interpreter.TaskResult, error) {
	return taskErr(interpreter.ErrTaskFailed, "ecs:runTask.sync: "+cause)
}

func (e *taskExecutor) RunTask(ctx context.Context, req interpreter.TaskRequest) (interpreter.TaskResult, error) {
	switch {
	case strings.Contains(req.Resource, ":lambda:invoke") || strings.HasPrefix(req.Resource, "arn:aws:lambda:") || !strings.HasPrefix(req.Resource, "arn:"):
		return e.runLambda(ctx, req)
	case req.Resource == httpInvokeResource:
		return e.runHTTP(ctx, req)
	case req.Resource == ecsRunTaskSyncResource:
		return e.runECS(ctx, req)
	default:
		return taskErr(interpreter.ErrTaskFailed, "unsupported Task resource: "+req.Resource)
	}
}

func (e *taskExecutor) runECS(ctx context.Context, req interpreter.TaskRequest) (interpreter.TaskResult, error) {
	var in types.RunTaskInput
	if err := json.Unmarshal(req.Payload, &in); err != nil {
		return ecsErr("invalid Parameters: " + err.Error())
	}
	switch {
	case strings.TrimSpace(in.TaskDefinition) == "":
		return ecsErr("TaskDefinition is required")
	case e.ecsRunner == nil || e.ecsLookup == nil:
		return ecsErr("ECS service unavailable")
	}
	in.CorrelationID = e.correlationID

	taskCtx, cancel := ecsTaskContext(ctx, req.TimeoutSeconds)
	defer cancel()

	out, err := e.ecsRunner.RunTask(taskCtx, &in)
	if ctxErr := ecsTaskContextError(ctx, taskCtx); ctxErr != nil {
		if out != nil {
			e.stopECSTasks(in.Cluster, out.Tasks, "Step Functions ECS task cancelled")
		}
		return interpreter.TaskResult{}, ctxErr
	}
	switch {
	case err != nil:
		return ecsErr(err.Error())
	case out == nil:
		return ecsErr("ECS returned no response")
	case len(out.Failures) > 0:
		e.stopECSTasks(in.Cluster, out.Tasks, "Step Functions ECS task launch failed")
		parts := make([]string, len(out.Failures))
		for i, f := range out.Failures {
			if r := strings.TrimSpace(f.Reason); r != "" && f.Detail != "" {
				parts[i] = r + ": " + f.Detail
			} else {
				parts[i] = cmp.Or(r, f.Detail, "task launch failed")
			}
		}
		return ecsErr(strings.Join(parts, "; "))
	case len(out.Tasks) == 0:
		return ecsErr("ECS returned no tasks")
	}

	completed, waitErr := e.waitECSTasks(ctx, taskCtx, in.Cluster, out.Tasks)
	if waitErr != nil {
		return interpreter.TaskResult{}, waitErr
	}
	for _, task := range completed {
		if cause := ecsTaskFailureCause(&task); cause != "" {
			return ecsErr(cause)
		}
	}
	result, err := json.Marshal(types.RunTaskOutput{Tasks: completed})
	if err != nil {
		return taskErr(interpreter.ErrRuntime, "ecs:runTask.sync: cannot marshal result: "+err.Error())
	}
	return interpreter.TaskResult{Output: result}, nil
}

func ecsTaskContext(ctx context.Context, timeoutSeconds int) (context.Context, context.CancelFunc) {
	if timeoutSeconds > 0 {
		return context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	}
	return context.WithCancel(ctx)
}

func (e *taskExecutor) waitECSTasks(parentCtx, taskCtx context.Context, cluster string, launched []types.Task) ([]types.Task, error) {
	completed := slices.Clone(launched)
	stopAndErr := func(reason string, err error) ([]types.Task, error) {
		e.stopECSTasks(cluster, completed, reason)
		return nil, err
	}
	poll := 100 * time.Millisecond
	for {
		allStopped := true
		for i := range completed {
			if ctxErr := ecsTaskContextError(parentCtx, taskCtx); ctxErr != nil {
				return stopAndErr("Step Functions ECS task cancelled", ctxErr)
			}
			task, err := e.ecsLookup.GetTask(completed[i].TaskArn)
			if err != nil || task == nil {
				if ctxErr := ecsTaskContextError(parentCtx, taskCtx); ctxErr != nil {
					return stopAndErr("Step Functions ECS task cancelled", ctxErr)
				}
				cause := "empty task response"
				if err != nil {
					cause = err.Error()
				}
				return stopAndErr("Step Functions ECS task status unavailable", &interpreter.StateError{
					Name:  interpreter.ErrTaskFailed,
					Cause: "ecs:runTask.sync: cannot describe task " + completed[i].TaskArn + ": " + cause,
				})
			}
			completed[i] = *task
			allStopped = allStopped && task.LastStatus == types.TaskStatusStopped
		}
		if allStopped {
			return completed, nil
		}
		timer := time.NewTimer(poll)
		poll = min(poll*2, 2*time.Second)
		select {
		case <-taskCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (e *taskExecutor) stopECSTasks(cluster string, tasks []types.Task, reason string) {
	if e.ecsRunner == nil {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, task := range tasks {
		if strings.TrimSpace(task.TaskArn) != "" && task.LastStatus != types.TaskStatusStopped {
			_ = e.ecsRunner.StopTask(stopCtx, cluster, task.TaskArn, reason)
		}
	}
}

func ecsTaskContextError(parentCtx, taskCtx context.Context) error {
	switch {
	case parentCtx.Err() != nil:
		return interpreter.ErrAborted
	case taskCtx.Err() == context.DeadlineExceeded:
		return &interpreter.StateError{Name: interpreter.ErrTimeout, Cause: "ecs:runTask.sync: task timed out"}
	case taskCtx.Err() != nil:
		return interpreter.ErrAborted
	default:
		return nil
	}
}

func ecsTaskFailureCause(task *types.Task) string {
	if len(task.Containers) == 0 && task.StoppedReason != "" {
		return "task failed: " + task.StoppedReason
	}
	for _, c := range task.Containers {
		switch {
		case c.ExitCode == nil && c.Reason != "":
			return fmt.Sprintf("container %s failed: %s", c.Name, c.Reason)
		case c.ExitCode == nil:
			return fmt.Sprintf("container %s stopped without an exit code", c.Name)
		case *c.ExitCode != 0:
			return fmt.Sprintf("container %s exited with code %d", c.Name, *c.ExitCode)
		}
	}
	return ""
}

func (e *taskExecutor) runLambda(ctx context.Context, req interpreter.TaskRequest) (interpreter.TaskResult, error) {
	ref, payload := req.Resource, []byte(req.Payload)
	isOpt := strings.HasPrefix(req.Resource, "arn:aws:states:") && strings.Contains(req.Resource, ":lambda:invoke")
	if isOpt {
		var p struct {
			FunctionName string
			Payload      json.RawMessage
		}
		if err := json.Unmarshal(req.Payload, &p); err != nil {
			return taskErr(interpreter.ErrTaskFailed, "invalid lambda:invoke parameters: "+err.Error())
		}
		ref, payload = p.FunctionName, p.Payload
		if len(payload) == 0 {
			payload = []byte("{}")
		}
	}
	fn, qual, err := lambdasvc.ParseFunctionReference(ref, "")
	if err != nil || fn == "" {
		if isOpt {
			return taskErr(interpreter.ErrTaskFailed, "lambda:invoke requires a FunctionName")
		}
		return taskErr(interpreter.ErrTaskFailed, "unsupported Task resource: "+req.Resource)
	}
	if qual != "" {
		fn += ":" + qual
	}
	if e.lambda == nil {
		return taskErr(interpreter.ErrTaskFailed, "lambda service unavailable")
	}
	out, ierr := e.lambda.Invoke(ctx, &types.InvokeInput{FunctionName: fn, Payload: payload, InvocationType: "RequestResponse"})
	if ierr != nil {
		return taskErr(interpreter.ErrTaskFailed, ierr.Error())
	}
	res := interpreter.TaskResult{Output: out.Payload, LogGroup: out.LogGroup, LogStream: out.LogStream, RequestID: out.RequestID}
	if out.FunctionError != "" {
		return res, &interpreter.StateError{Name: interpreter.ErrTaskFailed, Cause: cmp.Or(string(out.Payload), out.FunctionError)}
	}
	return res, nil
}

func (e *taskExecutor) runHTTP(ctx context.Context, req interpreter.TaskRequest) (interpreter.TaskResult, error) {
	httpErr := func(code, msg string) (interpreter.TaskResult, error) { return taskErr(code, "http:invoke: "+msg) }
	var p struct {
		ApiEndpoint, Method      string
		Headers, QueryParameters map[string]string
		RequestBody              json.RawMessage
		Authentication           map[string]any
	}
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		return httpErr(interpreter.ErrTaskFailed, "invalid Parameters: "+err.Error())
	}
	if p.ApiEndpoint == "" {
		return httpErr(interpreter.ErrTaskFailed, "ApiEndpoint is required")
	}
	if p.Method == "" {
		return httpErr(interpreter.ErrTaskFailed, "Method is required")
	}
	target, err := url.Parse(p.ApiEndpoint)
	if err != nil || target.Host == "" {
		return httpErr(interpreter.ErrHTTPStatusCode, "invalid ApiEndpoint: "+p.ApiEndpoint)
	}
	bare := target.Hostname()
	allowed := bare == "localhost" || bare == "127.0.0.1" || bare == "::1"
	if !allowed && e.cfg != nil {
		if tarnURL, uerr := url.Parse(e.cfg.Endpoint()); uerr == nil {
			allowed = tarnURL.Hostname() != "" && bare == tarnURL.Hostname()
		}
	}
	if !allowed {
		return httpErr(interpreter.ErrTaskFailed, "ApiEndpoint host is not an allowed Tarn endpoint: "+target.Host)
	}
	if len(p.QueryParameters) > 0 {
		q := target.Query()
		for k, v := range p.QueryParameters {
			q.Set(k, v)
		}
		target.RawQuery = q.Encode()
	}

	method := strings.ToUpper(p.Method)
	var bodyReader io.Reader
	if method != http.MethodGet && method != http.MethodHead && len(p.RequestBody) > 0 {
		bodyReader = strings.NewReader(string(p.RequestBody))
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, method, target.String(), bodyReader)
	if err != nil {
		return httpErr(interpreter.ErrHTTPSocket, "could not build request: "+err.Error())
	}
	for k, v := range p.Headers {
		httpReq.Header.Set(k, v)
	}
	if bodyReader != nil && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if e.cfg != nil && e.cfg.AccountID != "" {
		httpReq.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/20000101/us-east-1/tarn/aws4_request, SignedHeaders=host, Signature=0", e.cfg.AccountID))
	}

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		if reqCtx.Err() != nil {
			return httpErr(interpreter.ErrHTTPSocket, "request timed out: "+err.Error())
		}
		return httpErr(interpreter.ErrHTTPSocket, err.Error())
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return httpErr(interpreter.ErrHTTPSocket, "reading response body: "+err.Error())
	}
	respHeaders := make(map[string]string, len(resp.Header))
	for k := range resp.Header {
		respHeaders[k] = resp.Header.Get(k)
	}
	var responseBody any = string(body)
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "application/json") || strings.Contains(ct, "+json") {
		var parsed any
		if json.Unmarshal(body, &parsed) == nil {
			responseBody = parsed
		}
	}
	outJSON, err := json.Marshal(map[string]any{"StatusCode": resp.StatusCode, "Headers": respHeaders, "ResponseBody": responseBody})
	if err != nil {
		return httpErr(interpreter.ErrRuntime, "cannot marshal result: "+err.Error())
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return interpreter.TaskResult{Output: outJSON}, &interpreter.StateError{
			Name:  interpreter.ErrHTTPStatusCode,
			Cause: fmt.Sprintf("%d %s", resp.StatusCode, string(body[:min(len(body), 200)])),
		}
	}
	return interpreter.TaskResult{Output: outJSON}, nil
}
