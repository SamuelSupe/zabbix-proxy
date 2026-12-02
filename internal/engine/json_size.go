package engine

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// Count the encoded bytes before Marshal allocates its buffer. A path result
// can contain repeated references to the same subtree.
func jsonSize(v any, limit int) int {
	if limit < 0 {
		return 0
	}
	n := 0
	switch x := v.(type) {
	case string:
		n = 2
		if len(x) > limit {
			return limit + 1
		}
		for i := 0; i < len(x) && n <= limit; {
			c := x[i]
			i++
			switch {
			case c == '"' || c == '\\' || c == '\b' || c == '\f' || c == '\n' || c == '\r' || c == '\t':
				n += 2
			case c < 0x20 || c == '<' || c == '>' || c == '&':
				n += 6
			case c < utf8.RuneSelf:
				n++
			default:
				r, size := utf8.DecodeRuneInString(x[i-1:])
				i += size - 1
				if r == '\u2028' || r == '\u2029' || r == utf8.RuneError && size == 1 {
					n += 6
				} else {
					n += size
				}
			}
		}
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
			n += jsonSize(k, limit-n) + 1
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
