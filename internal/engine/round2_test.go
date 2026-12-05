package engine

import (
	"context"
	"math"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestMultiplierPrecisionAndTextNegativeMultiplier(t *testing.T) {
	ctx := context.Background()
	h := config.Host{Name: "h"}

	// High-precision uint decimal multiplier avoids float64 53-bit rounding error.
	uintItem := config.Item{
		Key:           "k",
		ValueType:     "uint",
		Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"0.1"}}},
	}
	res, err := TestItem(ctx, h, uintItem, []TestSample{{Value: "1000000000000000000", Clock: 10}})
	if err != nil || len(res) != 1 || res[0].Error != "" || res[0].Value != "100000000000000000" {
		t.Fatalf("high-precision uint multiplier failed: %+v err=%v", res, err)
	}

	// Text item with integer input and negative/fractional multiplier must not enter uint path.
	textNeg := config.Item{
		Key:           "k",
		ValueType:     "text",
		Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"-2"}}},
	}
	res, err = TestItem(ctx, h, textNeg, []TestSample{{Value: "10", Clock: 10}})
	if err != nil || len(res) != 1 || res[0].Error != "" || res[0].Value != "-20" {
		t.Fatalf("text negative multiplier failed: %+v err=%v", res, err)
	}

	textFrac := config.Item{
		Key:           "k",
		ValueType:     "text",
		Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"0.55"}}},
	}
	res, err = TestItem(ctx, h, textFrac, []TestSample{{Value: "10", Clock: 10}})
	if err != nil || len(res) != 1 || res[0].Error != "" || res[0].Value != "5.5" {
		t.Fatalf("text fractional multiplier truncated: %+v err=%v", res, err)
	}
}

func TestCheckNotSupportedSkipsPrecedingAndRunsSubsequentSteps(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{
		Items: []config.Item{{
			Key:       "k",
			ValueType: "uint",
			Preprocessing: []config.Step{
				{Type: "MULTIPLIER", Params: []string{"100"}},
				{Type: "CHECK_NOT_SUPPORTED", Params: []string{"-1"}, OnFail: "value", ErrorValue: "5"},
				{Type: "MULTIPLIER", Params: []string{"3"}},
			},
		}},
	})
	item := snap.Hosts[0].Items[0]
	results := feedSemanticUnsupported(t, e, snap, item.Key, "agent timeout", 1700000000)
	if len(results) != 1 || len(results[0].History) != 1 || results[0].History[0].Value != "15" {
		t.Fatalf("CHECK_NOT_SUPPORTED did not resume subsequent steps (want 5*3=15): %+v", results)
	}
}

func feedSemanticUnsupported(t *testing.T, e *Engine, snap *config.Snapshot, key, reason string, clock int64) []store.Result {
	t.Helper()
	ctx := context.Background()
	if _, failed, err := e.Store.Accept(ctx, snap, snap.Hosts[0].Name, "", []wire.Value{
		{Key: key, State: 1, Value: &reason, Clock: clock},
	}); err != nil || failed != 0 {
		t.Fatalf("Accept unsupported failed=%d err=%v", failed, err)
	}
	return drainSemantic(t, e)
}

func TestCounterRateNanosecondPrecisionAndPercentileValidation(t *testing.T) {
	// Samples are descending (newest first). Over a 1s window [1700000000.0, 1700000001.0]
	// with samples spanning 0.5s -> 0.5s+100ms, rate extrapolates accurately without float64 epoch drift.
	samples := []store.Sample{
		{Clock: 1700000001, NS: 0, Value: "1100"},
		{Clock: 1700000000, NS: 0, Value: "1000"},
	}
	w := historyWindow{Period: true, Since: 1700000000, End: 1700000001, NS: 0}
	v, ok := extendedHistory("rate", []string{"//x", "1s"}, samples, w, 1700000001)
	if !ok || !v.known || math.Abs(v.n-100.0) > 1e-6 {
		t.Fatalf("counterRate 1s precision lost: got=%+v ok=%v", v, ok)
	}
	// Sub-second nanosecond spacing at epoch 1.7e9 (100ns apart):
	// float64(1700000000)+100e-9 loses sub-microsecond precision, whereas int64 Clock/NS subtraction stays exact!
	subSamples := []store.Sample{
		{Clock: 1700000000, NS: 500_000_100, Value: "1001"},
		{Clock: 1700000000, NS: 500_000_000, Value: "1000"},
	}
	subW := historyWindow{Period: true, Since: 1700000000, End: 1700000001, NS: 0}
	sv, ok := extendedHistory("rate", []string{"//x", "1s"}, subSamples, subW, 1700000001)
	if !ok || !sv.known || math.IsNaN(sv.n) || math.IsInf(sv.n, 0) || sv.n <= 0 {
		t.Fatalf("counterRate sub-microsecond precision failed: got=%+v ok=%v", sv, ok)
	}

	// Percentile out of [0,100], NaN, or wrong arity must return unknown.
	for _, args := range [][]string{
		{"//x", "5m"},
		{"//x", "5m", "-1"},
		{"//x", "5m", "101"},
		{"//x", "5m", "NaN"},
	} {
		pv, ok := extendedHistory("percentile", args, samples, w, 1700000000)
		if !ok || pv.known {
			t.Fatalf("percentile(%v) should be unknown, got %+v ok=%v", args, pv, ok)
		}
	}
}

func TestJSONPathMissingOperandVsNullAndEmptyString(t *testing.T) {
	// Missing property must NOT match == "" or < "a", while matching == null per native Zabbix semantics.
	doc := `[{"a":""},{"a":null},{"b":1}]`
	if got, err := jsonPath(doc, `$[?(@.a == "")].a`); err != nil || got != `[""]` {
		t.Fatalf("missing field matched empty string: got=%q err=%v", got, err)
	}
	if got, err := jsonPath(`[{"a":"0"},{"b":1}]`, `$[?(@.a < "a")].a`); err != nil || got != `["0"]` {
		t.Fatalf("missing field matched < \"a\": got=%q err=%v", got, err)
	}
	if got, err := jsonPath(doc, `$[?(@.a == null)]`); err != nil || got != `[{"a":null},{"b":1}]` {
		t.Fatalf("unexpected null filter result: got=%q err=%v", got, err)
	}
}

func TestValueFunctionsOverflowPrecisionAndHistogramValidation(t *testing.T) {
	// Numeric strings measure string byte/bit length; integer numbers measure integer byte/bit width.
	for formula, want := range map[string]string{
		`bytelength("256")`: "3",
		`bitlength("256")`:  "24",
		`bytelength(256)`:   "2",
		`bitlength(256)`:    "9",
	} {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatalf("parse %s: %v", formula, err)
		}
		got := tree.eval(nil)
		if !got.known || valueString(got) != want {
			t.Fatalf("%s = %+v, want %s", formula, got, want)
		}
	}
	// round/truncate at >= 1<<53 must keep exact integer value without overflowing.
	for _, formula := range []string{`round(9007199254740992,2)`, `truncate(9007199254740992,2)`} {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatalf("parse %s: %v", formula, err)
		}
		got := tree.eval(nil)
		if !got.known || got.n != 9007199254740992 {
			t.Fatalf("%s = %+v, want 9007199254740992", formula, got)
		}
	}

	// Normalized statistics must not overflow float64 at 1e100.
	if s := statistics("stddevpop", []float64{1e100, 3e100}); !s.known || math.IsInf(s.n, 0) || math.IsNaN(s.n) || math.Abs(s.n-1e100)/1e100 > 1e-12 {
		t.Fatalf("stddevpop overflowed at 1e100: %+v", s)
	}
	if s := statistics("varpop", []float64{1e100, 3e100}); !s.known || math.IsInf(s.n, 0) || math.IsNaN(s.n) {
		t.Fatalf("varpop overflowed at 1e100: %+v", s)
	}

	// histogram_quantile must reject unknown or vector arguments cleanly.
	if got := histogramQuantile([]val{{n: 0.5, known: true}, {known: false}, {n: 1, known: true}}); got.known {
		t.Fatalf("histogramQuantile accepted unknown arg: %+v", got)
	}
	if got := histogramQuantile([]val{{n: 0.5, known: true}, {vec: []val{{n: 1, known: true}}, known: true}, {n: 1, known: true}}); got.known {
		t.Fatalf("histogramQuantile accepted vector arg: %+v", got)
	}
}
