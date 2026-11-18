package engine

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestShiftedHistoryExcludesLaterSamplesBeforeCountLimit(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "counter", ValueType: "uint"}}})
	for _, sample := range []struct {
		clock int64
		value string
	}{{1000, "10"}, {1030, "20"}, {1060, "30"}, {2000, "999"}} {
		feedSemantic(t, e, snap, "counter", sample.value, sample.clock, 0)
	}
	h := &snap.Hosts[0]
	in := &store.Input{Value: wire.Value{Clock: 1060}}
	r := store.Result{State: map[string]string{}}
	for _, tc := range []struct {
		expression string
		expected   float64
	}{
		{"last(//counter)", 30}, {"last(//counter,#1:now-30s)", 20},
		{"avg(//counter,60s:now-30s)", 15}, {"count(//counter,60s:now-30s)", 2},
		{"first(//counter,60s)", 20}, {"lastclock(//counter,#2)", 1030},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			tree, err := parseExpression(tc.expression)
			if err != nil {
				t.Fatal(err)
			}
			got := tree.eval(func(fn string, args []string) val { return e.function(context.Background(), snap, h, in, &r, fn, args) })
			if !got.known || got.n != tc.expected {
				t.Fatal(got, tc.expected)
			}
		})
	}
}

func TestOversizedHistoryWindowReturnsUnknownInsteadOfPartialAggregate(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "counter", ValueType: "uint"}}})
	ctx := context.Background()
	value := "1"
	if _, _, err := e.Store.Accept(ctx, snap, "h", "", []wire.Value{{Key: "counter", Clock: 1000, Value: &value}}); err != nil {
		t.Fatal(err)
	}
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	samples := make([]store.Sample, 100001)
	for i := range samples {
		samples[i] = store.Sample{ItemID: snap.Hosts[0].Items[0].ID, Clock: 1000, NS: int64(i), Value: "1", Type: "uint"}
	}
	if err := e.Store.Commit(ctx, in, store.Result{History: samples}); err != nil {
		t.Fatal(err)
	}
	in.Value.NS = 999999999
	r := store.Result{State: map[string]string{}}
	got := e.function(ctx, snap, &snap.Hosts[0], in, &r, "sum", []string{"//counter", "1h"})
	if got.known {
		t.Fatal("truncated window returned a numerical result", got)
	}
	got = e.function(ctx, snap, &snap.Hosts[0], in, &r, "sum", []string{"//counter", "#100000"})
	if !got.known || got.n != 100000 {
		t.Fatal("valid explicit count window rejected", got)
	}
}

func TestUintCounterPrecisionAndNanosecondRate(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{
		{Key: "counter", ValueType: "uint", Preprocessing: []config.Step{{Type: "SIMPLE_CHANGE"}}},
		{Key: "rate", ValueType: "uint", Preprocessing: []config.Step{{Type: "CHANGE_PER_SECOND"}}},
	}})
	// Zabbix divides as double and then truncates to uint64, including rounding.
	for _, tc := range []struct{ key, want string }{{"counter", "1"}, {"rate", "999999999"}} {
		for index, value := range []string{"18446744073709551614", "18446744073709551615", "0", "1"} {
			v := value
			if _, failed, err := e.Store.Accept(context.Background(), snap, "h", "", []wire.Value{{Key: tc.key, Value: &v, Clock: 1700000000, NS: int64(index + 1)}}); err != nil || failed != 0 {
				t.Fatal(failed, err)
			}
			results := drainSemantic(t, e)
			if index%2 == 0 {
				if len(results[0].History) != 0 {
					t.Fatal("counter reset was not discarded", results)
				}
			} else if len(results[0].History) != 1 || results[0].History[0].Value != tc.want {
				t.Fatal(tc.key, results, tc.want)
			}
		}
	}
}

func TestActiveAvailabilityIsPinnedAndResetAsRuntimeCache(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "zabbix[host,active_agent,available]", Mode: "internal", ValueType: "uint", Delay: "1s"}}})
	ctx := context.Background()
	clock := time.Now().Unix()
	check := func(at int64, want string, queued func()) {
		t.Helper()
		if err := e.Schedule(ctx, snap, at); err != nil {
			t.Fatal(err)
		}
		if queued != nil {
			queued()
		}
		results := drainSemantic(t, e)
		if len(results) != 1 || len(results[0].History) != 1 || results[0].History[0].Value != want {
			t.Fatal(results, want)
		}
	}
	check(clock, "0", nil)
	if err := e.Store.Heartbeat(ctx, "h", 5); err != nil {
		t.Fatal(err)
	}
	clock = time.Now().Unix()
	check(clock+1, "1", nil)
	check(clock+11, "2", func() {
		if err := e.Store.Heartbeat(ctx, "h", 60); err != nil {
			t.Fatal(err)
		}
	})
	if err := e.Store.ResetRuntimeCaches(ctx); err != nil {
		t.Fatal(err)
	}
	check(clock+12, "0", nil)
}

func TestEqualTimestampArrivalChangesTriggerWithoutMergingSamples(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "high", Expression: `last(//k)>1`}}})
	for _, step := range []struct{ value, event string }{{"1", ""}, {"2", "trigger_problem"}, {"0", "trigger_recovery"}} {
		kinds := eventKinds(t, feedSemantic(t, e, snap, "k", step.value, 1700000000, 0))
		if step.event == "" && len(kinds) != 0 || step.event != "" && (len(kinds) != 1 || kinds[0] != step.event) {
			t.Fatal(step, kinds)
		}
	}
	values, err := e.Store.History(context.Background(), snap.Hosts[0].Items[0].ID, 0, 10)
	if err != nil || len(values) != 3 || values[0].Value != "0" || values[1].Value != "2" || values[2].Value != "1" {
		t.Fatal(values, err)
	}
}

func TestMultipleProblemsRecoverEveryFaultAfterReopen(t *testing.T) {
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "multi", Expression: "last(//k)>0", EventMode: "MULTIPLE"}}})
	for _, clock := range []int64{1700000000, 1700000001} {
		feedSemantic(t, e, snap, "k", "1", clock, 0)
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e.Store = s
	feedSemantic(t, e, snap, "k", "0", 1700000002, 0)
	b, err := s.Batch(context.Background(), "keyevent", 100)
	if err != nil {
		t.Fatal(err)
	}
	d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(d)
	points, err := d.Decode(b.Payload)
	if err != nil {
		t.Fatal(err)
	}
	problems, recoveries := map[string]bool{}, map[string]bool{}
	for _, p := range points {
		switch p.GetTag("event_kind") {
		case "trigger_problem":
			problems[p.GetTag("df_fault_id")] = true
		case "trigger_recovery":
			recoveries[p.GetTag("df_fault_id")] = true
		}
	}
	if len(problems) != 2 || len(recoveries) != 2 {
		t.Fatal(problems, recoveries)
	}
	for fault := range problems {
		if !recoveries[fault] {
			t.Fatal("unrecovered fault", fault)
		}
	}
}

func TestEventLogMetadataSurvivesWALReopenAndDrivesTriggers(t *testing.T) {
	key := "eventlog[Application]"
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: key, ValueType: "log"}}, Triggers: []config.Trigger{{ID: "log", Expression: `logseverity(//eventlog[Application])=4 and logeventid(//eventlog[Application],,"^4625$")=1 and logsource(//eventlog[Application],,"^Provider$")=1`}}})
	message := "Windows event payload"
	values := []wire.Value{{ID: 1, Key: key, Value: &message, Clock: 1700000000, NS: 1, Severity: 4, EventID: 4625, Source: "Provider", Timestamp: 1699999999},
		{ID: 2, Key: key, Value: &message, Clock: 1700000000, NS: 2, Severity: 2, EventID: 42, Source: "Other", Timestamp: 1699999998}}
	var kinds []string
	for _, v := range values {
		if _, failed, err := e.Store.Accept(context.Background(), snap, "h", "windows-session", []wire.Value{v}); err != nil || failed != 0 {
			t.Fatal(failed, err)
		}
		kinds = append(kinds, eventKinds(t, drainSemantic(t, e))...)
	}
	if len(kinds) != 2 || kinds[0] != "trigger_problem" || kinds[1] != "trigger_recovery" {
		t.Fatal(kinds)
	}
	e.Store.Close()
	reopened, err := store.Open(filepath.Clean(path), 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e.Store = reopened
	r := store.Result{State: map[string]string{}}
	in := &store.Input{Value: wire.Value{Clock: 1700000001}}
	for _, tc := range []struct {
		fn   string
		args []string
		want float64
	}{
		{"logseverity", []string{"//" + key, "#2"}, 4},
		{"logeventid", []string{"//" + key, "#2", `"^4625$"`}, 1},
		{"logsource", []string{"//" + key, "#2", `"^Provider$"`}, 1},
		{"logtimestamp", []string{"//" + key, "#2"}, 1699999999},
	} {
		got := e.function(context.Background(), snap, &snap.Hosts[0], in, &r, tc.fn, tc.args)
		if !got.known || got.n != tc.want {
			t.Fatal(tc.fn, got, tc.want)
		}
	}
}

func TestNodataWithDenseHistory(t *testing.T) {
	e, s, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint"}}})
	ctx := t.Context()
	value := "1"
	const n = 100001
	clock := time.Now().Unix()
	if _, _, err := e.Store.Accept(ctx, s, "h", "", []wire.Value{{Key: "k", Value: &value, Clock: clock}}); err != nil {
		t.Fatal(err)
	}
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	samples := make([]store.Sample, n)
	for i := range n {
		samples[i] = store.Sample{ItemID: in.ItemID, Type: "uint", Value: "1", Clock: clock - int64(n-1-i)}
	}
	if err = e.Store.Commit(ctx, in, store.Result{History: samples}); err != nil {
		t.Fatal(err)
	}
	r := store.Result{}
	v := e.function(ctx, s, &s.Hosts[0], in, &r, "nodata", []string{"//k", "2d"})
	if !v.known || v.n != 0 {
		t.Fail()
	}
}

func TestNegationOfNumericText(t *testing.T) {
	e, s, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "running", ValueType: "text"}}, Triggers: []config.Trigger{{ID: "t", Name: "stopped", Expression: "not last(//running)"}}})
	r := feedSemantic(t, e, s, "running", "1", 1700000000, 0)
	kinds := eventKinds(t, r)
	if slices.Contains(kinds, "trigger_problem") {
		t.Fatal("numeric text 1 raised a stopped alarm")
	}
	r = feedSemantic(t, e, s, "running", "0", 1700000001, 0)
	if !slices.Contains(eventKinds(t, r), "trigger_problem") {
		t.Fatal("numeric text 0 did not raise a stopped alarm")
	}
	r = feedSemantic(t, e, s, "running", "unknown", 1700000002, 0)
	if slices.Contains(eventKinds(t, r), "trigger_recovery") {
		t.Fatal("nonnumeric input closed the alarm")
	}
}
