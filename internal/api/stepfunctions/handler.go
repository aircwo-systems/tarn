// Package stepfunctions provides the HTTP handler for the AWS Step Functions
// JSON-1.0 protocol (dispatched by the X-Amz-Target header).
package stepfunctions

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	stepfunctionssvc "github.com/aircwo-systems/tarn/internal/stepfunctions"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const servicePrefix = "AWSStepFunctions."

// Handler dispatches Step Functions JSON protocol requests to the service.
type Handler struct{ svc *stepfunctionssvc.Service }

// NewHandler creates a Step Functions HTTP handler.
func NewHandler(svc *stepfunctionssvc.Service) *Handler { return &Handler{svc: svc} }

type badReqErr struct{ msg string }

func (e badReqErr) Error() string { return e.msg }

type sfnReq struct {
	Name            string          `json:"name"`
	Definition      string          `json:"definition"`
	RoleArn         string          `json:"roleArn"`
	Type            string          `json:"type"`
	Tags            json.RawMessage `json:"tags"`
	StateMachineArn string          `json:"stateMachineArn"`
	ResourceArn     string          `json:"resourceArn"`
	TagKeys         []string        `json:"tagKeys"`
	Input           string          `json:"input"`
	ExecutionArn    string          `json:"executionArn"`
	StatusFilter    string          `json:"statusFilter"`
}

func op(fn func(*stepfunctionssvc.Service, *sfnReq) (any, error)) func(*stepfunctionssvc.Service, []byte) (any, error) {
	return awsproto.Op(fn, func(err error) error { return badReqErr{err.Error()} })
}

var operations = map[string]func(*stepfunctionssvc.Service, []byte) (any, error){
	"CreateStateMachine": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		sm, err := svc.CreateStateMachine(r.Name, r.Definition, r.RoleArn, r.Type, parseTagMap(r.Tags))
		if err != nil {
			return nil, err
		}
		return map[string]any{"stateMachineArn": sm.Arn, "creationDate": epochSeconds(sm.CreatedAt)}, nil
	}),
	"DescribeStateMachine": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		sm, err := svc.DescribeStateMachine(r.StateMachineArn)
		if err != nil {
			return nil, err
		}
		return stateMachineDetail(sm), nil
	}),
	"ValidateStateMachineDefinition": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		if err := svc.ValidateStateMachineDefinition(r.Definition); err != nil {
			msg := err.Error()
			if se, ok := err.(*stepfunctionssvc.ServiceError); ok {
				msg = se.Message
			}
			return map[string]any{
				"result":      "FAIL",
				"diagnostics": []map[string]any{{"severity": "ERROR", "code": "SCHEMA_VALIDATION_FAILED", "message": msg}},
			}, nil
		}
		return map[string]any{"result": "OK"}, nil
	}),
	"UpdateStateMachine": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		if _, err := svc.UpdateStateMachine(r.StateMachineArn, r.Definition, r.RoleArn); err != nil {
			return nil, err
		}
		return map[string]any{"updateDate": epochSeconds(time.Now().UTC())}, nil
	}),
	"DeleteStateMachine": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		return map[string]any{}, svc.DeleteStateMachine(r.StateMachineArn)
	}),
	"ListStateMachines": func(svc *stepfunctionssvc.Service, _ []byte) (any, error) {
		machines := svc.ListStateMachines()
		out := make([]map[string]any, 0, len(machines))
		for _, sm := range machines {
			out = append(out, map[string]any{
				"stateMachineArn": sm.Arn, "name": sm.Name, "type": sm.Type, "creationDate": epochSeconds(sm.CreatedAt),
			})
		}
		return map[string]any{"stateMachines": out}, nil
	},
	"TagResource": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		return map[string]any{}, svc.TagResource(r.ResourceArn, parseTagMap(r.Tags))
	}),
	"UntagResource": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		return map[string]any{}, svc.UntagResource(r.ResourceArn, r.TagKeys)
	}),
	"ListTagsForResource": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		tags, err := svc.ListTagsForResource(r.ResourceArn)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tags": tagsToArray(tags)}, nil
	}),
	"StartExecution": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		ex, err := svc.StartExecution(r.StateMachineArn, r.Name, r.Input)
		if err != nil {
			return nil, err
		}
		return map[string]any{"executionArn": ex.Arn, "startDate": epochSeconds(ex.StartDate)}, nil
	}),
	"DescribeExecution": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		ex, err := svc.DescribeExecution(r.ExecutionArn)
		if err != nil {
			return nil, err
		}
		return executionDetail(ex), nil
	}),
	"StopExecution": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		ex, err := svc.StopExecution(r.ExecutionArn)
		if err != nil {
			return nil, err
		}
		stop := time.Now().UTC()
		if ex.StopDate != nil {
			stop = *ex.StopDate
		}
		return map[string]any{"stopDate": epochSeconds(stop)}, nil
	}),
	"ListExecutions": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		execs, err := svc.ListExecutions(r.StateMachineArn, r.StatusFilter, 0)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(execs))
		for _, ex := range execs {
			out = append(out, executionSummary(ex))
		}
		return map[string]any{"executions": out}, nil
	}),
	"GetExecutionHistory": op(func(svc *stepfunctionssvc.Service, r *sfnReq) (any, error) {
		events, err := svc.GetExecutionHistory(r.ExecutionArn)
		if err != nil {
			return nil, err
		}
		return map[string]any{"events": historyEvents(events)}, nil
	}),
}

// Dispatch routes a request by its X-Amz-Target action.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	action, ok := awsproto.TargetAction(r, servicePrefix)
	if !ok {
		writeError(w, http.StatusBadRequest, "AccessDeniedException", "Invalid X-Amz-Target for Step Functions")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidRequestException", "Failed to read request body")
		return
	}
	fn, ok := operations[action]
	if !ok {
		log.Printf("[stepfunctions] unhandled action (returning empty OK): %s", action)
		awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, http.StatusOK, map[string]any{})
		return
	}
	out, err := fn(h.svc, body)
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, http.StatusOK, out)
}

type awsTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func stateMachineDetail(sm *types.StateMachine) map[string]any {
	return map[string]any{
		"stateMachineArn": sm.Arn, "name": sm.Name, "definition": sm.Definition,
		"roleArn": sm.RoleArn, "status": sm.Status, "type": sm.Type, "creationDate": epochSeconds(sm.CreatedAt),
	}
}

func executionSummary(ex *types.Execution) map[string]any {
	m := map[string]any{
		"executionArn": ex.Arn, "stateMachineArn": ex.StateMachineArn,
		"name": ex.Name, "status": ex.Status, "startDate": epochSeconds(ex.StartDate),
	}
	if ex.StopDate != nil {
		m["stopDate"] = epochSeconds(*ex.StopDate)
	}
	return m
}

func executionDetail(ex *types.Execution) map[string]any {
	m := executionSummary(ex)
	m["input"] = ex.Input
	if ex.Output != "" {
		m["output"] = ex.Output
	}
	if ex.Error != "" {
		m["error"] = ex.Error
	}
	if ex.Cause != "" {
		m["cause"] = ex.Cause
	}
	return m
}

func historyEvents(events []types.HistoryEvent) []map[string]any {
	out := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		m := map[string]any{"id": ev.ID, "previousEventId": ev.PreviousID, "type": ev.Type, "timestamp": epochSeconds(ev.Timestamp)}
		if len(ev.Details) > 0 {
			m["details"] = ev.Details
		}
		out = append(out, m)
	}
	return out
}

func parseTagMap(raw json.RawMessage) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var arr []awsTag
	if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
		m := make(map[string]string, len(arr))
		for _, t := range arr {
			m[t.Key] = t.Value
		}
		return m
	}
	var obj map[string]string
	if json.Unmarshal(raw, &obj) == nil {
		return obj
	}
	return nil
}

func tagsToArray(m map[string]string) []awsTag {
	out := make([]awsTag, 0, len(m))
	for k, v := range m {
		out = append(out, awsTag{Key: k, Value: v})
	}
	return out
}

func epochSeconds(t time.Time) float64 { return float64(t.UnixMilli()) / 1000.0 }

func writeSvcError(w http.ResponseWriter, err error) {
	var br badReqErr
	if errors.As(err, &br) {
		writeError(w, http.StatusBadRequest, "InvalidRequestException", br.msg)
		return
	}
	if se, ok := err.(*stepfunctionssvc.ServiceError); ok {
		writeError(w, se.StatusCode(), se.Code, se.Message)
		return
	}
	writeError(w, http.StatusInternalServerError, "InternalFailure", err.Error())
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, status, map[string]string{"__type": code, "message": message})
}
