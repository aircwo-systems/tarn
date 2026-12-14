package dynamodb

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/aircwo-systems/tarn/pkg/types"
)

const maxItemBytes = 400 * 1024

func unwrapAttr(v any) (string, any, bool) {
	if m, ok := v.(map[string]any); ok && len(m) == 1 {
		for k, raw := range m {
			return k, raw, true
		}
	}
	return "", nil, false
}

func attributeKind(v any) string { k, _, _ := unwrapAttr(v); return k }

func canonicalNumber(raw string) (string, error) {
	s, neg, exp := strings.TrimSpace(raw), false, 0
	if s != "" && (s[0] == '-' || s[0] == '+') {
		neg, s = s[0] == '-', s[1:]
	}
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil {
			return "", validationError("The parameter cannot be converted to a numeric value: %s", raw)
		}
		exp, s = e, s[:i]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	digits := intPart + frac
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return "", validationError("The parameter cannot be converted to a numeric value: %s", raw)
	}
	digits = strings.TrimLeft(digits, "0")
	trimmed := strings.TrimRight(digits, "0")
	exp += len(digits) - len(trimmed) - len(frac)
	digits = trimmed
	if digits == "" {
		return "0", nil
	}
	if len(digits) > 38 {
		return "", validationError("Attempting to store more than 38 significant digits in a Number")
	}
	var out string
	switch point := len(digits) + exp; {
	case exp >= 0:
		out = digits + strings.Repeat("0", exp)
	case point > 0:
		out = digits[:point] + "." + digits[point:]
	default:
		out = "0." + strings.Repeat("0", -point) + digits
	}
	if neg {
		return "-" + out, nil
	}
	return out, nil
}

func canonicalizeAttr(value any) (any, error) {
	kind, raw, ok := unwrapAttr(value)
	if !ok {
		return nil, validationError("Supplied AttributeValue has more or less than one datatype set")
	}
	switch kind {
	case "S", "B", "BOOL", "NULL":
		return value, nil
	case "N":
		s, _ := raw.(string)
		n, err := canonicalNumber(s)
		return map[string]any{"N": n}, err
	case "SS", "NS", "BS":
		list, _ := raw.([]any)
		if len(list) == 0 {
			return nil, validationError("One or more parameter values were invalid: An string set  may not be empty")
		}
		seen, out := make(map[string]struct{}, len(list)), make([]any, 0, len(list))
		for _, entry := range list {
			s, _ := entry.(string)
			if kind == "NS" {
				var err error
				if s, err = canonicalNumber(s); err != nil {
					return nil, err
				}
			}
			if _, dup := seen[s]; dup {
				return nil, validationError("One or more parameter values were invalid: Input collection contains duplicates")
			}
			seen[s], out = struct{}{}, append(out, s)
		}
		slices.SortFunc(out, func(a, b any) int {
			if kind == "NS" {
				an, _ := new(big.Rat).SetString(a.(string))
				bn, _ := new(big.Rat).SetString(b.(string))
				return an.Cmp(bn)
			}
			return strings.Compare(a.(string), b.(string))
		})
		return map[string]any{kind: out}, nil
	case "L":
		list, _ := raw.([]any)
		out := make([]any, len(list))
		for i, e := range list {
			var err error
			if out[i], err = canonicalizeAttr(e); err != nil {
				return nil, err
			}
		}
		return map[string]any{"L": out}, nil
	case "M":
		m, _ := raw.(map[string]any)
		out, err := canonicalizeItem(m)
		return map[string]any{"M": out}, err
	}
	return nil, validationError("Supplied AttributeValue has an unsupported datatype: %s", kind)
}

func canonicalizeItem(item map[string]any) (map[string]any, error) {
	if item == nil {
		return nil, nil
	}
	out := make(map[string]any, len(item))
	for k, v := range item {
		c, err := canonicalizeAttr(v)
		if err != nil {
			return nil, err
		}
		out[k] = c
	}
	return out, nil
}

func validateItem(table *types.DynamoDBTable, item map[string]any) error {
	defined := attributeTypeMap(table.AttributeDefinitions)
	check := func(name string, schema []types.DynamoDBKeySchemaElement, req bool) error {
		for _, p := range schema {
			val, ok := item[p.AttributeName]
			if !ok || val == nil {
				if req {
					return validationError("One or more parameter values were invalid: Missing the key %s in the item", p.AttributeName)
				}
				continue
			}
			if got, want := attributeKind(val), defined[p.AttributeName]; want != "" && got != want {
				if name != "" {
					return validationError("One or more parameter values were invalid: Type mismatch for Index Key %s Expected: %s Actual: %s IndexName: %s", p.AttributeName, want, got, name)
				}
				return validationError("One or more parameter values were invalid: Type mismatch for key %s expected: %s actual: %s", p.AttributeName, want, got)
			}
			if attr, ok := val.(map[string]any); ok && (attr["S"] == "" || attr["B"] == "") {
				return validationError("One or more parameter values are not valid. The AttributeValue for a key attribute cannot contain an empty string value. Key: %s", p.AttributeName)
			}
		}
		return nil
	}
	if err := check("", table.KeySchema, true); err != nil {
		return err
	}
	for _, idx := range allIndexes(table) {
		if err := check(idx.name, idx.schema, false); err != nil {
			return err
		}
	}
	if itemSize(item) > maxItemBytes {
		return validationError("Item size has exceeded the maximum allowed size")
	}
	return nil
}

func canonicalKey(table *types.DynamoDBTable, key map[string]any) (map[string]any, error) {
	if len(key) != len(table.KeySchema) {
		return nil, validationError("The provided key element does not match the schema")
	}
	out, err := canonicalizeItem(key)
	if err != nil {
		return nil, err
	}
	defined := attributeTypeMap(table.AttributeDefinitions)
	for _, p := range table.KeySchema {
		if val, ok := out[p.AttributeName]; !ok || attributeKind(val) != defined[p.AttributeName] {
			return nil, validationError("The provided key element does not match the schema")
		}
	}
	return out, nil
}

func buildKeyMap(item map[string]any, schema []types.DynamoDBKeySchemaElement) (map[string]any, error) {
	out := make(map[string]any, len(schema))
	for _, p := range schema {
		val, ok := item[p.AttributeName]
		if !ok {
			return nil, validationError("Missing key attribute %s", p.AttributeName)
		}
		out[p.AttributeName] = cloneAny(val)
	}
	return out, nil
}

func serializeKey(key map[string]any, schema []types.DynamoDBKeySchemaElement) (string, error) {
	parts := make([]string, 0, len(schema))
	for _, p := range schema {
		val, ok := key[p.AttributeName]
		if !ok {
			return "", validationError("Missing key attribute %s", p.AttributeName)
		}
		data, err := json.Marshal(val)
		if err != nil {
			return "", validationError("Invalid key attribute %s", p.AttributeName)
		}
		parts = append(parts, p.AttributeName+"="+string(data))
	}
	return strings.Join(parts, "|"), nil
}

func itemSize(item map[string]any) int {
	n := 0
	for k, v := range item {
		n += len(k) + attrSize(v)
	}
	return n
}

func attrSize(value any) int {
	kind, raw, ok := unwrapAttr(value)
	if !ok {
		return 0
	}
	switch kind {
	case "S", "N":
		s, _ := raw.(string)
		return len(s)
	case "B":
		s, _ := raw.(string)
		return base64.StdEncoding.DecodedLen(len(s))
	case "BOOL", "NULL":
		return 1
	case "SS", "NS", "BS":
		list, _ := raw.([]any)
		n := 0
		for _, e := range list {
			s, _ := e.(string)
			n += len(s)
		}
		return n
	case "L":
		list, _ := raw.([]any)
		n := 3
		for _, e := range list {
			n += 1 + attrSize(e)
		}
		return n
	case "M":
		m, _ := raw.(map[string]any)
		return 3 + itemSize(m) + len(m)
	}
	return 0
}

func scalarOrder(value any) (string, string) {
	kind, raw, ok := unwrapAttr(value)
	if !ok {
		return "", ""
	}
	s, _ := raw.(string)
	if kind == "B" {
		if dec, err := base64.StdEncoding.DecodeString(s); err == nil {
			s = string(dec)
		}
	}
	return kind, s
}

func asNumber(value any) (*big.Rat, bool) {
	if kind, raw, ok := unwrapAttr(value); ok && kind == "N" {
		if s, ok := raw.(string); ok {
			if c, err := canonicalNumber(s); err == nil {
				return new(big.Rat).SetString(c)
			}
		}
	}
	return nil, false
}

func compareScalars(left, right any) (int, bool) {
	lk, ls := scalarOrder(left)
	rk, rs := scalarOrder(right)
	if lk != rk {
		return 0, false
	}
	switch lk {
	case "N":
		if ln, ok := asNumber(left); ok {
			if rn, ok := asNumber(right); ok {
				return ln.Cmp(rn), true
			}
		}
	case "S", "B":
		return strings.Compare(ls, rs), true
	}
	return 0, false
}

func attributeValueEqual(left, right any) bool {
	l, err1 := canonicalizeAttr(left)
	r, err2 := canonicalizeAttr(right)
	if err1 != nil || err2 != nil {
		return false
	}
	lb, _ := json.Marshal(l)
	rb, _ := json.Marshal(r)
	return bytes.Equal(lb, rb)
}

func diffItemAttributes(base, target map[string]any) map[string]any {
	out := make(map[string]any)
	for k, v := range target {
		if !attributeValueEqual(base[k], v) {
			out[k] = cloneAny(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneItem(item map[string]any) map[string]any {
	if item == nil {
		return nil
	}
	return cloneAny(item).(map[string]any)
}

func cloneAny(value any) any {
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return v
		}
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = cloneAny(e)
		}
		return out
	case []any:
		if v == nil {
			return v
		}
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = cloneAny(e)
		}
		return out
	}
	return value
}

func cloneJSON[T any](src *T) *T {
	if src == nil {
		return nil
	}
	var out T
	b, _ := json.Marshal(src)
	_ = json.Unmarshal(b, &out)
	return &out
}
