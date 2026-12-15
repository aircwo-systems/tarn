package pipes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	logssvc "github.com/aircwo-systems/tarn/internal/logs"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const (
	streamLongPollSeconds = 20
	pollerStopGrace       = 2 * time.Second
	errorBackoffMin       = 100 * time.Millisecond
	errorBackoffMax       = 2 * time.Second
	enrichmentTimeout     = 5 * time.Minute
)

type poller struct {
	pipe   *types.Pipe
	svc    *Service
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	seq    string
}

func newPoller(p *types.Pipe, svc *Service) *poller {
	ctx, cancel := context.WithCancel(context.Background())
	return &poller{
		pipe:   clonePipe(p),
		svc:    svc,
		ctx:    ctx,
		cancel: cancel,
		seq:    p.LastStreamSequence,
	}
}

func (p *poller) start() {
	log.Printf("[pipes] %s: starting poller source=%s target=%s", p.pipe.Name, p.pipe.Source, p.pipe.Target)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.run()
	}()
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

func (p *poller) ddbParams() *types.PipeSourceDynamoDBStreamParameters {
	if p.pipe.SourceParameters != nil && p.pipe.SourceParameters.DynamoDBStreamParameters != nil {
		return p.pipe.SourceParameters.DynamoDBStreamParameters
	}
	return normalizeSourceParams(nil).DynamoDBStreamParameters
}

func (p *poller) batchSize() int {
	if ddb := p.ddbParams(); ddb.BatchSize != nil && *ddb.BatchSize > 0 {
		return *ddb.BatchSize
	}
	return defaultBatchSize
}

func (p *poller) batchWindow() time.Duration {
	if ddb := p.ddbParams(); ddb.MaximumBatchingWindowInSeconds != nil && *ddb.MaximumBatchingWindowInSeconds > 0 {
		return time.Duration(*ddb.MaximumBatchingWindowInSeconds) * time.Second
	}
	return 0
}

func (p *poller) run() {
	backoff := errorBackoffMin
	for p.ctx.Err() == nil {
		records, nextSeq, err := p.readBatch()
		if err != nil {
			if p.ctx.Err() != nil {
				return
			}
			p.recordError(err)
			if !p.sleep(backoff) {
				return
			}
			backoff = min(backoff*2, errorBackoffMax)
			continue
		}
		backoff = errorBackoffMin
		if len(records) == 0 {
			continue
		}
		if p.processBatchWithRetry(records) {
			p.advanceSequence(nextSeq)
		}
	}
}

func (p *poller) readBatch() ([]*types.StreamRecord, string, error) {
	if p.svc.streams == nil {
		return nil, "", fmt.Errorf("dynamodb stream store unavailable")
	}
	limit := p.batchSize()
	records, nextSeq, err := p.pollOnce(p.seq, limit, streamLongPollSeconds)
	if err != nil || len(records) == 0 {
		return records, nextSeq, err
	}

	window := p.batchWindow()
	if window <= 0 || len(records) >= limit {
		return records, nextSeq, nil
	}

	// Accumulate more records until BatchSize or MaximumBatchingWindowInSeconds.
	deadline := time.Now().Add(window)
	curSeq := nextSeq
	for len(records) < limit && p.ctx.Err() == nil {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		waitSec := max(1, int((rem+time.Second-1)/time.Second))
		more, moreSeq, err := p.pollOnce(curSeq, limit-len(records), waitSec)
		if err != nil || len(more) == 0 {
			break
		}
		records = append(records, more...)
		curSeq = moreSeq
	}
	return records, curSeq, nil
}

func (p *poller) pollOnce(afterSeq string, limit, waitSec int) ([]*types.StreamRecord, string, error) {
	if w, ok := p.svc.streams.(waitingStreamReader); ok {
		return w.StreamBatchUntil(p.pipe.Source, afterSeq, limit, waitSec, p.ctx.Done())
	}
	records, nextSeq, err := p.svc.streams.StreamBatch(p.pipe.Source, afterSeq, limit)
	if err == nil && len(records) == 0 {
		p.sleep(100 * time.Millisecond)
	}
	return records, nextSeq, err
}

func (p *poller) processBatchWithRetry(records []*types.StreamRecord) bool {
	ddb := p.ddbParams()
	maxRetries := defaultMaxRetryAttempts
	if ddb.MaximumRetryAttempts != nil {
		maxRetries = *ddb.MaximumRetryAttempts
	}
	maxAgeSec := defaultMaxRecordAgeSec
	if ddb.MaximumRecordAgeInSeconds != nil {
		maxAgeSec = *ddb.MaximumRecordAgeInSeconds
	}
	bisect := ddb.OnPartialBatchItemFailure == "AUTOMATIC_BISECT"

	return p.deliverSlice(records, maxRetries, maxAgeSec, bisect)
}

func (p *poller) deliverSlice(records []*types.StreamRecord, maxRetries, maxAgeSec int, bisect bool) bool {
	attempt := 0
	backoff := errorBackoffMin
	for {
		if p.ctx.Err() != nil {
			return false
		}
		// Drop records older than MaximumRecordAgeInSeconds on retry.
		if maxAgeSec > 0 && attempt > 0 {
			cutoff := float64(time.Now().Add(-time.Duration(maxAgeSec) * time.Second).Unix())
			var fresh []*types.StreamRecord
			for _, rec := range records {
				if rec.Dynamodb.ApproximateCreationDateTime == 0 || rec.Dynamodb.ApproximateCreationDateTime >= cutoff {
					fresh = append(fresh, rec)
				} else {
					p.sendToDLQ(rec, fmt.Errorf("record exceeded MaximumRecordAgeInSeconds (%d)", maxAgeSec))
				}
			}
			records = fresh
			if len(records) == 0 {
				return true
			}
		}

		err := p.executePipeline(records)
		if err == nil {
			return true
		}
		p.recordError(err)

		if bisect && len(records) > 1 {
			mid := len(records) / 2
			okL := p.deliverSlice(records[:mid], maxRetries, maxAgeSec, true)
			okR := p.deliverSlice(records[mid:], maxRetries, maxAgeSec, true)
			return okL && okR
		}

		if maxRetries >= 0 && attempt >= maxRetries {
			for _, rec := range records {
				p.sendToDLQ(rec, err)
			}
			p.svc.store.UpdateRuntime(p.pipe.Name, func(st *types.Pipe) {
				st.FailedCount += int64(len(records))
			})
			return true
		}

		attempt++
		if !p.sleep(backoff) {
			return false
		}
		backoff = min(backoff*2, errorBackoffMax)
	}
}

func (p *poller) executePipeline(records []*types.StreamRecord) error {
	start := time.Now().UTC()
	ddb := p.ddbParams()

	// Stage 1: StartingPosition=AT_TIMESTAMP filter + FilterCriteria
	var fc *types.FilterCriteria
	if p.pipe.SourceParameters != nil {
		fc = p.pipe.SourceParameters.FilterCriteria
	}

	rawMatched := make([][]byte, 0, len(records))
	filteredOut := int64(0)
	for _, rec := range records {
		if ddb.StartingPosition == "AT_TIMESTAMP" && ddb.StartingPositionTimestamp != nil {
			if rec.Dynamodb.ApproximateCreationDateTime > 0 && rec.Dynamodb.ApproximateCreationDateTime < *ddb.StartingPositionTimestamp {
				filteredOut++
				continue
			}
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("marshal stream record: %w", err)
		}
		if !matchesFilterCriteria(fc, raw) {
			filteredOut++
			continue
		}
		rawMatched = append(rawMatched, raw)
	}

	p.svc.store.UpdateRuntime(p.pipe.Name, func(st *types.Pipe) {
		st.ReceivedCount += int64(len(records))
		st.FilteredCount += filteredOut
	})

	if len(rawMatched) == 0 {
		p.logExecution("TRACE", "all records filtered out", map[string]any{"received": len(records), "filtered": filteredOut})
		return nil
	}

	tplCtx := templateContext{
		PipeArn:       p.pipe.Arn,
		PipeName:      p.pipe.Name,
		TargetArn:     p.pipe.Target,
		IngestionTime: start,
	}

	// Stage 2: Optional Enrichment (Lambda)
	items := rawMatched
	var enrichSpan *tracesvc.Span
	if p.pipe.Enrichment != "" {
		eStart := time.Now()
		enriched, err := p.runEnrichment(rawMatched, tplCtx)
		durMs := time.Since(eStart).Milliseconds()
		status := "ok"
		if err != nil {
			status = "error"
		}
		enrichSpan = &tracesvc.Span{
			Kind:       "lambda",
			Name:       p.pipe.Enrichment,
			DurationMs: durMs,
			Status:     status,
			Meta:       map[string]string{"stage": "enrichment", "pipe": p.pipe.Name},
		}
		if err != nil {
			p.recordTrace(start, "error", len(records), 0, enrichSpan, err)
			return err
		}
		items = enriched
		if len(items) == 0 {
			p.logExecution("INFO", "enrichment dropped batch", map[string]any{"received": len(records)})
			p.recordTrace(start, "ok", len(records), 0, enrichSpan, nil)
			return nil
		}
	}

	// Stage 3: Target Delivery (EventBridge Event Bus)
	busName, ok := parseEventBusARN(p.pipe.Target)
	if !ok {
		return fmt.Errorf("invalid target event bus ARN: %s", p.pipe.Target)
	}
	if p.svc.eventBus == nil {
		return fmt.Errorf("eventbridge service unavailable")
	}

	entries, err := p.buildEventEntries(busName, items, tplCtx)
	if err != nil {
		p.recordTrace(start, "error", len(records), 0, enrichSpan, err)
		return err
	}

	// AWS PutEvents accepts at most 10 entries per call.
	for i := 0; i < len(entries); i += maxPutEventsBatch {
		chunk := entries[i:min(i+maxPutEventsBatch, len(entries))]
		results, failed, err := p.svc.eventBus.PutEvents(chunk)
		if err != nil {
			p.recordTrace(start, "error", len(records), i, enrichSpan, err)
			return fmt.Errorf("eventbridge PutEvents: %w", err)
		}
		if failed > 0 {
			msg := fmt.Sprintf("eventbridge PutEvents failed for %d/%d entries", failed, len(chunk))
			for _, res := range results {
				if res.ErrorCode != "" {
					msg = fmt.Sprintf("eventbridge PutEvents failed (%s): %s", res.ErrorCode, res.ErrorMessage)
					break
				}
			}
			err := fmt.Errorf("%s", msg)
			p.recordTrace(start, "error", len(records), i, enrichSpan, err)
			return err
		}
	}

	deliveredAt := time.Now().UTC()
	p.svc.store.UpdateRuntime(p.pipe.Name, func(st *types.Pipe) {
		st.DeliveredCount += int64(len(entries))
		st.LastError = ""
		st.LastDeliveredAt = &deliveredAt
	})
	p.logExecution("INFO", "delivered events to EventBridge", map[string]any{
		"bus":       busName,
		"received":  len(records),
		"filtered":  filteredOut,
		"delivered": len(entries),
	})
	p.recordTrace(start, "ok", len(records), len(entries), enrichSpan, nil)
	return nil
}

func (p *poller) runEnrichment(records [][]byte, ctx templateContext) ([][]byte, error) {
	if p.svc.lambda == nil {
		return nil, fmt.Errorf("lambda service unavailable for enrichment %s", p.pipe.Enrichment)
	}
	var payloadBuf bytes.Buffer
	payloadBuf.WriteByte('[')
	for i, raw := range records {
		if i > 0 {
			payloadBuf.WriteByte(',')
		}
		if p.pipe.EnrichmentParameters != nil && strings.TrimSpace(p.pipe.EnrichmentParameters.InputTemplate) != "" {
			rendered, err := renderInputTemplate(p.pipe.EnrichmentParameters.InputTemplate, raw, ctx)
			if err != nil {
				return nil, fmt.Errorf("enrichment InputTemplate: %w", err)
			}
			payloadBuf.WriteString(rendered)
		} else {
			payloadBuf.Write(raw)
		}
	}
	payloadBuf.WriteByte(']')

	invCtx, cancel := context.WithTimeout(p.ctx, enrichmentTimeout)
	defer cancel()
	out, err := p.svc.lambda.Invoke(invCtx, &types.InvokeInput{
		FunctionName:   p.pipe.Enrichment,
		Payload:        payloadBuf.Bytes(),
		InvocationType: "RequestResponse",
	})
	if err != nil {
		return nil, fmt.Errorf("enrichment invoke %s: %w", p.pipe.Enrichment, err)
	}
	if out.FunctionError != "" {
		return nil, fmt.Errorf("enrichment function error (%s): %s", out.FunctionError, strings.TrimSpace(string(out.Payload)))
	}

	trimmed := bytes.TrimSpace(out.Payload)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`)) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("enrichment response array invalid JSON: %w", err)
		}
		outItems := make([][]byte, 0, len(arr))
		for _, elem := range arr {
			e := bytes.TrimSpace(elem)
			if len(e) == 0 || bytes.Equal(e, []byte("null")) {
				continue
			}
			outItems = append(outItems, e)
		}
		return outItems, nil
	}
	return [][]byte{trimmed}, nil
}

func (p *poller) buildEventEntries(busName string, items [][]byte, ctx templateContext) ([]types.PutEventsEntry, error) {
	var ebParams *types.PipeTargetEventBridgeEventBusParameters
	var inputTemplate string
	if p.pipe.TargetParameters != nil {
		ebParams = p.pipe.TargetParameters.EventBridgeEventBusParameters
		inputTemplate = strings.TrimSpace(p.pipe.TargetParameters.InputTemplate)
	}

	entries := make([]types.PutEventsEntry, 0, len(items))
	for _, item := range items {
		detail := string(item)
		if inputTemplate != "" {
			rendered, err := renderInputTemplate(inputTemplate, item, ctx)
			if err != nil {
				return nil, fmt.Errorf("target InputTemplate: %w", err)
			}
			detail = rendered
		}
		// EventBridge Detail must be a JSON string; if rendered value is not valid JSON
		// (e.g. a plain string template), wrap it as a JSON string? No—AWS requires valid JSON for Detail,
		// so pass rendered string directly when valid JSON, or wrap plain string in {"data": ...}?
		// Wait: AWS EventBridge PutEvents validates json.Valid(Detail), so if InputTemplate produced
		// valid JSON keep it verbatim.

		source := "Pipe " + p.pipe.Name
		detailType := defaultDDBEventDetailType
		var eventTime string
		var resources []string

		if ebParams != nil {
			if ebParams.Source != "" {
				if resolved := resolveDynamicField(ebParams.Source, item, ctx); resolved != "" {
					source = resolved
				}
			}
			if ebParams.DetailType != "" {
				if resolved := resolveDynamicField(ebParams.DetailType, item, ctx); resolved != "" {
					detailType = resolved
				}
			}
			if ebParams.Time != "" {
				if resolved := resolveDynamicField(ebParams.Time, item, ctx); resolved != "" {
					if ts, ok := parseEventTime(resolved); ok {
						eventTime = ts.Format(time.RFC3339Nano)
					}
				}
			}
			if len(ebParams.Resources) > 0 {
				resources = make([]string, 0, len(ebParams.Resources))
				for _, r := range ebParams.Resources {
					if resolved := resolveDynamicField(r, item, ctx); resolved != "" {
						resources = append(resources, resolved)
					}
				}
			}
		}

		entries = append(entries, types.PutEventsEntry{
			EventBusName: busName,
			Source:       source,
			DetailType:   detailType,
			Detail:       detail,
			Resources:    resources,
			Time:         eventTime,
		})
	}
	return entries, nil
}

func parseEventTime(v string) (time.Time, bool) {
	if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return ts.UTC(), true
	}
	if ts, err := time.Parse(time.RFC3339, v); err == nil {
		return ts.UTC(), true
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
		if f > 1e12 {
			// milliseconds
			return time.UnixMilli(int64(f)).UTC(), true
		}
		sec := int64(f)
		nsec := int64((f - float64(sec)) * 1e9)
		return time.Unix(sec, nsec).UTC(), true
	}
	return time.Time{}, false
}

func (p *poller) advanceSequence(seq string) {
	if seq == "" {
		return
	}
	p.seq = seq
	p.svc.store.UpdateRuntime(p.pipe.Name, func(st *types.Pipe) {
		st.LastStreamSequence = seq
	})
}

func (p *poller) recordError(err error) {
	log.Printf("[pipes] %s: %v", p.pipe.Name, err)
	p.svc.store.UpdateRuntime(p.pipe.Name, func(st *types.Pipe) {
		st.LastError = err.Error()
	})
	p.logExecution("ERROR", err.Error(), nil)
}

func (p *poller) sendToDLQ(rec *types.StreamRecord, cause error) {
	ddb := p.ddbParams()
	if ddb.DeadLetterConfig == nil || strings.TrimSpace(ddb.DeadLetterConfig.Arn) == "" || p.svc.sqs == nil {
		return
	}
	qName, ok := parseSQSQueueNameFromARN(ddb.DeadLetterConfig.Arn)
	if !ok {
		return
	}
	body, err := json.Marshal(map[string]any{
		"PipeArn":  p.pipe.Arn,
		"PipeName": p.pipe.Name,
		"Error":    cause.Error(),
		"Record":   rec,
	})
	if err != nil {
		return
	}
	attrs := map[string]*types.MessageAttribute{
		"PipeArn":      {DataType: "String", StringValue: p.pipe.Arn},
		"ErrorMessage": {DataType: "String", StringValue: cause.Error()},
	}
	if _, err := p.svc.sqs.SendMessage(qName, string(body), 0, attrs, "", ""); err != nil {
		log.Printf("[pipes] %s: send to DLQ %s failed: %v", p.pipe.Name, qName, err)
	}
}

func (p *poller) logExecution(level, message string, extra map[string]any) {
	lc := p.pipe.LogConfiguration
	if p.svc.logsSvc == nil || lc == nil || lc.CloudwatchLogsLogDestination == nil {
		return
	}
	if !shouldLogLevel(lc.Level, level) {
		return
	}
	group := parseLogGroupFromARN(lc.CloudwatchLogsLogDestination.LogGroupArn)
	if group == "" {
		return
	}
	payload := map[string]any{
		"pipeName": p.pipe.Name,
		"pipeArn":  p.pipe.Arn,
		"level":    level,
		"message":  message,
	}
	for k, v := range extra {
		payload[k] = v
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	p.svc.logsSvc.CreateLogGroup(group)
	p.svc.logsSvc.PutLogEvents(group, p.pipe.Name, []logssvc.LogEvent{{
		Timestamp:  time.Now().UTC(),
		Message:    string(b),
		Level:      logssvc.LogLevel(level),
		Source:     logssvc.LogSource("pipes"),
		StreamName: p.pipe.Name,
	}})
}

func shouldLogLevel(configured, eventLevel string) bool {
	rank := func(l string) int {
		switch strings.ToUpper(l) {
		case "ERROR":
			return 1
		case "INFO":
			return 2
		case "TRACE":
			return 3
		default:
			return 0
		}
	}
	c, e := rank(configured), rank(eventLevel)
	return c > 0 && e > 0 && e <= c
}

func (p *poller) recordTrace(start time.Time, status string, received, delivered int, enrichSpan *tracesvc.Span, err error) {
	if p.svc.traceStore == nil {
		return
	}
	ms := time.Since(start).Milliseconds()
	httpStatus := 200
	if status == "error" {
		httpStatus = 500
	}
	busName, _ := parseEventBusARN(p.pipe.Target)
	pipeMeta := map[string]string{
		"source":    p.pipe.Source,
		"target":    p.pipe.Target,
		"received":  strconv.Itoa(received),
		"delivered": strconv.Itoa(delivered),
	}
	if err != nil {
		pipeMeta["error"] = err.Error()
	}
	spans := []tracesvc.Span{
		{Kind: "dynamodb", Name: tableNameFromStreamARN(p.pipe.Source), Status: "ok", Meta: map[string]string{"streamArn": p.pipe.Source}},
		{Kind: "pipe", Name: p.pipe.Name, DurationMs: ms, Status: status, Meta: pipeMeta},
	}
	if enrichSpan != nil {
		spans = append(spans, *enrichSpan)
	}
	if delivered > 0 || status == "ok" {
		spans = append(spans, tracesvc.Span{Kind: "eventbridge", Name: busName, Status: status})
	}
	p.svc.traceStore.Add(&tracesvc.Trace{
		ID:         uuid.NewString()[:8],
		AccountID:  p.svc.cfg.AccountID,
		StartedAt:  start,
		DurationMs: ms,
		Status:     httpStatus,
		Method:     "PIPE",
		Path:       p.pipe.Name,
		Spans:      spans,
	})
}

func (p *poller) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-p.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
