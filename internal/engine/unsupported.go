package engine

import (
	"fmt"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
)

func unsupportedValue(it config.Item, problem string) (value string, discard bool, remaining string, err error) {
	for _, step := range it.Preprocessing {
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
				return "", false, "", fmt.Errorf("unsupported-value pattern required")
			}
			groups, err = native.Regex(step.Params[1], problem)
			if err != nil {
				return "", false, "", err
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
				return "", false, "", err
			}
		}
		switch step.OnFail {
		case "value":
			return replacement, false, "", nil
		case "discard":
			return "", true, "", nil
		case "error":
			if replacement == "" {
				replacement = problem
			}
			return "", false, replacement, nil
		default:
			return "", false, problem, nil
		}
	}
	return "", false, problem, nil
}
