package openapi

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type API struct {
	ID, Name, Description, Version, Stage, InvokeURL string
	Routes                                           []Route
}

type Route struct {
	RouteKey, Method, Path, IntegrationType, IntegrationTarget string
	Params                                                     []Param
	RequestExample                                             json.RawMessage
}

type Param struct {
	Name, In string
	Required bool
}

type Document struct {
	OpenAPI    string                    `json:"openapi"`
	Info       Info                      `json:"info"`
	Servers    []Server                  `json:"servers,omitempty"`
	Paths      map[string]map[string]any `json:"paths"`
	Extensions map[string]any            `json:"-"`
}

type Info struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Version     string `json:"version"`
}

type Server struct {
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
}

func (d Document) MarshalJSON() ([]byte, error) {
	type plain Document
	base, err := json.Marshal(plain(d))
	if err != nil || len(d.Extensions) == 0 {
		return base, err
	}
	var merged map[string]any
	if err := json.Unmarshal(base, &merged); err != nil {
		return nil, err
	}
	maps.Copy(merged, d.Extensions)
	return json.Marshal(merged)
}

const anyMethodKey = "x-amazon-apigateway-any-method"

var (
	pathParamRe = regexp.MustCompile(`\{([A-Za-z0-9_]+)(\+?)\}`)
	nonIdent    = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

func Build(api API) Document {
	doc := Document{
		OpenAPI:    "3.1.0",
		Info:       Info{Title: api.Name, Description: api.Description, Version: cmp.Or(api.Stage, "1.0.0")},
		Paths:      map[string]map[string]any{},
		Extensions: map[string]any{"x-tarn-api-id": api.ID, "x-tarn-version": api.Version},
	}
	if u := normalizeServerURL(api.InvokeURL); u != "" {
		doc.Servers = []Server{{URL: u, Description: "Tarn local (" + cmp.Or(api.Stage, "default") + ")"}}
	}
	routes := slices.Clone(api.Routes)
	slices.SortStableFunc(routes, func(a, b Route) int { return strings.Compare(a.RouteKey, b.RouteKey) })

	usedIDs := map[string]int{}
	for _, rt := range routes {
		method, path := routeMethodPath(rt)
		if path == "" {
			continue
		}
		item := doc.Paths[path]
		if item == nil {
			item = map[string]any{}
			doc.Paths[path] = item
		}
		key := strings.ToLower(method)
		if method == "ANY" {
			key = anyMethodKey
		}
		if _, dup := item[key]; !dup {
			item[key] = buildOperation(rt, method, path, usedIDs)
		}
	}
	return doc
}

func buildOperation(rt Route, method, path string, usedIDs map[string]int) map[string]any {
	id := operationID(method, path)
	usedIDs[id]++
	if n := usedIDs[id]; n > 1 {
		id += "_" + strconv.Itoa(n)
	}
	op := map[string]any{
		"operationId":      id,
		"summary":          cmp.Or(rt.RouteKey, method+" "+path),
		"x-tarn-route-key": rt.RouteKey,
		"responses":        map[string]any{"default": map[string]any{"description": "Response from " + cmp.Or(rt.IntegrationTarget, "integration")}},
	}
	if rt.IntegrationType != "" || rt.IntegrationTarget != "" {
		integ := map[string]any{}
		if rt.IntegrationType != "" {
			integ["type"] = rt.IntegrationType
		}
		if rt.IntegrationTarget != "" {
			integ["target"] = rt.IntegrationTarget
		}
		op["x-tarn-integration"] = integ
	}
	if kind, _, ok := strings.Cut(rt.IntegrationTarget, ":"); ok {
		op["tags"] = []string{kind}
	}
	if params := buildParams(path, rt.Params); len(params) > 0 {
		op["parameters"] = params
	}
	if body := buildRequestBody(method, rt.RequestExample); body != nil {
		op["requestBody"] = body
	}
	return op
}

func buildParams(path string, declared []Param) []map[string]any {
	seen := map[string]bool{}
	var out []map[string]any
	add := func(name, in string, required bool) {
		k := in + ":" + strings.ToLower(name)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, map[string]any{"name": name, "in": in, "required": required, "schema": map[string]any{"type": "string"}})
	}
	for _, m := range pathParamRe.FindAllStringSubmatch(path, -1) {
		add(m[1], "path", true)
	}
	sorted := slices.Clone(declared)
	slices.SortStableFunc(sorted, func(a, b Param) int {
		return cmp.Or(strings.Compare(a.In, b.In), strings.Compare(a.Name, b.Name))
	})
	for _, p := range sorted {
		if p.Name != "" && p.In != "" {
			add(p.Name, p.In, p.Required || p.In == "path")
		}
	}
	return out
}

func buildRequestBody(method string, example json.RawMessage) map[string]any {
	if method != "POST" && method != "PUT" && method != "PATCH" && method != "ANY" {
		return nil
	}
	media := map[string]any{"schema": map[string]any{"type": "object"}}
	if len(example) > 0 {
		var v any
		if json.Unmarshal(example, &v) == nil {
			media["schema"] = InferSchema(v)
			media["example"] = v
		}
	}
	return map[string]any{"required": method != "ANY", "content": map[string]any{"application/json": media}}
}

func InferSchema(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		props, req := map[string]any{}, make([]string, 0, len(t))
		for k, child := range t {
			props[k] = InferSchema(child)
			req = append(req, k)
		}
		sort.Strings(req)
		s := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			s["required"] = req
		}
		return s
	case []any:
		s := map[string]any{"type": "array"}
		if len(t) > 0 {
			s["items"] = InferSchema(t[0])
		}
		return s
	case string:
		return map[string]any{"type": "string"}
	case float64:
		if t == float64(int64(t)) {
			return map[string]any{"type": "integer"}
		}
		return map[string]any{"type": "number"}
	case bool:
		return map[string]any{"type": "boolean"}
	default:
		return map[string]any{"type": "null"}
	}
}

func routeMethodPath(rt Route) (string, string) {
	method, path := strings.ToUpper(rt.Method), rt.Path
	if rt.RouteKey == "$default" || method == "$DEFAULT" {
		return "ANY", "/$default"
	}
	if method == "" || path == "" {
		if m, p, ok := strings.Cut(rt.RouteKey, " "); ok {
			method, path = strings.ToUpper(m), p
		}
	}
	if method == "" || path == "" {
		return "", ""
	}
	return method, pathParamRe.ReplaceAllString(path, "{$1}")
}

func operationID(method, path string) string {
	parts := []string{strings.ToLower(method)}
	for _, seg := range strings.Split(path, "/") {
		for _, w := range nonIdent.Split(strings.Trim(seg, "{}$"), -1) {
			if w != "" {
				parts = append(parts, strings.ToUpper(w[:1])+w[1:])
			}
		}
	}
	return strings.Join(parts, "")
}

func normalizeServerURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.TrimSuffix(raw, "/")
	}
	if h := u.Hostname(); h == "0.0.0.0" || h == "::" {
		if port := u.Port(); port != "" {
			u.Host = "127.0.0.1:" + port
		} else {
			u.Host = "127.0.0.1"
		}
	}
	return strings.TrimSuffix(u.String(), "/")
}
