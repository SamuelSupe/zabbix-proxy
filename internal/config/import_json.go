package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unsafe"
)

type exportDocument struct {
	Export export `yaml:"zabbix_export"`
}

type exportStructField struct {
	index int
	name  string
}

type exportStructInfo struct {
	fields        []exportStructField
	byName        map[string]int // yaml tag -> index into fields slice
	metaField     int
	isOverrideOp  bool
	typicalFields int
}

var (
	exportStructCache     sync.Map
	exportSNMPDetailsType = reflect.TypeFor[exportSNMPDetails]()
	exportType            = reflect.TypeFor[export]()
	exportHostType        = reflect.TypeFor[exportHost]()
	exportItemType        = reflect.TypeFor[exportItem]()
	exportTriggerType     = reflect.TypeFor[exportTrigger]()
	exportMacroType       = reflect.TypeFor[exportMacro]()
	tagType               = reflect.TypeFor[Tag]()
)

func getExportStructInfo(t reflect.Type) *exportStructInfo {
	if cached, ok := exportStructCache.Load(t); ok {
		return cached.(*exportStructInfo)
	}
	info := &exportStructInfo{
		byName:       make(map[string]int, t.NumField()),
		metaField:    -1,
		isOverrideOp: t == reflect.TypeFor[OverrideOperation](),
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Name == "Meta" && f.Type == reflect.TypeFor[*Metadata]() {
			info.metaField = i
		}
		tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if tag != "" && tag != "-" {
			pos := len(info.fields)
			info.fields = append(info.fields, exportStructField{index: i, name: tag})
			info.byName[tag] = pos
		}
	}
	info.typicalFields = min(len(info.fields), 8)
	if info.typicalFields < 4 {
		info.typicalFields = 4
	}
	exportStructCache.Store(t, info)
	return info
}

type exportPathFrame struct {
	field string
	index int // >= 0 for slice element
}

type deferredFlatAction struct {
	key        string
	line       int
	start, end int
}

type jsonExportScanner struct {
	data      []byte
	pos       int
	line      int
	remaining int
	issues    []Diagnostic
	path      []exportPathFrame
	locSlab   []Location
	metaSlab  []Metadata
	strSlab   []byte
}

func (s *jsonExportScanner) allocLoc(line int) []Location {
	if len(s.locSlab) == cap(s.locSlab) {
		s.locSlab = make([]Location, 0, 256)
	}
	idx := len(s.locSlab)
	s.locSlab = append(s.locSlab, Location{Line: line})
	return s.locSlab[idx : idx+1 : idx+1]
}

func (s *jsonExportScanner) allocMeta(capHint int) *Metadata {
	if len(s.metaSlab) == cap(s.metaSlab) {
		s.metaSlab = make([]Metadata, 0, 128)
	}
	idx := len(s.metaSlab)
	s.metaSlab = append(s.metaSlab, Metadata{Fields: make(map[string][]Location, capHint)})
	return &s.metaSlab[idx]
}

func (s *jsonExportScanner) internBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) > 4096 {
		return string(raw)
	}
	if len(s.strSlab)+len(raw) > cap(s.strSlab) {
		s.strSlab = make([]byte, 0, 16384)
	}
	start := len(s.strSlab)
	s.strSlab = append(s.strSlab, raw...)
	return unsafe.String(&s.strSlab[start], len(raw))
}

func (s *jsonExportScanner) formatPath(extra string) string {
	var b strings.Builder
	for _, f := range s.path {
		if f.index >= 0 {
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(f.index))
			b.WriteByte(']')
		} else {
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(f.field)
		}
	}
	if extra != "" {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(extra)
	}
	return b.String()
}

func (s *jsonExportScanner) skipSpace() {
	b := s.data
	p := s.pos
	line := s.line
	for p < len(b) {
		switch b[p] {
		case ' ', '\t', '\r':
			p++
		case '\n':
			p++
			line++
		default:
			s.pos = p
			s.line = line
			return
		}
	}
	s.pos = p
	s.line = line
}

func (s *jsonExportScanner) charge(depth int) error {
	s.remaining--
	if depth > maxSourceDepth || s.remaining < 0 {
		return fmt.Errorf("JSON export exceeds the maximum nesting or node count")
	}
	return nil
}

// scanStringRaw parses a JSON string starting at s.data[s.pos] == '"'.
// If escaped is false, raw is the unquoted UTF-8 slice directly inside s.data
// (zero allocation); if escaped is true, unescaped holds the decoded string.
func (s *jsonExportScanner) scanStringRaw() (raw []byte, unescaped string, escaped bool, err error) {
	b := s.data
	if s.pos >= len(b) || b[s.pos] != '"' {
		return nil, "", false, fmt.Errorf("line %d: expected JSON string", s.line)
	}
	quoteStart := s.pos
	p := quoteStart + 1
	hasEscape := false
	for p < len(b) {
		c := b[p]
		if c == '"' {
			s.pos = p + 1
			if !hasEscape {
				return b[quoteStart+1 : p], "", false, nil
			}
			if uErr := json.Unmarshal(b[quoteStart:p+1], &unescaped); uErr != nil {
				return nil, "", false, fmt.Errorf("line %d: %w", s.line, uErr)
			}
			return nil, unescaped, true, nil
		}
		if c == '\\' {
			hasEscape = true
			p += 2
			continue
		}
		if c < 0x20 {
			return nil, "", false, fmt.Errorf("line %d: invalid control character in JSON string", s.line)
		}
		p++
	}
	return nil, "", false, fmt.Errorf("line %d: unterminated JSON string", s.line)
}

func (s *jsonExportScanner) scanString() (string, error) {
	raw, unescaped, escaped, err := s.scanStringRaw()
	if err != nil {
		return "", err
	}
	if escaped {
		return unescaped, nil
	}
	return s.internBytes(raw), nil
}

func (s *jsonExportScanner) scanNumber() ([]byte, error) {
	b := s.data
	start := s.pos
	p := start
	if p < len(b) && b[p] == '-' {
		p++
	}
	if p >= len(b) {
		return nil, fmt.Errorf("line %d: invalid JSON number", s.line)
	}
	if b[p] == '0' {
		p++
	} else if b[p] >= '1' && b[p] <= '9' {
		for p < len(b) && b[p] >= '0' && b[p] <= '9' {
			p++
		}
	} else {
		return nil, fmt.Errorf("line %d: invalid JSON number", s.line)
	}
	if p < len(b) && b[p] == '.' {
		p++
		fracStart := p
		for p < len(b) && b[p] >= '0' && b[p] <= '9' {
			p++
		}
		if p == fracStart {
			return nil, fmt.Errorf("line %d: invalid JSON number", s.line)
		}
	}
	if p < len(b) && (b[p] == 'e' || b[p] == 'E') {
		p++
		if p < len(b) && (b[p] == '+' || b[p] == '-') {
			p++
		}
		expStart := p
		for p < len(b) && b[p] >= '0' && b[p] <= '9' {
			p++
		}
		if p == expStart {
			return nil, fmt.Errorf("line %d: invalid JSON number", s.line)
		}
	}
	s.pos = p
	return b[start:p], nil
}

func (s *jsonExportScanner) consumeLiteral(lit string) bool {
	if s.pos+len(lit) <= len(s.data) && string(s.data[s.pos:s.pos+len(lit)]) == lit {
		s.pos += len(lit)
		return true
	}
	return false
}

// skipEmptyArray consumes "[]" (allowing whitespace inside). Returns false if
// s.data[s.pos] is not '[' or the array is non-empty (leaving s.pos unchanged on
// non-'['; on non-empty '[' returns an error).
func (s *jsonExportScanner) consumeEmptyArray(typeName string) error {
	s.pos++ // consume '['
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		return nil
	}
	return fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), typeName)
}

// skipValue validates syntax, depth, node budget, and duplicate object keys
// inside skipped metadata or unmodelled fields.
func (s *jsonExportScanner) skipValue(depth int) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	switch s.data[s.pos] {
	case '{':
		s.pos++
		s.skipSpace()
		if s.pos < len(s.data) && s.data[s.pos] == '}' {
			s.pos++
			return nil
		}
		var seen map[string]bool
		var firstKey string
		keyCount := 0
		for {
			s.skipSpace()
			keyLine := s.line
			key, err := s.scanString()
			if err != nil {
				return err
			}
			if keyCount == 0 {
				firstKey = key
			} else if keyCount == 1 {
				if key == firstKey {
					return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, key)
				}
				seen = map[string]bool{firstKey: true, key: true}
			} else {
				if seen[key] {
					return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, key)
				}
				seen[key] = true
			}
			keyCount++
			s.remaining--
			s.skipSpace()
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return fmt.Errorf("line %d: expected ':' after JSON object key", s.line)
			}
			s.pos++
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(s.data) {
				return fmt.Errorf("line %d: unexpected end of JSON object", s.line)
			}
			if s.data[s.pos] == '}' {
				s.pos++
				return nil
			}
			if s.data[s.pos] != ',' {
				return fmt.Errorf("line %d: expected ',' or '}' in JSON object", s.line)
			}
			s.pos++
		}
	case '[':
		s.pos++
		s.skipSpace()
		if s.pos < len(s.data) && s.data[s.pos] == ']' {
			s.pos++
			return nil
		}
		for {
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(s.data) {
				return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
			}
			if s.data[s.pos] == ']' {
				s.pos++
				return nil
			}
			if s.data[s.pos] != ',' {
				return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
			}
			s.pos++
		}
	case '"':
		_, _, _, err := s.scanStringRaw()
		return err
	case 't':
		if !s.consumeLiteral("true") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	case 'f':
		if !s.consumeLiteral("false") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	case 'n':
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	default:
		_, err := s.scanNumber()
		return err
	}
}

// Use the export's YAML schema for both formats, including numeric enum values
// and field presence. JSON needs neither YAML nodes nor scalar resolution.
func decodeJSONExport(b []byte) (export, error) {
	s := jsonExportScanner{
		data:      b,
		line:      1,
		remaining: maxSourceNodes,
		path:      make([]exportPathFrame, 0, 16),
	}
	var doc exportDocument
	if err := s.decodeExportDoc(&doc); err != nil {
		return export{}, err
	}
	s.skipSpace()
	if s.pos != len(s.data) {
		return export{}, fmt.Errorf("line %d: unexpected trailing JSON content", s.line)
	}
	if len(s.issues) != 0 {
		return doc.Export, &importAuditError{Issues: s.issues}
	}
	return doc.Export, nil
}

func (s *jsonExportScanner) beginObject(depth int, typeName string) (open bool, err error) {
	if err := s.charge(depth); err != nil {
		return false, err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return false, fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return false, fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return false, nil
	}
	if s.data[s.pos] != '{' {
		return false, fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), typeName)
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return false, nil
	}
	return true, nil
}

func (s *jsonExportScanner) finishObjectField() (done bool, err error) {
	s.skipSpace()
	if s.pos >= len(s.data) {
		return false, fmt.Errorf("line %d: unexpected end of JSON object", s.line)
	}
	if s.data[s.pos] == '}' {
		s.pos++
		return true, nil
	}
	if s.data[s.pos] != ',' {
		return false, fmt.Errorf("line %d: expected ',' or '}' in JSON object", s.line)
	}
	s.pos++
	return false, nil
}

func (s *jsonExportScanner) consumeColon() error {
	s.remaining--
	s.skipSpace()
	if s.pos >= len(s.data) || s.data[s.pos] != ':' {
		return fmt.Errorf("line %d: expected ':' after JSON object key", s.line)
	}
	s.pos++
	s.skipSpace()
	return nil
}

func (s *jsonExportScanner) markSeen(bit uint64, seenMask *uint64, keyLine int, keyStr string) error {
	if *seenMask&bit != 0 {
		return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, keyStr)
	}
	*seenMask |= bit
	return nil
}

func (s *jsonExportScanner) markSeenExtra(seenExtra *map[string]bool, keyLine int, keyStr string) error {
	if *seenExtra == nil {
		*seenExtra = map[string]bool{keyStr: true}
		return nil
	}
	if (*seenExtra)[keyStr] {
		return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, keyStr)
	}
	(*seenExtra)[keyStr] = true
	return nil
}

func (s *jsonExportScanner) decodeStringScalar(dst *string, depth int) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	switch s.data[s.pos] {
	case 'n':
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	case '"':
		v, err := s.scanString()
		if err != nil {
			return err
		}
		*dst = v
		return nil
	case 't':
		if s.consumeLiteral("true") {
			*dst = "true"
			return nil
		}
		return fmt.Errorf("line %d: invalid JSON literal", s.line)
	case 'f':
		if s.consumeLiteral("false") {
			*dst = "false"
			return nil
		}
		return fmt.Errorf("line %d: invalid JSON literal", s.line)
	case '{', '[':
		return fmt.Errorf("%s: invalid JSON value for string", s.formatPath(""))
	default:
		raw, err := s.scanNumber()
		if err != nil {
			return err
		}
		*dst = s.internBytes(raw)
		return nil
	}
}

func (s *jsonExportScanner) decodeStringSlice(dst *[]string, depth int) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for []string", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = []string{}
		return nil
	}
	out := make([]string, 0, 4)
	for i := 0; ; i++ {
		var elem string
		s.path = append(s.path, exportPathFrame{index: i})
		err := s.decodeStringScalar(&elem, depth+1)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		out = append(out, elem)
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeStringMap(dst *map[string]string, depth int) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] == '[' {
		return s.consumeEmptyArray("map[string]string")
	}
	if s.data[s.pos] != '{' {
		return fmt.Errorf("%s: invalid JSON value for map[string]string", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	m := make(map[string]string)
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		*dst = m
		return nil
	}
	for {
		s.skipSpace()
		keyLine := s.line
		key, err := s.scanString()
		if err != nil {
			return err
		}
		if _, dup := m[key]; dup {
			return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, key)
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		var val string
		s.path = append(s.path, exportPathFrame{field: key, index: -1})
		err = s.decodeStringScalar(&val, depth+1)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		m[key] = val
		done, err := s.finishObjectField()
		if err != nil {
			return err
		}
		if done {
			*dst = m
			return nil
		}
	}
}

func (s *jsonExportScanner) decodeExportDoc(doc *exportDocument) error {
	open, err := s.beginObject(1, "config.exportDocument")
	if err != nil || !open {
		return err
	}
	var seenMask uint64
	var seenExtra map[string]bool
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		isExport := (!escaped && string(rawKey) == "zabbix_export") || (escaped && unescapedKey == "zabbix_export")
		if isExport {
			if err := s.markSeen(1, &seenMask, keyLine, "zabbix_export"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "zabbix_export", index: -1})
			err = s.decodeExport(&doc.Export, 2)
			s.path = s.path[:len(s.path)-1]
			if err != nil {
				return err
			}
		} else {
			keyStr := unescapedKey
			if !escaped {
				keyStr = string(rawKey)
			}
			if err := s.markSeenExtra(&seenExtra, keyLine, keyStr); err != nil {
				return err
			}
			if err := s.skipValue(2); err != nil {
				return err
			}
			if !exportMetadata(reflect.TypeFor[exportDocument](), keyStr) {
				s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), "", "", keyLine))
			}
		}
		done, err := s.finishObjectField()
		if err != nil || done {
			return err
		}
	}
}

func (s *jsonExportScanner) decodeExport(dst *export, depth int) error {
	open, err := s.beginObject(depth, "config.export")
	if err != nil || !open {
		return err
	}
	var seenMask uint64
	var seenExtra map[string]bool
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		key := string(rawKey)
		if escaped {
			key = unescapedKey
		}
		switch key {
		case "version":
			if err := s.markSeen(1<<0, &seenMask, keyLine, "version"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "version", index: -1})
			err = s.decodeStringScalar(&dst.Version, depth+1)
			s.path = s.path[:len(s.path)-1]
		case "hosts":
			if err := s.markSeen(1<<1, &seenMask, keyLine, "hosts"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "hosts", index: -1})
			err = s.decodeExportHostSlice(&dst.Hosts, depth+1, "", "")
			s.path = s.path[:len(s.path)-1]
		case "templates":
			if err := s.markSeen(1<<2, &seenMask, keyLine, "templates"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "templates", index: -1})
			err = s.decodeExportHostSlice(&dst.Templates, depth+1, "", "")
			s.path = s.path[:len(s.path)-1]
		case "triggers":
			if err := s.markSeen(1<<3, &seenMask, keyLine, "triggers"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "triggers", index: -1})
			err = s.decodeExportTriggerSlice(&dst.Triggers, depth+1, "", "")
			s.path = s.path[:len(s.path)-1]
		default:
			if err := s.markSeenExtra(&seenExtra, keyLine, key); err != nil {
				return err
			}
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			if !exportMetadata(exportType, key) {
				s.issues = append(s.issues, unsupportedExportField(key, s.formatPath(key), "", "", keyLine))
			}
		}
		if err != nil {
			return err
		}
		done, err := s.finishObjectField()
		if err != nil || done {
			return err
		}
	}
}

func (s *jsonExportScanner) decodeSingleStringObj(fieldName string, dst *string, depth int, host, object string) error {
	open, err := s.beginObject(depth, "struct")
	if err != nil || !open {
		return err
	}
	var seenMask uint64
	var seenExtra map[string]bool
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		match := (!escaped && string(rawKey) == fieldName) || (escaped && unescapedKey == fieldName)
		if match {
			if err := s.markSeen(1, &seenMask, keyLine, fieldName); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: fieldName, index: -1})
			err = s.decodeStringScalar(dst, depth+1)
			s.path = s.path[:len(s.path)-1]
			if err != nil {
				return err
			}
		} else {
			keyStr := unescapedKey
			if !escaped {
				keyStr = string(rawKey)
			}
			if err := s.markSeenExtra(&seenExtra, keyLine, keyStr); err != nil {
				return err
			}
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			if keyStr != "uuid" && keyStr != "description" {
				s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), host, object, keyLine))
			}
		}
		done, err := s.finishObjectField()
		if err != nil || done {
			return err
		}
	}
}

func (s *jsonExportScanner) decodeTagSlice(dst *[]Tag, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for []config.Tag", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = []Tag{}
		return nil
	}
	out := make([]Tag, 0, 4)
	for i := 0; ; i++ {
		out = append(out, Tag{})
		s.path = append(s.path, exportPathFrame{index: i})
		err := s.decodeTag(&out[i], depth+1, host, object)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeTag(dst *Tag, depth int, host, object string) error {
	open, err := s.beginObject(depth, "config.Tag")
	if err != nil || !open {
		return err
	}
	var seenMask uint64
	var seenExtra map[string]bool
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		if !escaped {
			switch string(rawKey) {
			case "tag":
				if err := s.markSeen(1<<0, &seenMask, keyLine, "tag"); err != nil {
					return err
				}
				s.path = append(s.path, exportPathFrame{field: "tag", index: -1})
				err = s.decodeStringScalar(&dst.Tag, depth+1)
				s.path = s.path[:len(s.path)-1]
			case "value":
				if err := s.markSeen(1<<1, &seenMask, keyLine, "value"); err != nil {
					return err
				}
				s.path = append(s.path, exportPathFrame{field: "value", index: -1})
				err = s.decodeStringScalar(&dst.Value, depth+1)
				s.path = s.path[:len(s.path)-1]
			default:
				keyStr := string(rawKey)
				if err := s.markSeenExtra(&seenExtra, keyLine, keyStr); err != nil {
					return err
				}
				if err := s.skipValue(depth + 1); err != nil {
					return err
				}
				if !exportMetadata(tagType, keyStr) {
					s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), host, object, keyLine))
				}
			}
		} else {
			switch unescapedKey {
			case "tag":
				if err := s.markSeen(1<<0, &seenMask, keyLine, "tag"); err != nil {
					return err
				}
				s.path = append(s.path, exportPathFrame{field: "tag", index: -1})
				err = s.decodeStringScalar(&dst.Tag, depth+1)
				s.path = s.path[:len(s.path)-1]
			case "value":
				if err := s.markSeen(1<<1, &seenMask, keyLine, "value"); err != nil {
					return err
				}
				s.path = append(s.path, exportPathFrame{field: "value", index: -1})
				err = s.decodeStringScalar(&dst.Value, depth+1)
				s.path = s.path[:len(s.path)-1]
			default:
				if err := s.markSeenExtra(&seenExtra, keyLine, unescapedKey); err != nil {
					return err
				}
				if err := s.skipValue(depth + 1); err != nil {
					return err
				}
				if !exportMetadata(tagType, unescapedKey) {
					s.issues = append(s.issues, unsupportedExportField(unescapedKey, s.formatPath(unescapedKey), host, object, keyLine))
				}
			}
		}
		if err != nil {
			return err
		}
		done, err := s.finishObjectField()
		if err != nil || done {
			return err
		}
	}
}

func (s *jsonExportScanner) decodeExportMacroSlice(dst *[]exportMacro, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for []config.exportMacro", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = []exportMacro{}
		return nil
	}
	out := make([]exportMacro, 0, 4)
	for i := 0; ; i++ {
		out = append(out, exportMacro{})
		s.path = append(s.path, exportPathFrame{index: i})
		err := s.decodeExportMacro(&out[i], depth+1, host, object)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeExportMacro(dst *exportMacro, depth int, host, object string) error {
	open, err := s.beginObject(depth, "config.exportMacro")
	if err != nil || !open {
		return err
	}
	var seenMask uint64
	var seenExtra map[string]bool
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		var key string
		if escaped {
			key = unescapedKey
		} else {
			key = string(rawKey)
		}
		switch key {
		case "macro":
			if err := s.markSeen(1<<0, &seenMask, keyLine, "macro"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "macro", index: -1})
			err = s.decodeStringScalar(&dst.Macro, depth+1)
			s.path = s.path[:len(s.path)-1]
		case "value":
			if err := s.markSeen(1<<1, &seenMask, keyLine, "value"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "value", index: -1})
			err = s.decodeStringScalar(&dst.Value, depth+1)
			s.path = s.path[:len(s.path)-1]
		case "type":
			if err := s.markSeen(1<<2, &seenMask, keyLine, "type"); err != nil {
				return err
			}
			s.path = append(s.path, exportPathFrame{field: "type", index: -1})
			err = s.decodeStringScalar(&dst.Type, depth+1)
			s.path = s.path[:len(s.path)-1]
		default:
			if err := s.markSeenExtra(&seenExtra, keyLine, key); err != nil {
				return err
			}
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			if !exportMetadata(exportMacroType, key) {
				s.issues = append(s.issues, unsupportedExportField(key, s.formatPath(key), host, object, keyLine))
			}
		}
		if err != nil {
			return err
		}
		done, err := s.finishObjectField()
		if err != nil || done {
			return err
		}
	}
}

func (s *jsonExportScanner) decodeExportHostSlice(dst *[]exportHost, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for []config.exportHost", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = []exportHost{}
		return nil
	}
	out := make([]exportHost, 0, 4)
	for i := 0; ; i++ {
		out = append(out, exportHost{})
		s.path = append(s.path, exportPathFrame{index: i})
		err := s.decodeExportHost(&out[i], depth+1, host, object)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeExportHost(dst *exportHost, depth int, parentHost, parentObject string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '{' {
		return fmt.Errorf("%s: invalid JSON value for config.exportHost", s.formatPath(""))
	}
	s.pos++
	meta := s.allocMeta(8)
	dst.Meta = meta
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return nil
	}
	var seenMask uint64
	var seenExtra map[string]bool
	host, object := parentHost, parentObject
	localHost := ""
	issueStart := len(s.issues)
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		var keyStr string
		var bit uint64
		var handled bool
		if !escaped {
			switch string(rawKey) {
			case "uuid":
				keyStr, bit, handled = "uuid", 1<<0, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.UUID, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "discover":
				keyStr, bit, handled = "discover", 1<<1, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Discover, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "custom_interfaces":
				keyStr, bit, handled = "custom_interfaces", 1<<2, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.CustomInterfaces, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "inventory_mode":
				keyStr, bit, handled = "inventory_mode", 1<<3, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.InventoryMode, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "inventory":
				keyStr, bit, handled = "inventory", 1<<4, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringMap(&dst.Inventory, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "valuemaps":
				keyStr, bit, handled = "valuemaps", 1<<5, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.ValueMaps).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "group_links":
				keyStr, bit, handled = "group_links", 1<<6, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.GroupLinks).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "group_prototypes":
				keyStr, bit, handled = "group_prototypes", 1<<7, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.GroupPrototypes).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "status":
				keyStr, bit, handled = "status", 1<<8, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Status, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "groups":
				keyStr, bit, handled = "groups", 1<<9, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.Groups).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "tags":
				keyStr, bit, handled = "tags", 1<<10, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeTagSlice(&dst.Tags, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "host":
				keyStr, bit, handled = "host", 1<<11, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Host, depth+1)
					s.path = s.path[:len(s.path)-1]
					if err == nil {
						localHost, host = dst.Host, dst.Host
					}
				}
			case "template":
				keyStr, bit, handled = "template", 1<<12, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Template, depth+1)
					s.path = s.path[:len(s.path)-1]
					if err == nil {
						localHost, host = dst.Template, dst.Template
					}
				}
			case "name":
				keyStr, bit, handled = "name", 1<<13, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Name, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "templates":
				keyStr, bit, handled = "templates", 1<<14, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.Templates).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "macros":
				keyStr, bit, handled = "macros", 1<<15, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportMacroSlice(&dst.Macros, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "items":
				keyStr, bit, handled = "items", 1<<16, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportItemSlice(&dst.Items, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "discovery_rules":
				keyStr, bit, handled = "discovery_rules", 1<<17, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportItemSlice(&dst.Rules, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "interfaces":
				keyStr, bit, handled = "interfaces", 1<<18, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.Interfaces).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "triggers":
				keyStr, bit, handled = "triggers", 1<<19, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportTriggerSlice(&dst.Triggers, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			}
		} else {
			keyStr = unescapedKey
			info := getExportStructInfo(exportHostType)
			if idx, ok := info.byName[keyStr]; ok {
				handled = true
				bit = uint64(1) << uint(idx)
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					f := info.fields[idx]
					fv := reflect.ValueOf(dst).Elem().Field(f.index)
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(fv, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
					if err == nil && (keyStr == "host" || keyStr == "template") {
						localHost = fv.String()
						host = localHost
					}
				}
			}
		}
		if !handled {
			if !escaped {
				keyStr = s.internBytes(rawKey)
			}
			if err = s.markSeenExtra(&seenExtra, keyLine, keyStr); err == nil {
				err = s.skipValue(depth + 1)
				if err == nil && !exportMetadata(exportHostType, keyStr) {
					s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), host, object, keyLine))
				}
			}
		}
		if err != nil {
			return err
		}
		meta.Fields[keyStr] = s.allocLoc(keyLine)
		done, err := s.finishObjectField()
		if err != nil {
			return err
		}
		if done {
			break
		}
	}
	if len(s.issues) > issueStart && localHost != "" {
		for i := issueStart; i < len(s.issues); i++ {
			if s.issues[i].Host == parentHost {
				s.issues[i].Host = localHost
			}
		}
	}
	return nil
}

func (s *jsonExportScanner) decodeExportItemSlice(dst *[]exportItem, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for []config.exportItem", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = []exportItem{}
		return nil
	}
	out := make([]exportItem, 0, 8)
	for i := 0; ; i++ {
		out = append(out, exportItem{})
		s.path = append(s.path, exportPathFrame{index: i})
		err := s.decodeExportItem(&out[i], depth+1, host, object)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeExportItemSteps(dst *[]struct {
	Type    string   `yaml:"type"`
	Params  []string `yaml:"parameters"`
	Handler string   `yaml:"error_handler"`
	Error   string   `yaml:"error_handler_params"`
}, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for preprocessing", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = make([]struct {
			Type    string   `yaml:"type"`
			Params  []string `yaml:"parameters"`
			Handler string   `yaml:"error_handler"`
			Error   string   `yaml:"error_handler_params"`
		}, 0)
		return nil
	}
	out := make([]struct {
		Type    string   `yaml:"type"`
		Params  []string `yaml:"parameters"`
		Handler string   `yaml:"error_handler"`
		Error   string   `yaml:"error_handler_params"`
	}, 0, 2)
	for i := 0; ; i++ {
		out = append(out, struct {
			Type    string   `yaml:"type"`
			Params  []string `yaml:"parameters"`
			Handler string   `yaml:"error_handler"`
			Error   string   `yaml:"error_handler_params"`
		}{})
		elem := &out[i]
		s.path = append(s.path, exportPathFrame{index: i})
		open, err := s.beginObject(depth+1, "step")
		if err != nil {
			s.path = s.path[:len(s.path)-1]
			return err
		}
		if open {
			var seenMask uint64
			var seenExtra map[string]bool
			for {
				s.skipSpace()
				keyLine := s.line
				rawKey, unescapedKey, escaped, err := s.scanStringRaw()
				if err != nil {
					s.path = s.path[:len(s.path)-1]
					return err
				}
				if err := s.consumeColon(); err != nil {
					s.path = s.path[:len(s.path)-1]
					return err
				}
				key := unescapedKey
				if !escaped {
					key = string(rawKey)
				}
				switch key {
				case "type":
					if err = s.markSeen(1<<0, &seenMask, keyLine, "type"); err == nil {
						s.path = append(s.path, exportPathFrame{field: "type", index: -1})
						err = s.decodeStringScalar(&elem.Type, depth+2)
						s.path = s.path[:len(s.path)-1]
					}
				case "parameters":
					if err = s.markSeen(1<<1, &seenMask, keyLine, "parameters"); err == nil {
						s.path = append(s.path, exportPathFrame{field: "parameters", index: -1})
						err = s.decodeStringSlice(&elem.Params, depth+2)
						s.path = s.path[:len(s.path)-1]
					}
				case "error_handler":
					if err = s.markSeen(1<<2, &seenMask, keyLine, "error_handler"); err == nil {
						s.path = append(s.path, exportPathFrame{field: "error_handler", index: -1})
						err = s.decodeStringScalar(&elem.Handler, depth+2)
						s.path = s.path[:len(s.path)-1]
					}
				case "error_handler_params":
					if err = s.markSeen(1<<3, &seenMask, keyLine, "error_handler_params"); err == nil {
						s.path = append(s.path, exportPathFrame{field: "error_handler_params", index: -1})
						err = s.decodeStringScalar(&elem.Error, depth+2)
						s.path = s.path[:len(s.path)-1]
					}
				default:
					if err = s.markSeenExtra(&seenExtra, keyLine, key); err == nil {
						err = s.skipValue(depth + 2)
						if err == nil && key != "uuid" && key != "description" {
							s.issues = append(s.issues, unsupportedExportField(key, s.formatPath(key), host, object, keyLine))
						}
					}
				}
				if err != nil {
					s.path = s.path[:len(s.path)-1]
					return err
				}
				done, err := s.finishObjectField()
				if err != nil {
					s.path = s.path[:len(s.path)-1]
					return err
				}
				if done {
					break
				}
			}
		}
		s.path = s.path[:len(s.path)-1]
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeExportItem(dst *exportItem, depth int, parentHost, parentObject string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '{' {
		return fmt.Errorf("%s: invalid JSON value for config.exportItem", s.formatPath(""))
	}
	s.pos++
	meta := s.allocMeta(8)
	dst.Meta = meta
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return nil
	}
	var seenMask uint64
	var seenExtra map[string]bool
	host, object := parentHost, parentObject
	localObject := ""
	issueStart := len(s.issues)
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		var keyStr string
		var bit uint64
		var handled bool
		if !escaped {
			switch string(rawKey) {
			case "parent_discovery_rule":
				keyStr, bit, handled = "parent_discovery_rule", 1<<0, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeSingleStringObj("key", &dst.ParentDiscovery.Key, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "inventory_link":
				keyStr, bit, handled = "inventory_link", 1<<1, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.InventoryLink, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "units":
				keyStr, bit, handled = "units", 1<<2, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Units, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "valuemap":
				keyStr, bit, handled = "valuemap", 1<<3, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeSingleStringObj("name", &dst.ValueMap.Name, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "logtimefmt":
				keyStr, bit, handled = "logtimefmt", 1<<4, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.LogTimeFormat, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "snmp_oid":
				keyStr, bit, handled = "snmp_oid", 1<<5, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.SNMPOID, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "interface_ref":
				keyStr, bit, handled = "interface_ref", 1<<6, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.InterfaceRef, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "params":
				keyStr, bit, handled = "params", 1<<7, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Params, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "uuid":
				keyStr, bit, handled = "uuid", 1<<8, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.UUID, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "name":
				keyStr, bit, handled = "name", 1<<9, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Name, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "key":
				keyStr, bit, handled = "key", 1<<10, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Key, depth+1)
					s.path = s.path[:len(s.path)-1]
					if err == nil {
						localObject, object = dst.Key, dst.Key
					}
				}
			case "type":
				keyStr, bit, handled = "type", 1<<11, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Type, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "value_type":
				keyStr, bit, handled = "value_type", 1<<12, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.ValueType, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "delay":
				keyStr, bit, handled = "delay", 1<<13, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Delay, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "timeout":
				keyStr, bit, handled = "timeout", 1<<14, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Timeout, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "history":
				keyStr, bit, handled = "history", 1<<15, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.History, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "trends":
				keyStr, bit, handled = "trends", 1<<16, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Trends, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "tags":
				keyStr, bit, handled = "tags", 1<<17, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeTagSlice(&dst.Tags, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "status":
				keyStr, bit, handled = "status", 1<<18, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Status, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "discover":
				keyStr, bit, handled = "discover", 1<<19, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Discover, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "master_item":
				keyStr, bit, handled = "master_item", 1<<20, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeSingleStringObj("key", &dst.Master.Key, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "preprocessing":
				keyStr, bit, handled = "preprocessing", 1<<21, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportItemSteps(&dst.Steps, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "item_prototypes":
				keyStr, bit, handled = "item_prototypes", 1<<22, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportItemSlice(&dst.Prototypes, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "lifetime":
				keyStr, bit, handled = "lifetime", 1<<23, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Lifetime, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "lifetime_type":
				keyStr, bit, handled = "lifetime_type", 1<<24, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.LifetimeType, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "enabled_lifetime":
				keyStr, bit, handled = "enabled_lifetime", 1<<25, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.EnabledLifetime, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "enabled_lifetime_type":
				keyStr, bit, handled = "enabled_lifetime_type", 1<<26, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.EnabledLifetimeType, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "triggers":
				keyStr, bit, handled = "triggers", 1<<27, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportTriggerSlice(&dst.Triggers, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "filter":
				keyStr, bit, handled = "filter", 1<<28, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.Filter).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "overrides":
				keyStr, bit, handled = "overrides", 1<<29, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.Overrides).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "lld_macro_paths":
				keyStr, bit, handled = "lld_macro_paths", 1<<30, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.LLDMacros).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "trigger_prototypes":
				keyStr, bit, handled = "trigger_prototypes", 1<<31, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportTriggerSlice(&dst.TriggerPrototypes, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "host_prototypes":
				keyStr, bit, handled = "host_prototypes", 1<<32, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeExportHostSlice(&dst.HostPrototypes, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			}
		} else {
			keyStr = unescapedKey
			info := getExportStructInfo(exportItemType)
			if idx, ok := info.byName[keyStr]; ok {
				handled = true
				bit = uint64(1) << uint(idx)
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					f := info.fields[idx]
					fv := reflect.ValueOf(dst).Elem().Field(f.index)
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(fv, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
					if err == nil && keyStr == "key" {
						localObject = fv.String()
						object = localObject
					}
				}
			}
		}
		if !handled {
			if !escaped {
				keyStr = s.internBytes(rawKey)
			}
			if err = s.markSeenExtra(&seenExtra, keyLine, keyStr); err == nil {
				err = s.skipValue(depth + 1)
				if err == nil && !exportMetadata(exportItemType, keyStr) {
					s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), host, object, keyLine))
				}
			}
		}
		if err != nil {
			return err
		}
		meta.Fields[keyStr] = s.allocLoc(keyLine)
		done, err := s.finishObjectField()
		if err != nil {
			return err
		}
		if done {
			break
		}
	}
	if len(s.issues) > issueStart && localObject != "" {
		for i := issueStart; i < len(s.issues); i++ {
			if s.issues[i].Object == parentObject {
				s.issues[i].Object = localObject
			}
		}
	}
	return nil
}

func (s *jsonExportScanner) decodeExportTriggerSlice(dst *[]exportTrigger, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("%s: invalid JSON value for []config.exportTrigger", s.formatPath(""))
	}
	s.pos++
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		*dst = []exportTrigger{}
		return nil
	}
	out := make([]exportTrigger, 0, 4)
	for i := 0; ; i++ {
		out = append(out, exportTrigger{})
		s.path = append(s.path, exportPathFrame{index: i})
		err := s.decodeExportTrigger(&out[i], depth+1, host, object)
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
		}
		if s.data[s.pos] == ']' {
			s.pos++
			*dst = out
			return nil
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
		}
		s.pos++
	}
}

func (s *jsonExportScanner) decodeExportTrigger(dst *exportTrigger, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if s.data[s.pos] != '{' {
		return fmt.Errorf("%s: invalid JSON value for config.exportTrigger", s.formatPath(""))
	}
	s.pos++
	meta := s.allocMeta(8)
	dst.Meta = meta
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return nil
	}
	var seenMask uint64
	var seenExtra map[string]bool
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		if err := s.consumeColon(); err != nil {
			return err
		}
		var keyStr string
		var bit uint64
		var handled bool
		if !escaped {
			switch string(rawKey) {
			case "tags":
				keyStr, bit, handled = "tags", 1<<0, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeTagSlice(&dst.Tags, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "status":
				keyStr, bit, handled = "status", 1<<1, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Status, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "discover":
				keyStr, bit, handled = "discover", 1<<2, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Discover, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "recovery_mode":
				keyStr, bit, handled = "recovery_mode", 1<<3, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.RecoveryMode, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "correlation_mode":
				keyStr, bit, handled = "correlation_mode", 1<<4, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.CorrelationMode, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "correlation_tag":
				keyStr, bit, handled = "correlation_tag", 1<<5, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.CorrelationTag, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "manual_close":
				keyStr, bit, handled = "manual_close", 1<<6, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.ManualClose, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "uuid":
				keyStr, bit, handled = "uuid", 1<<7, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.UUID, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "name":
				keyStr, bit, handled = "name", 1<<8, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Name, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "event_name":
				keyStr, bit, handled = "event_name", 1<<9, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.EventName, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "expression":
				keyStr, bit, handled = "expression", 1<<10, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Expression, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "recovery_expression":
				keyStr, bit, handled = "recovery_expression", 1<<11, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Recovery, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "priority":
				keyStr, bit, handled = "priority", 1<<12, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Priority, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			case "dependencies":
				keyStr, bit, handled = "dependencies", 1<<13, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(reflect.ValueOf(&dst.Dependencies).Elem(), depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			case "type":
				keyStr, bit, handled = "type", 1<<14, true
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeStringScalar(&dst.Type, depth+1)
					s.path = s.path[:len(s.path)-1]
				}
			}
		} else {
			keyStr = unescapedKey
			info := getExportStructInfo(exportTriggerType)
			if idx, ok := info.byName[keyStr]; ok {
				handled = true
				bit = uint64(1) << uint(idx)
				if err = s.markSeen(bit, &seenMask, keyLine, keyStr); err == nil {
					f := info.fields[idx]
					fv := reflect.ValueOf(dst).Elem().Field(f.index)
					s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
					err = s.decodeValue(fv, depth+1, host, object)
					s.path = s.path[:len(s.path)-1]
				}
			}
		}
		if !handled {
			if !escaped {
				keyStr = s.internBytes(rawKey)
			}
			if err = s.markSeenExtra(&seenExtra, keyLine, keyStr); err == nil {
				err = s.skipValue(depth + 1)
				if err == nil && !exportMetadata(exportTriggerType, keyStr) {
					s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), host, object, keyLine))
				}
			}
		}
		if err != nil {
			return err
		}
		meta.Fields[keyStr] = s.allocLoc(keyLine)
		done, err := s.finishObjectField()
		if err != nil || done {
			return err
		}
	}
}

func (s *jsonExportScanner) decodeValue(dst reflect.Value, depth int, host, object string) error {
	if err := s.charge(depth); err != nil {
		return err
	}
	s.skipSpace()
	if s.pos >= len(s.data) {
		return fmt.Errorf("line %d: unexpected end of JSON input", s.line)
	}
	if s.data[s.pos] == 'n' {
		if !s.consumeLiteral("null") {
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		}
		return nil
	}
	if dst.Kind() == reflect.Pointer {
		dst.Set(reflect.New(dst.Type().Elem()))
		dst = dst.Elem()
	}
	switch dst.Kind() {
	case reflect.String:
		switch s.data[s.pos] {
		case '"':
			v, err := s.scanString()
			if err != nil {
				return err
			}
			dst.SetString(v)
			return nil
		case 't':
			if s.consumeLiteral("true") {
				dst.SetString("true")
				return nil
			}
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		case 'f':
			if s.consumeLiteral("false") {
				dst.SetString("false")
				return nil
			}
			return fmt.Errorf("line %d: invalid JSON literal", s.line)
		case '{', '[':
			return fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), dst.Type())
		default:
			raw, err := s.scanNumber()
			if err != nil {
				return err
			}
			dst.SetString(s.internBytes(raw))
			return nil
		}
	case reflect.Slice:
		if s.data[s.pos] != '[' {
			return fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), dst.Type())
		}
		s.pos++
		s.skipSpace()
		t := dst.Type()
		if s.pos < len(s.data) && s.data[s.pos] == ']' {
			s.pos++
			dst.Set(reflect.MakeSlice(t, 0, 0))
			return nil
		}
		slice := reflect.MakeSlice(t, 0, 4)
		for i := 0; ; i++ {
			if i == slice.Cap() {
				next := reflect.MakeSlice(t, i, slice.Cap()*2)
				reflect.Copy(next, slice)
				slice = next
			}
			slice = slice.Slice(0, i+1)
			s.path = append(s.path, exportPathFrame{index: i})
			err := s.decodeValue(slice.Index(i), depth+1, host, object)
			s.path = s.path[:len(s.path)-1]
			if err != nil {
				return err
			}
			s.skipSpace()
			if s.pos >= len(s.data) {
				return fmt.Errorf("line %d: unexpected end of JSON array", s.line)
			}
			if s.data[s.pos] == ']' {
				s.pos++
				dst.Set(slice)
				return nil
			}
			if s.data[s.pos] != ',' {
				return fmt.Errorf("line %d: expected ',' or ']' in JSON array", s.line)
			}
			s.pos++
		}
	case reflect.Map:
		if s.data[s.pos] == '[' {
			return s.consumeEmptyArray(dst.Type().String())
		}
		if s.data[s.pos] != '{' {
			return fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), dst.Type())
		}
		s.pos++
		s.skipSpace()
		t := dst.Type()
		m := reflect.MakeMap(t)
		if s.pos < len(s.data) && s.data[s.pos] == '}' {
			s.pos++
			dst.Set(m)
			return nil
		}
		seen := make(map[string]bool)
		elemType := t.Elem()
		for {
			s.skipSpace()
			keyLine := s.line
			key, err := s.scanString()
			if err != nil {
				return err
			}
			if seen[key] {
				return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, key)
			}
			seen[key] = true
			s.remaining--
			s.skipSpace()
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return fmt.Errorf("line %d: expected ':' after JSON object key", s.line)
			}
			s.pos++
			val := reflect.New(elemType).Elem()
			s.path = append(s.path, exportPathFrame{field: key, index: -1})
			err = s.decodeValue(val, depth+1, host, object)
			s.path = s.path[:len(s.path)-1]
			if err != nil {
				return err
			}
			m.SetMapIndex(reflect.ValueOf(key), val)
			s.skipSpace()
			if s.pos >= len(s.data) {
				return fmt.Errorf("line %d: unexpected end of JSON object", s.line)
			}
			if s.data[s.pos] == '}' {
				s.pos++
				dst.Set(m)
				return nil
			}
			if s.data[s.pos] != ',' {
				return fmt.Errorf("line %d: expected ',' or '}' in JSON object", s.line)
			}
			s.pos++
		}
	case reflect.Struct:
		if s.data[s.pos] == '[' && dst.Type() == exportSNMPDetailsType {
			return s.consumeEmptyArray(dst.Type().String())
		}
		if s.data[s.pos] != '{' {
			return fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), dst.Type())
		}
		return s.decodeStruct(dst, depth, host, object)
	default:
		return fmt.Errorf("%s: invalid JSON value for %s", s.formatPath(""), dst.Type())
	}
}

func (s *jsonExportScanner) decodeStruct(dst reflect.Value, depth int, parentHost, parentObject string) error {
	s.pos++ // consume '{'
	t := dst.Type()
	info := getExportStructInfo(t)
	var meta *Metadata
	if info.metaField >= 0 {
		meta = s.allocMeta(info.typicalFields)
		dst.Field(info.metaField).Set(reflect.ValueOf(meta))
	}
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return nil
	}
	var seenMask uint64
	var seenExtra map[string]bool
	var flat []deferredFlatAction
	host, object := parentHost, parentObject
	localHost, localObject := "", ""
	issueStart := len(s.issues)
	for {
		s.skipSpace()
		keyLine := s.line
		rawKey, unescapedKey, escaped, err := s.scanStringRaw()
		if err != nil {
			return err
		}
		fieldPos := -1
		var keyStr string
		if !escaped {
			if idx, ok := info.byName[string(rawKey)]; ok {
				fieldPos = idx
				keyStr = info.fields[idx].name
			} else {
				keyStr = s.internBytes(rawKey)
			}
		} else {
			keyStr = unescapedKey
			if idx, ok := info.byName[keyStr]; ok {
				fieldPos = idx
			}
		}
		if fieldPos >= 0 && fieldPos < 64 {
			bit := uint64(1) << uint(fieldPos)
			if seenMask&bit != 0 {
				return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, keyStr)
			}
			seenMask |= bit
		} else {
			if seenExtra == nil {
				seenExtra = map[string]bool{keyStr: true}
			} else if seenExtra[keyStr] {
				return fmt.Errorf("line %d: duplicate JSON export field %s", keyLine, keyStr)
			} else {
				seenExtra[keyStr] = true
			}
		}
		s.remaining--
		s.skipSpace()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return fmt.Errorf("line %d: expected ':' after JSON object key", s.line)
		}
		s.pos++
		s.skipSpace()
		if fieldPos >= 0 {
			f := info.fields[fieldPos]
			fv := dst.Field(f.index)
			s.path = append(s.path, exportPathFrame{field: keyStr, index: -1})
			err = s.decodeValue(fv, depth+1, host, object)
			s.path = s.path[:len(s.path)-1]
			if err != nil {
				return err
			}
			if fv.Kind() == reflect.String {
				switch keyStr {
				case "host", "template":
					localHost = fv.String()
					host = localHost
				case "key":
					localObject = fv.String()
					object = localObject
				}
			}
		} else if info.isOverrideOp && flatExportAction(keyStr) != "" {
			valLine := s.line
			valStart := s.pos
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			flat = append(flat, deferredFlatAction{key: keyStr, line: valLine, start: valStart, end: s.pos})
		} else {
			if err := s.skipValue(depth + 1); err != nil {
				return err
			}
			if !exportMetadata(t, keyStr) {
				s.issues = append(s.issues, unsupportedExportField(keyStr, s.formatPath(keyStr), host, object, keyLine))
			}
		}
		if meta != nil {
			meta.Fields[keyStr] = s.allocLoc(keyLine)
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			return fmt.Errorf("line %d: unexpected end of JSON object", s.line)
		}
		if s.data[s.pos] == '}' {
			s.pos++
			break
		}
		if s.data[s.pos] != ',' {
			return fmt.Errorf("line %d: expected ',' or '}' in JSON object", s.line)
		}
		s.pos++
	}
	if len(s.issues) > issueStart && (localHost != "" || localObject != "") {
		for i := issueStart; i < len(s.issues); i++ {
			if localHost != "" && s.issues[i].Host == parentHost {
				s.issues[i].Host = localHost
			}
			if localObject != "" && s.issues[i].Object == parentObject {
				s.issues[i].Object = localObject
			}
		}
	}
	for _, action := range flat {
		rawVal := s.data[action.start:action.end]
		if string(rawVal) == "null" {
			continue
		}
		alias := flatExportAction(action.key)
		targetIdx := info.fields[info.byName[alias]].index
		target := dst.Field(targetIdx)
		sub := jsonExportScanner{
			data:      rawVal,
			line:      action.line,
			remaining: maxSourceNodes,
			path:      append(s.path[:len(s.path):len(s.path)], exportPathFrame{field: action.key, index: -1}),
		}
		switch target.Kind() {
		case reflect.Pointer:
			if !target.IsNil() {
				return fmt.Errorf("duplicate override %s", action.key)
			}
			target.Set(reflect.New(target.Type().Elem()))
			elem := target.Elem()
			elemInfo := getExportStructInfo(elem.Type())
			innerIdx := elemInfo.fields[elemInfo.byName[action.key]].index
			if err := sub.decodeValue(elem.Field(innerIdx), 1, host, object); err != nil {
				return err
			}
		case reflect.Slice:
			if target.Len() > 0 {
				return fmt.Errorf("duplicate override %s", action.key)
			}
			if err := sub.decodeValue(target, 1, host, object); err != nil {
				return err
			}
		default:
			if err := sub.decodeValue(target, 1, host, object); err != nil {
				return err
			}
		}
		s.issues = append(s.issues, sub.issues...)
	}
	return nil
}
