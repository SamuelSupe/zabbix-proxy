package config

import (
	"fmt"
	"strings"
)

// FilterTruth preserves Unknown during the new-event phase of global correlation.
// Old-event predicates remain Unknown until an existing problem is selected.
type FilterTruth int8

const (
	FilterUnknown FilterTruth = -1
	FilterFalse   FilterTruth = 0
	FilterTrue    FilterTruth = 1
)

func (v FilterTruth) Not() FilterTruth {
	if v == FilterUnknown {
		return v
	}
	if v == FilterTrue {
		return FilterFalse
	}
	return FilterTrue
}
func (v FilterTruth) And(w FilterTruth) FilterTruth {
	if v == FilterFalse || w == FilterFalse {
		return FilterFalse
	}
	if v == FilterUnknown || w == FilterUnknown {
		return FilterUnknown
	}
	return FilterTrue
}
func (v FilterTruth) Or(w FilterTruth) FilterTruth {
	if v == FilterTrue || w == FilterTrue {
		return FilterTrue
	}
	if v == FilterUnknown || w == FilterUnknown {
		return FilterUnknown
	}
	return FilterFalse
}

// ConditionFormula evaluates native and/or/not filters and requires every
// declared condition to appear, including branches whose result is determined.
func ConditionFormula(formula string, values map[string]bool) (bool, error) {
	v, err := conditionFormula(formula, len(values), func(id string) (FilterTruth, bool) {
		v, ok := values[id]
		if v {
			return FilterTrue, ok
		}
		return FilterFalse, ok
	})
	return v == FilterTrue, err
}

func ConditionFormulaTruth(formula string, values map[string]FilterTruth) (FilterTruth, error) {
	return conditionFormula(formula, len(values), func(id string) (FilterTruth, bool) { v, ok := values[id]; return v, ok })
}

func conditionFormula(formula string, count int, lookup func(string) (FilterTruth, bool)) (FilterTruth, error) {
	if len(formula) > 65536 {
		return FilterFalse, fmt.Errorf("condition formula exceeds 64 KiB")
	}
	var tokens []string
	for i := 0; i < len(formula); {
		if strings.ContainsRune(" \t\r\n", rune(formula[i])) {
			i++
			continue
		}
		if formula[i] == '(' || formula[i] == ')' {
			tokens = append(tokens, formula[i:i+1])
			i++
			continue
		}
		start := i
		for i < len(formula) && (formula[i] >= 'A' && formula[i] <= 'Z' || formula[i] >= 'a' && formula[i] <= 'z') {
			i++
		}
		if start == i {
			return FilterFalse, fmt.Errorf("invalid condition formula token")
		}
		tokens = append(tokens, formula[start:i])
	}
	used := map[string]bool{}
	pos := 0
	var expression func(int) (FilterTruth, error)
	var term func(int) (FilterTruth, error)
	var atom func(int) (FilterTruth, error)
	atom = func(depth int) (FilterTruth, error) {
		if depth > 64 || pos >= len(tokens) {
			return FilterFalse, fmt.Errorf("invalid or excessively nested condition formula")
		}
		token := tokens[pos]
		pos++
		if token == "not" {
			v, e := atom(depth + 1)
			return v.Not(), e
		}
		if token == "(" {
			v, e := expression(depth + 1)
			if e != nil {
				return FilterFalse, e
			}
			if pos >= len(tokens) || tokens[pos] != ")" {
				return FilterFalse, fmt.Errorf("unclosed condition formula")
			}
			pos++
			return v, nil
		}
		v, ok := lookup(token)
		if !ok {
			return FilterFalse, fmt.Errorf("unknown condition %s", token)
		}
		used[token] = true
		return v, nil
	}
	term = func(depth int) (FilterTruth, error) {
		v, e := atom(depth)
		if e != nil {
			return FilterFalse, e
		}
		for pos < len(tokens) && tokens[pos] == "and" {
			pos++
			w, e := atom(depth)
			if e != nil {
				return FilterFalse, e
			}
			v = v.And(w)
		}
		return v, nil
	}
	expression = func(depth int) (FilterTruth, error) {
		v, e := term(depth)
		if e != nil {
			return FilterFalse, e
		}
		for pos < len(tokens) && tokens[pos] == "or" {
			pos++
			w, e := term(depth)
			if e != nil {
				return FilterFalse, e
			}
			v = v.Or(w)
		}
		return v, nil
	}
	v, e := expression(0)
	if e != nil {
		return FilterFalse, e
	}
	if pos != len(tokens) || len(used) != count {
		return FilterFalse, fmt.Errorf("condition formula must reference every condition and contain only and/or/not")
	}
	return v, nil
}
