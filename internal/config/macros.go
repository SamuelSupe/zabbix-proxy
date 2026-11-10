package config

import (
	"fmt"
	"sort"
	"strings"

	"zabbix-proxy/internal/native"
)

// Scan balanced macro tokens so quoted contexts and embedded LLD names are kept
// intact. Replacement values are never recursively expanded in map iteration order.
func Expand(value string, macros map[string]string, host string) (string, error) {
	return ExpandProfile(value, macros, host, "")
}
func ExpandProfile(value string, macros map[string]string, host, profile string) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) {
		if token == "{HOST.HOST}" {
			return host, true, nil
		}
		if !strings.HasPrefix(token, "{$") {
			return "", false, nil
		}
		return resolveUserMacro(token, macros)
	}, false, nil, profile)
}

// ExpandUserProfile leaves event-time built-ins for the event's item/host context.
func ExpandUserProfile(value string, macros map[string]string, profile string) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) {
		if !strings.HasPrefix(token, "{$") {
			return "", false, nil
		}
		return resolveUserMacro(token, macros)
	}, false, nil, profile)
}

// ExpandFilterMacros resolves user macro contexts literally: unlike item and
// trigger prototypes, discovery filters do not expand LLD macros in contexts.
func ExpandFilterMacros(value string, macros map[string]string, host, profile string) (string, error) {
	return expandMacroText(value, func(token string) (string, bool, error) {
		if token == "{HOST.HOST}" {
			return host, true, nil
		}
		if !strings.HasPrefix(token, "{$") {
			return "", false, nil
		}
		return resolveUserMacroContext(token, macros, false)
	}, false, nil, profile)
}
func resolveUserMacro(token string, macros map[string]string) (string, bool, error) {
	return resolveUserMacroContext(token, macros, true)
}
func resolveUserMacroContext(token string, macros map[string]string, deferLLD bool) (string, bool, error) {
	name, ctx, hasContext, err := macroParts(token)
	if err != nil {
		return "", false, err
	}
	if deferLLD && strings.Contains(ctx, "{#") {
		return token, false, nil
	}
	replacement, ok := macros[token]
	if isRegexDefinition(token) {
		ok = false
	}
	if !ok && hasContext {
		var keys []string
		for key := range macros {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		// Exact contexts, including equivalently quoted ones, precede regex contexts.
		for _, key := range keys {
			n, c, h, e := macroParts(key)
			if e != nil {
				return "", false, e
			}
			if n == name && h && c == ctx && !isRegexDefinition(key) {
				replacement = macros[key]
				ok = true
				break
			}
		}
		if !ok {
			for _, key := range keys {
				n, c, h, e := macroParts(key)
				if e != nil {
					return "", false, e
				}
				if n != name || !h || !strings.HasPrefix(c, "regex:") {
					continue
				}
				pattern, e := unquoteContext(strings.TrimPrefix(c, "regex:"))
				if e != nil {
					return "", false, e
				}
				groups, e := native.Regex(pattern, ctx)
				if e != nil {
					return "", false, fmt.Errorf("macro %s: invalid context regex: %w", name, e)
				}
				if len(groups) > 0 {
					if ok && replacement != macros[key] {
						return "", false, fmt.Errorf("macro %s: ambiguous matching contexts", name)
					}
					replacement = macros[key]
					ok = true
				}
			}
		}
	}
	if !ok {
		replacement, ok = macros["{$"+name+"}"]
	}
	if !ok {
		return "", false, fmt.Errorf("unresolved macro %s", token)
	}
	return replacement, true, nil
}

func macroEnd(s string, start int) int {
	depth := 0
	quoted := false
	for i := start; i < len(s); i++ {
		if quoted && s[i] == '\\' && i+1 < len(s) && s[i+1] == '"' {
			i++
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
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '"' {
			out.WriteByte('"')
			i++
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
	if strings.HasPrefix(ctx, "regex:") {
		return name, ctx, has, nil
	}
	ctx, e := unquoteContext(ctx)
	return name, ctx, has, e
}

func ExpandItem(it *Item, macros map[string]string, host string) error {
	if d := it.Discovery; d != nil {
		for _, p := range []*string{&d.Lifetime, &d.EnabledLifetime} {
			v, err := ExpandProfile(*p, macros, host, it.SemanticsVersion)
			if err != nil {
				return err
			}
			*p = v
		}
	}
	for _, p := range []*string{&it.Key, &it.Name, &it.Master, &it.Delay, &it.Timeout, &it.History, &it.Trends, &it.Measurement, &it.Field, &it.Source, &it.Service, &it.LogTimeFormat, &it.SNMPOID, &it.SNMPInterface, &it.AgentInterface, &it.Units} {
		v, e := ExpandProfile(*p, macros, host, it.SemanticsVersion)
		if e != nil {
			return e
		}
		*p = v
	}
	// Calculated formulas may expand parameters/constants, never item references.
	formula, e := expandFormula(it.Formula, macros, host, it.SemanticsVersion)
	if e != nil {
		return e
	}
	it.Formula = formula
	for i := range it.Preprocessing {
		for j, p := range it.Preprocessing[i].Params {
			v, e := ExpandProfile(p, macros, host, it.SemanticsVersion)
			if e != nil {
				return e
			}
			it.Preprocessing[i].Params[j] = v
		}
		v, e := ExpandProfile(it.Preprocessing[i].ErrorValue, macros, host, it.SemanticsVersion)
		if e != nil {
			return e
		}
		it.Preprocessing[i].ErrorValue = v
	}
	var err error
	it.Tags, err = it.Tags.Expand(func(value string) (string, error) { return ExpandProfile(value, macros, host, it.SemanticsVersion) })
	if err != nil {
		return err
	}
	return nil
}
func expandFormula(s string, m map[string]string, host string, profiles ...string) (string, error) {
	profile := ""
	if len(profiles) > 0 {
		profile = profiles[0]
	}
	var out strings.Builder
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '(' {
			continue
		}
		j := i + 1
		for j < len(s) && s[j] == ' ' {
			j++
		}
		if j >= len(s) || s[j] != '/' {
			continue
		}
		v, e := ExpandProfile(s[start:j], m, host, profile)
		if e != nil {
			return "", e
		}
		out.WriteString(v)
		depth := 0
		quoted := false
		k := j
		for ; k < len(s); k++ {
			c := s[k]
			if c == '\\' && quoted {
				k++
				continue
			}
			if c == '"' {
				quoted = !quoted
			}
			if quoted {
				continue
			}
			if c == '[' {
				depth++
			}
			if c == ']' {
				depth--
			}
			if depth == 0 && (c == ',' || c == ')') {
				break
			}
		}
		out.WriteString(s[j:k])
		start = k
		i = k - 1
	}
	v, e := ExpandProfile(s[start:], m, host, profile)
	if e != nil {
		return "", e
	}
	out.WriteString(v)
	return out.String(), nil
}

func isRegexDefinition(s string) bool {
	if !strings.HasPrefix(s, "{$") {
		return false
	}
	_, context, ok := strings.Cut(s[2:len(s)-1], ":")
	return ok && strings.HasPrefix(context, "regex:")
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
