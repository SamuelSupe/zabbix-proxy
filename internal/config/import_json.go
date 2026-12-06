package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
)

type exportDocument struct {
	Export export `yaml:"zabbix_export"`
}

type jsonExportField struct {
	key   string
	line  int
	value any
}
type jsonExportObject []jsonExportField

// Use the export's YAML schema for both formats, including numeric enum values
// and field presence. JSON needs neither YAML nodes nor scalar resolution.
func decodeJSONExport(b []byte) (export, error) {
	lines := []int{}
	for i, c := range b {
		if c == '\n' {
			lines = append(lines, i)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	remaining := maxSourceNodes
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		remaining--
		if depth > maxSourceDepth || remaining < 0 {
			return nil, fmt.Errorf("JSON export exceeds the maximum nesting or node count")
		}
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch token {
		case json.Delim('{'):
			fields := jsonExportObject{}
			seen := map[string]bool{}
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key := keyToken.(string)
				line := sort.SearchInts(lines, int(dec.InputOffset())) + 1
				if seen[key] {
					return nil, fmt.Errorf("line %d: duplicate JSON export field %s", line, key)
				}
				seen[key] = true
				remaining--
				value, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				fields = append(fields, jsonExportField{key, line, value})
			}
			_, err := dec.Token()
			return fields, err
		case json.Delim('['):
			list := []any{}
			for dec.More() {
				value, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				list = append(list, value)
			}
			_, err := dec.Token()
			return list, err
		default:
			return token, nil
		}
	}
	root, err := read(1)
	if err != nil {
		return export{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return export{}, fmt.Errorf("JSON export contains trailing data")
	}
	var doc exportDocument
	audit := jsonExportAudit{fields: map[reflect.Type]map[string]int{}}
	if err := audit.decode(root, reflect.ValueOf(&doc).Elem(), "", "", ""); err != nil {
		return export{}, err
	}
	if len(audit.issues) != 0 {
		return doc.Export, &importAuditError{Issues: audit.issues}
	}
	return doc.Export, nil
}

type jsonExportAudit struct {
	fields map[reflect.Type]map[string]int
	issues []Diagnostic
}

func (a *jsonExportAudit) decode(raw any, dst reflect.Value, path, host, object string) error {
	if raw == nil {
		return nil
	}
	if dst.Kind() == reflect.Pointer {
		if list, ok := raw.([]any); ok && len(list) == 0 {
			return nil
		}
		dst.Set(reflect.New(dst.Type().Elem()))
		dst = dst.Elem()
	}
	switch dst.Kind() {
	case reflect.String:
		switch v := raw.(type) {
		case string:
			dst.SetString(v)
			return nil
		case json.Number, bool:
			dst.SetString(fmt.Sprint(v))
			return nil
		}
	case reflect.Slice:
		if list, ok := raw.([]any); ok {
			dst.Set(reflect.MakeSlice(dst.Type(), len(list), len(list)))
			for i, value := range list {
				if err := a.decode(value, dst.Index(i), fmt.Sprintf("%s[%d]", path, i), host, object); err != nil {
					return err
				}
			}
			return nil
		}
	case reflect.Map:
		if list, ok := raw.([]any); ok && len(list) == 0 {
			return nil
		}
		if fields, ok := raw.(jsonExportObject); ok {
			dst.Set(reflect.MakeMapWithSize(dst.Type(), len(fields)))
			for _, field := range fields {
				value := reflect.New(dst.Type().Elem()).Elem()
				if err := a.decode(field.value, value, path+"."+field.key, host, object); err != nil {
					return err
				}
				dst.SetMapIndex(reflect.ValueOf(field.key), value)
			}
			return nil
		}
	case reflect.Struct:
		if list, ok := raw.([]any); ok && len(list) == 0 {
			return nil
		}
		if fields, ok := raw.(jsonExportObject); ok {
			return a.decodeObject(fields, dst, path, host, object)
		}
	}
	return fmt.Errorf("%s: invalid JSON value for %s", path, dst.Type())
}

func (a *jsonExportAudit) decodeObject(fields jsonExportObject, dst reflect.Value, path, host, object string) error {
	t := dst.Type()
	index := a.fields[t]
	if index == nil {
		index = map[string]int{}
		for i := range t.NumField() {
			tag, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			if tag != "" && tag != "-" {
				index[tag] = i
			}
		}
		a.fields[t] = index
	}
	var meta *Metadata
	if field := dst.FieldByName("Meta"); field.IsValid() {
		meta = &Metadata{Fields: make(map[string][]Location, len(fields))}
		field.Set(reflect.ValueOf(meta))
	}
	for _, field := range fields {
		if value, ok := field.value.(string); ok {
			switch field.key {
			case "host", "template":
				host = value
			case "key":
				object = value
			}
		}
	}
	override := t == reflect.TypeFor[OverrideOperation]()
	// Apply flat actions last, as the YAML normalizer does.
	var flat jsonExportObject
	for _, field := range fields {
		p := field.key
		if path != "" {
			p = path + "." + p
		}
		if i, ok := index[field.key]; ok {
			if err := a.decode(field.value, dst.Field(i), p, host, object); err != nil {
				return err
			}
		} else if override && flatExportAction(field.key) != "" {
			flat = append(flat, field)
		} else if !exportMetadata(t, field.key) {
			a.issues = append(a.issues, unsupportedExportField(field.key, p, host, object, field.line))
		}
		if meta != nil {
			meta.Fields[field.key] = []Location{{Line: field.line}}
		}
	}
	for _, field := range flat {
		if field.value == nil {
			continue
		}
		target := dst.Field(index[flatExportAction(field.key)])
		value := field.value
		if target.Kind() == reflect.Pointer {
			if !target.IsNil() {
				return fmt.Errorf("duplicate override %s", field.key)
			}
			value = jsonExportObject{field}
		}
		if err := a.decode(value, target, path+"."+field.key, host, object); err != nil {
			return err
		}
	}
	return nil
}
