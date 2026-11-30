package engine

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func countMatching(samples []store.Sample, args []string, groups map[string][]config.RegularExpression) (int, error) {
	operator, pattern := "", ""
	if len(args) > 2 {
		operator = argumentString(args[2])
	}
	if len(args) > 3 {
		pattern = argumentString(args[3])
	}
	if operator == "" {
		if len(args) < 4 {
			return len(samples), nil
		}
		operator = "eq"
		if len(samples) > 0 && samples[0].Type != "uint" && samples[0].Type != "float" {
			operator = "like"
		}
	}
	count := 0
	for _, s := range samples {
		match := false
		switch operator {
		case "bitand":
			n, e := strconv.ParseUint(s.Value, 10, 64)
			if e != nil || s.Type != "uint" {
				return 0, fmt.Errorf("bitand requires unsigned integer values")
			}
			want, mask, split := strings.Cut(pattern, "/")
			if !split {
				mask = want
			}
			expected, e := strconv.ParseUint(want, 10, 64)
			if e != nil {
				return 0, e
			}
			bits, e := strconv.ParseUint(mask, 10, 64)
			if e != nil {
				return 0, e
			}
			match = n&bits == expected
		case "like":
			match = strings.Contains(s.Value, pattern)
		case "regexp", "iregexp":
			text := s.Value
			if s.Type == "float" {
				n, err := strconv.ParseFloat(text, 64)
				if err != nil {
					return 0, err
				}
				text = strconv.FormatFloat(n, 'f', 4, 64)
			}
			matched, e := config.MatchRegularExpression(groups, pattern, text, operator == "iregexp")
			if e != nil {
				return 0, e
			}
			match = matched
		case "eq", "ne", "gt", "ge", "lt", "le":
			compare := strings.Compare(s.Value, pattern)
			if s.Type == "float" || s.Type == "uint" {
				a, _, e := big.ParseFloat(s.Value, 10, 256, big.ToNearestEven)
				if e != nil {
					return 0, e
				}
				b, _, e := big.ParseFloat(pattern, 10, 256, big.ToNearestEven)
				if e != nil {
					return 0, e
				}
				compare = a.Cmp(b)
			}
			switch operator {
			case "eq":
				match = compare == 0
			case "ne":
				match = compare != 0
			case "gt":
				match = compare > 0
			case "ge":
				match = compare >= 0
			case "lt":
				match = compare < 0
			case "le":
				match = compare <= 0
			}
		default:
			return 0, fmt.Errorf("unsupported history match operator %s", operator)
		}
		if match {
			count++
		}
	}
	return count, nil
}
func argumentString(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if v, e := strconv.Unquote(s); e == nil {
			return v
		}
		return strings.NewReplacer("\\\\", "\\", "\\\"", "\"").Replace(s[1 : len(s)-1])
	}
	return s
}
