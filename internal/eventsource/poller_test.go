package eventsource

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/dynamodb"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// mockSQS implements SQSInterface for testing.
type mockSQS struct {
	mu           sync.Mutex
	messages     []*types.SQSMessage
	deleted      []string
	released     []string
	processed    map[string]int64
	receiveErr   error
	receiveCalls int
	visTimeouts  []int
}

func (m *mockSQS) ReceiveMessage(queueName string, maxCount, visTimeout, waitTimeSec int) ([]*types.SQSMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.receiveCalls++
	m.visTimeouts = append(m.visTimeouts, visTimeout)
	if m.receiveErr != nil {
		return nil, m.receiveErr
	}

	count := maxCount
	if count > len(m.messages) {
		count = len(m.messages)
	}
	result := m.messages[:count]
	m.messages = m.messages[count:]
	return result, nil
}

func TestPollerUsesQueueVisibilityTimeout(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	store := NewStore(cfg)
	mapping := &types.EventSourceMapping{UUID: "visibility", QueueName: "queue", FunctionName: "function", BatchSize: 1}
	sqsMock := &mockSQS{}
	p := newPoller(mapping, sqsMock, nil, &mockLambda{}, store, nil, nil)
	p.poll()
	if len(sqsMock.visTimeouts) != 1 || sqsMock.visTimeouts[0] != -1 {
		t.Fatalf("receive visibility timeouts = %v, want queue default (-1)", sqsMock.visTimeouts)
	}
}

func (m *mockSQS) DeleteMessage(queueName, receiptHandle string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleted = append(m.deleted, receiptHandle)
	return nil
}

func (m *mockSQS) IncrementProcessedCount(queueName string, delta int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.processed == nil {
		m.processed = make(map[string]int64)
	}
	m.processed[queueName] += delta
	return nil
}

func (m *mockSQS) ChangeMessageVisibility(queueName, receiptHandle string, timeout int) error {
	return nil
}

func (m *mockSQS) ReleaseMessage(queueName, receiptHandle string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.released = append(m.released, receiptHandle)
	return nil
}

func (m *mockSQS) MoveToDLQIfExceeded(srcQueue string, msg *types.SQSMessage) (bool, string, error) {
	return false, "", nil
}

// mockLambda implements LambdaInterface for testing.
type mockLambda struct {
	mu          sync.Mutex
	functions   []string
	invocations [][]byte
	invokeErr   error
}

func (m *mockLambda) Invoke(ctx context.Context, input *types.InvokeInput) (*types.InvokeOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.invokeErr != nil {
		return nil, m.invokeErr
	}
	m.functions = append(m.functions, input.FunctionName)
	m.invocations = append(m.invocations, input.Payload)
	return &types.InvokeOutput{StatusCode: 200}, nil
}

// TestPollerStopWaitsForItsLoops covers the overlap an update or a restart used
// to cause: stop only closed done, so a poller replaced by a new one could still
// be inside a receive or a drain loop. Two generations at once means up to twice
// the configured concurrency, and both driving the same mapping.
func TestPollerStopWaitsForItsLoops(t *testing.T) {
	release := make(chan struct{})
	sqs := &overlapSQS{release: release, entered: make(chan struct{}, 8)}

	mapping := &types.EventSourceMapping{
		UUID:                           "stop-waits",
		QueueName:                      "test-queue",
		FunctionName:                   "test-func",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	store := testStore(t)
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	p := newPoller(mapping, sqs, nil, &mockLambda{}, store, nil, nil)
	p.start()

	// Let the run loop get inside a long poll, then start drain loops so the
	// wg has to account for them as well as the run loop.
	select {
	case <-sqs.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("poller never entered a receive")
	}
	p.scaleUp()
	waitFor(t, 3*time.Second, func() bool { return sqs.running() >= 2 })

	stopped := make(chan struct{})
	go func() {
		p.stop()
		close(stopped)
	}()

	// A parked receive is cancelled by done, so stop must return without
	// waiting on the blocked lambda invoke.
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("stop did not wait for the poller's loops to exit")
	}
	if n := sqs.running(); n != 0 {
		close(release)
		t.Fatalf("%d poller loops still running after stop returned", n)
	}
	close(release)
}

// overlapSQS blocks every receive until released, and counts the loops inside
// one at a time.
type overlapSQS struct {
	release chan struct{}
	entered chan struct{}

	mu      sync.Mutex
	active  int
	highest int
}

func (s *overlapSQS) running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (s *overlapSQS) ReceiveMessage(queueName string, maxCount, visTimeout, waitTimeSec int) ([]*types.SQSMessage, error) {
	return nil, nil
}

func (s *overlapSQS) ReceiveMessageUntil(queueName string, maxCount, visTimeout, waitTimeSec int, cancel <-chan struct{}) ([]*types.SQSMessage, error) {
	s.mu.Lock()
	s.active++
	s.highest = max(s.highest, s.active)
	s.mu.Unlock()
	select {
	case s.entered <- struct{}{}:
	default:
	}
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()

	select {
	case <-s.release:
		return nil, nil
	case <-cancel:
		return []*types.SQSMessage{}, nil
	}
}

func (s *overlapSQS) DeleteMessage(queueName, receiptHandle string) error { return nil }
func (s *overlapSQS) IncrementProcessedCount(queueName string, delta int64) error {
	return nil
}
func (s *overlapSQS) ChangeMessageVisibility(queueName, receiptHandle string, timeout int) error {
	return nil
}
func (s *overlapSQS) ReleaseMessage(queueName, receiptHandle string) error { return nil }
func (s *overlapSQS) MoveToDLQIfExceeded(srcQueue string, msg *types.SQSMessage) (bool, string, error) {
	return false, "", nil
}

func TestBuildSQSEventPayload(t *testing.T) {
	msgs := []*types.SQSMessage{
		{
			MessageId:     "msg-1",
			ReceiptHandle: "rh-1",
			Body:          `{"order":"123"}`,
			MD5OfBody:     "abc123",
			MessageAttributes: map[string]*types.MessageAttribute{
				"eventType": {
					DataType:    "String",
					StringValue: "update-event",
				},
				"signature": {
					DataType:    "Binary",
					BinaryValue: []byte("test-signature"),
				},
			},
		},
	}

	mapping := &types.EventSourceMapping{EventSourceArn: "arn:aws:sqs:us-east-1:000000000000:orders", QueueName: "orders", BatchSize: 1}
	p := newPoller(mapping, &mockSQS{messages: msgs}, nil, nil, nil, nil, nil)
	batch, err := p.receiveSQSEvent()
	if err != nil {
		t.Fatal(err)
	}
	payload := batch.payload

	var result map[string][]sqsEventRecord
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}

	records := result["Records"]
	if len(records) != 1 {
		t.Fatalf("records len = %d, want 1", len(records))
	}
	if records[0].MessageId != "msg-1" {
		t.Fatalf("messageId = %q, want %q", records[0].MessageId, "msg-1")
	}
	if records[0].EventSource != "aws:sqs" {
		t.Fatalf("eventSource = %q, want %q", records[0].EventSource, "aws:sqs")
	}
	if records[0].Body != `{"order":"123"}` {
		t.Fatalf("body = %q, want %q", records[0].Body, `{"order":"123"}`)
	}
	if records[0].MessageAttributes["eventType"].StringValue != "update-event" {
		t.Fatalf("stringValue = %q, want %q", records[0].MessageAttributes["eventType"].StringValue, "update-event")
	}

	var raw map[string][]map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("unmarshal raw payload: %v", err)
	}
	attrs, ok := raw["Records"][0]["messageAttributes"].(map[string]any)
	if !ok {
		t.Fatalf("messageAttributes missing from payload: %+v", raw)
	}
	eventType, ok := attrs["eventType"].(map[string]any)
	if !ok {
		t.Fatalf("eventType attribute missing from payload: %+v", attrs)
	}
	if eventType["stringValue"] != "update-event" {
		t.Fatalf("stringValue raw = %v, want %q", eventType["stringValue"], "update-event")
	}
	if eventType["StringValue"] != "update-event" {
		t.Fatalf("StringValue raw = %v, want %q", eventType["StringValue"], "update-event")
	}
	if eventType["Value"] != "update-event" {
		t.Fatalf("Value raw = %v, want %q", eventType["Value"], "update-event")
	}

	sig, ok := attrs["signature"].(map[string]any)
	if !ok {
		t.Fatalf("signature attribute missing from payload: %+v", attrs)
	}
	wantBin := "dGVzdC1zaWduYXR1cmU="
	if sig["binaryValue"] != wantBin {
		t.Fatalf("binaryValue raw = %v, want %q", sig["binaryValue"], wantBin)
	}
	if sig["BinaryValue"] != wantBin {
		t.Fatalf("BinaryValue raw = %v, want %q", sig["BinaryValue"], wantBin)
	}

	// Verify PascalCase MessageAttributes compatibility on the record
	compatAttrs, ok := raw["Records"][0]["MessageAttributes"].(map[string]any)
	if !ok {
		t.Fatalf("MessageAttributes compat missing from payload: %+v", raw)
	}
	if _, ok := compatAttrs["eventType"]; !ok {
		t.Fatalf("eventType missing from MessageAttributes compat: %+v", compatAttrs)
	}
}

func TestMatchesFilterPatternWithEscapedBodyJSON(t *testing.T) {
	msg := &types.SQSMessage{
		Body: `{\"id\":\"req-1\",\"type\":\"type2\"}`,
	}

	pattern := `{"body":{"type":["type2"]}}`
	if !matchesFilterPattern(msg, pattern) {
		t.Fatalf("expected escaped JSON body to match pattern %s", pattern)
	}
}

func TestPollerStartStop(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-1",
		QueueName:                      "test-queue",
		FunctionName:                   "test-func",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{
		messages: []*types.SQSMessage{
			{MessageId: "m1", ReceiptHandle: "rh1", Body: "hello", MD5OfBody: "md5"},
		},
	}
	lambdaMock := &mockLambda{}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	p.start()

	// Give the poller time to tick at least once
	time.Sleep(1500 * time.Millisecond)
	p.stop()

	lambdaMock.mu.Lock()
	invCount := len(lambdaMock.invocations)
	lambdaMock.mu.Unlock()

	if invCount < 1 {
		t.Fatalf("expected at least 1 invocation, got %d", invCount)
	}

	sqsMock.mu.Lock()
	delCount := len(sqsMock.deleted)
	processedCount := sqsMock.processed["test-queue"]
	sqsMock.mu.Unlock()

	if delCount < 1 {
		t.Fatalf("expected at least 1 deletion, got %d", delCount)
	}
	if processedCount < 1 {
		t.Fatalf("expected at least 1 processed message, got %d", processedCount)
	}
}

func TestPollerNormalizesFunctionARN(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-arn",
		EventSourceArn:                 "arn:aws:sqs:us-east-1:000000000000:test-queue",
		QueueName:                      "test-queue",
		FunctionName:                   "arn:aws:lambda:us-east-1:000000000000:function:test-func",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{
		messages: []*types.SQSMessage{
			{MessageId: "m1", ReceiptHandle: "rh1", Body: "hello", MD5OfBody: "md5"},
		},
	}
	lambdaMock := &mockLambda{}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	p.start()

	time.Sleep(1500 * time.Millisecond)
	p.stop()

	lambdaMock.mu.Lock()
	defer lambdaMock.mu.Unlock()
	if len(lambdaMock.functions) < 1 {
		t.Fatalf("expected at least 1 invocation, got %d", len(lambdaMock.functions))
	}
	if lambdaMock.functions[0] != "test-func" {
		t.Fatalf("function name = %q, want %q", lambdaMock.functions[0], "test-func")
	}
}

func TestPollerPausesOnMissingQueue(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-missing-queue",
		QueueName:                      "orders",
		FunctionName:                   "order-logger",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{receiveErr: errors.New("queue orders not found")}
	lambdaMock := &mockLambda{}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	p.poll()

	// Mapping must stay enabled — poller records the error but keeps running.
	if !mapping.Enabled {
		t.Fatal("expected mapping to remain enabled after missing-queue error")
	}
	if mapping.State != "Enabled" {
		t.Fatalf("state = %q, want %q", mapping.State, "Enabled")
	}
	if mapping.LastProcessingResult == "" {
		t.Fatal("expected LastProcessingResult to be populated")
	}

	// poller must still be stoppable after a not-found error.
	p.stop()
	p.stop()
}

func TestPollerDisablesAfterConsecutiveNotFound(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-disable-missing-queue",
		QueueName:                      "orders",
		FunctionName:                   "order-logger",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{receiveErr: errors.New("queue orders not found")}
	lambdaMock := &mockLambda{}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	for i := 0; i < maxConsecutiveNotFoundRetries; i++ {
		p.poll()
	}

	if mapping.Enabled {
		t.Fatal("expected mapping to be auto-disabled after consecutive not-found errors")
	}
	if mapping.State != "Disabled" {
		t.Fatalf("state = %q, want %q", mapping.State, "Disabled")
	}
	if !strings.Contains(mapping.LastProcessingResult, "DISABLED: resource not found") {
		t.Fatalf("expected disabled not-found result, got %q", mapping.LastProcessingResult)
	}
}

func TestPollerReleasesFilteredOutMessages(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-filter-release",
		EventSourceArn:                 "arn:aws:sqs:us-east-1:000000000000:events",
		QueueName:                      "events",
		FunctionName:                   "type2-processor",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
		FilterCriteria: &types.FilterCriteria{
			Filters: []types.FilterCriteriaFilter{
				{Pattern: `{"body":{"type":["type2"]}}`},
			},
		},
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{
		messages: []*types.SQSMessage{
			{
				MessageId:     "m1",
				ReceiptHandle: "rh1",
				Body:          `{"id":"req-1","type":"type1"}`,
				MD5OfBody:     "md5",
			},
		},
	}
	lambdaMock := &mockLambda{}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	p.poll()

	lambdaMock.mu.Lock()
	invocations := len(lambdaMock.invocations)
	lambdaMock.mu.Unlock()
	if invocations != 0 {
		t.Fatalf("expected 0 lambda invocations for filtered-out message, got %d", invocations)
	}

	sqsMock.mu.Lock()
	released := len(sqsMock.released)
	sqsMock.mu.Unlock()
	if released != 1 {
		t.Fatalf("expected 1 released message, got %d", released)
	}
}

func TestPollerPausesOnMissingFunction(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-missing-function",
		EventSourceArn:                 "arn:aws:sqs:us-east-1:000000000000:orders",
		QueueName:                      "orders",
		FunctionName:                   "arn:aws:lambda:us-east-1:000000000000:function:order-logger",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{
		messages: []*types.SQSMessage{
			{MessageId: "m1", ReceiptHandle: "rh1", Body: "hello", MD5OfBody: "md5"},
		},
	}
	lambdaMock := &mockLambda{invokeErr: errors.New("function order-logger not found")}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	p.poll()

	// Mapping must stay enabled so the poller restarts on next boot.
	if !mapping.Enabled {
		t.Fatal("expected mapping to remain enabled after missing-function error")
	}
	if mapping.State != "Enabled" {
		t.Fatalf("state = %q, want %q", mapping.State, "Enabled")
	}
	if mapping.LastProcessingResult == "" {
		t.Fatal("expected LastProcessingResult to be populated")
	}
}

// TestPollerRetriesAfterMissingQueue verifies that a not-found error on the queue
// does not permanently kill the poller — it should recover when the queue appears.
func TestPollerRetriesAfterMissingQueue(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	store.Init()

	mapping := &types.EventSourceMapping{
		UUID:                           "poll-retry",
		QueueName:                      "orders",
		FunctionName:                   "order-processor",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}

	sqsMock := &mockSQS{receiveErr: errors.New("queue orders not found")}
	lambdaMock := &mockLambda{}

	p := newPoller(mapping, sqsMock, nil, lambdaMock, store, nil, nil)
	p.start()

	// Wait for at least one failing poll.
	time.Sleep(1500 * time.Millisecond)

	// Now "create" the queue by clearing the error and adding a message.
	sqsMock.mu.Lock()
	sqsMock.receiveErr = nil
	sqsMock.messages = []*types.SQSMessage{
		{MessageId: "m1", ReceiptHandle: "rh1", Body: "hello", MD5OfBody: "md5"},
	}
	sqsMock.mu.Unlock()

	// Give the poller time to retry and process.
	time.Sleep(1500 * time.Millisecond)
	p.stop()

	lambdaMock.mu.Lock()
	invCount := len(lambdaMock.invocations)
	lambdaMock.mu.Unlock()

	if invCount < 1 {
		t.Fatalf("expected at least 1 lambda invocation after queue appeared, got %d", invCount)
	}
}

// TestServiceRestartStartsPollers simulates a full server restart where the
// persisted state.json has mappings with Enabled=false (corrupted by old code).
// The new service must re-enable them and process messages.
func TestServiceRestartStartsPollers(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = true

	// --- First "boot": create a mapping and simulate a poller error
	// that left Enabled=false on disk (old bug behavior).
	store1 := NewStore(cfg)
	if err := store1.Init(); err != nil {
		t.Fatalf("store1 Init: %v", err)
	}

	mapping := &types.EventSourceMapping{
		UUID:                           "restart-test-uuid",
		EventSourceArn:                 "arn:aws:sqs:us-east-1:000000000000:orders",
		QueueName:                      "orders",
		FunctionName:                   "order-processor",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        false, // simulates old bug: saved as disabled
		State:                          "Disabled",
		LastProcessingResult:           "ERROR: function order-processor not found",
	}
	if err := store1.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}
	store1.Flush()

	// --- Second "boot": new service instance reads the same state.json.
	store2 := NewStore(cfg)
	if err := store2.Init(); err != nil {
		t.Fatalf("store2 Init: %v", err)
	}

	sqsMock := &mockSQS{
		messages: []*types.SQSMessage{
			{MessageId: "m1", ReceiptHandle: "rh1", Body: "hello", MD5OfBody: "md5"},
		},
	}
	lambdaMock := &mockLambda{}

	svc := NewService(cfg, store2, lambdaMock, sqsMock, nil)
	svc.Start()

	// Give pollers time to process.
	time.Sleep(1500 * time.Millisecond)
	svc.Stop()

	// Mapping must have been re-enabled.
	reloaded, err := store2.Get("restart-test-uuid")
	if err != nil {
		t.Fatalf("get mapping after restart: %v", err)
	}
	if !reloaded.Enabled {
		t.Fatal("expected mapping to be re-enabled after restart")
	}
	if reloaded.State != "Enabled" {
		t.Fatalf("state = %q, want %q", reloaded.State, "Enabled")
	}

	// Lambda must have been invoked.
	lambdaMock.mu.Lock()
	invCount := len(lambdaMock.invocations)
	lambdaMock.mu.Unlock()
	if invCount < 1 {
		t.Fatalf("expected at least 1 lambda invocation after restart, got %d", invCount)
	}
}

// TestDynamoStreamPollerWaitsOnTheStreamInsteadOfPolling checks the wiring: a
// stream service that can sleep must be asked to, with the poller's own stop
// channel as the cancel, so the poller parks on the stream rather than
// re-reading it on its tick. The wake itself is covered by the store's own
// StreamBatchUntil tests.
func TestDynamoStreamPollerWaitsOnTheStreamInsteadOfPolling(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	store := NewStore(cfg)
	if err := store.Init(); err != nil {
		t.Fatalf("init eventsource store: %v", err)
	}
	streams := &mockWaitingStreams{}
	svc := NewService(cfg, store, &mockLambda{}, nil, streams)
	mapping := &types.EventSourceMapping{
		UUID:                           "stream-poll",
		EventSourceArn:                 "arn:aws:dynamodb:us-east-1:000000000000:table/orders/stream/2026-09-30T00:00:00.000",
		FunctionArn:                    "arn:aws:lambda:us-east-1:000000000000:function:stream-handler",
		FunctionName:                   "stream-handler",
		BatchSize:                      10,
		MaximumBatchingWindowInSeconds: 1,
		Enabled:                        true,
		State:                          "Enabled",
	}
	if err := store.Save(mapping); err != nil {
		t.Fatalf("save mapping: %v", err)
	}
	svc.Start()
	defer svc.Stop()

	if !waitFor(t, 3*time.Second, func() bool {
		streams.mu.Lock()
		defer streams.mu.Unlock()
		return streams.waits > 0
	}) {
		t.Fatal("poller never asked the stream to wait")
	}

	streams.mu.Lock()
	waitSecs, plainCalls, cancel := streams.waitSecs, streams.plainCalls, streams.cancel
	streams.mu.Unlock()

	if waitSecs <= 0 {
		t.Fatalf("poller passed a wait of %d seconds, want a positive one", waitSecs)
	}
	if plainCalls != 0 {
		t.Fatalf("poller fell back to the non-waiting StreamBatch %d times", plainCalls)
	}
	if cancel == nil {
		t.Fatal("poller did not pass a cancel channel, so Stop would block on the wait")
	}

	// Closing the poller's stop channel must end a parked wait promptly.
	svc.mu.Lock()
	poller, ok := svc.pollers[mapping.UUID]
	svc.mu.Unlock()
	if !ok {
		t.Fatal("poller not registered")
	}
	poller.stop()
	if !waitFor(t, time.Second, func() bool {
		streams.mu.Lock()
		defer streams.mu.Unlock()
		return streams.cancels > 0
	}) {
		t.Fatal("stopping the poller did not cancel its stream wait")
	}
}

// mockWaitingStreams is a stream service that can sleep, recording how the
// poller asked it to.
type mockWaitingStreams struct {
	mu         sync.Mutex
	waits      int
	waitSecs   int
	plainCalls int
	cancels    int
	cancel     <-chan struct{}
}

func (m *mockWaitingStreams) StreamBatch(streamArn, lastSequence string, limit int) ([]*types.StreamRecord, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plainCalls++
	return nil, "", nil
}

func (m *mockWaitingStreams) StreamBatchUntil(streamArn, lastSequence string, limit, waitTimeSec int, cancel <-chan struct{}) ([]*types.StreamRecord, string, error) {
	m.mu.Lock()
	m.waits++
	m.waitSecs = waitTimeSec
	m.cancel = cancel
	m.mu.Unlock()

	select {
	case <-cancel:
		m.mu.Lock()
		m.cancels++
		m.mu.Unlock()
	case <-time.After(30 * time.Second):
	}
	return nil, "", nil
}

func TestDynamoStreamPollerInvokesLambdaAndAdvancesCheckpoint(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.PersistenceEnabled = false

	dynamo := dynamodb.NewService(cfg)
	if err := dynamo.Init(); err != nil {
		t.Fatalf("dynamo init: %v", err)
	}
	table, err := dynamo.CreateTable(&types.DynamoDBTable{
		TableName: "orders",
		AttributeDefinitions: []types.DynamoDBAttributeDefinition{
			{AttributeName: "pk", AttributeType: "S"},
			{AttributeName: "sk", AttributeType: "S"},
		},
		KeySchema: []types.DynamoDBKeySchemaElement{
			{AttributeName: "pk", KeyType: "HASH"},
			{AttributeName: "sk", KeyType: "RANGE"},
		},
		StreamSpecification: &types.DynamoDBStreamSpecification{
			StreamEnabled:  true,
			StreamViewType: "NEW_AND_OLD_IMAGES",
		},
	})
	if err != nil {
		t.Fatalf("create table: %v", err)
	}

	if _, err := dynamo.PutItem(&dynamodb.WriteInput{TableName: "orders", Item: map[string]any{
		"pk": map[string]any{"S": "acct#1"},
		"sk": map[string]any{"S": "order#1"},
	}}); err != nil {
		t.Fatalf("put item: %v", err)
	}

	store := NewStore(cfg)
	if err := store.Init(); err != nil {
		t.Fatalf("init eventsource store: %v", err)
	}
	lambdaMock := &mockLambda{}
	svc := NewService(cfg, store, lambdaMock, nil, dynamo)
	mapping, err := svc.CreateMapping(
		table.LatestStreamArn,
		"arn:aws:lambda:us-east-1:000000000000:function:stream-handler",
		"stream-handler",
		10,
		0,
		true,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("create mapping: %v", err)
	}

	time.Sleep(1500 * time.Millisecond)
	svc.Stop()

	lambdaMock.mu.Lock()
	invocations := append([][]byte(nil), lambdaMock.invocations...)
	lambdaMock.mu.Unlock()
	if len(invocations) == 0 {
		t.Fatal("expected at least one lambda invocation")
	}

	var payload struct {
		Records []map[string]any `json:"Records"`
	}
	if err := json.Unmarshal(invocations[0], &payload); err != nil {
		t.Fatalf("decode invocation payload: %v", err)
	}
	if len(payload.Records) == 0 {
		t.Fatal("expected at least one stream record in payload")
	}

	reloaded, err := store.Get(mapping.UUID)
	if err != nil {
		t.Fatalf("reload mapping: %v", err)
	}
	if reloaded.LastStreamSequence == "" {
		t.Fatal("expected LastStreamSequence to advance")
	}
}
