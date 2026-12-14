package cli

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/cognito"
	"github.com/aircwo-systems/tarn/internal/lambda"
	"github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

func cognitoTriggerInvoker(lambdaSvc *lambda.Service, traces *trace.Store, collector *trace.Collector, accountID string) cognito.TriggerInvoker {
	return func(ctx context.Context, functionArn string, payload []byte) ([]byte, error) {
		tc, lambdaSpanID, started, inv := cognitoTriggerContext(ctx, payload), newTraceSpanID(), time.Now(), collector.Begin()
		out, err := invokeCognitoTrigger(ctx, lambdaSvc, functionArn, payload, cognitoClientContext(tc, lambdaSpanID))
		dur := time.Since(started)
		inv.Finish(func(subSpans []trace.Span) {
			recordCognitoTrigger(traces, accountID, tc, cognitoTriggerTrace(functionArn, payload, started, dur, err, lambdaSpanID, subSpans), dur)
		})
		return out, err
	}
}

func recordCognitoTrigger(traces *trace.Store, accountID string, tc *trace.Context, t *trace.Trace, duration time.Duration) {
	if traces == nil {
		return
	}
	t.Spans[0].DurationNs, t.Spans[1].DurationNs = duration.Nanoseconds(), duration.Nanoseconds()
	traces.RecordJoined(tc, accountID, t)
}

func cognitoTriggerContext(ctx context.Context, payload []byte) *trace.Context {
	var event struct {
		Request struct {
			ClientMetadata map[string]string `json:"clientMetadata"`
		} `json:"request"`
	}
	if json.Unmarshal(payload, &event) == nil {
		if tc := traceContextFromMetadata(event.Request.ClientMetadata); tc != nil {
			return tc
		}
	}
	if tc := traceContextFromMetadata(cognito.CallerMetadata(ctx)); tc != nil {
		return tc
	}
	return &trace.Context{TraceID: fmt.Sprintf("%032x", newTraceSpanID())}
}

func traceContextFromMetadata(meta map[string]string) *trace.Context {
	if len(meta) == 0 {
		return nil
	}
	h := make(http.Header, len(meta))
	for k, v := range meta {
		h.Set(k, v)
	}
	return trace.ContextFromHeaders(h)
}

func cognitoClientContext(tc *trace.Context, spanID uint64) string {
	low, _ := strconv.ParseUint(tc.TraceID[16:], 16, 64)
	carrier := map[string]string{
		"x-datadog-trace-id":          strconv.FormatUint(low, 10),
		"x-datadog-parent-id":         strconv.FormatUint(spanID, 10),
		"x-datadog-sampling-priority": "1",
		"traceparent":                 fmt.Sprintf("00-%s-%016x-01", tc.TraceID, spanID),
	}
	if high := tc.TraceID[:16]; high != "0000000000000000" {
		carrier["x-datadog-tags"] = "_dd.p.tid=" + high
	}
	raw, _ := json.Marshal(map[string]any{"custom": map[string]any{"_datadog": carrier}})
	return base64.StdEncoding.EncodeToString(raw)
}

func newTraceSpanID() uint64 {
	var b [8]byte
	for {
		_, _ = rand.Read(b[:])
		if id := binary.BigEndian.Uint64(b[:]) & (1<<53 - 1); id != 0 {
			return id
		}
	}
}

func invokeCognitoTrigger(ctx context.Context, lambdaSvc *lambda.Service, functionArn string, payload []byte, clientContext string) ([]byte, error) {
	out, err := lambdaSvc.Invoke(ctx, &types.InvokeInput{
		FunctionName: functionArn, Payload: payload, InvocationType: "RequestResponse", ClientContext: clientContext,
	})
	if err != nil {
		return nil, err
	}
	if out.FunctionError != "" {
		var fnErr struct {
			ErrorMessage string `json:"errorMessage"`
		}
		if json.Unmarshal(out.Payload, &fnErr) == nil && fnErr.ErrorMessage != "" {
			return nil, errors.New(fnErr.ErrorMessage)
		}
		return nil, errors.New(out.FunctionError)
	}
	return out.Payload, nil
}

func cognitoTriggerTrace(functionArn string, payload []byte, started time.Time, duration time.Duration, err error, lambdaSpanID uint64, subSpans []trace.Span) *trace.Trace {
	var event struct {
		TriggerSource string `json:"triggerSource"`
		UserPoolID    string `json:"userPoolId"`
		UserName      string `json:"userName"`
		Version       string `json:"version"`
		CallerContext struct {
			ClientID string `json:"clientId"`
		} `json:"callerContext"`
	}
	_ = json.Unmarshal(payload, &event)

	fnName := functionArn
	if _, tail, ok := strings.Cut(functionArn, ":function:"); ok {
		fnName, _, _ = strings.Cut(tail, ":")
	}
	triggerName, _, _ := strings.Cut(event.TriggerSource, "_")
	if triggerName == "TokenGeneration" {
		triggerName = "PreTokenGeneration"
	}
	meta := map[string]string{"trigger": triggerName, "triggerSource": event.TriggerSource}
	for k, v := range map[string]string{"userPoolId": event.UserPoolID, "userName": event.UserName, "clientId": event.CallerContext.ClientID, "version": event.Version} {
		if v != "" {
			meta[k] = v
		}
	}
	status, spanStatus, lambdaMeta := 200, "ok", map[string]string{"functionArn": functionArn}
	if err != nil {
		status, spanStatus, meta["error"], lambdaMeta["error"] = 500, "error", err.Error(), err.Error()
	}
	poolName := event.UserPoolID
	if poolName == "" {
		poolName = "cognito"
	}
	ms, cognitoID, lambdaID := duration.Milliseconds(), "tarn:"+uuid.NewString(), strconv.FormatUint(lambdaSpanID, 10)
	spans := []trace.Span{
		{ID: cognitoID, Kind: "cognito", Name: poolName, StartedAt: &started, DurationMs: ms, Status: spanStatus, Meta: meta},
		{ID: lambdaID, ParentID: cognitoID, Kind: "lambda", Name: fnName, StartedAt: &started, DurationMs: ms, Status: spanStatus, Meta: lambdaMeta},
	}
	for _, sub := range subSpans {
		if sub.ParentID == "" {
			sub.ParentID = lambdaID
		}
		spans = append(spans, sub)
	}
	return &trace.Trace{ID: uuid.NewString()[:8], StartedAt: started, DurationMs: ms, Status: status, Spans: spans}
}
