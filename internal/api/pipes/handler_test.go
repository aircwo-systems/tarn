package pipes

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/dynamodb"
	"github.com/aircwo-systems/tarn/internal/eventbridge"
	pipessvc "github.com/aircwo-systems/tarn/internal/pipes"
)

func newTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	db := dynamodb.NewStore(cfg)
	eb := eventbridge.NewService(cfg, eventbridge.NewStore(cfg), nil)
	svc := pipessvc.NewService(cfg, pipessvc.NewStore(cfg), db, eb, nil)
	h := NewHandler(svc)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/pipes", h.ListPipes)
	mux.HandleFunc("POST /v1/pipes/{Name}", h.CreatePipe)
	mux.HandleFunc("GET /v1/pipes/{Name}", h.DescribePipe)
	mux.HandleFunc("PUT /v1/pipes/{Name}", h.UpdatePipe)
	mux.HandleFunc("DELETE /v1/pipes/{Name}", h.DeletePipe)
	mux.HandleFunc("POST /v1/pipes/{Name}/start", h.StartPipe)
	mux.HandleFunc("POST /v1/pipes/{Name}/stop", h.StopPipe)
	mux.HandleFunc("GET /tags/{resource...}", h.Tags)
	mux.HandleFunc("POST /tags/{resource...}", h.Tags)
	mux.HandleFunc("DELETE /tags/{resource...}", h.Tags)
	return mux
}

func doReq(t *testing.T, mux *http.ServeMux, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestPipesRESTJSONLifecycleAndTags(t *testing.T) {
	mux := newTestMux(t)
	streamARN := "arn:aws:dynamodb:us-east-1:000000000000:table/orders/stream/2026-12-15T00:00:00.000"
	busARN := "arn:aws:events:us-east-1:000000000000:event-bus/default"

	// CreatePipe
	w := doReq(t, mux, http.MethodPost, "/v1/pipes/orders-pipe", map[string]any{
		"Description": "Orders CDC pipe",
		"RoleArn":     "arn:aws:iam::000000000000:role/pipe-role",
		"Source":      streamARN,
		"SourceParameters": map[string]any{
			"DynamoDBStreamParameters": map[string]any{
				"StartingPosition": "LATEST",
				"BatchSize":        5,
			},
			"FilterCriteria": map[string]any{
				"Filters": []map[string]any{{"Pattern": `{"eventName":["INSERT"]}`}},
			},
		},
		"Target": busARN,
		"TargetParameters": map[string]any{
			"EventBridgeEventBusParameters": map[string]any{
				"Source":     "com.shop.orders",
				"DetailType": "OrderCreated",
			},
		},
		"Tags": map[string]string{"team": "core"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("CreatePipe status = %d, body = %s", w.Code, w.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode CreatePipe: %v", err)
	}
	arn, _ := created["Arn"].(string)
	if arn != "arn:aws:pipes:us-east-1:000000000000:pipe/orders-pipe" {
		t.Fatalf("Arn = %q", arn)
	}
	if _, ok := created["CreationTime"].(float64); !ok {
		t.Fatalf("CreationTime should be epoch float64, got %T", created["CreationTime"])
	}
	if created["CurrentState"] != "RUNNING" || created["DesiredState"] != "RUNNING" {
		t.Fatalf("state = %+v", created)
	}

	// Duplicate CreatePipe returns 409 ConflictException
	dup := doReq(t, mux, http.MethodPost, "/v1/pipes/orders-pipe", map[string]any{
		"RoleArn": "arn:aws:iam::000000000000:role/pipe-role",
		"Source":  streamARN,
		"SourceParameters": map[string]any{
			"DynamoDBStreamParameters": map[string]any{"StartingPosition": "LATEST"},
		},
		"Target": busARN,
	})
	if dup.Code != http.StatusConflict || dup.Header().Get("x-amzn-errortype") != "ConflictException" {
		t.Fatalf("duplicate CreatePipe = %d header=%q body=%s", dup.Code, dup.Header().Get("x-amzn-errortype"), dup.Body.String())
	}

	// DescribePipe
	w = doReq(t, mux, http.MethodGet, "/v1/pipes/orders-pipe", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("DescribePipe status = %d", w.Code)
	}
	var desc map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &desc)
	if desc["Description"] != "Orders CDC pipe" {
		t.Fatalf("Description = %v", desc["Description"])
	}
	if _, leaked := desc["lastStreamSequence"]; leaked {
		t.Fatal("internal runtime field leaked in DescribePipe")
	}

	// StopPipe -> StartPipe
	w = doReq(t, mux, http.MethodPost, "/v1/pipes/orders-pipe/stop", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("StopPipe status = %d", w.Code)
	}
	var stopped map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &stopped)
	if stopped["CurrentState"] != "STOPPED" {
		t.Fatalf("StopPipe state = %v", stopped["CurrentState"])
	}

	// ListPipes with DesiredState filter
	w = doReq(t, mux, http.MethodGet, "/v1/pipes?NamePrefix=orders&DesiredState=STOPPED", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("ListPipes status = %d", w.Code)
	}
	var listed struct {
		Pipes []map[string]any `json:"Pipes"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listed)
	if len(listed.Pipes) != 1 || listed.Pipes[0]["Name"] != "orders-pipe" {
		t.Fatalf("ListPipes = %+v", listed.Pipes)
	}

	// UpdatePipe
	w = doReq(t, mux, http.MethodPut, "/v1/pipes/orders-pipe", map[string]any{
		"Description":  "Updated CDC pipe",
		"DesiredState": "RUNNING",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("UpdatePipe status = %d body=%s", w.Code, w.Body.String())
	}

	// Tags: POST -> GET -> DELETE (lowercase "tags" per AWS Pipes REST-JSON spec)
	escapedARN := url.PathEscape(arn)
	w = doReq(t, mux, http.MethodPost, "/tags/"+escapedARN, map[string]any{"tags": map[string]string{"env": "local"}})
	if w.Code != http.StatusOK {
		t.Fatalf("TagResource status = %d body=%s", w.Code, w.Body.String())
	}
	w = doReq(t, mux, http.MethodGet, "/tags/"+escapedARN, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("ListTagsForResource status = %d", w.Code)
	}
	var tagResp struct {
		Tags map[string]string `json:"tags"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &tagResp)
	if tagResp.Tags["team"] != "core" || tagResp.Tags["env"] != "local" {
		t.Fatalf("tags = %+v", tagResp.Tags)
	}
	w = doReq(t, mux, http.MethodDelete, "/tags/"+escapedARN+"?tagKeys=team", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("UntagResource status = %d", w.Code)
	}
	w = doReq(t, mux, http.MethodGet, "/tags/"+escapedARN, nil)
	var tagRespAfter struct {
		Tags map[string]string `json:"tags"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &tagRespAfter)
	if _, exists := tagRespAfter.Tags["team"]; exists || tagRespAfter.Tags["env"] != "local" {
		t.Fatalf("tags after untag = %+v", tagRespAfter.Tags)
	}

	// DeletePipe -> DescribePipe returns 404 NotFoundException
	w = doReq(t, mux, http.MethodDelete, "/v1/pipes/orders-pipe", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("DeletePipe status = %d", w.Code)
	}
	w = doReq(t, mux, http.MethodGet, "/v1/pipes/orders-pipe", nil)
	if w.Code != http.StatusNotFound || w.Header().Get("x-amzn-errortype") != "NotFoundException" {
		t.Fatalf("missing DescribePipe = %d header=%q", w.Code, w.Header().Get("x-amzn-errortype"))
	}
}

func TestCreatePipeValidationErrors(t *testing.T) {
	mux := newTestMux(t)
	w := doReq(t, mux, http.MethodPost, "/v1/pipes/bad-source", map[string]any{
		"RoleArn": "arn:aws:iam::000000000000:role/pipe-role",
		"Source":  "arn:aws:kinesis:us-east-1:000000000000:stream/unsupported",
		"Target":  "arn:aws:events:us-east-1:000000000000:event-bus/default",
	})
	if w.Code != http.StatusBadRequest || w.Header().Get("x-amzn-errortype") != "ValidationException" {
		t.Fatalf("expected 400 ValidationException, got %d header=%q body=%s", w.Code, w.Header().Get("x-amzn-errortype"), w.Body.String())
	}
}
