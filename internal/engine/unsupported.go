package engine

import (
	"fmt"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
)

func unsupportedValue(it config.Item, problem string) (value string, discard bool, remaining string, err error) {
	value, discard, remaining, _, err = unsupportedValueIndex(it, problem)
	return
}

func unsupportedValueIndex(it config.Item, problem string) (value string, discard bool, remaining string, matchedIdx int, err error) {
	for idx, step := range it.Preprocessing {
		if step.Type != "CHECK_NOT_SUPPORTED" {
			continue
		}
		scope := "-1"
		if len(step.Params) > 0 {
			scope = step.Params[0]
		}
		if it.SemanticsVersion == "6.0" {
			scope = "-1"
		}
		matched := scope == "-1"
		groups := []string{problem}
		if scope != "-1" {
			if len(step.Params) < 2 {
				return "", false, "", idx, fmt.Errorf("unsupported-value pattern required")
			}
			groups, err = native.Regex(step.Params[1], problem)
			if err != nil {
				return "", false, "", idx, err
			}
			matched = len(groups) > 0
			if scope == "1" {
				matched = !matched
			}
		}
		if !matched {
			continue
		}
		replacement := step.ErrorValue
		if it.SemanticsVersion != "6.0" {
			replacement, err = config.RegexOutputChecked(replacement, groups)
			if err != nil {
				return "", false, "", idx, err
			}
		}
		switch step.OnFail {
		case "value":
			return replacement, false, "", idx, nil
		case "discard":
			return "", true, "", idx, nil
		case "error":
			if replacement == "" {
				replacement = problem
			}
			return "", false, replacement, idx, nil
		default:
			return "", false, problem, idx, nil
		}
	}
	return "", false, problem, -1, nil
}
