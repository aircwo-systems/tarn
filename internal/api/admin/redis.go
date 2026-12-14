package admin

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	infrasvc "github.com/aircwo-systems/tarn/internal/infrastructure"
	"github.com/aircwo-systems/tarn/internal/redisviewer"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type redisSettingsPayload struct {
	Enabled bool `json:"enabled"`
}

type redisAuthPayload struct {
	DB       int    `json:"db"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	TLS      bool   `json:"tls,omitempty"`
}

type redisTargetSummary struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Host      string  `json:"host"`
	Port      int     `json:"port"`
	Status    string  `json:"status"`
	LatencyMs float64 `json:"latencyMs"`
	Version   string  `json:"version,omitempty"`
	Error     string  `json:"error,omitempty"`
	ProbedAt  string  `json:"probedAt"`
	Source    string  `json:"source,omitempty"`
	TLS       bool    `json:"tls,omitempty"`
}

type redisLambdaIntegration struct {
	FunctionName string `json:"functionName"`
	Runtime      string `json:"runtime"`
	State        string `json:"state"`
	Evidence     string `json:"evidence"`
	Source       string `json:"source"`
	LogGroup     string `json:"logGroup,omitempty"`
}

type redisSecretIntegration struct {
	Name        string `json:"name"`
	Arn         string `json:"arn"`
	Description string `json:"description,omitempty"`
}

type redisTraceIntegration struct {
	ID         string `json:"id"`
	StartedAt  string `json:"startedAt"`
	DurationMs int64  `json:"durationMs"`
	Status     int    `json:"status"`
	Method     string `json:"method,omitempty"`
	Path       string `json:"path,omitempty"`
	Reason     string `json:"reason"`
}

type redisIntegrations struct {
	Lambdas   []redisLambdaIntegration `json:"lambdas"`
	ECS       []ecsRefIntegration      `json:"ecs"`
	Secrets   []redisSecretIntegration `json:"secrets"`
	Traces    []redisTraceIntegration  `json:"traces"`
	LogGroups []string                 `json:"logGroups"`
}

type redisTargetDetailResponse struct {
	Target       redisTargetSummary      `json:"target"`
	Info         *redisviewer.ServerInfo `json:"info,omitempty"`
	InfoError    string                  `json:"infoError,omitempty"`
	Integrations redisIntegrations       `json:"integrations"`
}

func (h *Handler) redisViewerEnabled() bool {
	if h.redisViewer != nil {
		return h.redisViewer.Enabled()
	}
	return h.cfg != nil && h.cfg.RedisViewerEnabled
}

func (h *Handler) requireRedisViewer(w http.ResponseWriter) bool {
	if !h.redisViewerEnabled() {
		writeError(w, http.StatusForbidden, "Redis viewer is disabled. Enable it in Settings or start Tarn with --redis-viewer / --rv.")
		return false
	}
	return true
}

func (h *Handler) invalidateOverviewCache() {
	h.overview.mu.Lock()
	h.overview.computed = time.Time{}
	h.overview.mu.Unlock()
}

// RedisViewerSettings returns whether the conditional Redis viewer is enabled.
func (h *Handler) RedisViewerSettings(w http.ResponseWriter, _ *http.Request) {
	awsproto.WriteJSON(w, http.StatusOK, redisSettingsPayload{Enabled: h.redisViewerEnabled()})
}

// SetRedisViewerSettings enables or disables the Redis viewer at runtime.
func (h *Handler) SetRedisViewerSettings(w http.ResponseWriter, r *http.Request) {
	var req redisSettingsPayload
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	if h.redisViewer != nil {
		if err := h.redisViewer.SetEnabled(req.Enabled); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else if h.cfg != nil {
		h.cfg.RedisViewerEnabled = req.Enabled
	}
	h.invalidateOverviewCache()
	awsproto.WriteJSON(w, http.StatusOK, redisSettingsPayload{Enabled: h.redisViewerEnabled()})
}

func isRedisProbe(p infrasvc.ProbeResult) bool {
	return normalizeDatabaseKind(p.Kind) == "redis"
}

func (h *Handler) resolveRedisProbe(w http.ResponseWriter, r *http.Request) (infrasvc.ProbeResult, bool) {
	if !h.requireRedisViewer(w) {
		return infrasvc.ProbeResult{}, false
	}
	if !requireService(w, h.infra != nil, "infrastructure service unavailable") {
		return infrasvc.ProbeResult{}, false
	}
	rawID := r.PathValue("id")
	if decoded, err := url.PathUnescape(rawID); err == nil {
		rawID = decoded
	}
	if rawID = strings.TrimSpace(rawID); rawID == "" {
		writeError(w, http.StatusBadRequest, "redis target id is required")
		return infrasvc.ProbeResult{}, false
	}
	for _, p := range h.infra.ResultsForAccount(h.cfg.AccountID) {
		if isRedisProbe(p) && infraProbeID(p.Kind, p.Host, p.Port) == rawID {
			return p, true
		}
	}
	writeError(w, http.StatusNotFound, fmt.Sprintf("redis target %q not found", rawID))
	return infrasvc.ProbeResult{}, false
}

func redisConnFromProbe(p infrasvc.ProbeResult, auth redisAuthPayload) redisviewer.ConnConfig {
	return redisviewer.ConnConfig{
		Host: p.Host, Port: p.Port, DB: auth.DB,
		Username: auth.Username, Password: auth.Password,
		TLS: auth.TLS || strings.EqualFold(p.Kind, "rediss"),
	}
}

func parseRedisAuthFromQuery(r *http.Request) redisAuthPayload {
	q := r.URL.Query()
	db, _ := strconv.Atoi(strings.TrimSpace(q.Get("db")))
	if db < 0 || db > 15 {
		db = 0
	}
	useTLS, _ := strconv.ParseBool(strings.TrimSpace(q.Get("tls")))
	return redisAuthPayload{
		DB:       db,
		Username: r.Header.Get("X-Tarn-Redis-Username"),
		Password: r.Header.Get("X-Tarn-Redis-Password"),
		TLS:      useTLS,
	}
}

// RedisTargetDetail returns live Redis INFO, keyspace stats, and Tarn integrations for one Redis target.
func (h *Handler) RedisTargetDetail(w http.ResponseWriter, r *http.Request) {
	probe, ok := h.resolveRedisProbe(w, r)
	if !ok {
		return
	}
	cfg := redisConnFromProbe(probe, parseRedisAuthFromQuery(r))
	resp := redisTargetDetailResponse{
		Target: redisTargetSummary{
			ID: infraProbeID(probe.Kind, probe.Host, probe.Port), Name: probe.Name, Kind: probe.Kind,
			Host: probe.Host, Port: probe.Port, Status: probe.Status, LatencyMs: probe.LatencyMs,
			Version: probe.Version, Error: probe.Error, ProbedAt: probe.ProbedAt, Source: probe.Source, TLS: cfg.TLS,
		},
		Integrations: h.collectRedisIntegrations(probe),
	}
	if info, err := redisviewer.FetchServerInfo(r.Context(), cfg); err != nil {
		resp.InfoError = err.Error()
	} else {
		resp.Info = info
		if info.Version != "" && resp.Target.Version == "" {
			if info.Engine == "valkey" {
				resp.Target.Version = "Valkey " + info.Version
			} else {
				resp.Target.Version = info.Version
			}
		}
		if resp.Target.Status != "connected" {
			resp.Target.Status, resp.Target.Error = "connected", ""
		}
	}
	awsproto.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) collectRedisIntegrations(probe infrasvc.ProbeResult) redisIntegrations {
	out := redisIntegrations{
		Lambdas: []redisLambdaIntegration{}, ECS: []ecsRefIntegration{},
		Secrets: []redisSecretIntegration{}, Traces: []redisTraceIntegration{}, LogGroups: []string{},
	}
	logGroupSet, linkedFunctions := map[string]struct{}{}, map[string]struct{}{}

	var secretsRaw []*types.Secret
	if h.secrets != nil {
		secretsRaw = h.secrets.ListSecrets()
		for _, sec := range secretsRaw {
			val, err := h.secrets.GetSecretValue(sec.Name)
			if err != nil || val == nil || val.SecretString == "" {
				continue
			}
			matched := slices.ContainsFunc(inferSecretConnectionHints(sec.Name, val.SecretString), func(hint connectionHint) bool {
				return probeMatchesHint(probe, hint)
			})
			if !matched {
				if kind, host, port, ok := parseDBConnectionValue(val.SecretString, "redis"); ok {
					matched = probeMatchesHint(probe, connectionHint{kind: kind, host: host, port: port})
				}
			}
			if matched {
				out.Secrets = append(out.Secrets, redisSecretIntegration{Name: sec.Name, Arn: sec.ARN, Description: sec.Description})
			}
		}
		slices.SortFunc(out.Secrets, func(a, b redisSecretIntegration) int { return cmp.Compare(a.Name, b.Name) })
	}

	if h.lambda != nil {
		if fns, err := h.lambda.ListFunctions(); err == nil {
			fnMeta := make(map[string]*types.FunctionConfig, len(fns))
			for _, fn := range fns {
				fnMeta[fn.FunctionName] = fn
			}
			seen := map[string]struct{}{}
			for _, c := range inferInfraConnections(fns, []infrasvc.ProbeResult{probe}, h.secretValueLookup(secretsRaw)) {
				dedupe := c.SourceFunction + "|" + c.Source
				if _, dup := seen[dedupe]; dup {
					continue
				}
				seen[dedupe] = struct{}{}
				lg := "/aws/lambda/" + c.SourceFunction
				logGroupSet[lg], linkedFunctions[c.SourceFunction] = struct{}{}, struct{}{}
				var runtime, state string
				if fn := fnMeta[c.SourceFunction]; fn != nil {
					runtime, state = string(fn.Runtime), string(fn.State)
				}
				out.Lambdas = append(out.Lambdas, redisLambdaIntegration{
					FunctionName: c.SourceFunction, Runtime: runtime, State: state,
					Evidence: c.Evidence, Source: c.Source, LogGroup: lg,
				})
			}
			slices.SortFunc(out.Lambdas, func(a, b redisLambdaIntegration) int {
				return cmp.Or(cmp.Compare(a.FunctionName, b.FunctionName), cmp.Compare(a.Source, b.Source))
			})
		}
	}

	out.ECS = h.collectECSRefIntegrations(false, func(env []types.KeyValuePair) []ecsEnvMatch {
		envMap := make(map[string]string, len(env))
		for _, e := range env {
			envMap[e.Name] = e.Value
		}
		var hits []ecsEnvMatch
		for _, hint := range inferEnvConnectionHints(envMap) {
			if probeMatchesHint(probe, hint) {
				hits = append(hits, ecsEnvMatch{envKey: hint.source})
			}
		}
		return hits
	})
	for _, e := range out.ECS {
		logGroupSet[e.LogGroup] = struct{}{}
	}
	slices.SortFunc(out.ECS, func(a, b ecsRefIntegration) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.EnvKey, b.EnvKey))
	})

	if h.traceStore != nil {
		for _, tr := range h.recentTraces() {
			if reason := matchRedisTrace(tr, linkedFunctions); reason != "" {
				out.Traces = append(out.Traces, redisTraceIntegration{
					ID: tr.ID, StartedAt: tr.StartedAt.UTC().Format(time.RFC3339),
					DurationMs: tr.DurationMs, Status: tr.Status, Method: tr.Method, Path: tr.Path, Reason: reason,
				})
				if len(out.Traces) >= 15 {
					break
				}
			}
		}
	}

	out.LogGroups = sortedMapKeys(logGroupSet)
	return out
}

func matchRedisTrace(tr *tracesvc.Trace, linkedFunctions map[string]struct{}) string {
	if tr == nil {
		return ""
	}
	linkedMatch := false
	for _, span := range tr.Spans {
		if strings.EqualFold(span.Kind, "redis") {
			return "redis-span"
		}
		if strings.EqualFold(span.Kind, "lambda") {
			if _, ok := linkedFunctions[span.Name]; ok {
				linkedMatch = true
			}
		}
	}
	if linkedMatch {
		return "linked-function"
	}
	return ""
}

func handleRedisOp[T any](h *Handler, w http.ResponseWriter, r *http.Request, allowEmpty bool, errStatus int, fn func(context.Context, redisviewer.ConnConfig, T) (any, error)) {
	probe, ok := h.resolveRedisProbe(w, r)
	if !ok {
		return
	}
	var auth redisAuthPayload
	var req T
	if !decodeSplitJSON(w, r, allowEmpty, &auth, &req) {
		return
	}
	res, err := fn(r.Context(), redisConnFromProbe(probe, auth), req)
	if err != nil {
		writeError(w, errStatus, err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, res)
}

// RedisScanKeys performs a cursor-based SCAN on a probed Redis target.
func (h *Handler) RedisScanKeys(w http.ResponseWriter, r *http.Request) {
	handleRedisOp(h, w, r, true, http.StatusBadGateway, func(ctx context.Context, cfg redisviewer.ConnConfig, req redisviewer.ScanRequest) (any, error) {
		return redisviewer.ScanKeys(ctx, cfg, req)
	})
}

// RedisGetKey inspects a single key's metadata and paginated type-aware value.
func (h *Handler) RedisGetKey(w http.ResponseWriter, r *http.Request) {
	handleRedisOp(h, w, r, false, http.StatusBadGateway, func(ctx context.Context, cfg redisviewer.ConnConfig, req redisviewer.InspectOptions) (any, error) {
		return redisviewer.InspectKeyPage(ctx, cfg, req)
	})
}

// RedisMutateKey applies a targeted item-level or TTL mutation without replacing the entire key.
func (h *Handler) RedisMutateKey(w http.ResponseWriter, r *http.Request) {
	handleRedisOp(h, w, r, false, http.StatusBadRequest, func(ctx context.Context, cfg redisviewer.ConnConfig, req redisviewer.MutateKeyRequest) (any, error) {
		err := redisviewer.MutateKey(ctx, cfg, req)
		return map[string]any{"ok": true, "key": req.Key, "action": req.Action}, err
	})
}

// RedisSetKey creates or updates a Redis key.
func (h *Handler) RedisSetKey(w http.ResponseWriter, r *http.Request) {
	handleRedisOp(h, w, r, false, http.StatusBadRequest, func(ctx context.Context, cfg redisviewer.ConnConfig, req redisviewer.SetKeyRequest) (any, error) {
		err := redisviewer.SetKey(ctx, cfg, req)
		return map[string]any{"ok": true, "key": req.Key}, err
	})
}

// RedisDeleteKeys deletes one or more Redis keys.
func (h *Handler) RedisDeleteKeys(w http.ResponseWriter, r *http.Request) {
	handleRedisOp(h, w, r, false, http.StatusBadRequest, func(ctx context.Context, cfg redisviewer.ConnConfig, req struct {
		Keys []string `json:"keys"`
	}) (any, error) {
		deleted, err := redisviewer.DeleteKeys(ctx, cfg, req.Keys)
		return map[string]any{"ok": true, "deleted": deleted}, err
	})
}

// RedisExecCommand runs a single guarded Redis command and returns the formatted output.
func (h *Handler) RedisExecCommand(w http.ResponseWriter, r *http.Request) {
	handleRedisOp(h, w, r, false, http.StatusBadRequest, func(ctx context.Context, cfg redisviewer.ConnConfig, req struct {
		Command string `json:"command"`
	}) (any, error) {
		return redisviewer.ExecCommand(ctx, cfg, req.Command)
	})
}
