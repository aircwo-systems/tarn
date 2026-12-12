package test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSQSLargeBatchRetriesOnFreshLambdaAfterTimeout(t *testing.T) {
	const batchSize = 1000
	name := fmt.Sprintf("e2e-sqs-large-timeout-%d", time.Now().UnixNano())
	accountID := os.Getenv("TARN_ACCOUNT_ID")
	if accountID == "" {
		accountID = "000000000000"
	}
	queueURL := endpoint + "/" + accountID + "/" + name
	sqsRequest(t, url.Values{
		"Action":            {"CreateQueue"},
		"QueueName":         {name},
		"Attribute.1.Name":  {"VisibilityTimeout"},
		"Attribute.1.Value": {"6"},
	})
	t.Cleanup(func() {
		sqsRequest(t, url.Values{"Action": {"DeleteQueue"}, "QueueUrl": {queueURL}})
	})

	for i := 0; i < batchSize; i += 10 {
		params := url.Values{"Action": {"SendMessageBatch"}, "QueueUrl": {queueURL}}
		for j := 1; j <= 10; j++ {
			entry := fmt.Sprintf("SendMessageBatchRequestEntry.%d.", j)
			params.Set(entry+"Id", fmt.Sprint(j))
			params.Set(entry+"MessageBody", fmt.Sprint(i+j))
		}
		sqsRequest(t, params)
	}

	handler := `
const fs = require("node:fs");
exports.handler = async ({ Records }) => {
  if (Records.length !== 1000 || new Set(Records.map(r => r.body)).size !== 1000) {
    throw new Error("expected all 1000 records in one invoke");
  }
  const attempts = new Set(Records.map(r => r.attributes.ApproximateReceiveCount));
  if (attempts.size !== 1) throw new Error("inconsistent receive counts");
  if (attempts.has("1")) {
    fs.writeFileSync("/tmp/first-attempt", "timed out");
    console.log("first attempt received all 1000 records");
    await new Promise(resolve => setTimeout(resolve, 30000));
  } else {
    if (!attempts.has("2")) throw new Error("retry used an extra receive attempt");
    if (fs.existsSync("/tmp/first-attempt")) throw new Error("reused timed-out environment");
    console.log("fresh environment received all 1000 records");
  }
  return {};
};`
	zipData := createZip(t, map[string]string{"index.js": handler})
	create, err := json.Marshal(map[string]any{
		"FunctionName":  name,
		"Runtime":       "nodejs20.x",
		"Architectures": []string{testLambdaArchitecture},
		"Handler":       "index.handler",
		"Role":          "arn:aws:iam::" + accountID + ":role/test",
		"Timeout":       2,
		"MemorySize":    512,
		"Code":          map[string]string{"ZipFile": base64.StdEncoding.EncodeToString(zipData)},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(endpoint+"/2015-03-31/functions", "application/json", bytes.NewReader(create))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create Lambda returned HTTP %d", resp.StatusCode)
	}
	t.Cleanup(func() { deleteBatchRecoveryResource(t, "/2015-03-31/functions/"+name) })

	mapping := fmt.Sprintf(`{"FunctionName":%q,"EventSourceArn":%q,"BatchSize":%d,"MaximumBatchingWindowInSeconds":1}`,
		name, "arn:aws:sqs:us-east-1:"+accountID+":"+name, batchSize)
	resp, err = http.Post(endpoint+"/2015-03-31/event-source-mappings", "application/json", strings.NewReader(mapping))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create mapping returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		BatchSize int
		UUID      string
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.UUID == "" {
		t.Fatalf("mapping response=%+v, error=%v", result, err)
	}
	t.Cleanup(func() { deleteBatchRecoveryResource(t, "/2015-03-31/event-source-mappings/"+result.UUID) })
	if result.BatchSize != batchSize {
		t.Fatalf("mapping BatchSize=%d, want %d", result.BatchSize, batchSize)
	}

	var stats struct {
		Queues []struct {
			Name           string
			ProcessedCount int64
		}
	}
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); {
		resp, err = http.Get(endpoint + "/_tarn/admin/overview")
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(resp.Body).Decode(&stats)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, queue := range stats.Queues {
			if queue.Name == name && queue.ProcessedCount == batchSize {
				assertLargeBatchRecoveryLogs(t, name)
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("expected exactly %d successful acknowledgements, got %+v", batchSize, stats.Queues)
}

func deleteBatchRecoveryResource(t *testing.T, path string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, endpoint+path, nil)
	if err != nil {
		t.Error(err)
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("delete %s returned HTTP %d", path, resp.StatusCode)
	}
}

func assertLargeBatchRecoveryLogs(t *testing.T, name string) {
	t.Helper()
	resp, err := http.Get(endpoint + "/_tarn/admin/logs/events/" + url.PathEscape("/aws/lambda/"+name) + "?limit=100")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var logs struct {
		Events []struct{ Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&logs); err != nil {
		t.Fatal(err)
	}
	var started, recovered bool
	for _, event := range logs.Events {
		started = started || strings.Contains(event.Message, "first attempt received all 1000 records")
		recovered = recovered || strings.Contains(event.Message, "fresh environment received all 1000 records")
	}
	if !started || !recovered {
		t.Fatalf("expected the first invocation and fresh retry in CloudWatch logs, got %+v", logs.Events)
	}
}
