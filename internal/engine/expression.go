package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"zabbix-proxy/internal/config"
)

type val struct {
	n        float64
	u        uint64
	integer  bool
	vec      []val
	vector   bool
	s        string
	str      bool
	known    bool
	jsonNull bool
	jsonBool bool
}

func num(n float64) val { return val{n: n, known: !math.IsInf(n, 0) && !math.IsNaN(n)} }
func unum(n uint64) val { return val{n: float64(n), u: n, integer: true, known: true} }

func (v val) numericOperand() val {
	if v.str {
		if n, err := strconv.ParseUint(v.s, 10, 64); err == nil {
			return unum(n)
		}
		if n, err := strconv.ParseFloat(v.s, 64); err == nil && finiteFloat(n) {
			return num(n)
		}
	}
	return v
}

type expr struct {
	op          string
	literal     val
	args        []string
	left, right *expr
	values      []*expr
}
type parser struct {
	depth, nodes int
	s            string
	i            int
}

var functions = map[string]bool{"last": true, "avg": true, "min": true, "max": true, "sum": true, "count": true, "find": true, "change": true, "diff": true, "nodata": true, "strlen": true, "first": true, "lastclock": true, "firstclock": true, "countunique": true, "logseverity": true, "logsource": true, "logeventid": true, "logtimestamp": true}

func parseExpression(s string) (*expr, error) {
	if len(s) > 65536 {
		return nil, fmt.Errorf("expression length limit exceeded")
	}
	p := &parser{s: s}
	x, e := p.parse(0)
	p.space()
	if e == nil && p.i != len(s) {
		e = fmt.Errorf("unexpected expression suffix %q", s[p.i:])
	}
	return x, e
}
func (p *parser) space() {
	for p.i < len(p.s) && unicode.IsSpace(rune(p.s[p.i])) {
		p.i++
	}
}
func (p *parser) parse(min int) (*expr, error) {
	p.depth++
	p.nodes++
	defer func() { p.depth-- }()
	if p.depth > 128 || p.nodes > 4096 {
		return nil, fmt.Errorf("expression complexity limit exceeded")
	}
	p.space()
	var x *expr
	if p.i >= len(p.s) {
		return nil, fmt.Errorf("missing expression operand")
	}
	switch ch := p.s[p.i]; {
	case strings.HasPrefix(p.s[p.i:], "{TRIGGER.VALUE}"):
		p.i += len("{TRIGGER.VALUE}")
		x = &expr{op: "trigger_value", args: []string{}}
	case ch == '(':
		p.i++
		var e error
		x, e = p.parse(0)
		if e != nil {
			return nil, e
		}
		p.space()
		if p.i >= len(p.s) || p.s[p.i] != ')' {
			return nil, fmt.Errorf("unclosed expression")
		}
		p.i++
	case ch == '-' || len(p.s)-p.i > 3 && strings.HasPrefix(p.s[p.i:], "not") &&
		(p.s[p.i+3] == '(' || unicode.IsSpace(rune(p.s[p.i+3]))):
		op := "neg"
		if ch == '-' {
			p.i++
		} else {
			op = "not"
			p.i += 3
		}
		r, e := p.parse(7)
		if e != nil {
			return nil, e
		}
		x = &expr{op: op, left: r}
	case ch == '"':
		start := p.i
		p.i++
		for p.i < len(p.s) {
			if p.s[p.i] == '\\' {
				p.i += 2
				continue
			}
			if p.s[p.i] == '"' {
				break
			}
			p.i++
		}
		if p.i >= len(p.s) {
			return nil, fmt.Errorf("unclosed string")
		}
		p.i++
		s, e := strconv.Unquote(p.s[start:p.i])
		if e != nil {
			return nil, e
		}
		x = &expr{literal: val{s: s, str: true, known: true}}
	case ch >= '0' && ch <= '9' || ch == '.':
		start := p.i
		for p.i < len(p.s) && strings.ContainsRune("0123456789.eE", rune(p.s[p.i])) {
			p.i++
			if p.i < len(p.s) && (p.s[p.i-1] == 'e' || p.s[p.i-1] == 'E') && (p.s[p.i] == '+' || p.s[p.i] == '-') {
				p.i++
			}
		}
		n, e := strconv.ParseFloat(p.s[start:p.i], 64)
		if e != nil {
			return nil, e
		}
		if p.i < len(p.s) {
			factor := map[byte]float64{'K': 1 << 10, 'M': 1 << 20, 'G': 1 << 30, 'T': 1 << 40, 's': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}
			if f, ok := factor[p.s[p.i]]; ok {
				n *= f
				p.i++
			}
		}
		if !finiteFloat(n) {
			return nil, fmt.Errorf("numeric literal overflow")
		}
		v := num(n)
		if integer, e := strconv.ParseUint(p.s[start:p.i], 10, 64); e == nil {
			v = unum(integer)
		}
		x = &expr{literal: v}
	default:
		start := p.i
		for p.i < len(p.s) && (unicode.IsLetter(rune(p.s[p.i])) || unicode.IsDigit(rune(p.s[p.i])) || p.s[p.i] == '_') {
			p.i++
		}
		name := p.s[start:p.i]
		_, valueFunction := valueFunctions[name]
		if !functions[name] && !valueFunction {
			return nil, fmt.Errorf("unsupported function %q", name)
		}
		p.space()
		if p.i >= len(p.s) || p.s[p.i] != '(' {
			return nil, fmt.Errorf("expected function arguments")
		}
		p.i++
		start = p.i
		depth := 0
		bracket := 0
		quoted := false
		var args []string
		for p.i < len(p.s) {
			c := p.s[p.i]
			if c == '\\' && quoted {
				p.i += 2
				continue
			}
			if c == '"' {
				quoted = !quoted
			}
			if !quoted {
				if c == '[' {
					bracket++
				}
				if c == ']' {
					bracket--
				}
				if bracket == 0 {
					if c == '(' {
						depth++
					}
					if c == ')' {
						if depth == 0 {
							args = append(args, strings.TrimSpace(p.s[start:p.i]))
							break
						}
						depth--
					}
					if c == ',' && depth == 0 {
						args = append(args, strings.TrimSpace(p.s[start:p.i]))
						start = p.i + 1
					}
				}
			}
			p.i++
		}
		if p.i >= len(p.s) {
			return nil, fmt.Errorf("unclosed function")
		}
		p.i++
		isAggregate := name == "min" || name == "max" || name == "sum" || name == "avg" || name == "count" || statisticalFunctions[name]
		if valueFunction && !(isAggregate && len(args) > 0 && strings.HasPrefix(args[0], "/")) {
			if len(args) == 1 && args[0] == "" {
				args = nil
			}
			arity := valueFunctions[name]
			if len(args) < arity[0] || len(args) > arity[1] {
				return nil, fmt.Errorf("invalid %s argument count", name)
			}
			if name == "histogram_quantile" && len(args) != 2 && (len(args) < 5 || len(args)%2 == 0) {
				return nil, fmt.Errorf("invalid histogram_quantile argument count")
			}
			x = &expr{op: name, values: make([]*expr, 0, len(args))}
			for _, argument := range args {
				child := parser{s: argument, depth: p.depth, nodes: p.nodes}
				value, err := child.parse(0)
				child.space()
				if err != nil {
					return nil, err
				}
				if child.i != len(child.s) {
					return nil, fmt.Errorf("invalid %s argument", name)
				}
				p.nodes = child.nodes
				x.values = append(x.values, value)
			}
		} else {
			x = &expr{op: name, args: args}
		}
	}
	for {
		p.space()
		op, prec, n := p.operator()
		if prec < min || n == 0 {
			break
		}
		p.i += n
		r, e := p.parse(prec + 1)
		if e != nil {
			return nil, e
		}
		x = &expr{op: op, left: x, right: r}
	}
	return x, nil
}
func (p *parser) operator() (string, int, int) {
	s := p.s[p.i:]
	for _, v := range []struct {
		op   string
		prec int
	}{{"or", 1}, {"and", 2}, {"<>", 3}, {"<=", 4}, {">=", 4}, {"=", 3}, {"<", 4}, {">", 4}, {"+", 5}, {"-", 5}, {"*", 6}, {"/", 6}} {
		if strings.HasPrefix(s, v.op) {
			if v.op == "and" || v.op == "or" {
				n := len(v.op)
				if len(s) > n && unicode.IsLetter(rune(s[n])) {
					continue
				}
			}
			return v.op, v.prec, len(v.op)
		}
	}
	return "", -1, 0
}
func (x *expr) eval(call func(string, []string) val) val {
	return x.evalWithRegex(call, nil)
}

func (x *expr) evalWithRegex(call func(string, []string) val, groups map[string][]config.RegularExpression) val {
	if x.op == "" {
		return x.literal
	}
	if x.values != nil {
		if timeFunctions[x.op] {
			return call(x.op, nil)
		}
		values := make([]val, 0, len(x.values))
		for _, argument := range x.values {
			value := argument.evalWithRegex(call, groups)
			if !value.known {
				return val{}
			}
			values = append(values, value)
		}
		return evaluateValueFunctionWithRegex(x.op, values, groups)
	}
	if x.args != nil {
		return call(x.op, x.args)
	}
	a := x.left.evalWithRegex(call, groups).numericOperand()
	if x.op == "neg" {
		if !a.known || a.str || a.vector {
			return val{}
		}
		return num(-a.n)
	}
	if x.op == "not" {
		if !a.known || a.str || a.vector {
			return val{}
		}
		return boolean(isZeroVal(a))
	}
	if a.known && !a.str && !a.vector {
		if x.op == "and" && isZeroVal(a) {
			return num(0)
		}
		if x.op == "or" && !isZeroVal(a) {
			return num(1)
		}
	}
	b := x.right.evalWithRegex(call, groups).numericOperand()
	if b.known && !b.str && !b.vector {
		if x.op == "and" && isZeroVal(b) {
			return num(0)
		}
		if x.op == "or" && !isZeroVal(b) {
			return num(1)
		}
	}
	if !a.known || !b.known || a.vector || b.vector {
		return val{}
	}
	if a.str || b.str {
		if x.op == "=" || x.op == "<>" {
			as, bs := a.s, b.s
			if !a.str {
				as = strconv.FormatFloat(a.n, 'g', -1, 64)
			}
			if !b.str {
				bs = strconv.FormatFloat(b.n, 'g', -1, 64)
			}
			if x.op == "=" {
				return boolean(as == bs)
			}
			return boolean(as != bs)
		}
		return val{}
	}
	if a.integer && b.integer {
		switch x.op {
		case "=":
			return boolean(a.u == b.u)
		case "<>":
			return boolean(a.u != b.u)
		case "<":
			return boolean(a.u < b.u)
		case ">":
			return boolean(a.u > b.u)
		case "<=":
			return boolean(a.u <= b.u)
		case ">=":
			return boolean(a.u >= b.u)
		}
	}
	switch x.op {
	case "+":
		return num(a.n + b.n)
	case "-":
		return num(a.n - b.n)
	case "*":
		return num(a.n * b.n)
	case "/":
		if b.n == 0 {
			return val{}
		}
		return num(a.n / b.n)
	case "=":
		return boolean(math.Abs(a.n-b.n) <= 0.000001)
	case "<>":
		return boolean(math.Abs(a.n-b.n) > 0.000001)
	case "<":
		return boolean(a.n < b.n-0.000001)
	case ">":
		return boolean(a.n > b.n+0.000001)
	case "<=":
		return boolean(a.n <= b.n+0.000001)
	case ">=":
		return boolean(a.n >= b.n-0.000001)
	case "and":
		return boolean(!isZeroVal(a) && !isZeroVal(b))
	case "or":
		return boolean(!isZeroVal(a) || !isZeroVal(b))
	}
	return val{}
}

const zabbixFloatEpsilon = 0.000001

func isZeroVal(v val) bool {
	if v.integer {
		return v.u == 0
	}
	return math.Abs(v.n) <= zabbixFloatEpsilon
}
func boolean(b bool) val {
	if b {
		return num(1)
	}
	return num(0)
}
