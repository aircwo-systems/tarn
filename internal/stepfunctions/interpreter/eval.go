package interpreter

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/stepfunctions/asl"
)

type ContextObject map[string]any

func selectPath(v any, path string) (any, error) {
	if path == "" {
		return map[string]any{}, nil
	}
	if path == "$" {
		return v, nil
	}
	return getPath(v, path)
}

func applyTemplate(v any, ctx ContextObject, tpl any) (any, error) {
	if tpl == nil {
		return v, nil
	}
	return resolvePayload(tpl, v, ctx)
}

func applyInputPath(input any, path string) (any, error) { return selectPath(input, path) }
func applyParameters(input any, ctx ContextObject, p any) (any, error) {
	return applyTemplate(input, ctx, p)
}
func applyResultSelector(res any, ctx ContextObject, s any) (any, error) {
	return applyTemplate(res, ctx, s)
}

func applyResultPath(input, result any, path string) (any, error) {
	if path == "$" {
		return result, nil
	}
	if path == "" {
		return input, nil
	}
	return setPath(input, path, result)
}

func resolvePayload(template, root any, ctx ContextObject) (any, error) {
	switch t := template.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			var val any
			var err error
			if trimmed, ok := strings.CutSuffix(k, ".$"); ok {
				expr, ok := v.(string)
				if !ok {
					return nil, &StateError{Name: ErrParameterPathFailure, Cause: fmt.Sprintf("%q must be a string", k)}
				}
				k = trimmed
				val, err = evalExpr(expr, root, ctx)
			} else {
				val, err = resolvePayload(v, root, ctx)
			}
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			var err error
			if out[i], err = resolvePayload(v, root, ctx); err != nil {
				return nil, err
			}
		}
		return out, nil
	default:
		return template, nil
	}
}

func evalExpr(expr string, root any, ctx ContextObject) (any, error) {
	switch {
	case strings.HasPrefix(expr, "States."):
		return evalIntrinsic(expr, root, ctx)
	case strings.HasPrefix(expr, "$$"):
		return getPath(map[string]any(ctx), expr[1:])
	case strings.HasPrefix(expr, "$"):
		return getPath(root, expr)
	default:
		return nil, &StateError{Name: ErrParameterPathFailure, Cause: fmt.Sprintf("invalid path expression %q", expr)}
	}
}

func getPath(data any, path string) (any, error) {
	segs, err := parsePath(path)
	if err != nil {
		return nil, err
	}
	cur := data
	for _, seg := range segs {
		switch s := seg.(type) {
		case string:
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, runtimeErr("path %q: %q is not an object", path, s)
			}
			if cur, ok = m[s]; !ok {
				return nil, runtimeErr("path %q: key %q not found", path, s)
			}
		case int:
			arr, ok := cur.([]any)
			if !ok {
				return nil, runtimeErr("path %q: not an array", path)
			}
			if s < 0 || s >= len(arr) {
				return nil, runtimeErr("path %q: index %d out of range", path, s)
			}
			cur = arr[s]
		}
	}
	return cur, nil
}

func setPath(data any, path string, value any) (any, error) {
	segs, err := parsePath(path)
	if err != nil {
		return nil, err
	}
	return setSegs(data, segs, value)
}

func setSegs(data any, segs []any, value any) (any, error) {
	if len(segs) == 0 {
		return value, nil
	}
	key, ok := segs[0].(string)
	if !ok {
		return nil, &StateError{Name: ErrResultPathMatchFailure, Cause: "ResultPath does not support array indices"}
	}
	m, ok := data.(map[string]any)
	if ok {
		m = maps.Clone(m)
	} else {
		m = map[string]any{}
	}
	child, err := setSegs(m[key], segs[1:], value)
	if err != nil {
		return nil, err
	}
	m[key] = child
	return m, nil
}

func parsePath(path string) ([]any, error) {
	if path == "" || path[0] != '$' {
		return nil, runtimeErr("invalid reference path %q", path)
	}
	rest := path[1:]
	var segs []any
	for i := 0; i < len(rest); {
		switch rest[i] {
		case '.':
			i++
			start := i
			for i < len(rest) && rest[i] != '.' && rest[i] != '[' {
				i++
			}
			if start == i {
				return nil, runtimeErr("invalid reference path %q", path)
			}
			segs = append(segs, rest[start:i])
		case '[':
			end := strings.IndexByte(rest[i:], ']')
			if end < 0 {
				return nil, runtimeErr("unbalanced brackets in path %q", path)
			}
			inner := strings.TrimSpace(rest[i+1 : i+end])
			i += end + 1
			if len(inner) >= 2 && (inner[0] == '\'' || inner[0] == '"') && inner[len(inner)-1] == inner[0] {
				segs = append(segs, inner[1:len(inner)-1])
			} else if idx, err := strconv.Atoi(inner); err == nil {
				segs = append(segs, idx)
			} else {
				return nil, runtimeErr("invalid bracket segment %q in path %q", inner, path)
			}
		default:
			return nil, runtimeErr("unexpected character in path %q", path)
		}
	}
	return segs, nil
}

func evalAll(rules []asl.ChoiceRule, data any, stopOn bool) bool {
	for _, sub := range rules {
		if evalRule(sub, data) == stopOn {
			return stopOn
		}
	}
	return !stopOn
}

func isType[T any](v any) bool { _, ok := v.(T); return ok }

func evalRule(r asl.ChoiceRule, data any) bool {
	switch {
	case len(r.And) > 0:
		return evalAll(r.And, data, false)
	case len(r.Or) > 0:
		return evalAll(r.Or, data, true)
	case r.Not != nil:
		return !evalRule(*r.Not, data)
	}
	v, err := getPath(data, r.Variable)
	present := err == nil
	if r.IsPresent != nil {
		return present == *r.IsPresent
	}
	if !present {
		return false
	}
	_, isTS := parseTS(v)
	for _, tc := range [5]struct {
		p  *bool
		ok bool
	}{
		{r.IsNull, v == nil}, {r.IsNumeric, isType[float64](v)}, {r.IsString, isType[string](v)},
		{r.IsBoolean, isType[bool](v)}, {r.IsTimestamp, isTS},
	} {
		if tc.p != nil {
			return tc.ok == *tc.p
		}
	}
	if ok, hit := matchOrdered(v, [5]*string{r.StringEquals, r.StringLessThan, r.StringGreaterThan, r.StringLessThanEquals, r.StringGreaterThanEquals}); hit {
		return ok
	}
	if ok, hit := matchOrderedPath[string](v, data, [5]*string{r.StringEqualsPath, r.StringLessThanPath, r.StringGreaterThanPath, r.StringLessThanEqualsPath, r.StringGreaterThanEqualsPath}); hit {
		return ok
	}
	if ok, hit := matchOrdered(v, [5]*float64{r.NumericEquals, r.NumericLessThan, r.NumericGreaterThan, r.NumericLessThanEquals, r.NumericGreaterThanEquals}); hit {
		return ok
	}
	if ok, hit := matchOrderedPath[float64](v, data, [5]*string{r.NumericEqualsPath, r.NumericLessThanPath, r.NumericGreaterThanPath, r.NumericLessThanEqualsPath, r.NumericGreaterThanEqualsPath}); hit {
		return ok
	}
	if r.BooleanEquals != nil {
		b, ok := v.(bool)
		return ok && b == *r.BooleanEquals
	}
	if r.BooleanEqualsPath != nil {
		rhs, err := getPath(data, *r.BooleanEqualsPath)
		b, ok1 := v.(bool)
		rb, ok2 := rhs.(bool)
		return err == nil && ok1 && ok2 && b == rb
	}
	for op, p := range [5]*string{r.TimestampEquals, r.TimestampLessThan, r.TimestampGreaterThan, r.TimestampLessThanEquals, r.TimestampGreaterThanEquals} {
		if p != nil {
			ts, ok := parseTS(v)
			rhs, err := time.Parse(time.RFC3339, *p)
			return ok && err == nil && matchCmp(ts.Compare(rhs), op)
		}
	}
	return false
}

func matchCmp(c, op int) bool { return [5]bool{c == 0, c < 0, c > 0, c <= 0, c >= 0}[op] }

func matchOrdered[T cmp.Ordered](v any, ptrs [5]*T) (bool, bool) {
	for op, p := range ptrs {
		if p != nil {
			a, ok := v.(T)
			return ok && matchCmp(cmp.Compare(a, *p), op), true
		}
	}
	return false, false
}

func matchOrderedPath[T cmp.Ordered](v, data any, ptrs [5]*string) (bool, bool) {
	for op, p := range ptrs {
		if p != nil {
			rhs, err := getPath(data, *p)
			a, ok1 := v.(T)
			b, ok2 := rhs.(T)
			return err == nil && ok1 && ok2 && matchCmp(cmp.Compare(a, b), op), true
		}
	}
	return false, false
}

func parseTS(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

func intrinsicErr(format string, args ...any) error {
	return &StateError{Name: ErrIntrinsicFailure, Cause: fmt.Sprintf(format, args...)}
}

func evalIntrinsic(expr string, root any, ctx ContextObject) (any, error) {
	open := strings.IndexByte(expr, '(')
	if open < 0 || !strings.HasSuffix(expr, ")") {
		return nil, intrinsicErr("malformed intrinsic %q", expr)
	}
	rawArgs, err := splitArgs(expr[open+1 : len(expr)-1])
	if err != nil {
		return nil, err
	}
	args := make([]any, len(rawArgs))
	for i, raw := range rawArgs {
		if args[i], err = evalArg(strings.TrimSpace(raw), root, ctx); err != nil {
			return nil, err
		}
	}
	name := expr[:open]
	if (name == "States.JsonToString" || name == "States.StringToJson") && len(args) != 1 {
		return nil, intrinsicErr("%s requires exactly one argument", name)
	}
	switch name {
	case "States.Format":
		if len(args) == 0 {
			return nil, intrinsicErr("States.Format requires a template")
		}
		tmpl, ok := args[0].(string)
		if !ok {
			return nil, intrinsicErr("States.Format template must be a string")
		}
		parts := strings.Split(tmpl, "{}")
		if len(parts)-1 > len(args)-1 {
			return nil, intrinsicErr("States.Format: not enough arguments for template")
		}
		var b strings.Builder
		b.WriteString(parts[0])
		for i, p := range parts[1:] {
			b.WriteString(stringify(args[i+1]))
			b.WriteString(p)
		}
		return b.String(), nil
	case "States.JsonToString":
		b, err := json.Marshal(args[0])
		if err != nil {
			return nil, intrinsicErr("%s", err)
		}
		return string(b), nil
	case "States.StringToJson":
		s, ok := args[0].(string)
		if !ok {
			return nil, intrinsicErr("States.StringToJson requires a string argument")
		}
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, intrinsicErr("%s", err)
		}
		return v, nil
	case "States.Array":
		return args, nil
	default:
		return nil, intrinsicErr("unsupported intrinsic %q", name)
	}
}

func splitArgs(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var args []string
	var b strings.Builder
	depth, inStr := 0, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			b.WriteByte(c)
			if c == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
			} else if c == '\'' {
				inStr = false
			}
			continue
		}
		if c == ',' && depth == 0 {
			args = append(args, b.String())
			b.Reset()
			continue
		}
		switch c {
		case '\'':
			inStr = true
		case '(':
			depth++
		case ')':
			depth--
		}
		b.WriteByte(c)
	}
	if inStr {
		return nil, intrinsicErr("unterminated string literal in intrinsic")
	}
	return append(args, b.String()), nil
}

func evalArg(s string, root any, ctx ContextObject) (any, error) {
	switch {
	case s == "":
		return nil, intrinsicErr("empty intrinsic argument")
	case s == "null":
		return nil, nil
	case s == "true", s == "false":
		return s == "true", nil
	case s[0] == '\'':
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return nil, intrinsicErr("malformed string literal %q", s)
		}
		inner := s[1 : len(s)-1]
		var b strings.Builder
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
			}
			b.WriteByte(inner[i])
		}
		return b.String(), nil
	case strings.HasPrefix(s, "States."), s[0] == '$':
		return evalExpr(s, root, ctx)
	default:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, nil
		}
		return nil, intrinsicErr("invalid intrinsic argument %q", s)
	}
}

func stringify(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}
