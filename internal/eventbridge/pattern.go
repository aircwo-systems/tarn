package eventbridge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

var (
	stringPatternOps = map[string]func(s, pat string) bool{
		"prefix":   strings.HasPrefix,
		"suffix":   strings.HasSuffix,
		"wildcard": func(s, pat string) bool { return matchWildcard(pat, s) },
	}
	numericOps = map[string]func(a, b float64) bool{
		"=":  func(a, b float64) bool { return a == b },
		">":  func(a, b float64) bool { return a > b },
		">=": func(a, b float64) bool { return a >= b },
		"<":  func(a, b float64) bool { return a < b },
		"<=": func(a, b float64) bool { return a <= b },
	}
	validOperators = map[string]bool{
		"prefix": true, "suffix": true, "anything-but": true,
		"numeric": true, "exists": true, "wildcard": true, "cidr": true,
	}
)

func MatchEventPattern(patternJSON, eventJSON []byte) (bool, error) {
	var pattern, event map[string]any
	if err := json.Unmarshal(patternJSON, &pattern); err != nil {
		return false, fmt.Errorf("invalid event pattern: %w", err)
	}
	if err := json.Unmarshal(eventJSON, &event); err != nil {
		return false, fmt.Errorf("invalid event: %w", err)
	}
	return matchObject(pattern, event), nil
}

func matchObject(pattern, event map[string]any) bool {
	for key, constraint := range pattern {
		ev, exists := event[key]
		switch c := constraint.(type) {
		case []any:
			if !slices.ContainsFunc(c, func(m any) bool {
				if op, ok := m.(map[string]any); ok {
					return matchOperator(op, ev, exists)
				}
				return exists && literalEqual(m, ev)
			}) {
				return false
			}
		case map[string]any:
			if evObj, ok := ev.(map[string]any); !ok || !matchObject(c, evObj) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func evalStringOp(op map[string]any, ev any) (matched, found, valid bool) {
	for k, fn := range stringPatternOps {
		if v, ok := op[k]; ok {
			pat, ok1 := v.(string)
			s, ok2 := ev.(string)
			return ok1 && ok2 && fn(s, pat), true, ok1 && ok2
		}
	}
	return false, false, false
}

func matchOperator(op map[string]any, ev any, exists bool) bool {
	if v, ok := op["exists"]; ok {
		want, ok := v.(bool)
		return ok && want == exists
	}
	if !exists {
		return false
	}
	if matched, found, valid := evalStringOp(op, ev); found {
		return valid && matched
	}
	if v, ok := op["anything-but"]; ok {
		switch c := v.(type) {
		case []any:
			return !slices.ContainsFunc(c, func(item any) bool { return literalEqual(item, ev) })
		case string, float64:
			return !literalEqual(c, ev)
		case map[string]any:
			matched, found, valid := evalStringOp(c, ev)
			return found && (!valid || !matched)
		default:
			return true
		}
	}
	if v, ok := op["numeric"]; ok {
		ops, ok1 := v.([]any)
		num, ok2 := ev.(float64)
		if !ok1 || !ok2 || len(ops)%2 != 0 {
			return false
		}
		for i := 0; i < len(ops); i += 2 {
			opStr, sOk := ops[i].(string)
			th, nOk := ops[i+1].(float64)
			if fn := numericOps[opStr]; !sOk || !nOk || fn == nil || !fn(num, th) {
				return false
			}
		}
		return true
	}
	return false
}

func matchWildcard(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	rest, ok := strings.CutPrefix(s, parts[0])
	if !ok {
		return false
	}
	for _, mid := range parts[1 : len(parts)-1] {
		if _, rest, ok = strings.Cut(rest, mid); !ok {
			return false
		}
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

func literalEqual(a, b any) bool {
	switch a.(type) {
	case nil, string, float64, bool:
		return a == b
	}
	return false
}

func ValidateEventPattern(patternJSON string) error {
	if strings.TrimSpace(patternJSON) == "" {
		return fmt.Errorf("event pattern must not be empty")
	}
	var pattern map[string]any
	if err := json.Unmarshal([]byte(patternJSON), &pattern); err != nil {
		return fmt.Errorf("invalid JSON in event pattern: %w", err)
	}
	return validatePatternObject(pattern)
}

func validatePatternObject(obj map[string]any) error {
	for key, val := range obj {
		switch v := val.(type) {
		case []any:
			if len(v) == 0 {
				return fmt.Errorf("pattern array for key %q must not be empty", key)
			}
			for _, elem := range v {
				switch e := elem.(type) {
				case string, float64, bool, nil:
				case map[string]any:
					if len(e) == 0 {
						return fmt.Errorf("empty matcher object in pattern key %q", key)
					}
					for opKey := range e {
						if !validOperators[opKey] {
							return fmt.Errorf("unsupported operator %q in pattern key %q", opKey, key)
						}
					}
				default:
					return fmt.Errorf("unsupported matcher type %T in pattern key %q", elem, key)
				}
			}
		case map[string]any:
			if err := validatePatternObject(v); err != nil {
				return err
			}
		default:
			return fmt.Errorf("pattern value for key %q must be an array or object, got %T", key, val)
		}
	}
	return nil
}
