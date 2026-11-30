package store

import (
	"context"
	"testing"

	"zabbix-proxy/internal/config"
)

func TestDiscoveryDeadlinesSurviveRefreshAndWALReplay(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir()
	s, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	proto := config.HostPrototype{ID: "child", Host: config.Host{Name: "child-{#ID}"}}
	rule := config.Item{Key: "discover", OriginalKey: "discover", SemanticsVersion: "7.4", Discovery: &config.Discovery{
		Lifetime: "10s", EnabledLifetimeType: "AFTER", EnabledLifetime: "5s",
		Prototypes: []config.Item{{Key: "value[{#ID}]", SourceID: "item"}},
		Triggers:   []config.Trigger{{ID: "alarm"}},
		Hosts:      []config.HostPrototype{proto},
	}}
	apply := func(hash string) config.Item {
		t.Helper()
		snap := &config.Snapshot{Hash: hash, Hosts: []config.Host{{Name: "owner", Items: []config.Item{rule}}}}
		if err := s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		return snap.Hosts[0].Items[0]
	}
	rule = apply("before")
	d := DiscoveryResult{Host: "owner", Rule: rule, ConfigHash: "before"}
	d.Items = []config.Item{{Key: "value[a]", OriginalKey: "value[a]", SourceID: "item", DiscoveryParent: rule.ID}}
	d.Triggers = []config.Trigger{{ID: "alarm-a", DiscoveryPrototype: "alarm", Expression: "last(//value[a])>0", DiscoveryParent: rule.ID}}
	d.Hosts = []config.Host{{Name: "child-a", DiscoveryOwner: "owner", DiscoveryParent: rule.ID, StateIdentity: "child-a", DiscoveryIdentity: "child-a",
		DiscoveryPrototype: proto.ID, DiscoveryDefinition: &proto.Host, DiscoveryMacros: map[string]string{"{#ID}": "a"}}}
	miss := DiscoveryResult{Host: d.Host, Rule: rule, ConfigHash: d.ConfigHash}
	commit := func(result DiscoveryResult, clock int64) transaction {
		t.Helper()
		tx := transaction{State: map[string]*string{}}
		result.CheckedAt = clock
		result.References = func(string) ([]string, error) { return []string{"//value[a]"}, nil }
		result.Recover = func(int64, []RetiredTrigger) ([]Output, error) { return nil, nil }
		if err := s.discover(&tx, &result); err != nil {
			t.Fatal(err)
		}
		if err := appendFixture(s, ctx, tx); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	assertResources := func(present, enabled bool) {
		t.Helper()
		snap, err := s.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		h := snap.Hosts[0]
		if !present {
			if len(h.Items) != 1 || len(h.Triggers) != 0 || len(snap.Hosts) != 1 {
				t.Fatal("expired resources were not removed")
			}
			return
		}
		if len(h.Items) != 2 || len(h.Triggers) != 1 || len(snap.Hosts) != 2 ||
			config.Active(h.Items[1].Enabled) != enabled || config.Active(h.Triggers[0].Enabled) != enabled ||
			config.Active(snap.Hosts[1].Enabled) != enabled {
			t.Fatal("unexpected discovery resource status", present, enabled, h.Items, h.Triggers, snap.Hosts)
		}
	}
	commit(d, 1000)
	if tx := commit(d, 1001); len(tx.State) != 1 || len(tx.Identity) != 0 || len(tx.Seen) != 0 || tx.Snapshot != nil {
		t.Fatalf("unchanged discovery rewrote object state: %+v", tx)
	}
	commit(miss, 1004)
	commit(miss, 1006)
	if err := s.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	assertResources(true, true)
	commit(miss, 1007)
	assertResources(true, false)
	commit(d, 1012) // A rediscovered object survives even after its old delete deadline.
	assertResources(true, true)
	d.Rule = apply("after")
	d.ConfigHash = "after"
	commit(miss, 1100) // Superseded configuration cannot remove the objects.
	assertResources(true, true)
	miss.Rule, miss.ConfigHash = d.Rule, d.ConfigHash
	commit(miss, 1015)
	s.Close()
	s, err = Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	commit(miss, 1022)
	assertResources(true, false)
	commit(miss, 1023)
	assertResources(false, false)
	if err := s.Apply(ctx, &config.Snapshot{Hash: "removed", Hosts: []config.Host{{Name: d.Host}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.State(ctx, discoveryLastCheck(rule.ID)); got != "" || err != nil {
		t.Fatal("retired rule kept its checkpoint", got, err)
	}
}

func TestLegacyDiscoveryItemUsesPersistedLastSeen(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir()
	s, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	rule := config.Item{Key: "discover", OriginalKey: "discover", Discovery: &config.Discovery{Lifetime: "10s"}}
	snap := &config.Snapshot{Hash: "legacy", Hosts: []config.Host{{Name: "owner", Items: []config.Item{rule}}}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	rule = snap.Hosts[0].Items[0]
	const itemID = 2
	snap.Revision++
	snap.Hosts[0].Items = append(snap.Hosts[0].Items, config.Item{ID: itemID, Key: "value[a]", DiscoveryParent: rule.ID})
	firstMiss := "108"
	if err := appendFixture(s, ctx, transaction{Snapshot: snap, Seen: map[int64]int64{itemID: 100}, State: map[string]*string{lostItem(itemID): &firstMiss}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, clock := range []int64{110, 111} {
		tx := transaction{State: map[string]*string{}}
		if err := s.discover(&tx, &DiscoveryResult{Rule: rule, Host: "owner", ConfigHash: "legacy", CheckedAt: clock}); err != nil {
			t.Fatal(err)
		}
		if err := appendFixture(s, ctx, tx); err != nil {
			t.Fatal(err)
		}
		snap, err := s.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		if present := len(snap.Hosts[0].Items) == 2; present != (clock == 110) {
			t.Fatal("legacy item expiry did not use last successful check", clock, present)
		}
	}
}
