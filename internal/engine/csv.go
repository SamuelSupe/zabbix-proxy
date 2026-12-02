package engine

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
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
	// encoding/csv allocates a field index for every delimiter before Read
	// returns. Reject very wide records before those allocations.
	if len(input) >= 10000 && strings.Count(input, separator) >= 10000 {
		quoted, columns := false, 1
		for _, c := range input {
			if c == '"' {
				quoted = !quoted
			}
			if quoted {
				continue
			}
			switch c {
			case reader.Comma:
				columns++
				if columns > 10000 {
					return "", fmt.Errorf("CSV column limit exceeded")
				}
			case '\n':
				columns = 1
			}
		}
	}
	reader.FieldsPerRecord = -1
	reader.ReuseRecord = true
	var header []string
	var out strings.Builder
	out.WriteByte('[')
	for count := 0; ; {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if len(row) > 10000 {
			return "", fmt.Errorf("CSV column limit exceeded")
		}
		if withHeader && header == nil {
			header = append([]string(nil), row...)
			seen := make(map[string]bool, len(row))
			for _, name := range row {
				if seen[name] {
					return "", fmt.Errorf("duplicate CSV column %q", name)
				}
				seen[name] = true
			}
			continue
		}
		count++
		if count > 100000 {
			return "", fmt.Errorf("CSV row limit exceeded")
		}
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
		if count > 1 {
			out.WriteByte(',')
		}
		// Account for repeated header keys before materializing the row.
		size := 2
		for key, v := range fields {
			if size > 2 {
				size++
			}
			size += jsonSize(key, maxPreprocessBytes-size) + 1
			size += jsonSize(v, maxPreprocessBytes-size)
			if size > maxPreprocessBytes-out.Len() {
				break
			}
		}
		if size > maxPreprocessBytes-out.Len() {
			return "", fmt.Errorf("CSV output exceeds 32 MiB")
		}
		body, err := json.Marshal(fields)
		if err != nil {
			return "", err
		}
		if len(body) >= maxPreprocessBytes-out.Len() {
			return "", fmt.Errorf("CSV output exceeds 32 MiB")
		}
		out.Write(body)
	}
	out.WriteByte(']')
	return out.String(), nil
}
