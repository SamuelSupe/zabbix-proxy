package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"zabbix-proxy/internal/native"
)

type jsonFilter struct {
	op, path    string
	steps       []jsonSelector
	literal     val
	left, right *jsonFilter
	constant    bool
	constIdx    int
}
type jsonFilterParser struct {
	s               string
	i, depth, nodes int
	consts          int
}

func (p *jsonFilterParser) assignConst(f *jsonFilter) *jsonFilter {
	if f.constant {
		f.constIdx = p.consts
		p.consts++
	} else {
		f.constIdx = -1
	}
	return f
}

func parseJSONFilter(s string) (*jsonFilter, error) {
	if len(s) > 65536 {
		return nil, fmt.Errorf("JSONPath filter length limit exceeded")
	}
	p := jsonFilterParser{s: s}
	x, err := p.parse(0)
	p.space()
	if err == nil && p.i != len(s) {
		err = fmt.Errorf("unexpected JSONPath filter at %q", s[p.i:])
	}
	return x, err
}
func (p *jsonFilterParser) space() {
	for p.i < len(p.s) && unicode.IsSpace(rune(p.s[p.i])) {
		p.i++
	}
}
func (p *jsonFilterParser) parse(min int) (*jsonFilter, error) {
	p.depth++
	p.nodes++
	defer func() { p.depth-- }()
	if p.depth > 128 || p.nodes > 4096 {
		return nil, fmt.Errorf("JSONPath filter complexity limit exceeded")
	}
	p.space()
	if p.i == len(p.s) {
		return nil, fmt.Errorf("missing JSONPath filter operand")
	}
	var x *jsonFilter
	switch ch := p.s[p.i]; {
	case ch == '(':
		p.i++
		var err error
		x, err = p.parse(0)
		if err != nil {
			return nil, err
		}
		p.space()
		if p.i == len(p.s) || p.s[p.i] != ')' {
			return nil, fmt.Errorf("unclosed JSONPath filter")
		}
		p.i++
	case ch == '!' || ch == '-':
		p.i++
		r, err := p.parse(7)
		if err != nil {
			return nil, err
		}
		x = p.assignConst(&jsonFilter{op: string(ch), left: r, constant: r.rootConstant()})
	case ch == '\'' || ch == '"':
		s, n, err := jsonQuoted(p.s[p.i:])
		if err != nil {
			return nil, err
		}
		p.i += n
		x = &jsonFilter{literal: val{s: s, str: true, known: true}}
	case ch == '$' || ch == '@':
		start := p.i
		p.i++
		for p.i < len(p.s) {
			c := p.s[p.i]
			if c == '[' {
				end, err := jsonBracketEnd(p.s[p.i:])
				if err != nil {
					return nil, err
				}
				p.i += end + 1
				continue
			}
			if c == '.' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
				p.i++
				continue
			}
			break
		}
		path := p.s[start:p.i]
		// Parse now, even if the document contains no candidates to evaluate.
		steps, err := parseJSONPath(path, true)
		if err != nil {
			return nil, err
		}
		x = p.assignConst(&jsonFilter{path: path, steps: steps, constant: ch == '$'})
	case ch >= '0' && ch <= '9' || ch == '.':
		start := p.i
		for p.i < len(p.s) && strings.ContainsRune("0123456789.eE", rune(p.s[p.i])) {
			p.i++
			if p.i < len(p.s) && (p.s[p.i-1] == 'e' || p.s[p.i-1] == 'E') && (p.s[p.i] == '+' || p.s[p.i] == '-') {
				p.i++
			}
		}
		n, err := strconv.ParseFloat(p.s[start:p.i], 64)
		if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
			return nil, fmt.Errorf("invalid JSONPath number")
		}
		x = &jsonFilter{literal: num(n)}
	case strings.HasPrefix(p.s[p.i:], "true"):
		p.i += len("true")
		x = &jsonFilter{literal: val{n: 1, known: true, jsonBool: true}}
	case strings.HasPrefix(p.s[p.i:], "false"):
		p.i += len("false")
		x = &jsonFilter{literal: val{known: true, jsonBool: true}}
	case strings.HasPrefix(p.s[p.i:], "null"):
		p.i += len("null")
		x = &jsonFilter{literal: val{known: true, jsonNull: true}}
	default:
		return nil, fmt.Errorf("invalid JSONPath operand at %q", p.s[p.i:])
	}
	for {
		p.space()
		op, prec := "", -1
		for _, v := range []struct {
			op   string
			prec int
		}{{"||", 1}, {"&&", 2}, {"==", 3}, {"!=", 3}, {"<=", 4}, {">=", 4}, {"<", 4}, {">", 4}, {"=~", 4}, {"+", 5}, {"-", 5}, {"*", 6}, {"/", 6}} {
			if strings.HasPrefix(p.s[p.i:], v.op) {
				op, prec = v.op, v.prec
				break
			}
		}
		if prec < min || op == "" {
			break
		}
		p.i += len(op)
		r, err := p.parse(prec + 1)
		if err != nil {
			return nil, err
		}
		x = p.assignConst(&jsonFilter{op: op, left: x, right: r, constant: x.rootConstant() && r.rootConstant()})
	}
	return x, nil
}
func (x *jsonFilter) rootConstant() bool {
	return x.constant || x.op == "" && x.path == ""
}

var errJSONPathWork = errors.New("JSONPath byte work limit exceeded")

type filterVal struct {
	val
	composite     any
	compositeMin  int
	compositeMax  int
	compositeSize int
}

func (v *filterVal) materialize() (string, error) {
	if v.composite == nil {
		return jsonFilterText(v.val), nil
	}
	text, err := marshalJSONText(v.composite)
	if err != nil {
		return "", err
	}
	v.s = text
	v.str = true
	v.composite = nil
	return text, nil
}

type constFilterSlot struct {
	ready bool
	val   filterVal
}

type pendingComposite struct {
	v  any
	lo int
}

type jsonPathWork struct {
	root           any
	visited, bytes int
	slack          int
	pending        []pendingComposite
	constInline    [8]constFilterSlot
	constExtra     []constFilterSlot
	constOwner     *jsonFilter
}

func (w *jsonPathWork) resetConstants(owner *jsonFilter) {
	if w.constOwner == owner {
		return
	}
	w.constOwner = owner
	w.constInline = [8]constFilterSlot{}
	clear(w.constExtra)
}

func (w *jsonPathWork) constSlot(idx int) *constFilterSlot {
	if idx < len(w.constInline) {
		return &w.constInline[idx]
	}
	extraIdx := idx - len(w.constInline)
	if extraIdx >= len(w.constExtra) {
		next := make([]constFilterSlot, extraIdx+1)
		copy(next, w.constExtra)
		w.constExtra = next
	}
	return &w.constExtra[extraIdx]
}

func (w *jsonPathWork) refinePending() error {
	for _, p := range w.pending {
		exact := jsonSize(p.v, w.bytes+p.lo)
		extra := exact - p.lo
		if extra > w.bytes {
			w.pending = nil
			w.slack = 0
			return errJSONPathWork
		}
		w.bytes -= extra
	}
	w.pending = w.pending[:0]
	w.slack = 0
	return nil
}

func (w *jsonPathWork) charge(size int) error {
	if size > w.bytes {
		return errJSONPathWork
	}
	w.bytes -= size
	if w.slack > w.bytes {
		return w.refinePending()
	}
	return nil
}

func (x *jsonFilter) matches(current any, work *jsonPathWork) (bool, error) {
	work.resetConstants(x)
	v, _, err := x.eval(current, work)
	if err != nil {
		return false, err
	}
	if x.path != "" {
		return v.known, nil
	}
	if err := work.charge(numericTextBytes(v)); err != nil {
		return false, err
	}
	return jsonTruth(v), nil
}
func jsonNumeric(v filterVal) (float64, bool) {
	if !v.known || v.jsonNull || v.jsonBool || v.composite != nil {
		return 0, false
	}
	if !v.str {
		return v.n, true
	}
	if v.s == "" {
		return 0, false
	}
	first := v.s[0]
	if !((first >= '0' && first <= '9') || first == '+' || first == '-' || first == '.') {
		return 0, false
	}
	n, err := strconv.ParseFloat(v.s, 64)
	return n, err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
}

// ParseFloat rejects other leading bytes immediately, even for very long text.
func numericTextBytes(v filterVal) int {
	if v.composite != nil || !v.str || v.s == "" {
		return 0
	}
	first := v.s[0]
	if first >= '0' && first <= '9' || strings.ContainsRune("+-.iInN", rune(first)) {
		return len(v.s)
	}
	return 0
}

func (w *jsonPathWork) scalar(v any) (filterVal, error) {
	switch v := v.(type) {
	case string:
		return filterVal{val: val{s: v, str: true, known: true}}, nil
	case bool:
		result := boolean(v)
		result.jsonBool = true
		return filterVal{val: result}, nil
	case nil:
		return filterVal{val: val{known: true, jsonNull: true}}, nil
	case map[string]any, []any:
		lo, hi, ok := jsonSizeBounds(v, w.bytes)
		if !ok || lo > w.bytes {
			return filterVal{}, errJSONPathWork
		}
		w.bytes -= lo
		if hi > lo {
			w.slack += hi - lo
			w.pending = append(w.pending, pendingComposite{v: v, lo: lo})
			if w.slack > w.bytes {
				if err := w.refinePending(); err != nil {
					return filterVal{}, err
				}
			}
		}
		exact := 0
		if lo == hi {
			exact = lo
		}
		return filterVal{val: val{str: true, known: true}, composite: v, compositeMin: lo, compositeMax: hi, compositeSize: exact}, nil
	case json.Number:
		if err := w.charge(len(v)); err != nil {
			return filterVal{}, err
		}
		n, err := v.Float64()
		if err != nil {
			return filterVal{val: val{s: string(v), str: true, known: true}}, nil
		}
		return filterVal{val: num(n)}, nil
	case int:
		return filterVal{val: num(float64(v))}, nil
	default:
		return filterVal{}, nil
	}
}

func (x *jsonFilter) eval(current any, work *jsonPathWork) (filterVal, int, error) {
	work.visited++
	if work.visited > maxJSONPathVisits {
		return filterVal{}, -1, fmt.Errorf("JSONPath filter traversal limit exceeded")
	}
	if !x.constant {
		v, err := x.evaluate(current, work)
		return v, -1, err
	}
	slot := work.constSlot(x.constIdx)
	if slot.ready {
		return slot.val, x.constIdx, nil
	}
	v, err := x.evaluate(current, work)
	if err != nil {
		return filterVal{}, -1, err
	}
	slot.val = v
	slot.ready = true
	return slot.val, x.constIdx, nil
}

func (x *jsonFilter) evaluate(current any, work *jsonPathWork) (filterVal, error) {
	if x.path != "" {
		work.visited += len(x.steps)
		if work.visited > maxJSONPathVisits {
			return filterVal{}, fmt.Errorf("JSONPath filter traversal limit exceeded")
		}
		v := current
		if x.path[0] == '$' {
			v = work.root
		}
		for _, step := range x.steps {
			if len(step.names) > 0 {
				m, _ := v.(map[string]any)
				var found bool
				v, found = m[step.names[0]]
				if !found {
					return filterVal{}, nil
				}
			} else {
				array, _ := v.([]any)
				i := step.indexes[0]
				if i < 0 {
					i += len(array)
				}
				if i < 0 || i >= len(array) {
					return filterVal{}, nil
				}
				v = array[i]
			}
		}
		return work.scalar(v)
	}
	if x.op == "" {
		return filterVal{val: x.literal}, nil
	}
	a, aConst, err := x.left.eval(current, work)
	if err != nil {
		return filterVal{}, err
	}
	if x.right == nil {
		if err := work.charge(numericTextBytes(a)); err != nil {
			return filterVal{}, err
		}
		if x.op == "!" {
			return filterVal{val: boolean(!jsonTruth(a))}, nil
		}
		an, aok := jsonNumeric(a)
		if !aok {
			return filterVal{}, fmt.Errorf("JSONPath unary minus requires a number")
		}
		return filterVal{val: num(-an)}, nil
	}
	if x.op == "&&" || x.op == "||" {
		if err := work.charge(numericTextBytes(a)); err != nil {
			return filterVal{}, err
		}
		truth := jsonTruth(a)
		if x.op == "&&" && !truth {
			return filterVal{val: boolean(false)}, nil
		}
		if x.op == "||" && truth {
			return filterVal{val: boolean(true)}, nil
		}
		b, _, err := x.right.eval(current, work)
		if err != nil {
			return filterVal{}, err
		}
		if err := work.charge(numericTextBytes(b)); err != nil {
			return filterVal{}, err
		}
		return filterVal{val: boolean(jsonTruth(b))}, nil
	}
	b, bConst, err := x.right.eval(current, work)
	if err != nil {
		return filterVal{}, err
	}
	if x.op == "=~" {
		if !a.known || !b.known || a.jsonNull || b.jsonNull || math.IsNaN(a.n) || math.IsNaN(b.n) {
			return filterVal{val: boolean(false)}, nil
		}
		subject, err := a.materialize()
		if err != nil {
			return filterVal{}, err
		}
		if aConst >= 0 {
			work.constSlot(aConst).val = a
		}
		pattern, err := b.materialize()
		if err != nil {
			return filterVal{}, err
		}
		if bConst >= 0 {
			work.constSlot(bConst).val = b
		}
		if err := work.charge(len(subject) + len(pattern)); err != nil {
			return filterVal{}, err
		}
		groups, err := native.Regex(pattern, subject)
		return filterVal{val: boolean(groups != nil)}, err
	}
	if err := work.charge(numericTextBytes(a) + numericTextBytes(b)); err != nil {
		return filterVal{}, err
	}

	an, aok := jsonNumeric(a)
	bn, bok := jsonNumeric(b)

	switch x.op {
	case "==", "!=", "<", "<=", ">", ">=":
		if a.jsonNull || b.jsonNull || !a.known || !b.known {
			// A missing path compares equal to a JSON null operand in native filters,
			// and never compares equal or ordered against defined non-null values.
			same := (a.jsonNull || !a.known) && (b.jsonNull || !b.known)
			return filterVal{val: boolean(x.op == "==" && same || x.op == "!=" && !same)}, nil
		}
		if math.IsNaN(a.n) || math.IsNaN(b.n) {
			return filterVal{val: boolean(x.op == "!=")}, nil
		}
		compare := 0
		if aok && bok {
			if an == bn || math.Abs(an-bn) <= 0.000001 {
				compare = 0
			} else if an < bn {
				compare = -1
			} else {
				compare = 1
			}
		} else {
			if (x.op == "==" || x.op == "!=") && (a.composite != nil || b.composite != nil) {
				minA, maxA := a.compositeMin, a.compositeMax
				if a.composite == nil {
					n := len(jsonFilterText(a.val))
					minA, maxA = n, n
				}
				minB, maxB := b.compositeMin, b.compositeMax
				if b.composite == nil {
					n := len(jsonFilterText(b.val))
					minB, maxB = n, n
				}
				if maxA < minB || maxB < minA {
					if err := work.charge(min(minA, minB)); err != nil {
						return filterVal{}, err
					}
					return filterVal{val: boolean(x.op == "!=")}, nil
				}
				lenA := a.compositeSize
				if a.composite != nil && lenA == 0 {
					lenA = jsonSize(a.composite, maxPreprocessBytes)
					a.compositeSize = lenA
				} else if a.composite == nil {
					lenA = minA
				}
				lenB := b.compositeSize
				if b.composite != nil && lenB == 0 {
					lenB = jsonSize(b.composite, maxPreprocessBytes)
					b.compositeSize = lenB
				} else if b.composite == nil {
					lenB = minB
				}
				if lenA != lenB {
					if err := work.charge(min(lenA, lenB)); err != nil {
						return filterVal{}, err
					}
					return filterVal{val: boolean(x.op == "!=")}, nil
				}
			}
			left, err := a.materialize()
			if err != nil {
				return filterVal{}, err
			}
			if aConst >= 0 {
				work.constSlot(aConst).val = a
			}
			right, err := b.materialize()
			if err != nil {
				return filterVal{}, err
			}
			if bConst >= 0 {
				work.constSlot(bConst).val = b
			}
			if err := work.charge(min(len(left), len(right))); err != nil {
				return filterVal{}, err
			}
			compare = strings.Compare(left, right)
		}
		switch x.op {
		case "==":
			return filterVal{val: boolean(compare == 0)}, nil
		case "!=":
			return filterVal{val: boolean(compare != 0)}, nil
		case "<":
			return filterVal{val: boolean(compare < 0)}, nil
		case "<=":
			return filterVal{val: boolean(compare <= 0)}, nil
		case ">":
			return filterVal{val: boolean(compare > 0)}, nil
		case ">=":
			return filterVal{val: boolean(compare >= 0)}, nil
		}
	}

	if !aok || !bok {
		return filterVal{}, fmt.Errorf("JSONPath operator %s requires numeric operands", x.op)
	}
	switch x.op {
	case "+":
		return filterVal{val: num(an + bn)}, nil
	case "-":
		return filterVal{val: num(an - bn)}, nil
	case "*":
		return filterVal{val: num(an * bn)}, nil
	case "/":
		// JSONPath uses IEEE division; unlike Trigger arithmetic, a nonzero
		// number divided by zero participates in comparison as infinity.
		return filterVal{val: val{n: an / bn, known: true}}, nil
	}
	return filterVal{}, fmt.Errorf("invalid JSONPath operator")
}

func jsonFilterText(v val) string {
	if !v.known {
		return ""
	}
	if v.str {
		return v.s
	}
	if v.jsonBool {
		return strconv.FormatBool(v.n != 0)
	}
	return strconv.FormatFloat(v.n, 'g', -1, 64)
}
func jsonTruth(v filterVal) bool {
	if !v.known {
		return false
	}
	if v.composite != nil {
		return true
	}
	if v.jsonBool {
		return v.n != 0
	}
	if n, ok := jsonNumeric(v); ok {
		return n != 0 && !math.IsNaN(n)
	}
	return v.str && v.s != ""
}

// countArrayFast accelerates common flat scalar comparisons (with optional
// constant && conjunct) inside array[?(...)].length() loops while preserving
// exact visit limits, match limits, and lazy short-circuit error semantics.
func (x *jsonFilter) countArrayFast(array []any, work *jsonPathWork, maxMatches int) (int, bool, error) {
	pred := x
	var constRight *jsonFilter
	extraVisits := 0
	if x.op == "&&" && x.right != nil && x.right.constant && x.left != nil {
		pred = x.left
		constRight = x.right
		extraVisits = 1 // top-level && node
	}
	// Match `@ == <numLit>` or `@ != <numLit>` (or `@.field == <numLit>`).
	if (pred.op != "==" && pred.op != "!=") || pred.left == nil || pred.right == nil {
		return 0, false, nil
	}
	left, right := pred.left, pred.right
	if right.op != "" || right.path != "" || !right.literal.known || right.literal.str || right.literal.jsonBool || right.literal.jsonNull || math.IsNaN(right.literal.n) {
		return 0, false, nil
	}
	if left.path == "" || left.path[0] != '@' || len(left.steps) > 1 {
		return 0, false, nil
	}
	field := ""
	if len(left.steps) == 1 {
		if len(left.steps[0].names) != 1 {
			return 0, false, nil
		}
		field = left.steps[0].names[0]
	}
	target := right.literal.n
	wantEq := pred.op == "=="
	// Exact visit count per element for `pred`: 1 (op) + 1 (left) + len(steps) + 1 (right)
	predVisits := extraVisits + 3 + len(left.steps)
	work.resetConstants(x)
	rightReady, rightTruth := false, true
	count := 0
	for _, elem := range array {
		work.visited += predVisits
		if work.visited > maxJSONPathVisits {
			return 0, true, fmt.Errorf("JSONPath filter traversal limit exceeded")
		}
		val := elem
		if field != "" {
			m, ok := elem.(map[string]any)
			if !ok {
				val = nil
			} else if v, exists := m[field]; exists {
				val = v
			} else {
				val = nil
			}
		}
		var n float64
		var isNum bool
		switch tv := val.(type) {
		case int:
			n, isNum = float64(tv), true
		case json.Number:
			if err := work.charge(len(tv)); err != nil {
				return 0, true, err
			}
			if f, err := tv.Float64(); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
				n, isNum = f, true
			}
		case string:
			if tv != "" {
				c := tv[0]
				if (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.' || c == 'i' || c == 'I' || c == 'n' || c == 'N' {
					if err := work.charge(len(tv)); err != nil {
						return 0, true, err
					}
					if f, err := strconv.ParseFloat(tv, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
						n, isNum = f, true
					}
				}
			}
		case nil:
			if wantEq {
				continue
			}
			// null != num is true
			isNum = false
		default:
			// Fallback to general evaluator for unexpected/composite element types.
			work.visited -= predVisits
			ok, err := x.matches(elem, work)
			if err != nil {
				return 0, true, err
			}
			if ok {
				count++
				if count > maxMatches {
					return 0, true, fmt.Errorf("JSONPath match limit exceeded")
				}
			}
			continue
		}
		eq := isNum && (n == target || math.Abs(n-target) <= 0.000001)
		if eq != wantEq {
			continue
		}
		if constRight != nil {
			if !rightReady {
				rv, _, err := constRight.eval(elem, work)
				if err != nil {
					return 0, true, err
				}
				if err := work.charge(numericTextBytes(rv)); err != nil {
					return 0, true, err
				}
				rightTruth = jsonTruth(rv)
				rightReady = true
			} else {
				work.visited++
				if work.visited > maxJSONPathVisits {
					return 0, true, fmt.Errorf("JSONPath filter traversal limit exceeded")
				}
			}
			if !rightTruth {
				continue
			}
		}
		count++
		if count > maxMatches {
			return 0, true, fmt.Errorf("JSONPath match limit exceeded")
		}
	}
	return count, true, nil
}
