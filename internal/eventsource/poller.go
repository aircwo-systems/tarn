package eventsource

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

type SQSInterface interface {
	ReceiveMessage(queueName string, maxCount, visTimeout, waitTimeSec int) ([]*types.SQSMessage, error)
	DeleteMessage(queueName, receiptHandle string) error
	IncrementProcessedCount(queueName string, delta int64) error
	ChangeMessageVisibility(queueName, receiptHandle string, timeout int) error
	ReleaseMessage(queueName, receiptHandle string) error
	MoveToDLQIfExceeded(srcQueue string, msg *types.SQSMessage) (bool, string, error)
}
type waitingReceiver interface {
	ReceiveMessageUntil(queueName string, maxCount, visTimeout, waitTimeSec int, cancel <-chan struct{}) ([]*types.SQSMessage, error)
}
type StreamInterface interface {
	StreamBatch(streamArn, lastSequence string, limit int) ([]*types.StreamRecord, string, error)
}
type waitingStreamReceiver interface {
	StreamBatchUntil(streamArn, lastSequence string, limit, waitTimeSec int, cancel <-chan struct{}) ([]*types.StreamRecord, string, error)
}
type LambdaInterface interface {
	Invoke(ctx context.Context, input *types.InvokeInput) (*types.InvokeOutput, error)
}

type poller struct {
	mapping              *types.EventSourceMapping
	sqs                  SQSInterface
	streams              StreamInterface
	lambda               LambdaInterface
	store                *Store
	traceStore           *tracesvc.Store
	collector            *tracesvc.Collector
	ctx                  context.Context
	cancel               context.CancelFunc
	lambdaMaxConcurrency int
	mu                   sync.Mutex
	notFoundStreak       int
	drainers             atomic.Int32
	wg                   sync.WaitGroup
}

const (
	sqsLongPollSeconds            = 20
	streamLongPollSeconds         = 20
	maxConsecutiveNotFoundRetries = 5
	defaultSQSPollers             = 5
	invokeTimeout                 = 16 * time.Minute
	pollerStopGrace               = 2 * time.Second
	sqsReceiveLimit               = 10
	sqsLambdaPayloadLimit         = 6 * 1024 * 1024
)

func newPoller(mapping *types.EventSourceMapping, sqsSvc SQSInterface, streamsSvc StreamInterface, lambdaSvc LambdaInterface, store *Store, traceStore *tracesvc.Store, collector *tracesvc.Collector) *poller {
	ctx, cancel := context.WithCancel(context.Background())
	return &poller{
		mapping: mapping, sqs: sqsSvc, streams: streamsSvc, lambda: lambdaSvc,
		store: store, traceStore: traceStore, collector: collector, ctx: ctx, cancel: cancel,
	}
}
func (p *poller) start() {
	log.Printf("[eventsource] %s: starting poller (up to %d concurrent) queue=%s function=%s", p.mapping.UUID, p.loops(), p.mapping.QueueName, p.mapping.FunctionName)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.run()
	}()
}
func (p *poller) loops() int {
	if normalizeSourceType(p.mapping) == "dynamodb-stream" {
		return 1
	}
	n := defaultSQSPollers
	if sc := p.mapping.ScalingConfig; sc != nil && sc.MaximumConcurrency > 0 {
		n = sc.MaximumConcurrency
	}
	if p.lambdaMaxConcurrency > 0 {
		n = min(n, p.lambdaMaxConcurrency)
	}
	return n
}
func (p *poller) stop() {
	p.cancel()
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		p.wg.Wait()
	}()
	timer := time.NewTimer(pollerStopGrace)
	defer timer.Stop()
	select {
	case <-exited:
	case <-timer.C:
	}
}
func (p *poller) run() {
	interval := p.mapping.MaximumBatchingWindowInSeconds
	if interval < 1 || p.mapping.BatchSize > sqsReceiveLimit {
		interval = 1
	}
	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
		}
		for p.poll() {
			if p.ctx.Err() != nil {
				return
			}
			p.scaleUp()
		}
	}
}
func (p *poller) scaleUp() {
	for {
		n := p.drainers.Load()
		if int(n) >= p.loops()-1 {
			return
		}
		if p.drainers.CompareAndSwap(n, n+1) {
			p.wg.Add(1)
			go func() {
				defer p.wg.Done()
				defer p.drainers.Add(-1)
				for p.ctx.Err() == nil && p.poll() {
				}
			}()
		}
	}
}

type sqsBatch struct {
	messages  []*types.SQSMessage
	payload   []byte
	startedAt time.Time
	full      bool
}

func (p *poller) receiveSQS(ctx context.Context, count, waitSeconds int) ([]*types.SQSMessage, error) {
	if w, ok := p.sqs.(waitingReceiver); ok {
		return w.ReceiveMessageUntil(p.mapping.QueueName, count, -1, waitSeconds, ctx.Done())
	}
	return p.sqs.ReceiveMessage(p.mapping.QueueName, count, -1, min(waitSeconds, 1))
}
func (p *poller) releaseSQSMessages(msgs []*types.SQSMessage) {
	for _, msg := range msgs {
		if err := p.sqs.ReleaseMessage(p.mapping.QueueName, msg.ReceiptHandle); err != nil {
			log.Printf("[eventsource] %s: release SQS message %s: %v", p.mapping.UUID, msg.MessageId, err)
		}
	}
}

func (p *poller) receiveSQSEvent() (sqsBatch, error) {
	const prefix, suffix = `{"Records":[`, `]}`
	limit := p.mapping.BatchSize
	msgs, err := p.receiveSQS(p.ctx, min(limit, sqsReceiveLimit), sqsLongPollSeconds)
	if err != nil || len(msgs) == 0 {
		return sqsBatch{}, err
	}
	batch := sqsBatch{startedAt: time.Now(), payload: []byte(prefix)}
	remaining, filter := limit, p.mapping.FilterCriteria
	var filtered []*types.SQSMessage
	defer func() { p.releaseSQSMessages(filtered) }()
	deadline := batch.startedAt.Add(time.Duration(p.mapping.MaximumBatchingWindowInSeconds) * time.Second)
	waitSeconds := sqsLongPollSeconds
	if visibleAt := time.UnixMilli(msgs[0].VisibleAt); msgs[0].VisibleAt > 0 && visibleAt.Before(deadline) {
		deadline, waitSeconds = visibleAt, 0
	}
	ctx, cancel := context.WithDeadline(p.ctx, deadline)
	defer cancel()
	for {
		remaining -= len(msgs)
		for i, msg := range msgs {
			if filter != nil && len(filter.Filters) > 0 && !slices.ContainsFunc(filter.Filters, func(f types.FilterCriteriaFilter) bool { return matchesFilterPattern(msg, f.Pattern) }) {
				filtered = append(filtered, msg)
				continue
			}
			record, _ := json.Marshal(makeSQSEventRecord(msg, p.mapping.EventSourceArn))
			if len(batch.messages) > 0 {
				if len(batch.payload)+1+len(record)+len(suffix) > sqsLambdaPayloadLimit {
					p.releaseSQSMessages(msgs[i:])
					batch.full = true
					break
				}
				batch.payload = append(batch.payload, ',')
			}
			batch.messages = append(batch.messages, msg)
			batch.payload = append(batch.payload, record...)
			if len(batch.payload)+len(suffix) > sqsLambdaPayloadLimit {
				p.releaseSQSMessages(msgs[i+1:])
				batch.full = true
				break
			}
		}
		if p.ctx.Err() != nil {
			p.releaseSQSMessages(batch.messages)
			return sqsBatch{}, nil
		}
		batch.full = batch.full || remaining <= 0
		if batch.full || limit <= sqsReceiveLimit || ctx.Err() != nil {
			break
		}
		if msgs, err = p.receiveSQS(ctx, min(remaining, sqsReceiveLimit), waitSeconds); err != nil {
			p.releaseSQSMessages(batch.messages)
			return sqsBatch{}, err
		}
		if _, canWait := p.sqs.(waitingReceiver); len(msgs) == 0 && (waitSeconds == 0 || !canWait) {
			break
		}
	}
	batch.payload = append(batch.payload, suffix...)
	return batch, nil
}

func (p *poller) checkDLQ(pollStart time.Time, msg *types.SQSMessage) {
	moved, dlqName, err := p.sqs.MoveToDLQIfExceeded(p.mapping.QueueName, msg)
	if err != nil {
		log.Printf("[eventsource] %s: DLQ check error for message %s: %v", p.mapping.UUID, msg.MessageId, err)
	} else if moved {
		log.Printf("[eventsource] %s: message %s moved to DLQ after %d attempt(s)", p.mapping.UUID, msg.MessageId, msg.ApproximateReceiveCount)
		if p.traceStore != nil {
			p.addTrace(pollStart, "", 200, []tracesvc.Span{{Kind: "queue", Name: p.mapping.QueueName, Status: "ok"}, {Kind: "dlq", Name: dlqName, Status: "ok"}})
		}
	}
}

func (p *poller) poll() bool {
	if normalizeSourceType(p.mapping) == "dynamodb-stream" {
		return p.pollDynamoStream()
	}
	batch, err := p.receiveSQSEvent()
	if err != nil {
		p.handleReceiveError(err, "receive error")
		return false
	}
	p.resetNotFound()
	msgs := batch.messages
	if len(msgs) == 0 {
		return false
	}
	pollStart := batch.startedAt
	ctx, cancel := context.WithTimeout(context.Background(), invokeTimeout)
	defer cancel()
	functionName, inv, lambdaStart := p.functionName(), p.collector.Begin(), time.Now()
	sqsMs := lambdaStart.Sub(pollStart).Milliseconds()
	var output *types.InvokeOutput
	if len(batch.payload) > sqsLambdaPayloadLimit {
		err = fmt.Errorf("SQS record exceeds the Lambda payload limit of %d bytes", sqsLambdaPayloadLimit)
	} else {
		output, err = p.lambda.Invoke(ctx, &types.InvokeInput{FunctionName: functionName, Payload: batch.payload, InvocationType: "RequestResponse"})
	}
	lambdaMs := time.Since(lambdaStart).Milliseconds()
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			inv.Finish(func([]tracesvc.Span) {})
			p.disableWithError(err)
			return false
		}
		log.Printf("[eventsource] %s: invoke error: %v", p.mapping.UUID, err)
		p.updateResult(fmt.Sprintf("ERROR: %v", err))
		p.recordTrace(pollStart, functionName, msgs, sqsMs, lambdaMs, len(msgs), len(msgs), inv)
		for _, msg := range msgs {
			p.checkDLQ(pollStart, msg)
		}
		return false
	}
	p.resetNotFound()
	preview := string(output.Payload)
	if len(output.Payload) > 120 {
		preview = string(output.Payload[:120]) + "…"
	}
	log.Printf("[eventsource] %s: invoke response: statusCode=%d functionError=%q payload=%s", p.mapping.UUID, output.StatusCode, output.FunctionError, preview)
	failed := parseBatchItemFailures(output, msgs, slices.Contains(p.mapping.FunctionResponseTypes, "ReportBatchItemFailures"))
	failCount, successCount := 0, int64(0)
	for _, msg := range msgs {
		if !failed[msg.MessageId] {
			if err := p.sqs.DeleteMessage(p.mapping.QueueName, msg.ReceiptHandle); err != nil {
				log.Printf("[eventsource] %s: delete message error: %v", p.mapping.UUID, err)
			} else {
				successCount++
			}
			continue
		}
		p.checkDLQ(pollStart, msg)
		failCount++
	}
	if successCount > 0 {
		if err := p.sqs.IncrementProcessedCount(p.mapping.QueueName, successCount); err != nil {
			log.Printf("[eventsource] %s: increment processed count error: %v", p.mapping.UUID, err)
		}
	}
	if failCount > 0 {
		log.Printf("[eventsource] %s: %d/%d message(s) failed (%s)", p.mapping.UUID, failCount, len(msgs), lambdaErrorMessage(output.Payload))
		p.updateResult(fmt.Sprintf("ERROR: %d/%d messages failed", failCount, len(msgs)))
	} else {
		p.updateResult("OK")
	}
	p.recordTrace(pollStart, functionName, msgs, sqsMs, lambdaMs, len(msgs), failCount, inv)
	return batch.full && failCount == 0
}

func (p *poller) pollDynamoStream() bool {
	var (
		records []*types.StreamRecord
		nextSeq string
		err     error
	)
	if w, ok := p.streams.(waitingStreamReceiver); ok {
		records, nextSeq, err = w.StreamBatchUntil(p.mapping.EventSourceArn, p.mapping.LastStreamSequence, p.mapping.BatchSize, streamLongPollSeconds, p.ctx.Done())
	} else {
		records, nextSeq, err = p.streams.StreamBatch(p.mapping.EventSourceArn, p.mapping.LastStreamSequence, p.mapping.BatchSize)
	}
	pollStart := time.Now()
	if err != nil {
		p.handleReceiveError(err, "stream batch error")
		return false
	}
	p.resetNotFound()
	if len(records) == 0 {
		return false
	}
	payload, _ := json.Marshal(map[string]any{"Records": records})
	ctx, cancel := context.WithTimeout(context.Background(), invokeTimeout)
	defer cancel()
	functionName, inv := p.functionName(), p.collector.Begin()
	streamMs, lambdaStart := time.Since(pollStart).Milliseconds(), time.Now()
	output, err := p.lambda.Invoke(ctx, &types.InvokeInput{FunctionName: functionName, Payload: payload, InvocationType: "RequestResponse"})
	lambdaMs := time.Since(lambdaStart).Milliseconds()
	if err != nil || output == nil || output.FunctionError != "" || lambdaReturnedError(output) {
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "not found") {
			inv.Finish(func([]tracesvc.Span) {})
			p.disableWithError(err)
			return false
		}
		msg := "stream invoke failed"
		if err != nil {
			msg = err.Error()
		} else if output != nil && len(output.Payload) > 0 {
			msg = lambdaErrorMessage(output.Payload)
		}
		log.Printf("[eventsource] %s: %s", p.mapping.UUID, msg)
		p.updateResult("ERROR: " + msg)
		p.recordStreamTrace(pollStart, functionName, len(records), streamMs, lambdaMs, true, inv)
		return false
	}
	p.mu.Lock()
	p.mapping.LastStreamSequence = nextSeq
	if p.ctx.Err() == nil {
		_ = p.store.Save(p.mapping)
	}
	p.mu.Unlock()
	p.updateResult("OK")
	p.recordStreamTrace(pollStart, functionName, len(records), streamMs, lambdaMs, false, inv)
	return len(records) >= p.mapping.BatchSize
}

func (p *poller) addTrace(start time.Time, corrID string, status int, spans []tracesvc.Span) {
	p.traceStore.Add(&tracesvc.Trace{
		ID: uuid.NewString()[:8], CorrelationID: corrID, StartedAt: start,
		DurationMs: time.Since(start).Milliseconds(), Status: status, Spans: spans,
	})
}
func (p *poller) sqsTraceSpans(functionName string, msgs []*types.SQSMessage, msgCount int, sqsMs, lambdaMs int64, lambdaStatus string) []tracesvc.Span {
	maxRecv := 0
	for _, m := range msgs {
		if m != nil {
			maxRecv = max(maxRecv, m.ApproximateReceiveCount)
		}
	}
	return []tracesvc.Span{
		{Kind: "queue", Name: p.mapping.QueueName, DurationMs: sqsMs, Status: "ok", Meta: map[string]string{"msgCount": fmt.Sprint(msgCount), "receiveCount": fmt.Sprint(maxRecv)}},
		{Kind: "lambda", Name: functionName, DurationMs: lambdaMs, Status: lambdaStatus},
	}
}
func (p *poller) recordTrace(start time.Time, functionName string, msgs []*types.SQSMessage, sqsDurationMs, lambdaDurationMs int64, msgCount, failCount int, inv *tracesvc.Invocation) {
	if p.traceStore == nil {
		inv.Finish(func([]tracesvc.Span) {})
		return
	}
	status, lambdaStatus := 200, "ok"
	if failCount > 0 {
		status, lambdaStatus = 500, "error"
	}
	spans := p.sqsTraceSpans(functionName, msgs, msgCount, sqsDurationMs, lambdaDurationMs, lambdaStatus)
	corrID := cmp.Or(correlationIDFromSQSMessageAttributes(msgs), tracesvc.NewCorrelationID())
	durationMs := time.Since(start).Milliseconds()
	inv.Finish(func(subSpans []tracesvc.Span) {
		if !p.recordDistributedBatch(start, functionName, msgs, sqsDurationMs, lambdaDurationMs, status, lambdaStatus, subSpans) {
			p.traceStore.Add(&tracesvc.Trace{ID: uuid.NewString()[:8], CorrelationID: corrID, StartedAt: start, DurationMs: durationMs, Status: status, Spans: append(spans, subSpans...)})
		}
	})
}
func (p *poller) recordStreamTrace(start time.Time, functionName string, recordCount int, streamDurationMs, lambdaDurationMs int64, failed bool, inv *tracesvc.Invocation) {
	if p.traceStore == nil {
		inv.Finish(func([]tracesvc.Span) {})
		return
	}
	status, lambdaStatus := 200, "ok"
	if failed {
		status, lambdaStatus = 500, "error"
	}
	durationMs, sourceName := time.Since(start).Milliseconds(), p.mapping.SourceName
	inv.Finish(func(subSpans []tracesvc.Span) {
		p.traceStore.Add(&tracesvc.Trace{
			ID: uuid.NewString()[:8], StartedAt: start, DurationMs: durationMs, Status: status,
			Spans: append([]tracesvc.Span{
				{Kind: "dynamodb", Name: sourceName, DurationMs: streamDurationMs, Status: "ok", Meta: map[string]string{"recordCount": fmt.Sprint(recordCount)}},
				{Kind: "lambda", Name: functionName, DurationMs: lambdaDurationMs, Status: lambdaStatus},
			}, subSpans...),
		})
	})
}
func (p *poller) recordDistributedBatch(start time.Time, functionName string, msgs []*types.SQSMessage, sqsDurationMs, lambdaDurationMs int64, status int, lambdaStatus string, subSpans []tracesvc.Span) bool {
	type group struct {
		ctx  *tracesvc.Context
		msgs []*types.SQSMessage
	}
	groups := map[string]*group{}
	var untraced []*types.SQSMessage
	for _, msg := range msgs {
		if ctx := tracesvc.ContextFromSQSMessage(msg); ctx == nil {
			untraced = append(untraced, msg)
		} else {
			if groups[ctx.TraceID] == nil {
				groups[ctx.TraceID] = &group{ctx: ctx}
			}
			groups[ctx.TraceID].msgs = append(groups[ctx.TraceID].msgs, msg)
		}
	}
	if len(groups) == 0 {
		return false
	}
	invocationID, lambdaStart := "tarn:lambda:"+uuid.NewString(), start.Add(time.Duration(sqsDurationMs)*time.Millisecond)
	for _, g := range groups {
		spans, messageIDs := make([]tracesvc.Span, 0, len(g.msgs)+1+len(subSpans)), make([]string, 0, len(g.msgs))
		for _, msg := range g.msgs {
			messageIDs = append(messageIDs, msg.MessageId)
			spans = append(spans, tracesvc.Span{
				ID: invocationID + ":receive:" + msg.MessageId, ParentID: tracesvc.QueueSpanID(msg.MessageId),
				StartedAt: &start, DurationMs: sqsDurationMs, Kind: "queue", Name: p.mapping.QueueName, Status: "ok",
				Meta: map[string]string{"operation": "ReceiveMessage", "messageId": msg.MessageId, "receiveCount": fmt.Sprint(msg.ApproximateReceiveCount)},
			})
		}
		spans = append(spans, tracesvc.Span{
			ID: invocationID, ParentID: spans[0].ID, StartedAt: &lambdaStart,
			Kind: "lambda", Name: functionName, DurationMs: lambdaDurationMs, Status: lambdaStatus,
			Meta: map[string]string{"batchMessageIds": strings.Join(messageIDs, ","), "batchSize": fmt.Sprint(len(msgs)), "invocationId": invocationID},
		})
		for _, sub := range subSpans {
			sub.ParentID, sub.StartedAt = invocationID, &lambdaStart
			spans = append(spans, sub)
		}
		p.traceStore.RecordJoined(g.ctx, p.store.cfg.AccountID, &tracesvc.Trace{StartedAt: start, Status: status, Spans: spans})
	}
	if len(untraced) > 0 {
		p.addTrace(start, correlationIDFromSQSMessageAttributes(untraced), status, append(p.sqsTraceSpans(functionName, untraced, len(untraced), sqsDurationMs, lambdaDurationMs, lambdaStatus), subSpans...))
	}
	return true
}

func correlationIDFromSQSMessageAttributes(msgs []*types.SQSMessage) string {
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		for _, key := range []string{"correlationId", "CorrelationId", "x-correlation-id"} {
			if attr := msg.MessageAttributes[key]; attr != nil {
				if v := strings.TrimSpace(attr.StringValue); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func (p *poller) handleReceiveError(err error, op string) {
	if strings.Contains(strings.ToLower(err.Error()), "not found") {
		p.disableWithError(err)
		return
	}
	log.Printf("[eventsource] %s: %s: %v", p.mapping.UUID, op, err)
	p.updateResult(fmt.Sprintf("ERROR: %v", err))
}
func (p *poller) resetNotFound() {
	p.mu.Lock()
	p.notFoundStreak = 0
	p.mu.Unlock()
}
func (p *poller) updateResult(result string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setResultLocked(result)
}
func (p *poller) setResultLocked(result string) {
	p.mapping.LastProcessingResult, p.mapping.LastModified = result, time.Now().UTC()
	if p.ctx.Err() == nil {
		_ = p.store.Save(p.mapping)
	}
}
func (p *poller) functionName() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if name := normalizeLambdaFunctionName(p.mapping.FunctionName); name != p.mapping.FunctionName {
		p.mapping.FunctionName = name
		if p.ctx.Err() == nil {
			_ = p.store.Save(p.mapping)
		}
	}
	return p.mapping.FunctionName
}
func (p *poller) disableWithError(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notFoundStreak++
	if p.notFoundStreak < maxConsecutiveNotFoundRetries {
		log.Printf("[eventsource] %s: resource not found, will retry (%d/%d): %v", p.mapping.UUID, p.notFoundStreak, maxConsecutiveNotFoundRetries, err)
		p.setResultLocked(fmt.Sprintf("ERROR: %v", err))
		return
	}
	if !p.mapping.Enabled && p.mapping.State == "Disabled" {
		return
	}
	p.mapping.Enabled, p.mapping.State = false, "Disabled"
	msg := fmt.Sprintf("DISABLED: resource not found after %d retries: %v", maxConsecutiveNotFoundRetries, err)
	log.Printf("[eventsource] %s: %s", p.mapping.UUID, msg)
	p.setResultLocked(msg)
	p.stop()
}

func lambdaErrorMessage(payload []byte) string {
	var e struct {
		ErrorMessage string `json:"errorMessage"`
		ErrorType    string `json:"errorType"`
	}
	if json.Unmarshal(payload, &e) != nil || e.ErrorMessage == "" {
		return string(payload)
	}
	if e.ErrorType != "" {
		return e.ErrorType + ": " + e.ErrorMessage
	}
	return e.ErrorMessage
}
func lambdaReturnedError(output *types.InvokeOutput) bool {
	if output == nil || len(output.Payload) == 0 {
		return false
	}
	var e struct {
		ErrorType string `json:"errorType"`
	}
	return json.Unmarshal(output.Payload, &e) == nil && e.ErrorType != ""
}
func parseBatchItemFailures(output *types.InvokeOutput, msgs []*types.SQSMessage, reportPartial ...bool) map[string]bool {
	if output.FunctionError != "" || lambdaReturnedError(output) {
		ids := make(map[string]bool, len(msgs))
		for _, m := range msgs {
			ids[m.MessageId] = true
		}
		return ids
	}
	if (len(reportPartial) > 0 && !reportPartial[0]) || len(output.Payload) == 0 {
		return nil
	}
	var resp struct {
		BatchItemFailures []struct {
			ItemIdentifier string `json:"itemIdentifier"`
		} `json:"batchItemFailures"`
	}
	if json.Unmarshal(output.Payload, &resp) != nil || len(resp.BatchItemFailures) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(resp.BatchItemFailures))
	for _, item := range resp.BatchItemFailures {
		ids[item.ItemIdentifier] = true
	}
	return ids
}

func matchesFilterPattern(msg *types.SQSMessage, pattern string) bool {
	if pattern == "" {
		return true
	}
	var fp map[string]any
	if json.Unmarshal([]byte(pattern), &fp) != nil {
		return false
	}
	for key, rawCond := range fp {
		conditions, ok := rawCond.(map[string]any)
		if !ok || key != "body" {
			return false
		}
		var body map[string]any
		var wrapped string
		if json.Unmarshal([]byte(msg.Body), &body) != nil &&
			!(json.Unmarshal([]byte(msg.Body), &wrapped) == nil && json.Unmarshal([]byte(wrapped), &body) == nil) &&
			!(strings.Contains(msg.Body, `\"`) && json.Unmarshal([]byte(strings.ReplaceAll(msg.Body, `\"`, `"`)), &body) == nil) {
			return false
		}
		for field, rawAllowed := range conditions {
			actual, exists := body[field]
			allowed, ok := rawAllowed.([]any)
			if !exists || !ok {
				return false
			}
			actualStr := fmt.Sprint(actual)
			if !slices.ContainsFunc(allowed, func(v any) bool {
				if cond, ok := v.(map[string]any); ok {
					prefix, ok := cond["prefix"].(string)
					return ok && strings.HasPrefix(actualStr, prefix)
				}
				return fmt.Sprint(v) == actualStr
			}) {
				return false
			}
		}
	}
	return true
}

type sqsMessageAttribute struct {
	StringValue            string   `json:"stringValue,omitempty"`
	StringValueCompat      string   `json:"StringValue,omitempty"`
	Value                  string   `json:"Value,omitempty"`
	BinaryValue            string   `json:"binaryValue,omitempty"`
	BinaryValueCompat      string   `json:"BinaryValue,omitempty"`
	DataType               string   `json:"dataType"`
	DataTypeCompat         string   `json:"DataType,omitempty"`
	StringListValues       []string `json:"stringListValues"`
	BinaryListValues       []string `json:"binaryListValues"`
	StringListValuesCompat []string `json:"StringListValues,omitempty"`
	BinaryListValuesCompat []string `json:"BinaryListValues,omitempty"`
}
type sqsEventRecord struct {
	MessageId               string                         `json:"messageId"`
	ReceiptHandle           string                         `json:"receiptHandle"`
	Body                    string                         `json:"body"`
	Md5OfBody               string                         `json:"md5OfBody"`
	EventSource             string                         `json:"eventSource"`
	EventSourceARN          string                         `json:"eventSourceARN"`
	AwsRegion               string                         `json:"awsRegion"`
	Attributes              map[string]string              `json:"attributes"`
	MessageAttributes       map[string]sqsMessageAttribute `json:"messageAttributes"`
	MessageAttributesCompat map[string]sqsMessageAttribute `json:"MessageAttributes,omitempty"`
}

func makeSQSEventRecord(msg *types.SQSMessage, eventSourceArn string) sqsEventRecord {
	attrs := map[string]string{
		"ApproximateReceiveCount": fmt.Sprint(msg.ApproximateReceiveCount), "SentTimestamp": fmt.Sprint(msg.SentTimestamp),
		"ApproximateFirstReceiveTimestamp": fmt.Sprint(msg.ApproximateFirstReceiveTimestamp), "SenderId": "AIDAIENQZJOLO23YVJ4VO",
	}
	if msg.MessageGroupId != "" {
		attrs["MessageGroupId"] = msg.MessageGroupId
	}
	if msg.MessageDeduplicationId != "" {
		attrs["MessageDeduplicationId"] = msg.MessageDeduplicationId
	}
	msgAttrs := make(map[string]sqsMessageAttribute, len(msg.MessageAttributes))
	for k, v := range msg.MessageAttributes {
		if v == nil {
			continue
		}
		binVal := base64.StdEncoding.EncodeToString(v.BinaryValue)
		msgAttrs[k] = sqsMessageAttribute{
			StringValue: v.StringValue, StringValueCompat: v.StringValue, Value: v.StringValue,
			BinaryValue: binVal, BinaryValueCompat: binVal, DataType: v.DataType, DataTypeCompat: v.DataType,
			StringListValues: []string{}, BinaryListValues: []string{},
			StringListValuesCompat: []string{}, BinaryListValuesCompat: []string{},
		}
	}
	return sqsEventRecord{
		MessageId: msg.MessageId, ReceiptHandle: msg.ReceiptHandle, Body: msg.Body, Md5OfBody: msg.MD5OfBody,
		EventSource: "aws:sqs", EventSourceARN: eventSourceArn, AwsRegion: "us-east-1",
		Attributes: attrs, MessageAttributes: msgAttrs, MessageAttributesCompat: msgAttrs,
	}
}
