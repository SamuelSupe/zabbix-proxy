package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

type jsonKind uint8

const (
	jsonNull jsonKind = iota
	jsonBool
	jsonNumber
	jsonString
	jsonArray
	jsonObject
)

const (
	maxJSONNestingDepth = 10000
	jsonEntryEscaped    = uint32(1) << 31
)

type jsonNode struct {
	kind   jsonKind
	flag   bool // jsonBool value OR escaped flag for jsonString
	start  uint32
	length uint32
	valIdx uint32 // for jsonString when flag==true: index into doc.unescaped
}

// jsonEntry packs the escaped bit into keyLen's high bit so each entry is 12 bytes.
// When keyLen&jsonEntryEscaped != 0, keyStart stores the index into doc.unescaped.
type jsonEntry struct {
	keyStart uint32
	keyLen   uint32
	val      int32
}

// jsonDoc stores a parsed RFC-8259 JSON document in flat contiguous arenas so
// shared master payloads avoid per-object map[string]any and string allocations.
type jsonDoc struct {
	raw       string
	nodes     []jsonNode
	elems     []int32
	entries   []jsonEntry
	unescaped []string
	objIndex  map[int32]map[string]int32
	anyReady  bool
	anyRoot   any
}

func (d *jsonDoc) nodeString(n jsonNode) string {
	if n.flag {
		return d.unescaped[n.valIdx]
	}
	return d.raw[n.start : n.start+n.length]
}

func (d *jsonDoc) entryKey(e jsonEntry) string {
	if e.keyLen&jsonEntryEscaped != 0 {
		return d.unescaped[e.keyStart]
	}
	return d.raw[e.keyStart : e.keyStart+e.keyLen]
}

func (d *jsonDoc) lookupObject(nodeIdx int32, key string) (int32, bool) {
	n := d.nodes[nodeIdx]
	if n.kind != jsonObject || n.length == 0 {
		return -1, false
	}
	if n.length <= 16 {
		end := int(n.start + n.length)
		for i := end - 1; i >= int(n.start); i-- {
			if d.entryKey(d.entries[i]) == key {
				return d.entries[i].val, true
			}
		}
		return -1, false
	}
	if d.objIndex == nil {
		d.objIndex = make(map[int32]map[string]int32)
	}
	m := d.objIndex[nodeIdx]
	if m == nil {
		m = make(map[string]int32, n.length)
		end := int(n.start + n.length)
		for i := int(n.start); i < end; i++ {
			e := d.entries[i]
			m[d.entryKey(e)] = e.val
		}
		d.objIndex[nodeIdx] = m
	}
	v, ok := m[key]
	return v, ok
}

func (d *jsonDoc) toAny(idx int32) any {
	n := d.nodes[idx]
	switch n.kind {
	case jsonNull:
		return nil
	case jsonBool:
		return n.flag
	case jsonNumber:
		return json.Number(d.raw[n.start : n.start+n.length])
	case jsonString:
		return d.nodeString(n)
	case jsonArray:
		out := make([]any, n.length)
		base := int(n.start)
		for i := range int(n.length) {
			out[i] = d.toAny(d.elems[base+i])
		}
		return out
	case jsonObject:
		out := make(map[string]any, n.length)
		base := int(n.start)
		for i := range int(n.length) {
			e := d.entries[base+i]
			out[d.entryKey(e)] = d.toAny(e.val)
		}
		return out
	default:
		return nil
	}
}

func (d *jsonDoc) asAny() any {
	if !d.anyReady {
		d.anyRoot = d.toAny(0)
		d.anyReady = true
	}
	return d.anyRoot
}

func (d *jsonDoc) nodeText(idx int32) (string, error) {
	n := d.nodes[idx]
	switch n.kind {
	case jsonString:
		s := d.nodeString(n)
		if len(s) > maxPreprocessBytes {
			return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
		}
		return s, nil
	case jsonNumber:
		s := d.raw[n.start : n.start+n.length]
		if len(s) > maxPreprocessBytes {
			return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
		}
		return s, nil
	case jsonBool:
		if n.flag {
			return "true", nil
		}
		return "false", nil
	case jsonNull:
		return "null", nil
	default:
		return jsonText(d.toAny(idx))
	}
}

type jsonDocParser struct {
	doc        jsonDoc
	pos        int
	depth      int
	entryStack []jsonEntry
	elemStack  []int32
}

func parseJSONDoc(raw string) (*jsonDoc, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("unexpected end of JSON input")
	}
	if uint64(len(raw)) >= uint64(jsonEntryEscaped) {
		return nil, fmt.Errorf("JSON document exceeds maximum size")
	}
	estNodes := min(max(8, len(raw)/16), 32768)
	estEntries := min(max(8, len(raw)/32), 32768)
	estElems := min(max(8, len(raw)/64), 16384)
	p := jsonDocParser{
		doc: jsonDoc{
			raw:     raw,
			nodes:   make([]jsonNode, 0, estNodes),
			entries: make([]jsonEntry, 0, estEntries),
			elems:   make([]int32, 0, estElems),
		},
		entryStack: make([]jsonEntry, 0, 64),
		elemStack:  make([]int32, 0, 64),
	}
	p.skipSpace()
	if _, err := p.parseValue(); err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos != len(raw) {
		return nil, fmt.Errorf("JSON contains trailing data")
	}
	return &p.doc, nil
}

func (p *jsonDocParser) skipSpace() {
	s := p.doc.raw
	i := p.pos
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		break
	}
	p.pos = i
}

func (p *jsonDocParser) parseString() (start, length, unescIdx uint32, escaped bool, err error) {
	s := p.doc.raw
	if p.pos >= len(s) || s[p.pos] != '"' {
		return 0, 0, 0, false, fmt.Errorf("invalid character looking for beginning of string")
	}
	quoteStart := p.pos
	i := quoteStart + 1
	hasEscape := false
	hasHigh := false
	for i < len(s) {
		c := s[i]
		if c >= 0x20 && c < utf8.RuneSelf && c != '"' && c != '\\' {
			i++
			continue
		}
		if c == '"' {
			p.pos = i + 1
			if !hasEscape && (!hasHigh || utf8.ValidString(s[quoteStart+1:i])) {
				return uint32(quoteStart + 1), uint32(i - quoteStart - 1), 0, false, nil
			}
			var decoded string
			if uErr := json.Unmarshal([]byte(s[quoteStart:i+1]), &decoded); uErr != nil {
				return 0, 0, 0, false, uErr
			}
			idx := uint32(len(p.doc.unescaped))
			p.doc.unescaped = append(p.doc.unescaped, decoded)
			return 0, 0, idx, true, nil
		}
		if c == '\\' {
			hasEscape = true
			i += 2
			continue
		}
		if c < 0x20 {
			return 0, 0, 0, false, fmt.Errorf("invalid control character in string literal")
		}
		hasHigh = true
		i++
	}
	return 0, 0, 0, false, fmt.Errorf("unexpected end of JSON input")
}

func (p *jsonDocParser) parseNumber() (uint32, uint32, error) {
	s := p.doc.raw
	start := p.pos
	i := start
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) {
		return 0, 0, fmt.Errorf("invalid JSON number")
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return 0, 0, fmt.Errorf("invalid character in number")
	}
	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == fracStart {
			return 0, 0, fmt.Errorf("invalid JSON number")
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		expStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == expStart {
			return 0, 0, fmt.Errorf("invalid JSON number")
		}
	}
	p.pos = i
	return uint32(start), uint32(i - start), nil
}

func (p *jsonDocParser) parseValue() (int32, error) {
	p.skipSpace()
	s := p.doc.raw
	if p.pos >= len(s) {
		return -1, fmt.Errorf("unexpected end of JSON input")
	}
	switch s[p.pos] {
	case '{':
		p.depth++
		if p.depth > maxJSONNestingDepth {
			return -1, fmt.Errorf("exceeded max JSON depth")
		}
		idx := int32(len(p.doc.nodes))
		p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonObject})
		p.pos++
		p.skipSpace()
		if p.pos < len(s) && s[p.pos] == '}' {
			p.pos++
			p.depth--
			return idx, nil
		}
		mark := len(p.entryStack)
		for {
			p.skipSpace()
			ks, kl, ki, kesc, err := p.parseString()
			if err != nil {
				return -1, err
			}
			p.skipSpace()
			if p.pos >= len(s) || s[p.pos] != ':' {
				return -1, fmt.Errorf("expected ':' after object key")
			}
			p.pos++
			valIdx, err := p.parseValue()
			if err != nil {
				return -1, err
			}
			var entry jsonEntry
			if kesc {
				entry = jsonEntry{keyStart: ki, keyLen: jsonEntryEscaped, val: valIdx}
			} else {
				entry = jsonEntry{keyStart: ks, keyLen: kl, val: valIdx}
			}
			p.entryStack = append(p.entryStack, entry)
			p.skipSpace()
			if p.pos >= len(s) {
				return -1, fmt.Errorf("unexpected end of JSON input")
			}
			if s[p.pos] == '}' {
				p.pos++
				break
			}
			if s[p.pos] != ',' {
				return -1, fmt.Errorf("expected ',' or '}' in object")
			}
			p.pos++
		}
		p.depth--
		count := len(p.entryStack) - mark
		base := uint32(len(p.doc.entries))
		p.doc.entries = append(p.doc.entries, p.entryStack[mark:]...)
		p.entryStack = p.entryStack[:mark]
		p.doc.nodes[idx].start = base
		p.doc.nodes[idx].length = uint32(count)
		return idx, nil

	case '[':
		p.depth++
		if p.depth > maxJSONNestingDepth {
			return -1, fmt.Errorf("exceeded max JSON depth")
		}
		idx := int32(len(p.doc.nodes))
		p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonArray})
		p.pos++
		p.skipSpace()
		if p.pos < len(s) && s[p.pos] == ']' {
			p.pos++
			p.depth--
			return idx, nil
		}
		mark := len(p.elemStack)
		for {
			elemIdx, err := p.parseValue()
			if err != nil {
				return -1, err
			}
			p.elemStack = append(p.elemStack, elemIdx)
			p.skipSpace()
			if p.pos >= len(s) {
				return -1, fmt.Errorf("unexpected end of JSON input")
			}
			if s[p.pos] == ']' {
				p.pos++
				break
			}
			if s[p.pos] != ',' {
				return -1, fmt.Errorf("expected ',' or ']' in array")
			}
			p.pos++
		}
		p.depth--
		count := len(p.elemStack) - mark
		base := uint32(len(p.doc.elems))
		p.doc.elems = append(p.doc.elems, p.elemStack[mark:]...)
		p.elemStack = p.elemStack[:mark]
		p.doc.nodes[idx].start = base
		p.doc.nodes[idx].length = uint32(count)
		return idx, nil

	case '"':
		st, ln, ui, esc, err := p.parseString()
		if err != nil {
			return -1, err
		}
		idx := int32(len(p.doc.nodes))
		p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonString, flag: esc, start: st, length: ln, valIdx: ui})
		return idx, nil

	case 't':
		if p.pos+4 <= len(s) && s[p.pos:p.pos+4] == "true" {
			p.pos += 4
			idx := int32(len(p.doc.nodes))
			p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonBool, flag: true})
			return idx, nil
		}
		return -1, fmt.Errorf("invalid JSON literal")

	case 'f':
		if p.pos+5 <= len(s) && s[p.pos:p.pos+5] == "false" {
			p.pos += 5
			idx := int32(len(p.doc.nodes))
			p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonBool, flag: false})
			return idx, nil
		}
		return -1, fmt.Errorf("invalid JSON literal")

	case 'n':
		if p.pos+4 <= len(s) && s[p.pos:p.pos+4] == "null" {
			p.pos += 4
			idx := int32(len(p.doc.nodes))
			p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonNull})
			return idx, nil
		}
		return -1, fmt.Errorf("invalid JSON literal")

	default:
		st, ln, err := p.parseNumber()
		if err != nil {
			return -1, err
		}
		idx := int32(len(p.doc.nodes))
		p.doc.nodes = append(p.doc.nodes, jsonNode{kind: jsonNumber, start: st, length: ln})
		return idx, nil
	}
}

func fastMissResult(kind jsonPathFastKind) (string, error) {
	switch kind {
	case jsonPathFastLength:
		return "0", nil
	case jsonPathFastFirst:
		return "", fmt.Errorf("JSONPath function has no values")
	case jsonPathFastSuffix:
		return "", fmt.Errorf("invalid JSONPath name suffix")
	default:
		return "", errJSONPathNoMatch
	}
}

// selectedJSONDocText evaluates a JSONPath directly over the arena DOM for
// definite paths (and simple trailing functions like .length()/.first() or ~),
// falling back to the general evaluator only for indefinite/filter/recursive paths.
func selectedJSONDocText(doc *jsonDoc, path string) (string, error) {
	compiled, err := cachedJSONPath(path, false)
	if err != nil {
		return "", err
	}
	return selectedJSONDocTextCompiled(doc, compiled)
}

func selectedJSONDocTextCompiled(doc *jsonDoc, compiled compiledJSONPath) (string, error) {
	if compiled.fastKind == jsonPathFastNone {
		root := doc.asAny()
		v, found, err := runJSONPath(root, root, compiled.steps)
		if err != nil {
			return "", err
		}
		if !found {
			return "", errJSONPathNoMatch
		}
		return jsonText(v)
	}
	cur := int32(0)
	lastName := ""
	for i := range compiled.prefixLen {
		sel := compiled.steps[i]
		node := doc.nodes[cur]
		if len(sel.names) == 1 {
			if node.kind != jsonObject {
				return fastMissResult(compiled.fastKind)
			}
			next, ok := doc.lookupObject(cur, sel.names[0])
			if !ok {
				return fastMissResult(compiled.fastKind)
			}
			cur = next
			lastName = sel.names[0]
		} else {
			if node.kind != jsonArray {
				return fastMissResult(compiled.fastKind)
			}
			idx := sel.indexes[0]
			if idx < 0 {
				idx += int(node.length)
			}
			if idx < 0 || idx >= int(node.length) {
				return fastMissResult(compiled.fastKind)
			}
			cur = doc.elems[int(node.start)+idx]
			lastName = strconv.Itoa(idx)
		}
	}
	switch compiled.fastKind {
	case jsonPathFastDefinite:
		return doc.nodeText(cur)
	case jsonPathFastSuffix:
		return lastName, nil
	case jsonPathFastLength:
		node := doc.nodes[cur]
		if node.kind != jsonArray {
			return "", fmt.Errorf("JSONPath function expects an array")
		}
		return strconv.Itoa(int(node.length)), nil
	case jsonPathFastFirst:
		node := doc.nodes[cur]
		if node.kind != jsonArray {
			return "", fmt.Errorf("JSONPath function expects an array")
		}
		if node.length == 0 {
			return "", fmt.Errorf("JSONPath function has no values")
		}
		return doc.nodeText(doc.elems[node.start])
	}
	return "", errJSONPathNoMatch
}

// streamJSONPath validates the full RFC-8259 JSON document in a single zero-DOM
// pass while extracting the result of a definite (non-negative index) JSONPath.
func streamJSONPath(raw string, compiled compiledJSONPath) (string, error) {
	if len(raw) == 0 {
		return "", fmt.Errorf("unexpected end of JSON input")
	}
	s := jsonStreamExtractor{
		raw:      raw,
		compiled: compiled,
	}
	s.skipSpace()
	if err := s.walkMatch(0, ""); err != nil {
		return "", err
	}
	s.skipSpace()
	if s.pos != len(raw) {
		return "", fmt.Errorf("JSON contains trailing data")
	}
	if !s.found {
		return fastMissResult(compiled.fastKind)
	}
	if s.matchErr != nil {
		return "", s.matchErr
	}
	if s.isComposite {
		root, err := decodeJSON(raw[s.compStart:s.compEnd])
		if err != nil {
			return "", err
		}
		return jsonText(root)
	}
	if len(s.result) > maxPreprocessBytes {
		return "", fmt.Errorf("JSONPath output exceeds 32 MiB")
	}
	return s.result, nil
}

type jsonStreamExtractor struct {
	raw         string
	pos         int
	depth       int
	compiled    compiledJSONPath
	found       bool
	isComposite bool
	compStart   int
	compEnd     int
	result      string
	matchErr    error
}

func (s *jsonStreamExtractor) skipSpace() {
	raw := s.raw
	i := s.pos
	for i < len(raw) {
		c := raw[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		break
	}
	s.pos = i
}

func (s *jsonStreamExtractor) scanString(needValue bool) (string, error) {
	raw := s.raw
	if s.pos >= len(raw) || raw[s.pos] != '"' {
		return "", fmt.Errorf("invalid character looking for beginning of string")
	}
	quoteStart := s.pos
	i := quoteStart + 1
	hasEscape := false
	hasHigh := false
	for i < len(raw) {
		c := raw[i]
		if c >= 0x20 && c < utf8.RuneSelf && c != '"' && c != '\\' {
			i++
			continue
		}
		if c == '"' {
			s.pos = i + 1
			if !hasEscape {
				if hasHigh && !utf8.ValidString(raw[quoteStart+1:i]) {
					// Go's encoding/json replaces invalid UTF-8 bytes with U+FFFD.
					if needValue {
						var decoded string
						if err := json.Unmarshal([]byte(raw[quoteStart:i+1]), &decoded); err != nil {
							return "", err
						}
						return decoded, nil
					}
					return "", nil
				}
				if needValue {
					return raw[quoteStart+1 : i], nil
				}
				return "", nil
			}
			var decoded string
			if err := json.Unmarshal([]byte(raw[quoteStart:i+1]), &decoded); err != nil {
				return "", err
			}
			return decoded, nil
		}
		if c == '\\' {
			hasEscape = true
			i += 2
			continue
		}
		if c < 0x20 {
			return "", fmt.Errorf("invalid control character in string literal")
		}
		hasHigh = true
		i++
	}
	return "", fmt.Errorf("unexpected end of JSON input")
}

func (s *jsonStreamExtractor) scanNumber() (int, int, error) {
	raw := s.raw
	start := s.pos
	i := start
	if i < len(raw) && raw[i] == '-' {
		i++
	}
	if i >= len(raw) {
		return 0, 0, fmt.Errorf("invalid JSON number")
	}
	if raw[i] == '0' {
		i++
	} else if raw[i] >= '1' && raw[i] <= '9' {
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	} else {
		return 0, 0, fmt.Errorf("invalid character in number")
	}
	if i < len(raw) && raw[i] == '.' {
		i++
		fracStart := i
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
		if i == fracStart {
			return 0, 0, fmt.Errorf("invalid JSON number")
		}
	}
	if i < len(raw) && (raw[i] == 'e' || raw[i] == 'E') {
		i++
		if i < len(raw) && (raw[i] == '+' || raw[i] == '-') {
			i++
		}
		expStart := i
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
		if i == expStart {
			return 0, 0, fmt.Errorf("invalid JSON number")
		}
	}
	s.pos = i
	return start, i, nil
}

func (s *jsonStreamExtractor) skipValue() error {
	s.skipSpace()
	raw := s.raw
	if s.pos >= len(raw) {
		return fmt.Errorf("unexpected end of JSON input")
	}
	switch raw[s.pos] {
	case '{':
		s.depth++
		if s.depth > maxJSONNestingDepth {
			return fmt.Errorf("exceeded max JSON depth")
		}
		s.pos++
		s.skipSpace()
		if s.pos < len(raw) && raw[s.pos] == '}' {
			s.pos++
			s.depth--
			return nil
		}
		for {
			s.skipSpace()
			if _, err := s.scanString(false); err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(raw) || raw[s.pos] != ':' {
				return fmt.Errorf("expected ':' after object key")
			}
			s.pos++
			if err := s.skipValue(); err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(raw) {
				return fmt.Errorf("unexpected end of JSON input")
			}
			if raw[s.pos] == '}' {
				s.pos++
				s.depth--
				return nil
			}
			if raw[s.pos] != ',' {
				return fmt.Errorf("expected ',' or '}' in object")
			}
			s.pos++
		}
	case '[':
		s.depth++
		if s.depth > maxJSONNestingDepth {
			return fmt.Errorf("exceeded max JSON depth")
		}
		s.pos++
		s.skipSpace()
		if s.pos < len(raw) && raw[s.pos] == ']' {
			s.pos++
			s.depth--
			return nil
		}
		for {
			if err := s.skipValue(); err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(raw) {
				return fmt.Errorf("unexpected end of JSON input")
			}
			if raw[s.pos] == ']' {
				s.pos++
				s.depth--
				return nil
			}
			if raw[s.pos] != ',' {
				return fmt.Errorf("expected ',' or ']' in array")
			}
			s.pos++
		}
	case '"':
		_, err := s.scanString(false)
		return err
	case 't':
		if s.pos+4 <= len(raw) && raw[s.pos:s.pos+4] == "true" {
			s.pos += 4
			return nil
		}
		return fmt.Errorf("invalid JSON literal")
	case 'f':
		if s.pos+5 <= len(raw) && raw[s.pos:s.pos+5] == "false" {
			s.pos += 5
			return nil
		}
		return fmt.Errorf("invalid JSON literal")
	case 'n':
		if s.pos+4 <= len(raw) && raw[s.pos:s.pos+4] == "null" {
			s.pos += 4
			return nil
		}
		return fmt.Errorf("invalid JSON literal")
	default:
		_, _, err := s.scanNumber()
		return err
	}
}

func (s *jsonStreamExtractor) captureValue() error {
	s.skipSpace()
	raw := s.raw
	if s.pos >= len(raw) {
		return fmt.Errorf("unexpected end of JSON input")
	}
	switch raw[s.pos] {
	case '"':
		v, err := s.scanString(true)
		if err != nil {
			return err
		}
		s.found = true
		s.isComposite = false
		s.result = v
		s.matchErr = nil
		return nil
	case 't':
		if s.pos+4 <= len(raw) && raw[s.pos:s.pos+4] == "true" {
			s.pos += 4
			s.found = true
			s.isComposite = false
			s.result = "true"
			s.matchErr = nil
			return nil
		}
		return fmt.Errorf("invalid JSON literal")
	case 'f':
		if s.pos+5 <= len(raw) && raw[s.pos:s.pos+5] == "false" {
			s.pos += 5
			s.found = true
			s.isComposite = false
			s.result = "false"
			s.matchErr = nil
			return nil
		}
		return fmt.Errorf("invalid JSON literal")
	case 'n':
		if s.pos+4 <= len(raw) && raw[s.pos:s.pos+4] == "null" {
			s.pos += 4
			s.found = true
			s.isComposite = false
			s.result = "null"
			s.matchErr = nil
			return nil
		}
		return fmt.Errorf("invalid JSON literal")
	case '{', '[':
		start := s.pos
		if err := s.skipValue(); err != nil {
			return err
		}
		s.found = true
		s.isComposite = true
		s.compStart = start
		s.compEnd = s.pos
		s.matchErr = nil
		return nil
	default:
		start, end, err := s.scanNumber()
		if err != nil {
			return err
		}
		s.found = true
		s.isComposite = false
		s.result = raw[start:end]
		s.matchErr = nil
		return nil
	}
}

func (s *jsonStreamExtractor) walkMatch(stepIdx int, lastName string) error {
	s.skipSpace()
	raw := s.raw
	if s.pos >= len(raw) {
		return fmt.Errorf("unexpected end of JSON input")
	}
	if stepIdx == s.compiled.prefixLen {
		switch s.compiled.fastKind {
		case jsonPathFastDefinite:
			return s.captureValue()
		case jsonPathFastSuffix:
			if err := s.skipValue(); err != nil {
				return err
			}
			s.found = true
			s.isComposite = false
			s.result = lastName
			s.matchErr = nil
			return nil
		case jsonPathFastLength:
			if raw[s.pos] != '[' {
				if err := s.skipValue(); err != nil {
					return err
				}
				s.found = true
				s.isComposite = false
				s.matchErr = fmt.Errorf("JSONPath function expects an array")
				return nil
			}
			s.depth++
			if s.depth > maxJSONNestingDepth {
				return fmt.Errorf("exceeded max JSON depth")
			}
			s.pos++
			s.skipSpace()
			count := 0
			if s.pos < len(raw) && raw[s.pos] == ']' {
				s.pos++
			} else {
				for {
					if err := s.skipValue(); err != nil {
						return err
					}
					count++
					s.skipSpace()
					if s.pos >= len(raw) {
						return fmt.Errorf("unexpected end of JSON input")
					}
					if raw[s.pos] == ']' {
						s.pos++
						break
					}
					if raw[s.pos] != ',' {
						return fmt.Errorf("expected ',' or ']' in array")
					}
					s.pos++
				}
			}
			s.depth--
			s.found = true
			s.isComposite = false
			s.result = strconv.Itoa(count)
			s.matchErr = nil
			return nil
		case jsonPathFastFirst:
			if raw[s.pos] != '[' {
				if err := s.skipValue(); err != nil {
					return err
				}
				s.found = true
				s.isComposite = false
				s.matchErr = fmt.Errorf("JSONPath function expects an array")
				return nil
			}
			s.depth++
			if s.depth > maxJSONNestingDepth {
				return fmt.Errorf("exceeded max JSON depth")
			}
			s.pos++
			s.skipSpace()
			if s.pos < len(raw) && raw[s.pos] == ']' {
				s.pos++
				s.depth--
				s.found = true
				s.isComposite = false
				s.matchErr = fmt.Errorf("JSONPath function has no values")
				return nil
			}
			if err := s.captureValue(); err != nil {
				return err
			}
			for {
				s.skipSpace()
				if s.pos >= len(raw) {
					return fmt.Errorf("unexpected end of JSON input")
				}
				if raw[s.pos] == ']' {
					s.pos++
					break
				}
				if raw[s.pos] != ',' {
					return fmt.Errorf("expected ',' or ']' in array")
				}
				s.pos++
				if err := s.skipValue(); err != nil {
					return err
				}
			}
			s.depth--
			return nil
		}
	}

	sel := s.compiled.steps[stepIdx]
	if len(sel.names) == 1 {
		if raw[s.pos] != '{' {
			return s.skipValue()
		}
		target := sel.names[0]
		s.depth++
		if s.depth > maxJSONNestingDepth {
			return fmt.Errorf("exceeded max JSON depth")
		}
		s.pos++
		s.skipSpace()
		if s.pos < len(raw) && raw[s.pos] == '}' {
			s.pos++
			s.depth--
			return nil
		}
		for {
			s.skipSpace()
			key, err := s.scanString(true)
			if err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(raw) || raw[s.pos] != ':' {
				return fmt.Errorf("expected ':' after object key")
			}
			s.pos++
			if key == target {
				// Last duplicate key wins, matching encoding/json and jsonDoc.
				s.found = false
				s.isComposite = false
				s.result = ""
				s.matchErr = nil
				if err := s.walkMatch(stepIdx+1, target); err != nil {
					return err
				}
			} else {
				if err := s.skipValue(); err != nil {
					return err
				}
			}
			s.skipSpace()
			if s.pos >= len(raw) {
				return fmt.Errorf("unexpected end of JSON input")
			}
			if raw[s.pos] == '}' {
				s.pos++
				s.depth--
				return nil
			}
			if raw[s.pos] != ',' {
				return fmt.Errorf("expected ',' or '}' in object")
			}
			s.pos++
		}
	}

	// Non-negative array index step.
	if raw[s.pos] != '[' {
		return s.skipValue()
	}
	targetIdx := sel.indexes[0]
	s.depth++
	if s.depth > maxJSONNestingDepth {
		return fmt.Errorf("exceeded max JSON depth")
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(raw) && raw[s.pos] == ']' {
		s.pos++
		s.depth--
		return nil
	}
	for idx := 0; ; idx++ {
		if idx == targetIdx {
			nextName := ""
			if s.compiled.fastKind == jsonPathFastSuffix && stepIdx+1 == s.compiled.prefixLen {
				nextName = strconv.Itoa(idx)
			}
			if err := s.walkMatch(stepIdx+1, nextName); err != nil {
				return err
			}
		} else {
			if err := s.skipValue(); err != nil {
				return err
			}
		}
		s.skipSpace()
		if s.pos >= len(raw) {
			return fmt.Errorf("unexpected end of JSON input")
		}
		if raw[s.pos] == ']' {
			s.pos++
			s.depth--
			return nil
		}
		if raw[s.pos] != ',' {
			return fmt.Errorf("expected ',' or ']' in array")
		}
		s.pos++
	}
}

func (d *jsonDoc) objectKeysSorted(idx int32) ([]string, map[string]int32) {
	n := d.nodes[idx]
	m := make(map[string]int32, n.length)
	base := int(n.start)
	for i := range int(n.length) {
		e := d.entries[base+i]
		m[d.entryKey(e)] = e.val
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys, m
}
