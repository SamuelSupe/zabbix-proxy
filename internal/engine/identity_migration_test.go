package engine

import (
	"context"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestConfiguredRenameKeepsHistoryCrossReferencesAndLateInput(t *testing.T) {
	ctx := context.Background()
	clock := time.Now().Unix()
	dir := t.TempDir() + "/state"
	c := &config.Config{Hosts: []config.Host{
		{Name: "old", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "value", ValueType: "uint"}}, Triggers: []config.Trigger{{Name: "Problem", EventName: "Problem {HOST.HOST}", Expression: "last(/old/value)>0"}}},
		{Name: "observer", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "cross", Mode: "calculated", ValueType: "uint", Delay: "1s", Formula: "last(/old/value)"}}},
	}}
	s, err := store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer func() { e.Close(); s.Close() }()
	publish := func() *config.Snapshot {
		t.Helper()
		snap, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = Validate(snap); err != nil {
			t.Fatal(err)
		}
		if err = s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}
	send := func(snap *config.Snapshot, host, value string) {
		t.Helper()
		clock++
		if _, bad, err := s.Accept(ctx, snap, host, "", []wire.Value{{Key: "value", Value: &value, Clock: clock}}); err != nil || bad != 0 {
			t.Fatal(bad, err)
		}
		drainSemantic(t, e)
	}
	old := publish()
	id := hostByName(old, "old").Items[0].ID
	send(old, "old", "3")
	ps, err := s.Problems(ctx)
	if err != nil || len(ps) != 1 {
		t.Fatal(ps, err)
	}
	fault := ps[0].Fault
	c.Hosts[0].PreviousName = "old"
	c.Hosts[0].Name = "renamed"
	c.Hosts[0].Triggers[0].Expression = "last(/renamed/value)>0"
	c.Hosts[1].Items[0].Formula = "last(/renamed/value)"
	c.Hosts = append(c.Hosts, config.Host{Name: "old", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "value", ValueType: "uint"}}})
	next := publish()
	if hostByName(next, "renamed").Items[0].ID != id || config.HostIdentity(*hostByName(next, "renamed")) == config.HostIdentity(*hostByName(next, "old")) {
		t.Fatal("rename or name reuse aliased identity", next.Hosts)
	}
	e.Close()
	s.Close()
	s, err = store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: s}
	send(old, "old", "5")
	send(next, "old", "9")
	if err = e.Schedule(ctx, next, clock); err != nil {
		t.Fatal(err)
	}
	drainSemantic(t, e)
	history, err := s.History(ctx, hostByName(next, "observer").Items[0].ID, 0, 1)
	if err != nil || len(history) != 1 || history[0].Value != "5" {
		t.Fatal("cross-host calculation lost source identity", history, err)
	}
	ps, err = s.Problems(ctx)
	if err != nil || len(ps) != 1 || ps[0].Host != "renamed" || ps[0].Fault != fault || ps[0].Name != "Problem old" {
		t.Fatal("late input reopened or relabeled problem", ps, err)
	}
	history, err = s.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || history[0].Value != "5" {
		t.Fatal(history, err)
	}
	send(next, "renamed", "0")
	ps, err = s.Problems(ctx)
	if err != nil || len(ps) != 0 {
		t.Fatal("recovery did not close original fault", ps, err)
	}
}

func TestOfflineItemMigrationPreservesManualStateAcrossRediscovery(t *testing.T) {
	ctx := context.Background()
	clock := time.Now().Unix()
	dir := t.TempDir() + "/state"
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1h", Prototypes: []config.Item{{Key: "sensor[{#ID}]", ValueType: "uint"}}}}}}}}
	s, err := store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer func() { e.Close(); s.Close() }()
	publish := func() *config.Snapshot {
		t.Helper()
		snap, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}
	snap := publish()
	feedSemantic(t, e, snap, "discover", `[{"{#ID}":"a"}]`, clock, 0)
	snap, err = s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, snap, "sensor[a]", "7", clock+1, 0)
	id := snap.Hosts[0].Items[1].ID
	proto := &c.Hosts[0].Items[0].Discovery.Prototypes[0]
	off := false
	proto.Enabled = &off
	snap = publish()
	feedSemantic(t, e, snap, "discover", `[{"{#ID}":"a"}]`, clock+1, 0)
	snap, err = s.Snapshot(ctx, 0)
	if err != nil || len(snap.Hosts[0].Items) != 2 || snap.Hosts[0].Items[1].ID != id || !config.Active(snap.Hosts[0].Items[1].Enabled) {
		t.Fatal("changing the creation status must leave the existing item enabled", err)
	}
	if err = s.SetDiscoveredState(ctx, store.DiscoveredStateRequest{Host: "h", Item: "sensor[a]", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	proto.PreviousKey = proto.Key
	proto.Key = "renamed[{#ID}]"
	snap = publish()
	e.Close()
	s.Close()
	s, err = store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: s}
	feedSemantic(t, e, snap, "discover", `[{"{#ID}":"a"}]`, clock+2, 0)
	snap, err = s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	item := snap.Hosts[0].Items[1]
	if item.Key != "renamed[a]" || item.ID != id || config.Active(item.Enabled) {
		t.Fatal("offline migration reset identity or manual status", item)
	}
	if err = s.SetDiscoveredState(ctx, store.DiscoveredStateRequest{Host: "h", Item: item.Key, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, snap, item.Key, "8", clock+3, 0)
	history, err := s.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || history[0].Value != "8" || history[1].Value != "7" {
		t.Fatal(history, err)
	}
	if err = s.SetDiscoveredState(ctx, store.DiscoveredStateRequest{Host: "h", Item: "discover", Enabled: false}); err == nil {
		t.Fatal("runtime mutation bypassed source configuration")
	}
}

func TestQueuedInputAcrossTemplateUnlinkMacroChangeAndRename(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/state"
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer func() { e.Close(); s.Close() }()
	item := config.Item{Key: "before", SourceID: "item-identity", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"{$SCALE}"}}}}
	trigger := config.Trigger{ID: "alarm", Name: "Alarm", EventName: "Alarm {HOST.HOST} {ITEM.VALUE}", Expression: "last(/base/before)>{$LIMIT}"}
	c := &config.Config{Templates: []config.Template{{Name: "base", Items: []config.Item{item}, Triggers: []config.Trigger{trigger}, Macros: map[string]string{"{$SCALE}": "2", "{$LIMIT}": "10"}}, {Name: "child", Templates: []string{"base"}}}, Hosts: []config.Host{{Name: "old", SourceID: "host-identity", Allowed: []string{"127.0.0.1"}, Templates: []string{"child"}}}}
	publish := func() *config.Snapshot {
		t.Helper()
		snap, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = Validate(snap); err != nil {
			t.Fatal(err)
		}
		if err = s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}
	old := publish()
	id := old.Hosts[0].Items[0].ID
	clock := time.Now().Unix()
	accept := func(snap *config.Snapshot, host, key, value string, sequence uint64) {
		t.Helper()
		clock++
		if n, bad, err := s.Accept(ctx, snap, host, "sequence", []wire.Value{{Key: key, Value: &value, Clock: clock, ID: sequence}}); err != nil || bad != 0 || n != 1 {
			t.Fatal(n, bad, err)
		}
	}
	accept(old, "old", "before", "4", 1)
	drainSemantic(t, e)
	accept(old, "old", "before", "7", 2)
	// Publish while the acknowledged sample still belongs to the old revision.
	item.Key = "after"
	trigger.Expression = "last(/new/after)>{$LIMIT}"
	c.Templates = nil
	c.Hosts[0].Name = "new"
	c.Hosts[0].Templates = nil
	c.Hosts[0].Items = []config.Item{item}
	c.Hosts[0].Triggers = []config.Trigger{trigger}
	c.Hosts[0].Macros = map[string]string{"{$SCALE}": "3", "{$LIMIT}": "25"}
	next := publish()
	if next.Hosts[0].Items[0].ID != id {
		t.Fatal("surviving item lost history identity")
	}
	e.Close()
	s.Close()
	s, err = store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: s}
	points := eventPoints(t, drainSemantic(t, e))
	if len(points) != 1 || points[0].Get("df_title") != "Alarm old 14" {
		t.Fatal("queued sample was interpreted using new configuration", points)
	}
	fault := points[0].GetTag("df_fault_id")
	accept(next, "new", "after", "2", 3)
	points = eventPoints(t, drainSemantic(t, e))
	if len(points) != 1 || points[0].GetTag("event_kind") != "trigger_recovery" || points[0].GetTag("df_fault_id") != fault {
		t.Fatal("new sample did not close original problem", points)
	}
	history, err := s.History(ctx, id, 0, 3)
	if err != nil || len(history) != 3 || history[0].Value != "6" || history[1].Value != "14" || history[2].Value != "8" {
		t.Fatal(history, err)
	}
}
