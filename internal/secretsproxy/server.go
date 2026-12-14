package secretsproxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/trace/span"
)

const (
	tokenHeader        = "X-Aws-Parameters-Secrets-Token"
	functionNameHeader = "X-Tarn-Function-Name"
)

type Options struct {
	UpstreamURL  string
	SessionToken string
	RequireToken bool
	HTTPClient   *http.Client
	OnRequest    func(RequestEvent)
}

type RequestEvent struct {
	StartedAt    time.Time
	DurationMs   int64
	SecretID     string
	FunctionName string
	Source       string
	CallerName   string
	CallerKind   string
	UserAgent    string
	Origin       string
	ClientIP     string
	TokenValid   bool
	StatusCode   int
	Error        string
}

func NewHandler(opts Options) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/secretsmanager/get", func(w http.ResponseWriter, r *http.Request) {
		handleGetSecret(w, r, opts)
	})
	mux.HandleFunc("/systemsmanager/parameters/get", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "SSM Parameter Store not yet implemented"})
	})
	return mux
}

func ListenAndServe(addr string, opts Options) error {
	return http.ListenAndServe(addr, NewHandler(opts))
}

func handleGetSecret(w http.ResponseWriter, r *http.Request, opts Options) {
	start := time.Now().UTC()
	q := r.URL.Query()
	ev := RequestEvent{
		StartedAt:    start,
		SecretID:     q.Get("secretId"),
		FunctionName: strings.TrimSpace(r.Header.Get(functionNameHeader)),
		Source:       "local-secrets-proxy",
		UserAgent:    strings.TrimSpace(r.Header.Get("User-Agent")),
		Origin:       strings.TrimSpace(r.Header.Get("Origin")),
		TokenValid:   true,
	}
	if cs := span.FromRequest(r.Header, r.RemoteAddr); cs != nil {
		ev.CallerName, ev.CallerKind, ev.ClientIP = cs.Name, cs.Meta["sourceKind"], cs.Meta["clientIp"]
	}
	emit := func(status int, errMsg string) {
		if opts.OnRequest == nil {
			return
		}
		ev.DurationMs, ev.StatusCode, ev.Error = time.Since(start).Milliseconds(), status, errMsg
		opts.OnRequest(ev)
	}
	fail := func(status int, msg string) {
		emit(status, msg)
		writeJSON(w, status, map[string]string{"error": msg})
	}

	if opts.RequireToken && r.Header.Get(tokenHeader) != opts.SessionToken {
		ev.TokenValid = false
		fail(http.StatusForbidden, "invalid secrets extension session token")
		return
	}
	if ev.SecretID == "" {
		fail(http.StatusBadRequest, "secretId parameter is required")
		return
	}
	upstream := strings.TrimSuffix(opts.UpstreamURL, "/")
	if upstream == "" {
		fail(http.StatusBadRequest, "upstream endpoint is required")
		return
	}

	reqBody := map[string]string{"SecretId": ev.SecretID}
	if v := q.Get("versionId"); v != "" {
		reqBody["VersionId"] = v
	}
	if v := q.Get("versionStage"); v != "" {
		reqBody["VersionStage"] = v
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		fail(http.StatusInternalServerError, fmt.Sprintf("failed to encode request: %v", err))
		return
	}
	req, err := http.NewRequest(http.MethodPost, upstream+"/", bytes.NewReader(payload))
	if err != nil {
		fail(http.StatusInternalServerError, err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")

	client := opts.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		fail(http.StatusBadGateway, fmt.Sprintf("failed to reach secrets manager: %v", err))
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
	emit(resp.StatusCode, "")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func EncodeSecretPath(secretID string) string {
	return "/secretsmanager/get?secretId=" + url.QueryEscape(secretID)
}
