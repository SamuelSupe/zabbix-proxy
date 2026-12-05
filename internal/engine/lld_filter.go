package engine

import (
	"fmt"
	"strings"

	"zabbix-proxy/internal/config"
)

type lldFilterUnknown struct{ macros []string }

func (e *lldFilterUnknown) Error() string {
	return "Cannot accurately apply filter: no value received for macro " + strings.Join(e.macros, ", ")
}

func prepareDiscoveryFilter(h *config.Host, f *config.DiscoveryFilter) ([]string, error) {
	if f == nil || len(f.Conditions) == 0 {
		return nil, nil
	}
	patterns := make([]string, len(f.Conditions))
	for i, c := range f.Conditions {
		pattern, e := config.ExpandFilterMacros(c.Value, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
		if e != nil {
			return nil, e
		}
		patterns[i] = pattern
	}
	return patterns, nil
}

func discoveryFilter(h *config.Host, f *config.DiscoveryFilter, row map[string]string) (bool, error) {
	return discoveryFilterPrepared(h, f, nil, row)
}

func discoveryFilterPrepared(h *config.Host, f *config.DiscoveryFilter, patterns []string, row map[string]string) (bool, error) {
	if f == nil || len(f.Conditions) == 0 {
		return true, nil
	}
	groups := make(map[string]config.FilterTruth, len(f.Conditions))
	answers := make(map[string]config.FilterTruth, len(f.Conditions))
	all, any := config.FilterTrue, config.FilterFalse
	var missing []string
	for i, c := range f.Conditions {
		value, present := row[c.Macro]
		var pattern string
		if i < len(patterns) {
			pattern = patterns[i]
		} else {
			var e error
			pattern, e = config.ExpandFilterMacros(c.Value, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
			if e != nil {
				return false, e
			}
		}
		matched := config.FilterFalse
		switch c.Operator {
		case "EXISTS", "12":
			if present {
				matched = config.FilterTrue
			}
		case "NOT_EXISTS", "13":
			if !present {
				matched = config.FilterTrue
			}
		case "", "MATCHES_REGEX", "8", "NOT_MATCHES_REGEX", "9":
			if present {
				g, e := config.MatchRegularExpression(h.RegularExpressions, pattern, value, false)
				if e != nil {
					return false, e
				}
				if g {
					matched = config.FilterTrue
				}
				if c.Operator == "NOT_MATCHES_REGEX" || c.Operator == "9" {
					matched = matched.Not()
				}
			} else {
				matched = config.FilterUnknown
				missing = append(missing, c.Macro)
			}
		default:
			return false, fmt.Errorf("unsupported LLD filter operator %s", c.Operator)
		}
		id := c.ID
		if id == "" {
			id = string(rune('A' + i))
		}
		if _, ok := answers[id]; ok {
			return false, fmt.Errorf("duplicate LLD formula ID %s", id)
		}
		answers[id] = matched
		groups[c.Macro] = groups[c.Macro].Or(matched)
		all = all.And(matched)
		any = any.Or(matched)
	}
	var result config.FilterTruth
	switch f.EvalType {
	case "", "AND_OR", "0":
		result = config.FilterTrue
		for _, v := range groups {
			result = result.And(v)
		}
	case "AND", "1":
		result = all
	case "OR", "2":
		result = any
	case "FORMULA", "CUSTOM_EXPRESSION", "3":
		var err error
		result, err = config.ConditionFormulaTruth(f.Formula, answers)
		if err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("unsupported LLD evaluation type %s", f.EvalType)
	}
	if result == config.FilterUnknown {
		return false, &lldFilterUnknown{macros: missing}
	}
	return result == config.FilterTrue, nil
}
