package ecs

import (
	"reflect"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/pkg/types"
)

// The ECS control-plane types are persisted with PascalCase JSON tags; translate
// responses at the HTTP boundary to ECS's camelCase, epoch-seconds wire shape.

var (
	timeType       = reflect.TypeOf(time.Time{})
	timePtrType    = reflect.TypeOf((*time.Time)(nil))
	taskDefType    = reflect.TypeOf(types.TaskDefinition{})
	ecsServiceType = reflect.TypeOf(types.ECSService{})
)

type wireDeployment struct {
	ID             string   `json:"id"`
	Status         string   `json:"status"`
	TaskDefinition string   `json:"taskDefinition"`
	DesiredCount   int      `json:"desiredCount"`
	RunningCount   int      `json:"runningCount"`
	PendingCount   int      `json:"pendingCount"`
	LaunchType     string   `json:"launchType,omitempty"`
	RolloutState   string   `json:"rolloutState"`
	CreatedAt      *float64 `json:"createdAt,omitempty"`
	UpdatedAt      *float64 `json:"updatedAt,omitempty"`
}

func ecsWireBody(body any) any {
	if body == nil {
		return nil
	}
	return wireValue(reflect.ValueOf(body))
}

func wireValue(v reflect.Value) any {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil
	}
	if v.Type() == timeType {
		return epochSecondsOrNil(v.Interface().(time.Time))
	}
	switch v.Kind() {
	case reflect.Slice:
		out := make([]any, v.Len())
		for i := range v.Len() {
			out[i] = wireValue(v.Index(i))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		return v.Interface()
	case reflect.Struct:
		return wireStruct(v)
	default:
		return v.Interface()
	}
}

func wireStruct(v reflect.Value) map[string]any {
	t := v.Type()
	m := make(map[string]any, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		if (t == taskDefType && f.Name == "Tags") || (t == ecsServiceType && f.Name == "InactiveAt") {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		omitempty := strings.Contains(opts, "omitempty")
		key := wireKey(name)
		fv := v.Field(i)

		if f.Type == timeType || f.Type == timePtrType {
			if ts := wireTime(fv); ts != nil {
				m[key] = ts
			}
			continue
		}
		if omitempty && isEmpty(fv) {
			continue
		}
		m[key] = wireValue(fv)
	}
	if t == ecsServiceType {
		svc := v.Interface().(types.ECSService)
		m["deployments"] = []wireDeployment{wireServiceDeployment(svc)}
	}
	return m
}

func wireKey(name string) string {
	if name == "" {
		return ""
	}
	if strings.ToUpper(name) == name {
		return strings.ToLower(name)
	}
	return strings.ToLower(name[:1]) + name[1:]
}

func wireTime(v reflect.Value) *float64 {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	return epochSecondsOrNil(v.Interface().(time.Time))
}

func epochSecondsOrNil(t time.Time) *float64 {
	if t.IsZero() {
		return nil
	}
	s := float64(t.UnixMilli()) / 1000
	return &s
}

func isEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

func wireServiceDeployment(svc types.ECSService) wireDeployment {
	rollout := "IN_PROGRESS"
	if svc.RunningCount == svc.DesiredCount {
		rollout = "COMPLETED"
	}
	suffix := svc.ServiceArn
	if idx := strings.LastIndex(suffix, "/"); idx >= 0 {
		suffix = suffix[idx+1:]
	}
	if suffix == "" {
		suffix = "unknown"
	}
	ts := epochSecondsOrNil(svc.CreatedAt)
	return wireDeployment{
		ID: "ecs-svc/" + suffix, Status: "PRIMARY", TaskDefinition: svc.TaskDefinitionArn,
		DesiredCount: svc.DesiredCount, RunningCount: svc.RunningCount, PendingCount: svc.PendingCount,
		LaunchType: svc.LaunchType, RolloutState: rollout, CreatedAt: ts, UpdatedAt: ts,
	}
}
