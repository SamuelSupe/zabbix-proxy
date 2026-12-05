package engine

import (
	"regexp"
	"strings"
	"sync"
)

type compiledDiscoveryPattern struct {
	re    *regexp.Regexp
	names []string
}

var discoveryPatternCache struct {
	mu      sync.RWMutex
	entries map[string]*compiledDiscoveryPattern
}

// splitMetricKey keeps commas inside quoted or nested parameters intact.
func splitMetricKey(key string) (string, []string) {
	base, args, found := strings.Cut(key, "[")
	if !found || !strings.HasSuffix(args, "]") {
		return key, nil
	}
	args = args[:len(args)-1]
	var result []string
	start, depth, skipUntil := 0, 0, 0
	quoted, escaped := false, false
	for i, r := range args {
		if i < skipUntil {
			continue
		}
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
			case '{':
				if depth == 0 && strings.HasPrefix(args[i:], "{{#") {
					if end, _, ok := scanDiscoveryMacroToken(args, i); ok {
						skipUntil = end
					}
				}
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
	base, params := splitMetricKey(key)
	cleanBase := strings.ReplaceAll(base, " ", ".")
	measurement, _, _ := strings.Cut(cleanBase, ".")
	if measurement == "" {
		measurement = "zabbix_item"
	}
	field := cleanBase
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
			field += "." + strings.ReplaceAll(param, " ", ".")
		}
	}
	return measurement, field, tags
}

func isLLDMacroChar(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.'
}

func scanDiscoveryMacroToken(pattern string, start int) (end int, name string, ok bool) {
	if strings.HasPrefix(pattern[start:], "{{#") {
		i := start + 3
		nameStart := i
		for i < len(pattern) && isLLDMacroChar(pattern[i]) {
			i++
		}
		if i == nameStart || i >= len(pattern) || pattern[i] != '}' {
			return 0, "", false
		}
		rawName := pattern[nameStart:i]
		i++ // past inner '}'
		if i >= len(pattern) || pattern[i] != '.' {
			return 0, "", false
		}
		depth, quoted, escaped := 0, false, false
		for i < len(pattern) {
			c := pattern[i]
			if escaped {
				escaped = false
				i++
				continue
			}
			if quoted {
				if c == '\\' {
					escaped = true
				} else if c == '"' {
					quoted = false
				}
				i++
				continue
			}
			switch c {
			case '"':
				quoted = true
			case '(':
				depth++
			case ')':
				if depth > 0 {
					depth--
				}
			case '}':
				if depth == 0 {
					return i + 1, rawName, true
				}
			}
			i++
		}
		return 0, "", false
	}
	if strings.HasPrefix(pattern[start:], "{#") {
		i := start + 2
		nameStart := i
		for i < len(pattern) && isLLDMacroChar(pattern[i]) {
			i++
		}
		if i == nameStart || i >= len(pattern) || pattern[i] != '}' {
			return 0, "", false
		}
		return i + 1, pattern[nameStart:i], true
	}
	return 0, "", false
}

func compileDiscoveryPattern(pattern string) *compiledDiscoveryPattern {
	if !strings.Contains(pattern, "{#") {
		return nil
	}
	discoveryPatternCache.mu.RLock()
	cached, found := discoveryPatternCache.entries[pattern]
	discoveryPatternCache.mu.RUnlock()
	if found {
		return cached
	}
	var expression strings.Builder
	expression.WriteString("(?s)^")
	var names []string
	last := 0
	for i := 0; i < len(pattern); {
		if end, rawName, ok := scanDiscoveryMacroToken(pattern, i); ok {
			expression.WriteString(regexp.QuoteMeta(pattern[last:i]))
			expression.WriteString("(.*?)")
			names = append(names, strings.ToLower(strings.ReplaceAll(rawName, ".", "_")))
			last = end
			i = end
			continue
		}
		i++
	}
	var compiled *compiledDiscoveryPattern
	if len(names) > 0 {
		expression.WriteString(regexp.QuoteMeta(pattern[last:]))
		expression.WriteString("$")
		compiled = &compiledDiscoveryPattern{
			re:    regexp.MustCompile(expression.String()),
			names: names,
		}
	}
	if len(pattern) <= 1024 {
		discoveryPatternCache.mu.Lock()
		if discoveryPatternCache.entries == nil {
			discoveryPatternCache.entries = make(map[string]*compiledDiscoveryPattern, 64)
		}
		if len(discoveryPatternCache.entries) >= 4096 {
			clear(discoveryPatternCache.entries)
		}
		discoveryPatternCache.entries[pattern] = compiled
		discoveryPatternCache.mu.Unlock()
	}
	return compiled
}

func captureDiscoveryParameter(pattern, value string, tags map[string]string) bool {
	compiled := compileDiscoveryPattern(pattern)
	if compiled == nil {
		return false
	}
	parsed := compiled.re.FindStringSubmatch(value)
	if parsed == nil {
		return false
	}
	for i, name := range compiled.names {
		if name != "host" && name != "item_key" {
			tags[name] = parsed[i+1]
		}
	}
	return true
}
