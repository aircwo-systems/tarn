package api

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	adminhandler "github.com/aircwo-systems/tarn/internal/api/admin"
	apigatewayhandler "github.com/aircwo-systems/tarn/internal/api/apigateway"
	apigatewayv1handler "github.com/aircwo-systems/tarn/internal/api/apigatewayv1"
	dynamodbhandler "github.com/aircwo-systems/tarn/internal/api/dynamodb"
	eventbridgehandler "github.com/aircwo-systems/tarn/internal/api/eventbridge"
	eventsourcehandler "github.com/aircwo-systems/tarn/internal/api/eventsource"
	iamhandler "github.com/aircwo-systems/tarn/internal/api/iam"
	kmshandler "github.com/aircwo-systems/tarn/internal/api/kms"
	lambdahandler "github.com/aircwo-systems/tarn/internal/api/lambda"
	pipeshandler "github.com/aircwo-systems/tarn/internal/api/pipes"
	s3handler "github.com/aircwo-systems/tarn/internal/api/s3"
	secretshandler "github.com/aircwo-systems/tarn/internal/api/secrets"
	snshandler "github.com/aircwo-systems/tarn/internal/api/sns"
	sqshandler "github.com/aircwo-systems/tarn/internal/api/sqs"
	"github.com/aircwo-systems/tarn/internal/apigateway"
	"github.com/aircwo-systems/tarn/internal/apigatewayv1"
	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/dynamodb"
	"github.com/aircwo-systems/tarn/internal/eventbridge"
	"github.com/aircwo-systems/tarn/internal/eventsource"
	"github.com/aircwo-systems/tarn/internal/infrastructure"
	"github.com/aircwo-systems/tarn/internal/kms"
	"github.com/aircwo-systems/tarn/internal/lambda"
	"github.com/aircwo-systems/tarn/internal/logs"
	"github.com/aircwo-systems/tarn/internal/pipes"
	s3store "github.com/aircwo-systems/tarn/internal/s3"
	"github.com/aircwo-systems/tarn/internal/secrets"
	"github.com/aircwo-systems/tarn/internal/sns"
	"github.com/aircwo-systems/tarn/internal/sqs"
	"github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// newTestBundle builds a single-account AccountBundle from scratch for testing.
func newTestBundle(t *testing.T, cfg *config.Config) *AccountBundle {
	return newTestBundleWithTraces(t, cfg, nil)
}

func newTestBundleWithTraces(t *testing.T, cfg *config.Config, traceStore *trace.Store) *AccountBundle {
	t.Helper()

	store := lambda.NewStore(cfg)
	if err := store.Init(); err != nil {
		t.Fatalf("init lambda store: %v", err)
	}
	lambdaSvc := lambda.NewService(cfg, store, nil, nil, nil)
	gatewaySvc := apigateway.NewService(cfg, lambdaSvc, nil)
	gatewayV1Svc := apigatewayv1.NewService(cfg, lambdaSvc, nil)
	logsSvc := logs.NewService(cfg)
	sqsSvc := sqs.NewService(cfg)
	snsSvc := sns.NewService(cfg, sqsSvc, lambdaSvc)
	snsSvc.SetTraceStore(traceStore)
	sqsSvc.SetTraceStore(traceStore)
	dynamoSvc := dynamodb.NewService(cfg)
	secretsSvc := secrets.NewService(cfg)
	s3Svc := s3store.NewService(cfg)
	infraSvc := infrastructure.NewService("", false)
	esmStore := eventsource.NewStore(cfg)
	esmSvc := eventsource.NewService(cfg, esmStore, nil, nil, nil)
	ebStore := eventbridge.NewStore(cfg)
	ebSvc := eventbridge.NewService(cfg, ebStore, lambdaSvc)
	ebSvc.SetSQSSender(sqsSvc)
	if err := ebSvc.Init(); err != nil {
		t.Fatalf("init eventbridge service: %v", err)
	}
	pipesSvc := pipes.NewService(cfg, pipes.NewStore(cfg), dynamoSvc, ebSvc, lambdaSvc)
	pipesSvc.SetSQSSender(sqsSvc)
	pipesSvc.SetLogsService(logsSvc)
	pipesSvc.SetTraceStore(traceStore)
	if err := pipesSvc.Init(); err != nil {
		t.Fatalf("init pipes service: %v", err)
	}
	pipesSvc.Start()

	lh := lambdahandler.NewHandler(lambdaSvc, s3Svc)
	sh := secretshandler.NewHandler(cfg, secretsSvc)

	adminH := adminhandler.NewHandler(cfg, gatewaySvc, gatewayV1Svc, lambdaSvc, logsSvc, sqsSvc, snsSvc, dynamoSvc, secretsSvc, infraSvc, s3Svc, esmSvc, ebSvc, nil, traceStore)
	adminH.SetPipesService(pipesSvc)
	hs := &HandlerSet{
		APIGateway:   apigatewayhandler.NewHandler(gatewaySvc),
		APIGatewayV1: apigatewayv1handler.NewHandler(gatewayV1Svc),
		Lambda:       lh,
		S3:           s3handler.NewHandler(s3Svc),
		SQS:          sqshandler.NewHandler(sqsSvc),
		SNS:          snshandler.NewHandler(snsSvc),
		DynamoDB:     dynamodbhandler.NewHandler(dynamoSvc),
		Secrets:      sh,
		EventSource:  eventsourcehandler.NewHandler(esmSvc),
		EventBridge:  eventbridgehandler.NewHandler(ebSvc),
		Pipes:        pipeshandler.NewHandler(pipesSvc),
		IAM:          iamhandler.NewHandler(cfg.AccountID),
		KMS:          kmshandler.NewHandler(kms.NewService(cfg)),
		Admin:        adminH,
		Logs:         logsSvc,
	}
	return NewAccountBundle(hs, func() {
		pipesSvc.Stop()
		pipesSvc.Close()
	})
}

func newTestHTTPHandler(t *testing.T) http.Handler {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	return newTestHTTPHandlerWithConfig(t, cfg)
}

func newTestHTTPHandlerWithConfig(t *testing.T, cfg *config.Config) http.Handler {
	t.Helper()

	bundle := newTestBundle(t, cfg)
	registry := NewHandlerRegistry(func(accountID string) (*AccountBundle, error) {
		return bundle, nil
	})

	logsSvc := logs.NewService(cfg)
	s := NewServer(cfg, registry, logsSvc, nil)
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return s.withLogging(mux)
}

func TestServerTimeoutsAllowMaxLambdaDuration(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	s := NewServer(cfg, NewHandlerRegistry(nil), logs.NewService(cfg), nil)

	const maxLambdaInvoke = 15*time.Minute + time.Minute // function timeout + cold start
	if s.httpServer.WriteTimeout < maxLambdaInvoke {
		t.Fatalf("WriteTimeout %s cuts synchronous invokes shorter than %s", s.httpServer.WriteTimeout, maxLambdaInvoke)
	}
	if s.httpServer.ReadTimeout != 0 {
		t.Fatalf("ReadTimeout %s would cut large uploads; bound headers only", s.httpServer.ReadTimeout)
	}
	if s.httpServer.ReadHeaderTimeout == 0 {
		t.Fatal("ReadHeaderTimeout must be set")
	}
}

func TestNewServerRegistersRoutes(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()

	bundle := newTestBundle(t, cfg)
	registry := NewHandlerRegistry(func(accountID string) (*AccountBundle, error) {
		return bundle, nil
	})
	logsSvc := logs.NewService(cfg)
	s := NewServer(cfg, registry, logsSvc, nil)
	if s == nil {
		t.Fatal("NewServer returned nil")
	}

	mux := http.NewServeMux()
	s.registerRoutes(mux)
	handler := s.withLogging(mux)

	// create a lambda function via API so we can exercise both GET endpoints
	createBody := []byte(`{"FunctionName":"foo","Runtime":"nodejs20.x","Handler":"index.handler","Role":"arn:aws:iam::000000000000:role/test","Code":{"ZipFile":""}}`)
	createReq := httptest.NewRequest(http.MethodPost, "/2015-03-31/functions", bytes.NewReader(createBody))
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	createResp := createRec.Result()
	if createResp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(createResp.Body)
		t.Fatalf("create function status=%d body=%s", createResp.StatusCode, string(body))
	}

	// GET wrapper should include Configuration wrapper
	wrapperReq := httptest.NewRequest(http.MethodGet, "/2015-03-31/functions/foo", nil)
	wrapperRec := httptest.NewRecorder()
	handler.ServeHTTP(wrapperRec, wrapperReq)
	wrapperResp := wrapperRec.Result()
	if wrapperResp.StatusCode != http.StatusOK {
		t.Fatalf("wrapper GET status=%d", wrapperResp.StatusCode)
	}
	var wrapper struct {
		Configuration types.FunctionConfig `json:"Configuration"`
	}
	if err := json.NewDecoder(wrapperResp.Body).Decode(&wrapper); err != nil {
		t.Fatalf("decode wrapper response: %v", err)
	}
	if wrapper.Configuration.FunctionName != "foo" {
		t.Fatalf("unexpected wrapper config: %+v", wrapper.Configuration)
	}

	// GET configuration path should return the object directly (no wrapper)
	cfgReq := httptest.NewRequest(http.MethodGet, "/2015-03-31/functions/foo/configuration", nil)
	cfgRec := httptest.NewRecorder()
	handler.ServeHTTP(cfgRec, cfgReq)
	cfgResp := cfgRec.Result()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("configuration GET status=%d", cfgResp.StatusCode)
	}
	var cfg1 types.FunctionConfig
	if err := json.NewDecoder(cfgResp.Body).Decode(&cfg1); err != nil {
		t.Fatalf("decode configuration response: %v", err)
	}
	if cfg1.FunctionName != "foo" {
		t.Fatalf("unexpected config response: %+v", cfg1)
	}

	// verify state progression via the API: first fetch should be pending,
	// second fetch should be active
	cfgReq2 := httptest.NewRequest(http.MethodGet, "/2015-03-31/functions/foo/configuration", nil)
	cfgRec2 := httptest.NewRecorder()
	handler.ServeHTTP(cfgRec2, cfgReq2)
	cfgResp2 := cfgRec2.Result()
	if cfgResp2.StatusCode != http.StatusOK {
		t.Fatalf("second configuration GET status=%d", cfgResp2.StatusCode)
	}
	var cfg2 types.FunctionConfig
	if err := json.NewDecoder(cfgResp2.Body).Decode(&cfg2); err != nil {
		t.Fatalf("decode second configuration response: %v", err)
	}
	if cfg2.State != types.FunctionStateActive {
		t.Fatalf("expected state active after second fetch, got %s", cfg2.State)
	}

	// Code signing config lives under a different API date prefix; it must not
	// fall through to the S3 /{bucket}/{key...} routes (XML the SDK can't parse).
	cscRec := httptest.NewRecorder()
	handler.ServeHTTP(cscRec, httptest.NewRequest(http.MethodGet, "/2020-06-30/functions/foo/code-signing-config", nil))
	if cscRec.Code != http.StatusOK {
		t.Fatalf("code-signing-config GET status=%d body=%s", cscRec.Code, cscRec.Body.String())
	}
	var csc map[string]string
	if err := json.Unmarshal(cscRec.Body.Bytes(), &csc); err != nil {
		t.Fatalf("decode code-signing-config response: %v (body=%s)", err, cscRec.Body.String())
	}
	if csc["FunctionName"] != "foo" || csc["CodeSigningConfigArn"] != "" {
		t.Fatalf("unexpected code-signing-config response: %+v", csc)
	}

	for _, path := range []string{
		"/2020-06-30/functions/missing/code-signing-config",
		"/2024-08-31/functions/foo/recursion-config",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound || !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("GET %s: want JSON 404, got status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func newTestServerForEB(t *testing.T) http.Handler {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	return newTestHTTPHandlerWithConfig(t, cfg)
}

func TestEventBridgeProtocolDispatchSupportsNonRootPath(t *testing.T) {
	handler := newTestServerForEB(t)

	putBody := []byte(`{"Name":"rule-a","ScheduleExpression":"rate(1 minute)","State":"ENABLED"}`)
	putReq := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(putBody))
	putReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	putReq.Header.Set("X-Amz-Target", "AWSEvents.PutRule")
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("put rule via /events status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	disableBody := []byte(`{"Name":"rule-a","EventBusName":"default"}`)
	disableReq := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(disableBody))
	disableReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	disableReq.Header.Set("X-Amz-Target", "AWSEvents.DisableRule")
	disableRec := httptest.NewRecorder()
	handler.ServeHTTP(disableRec, disableReq)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("disable rule via /events status=%d body=%s", disableRec.Code, disableRec.Body.String())
	}

	describeBody := []byte(`{"Name":"rule-a"}`)
	describeReq := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(describeBody))
	describeReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	describeReq.Header.Set("X-Amz-Target", "AWSEvents.DescribeRule")
	describeRec := httptest.NewRecorder()
	handler.ServeHTTP(describeRec, describeReq)
	if describeRec.Code != http.StatusOK {
		t.Fatalf("describe rule via /events status=%d body=%s", describeRec.Code, describeRec.Body.String())
	}

	var describeResp struct {
		State string `json:"State"`
	}
	if err := json.NewDecoder(describeRec.Body).Decode(&describeResp); err != nil {
		t.Fatalf("decode describe response: %v", err)
	}
	if describeResp.State != types.EventBridgeRuleStateDisabled {
		t.Fatalf("expected disabled state, got %q", describeResp.State)
	}
}

// TestKMSProtocolDispatch guards Lambdas calling KMS through AWS_ENDPOINT_URL,
// which may use a non-root path. Before KMS existed these calls fell through
// to the SQS query handler and returned XML the SDK could not parse.
func TestKMSProtocolDispatch(t *testing.T) {
	handler := newTestServerForEB(t)

	for _, tc := range []struct{ path, target, body, wantType string }{
		{"/", "TrentService.Decrypt", `{"CiphertextBlob":"AAAA"}`, "InvalidCiphertextException"},
		{"/kms", "TrentService.Decrypt", `{"CiphertextBlob":"AAAA"}`, "InvalidCiphertextException"},
		{"/", "TrentService.Sign", `{}`, "UnsupportedOperationException"},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/x-amz-json-1.1")
		req.Header.Set("X-Amz-Target", tc.target)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s: status=%d body=%s", tc.target, tc.path, rec.Code, rec.Body.String())
		}
		var resp struct {
			Type string `json:"__type"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s %s: decode: %v (body=%s)", tc.target, tc.path, err, rec.Body.String())
		}
		if resp.Type != tc.wantType {
			t.Fatalf("%s %s: __type = %q, want %q", tc.target, tc.path, resp.Type, tc.wantType)
		}
	}
}

func TestRootDispatchServesUIForBrowserRequests(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.UIEnabled = true

	handler := newTestHTTPHandlerWithConfig(t, cfg)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("root ui status=%d body=%s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(strings.ToLower(body), "<!doctype html>") {
		t.Fatalf("expected html shell, got body=%q", body)
	}
	if contentType := rec.Header().Get("Content-Type"); !strings.Contains(contentType, "text/html") {
		t.Fatalf("content type = %q, want text/html", contentType)
	}
}

func TestRootDispatchServesReferencedUIAsset(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.UIEnabled = true

	handler := newTestHTTPHandlerWithConfig(t, cfg)

	rootReq := httptest.NewRequest(http.MethodGet, "/", nil)
	rootReq.Header.Set("Accept", "text/html,application/xhtml+xml")
	rootRec := httptest.NewRecorder()
	handler.ServeHTTP(rootRec, rootReq)
	if rootRec.Code != http.StatusOK {
		t.Fatalf("root ui status=%d body=%s", rootRec.Code, rootRec.Body.String())
	}

	const importPrefix = `import("`
	rootBody := rootRec.Body.String()
	importStart := strings.Index(rootBody, importPrefix)
	if importStart < 0 {
		// A checkout embeds only the placeholder shell; the dashboard's
		// assets are gitignored and embedded by make ui-build.
		t.Skip("dashboard is not built into this binary; run make ui-build")
	}
	assetStart := importStart + len(importPrefix)
	assetEnd := strings.Index(rootBody[assetStart:], `")`)
	if assetEnd < 0 {
		t.Fatalf("could not parse module asset from ui shell: %q", rootBody[assetStart:])
	}
	assetPath := rootBody[assetStart : assetStart+assetEnd]

	// A real shell whose _app assets were not embedded is a partial build: the
	// built 200.html was committed over the CI placeholder without the rest of
	// the output. That is what make ui-build's skip-worktree is there to prevent,
	// but if it happens anyway the dispatch is not what is broken, so skip
	// rather than fail. Checking the embedded FS is what keeps this from hiding
	// a genuine "asset present but served as the shell" regression.
	if _, err := fs.Stat(uiFS, "ui-dist"+assetPath); err != nil {
		t.Skipf("shell references %s but it is not embedded; run make ui-build", assetPath)
	}

	assetReq := httptest.NewRequest(http.MethodGet, assetPath, nil)
	assetRec := httptest.NewRecorder()
	handler.ServeHTTP(assetRec, assetReq)
	if assetRec.Code != http.StatusOK {
		t.Fatalf("ui asset %s status=%d body=%s", assetPath, assetRec.Code, assetRec.Body.String())
	}
	if contentType := assetRec.Header().Get("Content-Type"); !strings.Contains(contentType, "javascript") {
		t.Fatalf("ui asset %s content type=%q, body=%q", assetPath, contentType, assetRec.Body.String())
	}
	if strings.Contains(strings.ToLower(assetRec.Body.String()), "<!doctype html>") {
		t.Fatalf("ui asset %s unexpectedly served the html shell", assetPath)
	}
}

func TestRootDispatchKeepsS3ListBucketsForNonHTMLRequests(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.UIEnabled = true

	handler := newTestHTTPHandlerWithConfig(t, cfg)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "application/xml")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("root s3 status=%d body=%s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "<ListAllMyBucketsResult") {
		t.Fatalf("expected s3 xml response, got body=%q", body)
	}
}

func TestVirtualHostedStyleHeadBucketAtRoot(t *testing.T) {
	handler := newTestHTTPHandler(t)

	createReq := httptest.NewRequest(http.MethodPut, "/vh-bucket", nil)
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", createRec.Code, createRec.Body.String())
	}

	headReq := httptest.NewRequest(http.MethodHead, "/", nil)
	headReq.Host = "vh-bucket.localhost:4566"
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)

	if headRec.Code != http.StatusOK {
		t.Fatalf("head status=%d body=%s", headRec.Code, headRec.Body.String())
	}
	if region := headRec.Header().Get("x-amz-bucket-region"); region != "us-east-1" {
		t.Fatalf("bucket region=%q, want %q", region, "us-east-1")
	}
}

func TestEventBridgeProtocolDispatchSupportsTarnPrefixedPath(t *testing.T) {
	handler := newTestServerForEB(t)

	putBody := []byte(`{"Name":"rule-b","ScheduleExpression":"rate(1 minute)","State":"ENABLED"}`)
	putReq := httptest.NewRequest(http.MethodPost, "/_tarn", bytes.NewReader(putBody))
	putReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	putReq.Header.Set("X-Amz-Target", "AWSEvents.PutRule")
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("put rule via /_tarn status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	disableBody := []byte(`{"Name":"rule-b","EventBusName":"default"}`)
	disableReq := httptest.NewRequest(http.MethodPost, "/_tarn", bytes.NewReader(disableBody))
	disableReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	disableReq.Header.Set("X-Amz-Target", "AWSEvents.DisableRule")
	disableRec := httptest.NewRecorder()
	handler.ServeHTTP(disableRec, disableReq)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("disable rule via /_tarn status=%d body=%s", disableRec.Code, disableRec.Body.String())
	}
}

func TestEventBridgeProtocolDispatchSupportsTarnEventsPath(t *testing.T) {
	handler := newTestServerForEB(t)

	putBody := []byte(`{"Name":"rule-c","ScheduleExpression":"rate(1 minute)","State":"ENABLED"}`)
	putReq := httptest.NewRequest(http.MethodPost, "/_tarn/events", bytes.NewReader(putBody))
	putReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	putReq.Header.Set("X-Amz-Target", "AWSEvents.PutRule")
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("put rule via /_tarn/events status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	disableBody := []byte(`{"Name":"rule-c","EventBusName":"default"}`)
	disableReq := httptest.NewRequest(http.MethodPost, "/_tarn/events", bytes.NewReader(disableBody))
	disableReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	disableReq.Header.Set("X-Amz-Target", "AWSEvents.DisableRule")
	disableRec := httptest.NewRecorder()
	handler.ServeHTTP(disableRec, disableReq)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("disable rule via /_tarn/events status=%d body=%s", disableRec.Code, disableRec.Body.String())
	}

	describeBody := []byte(`{"Name":"rule-c"}`)
	describeReq := httptest.NewRequest(http.MethodPost, "/_tarn/events", bytes.NewReader(describeBody))
	describeReq.Header.Set("Content-Type", "application/x-amz-json-1.1")
	describeReq.Header.Set("X-Amz-Target", "AWSEvents.DescribeRule")
	describeRec := httptest.NewRecorder()
	handler.ServeHTTP(describeRec, describeReq)
	if describeRec.Code != http.StatusOK {
		t.Fatalf("describe rule via /_tarn/events status=%d body=%s", describeRec.Code, describeRec.Body.String())
	}

	var describeResp struct {
		State string `json:"State"`
	}
	if err := json.NewDecoder(describeRec.Body).Decode(&describeResp); err != nil {
		t.Fatalf("decode describe response: %v", err)
	}
	if describeResp.State != types.EventBridgeRuleStateDisabled {
		t.Fatalf("expected disabled state, got %q", describeResp.State)
	}
}

func TestSNSProtocolDispatchRoutesUnknownActionByVersionOnRoot(t *testing.T) {
	handler := newTestHTTPHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("Action=ConfirmSubscription&Version=2010-03-31"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<ConfirmSubscriptionResponse") {
		t.Fatalf("expected sns response body, got: %s", body)
	}
	if !strings.Contains(body, `http://sns.amazonaws.com/doc/2010-03-31/`) {
		t.Fatalf("expected sns namespace, got: %s", body)
	}
}

func TestSNSProtocolDispatchRoutesUnknownActionByVersionOnNonRootPath(t *testing.T) {
	handler := newTestHTTPHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/custom-endpoint", strings.NewReader("Action=ConfirmSubscription&Version=2010-03-31"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<ConfirmSubscriptionResponse") {
		t.Fatalf("expected sns response body, got: %s", body)
	}
	if !strings.Contains(body, `http://sns.amazonaws.com/doc/2010-03-31/`) {
		t.Fatalf("expected sns namespace, got: %s", body)
	}
}

// TestRequestLogsAreAccountSpecific verifies that the request-logging middleware
// records each request into the resolved account's own logs service, so logs do
// not leak across accounts. A 12-digit AKID selects the account; absent auth
// falls back to the default account.
func TestRequestLogsAreAccountSpecific(t *testing.T) {
	base := config.Default()
	base.DataDir = t.TempDir()

	const other = "111111111111"
	if base.AccountID == other {
		t.Fatalf("test assumes default account differs from %s", other)
	}

	// One bundle per account, each with its own logs service.
	bundles := map[string]*AccountBundle{}
	registry := NewHandlerRegistry(func(accountID string) (*AccountBundle, error) {
		if b, ok := bundles[accountID]; ok {
			return b, nil
		}
		acctCfg := base.ForAccount(accountID)
		if err := acctCfg.EnsureDataDir(); err != nil {
			return nil, err
		}
		b := newTestBundle(t, acctCfg)
		bundles[accountID] = b
		return b, nil
	})

	srv := NewServer(base, registry, logs.NewService(base), nil)
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	h := srv.withLogging(mux)

	// Request authenticated as the non-default account.
	reqOther := httptest.NewRequest(http.MethodGet, "/path-other", nil)
	reqOther.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+other+"/20240101/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=x")
	h.ServeHTTP(httptest.NewRecorder(), reqOther)

	// Request with no auth -> default account.
	reqDefault := httptest.NewRequest(http.MethodGet, "/path-default", nil)
	h.ServeHTTP(httptest.NewRecorder(), reqDefault)

	otherBundle, ok := bundles[other]
	if !ok {
		t.Fatalf("no bundle created for %s", other)
	}
	defaultBundle, ok := bundles[base.AccountID]
	if !ok {
		t.Fatalf("no bundle created for default account")
	}

	otherLogs := otherBundle.Handlers().Logs
	defaultLogs := defaultBundle.Handlers().Logs
	if otherLogs == nil || defaultLogs == nil {
		t.Fatal("each account bundle must have a logs service")
	}
	if otherLogs == defaultLogs {
		t.Fatal("accounts must not share a logs service")
	}

	otherEvents, _, _ := otherLogs.GetLogEvents("/tarn/api", nil)
	defaultEvents, _, _ := defaultLogs.GetLogEvents("/tarn/api", nil)

	if len(otherEvents) != 1 {
		t.Fatalf("%s /tarn/api event count = %d, want 1", other, len(otherEvents))
	}
	if len(defaultEvents) != 1 {
		t.Fatalf("default /tarn/api event count = %d, want 1", len(defaultEvents))
	}
	if !strings.Contains(otherEvents[0].Message, "/path-other") {
		t.Fatalf("%s log = %q, want it to mention /path-other", other, otherEvents[0].Message)
	}
	if !strings.Contains(defaultEvents[0].Message, "/path-default") {
		t.Fatalf("default log = %q, want it to mention /path-default", defaultEvents[0].Message)
	}
	// Cross-check: neither account recorded the other's request.
	if strings.Contains(otherEvents[0].Message, "/path-default") {
		t.Fatalf("%s log leaked the default account's request", other)
	}
	if strings.Contains(defaultEvents[0].Message, "/path-other") {
		t.Fatal("default account log leaked the other account's request")
	}
}
