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

// cognitoTriggerInvoker runs Cognito Lambda triggers on this account's Lambda
// service and records each run as a trace: a cognito span for the trigger
// event, the lambda span, and whatever the function called while it ran.
//
// A run joins the caller's distributed trace when the API call that fired it
// carried a trace context in its ClientMetadata, even for triggers whose event
// AWS sends without ClientMetadata. Otherwise the run starts a trace of its
// own. Either way the function gets the trace context in its client context
// (context.clientContext.custom._datadog, as Datadog's Lambda library reads
// it), so the spans it reports nest under the lambda span.
// Pools reference triggers by ARN; Invoke takes the function name.
func cognitoTriggerInvoker(lambdaSvc *lambda.Service, traces *trace.Store, collector *trace.Collector, accountID string) cognito.TriggerInvoker {
	return func(ctx context.Context, functionArn string, payload []byte) ([]byte, error) {
		tc := cognitoTriggerContext(ctx, payload)
		lambdaSpanID := newTraceSpanID()
		started := time.Now()
		inv := collector.Begin()
		out, err := invokeCognitoTrigger(ctx, lambdaSvc, functionArn, payload, cognitoClientContext(tc, lambdaSpanID))
		duration := time.Since(started)
		inv.Finish(func(subSpans []trace.Span) {
			recordCognitoTrigger(traces, accountID, tc, cognitoTriggerTrace(functionArn, payload, started, duration, err, lambdaSpanID, subSpans), duration)
		})
		return out, err
	}
}

// recordCognitoTrigger stores a trigger run's trace under tc: the caller's
// trace, or a fresh one the function's own spans can join.
func recordCognitoTrigger(traces *trace.Store, accountID string, tc *trace.Context, t *trace.Trace, duration time.Duration) {
	if traces == nil {
		return
	}
	// Joined spans keep their real timing in the waterfall.
	for i := range t.Spans[:2] {
		t.Spans[i].DurationNs = duration.Nanoseconds()
	}
	traces.RecordJoined(tc, accountID, t)
}

// cognitoTriggerContext is the trace a trigger run belongs to: the caller's,
// or a new one.
func cognitoTriggerContext(ctx context.Context, payload []byte) *trace.Context {
	if tc := cognitoTriggerParent(ctx, payload); tc != nil {
		return tc
	}
	return &trace.Context{TraceID: fmt.Sprintf("%032x", newTraceSpanID())}
}

// cognitoTriggerParent reads a caller's trace context, a W3C traceparent or
// Datadog x-datadog-* keys, from the event's request.clientMetadata, or else
// from the ClientMetadata of the API call that fired the trigger. AWS sends
// ClientMetadata only to some triggers; the call's copy is never added to the
// event and only places Tarn's own spans.
func cognitoTriggerParent(ctx context.Context, payload []byte) *trace.Context {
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
	return traceContextFromMetadata(cognito.CallerMetadata(ctx))
}

func traceContextFromMetadata(meta map[string]string) *trace.Context {
	if len(meta) == 0 {
		return nil
	}
	headers := make(http.Header, len(meta))
	for k, v := range meta {
		headers.Set(k, v)
	}
	return trace.ContextFromHeaders(headers)
}

// cognitoClientContext is the base64 client context that hands the function
// its parent span: Datadog text-map keys under custom._datadog, plus a W3C
// traceparent. Cognito sends no client context in AWS; a function that reads
// none keeps working unchanged.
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

// newTraceSpanID returns a random nonzero ID below 2^53, so JavaScript
// tracers can hold it as a number without losing precision.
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
		FunctionName:   functionArn,
		Payload:        payload,
		InvocationType: "RequestResponse",
		ClientContext:  clientContext,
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

// cognitoTriggerTrace builds the trace for one trigger run from the event
// Cognito sent. Only the event's envelope is read: request fields such as a
// UserMigration password never reach the trace.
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

	meta := map[string]string{"trigger": cognitoTriggerName(event.TriggerSource), "triggerSource": event.TriggerSource}
	for k, v := range map[string]string{"userPoolId": event.UserPoolID, "userName": event.UserName, "clientId": event.CallerContext.ClientID, "version": event.Version} {
		if v != "" {
			meta[k] = v
		}
	}
	status, spanStatus := 200, "ok"
	lambdaMeta := map[string]string{"functionArn": functionArn}
	if err != nil {
		status, spanStatus = 500, "error"
		meta["error"] = err.Error()
		lambdaMeta["error"] = err.Error()
	}
	poolName := event.UserPoolID
	if poolName == "" {
		poolName = "cognito"
	}
	ms := duration.Milliseconds()
	// Explicit IDs keep the tree: the function's calls sit under its lambda
	// span, and spans the function reports parent on lambdaSpanID.
	cognitoID, lambdaID := "tarn:"+uuid.NewString(), strconv.FormatUint(lambdaSpanID, 10)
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
	return &trace.Trace{
		ID:         uuid.NewString()[:8],
		StartedAt:  started,
		DurationMs: ms,
		Status:     status,
		Spans:      spans,
	}
}

// cognitoTriggerName maps a triggerSource to its LambdaConfig member: the
// part before the first underscore, except for token generation.
func cognitoTriggerName(source string) string {
	prefix, _, _ := strings.Cut(source, "_")
	if prefix == "TokenGeneration" {
		return "PreTokenGeneration"
	}
	return prefix
}
