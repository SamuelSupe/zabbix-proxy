package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

var errJSONPathNoMatch = errors.New("JSONPath has no matching value")

type jsonMatch struct {
	value any
	name  string
}
type jsonSelector struct {
	names                      []string
	indexes                    []int
	wildcard, recursive, slice bool
	start, end                 *int
	filter                     *jsonFilter
}

func jsonPath(value, path string) (string, error) {
	if !strings.HasPrefix(path, "$") {
		return "", fmt.Errorf("JSONPath must start with $")
	}
	var root any
	d := json.NewDecoder(strings.NewReader(value))
	d.UseNumber()
	if err := d.Decode(&root); err != nil {
		return "", err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return "", fmt.Errorf("JSON contains trailing data")
	}
	v, found, err := selectJSON(root, root, path, false)
	if err != nil {
		return "", err
	}
	if !found {
		return "", errJSONPathNoMatch
	}
	return jsonText(v)
}

// Filter operands use definite paths. Missing properties remain missing instead
// of becoming a JSON string that could accidentally compare as a scalar.
func selectJSON(root, current any, path string, definiteOnly bool) (any, bool, error) {
	if len(path) > 65536 {
		return nil, false, fmt.Errorf("JSONPath length limit exceeded")
	}
	if path == "" || path[0] != '$' && path[0] != '@' {
		return nil, false, fmt.Errorf("JSONPath must start with $")
	}
	initial := root
	if path[0] == '@' {
		initial = current
	}
	matches := []jsonMatch{{value: initial}}
	indefinite := false
	path = path[1:]
	segments := 0
	functions := false
	for path != "" {
		segments++
		if segments > 128 {
			return nil, false, fmt.Errorf("JSONPath segment limit exceeded")
		}
		if path[0] == '~' {
			if definiteOnly || functions || len(matches) == 0 {
				return nil, false, fmt.Errorf("invalid JSONPath name suffix")
			}
			for i := range matches {
				matches[i].value = matches[i].name
			}
			path = path[1:]
			functions = true
			if path != "" && path[0] != '.' {
				return nil, false, fmt.Errorf("only functions may follow JSONPath name suffix")
			}
			continue
		}
		selector := jsonSelector{}
		if path[0] == '.' {
			path = path[1:]
			if strings.HasPrefix(path, ".") {
				selector.recursive = true
				path = path[1:]
			}
		}
		if path == "" {
			return nil, false, fmt.Errorf("empty JSONPath segment")
		}
		if path[0] == '[' {
			end, err := jsonBracketEnd(path)
			if err != nil {
				return nil, false, err
			}
			part := strings.TrimSpace(path[1:end])
			path = path[end+1:]
			switch {
			case strings.HasPrefix(part, "?(") && strings.HasSuffix(part, ")"):
				selector.filter, err = parseJSONFilter(part[2 : len(part)-1])
				if err != nil {
					return nil, false, err
				}
			case part == "*":
				selector.wildcard = true
			case strings.Contains(part, ":") && !strings.HasPrefix(part, "'") && !strings.HasPrefix(part, "\""):
				parts := strings.Split(part, ":")
				if len(parts) != 2 {
					return nil, false, fmt.Errorf("JSONPath range requires start:end")
				}
				selector.slice = true
				for i, p := range parts {
					if p = strings.TrimSpace(p); p != "" {
						n, e := strconv.Atoi(p)
						if e != nil {
							return nil, false, e
						}
						if i == 0 {
							selector.start = &n
						} else {
							selector.end = &n
						}
					}
				}
			default:
				if part == "" {
					return nil, false, fmt.Errorf("empty JSONPath selector")
				}
				for part != "" {
					part = strings.TrimSpace(part)
					if part[0] == '\'' || part[0] == '"' {
						name, n, e := jsonQuoted(part)
						if e != nil {
							return nil, false, e
						}
						selector.names = append(selector.names, name)
						part = strings.TrimSpace(part[n:])
					} else {
						token, rest, found := strings.Cut(part, ",")
						n, e := strconv.Atoi(strings.TrimSpace(token))
						if e != nil {
							return nil, false, fmt.Errorf("invalid JSONPath index %s", token)
						}
						selector.indexes = append(selector.indexes, n)
						part = ""
						if found {
							part = "," + rest
						}
					}
					if part != "" {
						if part[0] != ',' {
							return nil, false, fmt.Errorf("invalid JSONPath union")
						}
						part = strings.TrimSpace(part[1:])
						if part == "" {
							return nil, false, fmt.Errorf("empty JSONPath selector")
						}
					}
				}
				if len(selector.names) > 0 && len(selector.indexes) > 0 {
					return nil, false, fmt.Errorf("mixed JSONPath union")
				}
			}
		} else {
			n := strings.IndexAny(path, ".[~")
			if n < 0 {
				n = len(path)
			}
			name := path[:n]
			path = path[n:]
			if open := strings.IndexByte(name, '('); open >= 0 {
				if definiteOnly || selector.recursive || !strings.HasSuffix(name, ")") || strings.TrimSpace(name[open+1:len(name)-1]) != "" {
					return nil, false, fmt.Errorf("invalid JSONPath function")
				}
				name = strings.TrimSpace(name[:open])
				var values []any
				for _, m := range matches {
					values = append(values, m.value)
				}
				result, e := jsonPathFunction(name, values, indefinite)
				if e != nil {
					return nil, false, e
				}
				matches = []jsonMatch{{value: result}}
				indefinite = false
				functions = true
				continue
			}
			if functions {
				return nil, false, fmt.Errorf("only functions may follow JSONPath function")
			}
			if name == "*" {
				selector.wildcard = true
			} else if name != "" {
				selector.names = []string{name}
			} else {
				return nil, false, fmt.Errorf("empty JSONPath selector")
			}
		}
		if functions {
			return nil, false, fmt.Errorf("only functions may follow JSONPath function")
		}
		slices.Sort(selector.names)
		selector.names = slices.Compact(selector.names)
		slices.Sort(selector.indexes)
		selector.indexes = slices.Compact(selector.indexes)
		many := selector.wildcard || selector.recursive || selector.slice || selector.filter != nil || len(selector.names)+len(selector.indexes) > 1
		if definiteOnly && many {
			return nil, false, fmt.Errorf("JSONPath filter operands must be definite")
		}
		indefinite = indefinite || many
		var next []jsonMatch
		visited := 0
		var apply func(jsonMatch, int) error
		apply = func(m jsonMatch, depth int) error {
			visited++
			if visited > 1000000 || depth > 128 {
				return fmt.Errorf("JSONPath traversal limit exceeded")
			}
			children := jsonChildren(m.value)
			for _, child := range children {
				match := selector.wildcard
				for _, name := range selector.names {
					if _, ok := m.value.(map[string]any); ok && child.name == name {
						match = true
					}
				}
				if a, ok := m.value.([]any); ok {
					index, _ := strconv.Atoi(child.name)
					for _, wanted := range selector.indexes {
						if wanted < 0 {
							wanted += len(a)
						}
						if wanted == index {
							match = true
						}
					}
					if selector.slice {
						start, end := 0, len(a)
						if selector.start != nil {
							start = *selector.start
						}
						if selector.end != nil {
							end = *selector.end
						}
						if start < 0 {
							start += len(a)
						}
						if end < 0 {
							end += len(a)
						}
						if index >= start && index < end {
							match = true
						}
					}
				}
				if selector.filter != nil {
					var err error
					match, err = selector.filter.matches(root, child.value)
					if err != nil {
						return err
					}
				}
				if match {
					next = append(next, child)
				}
			}
			if selector.recursive {
				for _, child := range children {
					if err := apply(child, depth+1); err != nil {
						return err
					}
				}
			}
			return nil
		}
		for _, m := range matches {
			if err := apply(m, 0); err != nil {
				return nil, false, err
			}
		}
		matches = next
	}
	if len(matches) == 0 {
		return nil, false, nil
	}
	if indefinite {
		values := make([]any, len(matches))
		for i, m := range matches {
			values[i] = m.value
		}
		return values, true, nil
	}
	return matches[0].value, true, nil
}
func jsonChildren(v any) []jsonMatch {
	var children []jsonMatch
	switch x := v.(type) {
	case []any:
		for i, v := range x {
			children = append(children, jsonMatch{v, strconv.Itoa(i)})
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			children = append(children, jsonMatch{x[k], k})
		}
	}
	return children
}
func jsonBracketEnd(s string) (int, error) {
	depth := 0
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == '[' {
			depth++
		}
		if c == ']' {
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, fmt.Errorf("unclosed JSONPath bracket")
}
func jsonQuoted(s string) (string, int, error) {
	var b strings.Builder
	q := s[0]
	for i := 1; i < len(s); i++ {
		if s[i] == q {
			return b.String(), i + 1, nil
		}
		if s[i] == '\\' {
			i++
			if i >= len(s) || s[i] != q && s[i] != '\\' {
				return "", 0, fmt.Errorf("invalid JSONPath string escape")
			}
		}
		b.WriteByte(s[i])
	}
	return "", 0, fmt.Errorf("unclosed JSONPath string")
}
func jsonText(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}
func jsonPathFunction(name string, values []any, indefinite bool) (any, error) {
	if !indefinite && len(values) == 1 {
		if a, ok := values[0].([]any); ok {
			values = a
		} else {
			return nil, fmt.Errorf("JSONPath function expects an array")
		}
	}
	if name == "length" {
		return len(values), nil
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("JSONPath function has no values")
	}
	if name == "first" {
		return values[0], nil
	}
	sum, min, max := 0.0, math.Inf(1), math.Inf(-1)
	for _, v := range values {
		s, e := jsonText(v)
		if e != nil {
			return nil, e
		}
		n, e := strconv.ParseFloat(s, 64)
		if e != nil || math.IsInf(n, 0) || math.IsNaN(n) {
			return nil, fmt.Errorf("JSONPath aggregate requires finite numbers")
		}
		sum += n
		min = math.Min(min, n)
		max = math.Max(max, n)
	}
	var n float64
	switch name {
	case "sum":
		n = sum
	case "avg":
		n = sum / float64(len(values))
	case "min":
		n = min
	case "max":
		n = max
	default:
		return nil, fmt.Errorf("unsupported JSONPath function %s", name)
	}
	if math.IsInf(n, 0) || math.IsNaN(n) {
		return nil, fmt.Errorf("JSONPath aggregate overflow")
	}
	return json.Number(strconv.FormatFloat(n, 'g', -1, 64)), nil
}
