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
}
type jsonFilterParser struct {
	s               string
	i, depth, nodes int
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
		x = &jsonFilter{op: string(ch), left: r, constant: r.rootConstant()}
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
		x = &jsonFilter{path: path, steps: steps, constant: ch == '$'}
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
		x = &jsonFilter{op: op, left: x, right: r, constant: x.rootConstant() && r.rootConstant()}
	}
	return x, nil
}
func (x *jsonFilter) rootConstant() bool {
	return x.constant || x.op == "" && x.path == ""
}

var errJSONPathWork = errors.New("JSONPath byte work limit exceeded")

type jsonPathWork struct {
	root           any
	visited, bytes int
	constants      map[*jsonFilter]val
}

func (w *jsonPathWork) charge(size int) error {
	if size > w.bytes {
		return errJSONPathWork
	}
	w.bytes -= size
	return nil
}

func (x *jsonFilter) matches(current any, work *jsonPathWork) (bool, error) {
	v, err := x.eval(current, work)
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
func jsonNumeric(v val) (float64, bool) {
	if !v.known || v.jsonNull || v.jsonBool {
		return 0, false
	}
	if !v.str {
		return v.n, true
	}
	n, err := strconv.ParseFloat(v.s, 64)
	return n, err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
}

// ParseFloat rejects other leading bytes immediately, even for very long text.
func numericTextBytes(v val) int {
	if !v.str || v.s == "" {
		return 0
	}
	first := v.s[0]
	if first >= '0' && first <= '9' || strings.ContainsRune("+-.iInN", rune(first)) {
		return len(v.s)
	}
	return 0
}

func (w *jsonPathWork) scalar(v any) (val, error) {
	switch v := v.(type) {
	case string:
		return val{s: v, str: true, known: true}, nil
	case bool:
		result := boolean(v)
		result.jsonBool = true
		return result, nil
	case nil:
		return val{known: true, jsonNull: true}, nil
	case map[string]any, []any:
		if err := w.charge(jsonSize(v, w.bytes)); err != nil {
			return val{}, err
		}
		text, err := marshalJSONText(v)
		return val{s: text, str: true, known: err == nil}, err
	case json.Number:
		if err := w.charge(len(v)); err != nil {
			return val{}, err
		}
		n, err := v.Float64()
		if err != nil {
			return val{}, nil
		}
		return num(n), nil
	case int:
		return num(float64(v)), nil
	default:
		return val{}, nil
	}
}

func (x *jsonFilter) eval(current any, work *jsonPathWork) (val, error) {
	work.visited++
	if work.visited > maxJSONPathVisits {
		return val{}, fmt.Errorf("JSONPath filter traversal limit exceeded")
	}
	if !x.constant {
		return x.evaluate(current, work)
	}
	if v, ok := work.constants[x]; ok {
		return v, nil
	}
	v, err := x.evaluate(current, work)
	if err == nil {
		if work.constants == nil {
			work.constants = make(map[*jsonFilter]val)
		}
		work.constants[x] = v
	}
	return v, err
}

func (x *jsonFilter) evaluate(current any, work *jsonPathWork) (val, error) {
	if x.path != "" {
		work.visited += len(x.steps)
		if work.visited > maxJSONPathVisits {
			return val{}, fmt.Errorf("JSONPath filter traversal limit exceeded")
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
					return val{}, nil
				}
			} else {
				array, _ := v.([]any)
				i := step.indexes[0]
				if i < 0 {
					i += len(array)
				}
				if i < 0 || i >= len(array) {
					return val{}, nil
				}
				v = array[i]
			}
		}
		return work.scalar(v)
	}
	if x.op == "" {
		return x.literal, nil
	}
	a, err := x.left.eval(current, work)
	if err != nil {
		return val{}, err
	}
	if x.right == nil {
		if err := work.charge(numericTextBytes(a)); err != nil {
			return val{}, err
		}
		if x.op == "!" {
			return boolean(!jsonTruth(a)), nil
		}
		an, aok := jsonNumeric(a)
		if !aok {
			return val{}, fmt.Errorf("JSONPath unary minus requires a number")
		}
		return num(-an), nil
	}
	b, err := x.right.eval(current, work)
	if err != nil {
		return val{}, err
	}
	if x.op == "=~" {
		if !a.known || !b.known || a.jsonNull || b.jsonNull || math.IsNaN(a.n) || math.IsNaN(b.n) {
			return boolean(false), nil
		}
		subject, pattern := jsonFilterText(a), jsonFilterText(b)
		if err := work.charge(len(subject) + len(pattern)); err != nil {
			return val{}, err
		}
		groups, err := native.Regex(pattern, subject)
		return boolean(groups != nil), err
	}
	if err := work.charge(numericTextBytes(a) + numericTextBytes(b)); err != nil {
		return val{}, err
	}
	if x.op == "&&" || x.op == "||" {
		if x.op == "&&" {
			return boolean(jsonTruth(a) && jsonTruth(b)), nil
		}
		return boolean(jsonTruth(a) || jsonTruth(b)), nil
	}

	an, aok := jsonNumeric(a)
	bn, bok := jsonNumeric(b)

	switch x.op {
	case "==", "!=", "<", "<=", ">", ">=":
		if a.jsonNull || b.jsonNull {
			// A missing path compares equal to a JSON null operand in native filters.
			same := (a.jsonNull || !a.known) && (b.jsonNull || !b.known)
			return boolean(x.op == "==" && same || x.op == "!=" && !same), nil
		}
		if math.IsNaN(a.n) || math.IsNaN(b.n) {
			return boolean(x.op == "!="), nil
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
			left, right := jsonFilterText(a), jsonFilterText(b)
			if err := work.charge(min(len(left), len(right))); err != nil {
				return val{}, err
			}
			compare = strings.Compare(left, right)
		}
		switch x.op {
		case "==":
			return boolean(compare == 0), nil
		case "!=":
			return boolean(compare != 0), nil
		case "<":
			return boolean(compare < 0), nil
		case "<=":
			return boolean(compare <= 0), nil
		case ">":
			return boolean(compare > 0), nil
		case ">=":
			return boolean(compare >= 0), nil
		}
	}

	if !aok || !bok {
		return val{}, fmt.Errorf("JSONPath operator %s requires numeric operands", x.op)
	}
	switch x.op {
	case "+":
		return num(an + bn), nil
	case "-":
		return num(an - bn), nil
	case "*":
		return num(an * bn), nil
	case "/":
		// JSONPath uses IEEE division; unlike Trigger arithmetic, a nonzero
		// number divided by zero participates in comparison as infinity.
		return val{n: an / bn, known: true}, nil
	}
	return val{}, fmt.Errorf("invalid JSONPath operator")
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
func jsonTruth(v val) bool {
	if !v.known {
		return false
	}
	if v.jsonBool {
		return v.n != 0
	}
	if n, ok := jsonNumeric(v); ok {
		return n != 0 && !math.IsNaN(n)
	}
	return v.str && v.s != ""
}
