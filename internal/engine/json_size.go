package engine

import (
	"encoding/binary"
	"encoding/json"
	"strconv"
	"unicode/utf8"
	"unsafe"
)

var jsonInvalidUTF8Size = func() int {
	raw, _ := json.Marshal("\xff")
	return len(raw) - 2
}()

// jsonCharSize maps ASCII bytes to their Go encoding/json byte length (1, 2, or 6)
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

// hasByte returns non-zero if any byte in w equals b.
func hasByte(w uint64, b byte) uint64 {
	v := w ^ (uint64(b) * 0x0101010101010101)
	return (v - 0x0101010101010101) & ^v & 0x8080808080808080
}

// allPlainJSONASCII returns true if every byte in w is in [0x20, 0x7f] and not ", \, <, >, &.
func allPlainJSONASCII(w uint64) bool {
	// Reject any byte >= 0x80 or < 0x20:
	// (w & 0x80...) detects high bit; ((w - 0x20...) & ^w & 0x80...) detects < 0x20.
	if (w&0x8080808080808080) != 0 || ((w-0x2020202020202020)&^w&0x8080808080808080) != 0 {
		return false
	}
	return (hasByte(w, '"') | hasByte(w, '\\') | hasByte(w, '<') | hasByte(w, '>') | hasByte(w, '&')) == 0
}

func jsonStringSize(x string, limit int) int {
	n := 2
	if len(x) > limit-n {
		return limit + 1
	}
	i := 0
	for i+8 <= len(x) && n <= limit {
		w := binary.LittleEndian.Uint64(unsafe.Slice(unsafe.StringData(x[i:]), 8))
		if allPlainJSONASCII(w) {
			n += 8
			i += 8
			continue
		}
		break
	}
	for i < len(x) && n <= limit {
		if i+8 <= len(x) && jsonCharSize[x[i]] == 1 {
			w := binary.LittleEndian.Uint64(unsafe.Slice(unsafe.StringData(x[i:]), 8))
			if allPlainJSONASCII(w) {
				n += 8
				i += 8
				continue
			}
		}
		s := jsonCharSize[x[i]]
		if s != 0 {
			n += int(s)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(x[i:])
		if r == '\u2028' || r == '\u2029' {
			n += 6
		} else if r == utf8.RuneError && size == 1 {
			n += jsonInvalidUTF8Size
		} else {
			n += size
		}
		i += size
	}
	return n
}

// jsonSizeBounds computes exact [minSize, maxSize] bounds on len(json.Marshal(v))
// in O(number of nodes) time without scanning string contents.
// Returns (minSz, maxSz, ok); ok=false if v contains an unsupported type.
func jsonSizeBounds(v any, limit int) (int, int, bool) {
	if limit < 0 {
		return 0, 0, true
	}
	switch x := v.(type) {
	case string:
		lo := len(x) + 2
		hi := lo
		if len(x) > (limit-2)/6 {
			hi = limit + 1
		} else {
			hi = 6*len(x) + 2
		}
		return lo, hi, true
	case []any:
		lo, hi := 2, 2
		for i, item := range x {
			if i != 0 {
				lo++
				hi++
			}
			ilo, ihi, ok := jsonSizeBounds(item, limit-lo)
			if !ok {
				return limit + 1, limit + 1, false
			}
			lo += ilo
			if hi <= limit {
				if ihi > limit-hi {
					hi = limit + 1
				} else {
					hi += ihi
				}
			}
			if lo > limit {
				return lo, limit + 1, true
			}
		}
		return lo, hi, true
	case map[string]any:
		lo, hi := 2, 2
		first := true
		for k, item := range x {
			if !first {
				lo++
				hi++
			}
			first = false
			klo := len(k) + 3 // quotes + colon
			khi := limit + 1
			if len(k) <= (limit-3)/6 {
				khi = 6*len(k) + 3
			}
			lo += klo
			if hi <= limit {
				if khi > limit-hi {
					hi = limit + 1
				} else {
					hi += khi
				}
			}
			if lo > limit {
				return lo, limit + 1, true
			}
			ilo, ihi, ok := jsonSizeBounds(item, limit-lo)
			if !ok {
				return limit + 1, limit + 1, false
			}
			lo += ilo
			if hi <= limit {
				if ihi > limit-hi {
					hi = limit + 1
				} else {
					hi += ihi
				}
			}
			if lo > limit {
				return lo, limit + 1, true
			}
		}
		return lo, hi, true
	case json.Number:
		n := len(x)
		return n, n, true
	case nil:
		return 4, 4, true
	case bool:
		if x {
			return 4, 4, true
		}
		return 5, 5, true
	case int:
		var digits [20]byte
		n := len(strconv.AppendInt(digits[:0], int64(x), 10))
		return n, n, true
	default:
		return limit + 1, limit + 1, false
	}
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
