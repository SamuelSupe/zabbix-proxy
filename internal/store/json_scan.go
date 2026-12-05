package store

import (
	"encoding/base64"
)

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// scanSimpleJSONString parses a JSON string literal at b[i] == '"' and returns
// its unquoted bytes, the index after the closing quote, and ok=false if the
// string contains escape sequences or is malformed.
func scanSimpleJSONString(b []byte, i int) ([]byte, int, bool) {
	if i >= len(b) || b[i] != '"' {
		return nil, 0, false
	}
	start := i + 1
	for j := start; j < len(b); j++ {
		c := b[j]
		if c == '"' {
			return b[start:j], j + 1, true
		}
		if c == '\\' || c < 0x20 {
			return nil, 0, false
		}
	}
	return nil, 0, false
}

func skipJSONString(b []byte, i int) (int, bool) {
	if i >= len(b) || b[i] != '"' {
		return 0, false
	}
	i++
	for i < len(b) {
		c := b[i]
		if c == '"' {
			return i + 1, true
		}
		if c == '\\' {
			i++
			if i >= len(b) {
				return 0, false
			}
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= len(b) {
					return 0, false
				}
				for k := 1; k <= 4; k++ {
					h := b[i+k]
					if !((h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F')) {
						return 0, false
					}
				}
				i += 5
			default:
				return 0, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false
		}
		i++
	}
	return 0, false
}

func skipJSONNumber(b []byte, i int) (int, bool) {
	if i < len(b) && b[i] == '-' {
		i++
	}
	if i >= len(b) {
		return 0, false
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < len(b) && b[i] == '.' {
		i++
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, true
}

func skipJSONValue(b []byte, i int) (int, bool) {
	return skipJSONValueDepth(b, i, 0)
}

func skipJSONValueDepth(b []byte, i, depth int) (int, bool) {
	if depth > 64 {
		return 0, false
	}
	i = skipJSONSpace(b, i)
	if i >= len(b) {
		return 0, false
	}
	switch b[i] {
	case '"':
		return skipJSONString(b, i)
	case '{':
		i = skipJSONSpace(b, i+1)
		if i >= len(b) {
			return 0, false
		}
		if b[i] == '}' {
			return i + 1, true
		}
		for {
			var ok bool
			i, ok = skipJSONString(b, i)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(b, i)
			if i >= len(b) || b[i] != ':' {
				return 0, false
			}
			i, ok = skipJSONValueDepth(b, i+1, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(b, i)
			if i >= len(b) {
				return 0, false
			}
			if b[i] == '}' {
				return i + 1, true
			}
			if b[i] != ',' {
				return 0, false
			}
			i = skipJSONSpace(b, i+1)
		}
	case '[':
		i = skipJSONSpace(b, i+1)
		if i >= len(b) {
			return 0, false
		}
		if b[i] == ']' {
			return i + 1, true
		}
		for {
			var ok bool
			i, ok = skipJSONValueDepth(b, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(b, i)
			if i >= len(b) {
				return 0, false
			}
			if b[i] == ']' {
				return i + 1, true
			}
			if b[i] != ',' {
				return 0, false
			}
			i = skipJSONSpace(b, i+1)
		}
	case 't':
		if i+4 <= len(b) && string(b[i:i+4]) == "true" {
			return i + 4, true
		}
		return 0, false
	case 'f':
		if i+5 <= len(b) && string(b[i:i+5]) == "false" {
			return i + 5, true
		}
		return 0, false
	case 'n':
		if i+4 <= len(b) && string(b[i:i+4]) == "null" {
			return i + 4, true
		}
		return 0, false
	default:
		return skipJSONNumber(b, i)
	}
}

func scanJSONInt64(b []byte, i int) (int64, int, bool) {
	if i >= len(b) {
		return 0, 0, false
	}
	neg := false
	if b[i] == '-' {
		neg = true
		i++
		if i >= len(b) {
			return 0, 0, false
		}
	}
	if b[i] < '0' || b[i] > '9' {
		return 0, 0, false
	}
	var u uint64
	start := i
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		d := uint64(b[i] - '0')
		if u > (1<<63)/10 {
			return 0, 0, false
		}
		u = u*10 + d
		i++
	}
	if i == start || (b[start] == '0' && i-start > 1) || (i < len(b) && (b[i] == '.' || b[i] == 'e' || b[i] == 'E')) {
		return 0, 0, false
	}
	if neg {
		if u > 1<<63 {
			return 0, 0, false
		}
		return -int64(u), i, true
	}
	if u >= 1<<63 {
		return 0, 0, false
	}
	return int64(u), i, true
}

// extractJSONArrayElement returns the raw JSON slice for top-level key[index]
// without decoding sibling fields or other array elements. Returns ok=false on
// any escaped key, missing/out-of-bounds index, or unexpected syntax so callers
// can safely fall back to encoding/json.
func extractJSONArrayElement(data []byte, key string, index int) ([]byte, bool) {
	if index < 0 {
		return nil, false
	}
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return nil, false
	}
	i = skipJSONSpace(data, i+1)
	if i >= len(data) || data[i] == '}' {
		return nil, false
	}
	for {
		k, next, ok := scanSimpleJSONString(data, i)
		if !ok {
			return nil, false
		}
		i = skipJSONSpace(data, next)
		if i >= len(data) || data[i] != ':' {
			return nil, false
		}
		i = skipJSONSpace(data, i+1)
		if string(k) == key {
			if i >= len(data) || data[i] != '[' {
				return nil, false
			}
			i = skipJSONSpace(data, i+1)
			if i >= len(data) || data[i] == ']' {
				return nil, false
			}
			for cur := 0; ; cur++ {
				start := i
				end, ok := skipJSONValue(data, i)
				if !ok {
					return nil, false
				}
				if cur == index {
					return data[start:end], true
				}
				i = skipJSONSpace(data, end)
				if i >= len(data) || data[i] != ',' {
					return nil, false
				}
				i = skipJSONSpace(data, i+1)
			}
		}
		i, ok = skipJSONValue(data, i)
		if !ok {
			return nil, false
		}
		i = skipJSONSpace(data, i)
		if i >= len(data) || data[i] != ',' {
			return nil, false
		}
		i = skipJSONSpace(data, i+1)
	}
}

func internSampleType(b []byte) string {
	switch string(b) {
	case "float":
		return "float"
	case "uint":
		return "uint"
	case "text":
		return "text"
	case "str":
		return "str"
	case "log":
		return "log"
	default:
		return string(b)
	}
}

// decodeSampleFast decodes an unescaped non-log Sample JSON object into dst.
// Returns false on escapes, log metadata, or unfamiliar syntax so the caller
// falls back to json.Unmarshal. All returned strings are copied off raw.
func decodeSampleFast(raw []byte, dst *Sample) bool {
	i := skipJSONSpace(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return false
	}
	i = skipJSONSpace(raw, i+1)
	var out Sample
	if i < len(raw) && raw[i] == '}' {
		i = skipJSONSpace(raw, i+1)
		if i != len(raw) {
			return false
		}
		*dst = out
		return true
	}
	for {
		k, next, ok := scanSimpleJSONString(raw, i)
		if !ok {
			return false
		}
		i = skipJSONSpace(raw, next)
		if i >= len(raw) || raw[i] != ':' {
			return false
		}
		i = skipJSONSpace(raw, i+1)
		switch string(k) {
		case "ItemID":
			out.ItemID, i, ok = scanJSONInt64(raw, i)
			if !ok {
				return false
			}
		case "Clock":
			out.Clock, i, ok = scanJSONInt64(raw, i)
			if !ok {
				return false
			}
		case "NS":
			out.NS, i, ok = scanJSONInt64(raw, i)
			if !ok {
				return false
			}
		case "Value":
			v, next, ok := scanSimpleJSONString(raw, i)
			if !ok {
				return false
			}
			out.Value = string(v)
			i = next
		case "Type":
			v, next, ok := scanSimpleJSONString(raw, i)
			if !ok {
				return false
			}
			out.Type = internSampleType(v)
			i = next
		default:
			return false
		}
		i = skipJSONSpace(raw, i)
		if i >= len(raw) {
			return false
		}
		if raw[i] == '}' {
			i = skipJSONSpace(raw, i+1)
			if i != len(raw) {
				return false
			}
			*dst = out
			return true
		}
		if raw[i] != ',' {
			return false
		}
		i = skipJSONSpace(raw, i+1)
	}
}

// parseOutputElementFast extracts ID and raw base64 Payload bytes from one
// queuedOutput JSON object. payloadNull is true when Payload is absent or null.
func parseOutputElementFast(raw []byte) (id int64, payloadB64 []byte, payloadNull bool, ok bool) {
	i := skipJSONSpace(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return 0, nil, false, false
	}
	i = skipJSONSpace(raw, i+1)
	payloadNull = true
	hasID := false
	if i < len(raw) && raw[i] == '}' {
		return 0, nil, true, false
	}
	for {
		k, next, sok := scanSimpleJSONString(raw, i)
		if !sok {
			return 0, nil, false, false
		}
		i = skipJSONSpace(raw, next)
		if i >= len(raw) || raw[i] != ':' {
			return 0, nil, false, false
		}
		i = skipJSONSpace(raw, i+1)
		switch string(k) {
		case "ID":
			id, i, sok = scanJSONInt64(raw, i)
			if !sok {
				return 0, nil, false, false
			}
			hasID = true
		case "Payload":
			if i+4 <= len(raw) && string(raw[i:i+4]) == "null" {
				payloadB64 = nil
				payloadNull = true
				i += 4
			} else {
				v, next, sok := scanSimpleJSONString(raw, i)
				if !sok {
					return 0, nil, false, false
				}
				payloadB64 = v
				payloadNull = false
				i = next
			}
		case "Ref", "PayloadBytes", "TriggerHost", "TriggerID", "Stream", "Category":
			i, sok = skipJSONValue(raw, i)
			if !sok {
				return 0, nil, false, false
			}
		default:
			// Fall back to encoding/json on unknown or case-folded keys.
			return 0, nil, false, false
		}
		i = skipJSONSpace(raw, i)
		if i >= len(raw) {
			return 0, nil, false, false
		}
		if raw[i] == '}' {
			i = skipJSONSpace(raw, i+1)
			return id, payloadB64, payloadNull, hasID && i == len(raw)
		}
		if raw[i] != ',' {
			return 0, nil, false, false
		}
		i = skipJSONSpace(raw, i+1)
	}
}

func base64ExactLen(src []byte) (int, bool) {
	n := len(src)
	if n == 0 {
		return 0, true
	}
	if n%4 != 0 {
		return 0, false
	}
	decoded := (n / 4) * 3
	if src[n-1] == '=' {
		decoded--
		if src[n-2] == '=' {
			decoded--
		}
	}
	return decoded, true
}

func appendBase64Decoded(dst, src []byte) ([]byte, bool) {
	if len(src) == 0 {
		return dst, true
	}
	want, ok := base64ExactLen(src)
	if !ok {
		return dst, false
	}
	oldLen := len(dst)
	if cap(dst)-oldLen < want {
		next := make([]byte, oldLen, max(oldLen+want, cap(dst)*2))
		copy(next, dst)
		dst = next
	}
	dst = dst[:oldLen+want]
	n, err := base64.StdEncoding.Decode(dst[oldLen:], src)
	if err != nil || n != want {
		return dst[:oldLen], false
	}
	return dst, true
}
