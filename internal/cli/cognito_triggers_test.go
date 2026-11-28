package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aircwo-systems/tarn/internal/cognito"
	"github.com/aircwo-systems/tarn/internal/trace"
)

func TestCognitoTriggerTrace(t *testing.T) {
	payload := []byte(`{"version":"1","userPoolId":"eu-west-2_abc","userName":"ana","triggerSource":"UserMigration_Authentication",
		"callerContext":{"clientId":"client1"},"request":{"password":"Secret-123"}}`)
	sub := []trace.Span{{Kind: "secrets", Name: "legacy-db", Status: "ok"}}
	tr := cognitoTriggerTrace("arn:aws:lambda:eu-west-2:000000000000:function:migrate:live", payload, time.Now(), 42*time.Millisecond, nil, 77, sub)

	if tr.Status != 200 || tr.DurationMs != 42 || len(tr.Spans) != 3 {
		t.Fatalf("trace %+v", tr)
	}
	cog, fn, secret := tr.Spans[0], tr.Spans[1], tr.Spans[2]
	if cog.Kind != "cognito" || cog.Name != "eu-west-2_abc" || cog.Meta["trigger"] != "UserMigration" ||
		cog.Meta["triggerSource"] != "UserMigration_Authentication" || cog.Meta["userName"] != "ana" || cog.Meta["clientId"] != "client1" {
		t.Fatalf("cognito span %+v", cog)
	}
	if fn.Kind != "lambda" || fn.Name != "migrate" || fn.Status != "ok" {
		t.Fatalf("lambda span %+v", fn)
	}
	// The function's calls sit under its lambda span, which the function's
	// own spans parent on by ID.
	if cog.ID == "" || cog.ParentID != "" || fn.ID != "77" || fn.ParentID != cog.ID || secret.Name != "legacy-db" || secret.ParentID != "77" {
		t.Fatalf("span tree %+v", tr.Spans)
	}
	for _, s := range tr.Spans {
		for _, v := range s.Meta {
			if strings.Contains(v, "Secret-123") {
				t.Fatalf("password leaked into span %+v", s)
			}
		}
	}

	failed := cognitoTriggerTrace("pre-token", []byte(`{"triggerSource":"TokenGeneration_Authentication"}`), time.Now(), 0, errors.New("boom"), 1, nil)
	if failed.Status != 500 || failed.Spans[0].Status != "error" || failed.Spans[1].Meta["error"] != "boom" ||
		failed.Spans[0].Meta["trigger"] != "PreTokenGeneration" || failed.Spans[1].Name != "pre-token" {
		t.Fatalf("failed trace %+v", failed)
	}
}

const (
	callerTraceID = "dd:000000000000:000000000000000000009a2d80cce82c"
	// 0x10f025000ae2 == 18623598955234: the caller's span ID.
	callerMeta = `{"traceparent":"00-000000000000000000009a2d80cce82c-000010f025000ae2-01","correlationId":"169520225118252"}`
)

// callerStore holds the caller's span, as its tracer exports it to the
// Datadog intake.
func callerStore(t *testing.T) *trace.Store {
	t.Helper()
	store := trace.NewStore()
	start := time.Now().Add(-time.Second)
	if err := store.Merge(&trace.Trace{
		ID: callerTraceID, AccountID: "000000000000",
		Spans: []trace.Span{{ID: "18623598955234", Kind: "service", Name: "cognito.initiate_auth", StartedAt: &start, DurationNs: int64(time.Second), Status: "ok"}},
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func recordTrigger(store *trace.Store, ctx context.Context, payload string, lambdaSpanID uint64) *trace.Context {
	tc := cognitoTriggerContext(ctx, []byte(payload))
	tr := cognitoTriggerTrace("arn:aws:lambda:eu-west-2:000000000000:function:fn", []byte(payload), time.Now(), 30*time.Millisecond, nil, lambdaSpanID, nil)
	recordCognitoTrigger(store, "000000000000", tc, tr, 30*time.Millisecond)
	return tc
}

func TestCognitoTriggerJoinsCallerTrace(t *testing.T) {
	cases := map[string]struct {
		ctx     context.Context
		payload string
	}{
		// UserMigration: the event carries the caller's ClientMetadata.
		"event metadata": {context.Background(), `{"triggerSource":"UserMigration_Authentication","request":{"password":"x","clientMetadata":` + callerMeta + `}}`},
		// Pre token generation on InitiateAuth: AWS sends empty clientMetadata,
		// but the API call had the caller's.
		"call metadata": {withMeta(t, callerMeta), `{"triggerSource":"TokenGeneration_Authentication","request":{"clientMetadata":{}}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store := callerStore(t)
			recordTrigger(store, tc.ctx, tc.payload, 99)

			got := store.FindByCorrelation("000000000000", "169520225118252")
			if got == nil || got.ID != callerTraceID {
				t.Fatal("trigger not joined to the caller trace")
			}
			byKind := map[string]trace.Span{}
			for _, s := range got.Spans {
				byKind[s.Kind] = s
			}
			cog, fn := byKind["cognito"], byKind["lambda"]
			if cog.ParentID != "18623598955234" || fn.ID != "99" || fn.ParentID != cog.ID || cog.DurationNs != int64(30*time.Millisecond) {
				t.Fatalf("spans %+v", got.Spans)
			}
			if n := len(store.Recent(10)); n != 1 {
				t.Fatalf("want one trace, got %d", n)
			}
		})
	}
}

func withMeta(t *testing.T, raw string) context.Context {
	t.Helper()
	var meta map[string]string
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatal(err)
	}
	return cognito.WithCallerMetadata(context.Background(), meta)
}

// Without a caller context a run starts its own trace, which the function's
// spans join through the client context.
func TestCognitoTriggerWithoutContextStartsTrace(t *testing.T) {
	store := trace.NewStore()
	payloads := []string{
		`{"triggerSource":"TokenGeneration_Authentication","request":{"clientMetadata":{}}}`,
		`{"triggerSource":"UserMigration_Authentication","request":{"clientMetadata":{"traceparent":"not-a-traceparent"}}}`,
	}
	var contexts []*trace.Context
	for i, payload := range payloads {
		contexts = append(contexts, recordTrigger(store, context.Background(), payload, uint64(i+1)))
	}
	recent := store.Recent(10)
	if len(recent) != 2 || contexts[0].TraceID == contexts[1].TraceID {
		t.Fatalf("want two separate traces, got %d", len(recent))
	}

	// The function reports a span under the lambda span it was handed.
	tc := contexts[0]
	carrier := clientContextCarrier(t, cognitoClientContext(tc, 1))
	parent := trace.ContextFromHeaders(carrier)
	if parent == nil || parent.TraceID != tc.TraceID || parent.ParentID != "1" {
		t.Fatalf("client context %v gives %+v", carrier, parent)
	}
	start := time.Now()
	if err := store.Merge(&trace.Trace{ID: tc.ID("000000000000"), AccountID: "000000000000", Spans: []trace.Span{
		{ID: "500", ParentID: parent.ParentID, Kind: "service", Name: "cognito.pre_token_generation", StartedAt: &start, DurationNs: 1, Status: "ok"},
	}}); err != nil {
		t.Fatal(err)
	}
	var got *trace.Trace
	for _, r := range store.Recent(10) {
		if r.ID == tc.ID("000000000000") {
			got = r
		}
	}
	if got == nil || len(got.Spans) != 3 {
		t.Fatalf("function span not joined: %+v", got)
	}
	for _, s := range got.Spans {
		if s.Kind == "cognito" && s.ParentID != "" {
			t.Fatalf("trigger span should be the root: %+v", s)
		}
	}
}

func TestCognitoClientContextKeepsHighTraceBits(t *testing.T) {
	tc := &trace.Context{TraceID: "0123456789abcdef00000000000000ff"}
	carrier := clientContextCarrier(t, cognitoClientContext(tc, 0x10))
	if carrier.Get("x-datadog-trace-id") != "255" || carrier.Get("x-datadog-tags") != "_dd.p.tid=0123456789abcdef" ||
		carrier.Get("traceparent") != "00-0123456789abcdef00000000000000ff-0000000000000010-01" {
		t.Fatalf("carrier %v", carrier)
	}
	if got := trace.ContextFromHeaders(carrier); got == nil || got.TraceID != tc.TraceID || got.ParentID != "16" {
		t.Fatalf("round trip %+v", got)
	}
}

func clientContextCarrier(t *testing.T, encoded string) http.Header {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var cc struct {
		Custom struct {
			Datadog map[string]string `json:"_datadog"`
		} `json:"custom"`
	}
	if err := json.Unmarshal(raw, &cc); err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for k, v := range cc.Custom.Datadog {
		h.Set(k, v)
	}
	return h
}
