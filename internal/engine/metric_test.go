package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestNumericSamplesUseIndependentMeasurements(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{
		Macros: map[string]string{"{$LOAD_KEY}": "system.cpu.load"},
		Tags:   config.Tags{"env": {"test"}, "count": {"host-label"}, "value_float": {"float-label"}, "role": {"worker"}},
		Items: []config.Item{
			{Key: "{$LOAD_KEY}[all,avg1]", ValueType: "float"},
			{Key: "system.uptime", ValueType: "uint"},
			{Key: "net.if.in[eth0]", ValueType: "uint", Tags: config.Tags{"device": {"eth0"}, "role": {"edge", "worker"}}},
			{Key: "net.if.in[eth1]", ValueType: "uint", Tags: config.Tags{"device": {"eth1"}}},
			{Key: "9Custom-Uptime[seconds]", Mode: "dependent", Master: "system.uptime", ValueType: "uint"},
			{Key: "custom.key", ValueType: "uint", Measurement: "custom-metrics", Field: "count"},
			{Key: "[legacy]", ValueType: "uint"},
		},
	})
	ctx := context.Background()
	const clock, ns = int64(1700000000), int64(123456789)
	load, uptime, eth0, eth1, custom, legacy := "1.25", "9007199254740993", "10", "11", "12", "13"
	input := []wire.Value{
		{Key: "system.cpu.load[all,avg1]", Value: &load, Clock: clock, NS: ns},
		{Key: "system.uptime", Value: &uptime, Clock: clock, NS: ns},
		{Key: "net.if.in[eth0]", Value: &eth0, Clock: clock, NS: ns},
		{Key: "net.if.in[eth1]", Value: &eth1, Clock: clock, NS: ns},
		{Key: "custom.key", Value: &custom, Clock: clock, NS: ns},
		{Key: "[legacy]", Value: &legacy, Clock: clock, NS: ns},
	}
	if accepted, failed, err := e.Store.Accept(ctx, snap, "h", "", input); err != nil || failed != 0 || accepted != len(input) {
		t.Fatal(accepted, failed, err)
	}
	drainSemantic(t, e)
	batch, err := e.Store.Batch(ctx, "metric", 20)
	if err != nil {
		t.Fatal(err)
	}
	decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(decoder)
	metrics, err := decoder.Decode(batch.Payload)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		measurement string
		field       string
		value       any
		device      string
	}{
		"system.cpu.load[all,avg1]": {measurement: "system", field: "system.cpu.load.all.avg1", value: float64(1.25)},
		"system.uptime":             {measurement: "system", field: "system.uptime", value: uint64(9007199254740993)},
		"net.if.in[eth0]":           {measurement: "net", field: "net.if.in.eth0", value: uint64(10), device: "eth0"},
		"net.if.in[eth1]":           {measurement: "net", field: "net.if.in.eth1", value: uint64(11), device: "eth1"},
		"9Custom-Uptime[seconds]":   {measurement: "9Custom-Uptime", field: "9Custom-Uptime.seconds", value: uint64(9007199254740993)},
		"custom.key":                {measurement: "custom-metrics", field: "count", value: uint64(12)},
		"[legacy]":                  {measurement: "zabbix_item", field: "value.legacy", value: uint64(13)},
	}
	for _, p := range metrics {
		key := p.GetTag("item_key")
		expected, ok := want[key]
		if !ok {
			t.Fatalf("unexpected metric %s", p.LineProto())
		}
		if p.Name() != expected.measurement || p.Get(expected.field) != expected.value ||
			p.GetTag("host") != "h" || p.GetTag("env") != "test" || p.GetTag("device") != expected.device ||
			p.Time().UnixNano() != clock*1e9+ns {
			t.Errorf("item %q: want %+v with original timestamp and tags, got %s", key, expected, p.LineProto())
		}
		if key == "net.if.in[eth0]" && p.GetTag("role") != `["edge","worker"]` {
			t.Errorf("merged roles lost: %s", p.LineProto())
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Fatalf("missing metrics: %v", want)
	}
}

func TestMetricIdentitySurvivesDataWayTagLimits(t *testing.T) {
	// The keys differ beyond DataWay's tag limit and the shortened prefix cuts
	// through a UTF-8 character.
	prefix := "sensor.value[/" + strings.Repeat("界", 350)
	host := config.Host{
		Tags: config.Tags{"host": {"custom-host"}, "item_key": {"custom-item"}},
		Items: []config.Item{
			{Key: prefix + "a]", ValueType: "uint", Field: "item_key"},
			{Key: prefix + "b]", ValueType: "uint", Field: "host"},
		},
	}
	for i := range 256 {
		host.Tags[fmt.Sprintf("label_%03d", i)] = []string{"metadata"}
	}
	e, snap, _ := semanticEngine(t, host)
	for _, item := range host.Items {
		feedSemantic(t, e, snap, item.Key, "42", 1700000000, 0)
	}
	batch, err := e.Store.Batch(t.Context(), "metric", 10)
	if err != nil {
		t.Fatal(err)
	}
	decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(decoder)
	metrics, err := decoder.Decode(batch.Payload)
	if err != nil || len(metrics) != len(host.Items) {
		t.Fatal(metrics, err)
	}
	firstKey := metrics[0].GetTag("item_key")
	if firstKey == metrics[1].GetTag("item_key") {
		t.Fatal("long item keys became the same time series")
	}
	for _, p := range metrics {
		key := p.GetTag("item_key")
		if len(key) > 1024 || !utf8.ValidString(key) || !strings.HasPrefix(key, "sensor.value[") {
			t.Fatalf("invalid item identity %q", key)
		}
		if p.Name() != "sensor" || p.GetTag("host") != "h" || p.Get("value_uint") != uint64(42) || len(p.Tags()) != 256 {
			t.Fatalf("metric lost its identity or numeric field: %s", p.LineProto())
		}
	}
}

func TestZabbixGetsOriginalObservationBeforeMappedOutputs(t *testing.T) {
	ctx := t.Context()
	key := "vfs.fs.size[/,free]"
	e, original, _ := semanticEngine(t, config.Host{Items: []config.Item{
		{Key: key, ValueType: "float", Measurement: "remapped", Field: "bytes", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"8"}}}},
		{Key: "derived", Mode: "dependent", Master: key, ValueType: "float"},
	}})
	snap := *original
	targets := *snap.Dataway
	targets.ZabbixServer.Enabled = true
	snap.Dataway = &targets
	if err := e.Store.Apply(ctx, &snap); err != nil {
		t.Fatal(err)
	}
	var id int64
	for _, item := range snap.Hosts[0].Items {
		if item.Key == key {
			id = item.ID
		}
	}
	raw := "1.2500e+01"
	sample := wire.Value{ID: 17, ItemID: id, Value: &raw, Clock: 1700000000, NS: 123456789}
	for i := 0; i < 2; i++ {
		n, f, err := e.Store.AcceptAgent(ctx, &snap, "h", "session", []wire.Value{sample})
		if n != 1 || f != 0 || err != nil {
			t.Fatal(n, f, err)
		}
	}
	checkRaw := func() {
		t.Helper()
		batch, err := e.Store.Batch(ctx, "zabbix_server", 20)
		if err != nil || len(batch.IDs) != 1 {
			t.Fatal("unexpected raw batch", batch.IDs, err)
		}
		var got wire.SenderValue
		err = json.Unmarshal(batch.Payload, &got)
		want := wire.SenderValue{Host: "h", Key: key, Value: raw, Clock: sample.Clock, NS: sample.NS}
		if err != nil || got != want {
			t.Fatalf("got %+v, want %+v: %v", got, want, err)
		}
	}
	checkRaw()
	drainSemantic(t, e)
	checkRaw()
	batch, err := e.Store.Batch(ctx, "metric", 20)
	if err != nil {
		t.Fatal(err)
	}
	dec := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(dec)
	pts, err := dec.Decode(batch.Payload)
	if err != nil || len(pts) != 2 {
		t.Fatal("expected mapped and dependent metrics", err)
	}
	for _, p := range pts {
		if p.Name() == "remapped" && p.Get("bytes") == float64(100) {
			return
		}
	}
	t.Fatal("mapped destination did not receive the processed value")
}
