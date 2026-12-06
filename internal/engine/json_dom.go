package engine

import (
	"encoding/json"
	"fmt"
	"strconv"
	"unsafe"
)

type jsonSpan struct{ start, end int }

type lazyJSONArray struct {
	elems []jsonSpan
	next  int // byte offset of next unread element (or ']')
	done  bool
}

// jsonDoc validates RFC-8259 JSON once with zero DOM allocation and lazily
// indexes only containers touched by definite JSONPath queries.
type jsonDoc struct {
	raw      string
	root     jsonSpan
	objs     map[int]map[string]jsonSpan
	arrs     map[int]*lazyJSONArray
	anyReady bool
	anyRoot  any
}

func parseJSONDoc(raw string) (*jsonDoc, error) {
	if !json.Valid(unsafe.Slice(unsafe.StringData(raw), len(raw))) {
		return nil, fmt.Errorf("invalid JSON")
	}
	start := skipJSONWS(raw, 0)
	end := len(raw)
	for end > start && isJSONWS(raw[end-1]) {
		end--
	}
	return &jsonDoc{raw: raw, root: jsonSpan{start, end}}, nil
}

func (d *jsonDoc) asAny() any {
	if !d.anyReady {
		d.anyRoot, _ = decodeJSON(d.raw)
		d.anyReady = true
	}
	return d.anyRoot
}

func isJSONWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func skipJSONWS(s string, i int) int {
	for i < len(s) && isJSONWS(s[i]) {
		i++
	}
	return i
}

// scanJSONStringEnd returns the byte offset immediately after the closing '"' of s[i].
func scanJSONStringEnd(s string, i int) int {
	i++ // skip opening '"'
	for i < len(s) {
		c := s[i]
		if c == '"' {
			return i + 1
		}
		if c == '\\' {
			i += 2
			continue
		}
		i++
	}
	return i
}

// unquoteJSONString decodes a validated JSON string literal s[start:end].
func unquoteJSONString(s string, start, end int) (string, error) {
	inner := s[start+1 : end-1]
	simple := true
	for i := range len(inner) {
		if inner[i] == '\\' || inner[i] >= 0x80 {
			simple = false
			break
		}
	}
	if simple {
		return inner, nil
	}
	var out string
	if err := json.Unmarshal(unsafe.Slice(unsafe.StringData(s[start:end]), end-start), &out); err != nil {
		return "", err
	}
	return out, nil
}

// scanJSONValueEnd returns the end byte offset of the validated JSON value starting at s[i].
func scanJSONValueEnd(s string, i int) int {
	switch s[i] {
	case '"':
		return scanJSONStringEnd(s, i)
	case '{', '[':
		depth := 1
		i++
		for i < len(s) && depth > 0 {
			switch s[i] {
			case '"':
				i = scanJSONStringEnd(s, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
			i++
		}
		return i
	default:
		for i < len(s) {
			c := s[i]
			if isJSONWS(c) || c == ',' || c == ']' || c == '}' {
				return i
			}
			i++
		}
		return i
	}
}

func (d *jsonDoc) lookupObject(span jsonSpan, key string) (jsonSpan, bool) {
	if span.start >= span.end || d.raw[span.start] != '{' {
		return jsonSpan{}, false
	}
	if d.objs != nil {
		if m, ok := d.objs[span.start]; ok {
			v, found := m[key]
			return v, found
		}
	}
	// Small objects (<= 8 entries) inside arrays: scan directly without allocating a map
	// unless this object is queried again, still respecting RFC-8259 last-key-wins.
	i := skipJSONWS(d.raw, span.start+1)
	if i < span.end && d.raw[i] == '}' {
		return jsonSpan{}, false
	}
	if span.start != d.root.start && span.end-span.start <= 512 {
		var hit jsonSpan
		found := false
		for i < span.end {
			ks := i
			ke := scanJSONStringEnd(d.raw, ks)
			i = skipJSONWS(d.raw, ke)
			i = skipJSONWS(d.raw, i+1) // ':'
			vs := i
			ve := scanJSONValueEnd(d.raw, vs)
			if k, err := unquoteJSONString(d.raw, ks, ke); err == nil && k == key {
				hit, found = jsonSpan{vs, ve}, true
			}
			i = skipJSONWS(d.raw, ve)
			if i >= span.end || d.raw[i] != ',' {
				break
			}
			i = skipJSONWS(d.raw, i+1)
		}
		return hit, found
	}
	m := make(map[string]jsonSpan)
	for i < span.end {
		ks := i
		ke := scanJSONStringEnd(d.raw, ks)
		i = skipJSONWS(d.raw, ke)
		i = skipJSONWS(d.raw, i+1) // ':'
		vs := i
		ve := scanJSONValueEnd(d.raw, vs)
		if k, err := unquoteJSONString(d.raw, ks, ke); err == nil {
			m[k] = jsonSpan{vs, ve}
		}
		i = skipJSONWS(d.raw, ve)
		if i >= span.end || d.raw[i] != ',' {
			break
		}
		i = skipJSONWS(d.raw, i+1)
	}
	if d.objs == nil {
		d.objs = make(map[int]map[string]jsonSpan, 4)
	}
	d.objs[span.start] = m
	v, ok := m[key]
	return v, ok
}

func (d *jsonDoc) arrayIndex(span jsonSpan, idx int) (jsonSpan, bool) {
	if idx < 0 || span.start >= span.end || d.raw[span.start] != '[' {
		return jsonSpan{}, false
	}
	arr := d.getLazyArray(span)
	arr.advanceTo(d.raw, idx)
	if idx >= len(arr.elems) {
		return jsonSpan{}, false
	}
	return arr.elems[idx], true
}

func (d *jsonDoc) arrayLen(span jsonSpan) (int, bool) {
	if span.start >= span.end || d.raw[span.start] != '[' {
		return 0, false
	}
	arr := d.getLazyArray(span)
	arr.advanceTo(d.raw, -1)
	return len(arr.elems), true
}

func (d *jsonDoc) getLazyArray(span jsonSpan) *lazyJSONArray {
	if d.arrs == nil {
		d.arrs = make(map[int]*lazyJSONArray, 4)
	}
	if arr, ok := d.arrs[span.start]; ok {
		return arr
	}
	i := skipJSONWS(d.raw, span.start+1)
	arr := &lazyJSONArray{next: i, done: i >= span.end || d.raw[i] == ']'}
	d.arrs[span.start] = arr
	return arr
}

func (a *lazyJSONArray) advanceTo(raw string, target int) {
	for !a.done && (target < 0 || len(a.elems) <= target) {
		vs := a.next
		ve := scanJSONValueEnd(raw, vs)
		a.elems = append(a.elems, jsonSpan{vs, ve})
		i := skipJSONWS(raw, ve)
		if i < len(raw) && raw[i] == ',' {
			a.next = skipJSONWS(raw, i+1)
		} else {
			a.next = i
			a.done = true
		}
	}
}

func (d *jsonDoc) spanText(span jsonSpan) (string, error) {
	switch d.raw[span.start] {
	case '"':
		s, err := unquoteJSONString(d.raw, span.start, span.end)
		if err != nil {
			return "", err
		}
		if len(s) > maxPreprocessBytes {
			return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
		}
		return s, nil
	case '{', '[':
		v, err := decodeJSON(d.raw[span.start:span.end])
		if err != nil {
			return "", err
		}
		return jsonText(v)
	default:
		s := d.raw[span.start:span.end]
		if len(s) > maxPreprocessBytes {
			return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
		}
		return s, nil
	}
}

func selectedJSONDocText(doc *jsonDoc, path string) (string, error) {
	compiled, err := cachedJSONPath(path, false)
	if err != nil {
		return "", err
	}
	return selectedJSONDocTextCompiled(doc, compiled)
}

func selectedJSONTextCompiled(root any, compiled compiledJSONPath) (string, error) {
	v, found, err := runJSONPath(root, root, compiled.steps)
	if err != nil {
		return "", err
	}
	if !found {
		return "", errJSONPathNoMatch
	}
	return jsonText(v)
}

func selectedJSONDocTextCompiled(doc *jsonDoc, compiled compiledJSONPath) (string, error) {
	if compiled.fastKind == jsonPathFastNone || !compiled.streamable {
		return selectedJSONTextCompiled(doc.asAny(), compiled)
	}
	cur := doc.root
	lastName := ""
	for i := range compiled.prefixLen {
		sel := compiled.steps[i]
		var ok bool
		if len(sel.names) == 1 {
			lastName = sel.names[0]
			cur, ok = doc.lookupObject(cur, lastName)
		} else {
			idx := sel.indexes[0]
			lastName = strconv.Itoa(idx)
			cur, ok = doc.arrayIndex(cur, idx)
		}
		if !ok {
			if compiled.fastKind == jsonPathFastLength {
				return "0", nil
			}
			return "", errJSONPathNoMatch
		}
	}
	switch compiled.fastKind {
	case jsonPathFastDefinite:
		return doc.spanText(cur)
	case jsonPathFastSuffix:
		return lastName, nil
	case jsonPathFastLength:
		n, ok := doc.arrayLen(cur)
		if !ok {
			return "", fmt.Errorf("JSONPath function expects an array")
		}
		return strconv.Itoa(n), nil
	case jsonPathFastFirst:
		if doc.raw[cur.start] != '[' {
			return "", fmt.Errorf("JSONPath function expects an array")
		}
		first, ok := doc.arrayIndex(cur, 0)
		if !ok {
			return "", errJSONPathNoMatch
		}
		return doc.spanText(first)
	default:
		return selectedJSONTextCompiled(doc.asAny(), compiled)
	}
}

func streamJSONPath(raw string, compiled compiledJSONPath) (string, error) {
	doc, err := parseJSONDoc(raw)
	if err != nil {
		return "", err
	}
	return selectedJSONDocTextCompiled(doc, compiled)
}
