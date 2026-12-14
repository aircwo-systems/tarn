package eventbridge

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	eventbridgesvc "github.com/aircwo-systems/tarn/internal/eventbridge"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	servicePrefix    = "AWSEvents."
	timeRFC3339Milli = "2006-01-02T15:04:05.000Z"
)

// Handler dispatches EventBridge JSON protocol requests.
type Handler struct{ svc *eventbridgesvc.Service }

func NewHandler(svc *eventbridgesvc.Service) *Handler { return &Handler{svc: svc} }

type validationErr struct{ msg string }

func (e validationErr) Error() string { return e.msg }

type ebTag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

type ebReq struct {
	Name               string                    `json:"Name"`
	ScheduleExpression string                    `json:"ScheduleExpression"`
	EventPattern       string                    `json:"EventPattern"`
	State              string                    `json:"State"`
	Description        string                    `json:"Description"`
	EventBusName       string                    `json:"EventBusName"`
	NamePrefix         string                    `json:"NamePrefix"`
	Limit              int                       `json:"Limit"`
	NextToken          string                    `json:"NextToken"`
	Force              bool                      `json:"Force"`
	Rule               string                    `json:"Rule"`
	Targets            []types.EventBridgeTarget `json:"Targets"`
	IDs                []string                  `json:"Ids"`
	TargetArn          string                    `json:"TargetArn"`
	ResourceARN        string                    `json:"ResourceARN"`
	ResourceArn        string                    `json:"ResourceArn"`
	Tags               []ebTag                   `json:"Tags"`
	TagKeys            []string                  `json:"TagKeys"`
	Entries            []types.PutEventsEntry    `json:"Entries"`
}

func (r *ebReq) resourceARN() string {
	if s := strings.TrimSpace(r.ResourceARN); s != "" {
		return s
	}
	return strings.TrimSpace(r.ResourceArn)
}

func op(fn func(*eventbridgesvc.Service, *ebReq) (any, error)) func(*eventbridgesvc.Service, []byte) (any, error) {
	return awsproto.Op(fn, func(err error) error { return validationErr{err.Error()} })
}

var operations = map[string]func(*eventbridgesvc.Service, []byte) (any, error){
	"PutRule": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		rule, err := svc.PutRule(r.Name, r.ScheduleExpression, r.EventPattern, r.State, r.Description, r.EventBusName)
		if err != nil {
			return nil, err
		}
		return map[string]any{"RuleArn": rule.Arn}, nil
	}),
	"DescribeRule": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		rule, err := svc.DescribeRule(r.Name, r.EventBusName)
		if err != nil {
			return nil, err
		}
		return toRuleShape(rule), nil
	}),
	"ListRules": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		rules, next, err := svc.ListRules(r.NamePrefix, r.EventBusName, r.Limit, r.NextToken)
		if err != nil {
			return nil, err
		}
		return map[string]any{"Rules": mapSlice(rules, toRuleShape), "NextToken": next}, nil
	}),
	"DeleteRule": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		return map[string]any{}, svc.DeleteRule(r.Name, r.EventBusName, r.Force)
	}),
	"EnableRule": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		return map[string]any{}, svc.EnableRule(r.Name, r.EventBusName)
	}),
	"DisableRule": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		return map[string]any{}, svc.DisableRule(r.Name, r.EventBusName)
	}),
	"PutTargets": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		failed, err := svc.PutTargets(r.Rule, r.EventBusName, r.Targets)
		return map[string]any{"FailedEntryCount": len(failed), "FailedEntries": failed}, err
	}),
	"ListTargetsByRule": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		targets, next, err := svc.ListTargetsByRule(r.Rule, r.EventBusName, r.Limit, r.NextToken)
		return map[string]any{"Targets": targets, "NextToken": next}, err
	}),
	"RemoveTargets": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		failed, err := svc.RemoveTargets(r.Rule, r.EventBusName, r.IDs)
		return map[string]any{"FailedEntryCount": len(failed), "FailedEntries": failed}, err
	}),
	"ListRuleNamesByTarget": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		names, next, err := svc.ListRuleNamesByTarget(r.TargetArn, r.EventBusName, r.Limit, r.NextToken)
		return map[string]any{"RuleNames": names, "NextToken": next}, err
	}),
	"ListTagsForResource": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		tags, err := svc.ListTagsForResource(r.resourceARN())
		if err != nil {
			return nil, err
		}
		members := make([]map[string]string, 0, len(tags))
		for k, v := range tags {
			members = append(members, map[string]string{"Key": k, "Value": v})
		}
		return map[string]any{"Tags": members}, nil
	}),
	"TagResource": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		return map[string]any{}, svc.TagResource(r.resourceARN(), tagsToMap(r.Tags))
	}),
	"UntagResource": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		return map[string]any{}, svc.UntagResource(r.resourceARN(), r.TagKeys)
	}),
	"PutEvents": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		results, failedCount, err := svc.PutEvents(r.Entries)
		return map[string]any{"FailedEntryCount": failedCount, "Entries": results}, err
	}),
	"CreateEventBus": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		bus, err := svc.CreateEventBus(r.Name, r.Description, tagsToMap(r.Tags))
		if err != nil {
			return nil, err
		}
		out := map[string]any{"EventBusArn": bus.Arn}
		if bus.Description != "" {
			out["Description"] = bus.Description
		}
		return out, nil
	}),
	"DescribeEventBus": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		bus, err := svc.DescribeEventBus(r.Name)
		if err != nil {
			return nil, err
		}
		return toEventBusShape(bus), nil
	}),
	"DeleteEventBus": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		return map[string]any{}, svc.DeleteEventBus(r.Name)
	}),
	"ListEventBuses": op(func(svc *eventbridgesvc.Service, r *ebReq) (any, error) {
		buses, next, err := svc.ListEventBuses(r.NamePrefix, r.Limit, r.NextToken)
		if err != nil {
			return nil, err
		}
		resp := map[string]any{"EventBuses": mapSlice(buses, toEventBusShape)}
		if next != "" {
			resp["NextToken"] = next
		}
		return resp, nil
	}),
}

func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	action, ok := awsproto.TargetAction(r, servicePrefix)
	if !ok {
		writeError(w, http.StatusBadRequest, "ValidationException", "Invalid X-Amz-Target for EventBridge")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "ValidationException", "Failed to read request body")
		return
	}
	fn, ok := operations[action]
	if !ok {
		log.Printf("[eventbridge] unhandled action (returning empty OK): %s", action)
		awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, map[string]any{})
		return
	}
	out, err := fn(h.svc, body)
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, out)
}

func mapSlice[A, B any](in []A, fn func(A) B) []B {
	out := make([]B, 0, len(in))
	for _, v := range in {
		out = append(out, fn(v))
	}
	return out
}

func tagsToMap(tags []ebTag) map[string]string {
	out := make(map[string]string, len(tags))
	for _, t := range tags {
		if k := strings.TrimSpace(t.Key); k != "" {
			out[k] = t.Value
		}
	}
	return out
}

func toRuleShape(rule *types.EventBridgeRule) map[string]any {
	if rule == nil {
		return map[string]any{}
	}
	bus := rule.EventBusName
	if strings.TrimSpace(bus) == "" {
		bus = "default"
	}
	shape := map[string]any{"Name": rule.Name, "Arn": rule.Arn, "State": rule.State, "EventBusName": bus}
	for k, v := range map[string]string{
		"ScheduleExpression": rule.ScheduleExpression,
		"EventPattern":       rule.EventPattern,
		"Description":        rule.Description,
		"LastResult":         rule.LastResult,
	} {
		if strings.TrimSpace(v) != "" {
			shape[k] = v
		}
	}
	if rule.LastRunAt != nil {
		shape["LastRunAt"] = rule.LastRunAt.Format(timeRFC3339Milli)
	}
	if rule.NextRunAt != nil {
		shape["NextRunAt"] = rule.NextRunAt.Format(timeRFC3339Milli)
	}
	return shape
}

func toEventBusShape(bus *types.EventBridgeEventBus) map[string]any {
	shape := map[string]any{"Name": bus.Name, "Arn": bus.Arn}
	if bus.Description != "" {
		shape["Description"] = bus.Description
	}
	if !bus.CreatedAt.IsZero() {
		shape["CreationTime"] = float64(bus.CreatedAt.UnixMilli()) / 1000
	}
	if !bus.LastModifiedAt.IsZero() {
		shape["LastModifiedTime"] = float64(bus.LastModifiedAt.UnixMilli()) / 1000
	}
	return shape
}

func writeSvcError(w http.ResponseWriter, err error) {
	var ve validationErr
	if errors.As(err, &ve) {
		writeError(w, http.StatusBadRequest, "ValidationException", ve.msg)
		return
	}
	if se, ok := err.(*eventbridgesvc.ServiceError); ok {
		writeError(w, se.StatusCode(), se.Code, se.Message)
		return
	}
	writeError(w, http.StatusInternalServerError, "InternalException", err.Error())
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, status, map[string]string{"__type": code, "message": message})
}
