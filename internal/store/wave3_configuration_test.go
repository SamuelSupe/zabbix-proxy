package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"zabbix-proxy/internal/config"
)

func TestConfigurationPublishesDetachedViewAndOnlyChangedIdentity(t *testing.T) {
	ctx := t.Context()
	s, first := seedQueue(t, t.TempDir())
	defer s.Close()
	view, err := s.ActiveSnapshotView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oldID := first.Hosts[0].Items[0].ID
	offset := s.offset
	changed := &config.Snapshot{Hash: "second", Hosts: []config.Host{{
		Name: "h", Items: []config.Item{{Key: "log", History: "7d"}, {Key: "new", History: "7d"}},
	}}}
	if err := s.Apply(ctx, changed); err != nil {
		t.Fatal(err)
	}
	raw, _, _, err := readRecord(s.journal, offset)
	if err != nil {
		t.Fatal(err)
	}
	var tx transaction
	if err := json.Unmarshal(raw, &tx); err != nil {
		t.Fatal(err)
	}
	newID := changed.Hosts[0].Items[1].ID
	if len(tx.Identity) != 1 || tx.Identity[identityKey("h", "new")] != newID ||
		changed.Hosts[0].Items[0].ID != oldID || newID <= oldID {
		t.Fatal("configuration WAL repeated an unchanged identity or reused an ID", tx.Identity, oldID, newID)
	}
	latest, err := s.ActiveSnapshotView(ctx)
	if err != nil || latest == view || latest != s.activeSnapshot {
		t.Fatal("applied snapshot was not published as the active view", err)
	}
	changed.Hosts[0].Items[0].Key = "caller mutation"
	if latest.Hosts[0].Items[0].Key != "log" || len(view.Hosts[0].Items) != 1 {
		t.Fatal("caller or reload changed an immutable view")
	}
	unchanged := &config.Snapshot{Hash: latest.Hash}
	if err := s.Apply(ctx, unchanged); err != nil {
		t.Fatal(err)
	}
	unchanged.Hosts[0].Items[0].Key = "caller mutation"
	if latest.Hosts[0].Items[0].Key != "log" {
		t.Fatal("same-hash Apply returned an alias of the published view")
	}
	detached, err := s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	detached.Hosts[0].Items[0].Key = "caller mutation"
	if latest.Hosts[0].Items[0].Key != "log" {
		t.Fatal("Snapshot returned an alias of the published view")
	}
}

func TestConcurrentConfigurationApplicationsUseCommittedRevision(t *testing.T) {
	for _, expected := range []bool{false, true} {
		t.Run(fmt.Sprintf("expected=%t", expected), func(t *testing.T) {
			s, first := seedQueue(t, t.TempDir())
			defer s.Close()
			ctx := t.Context()
			start := make(chan struct{})
			type applied struct {
				snapshot *config.Snapshot
				err      error
			}
			results := make(chan applied, 2)
			for _, name := range []string{"a", "b"} {
				go func() {
					next := &config.Snapshot{Hash: name, Hosts: []config.Host{{
						Name: "h", Items: []config.Item{{Key: "log"}, {Key: name}},
					}}}
					<-start
					var err error
					if expected {
						err = s.ApplyExpected(ctx, next, first.Revision)
					} else {
						err = s.Apply(ctx, next)
					}
					results <- applied{next, err}
				}()
			}
			close(start)
			var revisions, ids []int64
			for range 2 {
				result := <-results
				if result.err != nil {
					if !expected || !strings.Contains(result.err.Error(), "changed since preview") {
						t.Fatal(result.err)
					}
					continue
				}
				items := result.snapshot.Hosts[0].Items
				if items[0].ID != first.Hosts[0].Items[0].ID {
					t.Fatal("concurrent projection replaced an unchanged ID", items[0].ID)
				}
				revisions = append(revisions, result.snapshot.Revision)
				ids = append(ids, items[1].ID)
			}
			slices.Sort(revisions)
			if expected {
				if !slices.Equal(revisions, []int64{first.Revision + 1}) {
					t.Fatal("stale configuration preview was applied", revisions)
				}
			} else if !slices.Equal(revisions, []int64{first.Revision + 1, first.Revision + 2}) || ids[0] == ids[1] {
				t.Fatal("concurrent applications reused a revision or an item ID", revisions, ids)
			}
		})
	}
}

func TestDiscoveryNoOpAndLifetimeEditPreservePinnedView(t *testing.T) {
	s, _ := seedQueue(t, t.TempDir())
	defer s.Close()
	ctx := t.Context()
	configured := &config.Snapshot{Hash: "lld", Hosts: []config.Host{{Name: "h", Items: []config.Item{{
		Key: "discover", Mode: "active", Discovery: &config.Discovery{Lifetime: "1h"},
	}}}}}
	if err := s.Apply(ctx, configured); err != nil {
		t.Fatal(err)
	}
	rule := configured.Hosts[0].Items[0]
	d := DiscoveryResult{Host: "h", Rule: rule, CheckedAt: 10, Items: []config.Item{{
		Key: "found", OriginalKey: "found", Mode: "active", DiscoveryParent: rule.ID,
	}}}
	run := func(d DiscoveryResult) {
		t.Helper()
		s.mu.Lock()
		defer s.mu.Unlock()
		tx := transaction{State: map[string]*string{}}
		if err := s.discover(&tx, &d); err != nil {
			t.Fatal(err)
		}
		if err := s.append(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}
	run(d)
	active, release, err := s.AcquireSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	d.CheckedAt++
	run(d)
	d.CheckedAt++
	d.Items = nil
	run(d)
	after, err := s.ActiveSnapshotView(ctx)
	if err != nil || after != active {
		t.Fatal("unchanged LLD or first miss published a configuration", err)
	}
	if tag, err := s.State(ctx, lostItem(active.Hosts[0].Items[1].ID)); err != nil || tag != "11" {
		t.Fatal("first miss did not preserve the last check", tag, err)
	}
	d.CheckedAt += 3601
	run(d)
	after, err = s.ActiveSnapshotView(ctx)
	if err != nil || after.Revision != active.Revision+1 || len(after.Hosts[0].Items) != 1 ||
		len(active.Hosts[0].Items) != 2 || active.Hosts[0].Items[1].Key != "found" {
		t.Fatal("lifetime edit changed the pinned configuration or missed expiration", err)
	}
}

func TestPruneAndHistoricalPinAreLinearizable(t *testing.T) {
	s, first := seedQueue(t, t.TempDir())
	defer s.Close()
	ctx := t.Context()
	const revisions = 5
	for i := range revisions {
		snap := &config.Snapshot{Hash: fmt.Sprint(i)}
		if err := s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		if err := s.Prune(ctx, nil); err != nil {
			t.Error(err)
		}
	})
	for rev := first.Revision; rev <= first.Revision+revisions; rev++ {
		wg.Go(func() {
			<-start
			release, err := s.PinRevision(ctx, rev)
			if errors.Is(err, ErrEmpty) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			defer release()
			if snap, err := s.Snapshot(ctx, rev); err != nil || snap.Revision != rev {
				t.Errorf("prune dropped successfully pinned revision %d: %v", rev, err)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestSNMPEpochsTrackExplicitAndDefaultInterfaces(t *testing.T) {
	s, _ := seedQueue(t, t.TempDir())
	defer s.Close()
	makeSnapshot := func(hash, address string, defaultEnabled bool) *config.Snapshot {
		main := true
		return &config.Snapshot{Hash: hash, Hosts: []config.Host{{
			Name: "h",
			SNMPInterfaces: []config.SNMPInterface{
				{ID: "explicit", Address: address}, {ID: "default", Address: "snmp", Main: &main}, {ID: "unused"},
			},
			Items: []config.Item{
				{Key: "default", Mode: "snmp", Enabled: &defaultEnabled},
				{Key: "explicit", Mode: "snmp", SNMPInterface: "explicit"},
			},
		}}}
	}
	first, next, disabled := makeSnapshot("snmp1", "one", true), makeSnapshot("snmp2", "two", true), makeSnapshot("snmp3", "two", false)
	for _, snapshot := range []*config.Snapshot{first, next, disabled} {
		if err := s.Apply(t.Context(), snapshot); err != nil {
			t.Fatal(err)
		}
	}
	got := next.SNMPInterfaceEpochs["h"]
	if got["default"] != first.Revision || got["explicit"] != next.Revision || got["unused"] != next.Revision {
		t.Fatal("SNMP epochs did not follow interface resolution", got)
	}
	got = disabled.SNMPInterfaceEpochs["h"]
	if got["default"] != disabled.Revision || got["explicit"] != next.Revision {
		t.Fatal("disabled default or unchanged explicit interface kept the wrong epoch", got)
	}
}
