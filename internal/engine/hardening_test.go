package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestHostObjectTimerEvaluatesAllHosts(t *testing.T) {
	c := config.Config{HostObjects: &config.HostObjects{Interval: "60s"}, Hosts: []config.Host{
		{Name: "a", Allowed: []string{"127.0.0.1"}, Triggers: []config.Trigger{{ID: "first", Expression: "now()>0"}}},
		{Name: "b", Allowed: []string{"127.0.0.1"}, Triggers: []config.Trigger{{ID: "second", Expression: "now()>0"}}},
	}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(t.Context(), snap); err != nil {
		t.Fatal(err)
	}
	if !snap.Hosts[0].Items[0].HostObjectItem {
		t.Fatal("expected a supplemental check as the timer target")
	}
	if err = s.QueueTimer(t.Context(), snap); err != nil {
		t.Fatal(err)
	}
	results := drainSemantic(t, &Engine{Store: s})
	events := eventPoints(t, results)
	if len(events) != 2 || events[0].GetTag("host") == events[1].GetTag("host") {
		t.Fatalf("got %d distinct-host timer events", len(events))
	}
	for key := range results[0].State {
		if strings.HasPrefix(key, "hostobject:sample:") {
			t.Fatal("timer recorded an observation", key)
		}
	}
}

func TestOversizedEventValuesCommitAndRecover(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "msg", ValueType: "text"}}, Triggers: []config.Trigger{{
		ID: "large", Expression: "length(last(//msg))>0", EventName: "⚠{ITEM.VALUE}", Tags: config.Tags{"{ITEM.VALUE}": {"{ITEM.LASTVALUE}"}, "sample": {"{ITEM.VALUE}"}}}}})
	v := strings.Repeat("界", (4<<20)/3+1)
	out := eventPoints(t, feedSemantic(t, e, snap, "msg", v, 1700000000, 0))
	if len(out) != 1 || out[0].Get("df_title") != "⚠"+strings.Repeat("界", 2047) || out[0].GetTag("sample") != strings.Repeat("界", 255) {
		t.Fatal("large event lost its rune-bounded name or tag")
	}
	raw, err := e.Store.State(t.Context(), "trigger:h:large")
	if err != nil {
		t.Fatal(err)
	}
	var state triggerState
	if err = json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if !state.FaultTags[state.Fault].Has(strings.Repeat("界", 255), strings.Repeat("界", 255)) {
		t.Fatal("durable name or value truncated at a byte boundary")
	}
	out = eventPoints(t, feedSemantic(t, e, snap, "msg", "", 1700000001, 0))
	if len(out) != 1 || out[0].GetTag("event_kind") != "trigger_recovery" {
		t.Fatal("next sample did not recover the committed problem")
	}
}

func TestLegacyMultipleFaultRetentionAndRecovery(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "multi", Expression: "last(//x)>0", EventMode: "MULTIPLE", Tags: config.Tags{"id": {"{ITEM.VALUE}"}}}}})
	ctx := t.Context()
	v := "1"
	if _, failed, err := e.Store.Accept(ctx, snap, "h", "", []wire.Value{{Key: "x", Clock: 1700000000, Value: &v}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := triggerState{Problem: true, FaultNames: map[string]string{}, FaultTags: map[string]config.Tags{}}
	for i := range maxOpenFaults + 2 {
		id := fmt.Sprintf("%032x", i)
		state.Fault = id
		state.Faults = append(state.Faults, id)
		state.FaultNames[id] = "old"
		state.FaultTags[id] = config.Tags{"id": {"old"}}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Commit(ctx, in, store.Result{State: map[string]string{"trigger:h:multi": string(raw)}}); err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, snap, "x", "1", 1700000001, 0)
	rawState, err := e.Store.State(ctx, "trigger:h:multi")
	if err != nil {
		t.Fatal(err)
	}
	var retained triggerState
	if err = json.Unmarshal([]byte(rawState), &retained); err != nil {
		t.Fatal(err)
	}
	if len(retained.Faults) != maxOpenFaults || len(retained.FaultTags) != maxOpenFaults || len(retained.FaultNames) != maxOpenFaults || retained.Faults[0] != state.Faults[3] {
		t.Fatal("oldest fault or its metadata was retained")
	}
	if _, ok := retained.FaultTags[state.Faults[1]]; ok {
		t.Fatal("evicted fault retained tags")
	}
	if got := len(eventPoints(t, feedSemantic(t, e, snap, "x", "0", 1700000002, 0))); got != maxOpenFaults {
		t.Fatal("recovery count", got)
	}
}

func TestTrendTriggerValueHourlyDedup(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: "7.0", Items: []config.Item{{Key: "x", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "hour", EventMode: "MULTIPLE", Expression: "trendavg(//x,1h:now/h)>0 and {TRIGGER.VALUE}>=0"}}})
	const start = int64(1700000000 / 3600 * 3600)
	feedSemantic(t, e, snap, "x", "10", start, 0)
	for i := range 2 {
		if err := e.Store.QueueTimer(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
		in, err := e.Store.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		in.Value.Clock = start + 3600 + int64(i)
		result, err := e.Process(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		if err = e.Store.Commit(t.Context(), in, result); err != nil {
			t.Fatal(err)
		}
		if n := len(eventPoints(t, []store.Result{result})); n != 1-i {
			t.Fatal("events in same hour", i, n)
		}
	}
}

func TestPlanLRUConcurrentReaders(t *testing.T) {
	e := &Engine{}
	var wg sync.WaitGroup
	plans := make([]*executionPlan, 16)
	for i := range plans {
		s := &config.Snapshot{Revision: int64(i + 1)}
		var err error
		plans[i], err = e.compiled(s)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range plans {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				p, err := e.compiled(&config.Snapshot{Revision: int64(i + 1)})
				if err != nil || p != plans[i] {
					t.Errorf("cache missed warm revision %d", i+1)
					return
				}
			}
		}()
	}
	wg.Wait()
	for i := range plans {
		_, _ = e.compiled(&config.Snapshot{Revision: int64(i + 1)})
	}
	_, _ = e.compiled(&config.Snapshot{Revision: 17})
	if got, _ := e.compiled(&config.Snapshot{Revision: 1}); got == plans[0] {
		t.Fatal("oldest revision was not evicted")
	}
}

func TestJSONPathLimitsAndSelectionOrder(t *testing.T) {
	// Use a small shared document to check the encoded size guard without
	// allocating a large input or materializing the expanded result.
	large := strings.Repeat("界", 16384)
	repeated := make([]any, 700)
	for i := range repeated {
		repeated[i] = large
	}
	if _, err := selectedJSONText(repeated, "$[*]"); err == nil {
		t.Fatal("oversized output accepted")
	}
	wide := make([]any, maxJSONPathMatches/2+1)
	for i := range wide {
		wide[i] = map[string]any{"x": 1}
	}
	if _, _, err := selectJSON(wide, wide, "$[*].x", false); err == nil {
		t.Fatal("cumulative match limit reset at a segment boundary")
	}
	for path, want := range map[string]string{"$[-1,0,2]": "[0,2,3]", "$[-9:-1]": "[0,1,2]", "$[-1]~": "3"} {
		got, err := jsonPath("[0,1,2,3]", path)
		if err != nil || got != want {
			t.Fatal(path, got, want, err)
		}
	}
	for _, v := range []any{"<>&\t界\u2028", []any{nil, true, false, map[string]any{"x": "\x00\n"}}, string([]byte{0xff})} {
		b, err := json.Marshal(v)
		if err != nil || jsonSize(v, len(b)) != len(b) {
			t.Fatal("escaped JSON size", string(b), err)
		}
	}
}

func TestPreprocessingResourceAndFiniteBounds(t *testing.T) {
	get := func(string) (string, error) { return "", nil }
	for _, step := range []config.Step{{Type: "REPLACE", Params: []string{"", "xxxxxxxxxxxxxxxx"}}, {Type: "STR_REPLACE", Params: []string{"x", "xxxxxxxxxxxxxxxxx"}}} {
		item := config.Item{ValueType: "text", Preprocessing: []config.Step{step}}
		if _, _, err := preprocessAt(t.Context(), item, strings.Repeat("x", 2<<20), 1, 0, get, map[string]string{}); err == nil {
			t.Fatal(step.Type, "accepted oversized output")
		}
	}
	item := config.Item{ValueType: "text", Preprocessing: []config.Step{{Type: "REGEX", Params: []string{"(?s)^.*$", strings.Repeat(`\0`, 33)}}}}
	if _, _, err := preprocessAt(t.Context(), item, strings.Repeat("x", 1<<20), 1, 0, get, map[string]string{}); err == nil {
		t.Fatal("oversized regex replacement accepted")
	}
	for _, kind := range []string{"MULTIPLIER", "SIMPLE_CHANGE", "CHANGE_PER_SECOND"} {
		for _, bad := range []string{"NaN", "+Inf", "-Inf"} {
			state := map[string]string{}
			item := config.Item{ValueType: "float", Preprocessing: []config.Step{{Type: kind, Params: []string{"2"}}}}
			if _, _, err := preprocessAt(t.Context(), item, bad, 1, 0, get, state); err == nil {
				t.Fatal(kind, bad)
			}
			for _, v := range state {
				if v != "" {
					t.Fatal("nonfinite baseline persisted", kind, v)
				}
			}
		}
	}
	for _, csv := range []string{strings.Repeat("x,", 10000) + "x", strings.Repeat("x\n", 100001)} {
		if _, err := csvToJSON(csv, ",", "", false); err == nil {
			t.Fatal("CSV resource limit was not applied")
		}
	}
	header := strings.Repeat("k", 64<<10)
	if _, err := csvToJSON(header+"\n"+strings.Repeat("v\n", 512), ",", "", true); err == nil {
		t.Fatal("repeated CSV headers exceeded output budget")
	}
}

func TestExpressionShortCircuitAndCenteredPrediction(t *testing.T) {
	for _, tc := range []struct {
		formula string
		known   bool
		want    float64
		calls   int
	}{
		{"0 and last(//x)", true, 0, 0}, {"1 or last(//x)", true, 1, 0}, {"last(//x) and 1", false, 0, 1}, {"0 or last(//x)", false, 0, 1},
	} {
		tree, err := parseExpression(tc.formula)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		v := tree.eval(func(string, []string) val { calls++; return val{known: true, vector: true} })
		if calls != tc.calls || v.known != tc.known || v.n != tc.want {
			t.Fatal(tc.formula, v, calls)
		}
	}
	base := 1e9
	for _, fit := range []string{"linear", "polynomial1", "exponential", "logarithmic", "power"} {
		ts := []float64{base, base + 1, base + 2}
		ys := []float64{2, 4, 6}
		if fit == "exponential" || fit == "power" {
			ys = []float64{2, 4, 8}
		}
		m, ok := fitPrediction(ts, ys, predictionOptions{degree: 1, fit: fit})
		if !ok || m.center == 0 || math.Abs(m.value(ts[1])-ys[1]) > 1e-4 {
			t.Fatal(fit, m, m.value(ts[1]))
		}
	}
}

func TestSharedMasterPreprocessing(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{
		{Key: "master", ValueType: "text"},
		{Key: "filtered", Mode: "dependent", Master: "master", ValueType: "text", Preprocessing: []config.Step{{Type: "JSONPATH", Params: []string{"$.rows[?(@.v==2)].v.first()"}}}},
		{Key: "name", Mode: "dependent", Master: "master", ValueType: "text", Preprocessing: []config.Step{{Type: "JSONPATH", Params: []string{"$.rows[0]~"}}}},
		{Key: "other", Mode: "dependent", Master: "master", ValueType: "text", Preprocessing: []config.Step{{Type: "JSONPATH", Params: []string{"$.rows[0]"}}, {Type: "JSONPATH", Params: []string{"$.v"}}}},
	}})
	result := feedSemantic(t, e, snap, "master", `{"rows":[{"v":1},{"v":2}]}`, 1700000000, 0)
	got := map[int64]string{}
	for _, sample := range result[0].History {
		got[sample.ItemID] = sample.Value
	}
	for _, it := range snap.Hosts[0].Items {
		if want, ok := map[string]string{"filtered": "2", "name": "0", "other": "1"}[it.Key]; ok && got[it.ID] != want {
			t.Fatal(it.Key, got[it.ID], want)
		}
	}

	walk := ".1.3.6.1.2.10 = Hex-STRING: 01 FF\n.1.3.6.1.2.2 = STRING: two\n.1.3.6.1.2.5 = Hex-STRING: \"01  \""
	cache := &parsedPayload{raw: walk}
	for _, tc := range []struct {
		kind string
		args []string
	}{{"SNMP_WALK_VALUE", []string{".1.3.6.1.2.10", "2"}}, {"SNMP_WALK_TO_JSON", []string{"v", ".1.3.6.1.2", "0"}}, {"SNMP_WALK_VALUE", []string{".1.3.6.1.2.5", "2"}}} {
		want, werr := snmp.Preprocess(tc.kind, walk, tc.args)
		got, err := cache.walkValue(tc.kind, tc.args)
		if got != want || fmt.Sprint(err) != fmt.Sprint(werr) {
			t.Fatal(tc, got, err, want, werr)
		}
	}
}

func TestPrometheusStreamingResults(t *testing.T) {
	data := "# HELP m measured\n# TYPE m gauge\nm{slot=\"a\"} 2\nm{slot=\"b\"} 4\nother 5\n"
	cache := &parsedPayload{raw: data}
	for _, q := range []struct{ pattern, op, out, want string }{
		{"m", "function", "sum", "6"}, {"m", "function", "avg", "3"}, {"m", "function", "min", "2"}, {"m", "function", "max", "4"}, {"m", "function", "count", "2"},
		{"m == 4", "label", "slot", "b"}, {`{__name__="m",slot="a"}`, "value", "", "2"}, {"missing", "function", "count", "0"},
	} {
		got, err := prometheusPreprocess(data, q.pattern, q.op, q.out, false, cache)
		if err != nil || got != q.want {
			t.Fatal(q, got, err)
		}
	}
	if _, err := prometheusPreprocess(data, "m", "value", "", false, nil); err == nil {
		t.Fatal("duplicate value accepted")
	}
	raw, err := prometheusPreprocess(data, "m", "", "", true, cache)
	var rows []prometheusRow
	if err != nil || json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 2 || rows[0].Help != "measured" || rows[1].Type != "gauge" {
		t.Fatal(raw, err)
	}
}

func BenchmarkSharedMasterJSONPath(b *testing.B) {
	rows := strings.Repeat(`{"key":"value"},`, 8192)
	input := `{"rows":[` + strings.TrimSuffix(rows, ",") + `]}`
	for _, shared := range []bool{false, true} {
		b.Run("cached="+strconv.FormatBool(shared), func(b *testing.B) {
			for b.Loop() {
				p := &parsedPayload{raw: input}
				for i := range 8 {
					path := fmt.Sprintf("$.rows[%d].key", i)
					var err error
					if shared {
						_, err = p.jsonPath(path)
					} else {
						_, err = jsonPath(input, path)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestNestedDiscoverySharedRowByteBudget(t *testing.T) {
	h := config.Host{Name: "owner", SemanticsVersion: "7.4"}
	var prototypes []config.Item
	for i := range 40 {
		prototypes = append(prototypes, config.Item{Key: fmt.Sprintf("nested%d", i), Mode: "nested", ValueType: "text", Discovery: &config.Discovery{}})
	}
	for _, child := range []bool{false, true} {
		d := &config.Discovery{Prototypes: prototypes}
		if child {
			d = &config.Discovery{Hosts: []config.HostPrototype{{ID: "p", Host: config.Host{Name: "child", Allowed: []string{"127.0.0.1"}, Items: prototypes}}}}
		}
		rule := config.Item{ID: 1, Discovery: d}
		result, err := discover(&h, rule, "[{}]", 1, nil, 1)
		if err != nil || len(result.Nested) != len(prototypes) {
			t.Fatalf("child=%t: missing small nested rows: %v", child, err)
		}
		payload := "[{\"padding\":\"" + strings.Repeat("x", 1<<20) + "\"}]"
		result, err = discover(&h, rule, payload, 1, nil, 1)
		if err == nil || !strings.Contains(err.Error(), "nested expansion") || result != nil {
			t.Fatalf("child=%t: oversized nested expansion accepted: %v", child, err)
		}
	}
}

func TestStateValuesMergesCommittedStagedAndPending(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "uint"}}})
	ctx := t.Context()
	value := "1"
	var samples []wire.Value
	for i := range 3 {
		samples = append(samples, wire.Value{Key: "x", Value: &value, Clock: 1700000000 + int64(i)})
	}
	if accepted, _, err := e.Store.Accept(ctx, snap, "h", "", samples); err != nil || accepted != 3 {
		t.Fatal(accepted, err)
	}
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Commit(ctx, in, store.Result{State: map[string]string{"one": "persisted", "two": "old", "three": "old"}}); err != nil {
		t.Fatal(err)
	}
	batch, err := e.Store.BeginComputation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := batch.Stage(ctx, &batch.Inputs[0], store.Result{State: map[string]string{"two": "staged", "three": "staged"}}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	keys := []string{"one", "two", "three", "missing", "two"}
	got, err := e.stateValues(context.WithValue(ctx, computationKey{}, batch), keys, map[string]string{"three": ""})
	if err != nil || !slices.Equal(got, []string{"persisted", "staged", "", "", "staged"}) {
		t.Fatal(got, err)
	}
}

func TestJSWaveDefersCollidingSlots(t *testing.T) {
	var items []config.Item
	for i := range 5 {
		items = append(items, config.Item{Key: fmt.Sprintf("js%d", i), ValueType: "uint", Preprocessing: []config.Step{{Type: "JAVASCRIPT", Params: []string{"return value;"}}}})
	}
	e, snap, _ := semanticEngine(t, config.Host{Items: items})
	var slot [4]*config.Item
	for i := range snap.Hosts[0].Items {
		it := &snap.Hosts[0].Items[i]
		k := it.ID % 4
		if prior := slot[k]; prior != nil {
			inputs := []store.Input{{ItemID: prior.ID, Revision: snap.Revision}, {ItemID: it.ID, Revision: snap.Revision}}
			if done, err := e.processIndependent(t.Context(), inputs); err != nil || done {
				t.Fatal("colliding workers scheduled", done, err)
			}
			return
		}
		slot[k] = it
	}
	t.Fatal("no worker collision in fixture")
}

func TestHistoryMatchingPreservesPrecisionAndFindStopsEarly(t *testing.T) {
	samples := []store.Sample{{Type: "uint", Value: "18446744073709551615"}, {Type: "float", Value: "1.0000000000000000001"}, {Type: "float", Value: "2"}}
	for _, tc := range []struct {
		op, pattern string
		want        int
	}{{"eq", "18446744073709551614", 0}, {"gt", "1", 3}, {"eq", "1.0000000000000000001", 1}, {"gt", "1.0000000000000000002", 2}} {
		n, err := countMatching(samples, []string{"//x", "#3", tc.op, tc.pattern}, nil)
		if err != nil || n != tc.want {
			t.Fatal(tc, n, err)
		}
	}
	for _, pattern := range []string{"NaN", "0x1p0"} {
		if _, err := countMatching(samples, []string{"//x", "#3", "gt", pattern}, nil); err == nil {
			t.Fatal("accepted non-decimal", pattern)
		}
	}
	samples = []store.Sample{{Type: "uint", Value: "15"}, {Type: "text", Value: "text"}}
	if n, err := matchSamples(samples, []string{"//x", "#2", "bitand", "3/3"}, nil, true); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestOutOfOrderCounterBaseline(t *testing.T) {
	for _, step := range []string{"SIMPLE_CHANGE", "CHANGE_PER_SECOND"} {
		it := config.Item{ValueType: "float", Preprocessing: []config.Step{{Type: step}}}
		results, err := TestItem(t.Context(), config.Host{Name: "h"}, it, []TestSample{{Value: "10", Clock: 10}, {Value: "20", Clock: 20}, {Value: "15", Clock: 15}, {Value: "21", Clock: 20.000000001}})
		if err != nil || len(results) != 4 || !results[2].Discarded || results[3].Error != "" {
			t.Fatal(step, results, err)
		}
		got, err := strconv.ParseFloat(results[3].Value, 64)
		want := 6.0
		if step == "CHANGE_PER_SECOND" {
			want /= 5.000000001
		}
		if err != nil || math.Abs(got-want) > 1e-10 {
			t.Fatal(step, got, want, err)
		}
	}
}
func TestJSONPathMissingComparedToNull(t *testing.T) {
	input := `[{"n":null,"id":1},{"n":"null","id":2},{"id":3}]`
	got, err := jsonPath(input, "$[?(@.n == @.absent)].id")
	if err != nil || got != "[1,3]" {
		t.Fatal(got, err)
	}
}

func TestFunctionMacroUsesEvaluatedHistoryCall(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "t", Expression: "avg(//x,#100)>0 or last(//x)>5", EventName: "{FUNCTION.VALUE1}/{FUNCTION.VALUE2}"}}})
	snap, plan, err := e.processingPlan(t.Context(), snap.Revision)
	if err != nil {
		t.Fatal(err)
	}
	tp := plan.triggers[0]
	var calls []string
	evaluate := memoizeExpressionCalls(func(fn string, args []string) val {
		calls = append(calls, fn)
		if fn == "avg" {
			return num(10)
		}
		return num(3)
	})
	if v := tp.expression.eval(evaluate); !v.known || v.n != 1 {
		t.Fatal(v)
	}
	values, err := e.eventValues(context.WithValue(t.Context(), executionPlanKey{}, plan), snap, &snap.Hosts[0], tp, &store.Input{}, &store.Result{}, evaluate)
	if err != nil || values["{FUNCTION.VALUE1}"] != "10" || values["{FUNCTION.VALUE2}"] != "3" || !slices.Equal(calls, []string{"avg", "last"}) {
		t.Fatal(calls, values, err)
	}
}
