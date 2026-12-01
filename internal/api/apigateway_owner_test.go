package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// restCall sends a REST API management or invoke request, signed as accountID
// when it is set.
func (h *accountHarness) restCall(method, path, accountID, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if accountID != "" {
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accountID+"/20260930/eu-west-2/apigateway/aws4_request, SignedHeaders=host, Signature=0")
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

// mockRESTAPI creates a deployed REST API in accountID whose GET / answers 200.
func (h *accountHarness) mockRESTAPI(accountID string) string {
	h.t.Helper()
	var api struct {
		ID             string `json:"id"`
		RootResourceID string `json:"rootResourceId"`
	}
	rec := h.restCall(http.MethodPost, "/restapis", accountID, `{"name":"owned"}`)
	if err := json.Unmarshal(rec.Body.Bytes(), &api); err != nil || api.ID == "" {
		h.t.Fatalf("create api: %d %s", rec.Code, rec.Body.String())
	}
	base := "/restapis/" + api.ID + "/resources/" + api.RootResourceID + "/methods/GET"
	for _, step := range []struct{ path, body string }{
		{base, `{"authorizationType":"NONE"}`},
		{base + "/integration", `{"type":"MOCK","requestTemplates":{"application/json":"{\"statusCode\": 200}"}}`},
		{base + "/responses/200", `{}`},
		{base + "/integration/responses/200", `{"responseTemplates":{"application/json":"{\"owner\":\"` + accountID + `\"}"}}`},
	} {
		if rec := h.restCall(http.MethodPut, step.path, accountID, step.body); rec.Code >= 300 {
			h.t.Fatalf("PUT %s: %d %s", step.path, rec.Code, rec.Body.String())
		}
	}
	if rec := h.restCall(http.MethodPost, "/restapis/"+api.ID+"/deployments", accountID, `{"stageName":"dev"}`); rec.Code >= 300 {
		h.t.Fatalf("deploy: %d %s", rec.Code, rec.Body.String())
	}
	return api.ID
}

func TestRESTInvokeWithoutAnAccountKeyReachesTheAPIsOwner(t *testing.T) {
	h := newAccountHarness(t)
	id := h.mockRESTAPI(otherAccount)

	rec := h.restCall(http.MethodGet, "/_aws/execute-api/"+id+"/dev", "", "")

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), otherAccount) {
		t.Fatalf("unsigned invoke: %d %s, want 200 from account %s", rec.Code, rec.Body.String(), otherAccount)
	}
}

func TestRESTInvokeWithAnotherAccountsKeyStaysIsolated(t *testing.T) {
	h := newAccountHarness(t)
	id := h.mockRESTAPI(otherAccount)

	rec := h.restCall(http.MethodGet, "/_aws/execute-api/"+id+"/dev", "222222222222", "")

	if rec.Code == http.StatusOK {
		t.Fatalf("a 12-digit key reached another account's API: %s", rec.Body.String())
	}
}

func TestRESTInvokeWithoutAnAccountKeyIsLoggedInTheAPIsOwner(t *testing.T) {
	h := newAccountHarness(t)
	id := h.mockRESTAPI(otherAccount)

	h.restCall(http.MethodGet, "/_aws/execute-api/"+id+"/dev?probe=owner-log", "", "")

	owner := h.registry.get(otherAccount)
	if owner == nil || owner.Logs == nil {
		t.Fatal("owner account has no logs service")
	}
	events, _, _ := owner.Logs.GetLogEvents("/tarn/api", nil)
	found := false
	for _, e := range events {
		if strings.Contains(e.Message, "/_aws/execute-api/"+id+"/dev") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the invoke's /tarn/api line is not in account %s", otherAccount)
	}
}
