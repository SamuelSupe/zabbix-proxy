package engine

import (
	"regexp"
	"strings"
)

var discoveryMacro = regexp.MustCompile(`\{#([A-Za-z0-9_.]+)\}`)

// splitMetricKey keeps commas inside quoted or nested parameters intact.
func splitMetricKey(key string) (string, []string) {
	base, args, found := strings.Cut(key, "[")
	if !found || !strings.HasSuffix(args, "]") {
		return key, nil
	}
	args = args[:len(args)-1]
	var result []string
	start, depth := 0, 0
	quoted, escaped := false, false
	for i, r := range args {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && quoted {
			escaped = true
			continue
		}
		if r == '"' {
			quoted = !quoted
			continue
		}
		if !quoted {
			switch r {
			case '[':
				depth++
			case ']':
				if depth > 0 {
					depth--
				}
			case ',':
				if depth == 0 {
					result = append(result, args[start:i])
					start = i + 1
				}
			}
		}
	}
	result = append(result, args[start:])
	for i := range result {
		result[i] = strings.TrimSpace(result[i])
		if len(result[i]) >= 2 && result[i][0] == '"' && result[i][len(result[i])-1] == '"' {
			result[i] = strings.ReplaceAll(strings.ReplaceAll(result[i][1:len(result[i])-1], `\"`, `"`), `\\`, `\`)
		}
	}
	return base, result
}

func mapMetricKey(key, prototype string) (string, string, map[string]string) {
	base, params := splitMetricKey(strings.ReplaceAll(key, " ", "."))
	measurement, _, _ := strings.Cut(base, ".")
	if measurement == "" {
		measurement = "zabbix_item"
	}
	field := base
	if field == "" {
		field = "value"
	}
	tags := map[string]string{}
	prototypeBase, prototypes := splitMetricKey(prototype)
	if prototypeBase != base {
		prototypes = nil
	}
	for i, param := range params {
		if i < len(prototypes) && captureDiscoveryParameter(prototypes[i], param, tags) {
			continue
		}
		if param != "" {
			field += "." + param
		}
	}
	return measurement, field, tags
}

func captureDiscoveryParameter(pattern, value string, tags map[string]string) bool {
	matches := discoveryMacro.FindAllStringSubmatchIndex(pattern, -1)
	if len(matches) == 0 {
		return false
	}
	var expression strings.Builder
	expression.WriteString("^")
	last := 0
	for _, m := range matches {
		expression.WriteString(regexp.QuoteMeta(pattern[last:m[0]]))
		expression.WriteString("(.*?)")
		last = m[1]
	}
	expression.WriteString(regexp.QuoteMeta(pattern[last:]))
	expression.WriteString("$")
	parsed := regexp.MustCompile(expression.String()).FindStringSubmatch(value)
	if parsed == nil {
		return false
	}
	for i, m := range matches {
		name := strings.ToLower(strings.ReplaceAll(pattern[m[2]:m[3]], ".", "_"))
		if name != "host" && name != "item_key" {
			tags[name] = parsed[i+1]
		}
	}
	return true
}
