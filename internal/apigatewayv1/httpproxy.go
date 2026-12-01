package apigatewayv1

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/apigateway"
	"github.com/aircwo-systems/tarn/internal/reqlog"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	integrationTypeHTTPProxy = "HTTP_PROXY"

	// REST API integrations time out after 29 seconds unless set lower.
	defaultHTTPProxyTimeoutMillis = 29_000
	minHTTPProxyTimeoutMillis     = 50
)

// ProxyForwarder sends an HTTP_PROXY call. The HTTP API service provides it,
// so REST and HTTP APIs share one transport and in-process dispatch.
type ProxyForwarder func(ctx context.Context, call apigateway.ProxyCall) apigateway.ProxyResult

// SetHTTPProxy lets REST API HTTP_PROXY integrations make upstream calls.
func (s *Service) SetHTTPProxy(f ProxyForwarder) { s.httpProxy = f }

// proxyMapping is one REST API request parameter mapping, such as
// integration.request.header.X-Source = 'static' or
// integration.request.path.proxy = method.request.path.proxy.
type proxyMapping struct {
	target, name string // target is path, querystring or header
	static       string
	source, from string // source is path, querystring or header; empty for static
}

// parseProxyMappings validates an HTTP_PROXY integration's requestParameters.
func parseProxyMappings(params map[string]string) ([]proxyMapping, error) {
	mappings := make([]proxyMapping, 0, len(params))
	for key, value := range params {
		target, name, ok := splitParam(key, "integration.request.")
		if !ok {
			return nil, fmt.Errorf("invalid mapping expression %q: use integration.request.{path|querystring|header}.NAME", key)
		}
		m := proxyMapping{target: target, name: name}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'") {
			m.static = value[1 : len(value)-1]
		} else if source, from, ok := splitParam(value, "method.request."); ok {
			m.source, m.from = source, from
		} else {
			return nil, fmt.Errorf("invalid mapping value %q for %q: use method.request.{path|querystring|header}.NAME or a 'static' value", value, key)
		}
		mappings = append(mappings, m)
	}
	return mappings, nil
}

func splitParam(expr, prefix string) (location, name string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(expr), prefix)
	if !ok {
		return "", "", false
	}
	location, name, ok = strings.Cut(rest, ".")
	switch location {
	case "path", "querystring", "header":
	default:
		return "", "", false
	}
	return location, name, ok && name != ""
}

// normalizeHTTPProxyIntegration validates an HTTP_PROXY integration and fills
// in its defaults.
func normalizeHTTPProxyIntegration(integ *types.RestIntegration) error {
	if err := apigateway.ValidateHTTPProxyURI(integ.URI); err != nil {
		return err
	}
	connectionType, err := apigateway.NormalizeConnectionType(integ.ConnectionType)
	if err != nil {
		return err
	}
	integ.ConnectionType = connectionType
	method := strings.ToUpper(strings.TrimSpace(integ.HTTPMethod))
	if method == "" {
		return errors.New("httpMethod is required for HTTP_PROXY integrations (use ANY to pass the caller's method on)")
	}
	integ.HTTPMethod = method
	if integ.TimeoutInMillis == 0 {
		integ.TimeoutInMillis = defaultHTTPProxyTimeoutMillis
	}
	if integ.TimeoutInMillis < minHTTPProxyTimeoutMillis || integ.TimeoutInMillis > defaultHTTPProxyTimeoutMillis {
		return fmt.Errorf("timeoutInMillis must be between %d and %d", minHTTPProxyTimeoutMillis, defaultHTTPProxyTimeoutMillis)
	}
	mappings, err := parseProxyMappings(integ.RequestParameters)
	if err != nil {
		return err
	}
	// A {name} in the URI's path is filled only from an
	// integration.request.path.name mapping. Tarn refuses an unmapped one, so
	// a forgotten mapping fails here rather than sending a literal {name}
	// upstream; AWS's handling of that case is not confirmed.
	mapped := map[string]bool{}
	for _, m := range mappings {
		if m.target == "path" {
			mapped[m.name] = true
		}
	}
	for _, name := range apigateway.PathVariables(integ.URI) {
		if !mapped[name] {
			return fmt.Errorf("uri variable {%s} has no integration.request.path.%s mapping", name, name)
		}
	}
	return nil
}

func (s *Service) invokeHTTPProxyIntegration(ctx context.Context, api *types.RestAPI, input *InvokeInput, integ *types.RestIntegration, resource *types.RestResource, pathParams map[string]string, start time.Time) *InvokeOutput {
	correlationID := tracesvc.CorrelationIDFromHeaders(input.Headers)
	inboundHasCorrelation := correlationID != ""
	if !inboundHasCorrelation {
		correlationID = tracesvc.NewCorrelationID()
	}

	var res apigateway.ProxyResult
	var upstream *url.URL
	if s.httpProxy == nil {
		res = apigateway.ProxyResult{Out: &apigateway.InvokeOutput{StatusCode: http.StatusNotImplemented, Body: []byte(`{"message":"HTTP_PROXY integrations are not available"}`)}, Cause: "no proxy forwarder"}
	} else {
		var call apigateway.ProxyCall
		var err error
		call, upstream, err = buildProxyCall(input, integ, pathParams, correlationID, inboundHasCorrelation)
		if err != nil {
			res = apigateway.ProxyResult{Out: &apigateway.InvokeOutput{StatusCode: http.StatusInternalServerError, Body: []byte(`{"message":"Internal server error"}`)}, Cause: err.Error()}
		} else {
			res = s.httpProxy(ctx, call)
		}
	}
	upstreamMs := time.Since(start).Milliseconds()

	target := integ.URI
	if upstream != nil {
		target = (&url.URL{Scheme: upstream.Scheme, Host: upstream.Host, Path: upstream.Path}).String()
	}
	reqlog.Add(ctx, "apiId", input.APIID)
	reqlog.Add(ctx, "stage", input.Stage)
	reqlog.Add(ctx, "resource", resource.Path)
	reqlog.Add(ctx, "upstream", target)
	if res.UpstreamStatus != 0 {
		reqlog.Add(ctx, "upstreamStatus", strconv.Itoa(res.UpstreamStatus))
	}
	reqlog.Add(ctx, "upstreamMs", strconv.FormatInt(upstreamMs, 10))
	reqlog.Add(ctx, "correlationId", correlationID)
	if res.Cause != "" {
		reqlog.Add(ctx, "cause", res.Cause)
	}

	if s.traceStore != nil {
		kind, name := "http", target
		if upstream != nil {
			name = upstream.Host
			if res.Local {
				if service, ok := apigateway.ECSServiceFromPath(upstream.Path); ok {
					kind, name = "ecs", service
				}
			}
		}
		s.recordTrace(input, api, start, time.Now(), correlationID, res.Out.StatusCode, []tracesvc.Span{
			{Kind: kind, Name: name, DurationMs: upstreamMs, Status: tracesvc.StatusForHTTP(res.Out.StatusCode)},
		})
	}
	return &InvokeOutput{StatusCode: res.Out.StatusCode, Headers: res.Out.Headers, Body: res.Out.Body}
}

// buildProxyCall applies the integration's URI, method, timeout and mappings
// to the caller's request. Headers and the query string pass through, as in
// an API Gateway HTTP proxy integration; mappings add to or replace them.
func buildProxyCall(input *InvokeInput, integ *types.RestIntegration, pathParams map[string]string, correlationID string, inboundHasCorrelation bool) (apigateway.ProxyCall, *url.URL, error) {
	mappings, err := parseProxyMappings(integ.RequestParameters)
	if err != nil {
		return apigateway.ProxyCall{}, nil, err
	}
	value := func(m proxyMapping) string {
		switch m.source {
		case "path":
			return pathParams[m.from]
		case "querystring":
			return input.Query.Get(m.from)
		case "header":
			return input.Headers.Get(m.from)
		}
		return m.static
	}

	uriParams := map[string]string{}
	headers := apigateway.ForwardRequestHeaders(input.Headers, input.RemoteAddr, correlationID, inboundHasCorrelation)
	query, err := url.ParseQuery(input.RawQuery)
	if err != nil {
		query = url.Values{}
	}
	for _, m := range mappings {
		switch m.target {
		case "path":
			uriParams[m.name] = value(m)
		case "querystring":
			query.Set(m.name, value(m))
		case "header":
			headers.Set(m.name, value(m))
		}
	}

	upstream, err := url.Parse(apigateway.FillPathVariables(strings.TrimSpace(integ.URI), uriParams))
	if err != nil {
		return apigateway.ProxyCall{}, nil, fmt.Errorf("invalid uri: %w", err)
	}
	if extra := query.Encode(); extra != "" {
		if upstream.RawQuery != "" {
			upstream.RawQuery += "&"
		}
		upstream.RawQuery += extra
	}

	method := integ.HTTPMethod
	if method == "" || method == "ANY" {
		method = strings.ToUpper(input.Method)
	}
	timeout := integ.TimeoutInMillis
	if timeout <= 0 {
		timeout = defaultHTTPProxyTimeoutMillis
	}
	return apigateway.ProxyCall{
		Method:  method,
		URL:     upstream,
		Headers: headers,
		Body:    input.Body,
		Timeout: time.Duration(timeout) * time.Millisecond,
	}, upstream, nil
}
