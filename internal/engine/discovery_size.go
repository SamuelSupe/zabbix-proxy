package engine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"zabbix-proxy/internal/config"
)

type lldSizeField struct {
	index, keyBytes int
	optional        bool
}

var (
	lldSizeFields sync.Map // reflect.Type -> []lldSizeField
	tagsType      = reflect.TypeFor[config.Tags]()
)

func getLLDSizeFields(t reflect.Type) []lldSizeField {
	if cached, ok := lldSizeFields.Load(t); ok {
		return cached.([]lldSizeField)
	}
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
	cached, _ := lldSizeFields.LoadOrStore(t, fields)
	return cached.([]lldSizeField)
}

func lldWireSize(object any) (int, error) {
	return lldValueSize(reflect.ValueOf(object), maxPreprocessBytes)
}

func lldTagsSize(t config.Tags, limit int) (int, error) {
	if _, bad := t[""]; bad {
		return 0, fmt.Errorf("tag name must not be empty")
	}
	size := 2
	first := true
	for name, values := range t {
		if len(values) == 0 {
			continue
		}
		if !first {
			size++
		}
		first = false
		size += jsonStringSize(name, limit-size) + 1
		if len(values) == 1 {
			size += jsonStringSize(values[0], limit-size)
		} else {
			size += 2
			for i, val := range values {
				if i != 0 {
					size++
				}
				size += jsonStringSize(val, limit-size)
				if size > limit {
					return size, nil
				}
			}
		}
		if size > limit {
			return size, nil
		}
	}
	return size, nil
}

func lldValueSize(value reflect.Value, limit int) (int, error) {
	if limit < 0 {
		return 1, nil
	}
	if !value.IsValid() {
		return 4, nil
	}
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return 4, nil
		}
		value = value.Elem()
	}
	if value.Type() == tagsType {
		return lldTagsSize(value.Interface().(config.Tags), limit)
	}
	switch value.Kind() {
	case reflect.String:
		return jsonStringSize(value.String(), limit), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var digits [20]byte
		return len(strconv.AppendInt(digits[:0], value.Int(), 10)), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var digits [20]byte
		return len(strconv.AppendUint(digits[:0], value.Uint(), 10)), nil
	case reflect.Bool:
		if value.Bool() {
			return 4, nil
		}
		return 5, nil
	case reflect.Struct:
		fields := getLLDSizeFields(value.Type())
		size := 2
		for _, field := range fields {
			fv := value.Field(field.index)
			if field.optional {
				switch fv.Kind() {
				case reflect.Map, reflect.Slice:
					if fv.Len() == 0 {
						continue
					}
				case reflect.Pointer, reflect.Interface:
					if fv.IsNil() {
						continue
					}
				default:
					if fv.IsZero() {
						continue
					}
				}
			}
			if size > 2 {
				size++
			}
			size += field.keyBytes
			n, err := lldValueSize(fv, limit-size)
			if err != nil {
				return 0, err
			}
			size += n
			if size > limit {
				return size, nil
			}
		}
		return size, nil
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return 4, nil
		}
		size := 2
		for i := range value.Len() {
			if i != 0 {
				size++
			}
			n, err := lldValueSize(value.Index(i), limit-size)
			if err != nil {
				return 0, err
			}
			size += n
			if size > limit {
				return size, nil
			}
		}
		return size, nil
	case reflect.Map:
		if value.IsNil() {
			return 4, nil
		}
		size := 2
		iter := value.MapRange()
		first := true
		for iter.Next() {
			if !first {
				size++
			}
			first = false
			k := iter.Key()
			if k.Kind() == reflect.String {
				size += jsonStringSize(k.String(), limit-size) + 1
			} else {
				kn, err := lldValueSize(k, limit-size)
				if err != nil {
					return 0, err
				}
				size += kn + 1
			}
			vn, err := lldValueSize(iter.Value(), limit-size)
			if err != nil {
				return 0, err
			}
			size += vn
			if size > limit {
				return size, nil
			}
		}
		return size, nil
	default:
		body, err := json.Marshal(value.Interface())
		if err != nil {
			return 0, err
		}
		return len(body), nil
	}
}
