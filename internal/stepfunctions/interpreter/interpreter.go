package interpreter

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/stepfunctions/asl"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

var SystemClock Clock = systemClock{}

type systemClock struct{}

func (systemClock) Now() time.Time                         { return time.Now() }
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

type StateError struct{ Name, Cause string }

func (e *StateError) Error() string {
	if e.Cause == "" {
		return e.Name
	}
	return e.Name + ": " + e.Cause
}

func runtimeErr(format string, args ...any) error {
	return &StateError{Name: ErrRuntime, Cause: fmt.Sprintf(format, args...)}
}

const (
	ErrAll                    = "States.ALL"
	ErrTaskFailed             = "States.TaskFailed"
	ErrTimeout                = "States.Timeout"
	ErrRuntime                = "States.Runtime"
	ErrBranchFailed           = "States.BranchFailed"
	ErrNoChoiceMatched        = "States.NoChoiceMatched"
	ErrParameterPathFailure   = "States.ParameterPathFailure"
	ErrResultPathMatchFailure = "States.ResultPathMatchFailure"
	ErrIntrinsicFailure       = "States.IntrinsicFailure"
	ErrHTTPStatusCode         = "States.Http.StatusCodeFailure"
	ErrHTTPSocket             = "States.Http.SocketException"
)

var ErrAborted = errors.New("execution aborted")

type TaskRequest struct {
	Resource       string
	Payload        json.RawMessage
	TimeoutSeconds int
}

type TaskResult struct {
	Output                         json.RawMessage
	LogGroup, LogStream, RequestID string
}

type TaskExecutor interface {
	RunTask(ctx context.Context, req TaskRequest) (TaskResult, error)
}

type Run struct {
	Machine  *asl.Machine
	Input    json.RawMessage
	Executor TaskExecutor
	Clock    Clock
	Emit     func(types.HistoryEvent)
}

type emitter struct {
	mu              sync.Mutex
	eventID, prevID int64
	clock           Clock
	sink            func(types.HistoryEvent)
}

func (em *emitter) emit(eventType string, details map[string]any) {
	em.mu.Lock()
	em.eventID++
	id, prev := em.eventID, em.prevID
	em.prevID = id
	em.mu.Unlock()
	if em.sink != nil {
		em.sink(types.HistoryEvent{ID: id, PreviousID: prev, Type: eventType, Timestamp: em.clock.Now(), Details: details})
	}
}

type execution struct {
	run       Run
	em        *emitter
	ctx       ContextObject
	inIter    bool
	iterIndex int
}

func (ex *execution) emit(eventType string, details map[string]any) {
	if ex.inIter {
		if details == nil {
			details = map[string]any{}
		}
		details["iteration"] = ex.iterIndex
	}
	ex.em.emit(eventType, details)
}

func (r Run) Execute(ctx context.Context) (json.RawMessage, error) {
	ex := &execution{run: r, em: &emitter{clock: r.Clock, sink: r.Emit}, ctx: ContextObject{}}
	var input any = map[string]any{}
	if len(r.Input) > 0 && json.Unmarshal(r.Input, &input) != nil {
		input = map[string]any{}
	}
	timeout := time.Duration(r.Machine.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	loopCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ex.em.emit("ExecutionStarted", map[string]any{"input": string(r.Input)})

	var out any
	var err error
	done := make(chan struct{})
	go func() {
		out, err = ex.loop(loopCtx, input)
		close(done)
	}()

	abort := func() (json.RawMessage, error) {
		if ctx.Err() == nil && errors.Is(loopCtx.Err(), context.DeadlineExceeded) {
			ex.em.emit("ExecutionTimedOut", map[string]any{"error": ErrTimeout})
			return nil, &StateError{Name: ErrTimeout}
		}
		ex.em.emit("ExecutionAborted", nil)
		return nil, ErrAborted
	}

	select {
	case <-done:
		if err == ErrAborted {
			return abort()
		}
		if err != nil {
			se := toStateError(err)
			ex.em.emit("ExecutionFailed", map[string]any{"error": se.Name, "cause": se.Cause})
			return nil, err
		}
		encoded, merr := json.Marshal(out)
		if merr != nil {
			encoded = []byte("null")
		}
		ex.em.emit("ExecutionSucceeded", map[string]any{"output": string(encoded)})
		return encoded, nil
	case <-loopCtx.Done():
		return abort()
	}
}

func nextOf(t asl.Transition) string {
	if t.End {
		return ""
	}
	return t.Next
}

func (ex *execution) loop(ctx context.Context, input any) (any, error) {
	current := ex.run.Machine.StartAt
	for {
		if ctx.Err() != nil {
			return nil, ErrAborted
		}
		st, ok := ex.run.Machine.States[current]
		if !ok {
			return nil, runtimeErr("state not found: %s", current)
		}
		ex.emit(string(st.StateType())+"StateEntered", map[string]any{"name": current})

		data := input
		io, hasIO := st.(interface{ IO() asl.IOFields })
		var out any
		var next string
		var err error
		if hasIO {
			data, err = selectPath(input, io.IO().InputPath.Or("$"))
		}
		if err == nil {
			switch s := st.(type) {
			case asl.PassState:
				if out, err = ex.applyRawParams(data, s.Parameters); err == nil {
					if len(s.Result) > 0 {
						if err = json.Unmarshal(s.Result, &out); err != nil {
							err = runtimeErr("cannot decode Result: %s", err)
						}
					}
					if err == nil {
						out, err = applyResultPath(data, out, s.ResultPath.Or("$"))
						next = nextOf(s.Transition)
					}
				}
			case asl.TaskState:
				out, next, err = ex.runTask(ctx, current, s, data)
			case asl.ChoiceState:
				next, out = s.Default, data
				for _, rule := range s.Choices {
					if evalRule(rule, data) {
						next = rule.Next
						break
					}
				}
				if next == "" {
					err = &StateError{Name: ErrNoChoiceMatched}
				}
			case asl.WaitState:
				out, next, err = ex.runWait(ctx, s, data)
			case asl.SucceedState:
				out = data
			case asl.FailState:
				err = &StateError{Name: cmp.Or(s.Error, "States.Failed"), Cause: s.Cause}
			case asl.ParallelState:
				out, next, err = ex.runRetryable(ctx, data, s.WorkFields, func(effIn any) (any, error) {
					return ex.runBranches(ctx, s.Branches, effIn)
				})
			case asl.MapState:
				out, next, err = ex.runRetryable(ctx, data, s.WorkFields, func(effIn any) (any, error) {
					return ex.runItems(ctx, s, effIn)
				})
			default:
				err = runtimeErr("unsupported state type")
			}
		}
		if err == nil && hasIO {
			out, err = selectPath(out, io.IO().OutputPath.Or("$"))
		}
		ex.emit(string(st.StateType())+"StateExited", map[string]any{"name": current})
		if err != nil || next == "" {
			return out, err
		}
		input, current = out, next
	}
}

func (ex *execution) childExecution(machine *asl.Machine, input json.RawMessage, childCtx ContextObject) *execution {
	return &execution{
		run: Run{Machine: machine, Input: input, Executor: ex.run.Executor, Clock: ex.run.Clock},
		em:  ex.em, ctx: childCtx, inIter: ex.inIter, iterIndex: ex.iterIndex,
	}
}

func matchErr(list []string, name string) bool {
	return slices.Contains(list, ErrAll) || slices.Contains(list, name)
}

func toStateError(err error) *StateError {
	if se, ok := err.(*StateError); ok {
		return se
	}
	return &StateError{Name: ErrTaskFailed, Cause: err.Error()}
}

func decodeParams(raw json.RawMessage) (any, error) {
	var v any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, runtimeErr("cannot decode parameters: %s", err)
		}
	}
	return v, nil
}

func (ex *execution) applyRawParams(data any, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw)
	if err != nil {
		return nil, err
	}
	return applyTemplate(data, ex.ctx, params)
}

func (ex *execution) runRetryable(ctx context.Context, stateInput any, w asl.WorkFields, work func(any) (any, error)) (any, string, error) {
	effIn, err := ex.applyRawParams(stateInput, w.Parameters)
	if err != nil {
		return nil, "", err
	}
	sel, err := decodeParams(w.ResultSelector)
	if err != nil {
		return nil, "", err
	}
	attempts := make([]int, len(w.Retry))
outer:
	for {
		res, werr := work(effIn)
		if werr == nil {
			res, werr = applyTemplate(res, ex.ctx, sel)
		}
		if werr == nil {
			out, perr := applyResultPath(stateInput, res, w.ResultPath.Or("$"))
			return out, nextOf(w.Transition), perr
		}
		se := toStateError(werr)
		for i, r := range w.Retry {
			if !matchErr(r.ErrorEquals, se.Name) {
				continue
			}
			attempts[i]++
			maxAtt := 3
			if r.MaxAttempts != nil {
				maxAtt = *r.MaxAttempts
			}
			if attempts[i] <= maxAtt {
				secs := float64(cmp.Or(r.IntervalSeconds, 1)) * math.Pow(cmp.Or(r.BackoffRate, 2.0), float64(attempts[i]-1))
				select {
				case <-ctx.Done():
					return nil, "", ErrAborted
				case <-ex.run.Clock.After(time.Duration(secs * float64(time.Second))):
				}
				continue outer
			}
		}
		for _, c := range w.Catch {
			if matchErr(c.ErrorEquals, se.Name) {
				out, perr := applyResultPath(stateInput, map[string]any{"Error": se.Name, "Cause": se.Cause}, c.ResultPath.Or("$"))
				return out, c.Next, perr
			}
		}
		return nil, "", se
	}
}

func (ex *execution) runTask(ctx context.Context, name string, s asl.TaskState, data any) (any, string, error) {
	evSched, evStart, evOK, evFail := "TaskScheduled", "TaskStarted", "TaskSucceeded", "TaskFailed"
	if strings.Contains(s.Resource, ":lambda:invoke") || strings.HasPrefix(s.Resource, "arn:aws:lambda:") || !strings.HasPrefix(s.Resource, "arn:") {
		evSched, evStart, evOK, evFail = "LambdaFunctionScheduled", "", "LambdaFunctionSucceeded", "LambdaFunctionFailed"
	}
	return ex.runRetryable(ctx, data, s.WorkFields, func(taskPayload any) (any, error) {
		payload, err := json.Marshal(taskPayload)
		if err != nil {
			return nil, runtimeErr("cannot marshal task input: %s", err)
		}
		ex.emit(evSched, map[string]any{"stateName": name, "resource": s.Resource})
		if evStart != "" {
			ex.emit(evStart, map[string]any{"stateName": name})
		}
		res, rerr := ex.run.Executor.RunTask(ctx, TaskRequest{Resource: s.Resource, Payload: payload, TimeoutSeconds: s.TimeoutSeconds})
		details := map[string]any{"stateName": name}
		for _, kv := range [3][2]string{{"logGroup", res.LogGroup}, {"logStream", res.LogStream}, {"requestId", res.RequestID}} {
			if kv[1] != "" {
				details[kv[0]] = kv[1]
			}
		}
		if rerr != nil {
			details["error"] = toStateError(rerr).Name
			ex.emit(evFail, details)
			return nil, rerr
		}
		ex.emit(evOK, details)
		var result any
		if len(res.Output) > 0 {
			if err := json.Unmarshal(res.Output, &result); err != nil {
				return nil, runtimeErr("cannot unmarshal task result: %s", err)
			}
		}
		return result, nil
	})
}

func (ex *execution) runWait(ctx context.Context, s asl.WaitState, data any) (any, string, error) {
	var delay time.Duration
	var ts, label string
	switch {
	case s.Seconds != nil:
		delay = time.Duration(*s.Seconds) * time.Second
	case s.Timestamp != "":
		ts, label = s.Timestamp, "Timestamp"
	case s.SecondsPath != "":
		v, err := getPath(data, s.SecondsPath)
		if err != nil {
			return nil, "", err
		}
		n, ok := v.(float64)
		if !ok {
			return nil, "", runtimeErr("SecondsPath %q must resolve to a number", s.SecondsPath)
		}
		delay = time.Duration(n) * time.Second
	case s.TimestampPath != "":
		v, err := getPath(data, s.TimestampPath)
		if err != nil {
			return nil, "", err
		}
		var ok bool
		if ts, ok = v.(string); !ok {
			return nil, "", runtimeErr("TimestampPath %q must resolve to a string", s.TimestampPath)
		}
		label = "TimestampPath value"
	default:
		return nil, "", runtimeErr("Wait state has no delay specifier")
	}
	if ts != "" {
		t, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			return nil, "", runtimeErr("invalid %s: %s", label, err)
		}
		delay = max(t.Sub(ex.run.Clock.Now()), 0)
	}
	if delay > 0 {
		select {
		case <-ctx.Done():
			return nil, "", ErrAborted
		case <-ex.run.Clock.After(delay):
		}
	}
	return data, nextOf(s.Transition), nil
}

func (ex *execution) runBranches(ctx context.Context, branches []*asl.Machine, input any) (any, error) {
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return nil, runtimeErr("cannot marshal parallel input: %s", err)
	}
	results, errs := make([]any, len(branches)), make([]error, len(branches))
	var wg sync.WaitGroup
	for i, branch := range branches {
		wg.Go(func() {
			results[i], errs[i] = ex.childExecution(branch, inputJSON, ContextObject{}).loop(ctx, input)
		})
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return nil, &StateError{Name: ErrBranchFailed, Cause: toStateError(e).Error()}
		}
	}
	return results, nil
}

func (ex *execution) runItems(ctx context.Context, s asl.MapState, effIn any) (any, error) {
	proc := s.Processor()
	if proc == nil {
		return nil, runtimeErr("Map state has no processor")
	}
	itemSelector, err := decodeParams(s.ItemSelector)
	if err != nil {
		return nil, err
	}
	raw, err := getPath(effIn, cmp.Or(s.ItemsPath, "$"))
	if err != nil {
		return nil, runtimeErr("cannot resolve ItemsPath: %s", err)
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, runtimeErr("ItemsPath must resolve to an array")
	}
	results := make([]any, len(items))
	if len(items) == 0 {
		return results, nil
	}
	errs := make([]error, len(items))
	conc := len(items)
	if s.MaxConcurrency > 0 {
		conc = min(conc, s.MaxConcurrency)
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			iterCtx := ContextObject{"Map": map[string]any{"Item": map[string]any{"Index": float64(i), "Value": item}}}
			procInput, serr := applyTemplate(item, iterCtx, itemSelector)
			if serr != nil {
				errs[i] = serr
				return
			}
			itemJSON, merr := json.Marshal(procInput)
			if merr != nil {
				errs[i] = runtimeErr("cannot marshal map item: %s", merr)
				return
			}
			ex.em.emit("MapIterationStarted", map[string]any{"iteration": float64(i), "input": procInput})
			child := ex.childExecution(proc, itemJSON, iterCtx)
			child.inIter, child.iterIndex = true, i
			out, cerr := child.loop(ctx, procInput)
			results[i], errs[i] = out, cerr
			if cerr != nil {
				ex.em.emit("MapIterationFailed", map[string]any{"iteration": float64(i), "error": toStateError(cerr).Name})
			} else {
				ex.em.emit("MapIterationSucceeded", map[string]any{"iteration": float64(i)})
			}
		})
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return nil, toStateError(e)
		}
	}
	return results, nil
}
