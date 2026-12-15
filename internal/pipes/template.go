package pipes

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/eventbridge"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type templateContext struct {
	PipeArn       string
	PipeName      string
	TargetArn     string
	IngestionTime time.Time
}

// matchesFilterCriteria reports whether eventJSON satisfies at least one
// FilterCriteria pattern (or true when no filters are configured).
func matchesFilterCriteria(fc *types.FilterCriteria, eventJSON []byte) bool {
	if fc == nil || len(fc.Filters) == 0 {
		return true
	}
	for _, f := range fc.Filters {
		pat := strings.TrimSpace(f.Pattern)
		if pat == "" {
			return true
		}
		if ok, err := eventbridge.MatchEventPattern([]byte(pat), eventJSON); err == nil && ok {
			return true
		}
	}
	return false
}

// renderInputTemplate expands AWS EventBridge Pipes InputTemplate placeholders
// (<$.path.to.field> and <aws.pipes.*>) against eventJSON.
func renderInputTemplate(tmpl string, eventJSON []byte, ctx templateContext) (string, error) {
	var doc any
	if err := json.Unmarshal(eventJSON, &doc); err != nil {
		return "", fmt.Errorf("invalid event JSON: %w", err)
	}

	var b strings.Builder
	b.Grow(len(tmpl) + 64)
	inQuotes := false
	escaped := false

	for i := 0; i < len(tmpl); i++ {
		ch := tmpl[i]
		if inQuotes {
			if escaped {
				b.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				b.WriteByte(ch)
				escaped = true
				continue
			}
			if ch == '"' {
				b.WriteByte(ch)
				inQuotes = false
				continue
			}
		} else if ch == '"' {
			b.WriteByte(ch)
			inQuotes = true
			continue
		}

		if ch == '<' {
			if end := strings.IndexByte(tmpl[i+1:], '>'); end >= 0 {
				token := tmpl[i+1 : i+1+end]
				if replacement, handled := resolvePlaceholder(token, doc, eventJSON, ctx, inQuotes); handled {
					b.WriteString(replacement)
					i += end + 1
					continue
				}
			}
		}
		b.WriteByte(ch)
	}
	return b.String(), nil
}

// resolveDynamicField resolves a string parameter (such as EventBridge Source,
// DetailType, Time, or a Resources entry) that may be a literal string, a
// dynamic JSONPath ("$.foo.bar"), or contain <aws.pipes.*> / <$.*> placeholders.
func resolveDynamicField(spec string, eventJSON []byte, ctx templateContext) string {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return ""
	}
	var doc any
	_ = json.Unmarshal(eventJSON, &doc)

	if strings.HasPrefix(trimmed, "$.") || trimmed == "$" {
		if v, ok := evalJSONPath(doc, trimmed); ok {
			return scalarToString(v)
		}
		return ""
	}
	if !strings.Contains(trimmed, "<") {
		return trimmed
	}

	var b strings.Builder
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == '<' {
			if end := strings.IndexByte(trimmed[i+1:], '>'); end >= 0 {
				token := trimmed[i+1 : i+1+end]
				if val, handled := resolvePlainPlaceholder(token, doc, eventJSON, ctx); handled {
					b.WriteString(val)
					i += end + 1
					continue
				}
			}
		}
		b.WriteByte(trimmed[i])
	}
	return b.String()
}

func resolvePlainPlaceholder(token string, doc any, eventJSON []byte, ctx templateContext) (string, bool) {
	if strings.HasPrefix(token, "aws.pipes.") {
		return resolveReservedVar(token, eventJSON, ctx)
	}
	if token == "$" || strings.HasPrefix(token, "$.") {
		v, ok := evalJSONPath(doc, token)
		if !ok {
			return "", true
		}
		return scalarToString(v), true
	}
	return "", false
}

func resolvePlaceholder(token string, doc any, eventJSON []byte, ctx templateContext, inQuotes bool) (string, bool) {
	if token == "aws.pipes.event.json" {
		if inQuotes {
			return escapeJSONStringContent(string(eventJSON)), true
		}
		return string(eventJSON), true
	}
	if strings.HasPrefix(token, "aws.pipes.") {
		val, ok := resolveReservedVar(token, eventJSON, ctx)
		if !ok {
			return "", false
		}
		if inQuotes {
			return escapeJSONStringContent(val), true
		}
		raw, _ := json.Marshal(val)
		return string(raw), true
	}
	if token == "$" || strings.HasPrefix(token, "$.") {
		v, ok := evalJSONPath(doc, token)
		if !ok {
			if inQuotes {
				return "", true
			}
			return "null", true
		}
		if inQuotes {
			return escapeJSONStringContent(scalarToString(v)), true
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return "null", true
		}
		return string(raw), true
	}
	return "", false
}

func resolveReservedVar(token string, eventJSON []byte, ctx templateContext) (string, bool) {
	switch token {
	case "aws.pipes.pipe-arn":
		return ctx.PipeArn, true
	case "aws.pipes.pipe-name":
		return ctx.PipeName, true
	case "aws.pipes.target-arn":
		return ctx.TargetArn, true
	case "aws.pipes.event.ingestion-time":
		ts := ctx.IngestionTime
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		return ts.UTC().Format(time.RFC3339), true
	case "aws.pipes.event", "aws.pipes.event.json":
		return string(eventJSON), true
	default:
		return "", false
	}
}

func escapeJSONStringContent(s string) string {
	b, _ := json.Marshal(s)
	if len(b) >= 2 {
		return string(b[1 : len(b)-1])
	}
	return s
}

func scalarToString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

// evalJSONPath evaluates a JSONPath expression such as $.dynamodb.NewImage.id.S
// or $.items[0].name or $['a.b'].c against an unmarshaled JSON value.
func evalJSONPath(doc any, path string) (any, bool) {
	if path == "$" {
		return doc, true
	}
	if !strings.HasPrefix(path, "$") {
		return nil, false
	}
	cur := doc
	i := 1
	for i < len(path) {
		switch path[i] {
		case '.':
			i++
			start := i
			for i < len(path) && path[i] != '.' && path[i] != '[' {
				i++
			}
			key := path[start:i]
			if key == "" {
				return nil, false
			}
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			cur, ok = m[key]
			if !ok {
				return nil, false
			}
		case '[':
			end := strings.IndexByte(path[i+1:], ']')
			if end < 0 {
				return nil, false
			}
			seg := strings.TrimSpace(path[i+1 : i+1+end])
			i += end + 2
			if len(seg) >= 2 && ((seg[0] == '\'' && seg[len(seg)-1] == '\'') || (seg[0] == '"' && seg[len(seg)-1] == '"')) {
				m, ok := cur.(map[string]any)
				if !ok {
					return nil, false
				}
				cur, ok = m[seg[1:len(seg)-1]]
				if !ok {
					return nil, false
				}
			} else {
				idx, err := strconv.Atoi(seg)
				if err != nil || idx < 0 {
					return nil, false
				}
				arr, ok := cur.([]any)
				if !ok || idx >= len(arr) {
					return nil, false
				}
				cur = arr[idx]
			}
		default:
			return nil, false
		}
	}
	return cur, true
}
