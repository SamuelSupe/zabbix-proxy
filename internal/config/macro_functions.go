package config

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
	"zabbix-proxy/internal/native"
)

// resolve may leave an LLD macro unresolved during the host compilation phase.
// Functions consume replacement text once, never recursively expand its content.
func expandMacroText(s string, resolve func(string) (string, bool, error), lld bool, transform func(string) string, profiles ...string) (string, error) {
	return expandMacroTextFormatted(s, resolve, lld, transform, nil, profiles...)
}
func expandMacroTextFormatted(s string, resolve func(string) (string, bool, error), lld bool, transform func(string) string, format func(string, string, string, []string) (string, error), profiles ...string) (string, error) {
	var out strings.Builder
	for len(s) > 0 {
		start := strings.IndexByte(s, '{')
		if start < 0 {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:start])
		s = s[start:]
		function := strings.HasPrefix(s, "{{INVENTORY.") || strings.HasPrefix(s, "{{$") || strings.HasPrefix(s, "{{#") || strings.HasPrefix(s, "{{HOST.") || strings.HasPrefix(s, "{{ITEM.") || strings.HasPrefix(s, "{{EVENT.") || strings.HasPrefix(s, "{{TRIGGER.") || strings.HasPrefix(s, "{{FUNCTION.") || strings.HasPrefix(s, "{{TIME}") || strings.HasPrefix(s, "{{TIMESTAMP}")
		raw := strings.HasPrefix(s, "{INVENTORY.") || strings.HasPrefix(s, "{$") || strings.HasPrefix(s, "{HOST.") || strings.HasPrefix(s, "{ITEM.") || strings.HasPrefix(s, "{EVENT.") || strings.HasPrefix(s, "{TRIGGER.") || strings.HasPrefix(s, "{FUNCTION.") || strings.HasPrefix(s, "{TIME}") || strings.HasPrefix(s, "{TIMESTAMP}") || lld && strings.HasPrefix(s, "{#")
		if !function && !raw {
			out.WriteByte(s[0])
			s = s[1:]
			continue
		}
		innerStart := 0
		if function {
			innerStart = 1
		}
		inner := macroEnd(s, innerStart)
		if inner < 0 {
			return "", fmt.Errorf("unclosed macro")
		}
		token := s[innerStart:inner]
		if lld && strings.HasPrefix(token, "{$") && strings.Contains(token, "{#") {
			name, ctx, has, err := macroParts(token)
			if err != nil || !has {
				return "", fmt.Errorf("invalid LLD user macro context")
			}
			ctx, err = expandMacroText(ctx, resolve, true, nil, profiles...)
			if err != nil {
				return "", err
			}
			token = "{$" + name + ":\"" + strings.ReplaceAll(ctx, "\"", "\\\"") + "\"}"
		}
		value, found, err := resolve(token)
		if err != nil {
			return "", err
		}
		consumed := inner
		if function {
			if inner >= len(s) || s[inner] != '.' {
				return "", fmt.Errorf("invalid macro function")
			}
			open := strings.IndexByte(s[inner+1:], '(')
			if open < 0 {
				return "", fmt.Errorf("invalid macro function")
			}
			open += inner + 1
			name := s[inner+1 : open]
			if len(profiles) > 0 && profiles[0] == "6.0" {
				if name != "regsub" && name != "iregsub" && name != "fmtnum" && name != "fmttime" || strings.HasPrefix(token, "{$") {
					return "", fmt.Errorf("macro function %s is unavailable for this macro in 6.0 semantics", name)
				}
			}
			end := open + 1
			quoted := false
			for ; end < len(s); end++ {
				if s[end] == '\\' && quoted && end+1 < len(s) {
					end++
					continue
				}
				if s[end] == '"' {
					quoted = !quoted
				}
				if s[end] == ')' && !quoted {
					break
				}
			}
			if end+1 >= len(s) || s[end+1] != '}' {
				return "", fmt.Errorf("invalid or chained macro function")
			}
			consumed = end + 2
			args, err := macroArguments(s[open+1 : end])
			if err != nil {
				return "", err
			}
			if found {
				if format != nil {
					value, err = format(token, name, value, args)
				} else {
					value, err = applyMacroFunction(name, value, args)
				}
				if err != nil {
					if strings.HasPrefix(token, "{#") {
						found = false
					} else {
						value = "*UNKNOWN*"
					}
				}
			}
		}
		if found {
			if transform != nil {
				value = transform(value)
			}
			out.WriteString(value)
		} else {
			out.WriteString(s[:innerStart] + token + s[inner:consumed])
		}
		if out.Len() > 4<<20 {
			return "", fmt.Errorf("macro expansion exceeds 4 MiB")
		}
		s = s[consumed:]
	}
	return out.String(), nil
}

func macroArguments(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	var args []string
	for {
		s = strings.TrimLeft(s, " ")
		var value strings.Builder
		i := 0
		if strings.HasPrefix(s, "\"") {
			i = 1
			for ; i < len(s); i++ {
				if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
					i++
					value.WriteByte(s[i])
					continue
				}
				if s[i] == '"' {
					break
				}
				value.WriteByte(s[i])
			}
			if i == len(s) {
				return nil, fmt.Errorf("unclosed macro function argument")
			}
			i++
			for i < len(s) && s[i] == ' ' {
				i++
			}
			if i < len(s) && s[i] != ',' {
				return nil, fmt.Errorf("invalid macro function argument")
			}
		} else {
			for i < len(s) && s[i] != ',' {
				value.WriteByte(s[i])
				i++
			}
		}
		args = append(args, value.String())
		if len(args) > 64 {
			return nil, fmt.Errorf("too many macro parameters")
		}
		if i == len(s) {
			break
		}
		s = s[i+1:]
	}
	return args, nil
}

// RegexOutput expands Zabbix capture references once, preserving literal backslashes.
func RegexOutput(template string, groups []string) string {
	var out strings.Builder
	for i := 0; i < len(template); i++ {
		if template[i] == '\\' && i+1 < len(template) {
			c := template[i+1]
			if c >= '0' && c <= '9' {
				index := int(c - '0')
				if index < len(groups) {
					out.WriteString(groups[index])
				}
				i++
				continue
			}
			if c == '\\' {
				out.WriteByte(c)
				i++
				continue
			}
		}
		out.WriteByte(template[i])
	}
	return out.String()
}
func applyMacroFunction(name, value string, args []string) (string, error) {
	arity := map[string][2]int{"btoa": {0, 0}, "lowercase": {0, 0}, "uppercase": {0, 0}, "htmlencode": {0, 0}, "htmldecode": {0, 0}, "urlencode": {0, 0}, "urldecode": {0, 0}, "fmtnum": {1, 1}, "fmttime": {1, 2}, "regsub": {2, 2}, "iregsub": {2, 2}, "regrepl": {2, 64}, "tr": {2, 2}}
	bounds, ok := arity[name]
	if !ok || len(args) < bounds[0] || len(args) > bounds[1] {
		return "", fmt.Errorf("invalid macro function or parameter count")
	}
	switch name {
	case "btoa":
		return base64.StdEncoding.EncodeToString([]byte(value)), nil
	case "lowercase", "uppercase":
		bytes := []byte(value)
		for i, c := range bytes {
			if name == "lowercase" && c >= 'A' && c <= 'Z' {
				bytes[i] = c + 32
			}
			if name == "uppercase" && c >= 'a' && c <= 'z' {
				bytes[i] = c - 32
			}
		}
		return string(bytes), nil
	case "htmlencode":
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;").Replace(value), nil
	case "htmldecode":
		return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", "\"", "&#039;", "'", "&#39;", "'").Replace(value), nil
	case "urlencode":
		return strings.ReplaceAll(url.QueryEscape(value), "+", "%20"), nil
	case "urldecode":
		return url.PathUnescape(value)
	case "fmtnum":
		digits, err := strconv.Atoi(args[0])
		n, e := strconv.ParseFloat(value, 64)
		if err != nil || e != nil || digits < 0 || digits > 20 || math.IsInf(n, 0) || math.IsNaN(n) {
			return "", fmt.Errorf("invalid formatted number")
		}
		out := strconv.FormatFloat(n, 'f', digits, 64)
		if digits > 0 {
			out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
		}
		return out, nil
	case "regsub", "iregsub":
		pattern := args[0]
		if name == "iregsub" {
			pattern = "(?i)" + pattern
		}
		groups, err := native.Regex(pattern, value)
		if err != nil {
			return "", err
		}
		if len(groups) == 0 {
			return "", nil
		}
		return RegexOutput(args[1], groups), nil
	case "regrepl":
		if len(args)%2 != 0 {
			return "", fmt.Errorf("regrepl requires pattern/replacement pairs")
		}
		for i := 0; i < len(args); i += 2 {
			var out strings.Builder
			offset, copied := 0, 0
			for offset <= len(value) {
				groups, begin, end, err := native.RegexAt(args[i], value, offset)
				if err != nil {
					return "", err
				}
				if groups == nil {
					break
				}
				out.WriteString(value[copied:begin])
				out.WriteString(RegexOutput(args[i+1], groups))
				copied = end
				offset = end
				if begin == end {
					if end == len(value) {
						break
					}
					_, width := utf8.DecodeRuneInString(value[end:])
					offset += width
				}
				if out.Len() > 4<<20 {
					return "", fmt.Errorf("replacement exceeds 4 MiB")
				}
			}
			out.WriteString(value[copied:])
			value = out.String()
		}
		return value, nil
	case "tr":
		from, err := transliterationSet(args[0])
		if err != nil {
			return "", err
		}
		to, err := transliterationSet(args[1])
		if err != nil || len(to) == 0 {
			return "", fmt.Errorf("invalid transliteration replacement")
		}
		text := []rune(value)
		for i, c := range text {
			for j, source := range from {
				if c == source {
					index := j
					if index >= len(to) {
						index = len(to) - 1
					}
					text[i] = to[index]
					break
				}
			}
		}
		return string(text), nil
	case "fmttime":
		return formatMacroTime(value, args)
	}
	return "", fmt.Errorf("unsupported macro function")
}
func transliterationSet(s string) ([]rune, error) {
	var chars []rune
	for i := 0; i < len(s); {
		c, n := utf8.DecodeRuneInString(s[i:])
		i += n
		if c == '\\' && i < len(s) {
			c, n = utf8.DecodeRuneInString(s[i:])
			i += n
			if mapped, ok := map[rune]rune{'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v'}[c]; ok {
				c = mapped
			}
		}
		chars = append(chars, c)
	}
	var out []rune
	for i := 0; i < len(chars); i++ {
		if i+2 < len(chars) && chars[i+1] == '-' {
			if chars[i] > chars[i+2] || chars[i+2]-chars[i] > 4096 {
				return nil, fmt.Errorf("invalid transliteration range")
			}
			for c := chars[i]; c <= chars[i+2]; c++ {
				out = append(out, c)
			}
			i += 2
		} else {
			out = append(out, chars[i])
		}
	}
	return out, nil
}
