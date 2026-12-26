package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestAuditEN6_TrendNonFiniteFloatNoPanic(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "f", ValueType: "float"}}})
	item := snap.Hosts[0].Items[0]
	const hour int64 = 1700000000 / 3600 * 3600
	key := trendKey(item.ID, hour, "float")

	for _, bad := range []string{"NaN", "+Inf", "-Inf", "inf"} {
		r := store.Result{State: map[string]string{}}
		if err := e.accumulateTrend(ctx, item, store.Sample{ItemID: item.ID, Clock: hour + 1, Type: "float", Value: bad}, &r, map[string]string{}); err == nil {
			t.Fatalf("accumulateTrend accepted non-finite %q", bad)
		}
		corrupt := fmt.Sprintf(`{"Count":1,"Type":"float","Sum":%q,"Min":"1","Max":"1"}`, bad)
		if err := e.accumulateTrend(ctx, item, store.Sample{ItemID: item.ID, Clock: hour + 2, Type: "float", Value: "1"}, &r, map[string]string{key: corrupt}); err == nil {
			t.Fatalf("accumulateTrend accepted corrupt Sum %q", bad)
		}
	}
	for _, rows := range [][]string{
		{
			`{"Count":1,"Type":"float","Sum":"+Inf","Min":"1","Max":"1"}`,
			`{"Count":1,"Type":"float","Sum":"-Inf","Min":"1","Max":"1"}`,
		},
		{
			`{"Count":1,"Type":"float","Sum":"1","Min":"NaN","Max":"1"}`,
		},
		{
			`{"Count":1,"Type":"float","Sum":"1","Min":"1","Max":"+Inf"}`,
		},
	} {
		if _, err := aggregateTrends("float", "trendsum", rows); err == nil {
			t.Fatalf("aggregateTrends accepted non-finite rows %v", rows)
		}
	}
}

func TestAuditEN7_JSONPathFastCountParity(t *testing.T) {
	doc := `{"items":[{"x":1},{"x":2},{"y":3},42,null,{"x":null}]}`
	for _, expr := range []string{
		`$.items[?(@.x != 1)]`,
		`$.items[?(@.x == 1)]`,
		`$.items[?(@.x != "foo")]`,
		`$.items[?(@.x > 1)]`,
		`$.items[?(@.x != 1 && 1)]`,
		`$.items[?(@.x != 1 && 0)]`,
	} {
		listRaw, err := jsonPath(doc, expr)
		wantLen := "0"
		if errors.Is(err, errJSONPathNoMatch) {
			wantLen = "0"
		} else if err != nil {
			t.Fatalf("%s failed: %v", expr, err)
		} else {
			var list []any
			if err := json.Unmarshal([]byte(listRaw), &list); err != nil {
				t.Fatalf("%s unmarshal %q: %v", expr, listRaw, err)
			}
			wantLen = fmt.Sprint(len(list))
		}
		gotLen, err := jsonPath(doc, expr+".length()")
		if err != nil {
			t.Fatalf("%s.length() failed: %v", expr, err)
		}
		if gotLen != wantLen {
			t.Fatalf("%s.length() = %q, want %q (list=%s)", expr, gotLen, wantLen, listRaw)
		}
	}

	// Unary error on rhs of && must still propagate on missing-field elements (fast vs general parity).
	errDoc := `{"items":[{"y":1}]}`
	_, errList := jsonPath(errDoc, `$.items[?(@.x != 1 && -"bad")]`)
	_, errCount := jsonPath(errDoc, `$.items[?(@.x != 1 && -"bad")].length()`)
	if (errList == nil) != (errCount == nil) {
		t.Fatalf("fast/general error parity mismatch: list=%v count=%v", errList, errCount)
	}
	if errCount == nil {
		t.Fatal("expected error for unary minus on non-numeric operand")
	}
}

func TestAuditEN8_JSONPathDefaultParityOnEmptyFirstAndSuffix(t *testing.T) {
	eval := func(formula string) val {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatalf("parse %s: %v", formula, err)
		}
		return tree.eval(func(string, []string) val { return val{} })
	}

	// Streamable (json_dom.go) vs non-streamable (jsonpath.go) must match on no-match default.
	pairs := []struct {
		doc, streamPath, domPath, want string
	}{
		{`[[1],[]]`, `$[1].first()`, `$[-1].first()`, "fallback"},
		{`[{"a":1}]`, `$[0].missing.first()`, `$[-1].missing.first()`, "fallback"},
		{`[{"a":1}]`, `$[0].missing~`, `$[-1].missing~`, "fallback"},
		{`[{"a":1}]`, `$.missing.first()`, `$[?(@.a==2)].first()`, "fallback"},
	}
	for _, p := range pairs {
		sExpr := fmt.Sprintf(`jsonpath(%q, %q, "fallback")`, p.doc, p.streamPath)
		dExpr := fmt.Sprintf(`jsonpath(%q, %q, "fallback")`, p.doc, p.domPath)
		gotS := eval(sExpr)
		gotD := eval(dExpr)
		if !gotS.known || gotS.s != p.want || !gotD.known || gotD.s != p.want {
			t.Fatalf("parity mismatch for %s vs %s: stream=%+v dom=%+v want=%q", p.streamPath, p.domPath, gotS, gotD, p.want)
		}
	}

	// Non-array .first() is a type error, NOT no-match, so default must NOT mask it on either path.
	for _, path := range []string{`$[0].a.first()`, `$[-1].a.first()`} {
		got := eval(fmt.Sprintf(`jsonpath("[{\"a\":1}]", %q, "fallback")`, path))
		if got.known {
			t.Fatalf("non-array .first() on %s returned %+v instead of Unknown", path, got)
		}
	}
}

func TestAuditEN9_LastForeachPeriodCapsAtOneSample(t *testing.T) {
	w, err := parseHistoryWindowIn("last_foreach_window", []string{"//k", "1h"}, 1700003600, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !w.Period || w.Limit != 1 {
		t.Fatalf("last_foreach_window with period must set Limit=1, got %+v", w)
	}

	// Even with >100,000 pending/history samples inside the 1h window, last_foreach
	// must return the newest sample rather than Unknown.
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "sensor[0]", ValueType: "uint"}}})
	item := snap.Hosts[0].Items[0]
	const baseClock int64 = 1700000000
	pending := make([]store.Sample, 100005)
	for i := range pending {
		pending[i] = store.Sample{
			ItemID: item.ID,
			Clock:  baseClock + int64(i/100),
			NS:     int64(i % 100),
			Type:   "uint",
			Value:  fmt.Sprint(i + 1),
		}
	}
	r := store.Result{State: map[string]string{}, History: pending}
	in := &store.Input{Value: wire.Value{Clock: baseClock + 1500}}
	got := e.function(ctx, snap, &snap.Hosts[0], in, &r, "last_foreach", []string{"//sensor[*]", "1h"})
	if !got.known || !got.vector || len(got.vec) != 1 || got.vec[0].u != 100005 {
		t.Fatalf("last_foreach over >100k samples failed: got %+v", got)
	}
}

func TestAuditEN10_HistoryStatsRejectNonFiniteValues(t *testing.T) {
	ctx := context.Background()
	cases := [][]string{
		{"10", "NaN", "20"},
		{"NaN", "10", "20"},
		{"10", "+Inf", "20"},
		{"-Inf", "10", "20"},
	}
	fns := []string{"min", "max", "avg", "sum", "mad", "stddevpop", "stddevsamp", "varpop", "varsamp", "skewness", "kurtosis", "sumofsquares"}
	for idx, samples := range cases {
		e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "raw", ValueType: "text"}}})
		const clock int64 = 1700000000
		for i, s := range samples {
			feedSemantic(t, e, snap, "raw", s, clock+int64(i), 0)
		}
		in := &store.Input{Value: wire.Value{Clock: clock + 100}}
		r := store.Result{State: map[string]string{}}
		for _, fn := range fns {
			got := e.function(ctx, snap, &snap.Hosts[0], in, &r, fn, []string{"//raw", "#3"})
			if got.known {
				t.Fatalf("case %d (%v) fn %s returned known value %+v (nan=%v inf=%v)",
					idx, samples, fn, got, math.IsNaN(got.n), math.IsInf(got.n, 0))
			}
		}
		got := e.function(ctx, snap, &snap.Hosts[0], in, &r, "percentile", []string{"//raw", "#3", "50"})
		if got.known {
			t.Fatalf("case %d (%v) percentile returned known value %+v", idx, samples, got)
		}
	}
}

func TestAuditEN11_BooleanEpsilonAndTriggerTruthiness(t *testing.T) {
	eval := func(formula string) val {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatalf("parse %s: %v", formula, err)
		}
		return tree.eval(func(string, []string) val { return val{} })
	}

	for formula, want := range map[string]float64{
		`not (0.1 + 0.2 - 0.3)`:   1,
		`(0.1 + 0.2 - 0.3) and 1`: 0,
		`(0.1 + 0.2 - 0.3) or 0`:  0,
		`not 0.0000005`:           1,
		`not 0.000002`:            0,
		`0.0000005 and 1`:         0,
		`0.000002 and 1`:          1,
		`0.0000005 or 0.0000005`:  0,
		`0.0000005 or 0.000002`:   1,
	} {
		got := eval(formula)
		if !got.known || got.n != want {
			t.Fatalf("%s = %+v, want %v", formula, got, want)
		}
	}

	// Trigger expression with float residue (~5.55e-17) must stay OK, not fire Problem.
	e, snap, _ := semanticEngine(t, config.Host{
		Items: []config.Item{
			{Key: "a", ValueType: "float"},
			{Key: "b", ValueType: "float"},
		},
		Triggers: []config.Trigger{{
			ID:         "diff-eps",
			Expression: `last(//a) - last(//b)`,
		}},
	})
	const clock int64 = 1700000000
	feedSemantic(t, e, snap, "a", "0.3", clock, 0)
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "b", "0.30000000000000004", clock+1, 0)); len(kinds) != 0 {
		t.Fatalf("float residue within epsilon triggered problem: %v", kinds)
	}
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "a", "0.30001", clock+2, 0)); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatalf("difference > epsilon did not trigger problem: %v", kinds)
	}
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "a", "0.3", clock+3, 0)); len(kinds) != 1 || kinds[0] != "trigger_recovery" {
		t.Fatalf("returning within epsilon did not trigger recovery: %v", kinds)
	}
}

func TestAuditEN12_BetweenUnknownAndUint64Precision(t *testing.T) {
	eval := func(formula string) val {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatalf("parse %s: %v", formula, err)
		}
		return tree.eval(func(string, []string) val { return val{} })
	}

	for _, unknownExpr := range []string{
		`between("abc", 1, 10)`,
		`not between("abc", 1, 10)`,
		`between(5, "bad", 10)`,
		`between(5, 1, "bad")`,
	} {
		if got := eval(unknownExpr); got.known {
			t.Fatalf("%s returned known %+v, want Unknown", unknownExpr, got)
		}
	}

	for formula, want := range map[string]float64{
		`between(18446744073709551614, 18446744073709551615, 18446744073709551615)`: 0,
		`between(18446744073709551615, 18446744073709551614, 18446744073709551615)`: 1,
		`between(0.3, 0.1 + 0.2, 1)`: 1,
		`between(5, 1, 10)`:          1,
		`between(11, 1, 10)`:         0,
	} {
		got := eval(formula)
		if !got.known || got.n != want {
			t.Fatalf("%s = %+v, want %v", formula, got, want)
		}
	}
}

func TestAuditEN13_NodataStrictModeIgnoresStartupSuppression(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "hb", ValueType: "uint"}}})
	if err := e.Store.ResetRuntimeCaches(ctx); err != nil {
		t.Fatal(err)
	}
	clock := time.Now().Unix() + 10
	in := &store.Input{Value: wire.Value{Clock: clock}}
	r := store.Result{State: map[string]string{}}

	// Default mode suppresses nodata while runtime:started > w.Since.
	if got := e.function(ctx, snap, &snap.Hosts[0], in, &r, "nodata", []string{"//hb", "60s"}); got.known {
		t.Fatalf("default nodata during startup window returned %+v, want Unknown", got)
	}
	// Strict mode must ignore startup suppression and report 1.
	got := e.function(ctx, snap, &snap.Hosts[0], in, &r, "nodata", []string{"//hb", "60s", `"strict"`})
	if !got.known || got.n != 1 {
		t.Fatalf("strict nodata without data returned %+v, want 1", got)
	}
	// Once a sample arrives within the window, strict nodata must report 0.
	feedSemantic(t, e, snap, "hb", "1", clock-5, 0)
	got = e.function(ctx, snap, &snap.Hosts[0], in, &r, "nodata", []string{"//hb", "60s", `"strict"`})
	if !got.known || got.n != 0 {
		t.Fatalf("strict nodata with data returned %+v, want 0", got)
	}
}

func TestAuditEN14_TriggerSeverityAndCorrelationTypeValidation(t *testing.T) {
	for _, sev := range []int{-1, 6, 99} {
		snap := &config.Snapshot{Hosts: []config.Host{{
			Name:    "h",
			Allowed: []string{"127.0.0.1"},
			Items:   []config.Item{{ID: 1, Key: "k", ValueType: "uint"}},
			Triggers: []config.Trigger{{
				ID:         "t1",
				Name:       "t1",
				Severity:   sev,
				Expression: `last(//k)>0`,
			}},
		}}}
		if err := Validate(snap); err == nil || !strings.Contains(err.Error(), "severity") {
			t.Fatalf("Validate accepted out-of-range trigger severity %d: %v", sev, err)
		}
	}

	for _, badType := range []string{"", "6", "9", "abc"} {
		snap := &config.Snapshot{
			Correlations: []config.Correlation{{
				Name: "c1",
				Filter: config.CorrelationFilter{
					EvalType: "0",
					Conditions: []config.CorrelationCondition{{
						Type: badType,
						Tag:  "env",
					}},
				},
				Operations: []config.CorrelationOperation{{Type: "0"}},
			}},
		}
		if err := Validate(snap); err == nil || !strings.Contains(err.Error(), "correlation condition") {
			t.Fatalf("Validate accepted invalid correlation condition type %q: %v", badType, err)
		}
	}

	// Defense-in-depth: triggerOutput must not panic even if an out-of-range severity reaches it.
	h := &config.Host{Name: "h"}
	for _, sev := range []int{-5, 42} {
		tr := config.Trigger{ID: "t", Name: "n", Severity: sev}
		out, err := triggerOutput(h, tr, "ev1", "f1", true, 1700000000*1e9, "")
		if err != nil || len(out.Payload) == 0 {
			t.Fatalf("triggerOutput failed for clamped severity %d: err=%v", sev, err)
		}
	}
}
