package engine

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

// Count common scalar fields without allocating a serialized prototype. Delegate
// composite fields (including Tags' custom encoding) to their JSON contracts.
type lldSizeField struct {
	index, keyBytes int
	optional        bool
}

var lldSizeFields sync.Map // reflect.Type -> []lldSizeField

func lldWireSize(object any) (int, error) {
	v := reflect.ValueOf(object).Elem()
	t := v.Type()
	cached, ok := lldSizeFields.Load(t)
	if !ok {
		var fields []lldSizeField
		for i := range t.NumField() {
			field := t.Field(i)
			key, option, _ := strings.Cut(field.Tag.Get("json"), ",")
			if !field.IsExported() || key == "-" {
				continue
			}
			if key == "" {
				key = field.Name
			}
			fields = append(fields, lldSizeField{i, len(key) + 3, option == "omitempty"})
		}
		cached, _ = lldSizeFields.LoadOrStore(t, fields)
	}
	size := 2
	for _, field := range cached.([]lldSizeField) {
		value := v.Field(field.index)
		if field.optional && (value.IsZero() || (value.Kind() == reflect.Map || value.Kind() == reflect.Slice) && value.Len() == 0) {
			continue
		}
		if size > 2 {
			size++
		}
		size += field.keyBytes
		switch value.Kind() {
		case reflect.String:
			size += jsonSize(value.String(), maxPreprocessBytes-size)
		case reflect.Int, reflect.Int64:
			var digits [20]byte
			size += len(strconv.AppendInt(digits[:0], value.Int(), 10))
		case reflect.Bool:
			size += len(strconv.FormatBool(value.Bool()))
		default:
			body, err := json.Marshal(value.Interface())
			if err != nil {
				return 0, err
			}
			size += len(body)
		}
		if size > maxPreprocessBytes {
			break
		}
	}
	return size, nil
}
