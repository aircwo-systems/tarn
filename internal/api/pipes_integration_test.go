package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestServerPipesRoutingAndDynamoDBToEventBridge(t *testing.T) {
	handler := newTestHTTPHandler(t)

	// 1. Health reports "pipes"
	hw := httptest.NewRecorder()
	handler.ServeHTTP(hw, httptest.NewRequest(http.MethodGet, "/_tarn/health", nil))
	if hw.Code != http.StatusOK || !strings.Contains(hw.Body.String(), `"pipes"`) {
		t.Fatalf("health = %d %s", hw.Code, hw.Body.String())
	}

	// 2. Create DynamoDB table with stream via DynamoDB JSON protocol
	postAWS := func(target string, payload any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/x-amz-json-1.0")
		req.Header.Set("X-Amz-Target", target)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	tw := postAWS("DynamoDB_20120810.CreateTable", map[string]any{
		"TableName":            "pipe-orders",
		"BillingMode":          "PAY_PER_REQUEST",
		"KeySchema":            []map[string]any{{"AttributeName": "id", "KeyType": "HASH"}},
		"AttributeDefinitions": []map[string]any{{"AttributeName": "id", "AttributeType": "S"}},
		"StreamSpecification":  map[string]any{"StreamEnabled": true, "StreamViewType": "NEW_AND_OLD_IMAGES"},
	})
	if tw.Code != http.StatusOK {
		t.Fatalf("CreateTable = %d %s", tw.Code, tw.Body.String())
	}
	var tableResp struct {
		TableDescription struct {
			LatestStreamArn string `json:"LatestStreamArn"`
		} `json:"TableDescription"`
	}
	_ = json.Unmarshal(tw.Body.Bytes(), &tableResp)
	streamARN := tableResp.TableDescription.LatestStreamArn
	if streamARN == "" {
		t.Fatal("expected LatestStreamArn")
	}

	// 3. Create SQS queue + EventBridge custom bus + rule -> SQS target
	qw := postAWS("AmazonSQS.CreateQueue", map[string]any{"QueueName": "pipe-out"})
	if qw.Code != http.StatusOK {
		t.Fatalf("CreateQueue = %d %s", qw.Code, qw.Body.String())
	}
	var qResp struct {
		QueueUrl string `json:"QueueUrl"`
	}
	_ = json.Unmarshal(qw.Body.Bytes(), &qResp)

	bw := postAWS("AWSEvents.CreateEventBus", map[string]any{"Name": "cdc-bus"})
	if bw.Code != http.StatusOK {
		t.Fatalf("CreateEventBus = %d %s", bw.Code, bw.Body.String())
	}
	var busResp struct {
		EventBusArn string `json:"EventBusArn"`
	}
	_ = json.Unmarshal(bw.Body.Bytes(), &busResp)

	if rw := postAWS("AWSEvents.PutRule", map[string]any{
		"Name":         "cdc-rule",
		"EventBusName": "cdc-bus",
		"EventPattern": `{"source":["com.tarn.cdc"]}`,
		"State":        "ENABLED",
	}); rw.Code != http.StatusOK {
		t.Fatalf("PutRule = %d %s", rw.Code, rw.Body.String())
	}
	if ptw := postAWS("AWSEvents.PutTargets", map[string]any{
		"Rule":         "cdc-rule",
		"EventBusName": "cdc-bus",
		"Targets":      []map[string]any{{"Id": "t1", "Arn": "arn:aws:sqs:us-east-1:000000000000:pipe-out"}},
	}); ptw.Code != http.StatusOK {
		t.Fatalf("PutTargets = %d %s", ptw.Code, ptw.Body.String())
	}

	// 4. Create Pipe via REST-JSON POST /v1/pipes/cdc-pipe
	pipeBody, _ := json.Marshal(map[string]any{
		"RoleArn": "arn:aws:iam::000000000000:role/pipe",
		"Source":  streamARN,
		"SourceParameters": map[string]any{
			"DynamoDBStreamParameters": map[string]any{"StartingPosition": "TRIM_HORIZON", "BatchSize": 1},
		},
		"Target": busResp.EventBusArn,
		"TargetParameters": map[string]any{
			"EventBridgeEventBusParameters": map[string]any{"Source": "com.tarn.cdc", "DetailType": "OrderChanged"},
			"InputTemplate":                 `{"orderId":"<$.dynamodb.NewImage.id.S>","op":"<$.eventName>"}`,
		},
	})
	pw := httptest.NewRecorder()
	handler.ServeHTTP(pw, httptest.NewRequest(http.MethodPost, "/v1/pipes/cdc-pipe", bytes.NewReader(pipeBody)))
	if pw.Code != http.StatusOK {
		t.Fatalf("CreatePipe = %d %s", pw.Code, pw.Body.String())
	}
	var pipeResp struct {
		Arn string `json:"Arn"`
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &pipeResp)

	// 5. Verify /tags/{resourceArn} routes :pipes: ARNs to Pipes handler
	tagPath := "/tags/" + url.PathEscape(pipeResp.Arn)
	tagW := httptest.NewRecorder()
	handler.ServeHTTP(tagW, httptest.NewRequest(http.MethodPost, tagPath, strings.NewReader(`{"tags":{"app":"cdc"}}`)))
	if tagW.Code != http.StatusOK {
		t.Fatalf("TagResource = %d %s", tagW.Code, tagW.Body.String())
	}
	getTagW := httptest.NewRecorder()
	handler.ServeHTTP(getTagW, httptest.NewRequest(http.MethodGet, tagPath, nil))
	if getTagW.Code != http.StatusOK || !strings.Contains(getTagW.Body.String(), `"app":"cdc"`) {
		t.Fatalf("ListTags = %d %s", getTagW.Code, getTagW.Body.String())
	}

	// 6. Write DynamoDB item and verify it flows DDB -> Pipe -> EventBridge Bus -> Rule -> SQS
	if iw := postAWS("DynamoDB_20120810.PutItem", map[string]any{
		"TableName": "pipe-orders",
		"Item":      map[string]any{"id": map[string]any{"S": "ord-999"}},
	}); iw.Code != http.StatusOK {
		t.Fatalf("PutItem = %d %s", iw.Code, iw.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	var gotBody string
	for time.Now().Before(deadline) {
		rw := postAWS("AmazonSQS.ReceiveMessage", map[string]any{"QueueUrl": qResp.QueueUrl, "MaxNumberOfMessages": 1})
		var msgs struct {
			Messages []struct {
				Body string `json:"Body"`
			} `json:"Messages"`
		}
		_ = json.Unmarshal(rw.Body.Bytes(), &msgs)
		if len(msgs.Messages) > 0 {
			gotBody = msgs.Messages[0].Body
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(gotBody, `"orderId":"ord-999"`) || !strings.Contains(gotBody, `"op":"INSERT"`) {
		t.Fatalf("expected transformed event in SQS, got %q", gotBody)
	}

	// 7. Verify Admin overview exposes eventBridgePipes and topology connections
	ovW := httptest.NewRecorder()
	handler.ServeHTTP(ovW, httptest.NewRequest(http.MethodGet, "/_tarn/admin/overview", nil))
	if ovW.Code != http.StatusOK {
		t.Fatalf("overview = %d %s", ovW.Code, ovW.Body.String())
	}
	ovBody := ovW.Body.String()
	for _, want := range []string{`"eventBridgePipes"`, `"cdc-pipe"`, `"dynamodb-pipe"`, `"pipe-eventbridge"`} {
		if !strings.Contains(ovBody, want) {
			t.Fatalf("overview missing %s: %s", want, ovBody)
		}
	}
}
