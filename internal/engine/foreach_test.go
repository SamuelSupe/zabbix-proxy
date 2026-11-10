package engine

import (
	"context"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

// Protect selection, empty vectors and actual scheduled calculation rather than
// merely accepting foreach syntax. Inactive objects must not enter a vector.
func TestForeachScheduledCalculationAndFilters(t *testing.T) {
	off := false
	e, snap, _ := semanticEngine(t, config.Host{Groups: []string{"Linux servers"}, Items: []config.Item{
		{Key: "cpu[0]", ValueType: "uint", Tags: config.Tags{"role": {"cpu"}}},
		{Key: "cpu[1]", ValueType: "uint", Tags: config.Tags{"role": {"cpu"}}},
		{Key: "cpu[disabled]", ValueType: "uint", Enabled: &off, Tags: config.Tags{"role": {"cpu"}}},
		{Key: "cpu[unknown]", ValueType: "uint", Tags: config.Tags{"role": {"cpu"}}},
		{Key: "total", Mode: "calculated", Formula: `sum(last_foreach(//cpu[*]?[group="Linux servers" and tag="role:cpu"]))`, Delay: "1s"},
	}})
	const clock int64 = 1700000000
	feedSemantic(t, e, snap, "cpu[0]", "17", clock, 0)
	feedSemantic(t, e, snap, "cpu[1]", "23", clock, 0)
	feedSemantic(t, e, snap, "cpu[unknown]", "failed", clock, 1)
	if err := e.Schedule(context.Background(), snap, clock+1); err != nil {
		t.Fatal(err)
	}
	drainSemantic(t, e)
	var total config.Item
	for _, it := range snap.Hosts[0].Items {
		if it.Key == "total" {
			total = it
		}
	}
	values, err := e.Store.History(context.Background(), total.ID, 0, 1)
	if err != nil || len(values) != 1 || values[0].Value != "40" {
		t.Fatal(values, err)
	}
	eval := func(formula string) val {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatal(err)
		}
		result := store.Result{State: map[string]string{}}
		return tree.eval(func(fn string, args []string) val {
			return e.function(context.Background(), snap, &snap.Hosts[0], &store.Input{Value: wire.Value{Clock: clock + 1}}, &result, fn, args)
		})
	}
	for formula, want := range map[string]float64{
		`count(last_foreach(//cpu[*]),"gt",20)`: 1,
		`item_count(//cpu[*])`:                  3,
		`count(last_foreach(//missing[*]))`:     0,
		`sum(count_foreach(//cpu[*],60s))`:      2,
	} {
		got := eval(formula)
		if !got.known || got.n != want {
			t.Fatal(formula, got, want)
		}
	}
	if got := eval(`sum(last_foreach(//missing[*]))`); got.known {
		t.Fatal("empty sum must be Unknown", got)
	}
	cyc := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "cycle[x]", Mode: "calculated", Formula: `sum(last_foreach(//cycle[*]))`}}}}}
	candidate, err := cyc.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(candidate); err == nil {
		t.Fatal("foreach dependency cycle accepted")
	}
}
func TestExactUnsignedAndExtendedExpressions(t *testing.T) {
	for formula, want := range map[string]string{
		`18446744073709551615=18446744073709551614`:    "0",
		`bitand(18446744073709551615,1)`:               "1",
		`bitnot(0)`:                                    "18446744073709551615",
		`bitrshift(18446744073709551615,63)`:           "1",
		`length(mid("中文abc",2,2))`:                     "2",
		`length(insert("中文abc",2,2,"Q"))`:              "4",
		`bitlength(256)`:                               "9",
		`bytelength(256)`:                              "2",
		`count(last_foreach(//x[*]))`:                  "0",
		`histogram_quantile(0.75,1,10,2,20,"+Inf",30)`: "2",
	} {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatal(formula, err)
		}
		got := tree.eval(func(string, []string) val { return val{known: true, vector: true} })
		if !got.known || valueString(got) != want {
			t.Fatal(formula, got, want)
		}
	}
}
func TestCounterRateResetsAndNanoseconds(t *testing.T) {
	samples := []store.Sample{{Clock: 30, Value: "10"}, {Clock: 20, Value: "5"}, {Clock: 10, Value: "100"}}
	got := counterRate(samples, historyWindow{Since: 0, End: 30, Period: true})
	if !got.known || got.n != 0.5 {
		t.Fatal(got)
	}
	samples = []store.Sample{{Clock: 10, NS: 500000000, Value: "12"}, {Clock: 10, NS: 100000000, Value: "10"}}
	got = counterRate(samples, historyWindow{Since: 10, End: 11, Period: true})
	if !got.known || got.n < 3.49999 || got.n > 3.50001 {
		t.Fatal(got)
	}
}

func TestForeachSelectionFollowsDiscoveryRevisions(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{
		{Key: "discover", ValueType: "text", Discovery: &config.Discovery{LifetimeType: "DELETE_IMMEDIATELY", Prototypes: []config.Item{{Key: "sensor[{#N}]", ValueType: "uint"}}}},
		{Key: "total", Mode: "calculated", Formula: `sum(last_foreach(//sensor[*]))`, ValueType: "uint", Delay: "1s"},
	}})
	if _, err := e.compiled(snap); err != nil {
		t.Fatal(err)
	}
	clock := time.Now().Unix()
	for i, name := range []string{"one", "two"} {
		at := clock + int64(i*10)
		feedSemantic(t, e, snap, "discover", `[{"{#N}":"`+name+`"}]`, at, 0)
		var err error
		snap, err = e.Store.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		feedSemantic(t, e, snap, "sensor["+name+"]", "17", at+1, 0)
		if err := e.Schedule(ctx, snap, at+2); err != nil {
			t.Fatal(err)
		}
		drainSemantic(t, e)
		for _, it := range snap.Hosts[0].Items {
			if it.Key != "total" {
				continue
			}
			values, err := e.Store.History(ctx, it.ID, 0, 1)
			if err != nil || len(values) != 1 || values[0].Clock != at+2 || values[0].Value != "17" {
				t.Fatal("aggregate retained a stale discovery selection", name, values, err)
			}
		}
	}
}
