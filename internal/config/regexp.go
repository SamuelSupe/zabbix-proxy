package config

import (
	"fmt"
	"strings"

	"zabbix-proxy/internal/native"
)

type RegularExpression struct {
	Expression    string `yaml:"expression" json:"expression"`
	Type          int    `yaml:"expression_type" json:"expression_type"`
	Delimiter     string `yaml:"exp_delimiter" json:"exp_delimiter,omitempty"`
	CaseSensitive *bool  `yaml:"case_sensitive" json:"case_sensitive,omitempty"`
}

func ValidateRegularExpressions(groups map[string][]RegularExpression) error {
	for name, expressions := range groups {
		if name == "" || len(expressions) == 0 {
			return fmt.Errorf("global regular expression %q is empty", name)
		}
		for _, e := range expressions {
			if e.Type < 0 || e.Type > 4 {
				return fmt.Errorf("global regular expression %s: invalid type %d", name, e.Type)
			}
			if e.Type == 1 && len([]rune(e.Delimiter)) != 1 {
				return fmt.Errorf("global regular expression %s: one delimiter is required", name)
			}
			if e.Type == 3 || e.Type == 4 {
				if _, err := native.Regex(e.Expression, ""); err != nil {
					return fmt.Errorf("global regular expression %s: %w", name, err)
				}
			}
		}
	}
	return nil
}

// Global expression groups combine their subexpressions with AND. A group's
// own case setting takes precedence over the calling function's case mode.
func MatchRegularExpression(groups map[string][]RegularExpression, pattern, value string, insensitive bool) (bool, error) {
	if !strings.HasPrefix(pattern, "@") {
		if insensitive {
			pattern = "(?i)" + pattern
		}
		matches, err := native.Regex(pattern, value)
		return len(matches) > 0, err
	}
	expressions, ok := groups[strings.TrimPrefix(pattern, "@")]
	if !ok || len(expressions) == 0 {
		return false, fmt.Errorf("unknown global regular expression %s", pattern)
	}
	for _, e := range expressions {
		text, expression := value, e.Expression
		if e.CaseSensitive != nil && !*e.CaseSensitive {
			text, expression = strings.ToLower(text), strings.ToLower(expression)
		}
		matched := false
		switch e.Type {
		case 0:
			matched = strings.Contains(text, expression)
		case 1:
			for _, part := range strings.Split(expression, e.Delimiter) {
				matched = matched || strings.Contains(text, part)
			}
		case 2:
			matched = !strings.Contains(text, expression)
		case 3, 4:
			p := e.Expression
			if e.CaseSensitive != nil && !*e.CaseSensitive {
				p = "(?i)" + p
			}
			matches, err := native.Regex(p, value)
			if err != nil {
				return false, err
			}
			matched = len(matches) > 0
			if e.Type == 4 {
				matched = !matched
			}
		default:
			return false, fmt.Errorf("invalid global regular expression type %d", e.Type)
		}
		if !matched {
			return false, nil
		}
	}
	return true, nil
}
