package engine

import (
	"strings"
	"unicode/utf8"
)

const maxStringFunctionBytes = 1 << 20

func runeOffset(s string, count uint64) (int, bool) {
	for i := range s {
		if count == 0 {
			return i, true
		}
		count--
	}
	return len(s), count == 0
}

func boundedRuneText(before, inserted, after string) val {
	size := len(before) + len(inserted) + len(after)
	if size > maxStringFunctionBytes {
		return val{}
	}
	if utf8.ValidString(before) && utf8.ValidString(after) {
		return textValue(before + inserted + after)
	}
	// Preserve the per-byte replacement behavior of converting through []rune.
	for _, text := range [...]string{before, after} {
		for i, r := range text {
			if r == utf8.RuneError {
				if _, width := utf8.DecodeRuneInString(text[i:]); width == 1 {
					size += 2
				}
			}
		}
	}
	if size > maxStringFunctionBytes {
		return val{}
	}
	var out strings.Builder
	out.Grow(size)
	for _, r := range before {
		out.WriteRune(r)
	}
	out.WriteString(inserted)
	for _, r := range after {
		out.WriteRune(r)
	}
	return textValue(out.String())
}
