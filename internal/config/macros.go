package config

import (
	"fmt"
	"sort"
	"strings"

	"zabbix-proxy/internal/native"
)

const globalMacroPriority = 1 << 30

// Scan balanced macro tokens so quoted contexts and embedded LLD names are kept
// intact. Replacement values are never recursively expanded in map iteration order.
func Expand(value string, macros map[string]string, host string) (string, error) {
	return ExpandProfile(value, macros, host, "")
}
func ExpandProfile(value string, macros map[string]string, host, profile string, priorities ...map[string]int) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) {
		if token == "{HOST.HOST}" {
			return host, true, nil
		}
		if !strings.HasPrefix(token, "{$") {
			return "", false, nil
		}
		return resolveUserMacroContext(token, macros, true, priorities...)
	}, false, nil, profile)
}

// ExpandUserProfile leaves event-time built-ins for the event's item/host context.
func ExpandUserProfile(value string, macros map[string]string, profile string, priorities ...map[string]int) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) {
		if !strings.HasPrefix(token, "{$") {
			return "", false, nil
		}
		return resolveUserMacroContext(token, macros, true, priorities...)
	}, false, nil, profile)
}

// ExpandFilterMacros resolves user macro contexts literally: unlike item and
// trigger prototypes, discovery filters do not expand LLD macros in contexts.
func ExpandFilterMacros(value string, macros map[string]string, host, profile string, priorities ...map[string]int) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) {
		if token == "{HOST.HOST}" {
			return host, true, nil
		}
		if !strings.HasPrefix(token, "{$") {
			return "", false, nil
		}
		return resolveUserMacroContext(token, macros, false, priorities...)
	}, false, nil, profile)
}
func resolveUserMacroContext(token string, macros map[string]string, deferLLD bool, priorities ...map[string]int) (string, bool, error) {
	name, ctx, hasContext, err := macroParts(token)
	if err != nil {
		return "", false, err
	}
	if !hasContext {
		if v, ok := macros[token]; ok {
			return v, true, nil
		}
		return "", false, fmt.Errorf("unresolved macro %s", token)
	}
	if deferLLD && strings.Contains(ctx, "{#") {
		return token, false, nil
	}
	var levels map[string]int
	if len(priorities) != 0 {
		levels = priorities[0]
	}
	// Rank zero is the nearest scope. Its exact context wins over every regex.
	if !isRegexDefinition(token) && levels[token] == 0 {
		if v, ok := macros[token]; ok {
			return v, true, nil
		}
	}
	prefix := "{$" + name + ":"
	if ctx == "" {
		key := prefix + `""}`
		if v, ok := macros[key]; ok && levels[key] == 0 {
			return v, true, nil
		}
	}
	var keys []string
	for key := range macros {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if levels[a] != levels[b] {
			return levels[a] < levels[b]
		}
		if isRegexDefinition(a) != isRegexDefinition(b) {
			return !isRegexDefinition(a)
		}
		return a < b
	})
	var match string
	rank, matched := 0, false
	for _, key := range keys {
		if matched && rank != levels[key] {
			return match, true, nil
		}
		_, candidate, _, err := macroParts(key)
		if err != nil {
			return "", false, err
		}
		if isRegexDefinition(key) {
			pattern, err := unquoteContext(strings.TrimPrefix(candidate, "regex:"))
			if err != nil {
				return "", false, err
			}
			groups, err := native.Regex(pattern, ctx)
			if err != nil {
				return "", false, fmt.Errorf("macro %s: invalid context regex: %w", name, err)
			}
			if len(groups) != 0 {
				if matched && match != macros[key] {
					return "", false, fmt.Errorf("macro %s: ambiguous matching contexts", name)
				}
				match, rank, matched = macros[key], levels[key], true
			}
		} else if candidate == ctx {
			return macros[key], true, nil
		}
	}
	if matched {
		return match, true, nil
	}
	if replacement, ok := macros["{$"+name+"}"]; ok {
		return replacement, true, nil
	}
	return "", false, fmt.Errorf("unresolved macro %s", token)
}

func CanonicalMacroKey(key string) (string, error) {
	return canonicalMacroKey(key)
}

func canonicalMacroKey(key string) (string, error) {
	name, context, hasContext, err := macroParts(key)
	if err != nil || !hasContext {
		return key, err
	}
	operator := ""
	if isRegexDefinition(key) {
		operator = "regex:"
		context, err = unquoteContext(strings.TrimPrefix(context, operator))
		if err != nil {
			return "", err
		}
	}
	return macroContextKey(name, operator, context), nil
}

func macroContextKey(name, operator, context string) string {
	if !strings.Contains(context, `"`) && !strings.HasSuffix(context, `\`) {
		return "{$" + name + ":" + operator + `"` + context + `"}`
	}
	var out strings.Builder
	out.WriteString("{$" + name + ":" + operator + `"`)
	backslashes := 0
	for _, c := range context {
		if c == '"' {
			out.WriteString(strings.Repeat("\\", backslashes+1))
		}
		out.WriteRune(c)
		if c == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
	}
	out.WriteString(strings.Repeat("\\", backslashes))
	out.WriteString(`"}`)
	return out.String()
}

func normalizeMacros(input map[string]string) (map[string]string, error) {
	result := make(map[string]string, len(input))
	for key, value := range input {
		canonical, err := canonicalMacroKey(key)
		if err != nil {
			return nil, err
		}
		if prior, exists := result[canonical]; exists && prior != value {
			return nil, fmt.Errorf("conflicting values for equivalent macro %s", canonical)
		}
		result[canonical] = value
	}
	return result, nil
}

// A quoted expression argument has an extra escaping layer around macro
// contexts, e.g. count(...,"eq","{$STATUS:\"critical\"}").
func expandExpressionMacros(expr string, expand func(string) (string, error)) (string, error) {
	if !strings.Contains(expr, `:\"`) {
		return expand(expr)
	}
	var out strings.Builder
	start := 0
	for i := 0; i < len(expr); {
		if expr[i] == '{' && strings.HasPrefix(expr[i:], "{$") {
			if end := macroEnd(expr, i); end > i {
				i = end
				continue
			}
		}
		if expr[i] != '"' {
			i++
			continue
		}
		end := i + 1
		for end < len(expr) && expr[end] != '"' {
			if expr[end] == '\\' && end+1 < len(expr) {
				end++
			}
			end++
		}
		if end == len(expr) {
			return "", fmt.Errorf("unterminated quoted expression argument")
		}
		literal := expr[i : end+1]
		if strings.Contains(literal, "{$") && strings.Contains(literal, `:\"`) {
			prefix, err := expand(expr[start:i])
			if err != nil {
				return "", err
			}
			decoded := unquoteExpressionString(literal[1 : len(literal)-1])
			value, err := expand(decoded)
			if err != nil {
				return "", err
			}
			out.WriteString(prefix)
			out.WriteString(quoteExpressionString(value))
			start = i + len(literal)
		}
		i += len(literal)
	}
	tail, err := expand(expr[start:])
	return out.String() + tail, err
}

// unquoteExpressionString decodes a Zabbix quoted expression string body,
// where only \" and \\ are escape sequences and other \x sequences (such as
// regex \d or \.) remain literal backslashes.
func unquoteExpressionString(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
			out.WriteByte(s[i+1])
			i++
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func quoteExpressionString(s string) string {
	var out strings.Builder
	out.Grow(len(s) + 2)
	out.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\\' {
			out.WriteByte('\\')
		}
		out.WriteByte(s[i])
	}
	out.WriteByte('"')
	return out.String()
}

func macroEnd(s string, start int) int {
	depth := 0
	quoted := false
	for i := start; i < len(s); i++ {
		if quoted && s[i] == '\\' {
			end := i + 1
			for end < len(s) && s[end] == '\\' {
				end++
			}
			if end < len(s) && s[end] == '"' && (end-i)%2 != 0 {
				end++
			}
			i = end - 1
			continue
		}
		if s[i] == '"' {
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		if s[i] == '{' {
			depth++
		}
		if s[i] == '}' {
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}
func unquoteContext(s string) (string, error) {
	s = strings.TrimLeft(s, " \t\r\n")
	if !strings.HasPrefix(s, "\"") {
		return s, nil
	}
	var out strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] == '\\' {
			end := i + 1
			for end < len(s) && s[end] == '\\' {
				end++
			}
			count := end - i
			if end < len(s) && s[end] == '"' {
				out.WriteString(s[i : i+count/2])
				if count%2 != 0 {
					out.WriteByte('"')
					end++
				}
			} else {
				out.WriteString(s[i:end])
			}
			i = end - 1
			continue
		}
		if s[i] == '"' {
			if strings.TrimSpace(s[i+1:]) != "" {
				return "", fmt.Errorf("invalid macro context suffix")
			}
			return out.String(), nil
		}
		out.WriteByte(s[i])
	}
	return "", fmt.Errorf("unclosed macro context")
}
func macroParts(s string) (string, string, bool, error) {
	if !strings.HasPrefix(s, "{$") || !strings.HasSuffix(s, "}") {
		return "", "", false, fmt.Errorf("invalid user macro definition %s", s)
	}
	body := s[2 : len(s)-1]
	name, ctx, has := strings.Cut(body, ":")
	if name == "" {
		return "", "", false, fmt.Errorf("empty macro name")
	}
	ctx = strings.TrimLeft(ctx, " \t\r\n")
	if strings.HasPrefix(ctx, "regex:") {
		return name, ctx, has, nil
	}
	ctx, e := unquoteContext(ctx)
	return name, ctx, has, e
}

func ExpandItem(it *Item, macros map[string]string, host string, priorities ...map[string]int) error {
	if d := it.Discovery; d != nil {
		for _, p := range []*string{&d.Lifetime, &d.EnabledLifetime} {
			v, err := ExpandProfile(*p, macros, host, it.SemanticsVersion, priorities...)
			if err != nil {
				return err
			}
			*p = v
		}
	}
	for _, p := range []*string{&it.Key, &it.Name, &it.Master, &it.Delay, &it.Timeout, &it.History, &it.Trends, &it.Measurement, &it.Field, &it.Source, &it.Service, &it.LogTimeFormat, &it.SNMPOID, &it.SNMPInterface, &it.AgentInterface, &it.ICMPInterface, &it.Units} {
		v, e := ExpandProfile(*p, macros, host, it.SemanticsVersion, priorities...)
		if e != nil {
			return e
		}
		*p = v
	}
	// Calculated formulas may expand parameters/constants, never item references.
	formula, e := expandFormula(it.Formula, macros, host, it.SemanticsVersion, priorities...)
	if e != nil {
		return e
	}
	it.Formula = formula
	for i := range it.Preprocessing {
		it.Preprocessing[i].Type = canonicalStep(it.Preprocessing[i].Type)
		for j, p := range it.Preprocessing[i].Params {
			v, e := ExpandProfile(p, macros, host, it.SemanticsVersion, priorities...)
			if e != nil {
				return e
			}
			it.Preprocessing[i].Params[j] = v
		}
		v, e := ExpandProfile(it.Preprocessing[i].ErrorValue, macros, host, it.SemanticsVersion, priorities...)
		if e != nil {
			return e
		}
		it.Preprocessing[i].ErrorValue = v
	}
	var err error
	it.Tags, err = it.Tags.Expand(func(value string) (string, error) {
		return ExpandProfile(value, macros, host, it.SemanticsVersion, priorities...)
	})
	if err != nil {
		return err
	}
	return nil
}
func expandFormula(s string, m map[string]string, host, profile string, priorities ...map[string]int) (string, error) {
	var out strings.Builder
	start := 0
	quoted := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && quoted && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '"' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		if s[i] == '{' {
			end := macroEnd(s, i)
			if end < 0 {
				break
			}
			i = end - 1
			continue
		}
		if s[i] != '(' {
			continue
		}
		j := i + 1
		for j < len(s) && strings.ContainsRune(" \t\r\n", rune(s[j])) {
			j++
		}
		if j >= len(s) || s[j] != '/' {
			continue
		}
		v, e := ExpandProfile(s[start:j], m, host, profile, priorities...)
		if e != nil {
			return "", e
		}
		if len(v) > maxMacroExpansionBytes-out.Len() {
			return "", errMacroLimit
		}
		out.WriteString(v)
		depth := 0
		quoted := false
		k := j
		for ; k < len(s); k++ {
			c := s[k]
			if c == '\\' && quoted && k+1 < len(s) {
				k++
				continue
			}
			if c == '"' {
				quoted = !quoted
			}
			if quoted {
				continue
			}
			if c == '{' {
				if end := macroEnd(s, k); end > k {
					k = end - 1
					continue
				}
			}
			if c == '[' {
				depth++
			}
			if c == ']' && depth > 0 {
				depth--
			}
			if depth == 0 && (c == ',' || c == ')') {
				break
			}
		}
		if quoted {
			return "", fmt.Errorf("unclosed quoted item reference")
		}
		if k-j > maxMacroExpansionBytes-out.Len() {
			return "", errMacroLimit
		}
		out.WriteString(s[j:k])
		start = k
		i = k - 1
	}
	v, e := ExpandProfile(s[start:], m, host, profile, priorities...)
	if e != nil {
		return "", e
	}
	if len(v) > maxMacroExpansionBytes-out.Len() {
		return "", errMacroLimit
	}
	out.WriteString(v)
	return out.String(), nil
}

func isRegexDefinition(s string) bool {
	if !strings.HasPrefix(s, "{$") || !strings.HasSuffix(s, "}") {
		return false
	}
	_, context, ok := strings.Cut(s[2:len(s)-1], ":")
	return ok && strings.HasPrefix(strings.TrimLeft(context, " \t\r\n"), "regex:")
}

// ExpandEventMacros resolves event-time values after history has been updated.
func ExpandEventMacros(value string, values map[string]string, profiles ...string) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) { v, ok := values[token]; return v, ok, nil }, false, nil, profiles...)
}

// ExpandEventMacrosIn applies event-time formatting in the configured server zone.
func ExpandEventMacrosIn(value string, values map[string]string, profile, zone string) (string, error) {
	if zone == "" {
		zone = "UTC"
	}
	format := func(token, name, text string, args []string) (string, error) {
		if name != "fmttime" || len(args) < 1 || len(args) > 2 {
			return applyMacroFunction(name, text, args)
		}
		stamp := token
		if token == "{TIME}" {
			stamp = "{TIMESTAMP}"
		} else if strings.Contains(token, ".TIME") && !strings.Contains(token, ".TIMESTAMP") {
			stamp = strings.Replace(token, ".TIME", ".TIMESTAMP", 1)
		} else if strings.Contains(token, ".DATE") {
			stamp = strings.Replace(token, ".DATE", ".TIMESTAMP", 1)
		}
		if original, ok := values[stamp]; ok {
			text = original
		}
		return formatMacroTimeIn(text, args, zone)
	}
	return expandMacroTextFormatted(value, func(token string) (string, bool, error) {
		if profile == "6.0" || profile == "7.0" {
			if token == "{TIMESTAMP}" || strings.HasPrefix(token, "{ITEM.VALUE.") || strings.HasPrefix(token, "{ITEM.LASTVALUE.") {
				return "", false, nil
			}
			if strings.HasPrefix(token, "{ITEM.LOG.TIMESTAMP") {
				return "*UNKNOWN*", true, nil
			}
		}
		v, ok := values[token]
		return v, ok, nil
	}, false, nil, format, profile)
}
