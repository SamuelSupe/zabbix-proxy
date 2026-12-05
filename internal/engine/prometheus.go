package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"zabbix-proxy/internal/native"
)

type prometheusRow struct {
	Name    string            `json:"name"`
	Value   string            `json:"value"`
	LineRaw string            `json:"line_raw"`
	Labels  map[string]string `json:"labels,omitempty"`
	Type    string            `json:"type,omitempty"`
	Help    string            `json:"help,omitempty"`
}
type prometheusMatch struct{ name, operator, value string }

var prometheusIdentifier = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*`)

func prometheusLabels(s string, query bool) ([]prometheusMatch, string, error) {
	var out []prometheusMatch
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "}") {
			return out, s[1:], nil
		}
		name := prometheusIdentifier.FindString(s)
		if name == "" {
			return nil, "", fmt.Errorf("invalid Prometheus label name")
		}
		s = strings.TrimLeft(s[len(name):], " \t")
		op := ""
		for _, candidate := range []string{"=~", "!~", "!=", "="} {
			if strings.HasPrefix(s, candidate) {
				op = candidate
				s = strings.TrimLeft(s[len(candidate):], " \t")
				break
			}
		}
		if op == "" || !query && op != "=" || !strings.HasPrefix(s, "\"") {
			return nil, "", fmt.Errorf("invalid Prometheus label matcher")
		}
		end := 1
		for end < len(s) {
			if s[end] == '\\' {
				end += 2
				continue
			}
			if s[end] == '"' {
				break
			}
			end++
		}
		if end >= len(s) {
			return nil, "", fmt.Errorf("unclosed Prometheus label")
		}
		value, err := strconv.Unquote(s[:end+1])
		if err != nil {
			return nil, "", err
		}
		out = append(out, prometheusMatch{name, op, value})
		if len(out) > 1000 {
			return nil, "", fmt.Errorf("too many labels")
		}
		s = strings.TrimLeft(s[end+1:], " \t")
		if strings.HasPrefix(s, ",") {
			s = s[1:]
			continue
		}
		if !strings.HasPrefix(s, "}") {
			return nil, "", fmt.Errorf("invalid Prometheus label separator")
		}
	}
}

// Keep slices of the original exposition. A second selector can skip both
// line splitting and metric-name parsing even when its matches are disjoint.
type prometheusLine struct {
	text, name string
	bytes      int
}

func nextPrometheusLine(value string) (prometheusLine, error) {
	raw, rest, _ := strings.Cut(value, "\n")
	if len(raw) >= maxPreprocessBytes {
		return prometheusLine{}, fmt.Errorf("Prometheus line limit exceeded")
	}
	line := prometheusLine{text: strings.TrimSpace(raw), bytes: len(value) - len(rest)}
	if line.text != "" && line.text[0] != '#' {
		line.name = prometheusIdentifier.FindString(line.text)
	}
	return line, nil
}

type cachedSeries struct {
	row    prometheusRow
	number float64
	err    error
}

func parseSeries(line, name string) cachedSeries {
	row := prometheusRow{Name: name, LineRaw: line}
	rest := strings.TrimLeft(line[len(name):], " \t")
	if strings.HasPrefix(rest, "{") {
		pairs, next, err := prometheusLabels(rest[1:], false)
		if err != nil {
			return cachedSeries{err: err}
		}
		row.Labels = make(map[string]string, len(pairs))
		for _, p := range pairs {
			if _, ok := row.Labels[p.name]; ok {
				return cachedSeries{err: fmt.Errorf("duplicate metric label")}
			}
			row.Labels[p.name] = p.value
		}
		rest = next
	}
	fields := strings.Fields(rest)
	if len(fields) < 1 || len(fields) > 2 {
		return cachedSeries{err: fmt.Errorf("invalid metric value or timestamp")}
	}
	number, err := strconv.ParseFloat(fields[0], 64)
	if err == nil && len(fields) == 2 {
		_, err = strconv.ParseInt(fields[1], 10, 64)
	}
	row.Value = fields[0]
	return cachedSeries{row, number, err}
}
func (m prometheusMatch) matches(value string) (bool, error) {
	yes := value == m.value
	if m.operator == "=~" || m.operator == "!~" {
		groups, err := native.Regex(m.value, value)
		if err != nil {
			return false, err
		}
		yes = groups != nil
	}
	if m.operator == "!=" || m.operator == "!~" {
		yes = !yes
	}
	return yes, nil
}

func parsePrometheusComment(line string) (kind, metric, value string, ok bool) {
	rest := strings.TrimLeft(line[1:], " \t")
	i := strings.IndexAny(rest, " \t")
	if i <= 0 {
		return "", "", "", false
	}
	kind = rest[:i]
	if kind != "TYPE" && kind != "HELP" {
		return "", "", "", false
	}
	rest = strings.TrimLeft(rest[i+1:], " \t")
	i = strings.IndexAny(rest, " \t")
	if i <= 0 {
		return "", "", "", false
	}
	metric = rest[:i]
	value = strings.TrimLeft(rest[i+1:], " \t")
	return kind, metric, value, true
}

func applyPrometheusComment(metadata map[string][2]string, line string) {
	kind, metric, val, ok := parsePrometheusComment(line)
	if !ok {
		return
	}
	m := metadata[metric]
	switch kind {
	case "TYPE":
		m[0] = val
	case "HELP":
		m[1] = strings.NewReplacer(`\n`, "\n", `\\`, `\`).Replace(val)
	}
	metadata[metric] = m
}

func prometheusPreprocess(value, pattern, operation, output string, toJSON bool, cache *parsedPayload) (string, error) {
	pattern = strings.TrimSpace(pattern)
	matchers := []prometheusMatch{}
	if name := prometheusIdentifier.FindString(pattern); name != "" {
		matchers = append(matchers, prometheusMatch{"__name__", "=", name})
		pattern = strings.TrimSpace(pattern[len(name):])
	}
	if strings.HasPrefix(pattern, "{") {
		labels, rest, err := prometheusLabels(pattern[1:], true)
		if err != nil {
			return "", err
		}
		matchers = append(matchers, labels...)
		pattern = strings.TrimSpace(rest)
	}
	comparison := ""
	var want float64
	if strings.HasPrefix(pattern, "==") {
		comparison = strings.TrimSpace(pattern[2:])
		var err error
		if want, err = strconv.ParseFloat(comparison, 64); err != nil {
			return "", err
		}
		pattern = ""
	}
	if pattern != "" {
		return "", fmt.Errorf("invalid Prometheus pattern")
	}
	if !toJSON {
		if operation == "function" {
			operation = output
			if operation != "sum" && operation != "min" && operation != "max" && operation != "avg" && operation != "count" {
				return "", fmt.Errorf("invalid Prometheus aggregation")
			}
		} else if operation != "" && operation != "value" && operation != "label" {
			return "", fmt.Errorf("invalid Prometheus result operation")
		}
		if operation == "" {
			operation = "value"
		}
	}
	var nameMatchers, labelMatchers []prometheusMatch
	exactName, exactConflict := "", false
	for _, m := range matchers {
		if m.name == "__name__" {
			nameMatchers = append(nameMatchers, m)
			if m.operator == "=" {
				if exactName == "" {
					exactName = m.value
				} else if exactName != m.value {
					exactConflict = true
				}
			}
		} else {
			labelMatchers = append(labelMatchers, m)
		}
	}
	var rows strings.Builder
	if toJSON {
		rows.WriteByte('[')
	}
	var first prometheusRow
	count := 0
	sum, minimum, maximum := 0.0, math.Inf(1), math.Inf(-1)

	processLine := func(idx int, line, name string, metadata map[string][2]string) error {
		var series cachedSeries
		var cached bool
		if cache != nil {
			series, cached = cache.series[idx]
		}
		if !cached {
			series = parseSeries(line, name)
			if cache != nil {
				if cache.series == nil {
					cache.series = make(map[int]cachedSeries)
				}
				cache.series[idx] = series
			}
		}
		if series.err != nil {
			return series.err
		}
		for _, m := range labelMatchers {
			ok, err := m.matches(series.row.Labels[m.name])
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
		if comparison != "" && !(series.number == want || math.Abs(series.number-want) <= 1e-6) {
			return nil
		}
		count++
		if !toJSON {
			switch operation {
			case "value", "label":
				if count > 1 {
					return fmt.Errorf("multiple Prometheus metrics matched")
				}
				first = series.row
			case "sum", "avg":
				if !finiteFloat(series.number) {
					return fmt.Errorf("Prometheus %s requires finite numbers", operation)
				}
				sum += series.number
			case "min":
				if !finiteFloat(series.number) {
					return fmt.Errorf("Prometheus min requires finite numbers")
				}
				minimum = math.Min(minimum, series.number)
			case "max":
				if !finiteFloat(series.number) {
					return fmt.Errorf("Prometheus max requires finite numbers")
				}
				maximum = math.Max(maximum, series.number)
			}
			return nil
		}
		meta, exists := metadata[name]
		if !exists {
			for _, suffix := range []string{"_bucket", "_sum", "_count"} {
				if strings.HasSuffix(name, suffix) {
					meta = metadata[strings.TrimSuffix(name, suffix)]
					break
				}
			}
		}
		row := series.row
		row.Type, row.Help = meta[0], meta[1]
		remaining := maxPreprocessBytes - rows.Len() - 1 // closing bracket
		if count > 1 {
			remaining--
		}
		if prometheusRowSize(row, remaining) > remaining {
			return fmt.Errorf("Prometheus JSON output exceeds 32 MiB")
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if count > 1 {
			rows.WriteByte(',')
		}
		rows.Write(encoded)
		return nil
	}

	if cache != nil && cache.promIndexed && exactName != "" && !exactConflict && (!toJSON || !cache.promMetaAfterMetric) {
		matchedName := true
		for _, m := range nameMatchers {
			ok, err := m.matches(exactName)
			if err != nil {
				return "", err
			}
			if !ok {
				matchedName = false
				break
			}
		}
		if matchedName {
			var metadata map[string][2]string
			if toJSON {
				if cache.promMeta == nil {
					cache.promMeta = make(map[string][2]string, len(cache.promComments))
					for _, ci := range cache.promComments {
						applyPrometheusComment(cache.promMeta, cache.lines[ci].text)
					}
				}
				metadata = cache.promMeta
			}
			for _, idx := range cache.linesByName[exactName] {
				if err := processLine(idx, cache.lines[idx].text, exactName, metadata); err != nil {
					return "", err
				}
			}
		}
	} else {
		metadata := map[string][2]string{}
		lines := 0
	scan:
		for value != "" {
			if lines >= 100000 {
				return "", fmt.Errorf("Prometheus line limit exceeded")
			}
			idx := lines
			var record prometheusLine
			if cache != nil && idx < len(cache.lines) {
				record = cache.lines[idx]
			} else {
				var err error
				record, err = nextPrometheusLine(value)
				if err != nil {
					return "", err
				}
				if cache != nil {
					cache.lines = append(cache.lines, record)
					if record.text != "" {
						if record.text[0] == '#' {
							cache.promComments = append(cache.promComments, idx)
							if !cache.promMetaAfterMetric && len(cache.linesByName) > 0 {
								if _, metric, _, ok := parsePrometheusComment(record.text); ok {
									if len(cache.linesByName[metric]) > 0 ||
										len(cache.linesByName[metric+"_bucket"]) > 0 ||
										len(cache.linesByName[metric+"_sum"]) > 0 ||
										len(cache.linesByName[metric+"_count"]) > 0 {
										cache.promMetaAfterMetric = true
									}
								}
							}
						} else if record.name != "" {
							if cache.linesByName == nil {
								cache.linesByName = make(map[string][]int)
							}
							cache.linesByName[record.name] = append(cache.linesByName[record.name], idx)
						}
					}
				}
			}
			lines++
			value = value[record.bytes:]
			line := record.text
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "#") {
				if toJSON {
					applyPrometheusComment(metadata, line)
				}
				continue
			}
			name := record.name
			if name == "" {
				return "", fmt.Errorf("invalid Prometheus metric")
			}
			for _, m := range nameMatchers {
				ok, err := m.matches(name)
				if err != nil {
					return "", err
				}
				if !ok {
					continue scan
				}
			}
			if err := processLine(idx, line, name, metadata); err != nil {
				return "", err
			}
		}
		if cache != nil {
			cache.promIndexed = true
		}
	}
	if toJSON {
		rows.WriteByte(']')
		return rows.String(), nil
	}
	if operation == "count" {
		return strconv.Itoa(count), nil
	}
	if count == 0 {
		return "", fmt.Errorf("no matching Prometheus metric")
	}
	if operation == "value" || operation == "label" {
		if operation == "value" {
			return first.Value, nil
		}
		label, exists := first.Labels[output]
		if !exists {
			return "", fmt.Errorf("Prometheus label is missing")
		}
		return label, nil
	}
	result := sum
	switch operation {
	case "sum":
	case "avg":
		result /= float64(count)
	case "min":
		result = minimum
	case "max":
		result = maximum
	default:
		return "", fmt.Errorf("invalid Prometheus result operation")
	}
	if !finiteFloat(result) {
		return "", fmt.Errorf("Prometheus %s result is not finite", operation)
	}
	return strconv.FormatFloat(result, 'g', -1, 64), nil
}

func prometheusRowSize(row prometheusRow, limit int) int {
	size := len(`{"name":,"value":,"line_raw":}`)
	size += jsonSize(row.Name, limit-size)
	size += jsonSize(row.Value, limit-size)
	size += jsonSize(row.LineRaw, limit-size)
	if row.Type != "" {
		size += len(`,"type":`)
		size += jsonSize(row.Type, limit-size)
	}
	if row.Help != "" {
		size += len(`,"help":`)
		size += jsonSize(row.Help, limit-size)
	}
	if len(row.Labels) > 0 {
		size += len(`,"labels":{}`) + len(row.Labels) - 1
		for key, value := range row.Labels {
			size += jsonSize(key, limit-size) + 1
			size += jsonSize(value, limit-size)
			if size > limit {
				break
			}
		}
	}
	return size
}
