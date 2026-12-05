package engine

import (
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"zabbix-proxy/internal/config"
)

type eventNamePart struct {
	text       string
	format     string
	expression *expr
}

// Function macro slots point to the immutable argument slices of the trigger
// expression. A gated call may first be needed while formatting the event.
func memoizeExpressionCalls(evaluate func(string, []string) val) func(string, []string) val {
	results := make(map[*string]val)
	return func(fn string, args []string) val {
		if len(args) == 0 {
			return evaluate(fn, args)
		}
		key := &args[0]
		if v, ok := results[key]; ok {
			return v
		}
		v := evaluate(fn, args)
		results[key] = v
		return v
	}
}

func expressionFunctions(tree *expr) []*expr {
	var refs []*expr
	var walk func(*expr)
	walk = func(x *expr) {
		if x == nil {
			return
		}
		if len(x.args) > 0 && strings.HasPrefix(x.args[0], "/") {
			refs = append(refs, x)
		}
		walk(x.left)
		walk(x.right)
		for _, child := range x.values {
			walk(child)
		}
	}
	walk(tree)
	return refs
}

func expressionReferences(tree *expr) []string {
	var refs []string
	for _, call := range expressionFunctions(tree) {
		refs = append(refs, call.args[0])
	}
	return refs
}

func compileEventName(text string, h *config.Host, s *config.Snapshot, tp *triggerPlan, lookup planReferences) ([]eventNamePart, error) {
	var parts []eventNamePart
	for {
		start := strings.Index(text, "{?")
		if start < 0 {
			parts = append(parts, eventNamePart{text: text})
			break
		}
		wrapped := start > 0 && text[start-1] == '{'
		textStart := start
		if wrapped {
			textStart--
		}
		parts = append(parts, eventNamePart{text: text[:textStart]})
		end := start + 2
		quoted := false
		depth := 0
		for ; end < len(text); end++ {
			if text[end] == '\\' && quoted && end+1 < len(text) {
				end++
				continue
			}
			if text[end] == '"' {
				quoted = !quoted
				continue
			}
			if quoted {
				continue
			}
			if text[end] == '{' {
				depth++
			}
			if text[end] == '}' {
				if depth == 0 {
					break
				}
				depth--
			}
		}
		if end == len(text) {
			return nil, fmt.Errorf("unclosed event expression macro")
		}
		value := text[start+2 : end]
		for i, reference := range tp.eventRefs {
			name, key, ok := strings.Cut(strings.TrimPrefix(reference, "/"), "/")
			if !ok {
				continue
			}
			if name == "" {
				name = h.Name
			}
			for macro, replacement := range map[string]string{"HOST.HOST": name, "ITEM.KEY": key} {
				value = strings.ReplaceAll(value, fmt.Sprintf("{%s%d}", macro, i+1), replacement)
				if i == 0 {
					value = strings.ReplaceAll(value, "{"+macro+"}", replacement)
				}
			}
		}
		if strings.Contains(value, "{FUNCTION.") {
			return nil, fmt.Errorf("function references inside expression macros are unavailable in the qualified Zabbix versions")
		}
		tree, err := parseExpression(value)
		if err != nil {
			return nil, fmt.Errorf("event name: %w", err)
		}
		if _, _, err = lookup.expressionRefs(tree, h.Name, s, false, true); err != nil {
			return nil, fmt.Errorf("event name: %w", err)
		}
		format := ""
		consumed := end + 1
		if wrapped {
			suffix := text[end+1:]
			open := strings.IndexByte(suffix, '(')
			if open < 1 || suffix[0] != '.' {
				return nil, fmt.Errorf("invalid expression macro function")
			}
			quoted := false
			close := open + 1
			for ; close < len(suffix); close++ {
				if suffix[close] == '\\' && quoted && close+1 < len(suffix) {
					close++
					continue
				}
				if suffix[close] == '"' {
					quoted = !quoted
				}
				if suffix[close] == ')' && !quoted {
					break
				}
			}
			if close+1 >= len(suffix) || suffix[close+1] != '}' {
				return nil, fmt.Errorf("unclosed expression macro function")
			}
			format = "{{ITEM.VALUE}" + suffix[:close+2]
			consumed += close + 2
			if _, err := config.ExpandEventMacros(format, map[string]string{"{ITEM.VALUE}": "1"}, h.SemanticsVersion); err != nil {
				return nil, err
			}
		}
		parts = append(parts, eventNamePart{expression: tree, format: format})
		text = text[consumed:]
	}
	return parts, nil
}

func (e *Engine) eventName(h *config.Host, tp *triggerPlan, values map[string]string, call func(string, []string) val, readErr *error) (string, error) {
	titleValues := make(map[string]string, len(values))
	for key, value := range values {
		if key != "{TRIGGER.ID}" && !strings.HasPrefix(key, "{FUNCTION.RECOVERY.VALUE") && !strings.HasPrefix(key, "{INVENTORY.") {
			titleValues[key] = value
		}
	}
	{
		clock := time.Now()
		if e.eventClock != nil {
			clock = e.eventClock()
		}
		zone, _ := config.LoadLocation(h.Timezone)
		if zone == nil {
			zone = time.UTC
		}
		titleValues["{TIME}"] = clock.In(zone).Format("15:04:05")
		titleValues["{TIMESTAMP}"] = strconv.FormatInt(clock.Unix(), 10)
	}
	var result strings.Builder
	remaining := 2048
	for _, part := range tp.eventName {
		if remaining == 0 {
			break
		}
		if part.expression == nil {
			text := expandEventField(part.text, titleValues, h, remaining)
			result.WriteString(text)
			remaining -= utf8.RuneCountInString(text)
			continue
		}
		v := part.expression.evalWithRegex(call, h.RegularExpressions)
		if *readErr != nil {
			return "", *readErr
		}
		value := "*UNKNOWN*"
		if v.known && !v.vector {
			value = valueString(v)
		}
		if part.format != "" {
			value = expandEventField(part.format, map[string]string{"{ITEM.VALUE}": value}, h, remaining)
		}
		value = runePrefix(value, remaining)
		remaining -= utf8.RuneCountInString(value)
		result.WriteString(value)
	}
	return result.String(), nil
}

func runePrefix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// Preserve full inputs to macro functions (a regsub can match the end of a
// sample). Plain substitutions only need the prefix that fits the event field.
func expandEventField(template string, values map[string]string, h *config.Host, limit int) string {
	if !strings.Contains(template, "{") {
		return runePrefix(template, limit)
	}
	var bounded map[string]string
	for token, value := range values {
		if len(value) <= limit || strings.Contains(template, "{"+token+".") {
			continue
		}
		short := runePrefix(value, limit)
		if len(short) == len(value) {
			continue
		}
		if bounded == nil {
			bounded = maps.Clone(values)
		}
		bounded[token] = short
	}
	if bounded != nil {
		values = bounded
	}
	result, err := config.ExpandEventMacrosIn(template, values, h.SemanticsVersion, h.Timezone)
	if err != nil {
		slog.Debug("event macro expansion failed", "host", h.Name, "profile", h.SemanticsVersion)
		if strings.HasPrefix(err.Error(), "macro expansion exceeds") {
			return runePrefix("*UNKNOWN*", limit)
		}
		return runePrefix(template, limit)
	}
	return runePrefix(result, limit)
}
