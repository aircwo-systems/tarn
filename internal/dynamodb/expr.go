package dynamodb

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

type exprErr struct{ err error }

func failExpr(err error) { panic(exprErr{err}) }
func catchExpr(err *error) {
	if r := recover(); r != nil {
		if e, ok := r.(exprErr); ok {
			*err = e.err
			return
		}
		panic(r)
	}
}

type token struct{ kind, text string }
type exprParser struct {
	tokens []token
	pos    int
	item   map[string]any
	names  map[string]string
	values map[string]any
}

func evaluateConditionExpression(expr string, item map[string]any, names map[string]string, values map[string]any) (res bool, err error) {
	if strings.TrimSpace(expr) == "" {
		return true, nil
	}
	defer catchExpr(&err)
	return (&exprParser{tokens: tokenizeExpression(expr), item: item, names: names, values: values}).parseOr(true), nil
}

func applyProjectionExpression(item map[string]any, expr string, names map[string]string) (out map[string]any, err error) {
	if strings.TrimSpace(expr) == "" || item == nil {
		return cloneItem(item), nil
	}
	defer catchExpr(&err)
	out = make(map[string]any)
	for _, part := range splitTopLevel(expr, ',') {
		if path := mustPath(part, names); true {
			if val, ok := getPathValue(item, path); ok {
				if err := mutatePath(out, path, val, false); err != nil {
					failExpr(err)
				}
			}
		}
	}
	return out, nil
}

func applyUpdateExpression(item map[string]any, expr string, names map[string]string, values map[string]any) (err error) {
	rem := strings.TrimSpace(expr)
	if rem == "" {
		return validationError("UpdateExpression is required")
	}
	defer catchExpr(&err)
	for len(rem) > 0 {
		kw, body, rest := nextUpdateClause(rem)
		for _, part := range splitTopLevel(body, ',') {
			switch kw {
			case "SET":
				lhs, rhs, ok := strings.Cut(part, "=")
				if !ok {
					failExpr(validationError("Invalid SET assignment"))
				}
				if err := mutatePath(item, mustPath(lhs, names), evalUpdateValue(rhs, item, names, values), false); err != nil {
					failExpr(err)
				}
			case "REMOVE":
				_ = mutatePath(item, mustPath(part, names), nil, true)
			case "ADD", "DELETE":
				fields := strings.Fields(part)
				if len(fields) != 2 {
					failExpr(validationError("Invalid %s expression", kw))
				}
				path := mustPath(fields[0], names)
				val, ok := values[fields[1]]
				if !ok {
					failExpr(validationError("Missing expression value: %s", fields[1]))
				}
				existing, _ := getPathValue(item, path)
				updated := updateSetOrNum(existing, val, kw == "ADD")
				if err := mutatePath(item, path, updated, updated == nil); err != nil && updated != nil {
					failExpr(err)
				}
			}
		}
		rem = strings.TrimSpace(rest)
	}
	return nil
}

func nextUpdateClause(expr string) (string, string, string) {
	for _, kw := range []string{"SET", "REMOVE", "ADD", "DELETE"} {
		if !strings.HasPrefix(strings.ToUpper(expr), kw) {
			continue
		}
		body := strings.TrimSpace(expr[len(kw):])
		bodyUp, nextIdx := strings.ToUpper(body), len(body)
		for _, next := range []string{" SET ", " REMOVE ", " ADD ", " DELETE "} {
			if idx := indexTopLevel(bodyUp, next); idx >= 0 && idx < nextIdx {
				nextIdx = idx
			}
		}
		return kw, strings.TrimSpace(body[:nextIdx]), strings.TrimSpace(body[nextIdx:])
	}
	failExpr(validationError("Invalid UpdateExpression"))
	return "", "", ""
}

func evalUpdateValue(expr string, item map[string]any, names map[string]string, values map[string]any) any {
	expr = strings.TrimSpace(expr)
	for _, op := range []string{"+", "-"} {
		if idx := indexTopLevel(expr, op); idx > 0 {
			return arithmeticAttribute(evalUpdateValue(expr[:idx], item, names, values), evalUpdateValue(expr[idx+1:], item, names, values), op)
		}
	}
	for _, fn := range []string{"if_not_exists", "list_append"} {
		args, ok := callArgs(expr, fn)
		if !ok {
			continue
		}
		if len(args) != 2 {
			failExpr(validationError("Invalid UpdateExpression: Incorrect number of operands for operator or function; operator or function: %s", fn))
		}
		if fn == "if_not_exists" {
			if val, ok := getPathValue(item, mustPath(args[0], names)); ok {
				return cloneAny(val)
			}
			return evalUpdateValue(args[1], item, names, values)
		}
		out := make([]any, 0)
		for _, arg := range args {
			val := evalUpdateValue(arg, item, names, values)
			k, raw, ok := unwrapAttr(val)
			list, lok := raw.([]any)
			if !ok || k != "L" || !lok {
				failExpr(validationError("Invalid UpdateExpression: Incorrect operand type for operator or function; operator or function: list_append, operand type: %s", attributeKind(val)))
			}
			out = append(out, list...)
		}
		return map[string]any{"L": out}
	}
	if strings.HasPrefix(expr, ":") {
		if val, ok := values[expr]; ok {
			return cloneAny(val)
		}
		failExpr(validationError("Invalid UpdateExpression: An expression attribute value used in expression is not defined; attribute value: %s", expr))
	}
	val, ok := getPathValue(item, mustPath(expr, names))
	if !ok {
		failExpr(validationError("The provided expression refers to an attribute that does not exist in the item"))
	}
	return cloneAny(val)
}

func callArgs(expr, name string) ([]string, bool) {
	if len(expr) <= len(name) || !strings.EqualFold(expr[:len(name)], name) {
		return nil, false
	}
	rest := strings.TrimSpace(expr[len(name):])
	if !strings.HasPrefix(rest, "(") || !strings.HasSuffix(rest, ")") {
		return nil, false
	}
	for i, d := 0, 0; i < len(rest); i++ {
		if rest[i] == '(' {
			d++
		} else if rest[i] == ')' {
			if d--; d == 0 && i != len(rest)-1 {
				return nil, false
			}
		}
	}
	return splitTopLevel(rest[1:len(rest)-1], ','), true
}

func arithmeticAttribute(left, right any, op string) any {
	ln, lok := asNumber(left)
	rn, rok := asNumber(right)
	if !lok || !rok {
		failExpr(validationError("Arithmetic updates require numeric attribute values"))
	}
	res := new(big.Rat)
	if op == "+" {
		res.Add(ln, rn)
	} else {
		res.Sub(ln, rn)
	}
	prec, _ := res.FloatPrec()
	text, err := canonicalNumber(res.FloatString(prec))
	if err != nil {
		failExpr(err)
	}
	return map[string]any{"N": text}
}

func updateSetOrNum(existing, incoming any, add bool) any {
	if add {
		if existing == nil {
			return cloneAny(incoming)
		}
		if _, ok := asNumber(existing); ok {
			return arithmeticAttribute(existing, incoming, "+")
		}
	}
	es, ek := mustSetValues(existing)
	is, ik := mustSetValues(incoming)
	if ek != ik {
		op := "DELETE"
		if add {
			op = "ADD"
		}
		failExpr(validationError("%s on sets requires matching types", op))
	}
	m := make(map[string]any, len(es)+len(is))
	for _, e := range es {
		m[fmt.Sprint(e)] = e
	}
	for _, e := range is {
		if add {
			m[fmt.Sprint(e)] = e
		} else {
			delete(m, fmt.Sprint(e))
		}
	}
	if len(m) == 0 {
		return nil
	}
	out := make([]any, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[k])
	}
	return map[string]any{ek: out}
}

func mustSetValues(value any) ([]any, string) {
	if kind, raw, ok := unwrapAttr(value); ok && (kind == "SS" || kind == "NS" || kind == "BS") {
		if list, ok := raw.([]any); ok {
			return list, kind
		}
		failExpr(validationError("Set attribute is invalid"))
	}
	failExpr(validationError("Operation requires a set attribute"))
	return nil, ""
}

func tokenizeExpression(expr string) []token {
	var tokens []token
	for i := 0; i < len(expr); {
		ch := expr[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r':
			i++
		case ch == '(' || ch == ')' || ch == ',':
			tokens, i = append(tokens, token{string(ch), string(ch)}), i+1
		case i+1 < len(expr) && (expr[i:i+2] == "<=" || expr[i:i+2] == ">=" || expr[i:i+2] == "<>"):
			tokens, i = append(tokens, token{"op", expr[i : i+2]}), i+2
		case ch == '=' || ch == '<' || ch == '>':
			tokens, i = append(tokens, token{"op", string(ch)}), i+1
		default:
			start := i
			for i < len(expr) && (strings.ContainsRune("#:_.[-]", rune(expr[i])) || (expr[i] >= 'a' && expr[i] <= 'z') || (expr[i] >= 'A' && expr[i] <= 'Z') || (expr[i] >= '0' && expr[i] <= '9')) {
				i++
			}
			if i == start {
				failExpr(validationError("Invalid expression token: %c", ch))
			}
			word := expr[start:i]
			switch up := strings.ToUpper(word); up {
			case "AND", "OR", "NOT", "BETWEEN", "IN":
				tokens = append(tokens, token{up, up})
			default:
				tokens = append(tokens, token{"word", word})
			}
		}
	}
	return tokens
}

func (p *exprParser) parseOr(eval bool) bool {
	res := p.parseAnd(eval)
	for p.match("OR") {
		res = p.parseAnd(eval && !res) || res
	}
	return res
}
func (p *exprParser) parseAnd(eval bool) bool {
	res := p.parseNot(eval)
	for p.match("AND") {
		res = p.parseNot(eval && res) && res
	}
	return res
}
func (p *exprParser) parseNot(eval bool) bool {
	if p.match("NOT") {
		return !p.parsePrimary(eval)
	}
	return p.parsePrimary(eval)
}

func (p *exprParser) parsePrimary(eval bool) bool {
	if p.match("(") {
		v := p.parseOr(eval)
		if !p.match(")") {
			failExpr(validationError("Invalid expression"))
		}
		return v
	}
	if p.pos+1 < len(p.tokens) && p.tokens[p.pos].kind == "word" && p.tokens[p.pos+1].kind == "(" && !strings.EqualFold(p.tokens[p.pos].text, "size") {
		name := p.consume().text
		vals, oks := p.parseArgList(eval, "Invalid function call", true)
		return eval && evalFunc(name, vals, oks)
	}
	left, lok := p.parseOperand(eval)
	switch {
	case p.match("BETWEEN"):
		lo, loOK := p.parseOperand(eval && lok)
		if !p.match("AND") {
			failExpr(validationError("Invalid BETWEEN expression"))
		}
		hi, hiOK := p.parseOperand(eval && lok && loOK)
		if !eval || !lok || !loOK || !hiOK {
			return false
		}
		lc, ok1 := compareScalars(left, lo)
		hc, ok2 := compareScalars(left, hi)
		return ok1 && ok2 && lc >= 0 && hc <= 0
	case p.match("IN"):
		vals, oks := p.parseArgList(eval && lok, "Invalid IN expression", false)
		for i, v := range vals {
			if eval && lok && oks[i] && attributeValueEqual(left, v) {
				return true
			}
		}
	case p.peek("op"):
		op := p.consume().text
		right, rok := p.parseOperand(eval)
		return eval && evalCompare(op, left, lok, right, rok)
	}
	return false
}

func (p *exprParser) parseArgList(eval bool, errMsg string, allowEmpty bool) ([]any, []bool) {
	if !p.match("(") {
		failExpr(validationError("%s", errMsg))
	}
	var vals []any
	var oks []bool
	if allowEmpty && p.match(")") {
		return vals, oks
	}
	for {
		v, ok := p.parseOperand(eval)
		vals, oks = append(vals, v), append(oks, ok)
		if p.match(")") {
			return vals, oks
		}
		if !p.match(",") {
			failExpr(validationError("%s", errMsg))
		}
	}
}

func (p *exprParser) parseOperand(eval bool) (any, bool) {
	if p.pos >= len(p.tokens) {
		failExpr(validationError("Unexpected end of expression"))
	}
	tok := p.consume()
	if tok.kind != "word" {
		failExpr(validationError("Invalid expression token: %s", tok.text))
	}
	if strings.EqualFold(tok.text, "size") && p.peek("(") {
		vals, oks := p.parseArgList(eval, "Invalid function call", true)
		if len(vals) != 1 {
			failExpr(validationError("Invalid ConditionExpression: Incorrect number of operands for operator or function; operator or function: size"))
		}
		if !eval || !oks[0] {
			return nil, false
		}
		return evalSize(vals[0])
	}
	if !eval {
		return nil, false
	}
	if strings.HasPrefix(tok.text, ":") {
		if val, ok := p.values[tok.text]; ok {
			return cloneAny(val), true
		}
		failExpr(validationError("Missing expression value: %s", tok.text))
	}
	return getPathValue(p.item, mustPath(tok.text, p.names))
}

func (p *exprParser) peek(k string) bool {
	return p.pos < len(p.tokens) && (p.tokens[p.pos].kind == k || p.tokens[p.pos].text == k)
}
func (p *exprParser) match(k string) bool {
	if !p.peek(k) {
		return false
	}
	p.pos++
	return true
}
func (p *exprParser) consume() token { tok := p.tokens[p.pos]; p.pos++; return tok }

func evalCompare(op string, lv any, lok bool, rv any, rok bool) bool {
	if !lok || !rok {
		return op == "<>" && lok != rok
	}
	if op == "=" || op == "<>" {
		return attributeValueEqual(lv, rv) == (op == "=")
	}
	c, ok := compareScalars(lv, rv)
	if !ok {
		return false
	}
	switch op {
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	case ">=":
		return c >= 0
	}
	failExpr(validationError("Unsupported comparator: %s", op))
	return false
}

func evalFunc(name string, args []any, oks []bool) bool {
	switch fn := strings.ToLower(name); fn {
	case "attribute_exists", "attribute_not_exists":
		if len(args) != 1 {
			failExpr(validationError("%s expects one argument", fn))
		}
		return oks[0] == (fn == "attribute_exists")
	case "begins_with", "contains", "attribute_type":
		if len(args) != 2 {
			failExpr(validationError("%s expects two arguments", fn))
		}
		if !oks[0] {
			return false
		}
		if fn == "attribute_type" {
			k, raw, ok := unwrapAttr(args[1])
			want, sok := raw.(string)
			if !ok || k != "S" || !sok {
				failExpr(validationError("Invalid ConditionExpression: Incorrect operand type for operator or function; operator or function: attribute_type"))
			}
			return attributeKind(args[0]) == want
		}
		if !oks[1] {
			return false
		}
		if fn == "begins_with" {
			lk, ls := scalarOrder(args[0])
			rk, rs := scalarOrder(args[1])
			return lk == rk && (lk == "S" || lk == "B") && strings.HasPrefix(ls, rs)
		}
		return containsValue(args[0], args[1])
	}
	failExpr(validationError("Unsupported function: %s", name))
	return false
}

func evalSize(val any) (any, bool) {
	kind, raw, ok := unwrapAttr(val)
	if !ok {
		return nil, false
	}
	var n int
	switch kind {
	case "S":
		n = len(raw.(string))
	case "B":
		_, s := scalarOrder(val)
		n = len(s)
	case "SS", "NS", "BS", "L":
		l, _ := raw.([]any)
		n = len(l)
	case "M":
		m, _ := raw.(map[string]any)
		n = len(m)
	default:
		return nil, false
	}
	return map[string]any{"N": strconv.Itoa(n)}, true
}

func containsValue(container, operand any) bool {
	kind, raw, ok := unwrapAttr(container)
	if !ok {
		return false
	}
	switch kind {
	case "S", "B":
		lk, cs := scalarOrder(container)
		rk, os := scalarOrder(operand)
		return lk == rk && strings.Contains(cs, os)
	case "SS", "NS", "BS", "L":
		list, _ := raw.([]any)
		for _, e := range list {
			if kind != "L" {
				e = map[string]any{kind[:1]: e}
			}
			if attributeValueEqual(e, operand) {
				return true
			}
		}
	}
	return false
}

type pathSegment struct {
	name    string
	index   int
	isIndex bool
}

func mustPath(raw string, names map[string]string) []pathSegment {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		failExpr(validationError("Invalid path"))
	}
	var segments []pathSegment
	for _, part := range strings.Split(raw, ".") {
		base := strings.TrimSpace(part)
		if base == "" {
			failExpr(validationError("Invalid path"))
		}
		var suffixes []int
		for start := strings.IndexByte(base, '['); start >= 0; start = strings.IndexByte(base, '[') {
			end := strings.IndexByte(base[start:], ']')
			if end < 0 {
				failExpr(validationError("Invalid list index in path"))
			}
			idx, err := strconv.Atoi(base[start+1 : start+end])
			if err != nil {
				failExpr(validationError("Invalid list index in path"))
			}
			suffixes, base = append(suffixes, idx), base[:start]+base[start+end+1:]
		}
		if rep, ok := names[base]; ok {
			base = rep
		}
		segments = append(segments, pathSegment{name: base})
		for _, idx := range suffixes {
			segments = append(segments, pathSegment{index: idx, isIndex: true})
		}
	}
	return segments
}

func stepMap(cur any, root bool) (map[string]any, bool) {
	m, ok := cur.(map[string]any)
	if !ok || root {
		return m, ok
	}
	m, ok = m["M"].(map[string]any)
	return m, ok
}

func stepList(cur any, idx int) ([]any, map[string]any, bool) {
	if m, ok := cur.(map[string]any); ok {
		if list, ok := m["L"].([]any); ok && idx >= 0 && idx < len(list) {
			return list, m, true
		}
	}
	return nil, nil, false
}

func walkPath(item map[string]any, path []pathSegment, depth int, create bool) (any, error) {
	var cur any = item
	for i := range depth {
		if seg := path[i]; seg.isIndex {
			list, _, ok := stepList(cur, seg.index)
			if !ok {
				return nil, validationError("Invalid document path")
			}
			cur = list[seg.index]
		} else if m, ok := stepMap(cur, i == 0); !ok {
			return nil, validationError("Invalid document path")
		} else if child, exists := m[seg.name]; !exists || (create && child == nil) {
			if !create {
				return nil, validationError("Invalid document path")
			}
			if path[i+1].isIndex {
				return nil, validationError("Cannot create list path automatically")
			}
			cur = map[string]any{"M": map[string]any{}}
			m[seg.name] = cur
		} else {
			cur = child
		}
	}
	return cur, nil
}

func getPathValue(item map[string]any, path []pathSegment) (any, bool) {
	if len(path) == 0 {
		return nil, false
	}
	v, err := walkPath(item, path, len(path), false)
	return v, err == nil
}

func mutatePath(item map[string]any, path []pathSegment, value any, del bool) error {
	if len(path) == 0 {
		return validationError("Invalid path")
	}
	cur, err := walkPath(item, path, len(path)-1, !del)
	if err != nil {
		return err
	}
	if last := path[len(path)-1]; last.isIndex {
		list, m, ok := stepList(cur, last.index)
		if !ok {
			return validationError("Invalid document path")
		}
		if del {
			m["L"] = slices.Delete(list, last.index, last.index+1)
		} else {
			list[last.index] = cloneAny(value)
		}
		return nil
	} else if m, ok := stepMap(cur, len(path) == 1); ok {
		if del {
			delete(m, last.name)
		} else {
			m[last.name] = cloneAny(value)
		}
		return nil
	} else if m, ok := cur.(map[string]any); ok {
		if del {
			delete(m, last.name)
		} else {
			m[last.name] = cloneAny(value)
		}
		return nil
	}
	return validationError("Invalid document path")
}

func scanDepth(s string, onZero func(i int) bool) int {
	for i, d := 0, 0; i < len(s); i++ {
		if s[i] == '(' {
			d++
		} else if s[i] == ')' && d > 0 {
			d--
		} else if d == 0 && onZero(i) {
			return i
		}
	}
	return -1
}

func indexTopLevel(s, sub string) int {
	return scanDepth(s, func(i int) bool { return strings.HasPrefix(s[i:], sub) })
}

func splitTopLevel(s string, sep byte) []string {
	var out []string
	start := 0
	scanDepth(s, func(i int) bool {
		if s[i] == sep {
			out, start = append(out, strings.TrimSpace(s[start:i])), i+1
		}
		return false
	})
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}
