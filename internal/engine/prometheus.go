package engine

import (
	"bufio"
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
func prometheusPreprocess(value, pattern, operation, output string, toJSON bool) (string, error) {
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
	if strings.HasPrefix(pattern, "==") {
		comparison = strings.TrimSpace(pattern[2:])
		if _, err := strconv.ParseFloat(comparison, 64); err != nil {
			return "", err
		}
		pattern = ""
	}
	if pattern != "" {
		return "", fmt.Errorf("invalid Prometheus pattern")
	}
	metadata := map[string][2]string{}
	rows := []prometheusRow{}
	scanner := bufio.NewScanner(strings.NewReader(value))
	scanner.Buffer(make([]byte, 4096), 32<<20)
	lines := 0
	for scanner.Scan() {
		lines++
		if lines > 100000 {
			return "", fmt.Errorf("Prometheus line limit exceeded")
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			parts := strings.SplitN(strings.TrimSpace(line[1:]), " ", 3)
			if len(parts) == 3 {
				m := metadata[parts[1]]
				switch parts[0] {
				case "TYPE":
					m[0] = parts[2]
				case "HELP":
					m[1] = strings.NewReplacer(`\n`, "\n", `\\`, `\`).Replace(parts[2])
				}
				metadata[parts[1]] = m
			}
			continue
		}
		name := prometheusIdentifier.FindString(line)
		if name == "" {
			return "", fmt.Errorf("invalid Prometheus metric")
		}
		rest := strings.TrimLeft(line[len(name):], " \t")
		labels := map[string]string{}
		if strings.HasPrefix(rest, "{") {
			pairs, next, err := prometheusLabels(rest[1:], false)
			if err != nil {
				return "", err
			}
			for _, pair := range pairs {
				if _, ok := labels[pair.name]; ok {
					return "", fmt.Errorf("duplicate metric label")
				}
				labels[pair.name] = pair.value
			}
			rest = next
		}
		fields := strings.Fields(rest)
		if len(fields) < 1 || len(fields) > 2 {
			return "", fmt.Errorf("invalid metric value or timestamp")
		}
		number, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return "", err
		}
		if len(fields) == 2 {
			if _, err := strconv.ParseInt(fields[1], 10, 64); err != nil {
				return "", err
			}
		}
		selected := true
		for _, matcher := range matchers {
			text := labels[matcher.name]
			if matcher.name == "__name__" {
				text = name
			}
			yes := text == matcher.value
			if matcher.operator == "=~" || matcher.operator == "!~" {
				groups, err := native.Regex(matcher.value, text)
				if err != nil {
					return "", err
				}
				yes = groups != nil
			}
			if matcher.operator == "!=" || matcher.operator == "!~" {
				yes = !yes
			}
			selected = selected && yes
		}
		if comparison != "" {
			want, _ := strconv.ParseFloat(comparison, 64)
			selected = selected && math.Abs(number-want) < 1e-6
		}
		if !selected {
			continue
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
		rows = append(rows, prometheusRow{Name: name, Value: fields[0], LineRaw: line, Labels: labels, Type: meta[0], Help: meta[1]})
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if toJSON {
		encoded, err := json.Marshal(rows)
		return string(encoded), err
	}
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
	if operation == "count" {
		return strconv.Itoa(len(rows)), nil
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("no matching Prometheus metric")
	}
	if operation == "value" || operation == "label" {
		if len(rows) != 1 {
			return "", fmt.Errorf("multiple Prometheus metrics matched")
		}
		if operation == "value" {
			return rows[0].Value, nil
		}
		label, exists := rows[0].Labels[output]
		if !exists {
			return "", fmt.Errorf("Prometheus label is missing")
		}
		return label, nil
	}
	sum, min, max := 0.0, math.Inf(1), math.Inf(-1)
	for _, row := range rows {
		n, _ := strconv.ParseFloat(row.Value, 64)
		sum += n
		min = math.Min(min, n)
		max = math.Max(max, n)
	}
	result := sum
	switch operation {
	case "sum":
	case "avg":
		result /= float64(len(rows))
	case "min":
		result = min
	case "max":
		result = max
	default:
		return "", fmt.Errorf("invalid Prometheus result operation")
	}
	return strconv.FormatFloat(result, 'g', -1, 64), nil
}
