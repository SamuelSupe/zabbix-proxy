package engine

import (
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
		x = &jsonFilter{op: string(ch), left: r}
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
		x = &jsonFilter{path: path, steps: steps}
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
		x = &jsonFilter{literal: jsonScalar(true)}
	case strings.HasPrefix(p.s[p.i:], "false"):
		p.i += len("false")
		x = &jsonFilter{literal: jsonScalar(false)}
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
		x = &jsonFilter{op: op, left: x, right: r}
	}
	return x, nil
}
func (x *jsonFilter) matches(root, current any, visited *int) (bool, error) {
	v, err := x.eval(root, current, visited)
	if err != nil {
		return false, err
	}
	if x.path != "" {
		return v.known, nil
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
func jsonScalar(v any) val {
	switch v.(type) {
	case string:
		s, _ := v.(string)
		return val{s: s, str: true, known: true}
	case bool:
		result := boolean(v.(bool))
		result.jsonBool = true
		return result
	case nil:
		return val{known: true, jsonNull: true}
	case map[string]any, []any:
		s, err := jsonText(v)
		return val{s: s, str: true, known: err == nil}
	}
	s, err := jsonText(v)
	if err != nil {
		return val{}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return val{}
	}
	return num(n)
}
func (x *jsonFilter) eval(root, current any, visited *int) (val, error) {
	*visited += 1 + len(x.steps)
	if *visited > maxJSONPathVisits {
		return val{}, fmt.Errorf("JSONPath filter traversal limit exceeded")
	}
	if x.path != "" {
		v := current
		if x.path[0] == '$' {
			v = root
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
		return jsonScalar(v), nil
	}
	if x.op == "" {
		return x.literal, nil
	}
	a, err := x.left.eval(root, current, visited)
	if err != nil {
		return val{}, err
	}
	an, aok := jsonNumeric(a)
	if x.right == nil {
		if x.op == "!" {
			return boolean(!jsonTruth(a)), nil
		}
		if !aok {
			return val{}, fmt.Errorf("JSONPath unary minus requires a number")
		}
		return num(-an), nil
	}
	b, err := x.right.eval(root, current, visited)
	if err != nil {
		return val{}, err
	}
	bn, bok := jsonNumeric(b)
	if x.op == "&&" || x.op == "||" {
		if x.op == "&&" {
			return boolean(jsonTruth(a) && jsonTruth(b)), nil
		}
		return boolean(jsonTruth(a) || jsonTruth(b)), nil
	}

	if x.op == "=~" {
		if !a.known || !b.known || a.jsonNull || b.jsonNull || math.IsNaN(a.n) || math.IsNaN(b.n) {
			return boolean(false), nil
		}
		groups, err := native.Regex(jsonFilterText(b), jsonFilterText(a))
		return boolean(groups != nil), err
	}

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
			compare = strings.Compare(jsonFilterText(a), jsonFilterText(b))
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
