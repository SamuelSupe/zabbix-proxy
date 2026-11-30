package engine

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type metricTag struct {
	name  string
	value string
}

type metricOutput struct {
	measurement string
	field       string
	tags        []metricTag
}

func compileMetricOutput(h *config.Host, it config.Item) metricOutput {
	output := metricOutput{measurement: it.Measurement, field: it.Field}
	if output.measurement == "" {
		output.measurement = metricMeasurement(it.Key)
	}
	switch output.field {
	case "", "host", "item_key":
		output.field = "value_" + it.ValueType
	}

	values := tagValues(h, it)
	// Put identity tags first so the point encoder retains them at its tag limit.
	output.tags = make([]metricTag, 0, len(values))
	output.tags = append(output.tags, metricTag{"host", values["host"]}, metricTag{"item_key", metricItemKey(it.Key)})
	delete(values, "host")
	delete(values, "item_key")
	delete(values, output.field)
	for _, name := range slices.Sorted(maps.Keys(values)) {
		output.tags = append(output.tags, metricTag{name, values[name]})
	}
	return output
}

func (m metricOutput) sample(in *store.Input, valueType, value string) (store.Output, error) {
	var numeric any
	if valueType == "float" {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return store.Output{}, err
		}
		numeric = n
	} else {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return store.Output{}, err
		}
		numeric = n
	}

	// The point encoder can modify Field values during validation.
	kvs := make(point.KVs, 0, len(m.tags)+1)
	for _, tag := range m.tags {
		kvs = append(kvs, point.NewKV(tag.name, tag.value, point.WithKVTagSet(true)))
	}
	kvs = append(kvs, point.NewKV(m.field, numeric))
	return encode("metric", m.measurement, kvs, in.Value.Clock*1e9+in.Value.NS)
}

func metricItemKey(key string) string {
	const maxTagValueBytes = 1024
	if len(key) <= maxTagValueBytes {
		return key
	}

	// Keep different items with the same long prefix on distinct time series.
	suffix := "~" + stable(key)
	end := maxTagValueBytes - len(suffix)
	for end > 0 && !utf8.RuneStart(key[end]) {
		end--
	}
	return key[:end] + suffix
}

func metricMeasurement(key string) string {
	base, _, _ := strings.Cut(key, "[")
	if base == "" {
		return "zabbix_item"
	}
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			return r
		default:
			return '_'
		}
	}, base)
	if name[0] >= '0' && name[0] <= '9' {
		return "_" + name
	}
	return name
}
