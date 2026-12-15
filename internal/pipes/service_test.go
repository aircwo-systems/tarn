package pipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/dynamodb"
	"github.com/aircwo-systems/tarn/internal/eventbridge"
	logssvc "github.com/aircwo-systems/tarn/internal/logs"
	"github.com/aircwo-systems/tarn/internal/sqs"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

func testConfig(t *testing.T, persist bool) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = persist
	return cfg
}

func createStreamTable(t *testing.T, db *dynamodb.Store, tableName string) string {
	t.Helper()
	desc, err := db.CreateTable(&types.DynamoDBTable{
		TableName:            tableName,
		KeySchema:            []types.DynamoDBKeySchemaElement{{AttributeName: "pk", KeyType: "HASH"}},
		AttributeDefinitions: []types.DynamoDBAttributeDefinition{{AttributeName: "pk", AttributeType: "S"}},
		StreamSpecification:  &types.DynamoDBStreamSpecification{StreamEnabled: true, StreamViewType: "NEW_AND_OLD_IMAGES"},
	})
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	if desc.LatestStreamArn == "" {
		t.Fatal("expected LatestStreamArn")
	}
	return desc.LatestStreamArn
}

func putOrderItem(t *testing.T, db *dynamodb.Store, table, id, status string) {
	t.Helper()
	_, err := db.PutItem(&dynamodb.WriteInput{
		TableName: table,
		Item: map[string]any{
			"pk":     map[string]any{"S": id},
			"status": map[string]any{"S": status},
		},
	})
	if err != nil {
		t.Fatalf("PutItem(%s): %v", id, err)
	}
}

func intPtr(v int) *int { return &v }

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestTemplateAndDynamicFields(t *testing.T) {
	ev := []byte(`{"eventID":"1","eventName":"INSERT","dynamodb":{"NewImage":{"pk":{"S":"ord-42"},"total":{"N":"99.5"}}}}`)
	ts := time.Date(2026, 12, 15, 21, 0, 0, 0, time.UTC)
	ctx := templateContext{
		PipeArn:       "arn:aws:pipes:us-east-1:000000000000:pipe/orders-pipe",
		PipeName:      "orders-pipe",
		TargetArn:     "arn:aws:events:us-east-1:000000000000:event-bus/orders",
		IngestionTime: ts,
	}

	tmpl := `{"pipe":"<aws.pipes.pipe-name>","arn":"<aws.pipes.pipe-arn>","at":"<aws.pipes.event.ingestion-time>","id":"<$.dynamodb.NewImage.pk.S>","missing":"<$.dynamodb.OldImage.pk.S>","missingRaw":<$.dynamodb.OldImage>,"image":<$.dynamodb.NewImage>,"raw":<aws.pipes.event.json>}`
	rendered, err := renderInputTemplate(tmpl, ev, ctx)
	if err != nil {
		t.Fatalf("renderInputTemplate: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(rendered), &got); err != nil {
		t.Fatalf("rendered JSON invalid: %v\n%s", err, rendered)
	}
	if got["pipe"] != "orders-pipe" || got["id"] != "ord-42" || got["missing"] != "" || got["missingRaw"] != nil {
		t.Fatalf("unexpected rendered map: %+v", got)
	}
	if got["at"] != "2026-12-15T21:00:00Z" {
		t.Fatalf("at = %v", got["at"])
	}
	if img, ok := got["image"].(map[string]any); !ok || img["pk"] == nil {
		t.Fatalf("image = %+v", got["image"])
	}
	if raw, ok := got["raw"].(map[string]any); !ok || raw["eventName"] != "INSERT" {
		t.Fatalf("raw = %+v", got["raw"])
	}

	if s := resolveDynamicField("$.dynamodb.NewImage.pk.S", ev, ctx); s != "ord-42" {
		t.Fatalf("dynamic path = %q, want ord-42", s)
	}
	if s := resolveDynamicField("<aws.pipes.pipe-arn>", ev, ctx); s != ctx.PipeArn {
		t.Fatalf("reserved var = %q, want %q", s, ctx.PipeArn)
	}
}

func TestDynamoDBStreamToEventBusEndToEnd(t *testing.T) {
	cfg := testConfig(t, false)
	db := dynamodb.NewStore(cfg)
	eb := eventbridge.NewService(cfg, eventbridge.NewStore(cfg), nil)
	sqsSvc := sqs.NewService(cfg)
	logs := logssvc.NewService(cfg)
	traces := tracesvc.NewStore()
	defer traces.Close()

	eb.SetSQSSender(sqsSvc)
	eb.Start()
	defer eb.Stop()

	// Create custom event bus, target SQS queue, and EventBridge rule forwarding to SQS.
	bus, err := eb.CreateEventBus("orders-bus", "", nil)
	if err != nil {
		t.Fatalf("CreateEventBus: %v", err)
	}
	q, err := sqsSvc.CreateQueue("orders-events", nil, nil)
	if err != nil {
		t.Fatalf("CreateQueue: %v", err)
	}
	if _, err := eb.PutRule("on-paid-order", "", `{"source":["com.shop.orders"],"detail-type":["OrderINSERT"]}`, "ENABLED", "", "orders-bus"); err != nil {
		t.Fatalf("PutRule: %v", err)
	}
	if _, err := eb.PutTargets("on-paid-order", "orders-bus", []types.EventBridgeTarget{{ID: "q1", Arn: q.QueueArn}}); err != nil {
		t.Fatalf("PutTargets: %v", err)
	}

	streamARN := createStreamTable(t, db, "orders")

	svc := NewService(cfg, NewStore(cfg), db, eb, nil)
	svc.SetSQSSender(sqsSvc)
	svc.SetLogsService(logs)
	svc.SetTraceStore(traces)
	svc.Start()
	defer svc.Stop()

	_, err = svc.CreatePipe(CreatePipeInput{
		Name:    "orders-ddb-to-bus",
		RoleArn: "arn:aws:iam::000000000000:role/pipe-role",
		Source:  streamARN,
		SourceParameters: &types.PipeSourceParameters{
			FilterCriteria: &types.FilterCriteria{
				Filters: []types.FilterCriteriaFilter{
					{Pattern: `{"eventName":["INSERT"],"dynamodb":{"NewImage":{"status":{"S":["PAID"]}}}}`},
				},
			},
			DynamoDBStreamParameters: &types.PipeSourceDynamoDBStreamParameters{
				StartingPosition: "TRIM_HORIZON",
				BatchSize:        intPtr(5),
			},
		},
		Target: bus.Arn,
		TargetParameters: &types.PipeTargetParameters{
			EventBridgeEventBusParameters: &types.PipeTargetEventBridgeEventBusParameters{
				Source:     "com.shop.orders",
				DetailType: "Order<$.eventName>",
				Resources:  []string{"<aws.pipes.pipe-arn>"},
			},
			InputTemplate: `{"orderId":"<$.dynamodb.NewImage.pk.S>","status":"<$.dynamodb.NewImage.status.S>","pipe":"<aws.pipes.pipe-name>"}`,
		},
		LogConfiguration: &types.PipeLogConfiguration{
			Level: "INFO",
			CloudwatchLogsLogDestination: &types.PipeCloudwatchLogsLogDestination{
				LogGroupArn: "arn:aws:logs:us-east-1:000000000000:log-group:/aws/pipes/orders:*",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreatePipe: %v", err)
	}

	// Write one filtered-out item (PENDING) and one matching item (PAID).
	putOrderItem(t, db, "orders", "ord-pending", "PENDING")
	putOrderItem(t, db, "orders", "ord-paid", "PAID")

	var received []*types.SQSMessage
	waitFor(t, 3*time.Second, func() bool {
		msgs, _ := sqsSvc.ReceiveMessage("orders-events", 10, 30, 0)
		received = append(received, msgs...)
		return len(received) >= 1
	}, "EventBridge rule to deliver transformed event to SQS")

	if len(received) != 1 {
		t.Fatalf("got %d SQS messages, want 1", len(received))
	}
	var ebEvent struct {
		Source     string         `json:"source"`
		DetailType string         `json:"detail-type"`
		Resources  []string       `json:"resources"`
		Detail     map[string]any `json:"detail"`
	}
	if err := json.Unmarshal([]byte(received[0].Body), &ebEvent); err != nil {
		t.Fatalf("unmarshal EventBridge event: %v", err)
	}
	if ebEvent.Source != "com.shop.orders" || ebEvent.DetailType != "OrderINSERT" {
		t.Fatalf("envelope = %+v", ebEvent)
	}
	if ebEvent.Detail["orderId"] != "ord-paid" || ebEvent.Detail["status"] != "PAID" || ebEvent.Detail["pipe"] != "orders-ddb-to-bus" {
		t.Fatalf("detail = %+v", ebEvent.Detail)
	}
	if len(ebEvent.Resources) != 1 || !strings.HasSuffix(ebEvent.Resources[0], ":pipe/orders-ddb-to-bus") {
		t.Fatalf("resources = %+v", ebEvent.Resources)
	}

	// Verify runtime metrics, trace, and CloudWatch log (poller records these right after PutEvents returns).
	waitFor(t, 2*time.Second, func() bool {
		p, err := svc.DescribePipe("orders-ddb-to-bus")
		if err != nil || p.DeliveredCount < 1 {
			return false
		}
		evs, _, _ := logs.GetLogEvents("/aws/pipes/orders", nil)
		return len(traces.Recent(10)) > 0 && len(evs) > 0
	}, "pipe metrics, trace, and CloudWatch log")

	p, err := svc.DescribePipe("orders-ddb-to-bus")
	if err != nil {
		t.Fatalf("DescribePipe: %v", err)
	}
	if p.ReceivedCount != 2 || p.FilteredCount != 1 || p.DeliveredCount != 1 {
		t.Fatalf("counts = received:%d filtered:%d delivered:%d", p.ReceivedCount, p.FilteredCount, p.DeliveredCount)
	}
}

func TestStartingPositionLatestSkipsExistingRecords(t *testing.T) {
	cfg := testConfig(t, false)
	db := dynamodb.NewStore(cfg)
	streamARN := createStreamTable(t, db, "items")
	putOrderItem(t, db, "items", "before-pipe", "PAID")

	var mu sync.Mutex
	var entries []types.PutEventsEntry
	putter := &capturePutter{fn: func(in []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error) {
		mu.Lock()
		entries = append(entries, in...)
		mu.Unlock()
		return make([]types.PutEventsResultEntry, len(in)), 0, nil
	}}

	svc := NewService(cfg, NewStore(cfg), db, putter, nil)
	svc.Start()
	defer svc.Stop()

	_, err := svc.CreatePipe(CreatePipeInput{
		Name:    "latest-pipe",
		RoleArn: "arn:aws:iam::000000000000:role/pipe-role",
		Source:  streamARN,
		SourceParameters: &types.PipeSourceParameters{
			DynamoDBStreamParameters: &types.PipeSourceDynamoDBStreamParameters{StartingPosition: "LATEST"},
		},
		Target: "arn:aws:events:us-east-1:000000000000:event-bus/default",
	})
	if err != nil {
		t.Fatalf("CreatePipe: %v", err)
	}

	putOrderItem(t, db, "items", "after-pipe", "PAID")

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(entries) >= 1
	}, "LATEST pipe delivery")

	mu.Lock()
	defer mu.Unlock()
	if len(entries) != 1 {
		t.Fatalf("delivered %d entries, want 1", len(entries))
	}
	if !strings.Contains(entries[0].Detail, "after-pipe") || strings.Contains(entries[0].Detail, "before-pipe") {
		t.Fatalf("unexpected detail: %s", entries[0].Detail)
	}
	if entries[0].Source != "Pipe latest-pipe" || entries[0].DetailType != defaultDDBEventDetailType {
		t.Fatalf("defaults = source:%q detailType:%q", entries[0].Source, entries[0].DetailType)
	}
}

func TestLambdaEnrichmentAndBatchChunking(t *testing.T) {
	cfg := testConfig(t, false)
	db := dynamodb.NewStore(cfg)
	streamARN := createStreamTable(t, db, "bulk")

	var mu sync.Mutex
	var calls []int
	var details []string
	putter := &capturePutter{fn: func(in []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error) {
		mu.Lock()
		calls = append(calls, len(in))
		for _, e := range in {
			details = append(details, e.Detail)
		}
		mu.Unlock()
		return make([]types.PutEventsResultEntry, len(in)), 0, nil
	}}

	// Enrichment doubles each matching record unless pk == "drop-me".
	enricher := &fakeLambda{fn: func(_ context.Context, in *types.InvokeInput) (*types.InvokeOutput, error) {
		var recs []map[string]any
		if err := json.Unmarshal(in.Payload, &recs); err != nil {
			return nil, err
		}
		var out []map[string]any
		for _, r := range recs {
			ddb := r["dynamodb"].(map[string]any)
			pk := ddb["NewImage"].(map[string]any)["pk"].(map[string]any)["S"].(string)
			if pk == "drop-me" {
				continue
			}
			out = append(out, map[string]any{"id": pk, "enriched": true})
		}
		b, _ := json.Marshal(out)
		return &types.InvokeOutput{StatusCode: 200, Payload: b}, nil
	}}

	// Pre-populate 13 records (12 kept + 1 dropped) to test >10 PutEvents chunking.
	for i := range 12 {
		putOrderItem(t, db, "bulk", fmt.Sprintf("rec-%02d", i), "OK")
	}
	putOrderItem(t, db, "bulk", "drop-me", "OK")

	svc := NewService(cfg, NewStore(cfg), db, putter, enricher)
	svc.Start()
	defer svc.Stop()

	_, err := svc.CreatePipe(CreatePipeInput{
		Name:       "bulk-enriched",
		RoleArn:    "arn:aws:iam::000000000000:role/pipe-role",
		Source:     streamARN,
		Enrichment: "arn:aws:lambda:us-east-1:000000000000:function:enrich-fn",
		SourceParameters: &types.PipeSourceParameters{
			DynamoDBStreamParameters: &types.PipeSourceDynamoDBStreamParameters{
				StartingPosition: "TRIM_HORIZON",
				BatchSize:        intPtr(25),
			},
		},
		Target: "arn:aws:events:us-east-1:000000000000:event-bus/default",
	})
	if err != nil {
		t.Fatalf("CreatePipe: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(details) >= 12
	}, "12 enriched events delivered")

	mu.Lock()
	defer mu.Unlock()
	if len(details) != 12 {
		t.Fatalf("got %d details, want 12", len(details))
	}
	if len(calls) < 2 || calls[0] != 10 || calls[1] != 2 {
		t.Fatalf("PutEvents chunk sizes = %v, want [10 2]", calls)
	}
	for _, d := range details {
		if strings.Contains(d, "drop-me") || !strings.Contains(d, `"enriched":true`) {
			t.Fatalf("unexpected enriched detail: %s", d)
		}
	}
}

func TestFailureBisectAndDLQ(t *testing.T) {
	cfg := testConfig(t, false)
	db := dynamodb.NewStore(cfg)
	sqsSvc := sqs.NewService(cfg)
	dlq, err := sqsSvc.CreateQueue("pipe-dlq", nil, nil)
	if err != nil {
		t.Fatalf("CreateQueue: %v", err)
	}
	streamARN := createStreamTable(t, db, "flaky")
	putOrderItem(t, db, "flaky", "good-1", "OK")
	putOrderItem(t, db, "flaky", "poison", "BAD")

	var mu sync.Mutex
	var goodDelivered int
	putter := &capturePutter{fn: func(in []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error) {
		for _, e := range in {
			if strings.Contains(e.Detail, "poison") {
				return nil, 0, errors.New("poison pill")
			}
		}
		mu.Lock()
		goodDelivered += len(in)
		mu.Unlock()
		return make([]types.PutEventsResultEntry, len(in)), 0, nil
	}}

	svc := NewService(cfg, NewStore(cfg), db, putter, nil)
	svc.SetSQSSender(sqsSvc)
	svc.Start()
	defer svc.Stop()

	_, err = svc.CreatePipe(CreatePipeInput{
		Name:    "bisect-pipe",
		RoleArn: "arn:aws:iam::000000000000:role/pipe-role",
		Source:  streamARN,
		SourceParameters: &types.PipeSourceParameters{
			DynamoDBStreamParameters: &types.PipeSourceDynamoDBStreamParameters{
				StartingPosition:          "TRIM_HORIZON",
				BatchSize:                 intPtr(2),
				MaximumRetryAttempts:      intPtr(0),
				OnPartialBatchItemFailure: "AUTOMATIC_BISECT",
				DeadLetterConfig:          &types.PipeDeadLetterConfig{Arn: dlq.QueueArn},
			},
		},
		Target: "arn:aws:events:us-east-1:000000000000:event-bus/default",
	})
	if err != nil {
		t.Fatalf("CreatePipe: %v", err)
	}

	var dlqMsgs []*types.SQSMessage
	waitFor(t, 3*time.Second, func() bool {
		msgs, _ := sqsSvc.ReceiveMessage("pipe-dlq", 10, 30, 0)
		dlqMsgs = append(dlqMsgs, msgs...)
		mu.Lock()
		ok := goodDelivered == 1 && len(dlqMsgs) == 1
		mu.Unlock()
		return ok
	}, "good record delivered and poison record sent to DLQ")

	if !strings.Contains(dlqMsgs[0].Body, "poison") {
		t.Fatalf("DLQ body = %s", dlqMsgs[0].Body)
	}
}

func TestPersistenceAndCheckpointReload(t *testing.T) {
	cfg := testConfig(t, true)
	db := dynamodb.NewStore(cfg)
	streamARN := createStreamTable(t, db, "orders")
	putOrderItem(t, db, "orders", "ord-1", "PAID")

	var mu sync.Mutex
	var delivered []string
	putter := &capturePutter{fn: func(in []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error) {
		mu.Lock()
		for _, e := range in {
			delivered = append(delivered, e.Detail)
		}
		mu.Unlock()
		return make([]types.PutEventsResultEntry, len(in)), 0, nil
	}}

	svc1 := NewService(cfg, NewStore(cfg), db, putter, nil)
	if err := svc1.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	svc1.Start()

	_, err := svc1.CreatePipe(CreatePipeInput{
		Name:    "persist-pipe",
		RoleArn: "arn:aws:iam::000000000000:role/pipe-role",
		Source:  streamARN,
		SourceParameters: &types.PipeSourceParameters{
			DynamoDBStreamParameters: &types.PipeSourceDynamoDBStreamParameters{StartingPosition: "TRIM_HORIZON"},
		},
		Target: "arn:aws:events:us-east-1:000000000000:event-bus/default",
		Tags:   map[string]string{"env": "dev"},
	})
	if err != nil {
		t.Fatalf("CreatePipe: %v", err)
	}

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 1
	}, "initial delivery before restart")

	svc1.Stop()
	svc1.Close()

	// Reopen from disk and write a second record; first record must NOT be replayed.
	svc2 := NewService(cfg, NewStore(cfg), db, putter, nil)
	if err := svc2.Init(); err != nil {
		t.Fatalf("reopen Init: %v", err)
	}
	p, err := svc2.DescribePipe("persist-pipe")
	if err != nil || p.Tags["env"] != "dev" || p.LastStreamSequence == "" {
		t.Fatalf("reloaded pipe = %+v, err=%v", p, err)
	}
	svc2.Start()
	defer func() { svc2.Stop(); svc2.Close() }()

	putOrderItem(t, db, "orders", "ord-2", "PAID")
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 2
	}, "second delivery after restart")

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(delivered[0], "ord-1") || !strings.Contains(delivered[1], "ord-2") {
		t.Fatalf("unexpected deliveries: %v", delivered)
	}
}

type capturePutter struct {
	fn func([]types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error)
}

func (c *capturePutter) PutEvents(entries []types.PutEventsEntry) ([]types.PutEventsResultEntry, int, error) {
	return c.fn(entries)
}

type fakeLambda struct {
	fn func(context.Context, *types.InvokeInput) (*types.InvokeOutput, error)
}

func (f *fakeLambda) Invoke(ctx context.Context, in *types.InvokeInput) (*types.InvokeOutput, error) {
	return f.fn(ctx, in)
}
