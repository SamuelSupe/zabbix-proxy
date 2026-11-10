package engine

import (
	"context"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestTrendsPersistIndependentlyOfHistory(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "counter", ValueType: "uint", History: "0", Trends: "7d"}}})
	hour := time.Now().Unix() / 3600 * 3600
	for i, value := range []string{"18446744073709551614", "18446744073709551615"} {
		feedSemantic(t, e, snap, "counter", value, hour-3600+int64(i), 0)
	}
	item := snap.Hosts[0].Items[0]
	if values, err := e.Store.History(ctx, item.ID, 0, 10); err != nil || len(values) != 0 {
		t.Fatal(values, err)
	}
	e.Store.Close()
	reopened, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e = &Engine{Store: reopened}
	in := &store.Input{Value: wire.Value{Clock: hour + 10}}
	result := store.Result{State: map[string]string{}}
	count := e.function(ctx, snap, &snap.Hosts[0], in, &result, "trendcount", []string{"//counter", "1h:now/h"})
	if !count.known || count.u != 2 {
		t.Fatal(count)
	}
	raw, err := reopened.State(ctx, trendKey(item.ID, hour-3600, "uint"))
	if err != nil {
		t.Fatal(err)
	}
	if raw != `{"Count":2,"Type":"uint","Sum":"36893488147419103229","Min":"18446744073709551614","Max":"18446744073709551615"}` {
		t.Fatal(raw)
	}
	for fn, want := range map[string]float64{"trendmin": 18446744073709551614, "trendmax": 18446744073709551615, "trendavg": 18446744073709551614, "trendsum": 36893488147419103228} {
		got := e.function(ctx, snap, &snap.Hosts[0], in, &result, fn, []string{"//counter", "1h:now/h"})
		if !got.known || got.n != want {
			t.Fatal(fn, got, want)
		}
	}
}
func TestCalendarShiftsUseConfiguredTimezone(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 3, 9, 12, 0, 0, 0, loc).Unix()
	start, end, err := trendWindow("1d:now/d", clock, "America/New_York")
	if err != nil || end-start != 23*3600 {
		t.Fatal(start, end, err)
	}
	got := dateTimeValue("time", time.Date(2026, 3, 9, 1, 23, 45, 0, loc).Unix(), "America/New_York")
	if !got.known || got.n != 12345 {
		t.Fatal(got)
	}
}

func TestTrendOnlyTriggerWaitsForCalendarBoundary(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Unix() / 3600 * 3600
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "value", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "trend", Expression: `trendavg(//value,1h:now/h)>10`}}})
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "value", "20", hour-1, 0)); len(kinds) != 0 {
		t.Fatal(kinds)
	}
	// Queued timer timestamps are rewritten through the accepted immutable record
	// in this test, without depending on real hourly waits.
	if err := e.Store.QueueTimer(ctx, snap); err != nil {
		t.Fatal(err)
	}
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.Value.Clock = hour + 1
	result, err := e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	if kinds := eventKinds(t, []store.Result{result}); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
	if err := e.Store.QueueTimer(ctx, snap); err != nil {
		t.Fatal(err)
	}
	in, err = e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.Value.Clock = hour + 31
	result, err = e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.State) != 0 || len(result.Outputs) != 0 {
		t.Fatal("trend re-evaluated before calendar boundary", result.State)
	}
}

func TestLargeFloatTrendDoesNotBlockAcceptedSamples(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "large", ValueType: "float"}}})
	hour := int64(1700000000 / 3600 * 3600)
	for i := 0; i < 2; i++ {
		results := feedSemantic(t, e, snap, "large", "1e308", hour+int64(i), 0)
		if len(results) != 1 || len(results[0].History) != 1 {
			t.Fatal(results)
		}
	}
	in := &store.Input{Value: wire.Value{Clock: hour + 3601}}
	r := store.Result{State: map[string]string{}}
	for fn, want := range map[string]float64{"trendavg": 1e308, "trendmin": 1e308, "trendmax": 1e308, "trendcount": 2} {
		got := e.function(context.Background(), snap, &snap.Hosts[0], in, &r, fn, []string{"//large", "1h:now/h"})
		if !got.known || got.n != want {
			t.Fatal(fn, got, want)
		}
	}
	if got := e.function(context.Background(), snap, &snap.Hosts[0], in, &r, "trendsum", []string{"//large", "1h:now/h"}); got.known {
		t.Fatal("unrepresentable sum was accepted", got)
	}
}
