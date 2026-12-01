package apigatewayv1

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aircwo-systems/tarn/internal/apigateway"
	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type seenRequest struct {
	method, path, query string
	headers             http.Header
	body                string
}

// newProxyAPI builds a REST API with ANY /admin/{proxy+} proxied to backend,
// an API key required on it, and a usage plan holding key "admin-frontend-key-0001".
func newProxyAPI(t *testing.T, backend string, params map[string]string, settings IntegrationSettings) (*Service, string) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false
	gw := apigateway.NewService(cfg, nil, nil)
	svc := NewService(cfg, nil, nil)
	svc.SetHTTPProxy(gw.ForwardProxyCall)

	api, err := svc.CreateAPI("admin", "", nil, &types.RestEndpointConfiguration{Types: []string{"PRIVATE"}})
	if err != nil {
		t.Fatalf("create api: %v", err)
	}
	admin, err := svc.CreateResource(api.ID, api.RootResourceID, "admin")
	if err != nil {
		t.Fatalf("create resource: %v", err)
	}
	proxy, err := svc.CreateResource(api.ID, admin.ID, "{proxy+}")
	if err != nil {
		t.Fatalf("create proxy resource: %v", err)
	}
	if _, err := svc.PutMethod(api.ID, proxy.ID, "ANY", "NONE", map[string]bool{"method.request.path.proxy": true}, MethodSettings{APIKeyRequired: true}); err != nil {
		t.Fatalf("put method: %v", err)
	}
	if params == nil {
		params = map[string]string{"integration.request.path.proxy": "method.request.path.proxy"}
	}
	if _, err := svc.PutIntegration(api.ID, proxy.ID, "ANY", "HTTP_PROXY", "ANY", backend+"/admin/{proxy}", params, nil, settings); err != nil {
		t.Fatalf("put integration: %v", err)
	}
	if _, err := svc.CreateDeployment(api.ID, "", "v1"); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	enabled := true
	key, err := svc.CreateAPIKey(CreateAPIKeyInput{Name: "admin-frontend", Value: "admin-frontend-key-0001", Enabled: &enabled})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	plan, err := svc.CreateUsagePlan(CreateUsagePlanInput{Name: "admin", APIStages: []APIStage{{APIID: api.ID, Stage: "v1"}}})
	if err != nil {
		t.Fatalf("create plan: %v", err)
	}
	if _, err := svc.CreateUsagePlanKey(plan.ID, CreateUsagePlanKeyInput{KeyID: key.ID, KeyType: "API_KEY"}); err != nil {
		t.Fatalf("add key to plan: %v", err)
	}
	return svc, api.ID
}

func recordingBackend(t *testing.T, seen *seenRequest) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*seen = seenRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, headers: r.Header.Clone(), body: string(body)}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func invokeAdmin(t *testing.T, svc *Service, apiID, method, path, rawQuery string, headers http.Header, body string) *InvokeOutput {
	t.Helper()
	query, _ := url.ParseQuery(rawQuery)
	out, err := svc.Invoke(context.Background(), &InvokeInput{
		APIID: apiID, Stage: "v1", Method: method, Path: path, RawQuery: rawQuery, Query: query,
		Headers: headers, RemoteAddr: "10.0.0.5:4000", Body: []byte(body),
	})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	return out
}

func TestHTTPProxyRejectsCallsWithoutAValidAPIKey(t *testing.T) {
	var seen seenRequest
	backend := recordingBackend(t, &seen)
	svc, apiID := newProxyAPI(t, backend.URL, nil, IntegrationSettings{})

	for name, key := range map[string]string{"missing": "", "wrong": "not-the-key-000000000"} {
		headers := http.Header{}
		if key != "" {
			headers.Set("x-api-key", key)
		}
		out := invokeAdmin(t, svc, apiID, http.MethodGet, "/admin/candidates", "", headers, "")
		if out.StatusCode != http.StatusForbidden {
			t.Errorf("%s key: status %d, want 403", name, out.StatusCode)
		}
	}
	if seen.method != "" {
		t.Errorf("backend was called without a valid key: %+v", seen)
	}
}

func TestHTTPProxyForwardsTheRequestWhenTheKeyIsValid(t *testing.T) {
	var seen seenRequest
	backend := recordingBackend(t, &seen)
	params := map[string]string{
		"integration.request.path.proxy":       "method.request.path.proxy",
		"integration.request.header.X-Gateway": "'bsa-admin'",
	}
	svc, apiID := newProxyAPI(t, backend.URL, params, IntegrationSettings{})

	headers := http.Header{}
	headers.Set("x-api-key", "admin-frontend-key-0001")
	headers.Set("Authorization", "Bearer staff-token")
	headers.Set("X-Correlation-Id", "corr-0001")
	out := invokeAdmin(t, svc, apiID, http.MethodPost, "/admin/candidates/abc/actions/DISABLE", "dry=1", headers, `{"reasonCode":"FRAUD"}`)

	if out.StatusCode != http.StatusAccepted || string(out.Body) != `{"ok":true}` {
		t.Fatalf("response %d %s, want 202 from the backend", out.StatusCode, out.Body)
	}
	got := map[string]string{
		"method": seen.method, "path": seen.path, "query": seen.query, "body": seen.body,
		"authorization": seen.headers.Get("Authorization"), "apiKey": seen.headers.Get("X-Api-Key"),
		"correlation": seen.headers.Get("X-Correlation-Id"), "mapped": seen.headers.Get("X-Gateway"),
		"forwardedFor": seen.headers.Get("X-Forwarded-For"),
	}
	want := map[string]string{
		"method": "POST", "path": "/admin/candidates/abc/actions/DISABLE", "query": "dry=1", "body": `{"reasonCode":"FRAUD"}`,
		"authorization": "Bearer staff-token", "apiKey": "admin-frontend-key-0001",
		"correlation": "corr-0001", "mapped": "bsa-admin", "forwardedFor": "10.0.0.5",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
}

func TestHTTPProxyReturns504WhenTheBackendIsSlowerThanTheTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	svc, apiID := newProxyAPI(t, slow.URL, nil, IntegrationSettings{TimeoutInMillis: 100})

	headers := http.Header{}
	headers.Set("x-api-key", "admin-frontend-key-0001")
	out := invokeAdmin(t, svc, apiID, http.MethodGet, "/admin/candidates", "", headers, "")

	if out.StatusCode != http.StatusGatewayTimeout {
		t.Errorf("status %d, want 504", out.StatusCode)
	}
}

func TestPutIntegrationRejectsInvalidHTTPProxySettings(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false
	svc := NewService(cfg, nil, nil)
	api, _ := svc.CreateAPI("admin", "", nil)
	res, _ := svc.CreateResource(api.ID, api.RootResourceID, "{proxy+}")
	if _, err := svc.PutMethod(api.ID, res.ID, "ANY", "NONE", nil); err != nil {
		t.Fatalf("put method: %v", err)
	}
	pathMapping := map[string]string{"integration.request.path.proxy": "method.request.path.proxy"}

	cases := []struct {
		name     string
		uri      string
		params   map[string]string
		settings IntegrationSettings
		wantErr  string
	}{
		{"unmapped uri variable", "http://backend/{proxy}", nil, IntegrationSettings{}, "no integration.request.path.proxy mapping"},
		{"vpc link", "http://backend/{proxy}", pathMapping, IntegrationSettings{ConnectionType: "VPC_LINK"}, "VPC_LINK"},
		{"timeout too long", "http://backend/{proxy}", pathMapping, IntegrationSettings{TimeoutInMillis: 30_000}, "timeoutInMillis"},
		{"relative uri", "/backend/{proxy}", pathMapping, IntegrationSettings{}, "absolute"},
		{"bad mapping", "http://backend/x", map[string]string{"integration.request.body": "'x'"}, IntegrationSettings{}, "invalid mapping expression"},
	}
	for _, tc := range cases {
		_, err := svc.PutIntegration(api.ID, res.ID, "ANY", "HTTP_PROXY", "ANY", tc.uri, tc.params, nil, tc.settings)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestMatchResourceGreedyProxy(t *testing.T) {
	resources := []*types.RestResource{
		{ID: "root", Path: "/"},
		{ID: "admin", Path: "/admin"},
		{ID: "proxy", Path: "/admin/{proxy+}"},
		{ID: "health", Path: "/admin/health"},
	}
	cases := map[string]struct{ id, proxy string }{
		"/admin/candidates/abc/actions/DISABLE": {"proxy", "candidates/abc/actions/DISABLE"},
		"/admin/candidates":                     {"proxy", "candidates"},
		"/admin/health":                         {"health", ""},
		"/admin":                                {"admin", ""},
	}
	for path, want := range cases {
		res, params := matchResource(resources, path)
		if res == nil || res.ID != want.id || params["proxy"] != want.proxy {
			t.Errorf("%s: got %v %v, want %s proxy=%q", path, res, params, want.id, want.proxy)
		}
	}
}
