package api

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/account"
	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	logssvc "github.com/aircwo-systems/tarn/internal/logs"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/vmihailenco/msgpack/v5"
	"github.com/vmihailenco/msgpack/v5/msgpcode"
)

const (
	maxDatadogBody  = 8 << 20
	maxDatadogSpans = 10000
	datadogV04Path  = "/v0.4/traces"
	datadogV07Path  = "/v0.7/traces"
)

var errDatadogTraceBatchSize = errors.New("too many trace chunks or spans")

func (s *Server) newDatadogMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{
			"version": "tarn", "endpoints": []string{datadogV04Path, datadogV07Path}, "client_drop_p0s": false,
		})
	})
	for _, path := range [...]string{datadogV04Path, datadogV07Path} {
		mux.HandleFunc("PUT "+path, s.datadogTraces)
		mux.HandleFunc("POST "+path, s.datadogTraces)
	}
	mux.HandleFunc("POST /api/v2/logs", s.datadogLogs)
	mux.HandleFunc("POST /v1/input", s.datadogLogs)
	mux.HandleFunc("POST /v0.7/config", http.NotFound)
	return mux
}

type datadogSpan struct {
	TraceID  uint64             `json:"trace_id" msgpack:"trace_id"`
	SpanID   uint64             `json:"span_id" msgpack:"span_id"`
	ParentID uint64             `json:"parent_id" msgpack:"parent_id"`
	Name     string             `json:"name" msgpack:"name"`
	Service  string             `json:"service" msgpack:"service"`
	Resource string             `json:"resource" msgpack:"resource"`
	Type     string             `json:"type" msgpack:"type"`
	Start    int64              `json:"start" msgpack:"start"`
	Duration int64              `json:"duration" msgpack:"duration"`
	Error    int32              `json:"error" msgpack:"error"`
	Meta     map[string]string  `json:"meta" msgpack:"meta"`
	Metrics  map[string]float64 `json:"metrics" msgpack:"metrics"`
}

type datadogTracerPayload struct {
	Chunks datadogTraceList[datadogTraceChunk] `msgpack:"chunks"`
	Tags   map[string]string                   `msgpack:"tags"`
}

type datadogTraceChunk struct {
	Spans datadogTraceList[datadogSpan] `msgpack:"spans"`
	Tags  map[string]string             `msgpack:"tags"`
}

type datadogTraceList[T any] []T

func (list *datadogTraceList[T]) DecodeMsgpack(dec *msgpack.Decoder) error {
	n, err := dec.DecodeArrayLen()
	if err != nil || n < 0 {
		return err
	}
	if n > maxDatadogSpans {
		return errDatadogTraceBatchSize
	}
	items := make([]T, 0, min(n, 64))
	for range n {
		var item T
		if err := dec.Decode(&item); err != nil {
			return err
		}
		items = append(items, item)
	}
	*list = items
	return nil
}

func datadogBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxDatadogBody)
	var reader io.Reader = r.Body
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, "invalid gzip body", http.StatusBadRequest)
			return nil, false
		}
		defer gz.Close()
		reader = gz
	default:
		http.Error(w, "unsupported content encoding", http.StatusUnsupportedMediaType)
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(reader, maxDatadogBody+1))
	var tooLarge *http.MaxBytesError
	if len(body) > maxDatadogBody || errors.As(err, &tooLarge) {
		http.Error(w, "Datadog payload exceeds 8 MiB", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

func (s *Server) datadogAccount(r *http.Request, tagged string) (string, error) {
	explicit := cmp.Or(strings.TrimSpace(r.Header.Get("X-Tarn-Account-Id")), account.FromRequest(r, ""))
	if explicit != "" && tagged != "" && explicit != tagged {
		return "", fmt.Errorf("account header and tarn.account_id tag disagree")
	}
	id := cmp.Or(explicit, tagged, s.cfg.AccountID)
	if !validAccountID(id) {
		return "", ErrInvalidAccountID
	}
	return id, nil
}

func (s *Server) datadogAccounts(w http.ResponseWriter, accounts map[string]struct{}) (map[string]*HandlerSet, bool) {
	resolved := make(map[string]*HandlerSet, len(accounts))
	for id := range accounts {
		if s.registry.IsArchived(id) {
			writeAccountArchived(w, id)
			return nil, false
		}
		hs := s.registry.get(id)
		if hs == nil || hs.Logs == nil {
			http.Error(w, "account telemetry unavailable", http.StatusServiceUnavailable)
			return nil, false
		}
		resolved[id] = hs
	}
	return resolved, true
}

func (s *Server) datadogTraces(w http.ResponseWriter, r *http.Request) {
	if s.traceStore == nil {
		http.Error(w, "trace store unavailable", http.StatusServiceUnavailable)
		return
	}
	body, ok := datadogBody(w, r)
	if !ok {
		return
	}
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	isMsgpack := ct == "application/msgpack" || ct == "application/x-msgpack"
	v07 := r.URL.Path == datadogV07Path
	if !isMsgpack {
		if v07 {
			http.Error(w, "expected application/msgpack", http.StatusUnsupportedMediaType)
			return
		}
		if ct != awsproto.ContentJSON {
			http.Error(w, "expected application/msgpack or application/json", http.StatusUnsupportedMediaType)
			return
		}
	}

	payload, err := decodeDatadogTraces(body, v07, isMsgpack)
	if errors.Is(err, errDatadogTraceBatchSize) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	accounts := make(map[string]struct{})
	imports := make([]*tracesvc.Trace, 0, len(payload.Chunks))
	count := 0
	for _, chunk := range payload.Chunks {
		if len(chunk.Spans) == 0 {
			continue
		}
		if count += len(chunk.Spans); count > maxDatadogSpans {
			http.Error(w, "too many spans", http.StatusRequestEntityTooLarge)
			return
		}
		trace, err := s.datadogChunk(r, chunk, payload.Tags)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		accounts[trace.AccountID] = struct{}{}
		imports = append(imports, trace)
	}
	if _, ok := s.datadogAccounts(w, accounts); !ok {
		return
	}
	if err := s.traceStore.Merge(imports...); err != nil {
		http.Error(w, "failed to store trace", http.StatusInternalServerError)
		return
	}
	s.touchAll(accounts)
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"rate_by_service": map[string]float64{}})
}

func decodeDatadogTraces(body []byte, v07, isMsgpack bool) (datadogTracerPayload, error) {
	var payload datadogTracerPayload
	if v07 {
		invalid := errors.New("invalid Datadog v0.7 traces")
		if len(body) == 0 || (!msgpcode.IsFixedMap(body[0]) && body[0] != msgpcode.Map16 && body[0] != msgpcode.Map32) {
			return payload, invalid
		}
		rd := bytes.NewReader(body)
		err := msgpack.NewDecoder(rd).Decode(&payload)
		if errors.Is(err, errDatadogTraceBatchSize) {
			return payload, err
		}
		if err != nil || payload.Chunks == nil || rd.Len() != 0 {
			return payload, invalid
		}
		return payload, nil
	}
	var chunks [][]datadogSpan
	unmarshal := json.Unmarshal
	if isMsgpack {
		unmarshal = msgpack.Unmarshal
	}
	if unmarshal(body, &chunks) != nil || chunks == nil {
		return payload, errors.New("invalid Datadog v0.4 traces")
	}
	payload.Chunks = make([]datadogTraceChunk, len(chunks))
	for i, spans := range chunks {
		payload.Chunks[i].Spans = spans
	}
	return payload, nil
}

func (s *Server) datadogChunk(r *http.Request, chunk datadogTraceChunk, payloadTags map[string]string) (*tracesvc.Trace, error) {
	traceID := chunk.Spans[0].TraceID
	var tagged, high string
	readTags := func(tags map[string]string) error {
		if id := tags["tarn.account_id"]; id != "" {
			if tagged != "" && tagged != id {
				return errors.New("trace chunk contains multiple accounts")
			}
			tagged = id
		}
		if v := strings.ToLower(tags["_dd.p.tid"]); v != "" {
			if _, err := strconv.ParseUint(v, 16, 64); len(v) != 16 || err != nil || (high != "" && high != v) {
				return errors.New("invalid 128-bit trace ID")
			}
			high = v
		}
		return nil
	}
	if err := readTags(payloadTags); err != nil {
		return nil, err
	}
	if err := readTags(chunk.Tags); err != nil {
		return nil, err
	}
	seen := make(map[uint64]bool, len(chunk.Spans))
	spans := make([]tracesvc.Span, 0, len(chunk.Spans))
	for _, sp := range chunk.Spans {
		if sp.TraceID == 0 || sp.TraceID != traceID || sp.SpanID == 0 || seen[sp.SpanID] || sp.Start <= 0 || sp.Duration < 0 || sp.Duration > math.MaxInt64-sp.Start {
			return nil, fmt.Errorf("invalid Datadog span IDs or timing")
		}
		seen[sp.SpanID] = true
		if err := readTags(sp.Meta); err != nil {
			return nil, err
		}
		spans = append(spans, convertDatadogSpan(sp))
	}
	id, err := s.datadogAccount(r, tagged)
	if err != nil {
		return nil, err
	}
	return &tracesvc.Trace{
		ID: fmt.Sprintf("dd:%s:%s%016x", id, cmp.Or(high, "0000000000000000"), traceID),
		AccountID: id, CorrelationID: strconv.FormatUint(traceID, 10), Spans: spans,
	}, nil
}

func convertDatadogSpan(sp datadogSpan) tracesvc.Span {
	meta := make(map[string]string, len(sp.Meta)+4)
	for k, v := range sp.Meta {
		if !strings.HasPrefix(k, "_dd.") {
			meta[k] = v
		}
	}
	for k, v := range sp.Metrics {
		if !strings.HasPrefix(k, "_") {
			meta["metric."+k] = strconv.FormatFloat(v, 'g', -1, 64)
		}
	}
	meta["operation"], meta["resource"], meta["source"], meta["logGroup"] = sp.Name, sp.Resource, "datadog", "/services/"+sp.Service
	kind := sp.Type
	if kind == "" || kind == "web" {
		kind = "service"
	} else if kind == "sql" && meta["db.system"] != "" {
		kind = meta["db.system"]
	}
	code, _ := strconv.Atoi(meta["http.status_code"])
	status := tracesvc.StatusForHTTP(code)
	if sp.Error != 0 {
		status = "error"
	}
	start := time.Unix(0, sp.Start).UTC()
	span := tracesvc.Span{
		ID: strconv.FormatUint(sp.SpanID, 10), Kind: kind, Name: datadogSpanName(sp), Service: sp.Service,
		StartedAt: &start, DurationNs: sp.Duration, DurationMs: sp.Duration / int64(time.Millisecond), Status: status, Meta: meta,
	}
	if sp.ParentID != 0 {
		span.ParentID = strconv.FormatUint(sp.ParentID, 10)
	}
	return span
}

func datadogSpanName(sp datadogSpan) string {
	name := cmp.Or(sp.Resource, sp.Name, sp.Service)
	if method := sp.Meta["http.method"]; method != "" && name == method {
		route := sp.Meta["http.route"]
		if route == "" {
			if u, err := url.Parse(sp.Meta["http.url"]); err == nil {
				route = u.Path
			}
		}
		if route != "" {
			name += " " + route
		}
	}
	return name
}

type datadogLog struct {
	Message   json.RawMessage `json:"message"`
	Service   string          `json:"service"`
	Hostname  string          `json:"hostname"`
	Source    string          `json:"ddsource"`
	Tags      string          `json:"ddtags"`
	Status    string          `json:"status"`
	Level     string          `json:"level"`
	Timestamp json.RawMessage `json:"timestamp"`
	TraceID   json.RawMessage `json:"dd.trace_id"`
	SpanID    json.RawMessage `json:"dd.span_id"`
	DD        struct {
		TraceID json.RawMessage `json:"trace_id"`
		SpanID  json.RawMessage `json:"span_id"`
	} `json:"dd"`
}

func datadogID(raw json.RawMessage) string {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	v := strings.Trim(string(raw), `"`)
	var id uint64
	var err error
	if len(v) == 32 {
		if _, err = strconv.ParseUint(v[:16], 16, 64); err == nil {
			id, err = strconv.ParseUint(v[16:], 16, 64)
		}
	} else {
		id, err = strconv.ParseUint(v, 10, 64)
	}
	if err != nil || id == 0 {
		return ""
	}
	return strconv.FormatUint(id, 10)
}

func parseDatadogTimestamp(raw json.RawMessage) (time.Time, error) {
	if len(raw) == 0 {
		return time.Now().UTC(), nil
	}
	v := strings.Trim(string(raw), `"`)
	if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.UnixMilli(ms).UTC(), nil
	}
	for _, layout := range [...]string{time.RFC3339Nano, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, v); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid log timestamp")
}

func datadogLevel(status string) logssvc.LogLevel {
	switch level := logssvc.LogLevel(strings.ToUpper(status)); level {
	case logssvc.LevelDEBUG, logssvc.LevelINFO, logssvc.LevelWARN, logssvc.LevelERROR:
		return level
	case "WARNING":
		return logssvc.LevelWARN
	case "CRITICAL", "FATAL", "EMERGENCY":
		return logssvc.LevelERROR
	default:
		return logssvc.LevelINFO
	}
}

func (s *Server) datadogLogs(w http.ResponseWriter, r *http.Request) {
	body, ok := datadogBody(w, r)
	if !ok {
		return
	}
	var records []json.RawMessage
	if err := json.Unmarshal(body, &records); err != nil || records == nil || len(records) > maxDatadogSpans {
		http.Error(w, "expected a JSON array of Datadog logs", http.StatusBadRequest)
		return
	}
	type streamKey struct{ account, group, stream string }
	batches := make(map[streamKey][]logssvc.LogEvent)
	var order []streamKey
	accounts := make(map[string]struct{})
	for _, raw := range records {
		var rec datadogLog
		if err := json.Unmarshal(raw, &rec); err != nil || rec.Service == "" || strings.ContainsAny(rec.Service, "/\\\r\n") {
			http.Error(w, "each log requires a service name without path separators", http.StatusBadRequest)
			return
		}
		var tagged string
		for _, tag := range strings.Split(rec.Tags, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(tag), "tarn.account_id:"); ok {
				tagged = v
			}
		}
		id, err := s.datadogAccount(r, tagged)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		stamp, err := parseDatadogTimestamp(rec.Timestamp)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var inner datadogLog
		var msg string
		if json.Unmarshal(rec.Message, &msg) == nil {
			_ = json.Unmarshal([]byte(msg), &inner)
		}
		key := streamKey{id, "/services/" + rec.Service, cmp.Or(rec.Hostname, rec.Source, "datadog")}
		if _, exists := batches[key]; !exists {
			order = append(order, key)
		}
		accounts[id] = struct{}{}
		batches[key] = append(batches[key], logssvc.LogEvent{
			Timestamp: stamp, Message: string(raw), Level: datadogLevel(cmp.Or(rec.Status, rec.Level)), Source: logssvc.SourceOutput,
			TraceID: cmp.Or(datadogID(rec.TraceID), datadogID(rec.DD.TraceID), datadogID(inner.DD.TraceID)),
			SpanID:  cmp.Or(datadogID(rec.SpanID), datadogID(rec.DD.SpanID), datadogID(inner.DD.SpanID)),
		})
	}
	resolved, ok := s.datadogAccounts(w, accounts)
	if !ok {
		return
	}
	for _, key := range order {
		logs := resolved[key.account].Logs
		logs.CreateLogGroup(key.group)
		logs.PutLogEvents(key.group, key.stream, batches[key])
	}
	s.touchAll(accounts)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) touchAll(accounts map[string]struct{}) {
	for id := range accounts {
		s.registry.Touch(id)
	}
}
