package engine

import (
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type metricTag struct {
	name  string
	value string
}

type metricPBTemplate struct {
	ready    bool
	valTag   byte // 0x10 (Field_I), 0x18 (Field_U), or 0x21 (Field_F)
	pbPrefix []byte
	fieldKey []byte
	pbMid    []byte
	pbSuffix []byte
}

type metricOutput struct {
	measurement string
	field       string
	tags        []metricTag
	pb          metricPBTemplate
}

func compileMetricOutput(h *config.Host, it config.Item) metricOutput {
	measurement, field, discovered := mapMetricKey(it.Key, it.DiscoveryKey)
	output := metricOutput{measurement: it.Measurement, field: it.Field}
	if output.measurement == "" {
		output.measurement = measurement
	}
	switch output.field {
	case "":
		output.field = field
	case "host", "item_key":
		output.field = "value_" + it.ValueType
	}
	if output.field == "host" || output.field == "item_key" {
		output.field = "value_" + it.ValueType
	}

	values := tagValues(h, it)
	for name, value := range discovered {
		if _, exists := values[name]; !exists && name != output.field {
			values[name] = value
		}
	}
	// Put identity tags first so the point encoder retains them at its tag limit.
	output.tags = make([]metricTag, 0, len(values))
	output.tags = append(output.tags, metricTag{"host", values["host"]}, metricTag{"item_key", metricItemKey(it.Key)})
	delete(values, "host")
	delete(values, "item_key")
	delete(values, output.field)
	for _, name := range slices.Sorted(maps.Keys(values)) {
		output.tags = append(output.tags, metricTag{name, values[name]})
	}
	if it.ValueType == "float" || it.ValueType == "uint" {
		output.pb = buildMetricPBTemplate(output.measurement, output.field, output.tags, it.ValueType == "float")
	}
	return output
}

func buildMetricPBTemplate(measurement, field string, tags []metricTag, isFloat bool) metricPBTemplate {
	nTags := len(tags)
	fields := make([]point.Field, nTags+1)
	strVals := make([]point.Field_S, nTags)
	kvs := make(point.KVs, nTags+1)
	for i, tag := range tags {
		strVals[i].S = tag.value
		fields[i] = point.Field{
			Key:   tag.name,
			Val:   &strVals[i],
			IsTag: true,
		}
		kvs[i] = &fields[i]
	}
	if isFloat {
		fields[nTags] = point.Field{Key: field, Val: &point.Field_F{F: 1}}
	} else {
		fields[nTags] = point.Field{Key: field, Val: &point.Field_U{U: 1}}
	}
	kvs[nTags] = &fields[nTags]
	pt := point.NewPoint(measurement, kvs, point.WithTimestamp(1))
	pb := pt.PBPoint()
	if pb == nil {
		return metricPBTemplate{}
	}
	metricIdx := -1
	var valTag byte
	for i, f := range pb.Fields {
		if f.IsTag {
			continue
		}
		if metricIdx >= 0 || f.Type != 0 || f.Unit != "" || f.Description != "" {
			return metricPBTemplate{}
		}
		switch f.Val.(type) {
		case *point.Field_F:
			if !isFloat {
				return metricPBTemplate{}
			}
			valTag = 0x21
		case *point.Field_I:
			if isFloat {
				return metricPBTemplate{}
			}
			valTag = 0x10
		case *point.Field_U:
			if isFloat {
				return metricPBTemplate{}
			}
			valTag = 0x18
		default:
			return metricPBTemplate{}
		}
		metricIdx = i
	}
	if metricIdx < 0 {
		return metricPBTemplate{}
	}
	prefixBytes, err := (&point.PBPoint{Name: pb.Name, Fields: pb.Fields[:metricIdx]}).Marshal()
	if err != nil {
		return metricPBTemplate{}
	}
	keyBytes, err := (&point.Field{Key: pb.Fields[metricIdx].Key}).Marshal()
	if err != nil {
		return metricPBTemplate{}
	}
	var midBytes []byte
	if metricIdx+1 < len(pb.Fields) {
		midBytes, err = (&point.PBPoint{Fields: pb.Fields[metricIdx+1:]}).Marshal()
		if err != nil {
			return metricPBTemplate{}
		}
	}
	var suffixBytes []byte
	if len(pb.Warns) > 0 || len(pb.Debugs) > 0 {
		suffixBytes, err = (&point.PBPoint{Warns: pb.Warns, Debugs: pb.Debugs}).Marshal()
		if err != nil {
			return metricPBTemplate{}
		}
	}
	return metricPBTemplate{
		ready:    true,
		valTag:   valTag,
		pbPrefix: prefixBytes,
		fieldKey: keyBytes,
		pbMid:    midBytes,
		pbSuffix: suffixBytes,
	}
}

func (m metricOutput) sample(in *store.Input, valueType, value string) (store.Output, error) {
	var fVal float64
	var uVal uint64
	isFloat := valueType == "float"
	if isFloat {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return store.Output{}, err
		}
		if !finiteFloat(n) {
			return store.Output{}, fmt.Errorf("non-finite float metric %q", value)
		}
		fVal = n
	} else {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return store.Output{}, err
		}
		uVal = n
	}

	ts := in.Value.Clock*1e9 + in.Value.NS
	if m.pb.ready && ts >= 0 && isFloat == (m.pb.valTag == 0x21) && (isFloat || m.pb.valTag == 0x18 || uVal <= math.MaxInt64) {
		var valBuf [10]byte
		var valLen int
		if isFloat {
			valLen = 8
		} else {
			valLen = binary.PutUvarint(valBuf[:], uVal)
		}
		fieldInnerLen := len(m.pb.fieldKey) + 1 + valLen
		var fieldLenBuf [10]byte
		fieldLenBytes := binary.PutUvarint(fieldLenBuf[:], uint64(fieldInnerLen))
		fieldTotalLen := 1 + fieldLenBytes + fieldInnerLen

		var timeBuf [10]byte
		timeVarLen := 0
		timeTotalLen := 0
		if ts != 0 {
			timeVarLen = binary.PutUvarint(timeBuf[:], uint64(ts))
			timeTotalLen = 1 + timeVarLen
		}

		pbPointLen := len(m.pb.pbPrefix) + fieldTotalLen + len(m.pb.pbMid) + timeTotalLen + len(m.pb.pbSuffix)
		var outerLenBuf [10]byte
		outerLenBytes := binary.PutUvarint(outerLenBuf[:], uint64(pbPointLen))
		out := make([]byte, 1+outerLenBytes+pbPointLen)
		p := 0
		out[p] = 0x0a
		p++
		p += copy(out[p:], outerLenBuf[:outerLenBytes])
		p += copy(out[p:], m.pb.pbPrefix)
		out[p] = 0x12
		p++
		p += copy(out[p:], fieldLenBuf[:fieldLenBytes])
		p += copy(out[p:], m.pb.fieldKey)
		out[p] = m.pb.valTag
		p++
		if isFloat {
			binary.LittleEndian.PutUint64(out[p:], math.Float64bits(fVal))
			p += 8
		} else {
			p += copy(out[p:], valBuf[:valLen])
		}
		p += copy(out[p:], m.pb.pbMid)
		if ts != 0 {
			out[p] = 0x18
			p++
			p += copy(out[p:], timeBuf[:timeVarLen])
		}
		copy(out[p:], m.pb.pbSuffix)
		return store.Output{Category: "metric", Payload: out}, nil
	}

	// Fallback path (e.g. ts < 0, u64 > MaxInt64 warning, or rejected metric field).
	nTags := len(m.tags)
	fields := make([]point.Field, nTags+1)
	strVals := make([]point.Field_S, nTags)
	kvs := make(point.KVs, nTags+1)
	for i, tag := range m.tags {
		strVals[i].S = tag.value
		fields[i] = point.Field{
			Key:   tag.name,
			Val:   &strVals[i],
			IsTag: true,
		}
		kvs[i] = &fields[i]
	}
	if isFloat {
		fields[nTags] = point.Field{
			Key: m.field,
			Val: &point.Field_F{F: fVal},
		}
	} else {
		fields[nTags] = point.Field{
			Key: m.field,
			Val: &point.Field_U{U: uVal},
		}
	}
	kvs[nTags] = &fields[nTags]
	return encode("metric", m.measurement, kvs, ts)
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
