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
	"sync"
)

type jsonPathFastKind uint8

const (
	jsonPathFastNone jsonPathFastKind = iota
	jsonPathFastDefinite
	jsonPathFastLength
	jsonPathFastFirst
	jsonPathFastSuffix
)

type compiledJSONPath struct {
	steps      []jsonSelector
	fastKind   jsonPathFastKind
	prefixLen  int // number of definite name/index steps before trailing op
	streamable bool
}

type jsonPathCacheKey struct {
	path         string
	definiteOnly bool
}

var (
	jsonPathCacheMu sync.RWMutex
	jsonPathCache   = make(map[jsonPathCacheKey]compiledJSONPath, 256)
)

const maxJSONPathCacheEntries = 4096

func classifyJSONPath(steps []jsonSelector) (jsonPathFastKind, int, bool) {
	if len(steps) == 0 {
		return jsonPathFastDefinite, 0, true
	}
	last := steps[len(steps)-1]
	kind := jsonPathFastNone
	prefixLen := len(steps)
	switch {
	case last.suffix:
		kind = jsonPathFastSuffix
		prefixLen = len(steps) - 1
	case last.function == "length":
		kind = jsonPathFastLength
		prefixLen = len(steps) - 1
	case last.function == "first":
		kind = jsonPathFastFirst
		prefixLen = len(steps) - 1
	case last.function != "":
		return jsonPathFastNone, 0, false
	default:
		kind = jsonPathFastDefinite
	}
	streamable := true
	for i := range prefixLen {
		sel := steps[i]
		if sel.filter != nil || sel.recursive || sel.wildcard || sel.slice || sel.suffix || sel.function != "" || len(sel.names)+len(sel.indexes) != 1 {
			return jsonPathFastNone, 0, false
		}
		if len(sel.indexes) == 1 && sel.indexes[0] < 0 {
			streamable = false
		}
	}
	return kind, prefixLen, streamable
}

func cachedJSONPath(path string, definiteOnly bool) (compiledJSONPath, error) {
	key := jsonPathCacheKey{path: path, definiteOnly: definiteOnly}
	jsonPathCacheMu.RLock()
	compiled, ok := jsonPathCache[key]
	jsonPathCacheMu.RUnlock()
	if ok {
		return compiled, nil
	}
	steps, err := parseJSONPath(path, definiteOnly)
	if err != nil {
		return compiledJSONPath{}, err
	}
	kind, prefixLen, streamable := classifyJSONPath(steps)
	compiled = compiledJSONPath{
		steps:      steps,
		fastKind:   kind,
		prefixLen:  prefixLen,
		streamable: streamable,
	}
	if len(path) <= 1024 {
		jsonPathCacheMu.Lock()
		if len(jsonPathCache) >= maxJSONPathCacheEntries {
			clear(jsonPathCache)
		}
		jsonPathCache[key] = compiled
		jsonPathCacheMu.Unlock()
	}
	return compiled, nil
}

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
	function                   string
	suffix                     bool
}

func jsonPath(value, path string) (string, error) {
	if !strings.HasPrefix(path, "$") {
		return "", fmt.Errorf("JSONPath must start with $")
	}
	compiled, err := cachedJSONPath(path, false)
	if err != nil {
		return "", err
	}
	if compiled.fastKind != jsonPathFastNone && compiled.streamable {
		return streamJSONPath(value, compiled)
	}
	doc, err := parseJSONDoc(value)
	if err != nil {
		return "", err
	}
	return selectedJSONDocTextCompiled(doc, compiled)
}
func decodeJSON(value string) (any, error) {
	var root any
	d := json.NewDecoder(strings.NewReader(value))
	d.UseNumber()
	if err := d.Decode(&root); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("JSON contains trailing data")
	}
	return root, nil
}
func selectedJSONText(root any, path string) (string, error) {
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
	compiled, err := cachedJSONPath(path, definiteOnly)
	if err != nil {
		return nil, false, err
	}
	if path[0] == '@' {
		return runJSONPath(root, current, compiled.steps)
	}
	return runJSONPath(root, root, compiled.steps)
}
func parseJSONPath(path string, definiteOnly bool) ([]jsonSelector, error) {
	var steps []jsonSelector
	if len(path) > 65536 {
		return nil, fmt.Errorf("JSONPath length limit exceeded")
	}
	if path == "" || path[0] != '$' && path[0] != '@' {
		return nil, fmt.Errorf("JSONPath must start with $")
	}
	path = path[1:]
	segments := 0
	functions := false
	for path != "" {
		segments++
		if segments > 128 {
			return nil, fmt.Errorf("JSONPath segment limit exceeded")
		}
		if path[0] == '~' {
			if definiteOnly || functions {
				return nil, fmt.Errorf("invalid JSONPath name suffix")
			}
			steps = append(steps, jsonSelector{suffix: true})
			path = path[1:]
			functions = true
			if path != "" && path[0] != '.' {
				return nil, fmt.Errorf("only functions may follow JSONPath name suffix")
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
			return nil, fmt.Errorf("empty JSONPath segment")
		}
		if path[0] == '[' {
			end, err := jsonBracketEnd(path)
			if err != nil {
				return nil, err
			}
			part := strings.TrimSpace(path[1:end])
			path = path[end+1:]
			switch {
			case strings.HasPrefix(part, "?(") && strings.HasSuffix(part, ")"):
				if definiteOnly {
					return nil, fmt.Errorf("JSONPath filter operands must be definite")
				}
				selector.filter, err = parseJSONFilter(part[2 : len(part)-1])
				if err != nil {
					return nil, err
				}
			case part == "*":
				selector.wildcard = true
			case strings.Contains(part, ":") && !strings.HasPrefix(part, "'") && !strings.HasPrefix(part, "\""):
				parts := strings.Split(part, ":")
				if len(parts) != 2 {
					return nil, fmt.Errorf("JSONPath range requires start:end")
				}
				selector.slice = true
				for i, p := range parts {
					if p = strings.TrimSpace(p); p != "" {
						n, e := strconv.Atoi(p)
						if e != nil {
							return nil, e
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
					return nil, fmt.Errorf("empty JSONPath selector")
				}
				for part != "" {
					part = strings.TrimSpace(part)
					if part[0] == '\'' || part[0] == '"' {
						name, n, e := jsonQuoted(part)
						if e != nil {
							return nil, e
						}
						selector.names = append(selector.names, name)
						part = strings.TrimSpace(part[n:])
					} else {
						token, rest, found := strings.Cut(part, ",")
						n, e := strconv.Atoi(strings.TrimSpace(token))
						if e != nil {
							return nil, fmt.Errorf("invalid JSONPath index %s", token)
						}
						selector.indexes = append(selector.indexes, n)
						part = ""
						if found {
							part = "," + rest
						}
					}
					if part != "" {
						if part[0] != ',' {
							return nil, fmt.Errorf("invalid JSONPath union")
						}
						part = strings.TrimSpace(part[1:])
						if part == "" {
							return nil, fmt.Errorf("empty JSONPath selector")
						}
					}
				}
				if len(selector.names) > 0 && len(selector.indexes) > 0 {
					return nil, fmt.Errorf("mixed JSONPath union")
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
					return nil, fmt.Errorf("invalid JSONPath function")
				}
				name = strings.TrimSpace(name[:open])
				if name == "" {
					return nil, fmt.Errorf("empty JSONPath function")
				}
				steps = append(steps, jsonSelector{function: name})
				functions = true
				continue
			}
			if functions {
				return nil, fmt.Errorf("only functions may follow JSONPath function")
			}
			if name == "*" {
				selector.wildcard = true
			} else if name != "" {
				selector.names = []string{name}
			} else {
				return nil, fmt.Errorf("empty JSONPath selector")
			}
		}
		if functions {
			return nil, fmt.Errorf("only functions may follow JSONPath function")
		}
		slices.Sort(selector.names)
		selector.names = slices.Compact(selector.names)
		slices.Sort(selector.indexes)
		selector.indexes = slices.Compact(selector.indexes)
		many := selector.wildcard || selector.recursive || selector.slice || selector.filter != nil || len(selector.names)+len(selector.indexes) > 1
		if definiteOnly && many {
			return nil, fmt.Errorf("JSONPath filter operands must be definite")
		}
		steps = append(steps, selector)
	}
	return steps, nil
}

const maxJSONPathMatches = 100000
const maxJSONPathVisits = 1000000
const maxJSONPathWorkBytes = 32 << 20

func runJSONPath(root, current any, steps []jsonSelector) (any, bool, error) {
	var initMatch [1]jsonMatch
	initMatch[0] = jsonMatch{value: current}
	matches := initMatch[:]
	work := jsonPathWork{root: root, bytes: maxJSONPathWorkBytes}
	matched := 0
	indefinite := false
	needName := false
	for _, s := range steps {
		if s.suffix {
			needName = true
			break
		}
	}
	for stepIdx := 0; stepIdx < len(steps); stepIdx++ {
		sel := steps[stepIdx]
		if sel.suffix {
			if len(matches) == 0 {
				return nil, false, fmt.Errorf("invalid JSONPath name suffix")
			}
			for i := range matches {
				matches[i].value = matches[i].name
			}
			continue
		}
		if sel.function != "" {
			if sel.function == "length" {
				if !indefinite && len(matches) == 1 {
					a, ok := matches[0].value.([]any)
					if !ok {
						return nil, false, fmt.Errorf("JSONPath function expects an array")
					}
					matches = initMatch[:1]
					matches[0] = jsonMatch{value: len(a)}
				} else {
					n := len(matches)
					matches = initMatch[:1]
					matches[0] = jsonMatch{value: n}
				}
				indefinite = false
				continue
			}
			if sel.function == "first" {
				if !indefinite && len(matches) == 1 {
					a, ok := matches[0].value.([]any)
					if !ok {
						return nil, false, fmt.Errorf("JSONPath function expects an array")
					}
					if len(a) == 0 {
						return nil, false, fmt.Errorf("JSONPath function has no values")
					}
					matches = initMatch[:1]
					matches[0] = jsonMatch{value: a[0]}
				} else {
					if len(matches) == 0 {
						return nil, false, fmt.Errorf("JSONPath function has no values")
					}
					first := matches[0].value
					matches = initMatch[:1]
					matches[0] = jsonMatch{value: first}
				}
				indefinite = false
				continue
			}
			values := make([]any, len(matches))
			for i, m := range matches {
				values[i] = m.value
			}
			v, err := jsonPathFunction(sel.function, values, indefinite)
			if err != nil {
				return nil, false, err
			}
			matches = initMatch[:1]
			matches[0] = jsonMatch{value: v}
			indefinite = false
			continue
		}
		indefinite = indefinite || sel.wildcard || sel.recursive || sel.filter != nil || sel.slice || len(sel.names)+len(sel.indexes) > 1
		// Fused count-only path when a trailing .length() immediately follows a
		// non-recursive indefinite selector (e.g. $.items[?(@ == 1)].length()).
		countOnly := !needName && indefinite && !sel.recursive && stepIdx+1 == len(steps)-1 && steps[stepIdx+1].function == "length"
		if countOnly {
			count := 0
			for _, m := range matches {
				object, isObject := m.value.(map[string]any)
				array, _ := m.value.([]any)
				iterate := sel.wildcard || sel.filter != nil
				n := len(sel.names) + len(sel.indexes)
				start, end := 0, len(array)
				if sel.slice {
					if sel.start != nil {
						start = boundedIndex(*sel.start, len(array))
					}
					if sel.end != nil {
						end = boundedIndex(*sel.end, len(array))
					}
					n = max(0, end-start)
				}
				if iterate {
					n += len(object) + len(array)
				}
				work.visited += max(1, n)
				if work.visited > maxJSONPathVisits {
					return nil, false, fmt.Errorf("JSONPath traversal limit exceeded")
				}
				if sel.wildcard && len(object)+len(array) > maxJSONPathMatches-matched {
					return nil, false, fmt.Errorf("JSONPath match limit exceeded")
				}
				inc := func() error {
					matched++
					if matched > maxJSONPathMatches {
						return fmt.Errorf("JSONPath match limit exceeded")
					}
					count++
					return nil
				}
				if sel.wildcard || sel.filter != nil {
					if isObject {
						keys := make([]string, 0, len(object))
						for k := range object {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						for _, k := range keys {
							if sel.filter != nil {
								ok, err := sel.filter.matches(object[k], &work)
								if err != nil {
									return nil, false, err
								}
								if !ok {
									continue
								}
							}
							if err := inc(); err != nil {
								return nil, false, err
							}
						}
					}
					for _, v := range array {
						if sel.filter != nil {
							ok, err := sel.filter.matches(v, &work)
							if err != nil {
								return nil, false, err
							}
							if !ok {
								continue
							}
						}
						if err := inc(); err != nil {
							return nil, false, err
						}
					}
				} else if isObject {
					for _, k := range sel.names {
						if _, ok := object[k]; ok {
							if err := inc(); err != nil {
								return nil, false, err
							}
						}
					}
				} else if sel.slice {
					for i := start; i < end; i++ {
						if err := inc(); err != nil {
							return nil, false, err
						}
					}
				} else if len(array) > 0 {
					indexes := sel.indexes
					if len(indexes) > 1 && indexes[0] < 0 {
						indexes = slices.Clone(indexes)
						for i, k := range indexes {
							if k < 0 {
								indexes[i] += len(array)
							}
						}
						slices.Sort(indexes)
						indexes = slices.Compact(indexes)
					}
					for _, i := range indexes {
						if len(sel.indexes) == 1 && i < 0 {
							i += len(array)
						}
						if i >= 0 && i < len(array) {
							if err := inc(); err != nil {
								return nil, false, err
							}
						}
					}
				}
			}
			return count, true, nil
		}
		var next []jsonMatch
		appendMatch := func(child jsonMatch) error {
			matched++
			if matched > maxJSONPathMatches {
				return fmt.Errorf("JSONPath match limit exceeded")
			}
			next = append(next, child)
			return nil
		}
		var apply func(any, int) error
		apply = func(value any, depth int) error {
			if depth > 128 {
				return fmt.Errorf("JSONPath traversal depth exceeded")
			}
			var keys []string
			object, isObject := value.(map[string]any)
			array, _ := value.([]any)
			iterate := sel.wildcard || sel.filter != nil || sel.recursive
			n := len(sel.names) + len(sel.indexes)
			start, end := 0, len(array)
			if sel.slice {
				if sel.start != nil {
					start = boundedIndex(*sel.start, len(array))
				}
				if sel.end != nil {
					end = boundedIndex(*sel.end, len(array))
				}
				n = max(0, end-start)
			}
			if iterate {
				n += len(object) + len(array)
			}
			work.visited += max(1, n)
			if work.visited > maxJSONPathVisits {
				return fmt.Errorf("JSONPath traversal limit exceeded")
			}
			if sel.wildcard && len(object)+len(array) > maxJSONPathMatches-matched {
				return fmt.Errorf("JSONPath match limit exceeded")
			}
			if iterate && isObject {
				keys = make([]string, 0, len(object))
				for k := range object {
					keys = append(keys, k)
				}
				sort.Strings(keys)
			}
			if sel.wildcard || sel.filter != nil {
				accept := func(m jsonMatch) error {
					if sel.filter != nil {
						ok, err := sel.filter.matches(m.value, &work)
						if err != nil || !ok {
							return err
						}
					}
					return appendMatch(m)
				}
				for _, k := range keys {
					name := ""
					if needName {
						name = k
					}
					if err := accept(jsonMatch{object[k], name}); err != nil {
						return err
					}
				}
				for i, v := range array {
					name := ""
					if needName {
						name = strconv.Itoa(i)
					}
					if err := accept(jsonMatch{v, name}); err != nil {
						return err
					}
				}
			} else if isObject {
				for _, k := range sel.names {
					if v, ok := object[k]; ok {
						name := ""
						if needName {
							name = k
						}
						if err := appendMatch(jsonMatch{v, name}); err != nil {
							return err
						}
					}
				}
			} else if sel.slice {
				for i := start; i < end; i++ {
					name := ""
					if needName {
						name = strconv.Itoa(i)
					}
					if err := appendMatch(jsonMatch{array[i], name}); err != nil {
						return err
					}
				}
			} else if len(array) > 0 {
				indexes := sel.indexes
				if len(indexes) > 1 && indexes[0] < 0 {
					indexes = slices.Clone(indexes)
					for i, k := range indexes {
						if k < 0 {
							indexes[i] += len(array)
						}
					}
					slices.Sort(indexes)
					indexes = slices.Compact(indexes)
				}
				for _, i := range indexes {
					if len(sel.indexes) == 1 && i < 0 {
						i += len(array)
					}
					if i >= 0 && i < len(array) {
						name := ""
						if needName {
							name = strconv.Itoa(i)
						}
						if err := appendMatch(jsonMatch{array[i], name}); err != nil {
							return err
						}
					}
				}
			}
			if sel.recursive {
				for _, k := range keys {
					if err := apply(object[k], depth+1); err != nil {
						return err
					}
				}
				for _, v := range array {
					if err := apply(v, depth+1); err != nil {
						return err
					}
				}
			}
			return nil
		}
		for _, m := range matches {
			if err := apply(m.value, 0); err != nil {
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
func boundedIndex(i, size int) int {
	if i < 0 {
		i += size
	}
	return min(size, max(0, i))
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
		if len(s) > maxPreprocessBytes {
			return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
		}
		return s, nil
	}
	if jsonSize(v, maxPreprocessBytes) > maxPreprocessBytes {
		return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
	}
	return marshalJSONText(v)
}

func marshalJSONText(v any) (string, error) {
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
		var n float64
		var e error
		switch x := v.(type) {
		case json.Number:
			n, e = x.Float64()
		case float64:
			n = x
		case int:
			n = float64(x)
		case int64:
			n = float64(x)
		case string:
			if len(x) > maxPreprocessBytes {
				return nil, fmt.Errorf("JSONPath output exceeds 32 MiB")
			}
			n, e = strconv.ParseFloat(x, 64)
		default:
			return nil, fmt.Errorf("JSONPath aggregate requires finite numbers")
		}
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
