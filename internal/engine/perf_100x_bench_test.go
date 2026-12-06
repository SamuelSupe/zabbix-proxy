package engine

import (
	"context"
	"fmt"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func BenchmarkBuildPlanHostPrototypes(b *testing.B) {
	templates := make([]config.Template, 10)
	for ti := range templates {
		items := make([]config.Item, 25)
		for ii := range items {
			items[ii] = config.Item{
				Key:       fmt.Sprintf("tpl%d.metric[%d]", ti, ii),
				Mode:      "active",
				ValueType: "float",
				Delay:     "60s",
			}
		}
		templates[ti] = config.Template{Name: fmt.Sprintf("T%d", ti), Items: items}
	}
	hp := config.HostPrototype{
		ID:        "hp1",
		Templates: templates,
		Host: config.Host{
			Name:    "vm-{#ID}",
			Allowed: []string{"127.0.0.1"},
		},
	}
	hosts := make([]config.Host, 50)
	for hi := range hosts {
		hosts[hi] = config.Host{
			Name:             fmt.Sprintf("hypervisor-%d", hi),
			Allowed:          []string{"127.0.0.1"},
			SemanticsVersion: "7.4",
			Items: []config.Item{{
				ID:        int64(hi + 1),
				Key:       "vm.discovery",
				Mode:      "active",
				ValueType: "text",
				Discovery: &config.Discovery{Hosts: []config.HostPrototype{hp}},
			}},
		}
	}
	snap := &config.Snapshot{Revision: 1, Hash: "hp-bench", Hosts: hosts}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := buildPlan(snap); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSparseTrendRange(b *testing.B) {
	ctx := context.Background()
	s, err := store.Open(b.TempDir(), 10000)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{
		Hash: "trend-bench",
		Hosts: []config.Host{{
			Name:             "h",
			SemanticsVersion: "7.4",
			Items:            []config.Item{{ID: 1, Key: "cpu", ValueType: "float", Mode: "active"}},
		}},
	}
	if err := s.Apply(ctx, snap); err != nil {
		b.Fatal(err)
	}
	e := &Engine{Store: s}
	// Seed 24 hours of trends inside an 8760-hour (1-year) window.
	base := int64(1700000000) / 3600 * 3600
	state := map[string]string{}
	for i := range int64(24) {
		state[trendKey(1, base+i*3600, "float")] = formatHourlyTrend(hourlyTrend{Count: 10, Type: "float", Sum: "30", Min: "1", Max: "5"})
	}
	v := "1"
	if _, _, err := s.Accept(ctx, snap, "h", "", nil); err != nil {
		b.Fatal(err)
	}
	_ = v
	// Commit trend state directly via one empty result.
	item := &snap.Hosts[0].Items[0]
	r := &store.Result{State: map[string]string{}}
	// Populate committed state by accepting 1 sample and committing state.
	if err := seedTrendState(ctx, s, snap, state); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		val, err := e.trendRange(ctx, item, r, "trendavg", base-8736*3600, base+24*3600)
		if err != nil || !val.known || val.n != 3 {
			b.Fatalf("unexpected trendavg: %+v err=%v", val, err)
		}
	}
}

func seedTrendState(ctx context.Context, s *store.Store, snap *config.Snapshot, state map[string]string) error {
	val := "1"
	if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: 1, Value: &val}}); err != nil {
		return err
	}
	in, err := s.Next(ctx)
	if err != nil {
		return err
	}
	return s.Commit(ctx, in, store.Result{State: state})
}

func BenchmarkForeachSelectItems(b *testing.B) {
	hosts := make([]config.Host, 400)
	id := int64(1)
	for hi := range hosts {
		items := make([]config.Item, 50)
		for ii := range items {
			items[ii] = config.Item{
				ID:        id,
				Key:       fmt.Sprintf("metric.k%d[eth0]", ii),
				Mode:      "active",
				ValueType: "float",
			}
			id++
		}
		hosts[hi] = config.Host{
			Name:             fmt.Sprintf("host-%d", hi),
			Groups:           []string{"prod"},
			SemanticsVersion: "7.4",
			Items:            items,
		}
	}
	// Add 50 calculated items using foreach across specific hosts or specific keys.
	for ci := range 50 {
		hosts[ci].Items = append(hosts[ci].Items, config.Item{
			ID:        id,
			Key:       fmt.Sprintf("calc.sum[%d]", ci),
			Mode:      "calculated",
			ValueType: "float",
			Delay:     "60s",
			Formula:   fmt.Sprintf(`sum(last_foreach(/host-%d/metric.k%d[*])) + sum(last_foreach(/*/metric.k%d[*]))`, ci, ci%50, ci%50),
		})
		id++
	}
	snap := &config.Snapshot{Revision: 1, Hash: "foreach-bench", Hosts: hosts}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := buildPlan(snap); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCorrelationSparseOpen(b *testing.B) {
	ctx := context.Background()
	s, err := store.Open(b.TempDir(), 10000)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	hosts := make([]config.Host, 100)
	itemID := int64(1)
	state := map[string]string{}
	for hi := range hosts {
		hName := fmt.Sprintf("h-%d", hi)
		items := make([]config.Item, 50)
		triggers := make([]config.Trigger, 50)
		for ti := range 50 {
			items[ti] = config.Item{ID: itemID, Key: fmt.Sprintf("k%d", ti), Mode: "active", ValueType: "uint"}
			tid := fmt.Sprintf("t%d", ti)
			triggers[ti] = config.Trigger{
				ID:         tid,
				Name:       fmt.Sprintf("trig-%d", ti),
				Expression: fmt.Sprintf("last(/%s/k%d)>0", hName, ti),
				Tags:       config.Tags{"env": {"prod"}},
			}
			// Mark 2 triggers open, 498 closed in state.
			if hi == 0 && ti < 2 {
				state["trigger:"+hName+":"+tid] = `{"Problem":true,"Fault":"old-f","Faults":["old-f"],"FaultTags":{"old-f":{"env":["prod"]}}}`
			} else if ti < 5 {
				state["trigger:"+hName+":"+tid] = `{"Problem":false}`
			}
			itemID++
		}
		hosts[hi] = config.Host{Name: hName, SemanticsVersion: "7.4", Items: items, Triggers: triggers}
	}
	snap := &config.Snapshot{
		Hash:  "corr-bench",
		Hosts: hosts,
		Correlations: []config.Correlation{{
			Name:   "close-old",
			Status: "0",
			Filter: config.CorrelationFilter{
				EvalType:   "1",
				Conditions: []config.CorrelationCondition{{ID: "A", Type: "0", Tag: "env"}},
			},
			Operations: []config.CorrelationOperation{{Type: "0"}},
		}},
	}
	if err := s.Apply(ctx, snap); err != nil {
		b.Fatal(err)
	}
	val := "0"
	if _, _, err := s.Accept(ctx, snap, "h-0", "", []wire.Value{{ItemID: 1, Value: &val}}); err != nil {
		b.Fatal(err)
	}
	in, err := s.Next(ctx)
	if err != nil {
		b.Fatal(err)
	}
	if err := s.Commit(ctx, in, store.Result{State: state}); err != nil {
		b.Fatal(err)
	}
	e := &Engine{Store: s}
	plan, err := buildPlan(snap)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r := &store.Result{
			State: map[string]string{},
			ProblemEvents: []store.ProblemEvent{{
				Host:    "h-0",
				Trigger: snap.Hosts[0].Triggers[3],
				Fault:   "new-fault",
			}},
		}
		if err := e.correlate(ctx, snap, &store.Input{ID: 999}, r, plan); err != nil {
			b.Fatal(err)
		}
	}
}
