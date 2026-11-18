package engine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestComputationBatchPreservesSequentialHistoryTrendsAndEvents(t *testing.T) {
	ctx := context.Background()
	host := config.Host{Items: []config.Item{
		{Key: "counter", ValueType: "uint", Preprocessing: []config.Step{{Type: "SIMPLE_CHANGE"}}},
		{Key: "dependent", Mode: "dependent", Master: "counter", ValueType: "uint"},
	}, Triggers: []config.Trigger{{ID: "high", Name: "High counter", Expression: "sum(//dependent,#2)>12"}}}
	const start = int64(1700000000)
	type observed struct {
		history    [][]store.Sample
		trend      string
		events     []string
		eventKinds []string
	}
	run := func(batched bool) observed {
		t.Helper()
		e, snap, path := semanticEngine(t, host)
		e.eventClock = func() time.Time { return time.Unix(start, 0) }
		var inputs []wire.Value
		for i, sample := range []struct {
			value  string
			offset int64
		}{{"100", 0}, {"104", 1}, {"111", 1}, {"126", 2}, {"127", 3}, {"128", 4}, {"129", 1}} {
			inputs = append(inputs, wire.Value{ID: uint64(i + 1), Key: "counter", Value: &sample.value, Clock: start + sample.offset})
		}
		if accepted, rejected, err := e.Store.Accept(ctx, snap, "h", "session", inputs); err != nil || accepted != len(inputs) || rejected != 0 {
			t.Fatal(accepted, rejected, err)
		}
		before, err := e.Store.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if batched {
			if err := e.processBatch(ctx); err != nil {
				t.Fatal(err)
			}
			after, err := e.Store.Status(ctx)
			if err != nil || after["inbox"] != 0 || after["wal_sequence"]-before["wal_sequence"] != 1 {
				t.Fatalf("expected one computation commit: %v, %v", after, err)
			}
			e.Store.Close()
			e.Store, err = store.Open(path, 10000)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.Store.Close)
		} else {
			drainSemantic(t, e)
		}
		var got observed
		for _, item := range snap.Hosts[0].Items[:2] {
			history, err := e.Store.History(ctx, item.ID, 0, -1)
			if err != nil {
				t.Fatal(err)
			}
			got.history = append(got.history, history)
		}
		got.trend, err = e.Store.State(ctx, trendKey(snap.Hosts[0].Items[0].ID, start/3600*3600, "uint"))
		if err != nil || got.trend == "" {
			t.Fatal(got.trend, err)
		}
		batch, err := e.Store.Batch(ctx, "keyevent", 100)
		if err != nil {
			t.Fatal(err)
		}
		decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
		defer point.PutDecoder(decoder)
		points, err := decoder.Decode(batch.Payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range points {
			got.events = append(got.events, p.GetTag("df_event_id")+"/"+p.GetTag("df_fault_id"))
			got.eventKinds = append(got.eventKinds, p.GetTag("event_kind"))
		}
		return got
	}
	serial, batched := run(false), run(true)
	if !reflect.DeepEqual(serial.eventKinds, []string{"trigger_problem", "trigger_recovery"}) || !reflect.DeepEqual(serial, batched) {
		t.Fatalf("serial=%+v, batch=%+v", serial, batched)
	}
}

func TestPassiveObservationPreservesUnrelatedBatch(t *testing.T) {
	ctx := t.Context()
	e, s, _ := semanticEngine(t, config.Host{Address: "127.0.0.1:10050", Items: []config.Item{{Key: "k", ValueType: "uint"}, {Key: "passive", Mode: "passive", ValueType: "text"}}})
	v := "5"
	values := make([]wire.Value, 32)
	for i := range values {
		values[i] = wire.Value{Key: "k", Value: &v, Clock: 1700000000 + int64(i)}
	}
	if count, _, err := e.Store.Accept(ctx, s, "h", "", values); err != nil || count != 32 {
		t.Fatal(count, err)
	}
	batch, err := e.Store.BeginComputation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	view := context.WithValue(ctx, computationKey{}, batch)
	for i := range batch.Inputs {
		in := &batch.Inputs[i]
		r, err := e.Process(view, in)
		if err != nil {
			t.Fatal(err)
		}
		ok, err := batch.Stage(ctx, in, r)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	var passiveID int64
	for _, it := range s.Hosts[0].Items {
		if it.Mode == "passive" {
			passiveID = it.ID
		}
	}
	if _, _, err = e.Store.AcceptPassive(ctx, s, "h", passiveID, nil, true, 1700000001); err != nil {
		t.Fatal(err)
	}
	if err = batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := e.Store.Status(ctx)
	if err != nil || st["inbox"] != 0 || st["history"] != 32 {
		t.Fatal(st, err)
	}
}
