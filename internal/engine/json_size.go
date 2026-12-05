package engine

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// jsonCharSize maps ASCII bytes to their JSON-encoded byte length (1, 2, or 6)
// and non-ASCII bytes (>= 0x80) to 0 to trigger UTF-8 decoding.
var jsonCharSize = func() [256]uint8 {
	var t [256]uint8
	for c := range 128 {
		switch {
		case c == '"' || c == '\\' || c == '\b' || c == '\f' || c == '\n' || c == '\r' || c == '\t':
			t[c] = 2
		case c < 0x20 || c == '<' || c == '>' || c == '&':
			t[c] = 6
		default:
			t[c] = 1
		}
	}
	return t
}()

func jsonStringSize(x string, limit int) int {
	n := 2
	if len(x) > limit-n {
		return limit + 1
	}
	// Fast path when even worst-case 6x expansion fits within limit.
	if len(x) <= (limit-n)/6 {
		for i := 0; i < len(x); {
			s := jsonCharSize[x[i]]
			if s != 0 {
				n += int(s)
				i++
				continue
			}
			r, size := utf8.DecodeRuneInString(x[i:])
			if r == '\u2028' || r == '\u2029' || r == utf8.RuneError && size == 1 {
				n += 6
			} else {
				n += size
			}
			i += size
		}
		return n
	}
	for i := 0; i < len(x) && n <= limit; {
		s := jsonCharSize[x[i]]
		if s != 0 {
			n += int(s)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(x[i:])
		if r == '\u2028' || r == '\u2029' || r == utf8.RuneError && size == 1 {
			n += 6
		} else {
			n += size
		}
		i += size
	}
	return n
}

// Count the encoded bytes before Marshal allocates its buffer. A path result
// can contain repeated references to the same subtree.
func jsonSize(v any, limit int) int {
	if limit < 0 {
		return 0
	}
	n := 0
	switch x := v.(type) {
	case string:
		return jsonStringSize(x, limit)
	case []any:
		n = 2
		for i, item := range x {
			if i != 0 {
				n++
			}
			n += jsonSize(item, limit-n)
			if n > limit {
				break
			}
		}
	case map[string]any:
		n = 2
		for k, item := range x {
			if n > 2 {
				n++
			}
			n += jsonStringSize(k, limit-n) + 1
			n += jsonSize(item, limit-n)
			if n > limit {
				break
			}
		}
	case json.Number:
		n = len(x)
	case nil:
		n = 4
	case bool:
		if x {
			n = 4
		} else {
			n = 5
		}
	case int:
		n = len(strconv.Itoa(x))
	default:
		return limit + 1
	}
	return n
}
