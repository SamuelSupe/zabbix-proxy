package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type eventNamePart struct {
	text       string
	format     string
	expression *expr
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

func (e *Engine) eventName(ctx context.Context, s *config.Snapshot, h *config.Host, tp *triggerPlan, in *store.Input, r *store.Result, values map[string]string) (string, error) {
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
		zone, _ := time.LoadLocation(h.Timezone)
		if zone == nil {
			zone = time.UTC
		}
		titleValues["{TIME}"] = clock.In(zone).Format("15:04:05")
		titleValues["{TIMESTAMP}"] = strconv.FormatInt(clock.Unix(), 10)
	}
	var result strings.Builder
	for _, part := range tp.eventName {
		if part.expression == nil {
			text, err := config.ExpandEventMacrosIn(part.text, titleValues, h.SemanticsVersion, h.Timezone)
			if err != nil {
				return "", err
			}
			result.WriteString(text)
			continue
		}
		v := part.expression.eval(func(fn string, args []string) val { return e.function(ctx, s, h, in, r, fn, args) })
		value := "*UNKNOWN*"
		if v.known && !v.vector {
			value = valueString(v)
		}
		if part.format != "" {
			var err error
			value, err = config.ExpandEventMacrosIn(part.format, map[string]string{"{ITEM.VALUE}": value}, h.SemanticsVersion, h.Timezone)
			if err != nil {
				return "", err
			}
		}
		result.WriteString(value)
	}
	name := result.String()
	if len([]rune(name)) > 2048 {
		name = string([]rune(name)[:2048])
	}
	return name, nil
}
