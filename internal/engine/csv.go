package engine

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

func csvToJSON(input, separator, quote string, withHeader bool) (string, error) {
	if separator == "" {
		first, rest, _ := strings.Cut(input, "\n")
		if sep, ok := strings.CutPrefix(strings.TrimSuffix(first, "\r"), "Sep="); ok && utf8.RuneCountInString(sep) == 1 {
			separator, input = sep, rest
		} else {
			separator = ","
		}
	}
	if quote == "" {
		quote = "\""
	}
	if utf8.RuneCountInString(separator) != 1 || utf8.RuneCountInString(quote) != 1 || separator == quote || strings.ContainsAny(quote, "\n\r\x00") {
		return "", fmt.Errorf("invalid CSV separator or quote")
	}
	// encoding/csv handles multiline fields and doubled quotes. Swapping the
	// two symbols preserves literal double quotes when a custom quote is used.
	var swap *strings.Replacer
	if quote != "\"" {
		swap = strings.NewReplacer(quote, "\"", "\"", quote)
		input = swap.Replace(input)
		separator = swap.Replace(separator)
	}
	reader := csv.NewReader(strings.NewReader(input))
	reader.Comma, _ = utf8.DecodeRuneInString(separator)
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		return "", err
	}
	var header []string
	if withHeader && len(rows) > 0 {
		header, rows = rows[0], rows[1:]
		seen := map[string]bool{}
		for _, name := range header {
			if seen[name] {
				return "", fmt.Errorf("duplicate CSV column %q", name)
			}
			seen[name] = true
		}
	}
	out := make([]map[string]string, 0, len(rows))
	for _, row := range rows {
		if withHeader && len(row) > len(header) {
			return "", fmt.Errorf("CSV row has more fields than the header")
		}
		fields := make(map[string]string, len(row))
		for i, v := range row {
			key := strconv.Itoa(i + 1)
			if withHeader {
				key = header[i]
			}
			if swap != nil {
				key, v = swap.Replace(key), swap.Replace(v)
			}
			fields[key] = v
		}
		out = append(out, fields)
	}
	b, err := json.Marshal(out)
	return string(b), err
}
