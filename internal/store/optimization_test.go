package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestColdSeedEncryptedReplicationMatchesAcrossNodes(t *testing.T) {
	ctx := t.Context()
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("5a", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(StateKeyEnvironment, key)

	seedDir := t.TempDir()
	s, err := Open(seedDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	snap := &config.Snapshot{Hash: "v1", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k", Mode: "active"}}}}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	// Force a startup checkpoint upgrade on both replicas when they boot from this copy.
	s.data.Version = legacyChannelVersion
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()

	aDir, bDir := t.TempDir(), t.TempDir()
	seedReplica(t, seedDir, aDir)
	seedReplica(t, seedDir, bDir)

	placement := ReplicaAssignment{Domain: "linux", Epoch: 1, Primary: "a", Standby: "b"}
	b, err := OpenReplicated(bDir, 100, ReplicaOptions{ReplicaAssignment: placement, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err := OpenReplicated(aDir, 100, ReplicaOptions{ReplicaAssignment: placement, Node: "a", Send: func(ctx context.Context, body []byte) error {
		return b.ApplyReplica(ctx, "a", body)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	val := "10"
	if accepted, failed, err := a.AcceptAgent(ctx, snap, "h", "s", []wire.Value{{ItemID: snap.Hosts[0].Items[0].ID, ID: 1, Value: &val}}); err != nil || accepted != 1 || failed != 0 {
		t.Fatalf("cold-seeded encrypted cluster diverged: accepted=%d failed=%d err=%v", accepted, failed, err)
	}
}

func TestEncryptStatePreCheckpointLegacyOutboxIsRestartable(t *testing.T) {
	t.Setenv(StateKeyEnvironment, "")
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	snap := &config.Snapshot{Hash: "v1", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	// Write a legacy core-WAL output directly (no channel WAL) and remove
	// checkpoint so the store simulates a pre-checkpoint legacy upgrade.
	s.mu.Lock()
	if _, err := s.journalWriter.appendRecord(transaction{Outputs: []queuedOutput{{ID: 1, Output: Output{Category: "metric", Payload: []byte("legacy-secret")}}}}); err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	s.mu.Unlock()
	s.Close()
	if err := os.Remove(filepath.Join(dir, "checkpoint")); err != nil {
		t.Fatal(err)
	}

	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(StateKeyEnvironment, key)

	// Cancel mid-migration before publishing checkpoint, then rerun EncryptState.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := EncryptState(canceled, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if err := EncryptState(ctx, dir); err != nil {
		t.Fatalf("EncryptState failed after interrupted attempt: %v", err)
	}
	reopened, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	batch, err := reopened.Batch(ctx, "metric", 10)
	if err != nil || string(batch.Payload) != "legacy-secret" {
		t.Fatalf("migrated outbox lost: %+v %v", batch, err)
	}
}

func TestInvalidOutputCategoryDoesNotFaultStore(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, in, Result{Outputs: []Output{{Category: "bogus", Payload: []byte("x")}}}); err == nil {
		t.Fatal("expected error for invalid category")
	}
	// Store must remain healthy and able to commit valid outputs.
	if err := s.Commit(ctx, in, Result{Outputs: []Output{{Category: "metric", Payload: []byte("ok")}}}); err != nil {
		t.Fatalf("store faulted on invalid output category: %v", err)
	}
}

func TestResumeReplicationWaitsForInFlightSendAndRetries(t *testing.T) {
	ctx := t.Context()
	placement := ReplicaAssignment{Domain: "linux", Epoch: 1, Primary: "a", Standby: "b"}
	b, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{ReplicaAssignment: placement, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	entered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	a, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{
		ReplicaAssignment: placement, Node: "a",
		Send: func(ctx context.Context, body []byte) error {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				close(entered)
				<-releaseFirst
				return errors.New("transient disconnect")
			}
			return b.ApplyReplica(ctx, "a", body)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	snap := &config.Snapshot{Hash: "v1", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k", Mode: "active"}}}}}
	applyErr := make(chan error, 1)
	go func() { applyErr <- a.Apply(ctx, snap) }()
	<-entered

	resumeErr := make(chan error, 1)
	go func() { resumeErr <- a.ResumeReplication(ctx) }()
	time.Sleep(20 * time.Millisecond)
	close(releaseFirst)

	if err := <-applyErr; !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatalf("expected ErrReplicaUnavailable from first apply, got %v", err)
	}
	if err := <-resumeErr; err != nil {
		t.Fatalf("ResumeReplication did not retry after in-flight send failed: %v", err)
	}
	if _, err := a.Snapshot(ctx, 0); err != nil {
		t.Fatalf("snapshot missing after ResumeReplication: %v", err)
	}
}

func TestPinRevisionDoubleReleaseDoesNotUnderflow(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	_, release, err := s.AcquireSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	s.mu.Lock()
	count := s.snapshotPins[snap.Revision]
	_, exists := s.snapshotPins[snap.Revision]
	s.mu.Unlock()
	if exists || count != 0 {
		t.Fatalf("double release corrupted snapshotPins: exists=%v count=%d", exists, count)
	}
}

func TestPollAvailabilityIfChangedSkipsLastOnlyUpdates(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Address: "127.0.0.1:10050", Items: []config.Item{{Key: "agent.ping", Mode: "passive", ValueType: "uint"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	id := snap.Hosts[0].Items[0].ID
	if _, _, err := s.AcceptPassive(ctx, snap, "h", id, nil, true, 100); err != nil {
		t.Fatal(err)
	}
	_, ver1, changed, err := s.PollAvailabilityIfChanged(ctx, snap.Revision, 0)
	if err != nil || !changed || ver1 == 0 {
		t.Fatalf("initial PollAvailabilityIfChanged failed: ver=%d changed=%v err=%v", ver1, changed, err)
	}
	// Another healthy poll only advances Last; scheduling version must stay constant.
	if _, _, err := s.AcceptPassive(ctx, snap, "h", id, nil, true, 105); err != nil {
		t.Fatal(err)
	}
	_, ver2, changed, err := s.PollAvailabilityIfChanged(ctx, snap.Revision, ver1)
	if err != nil || changed || ver2 != ver1 {
		t.Fatalf("Last-only healthy poll bumped scheduling version: v1=%d v2=%d changed=%v err=%v", ver1, ver2, changed, err)
	}
	// An unreachable poll changes ErrorsFrom/DisableUntil and must bump version.
	if _, _, err := s.AcceptPassive(ctx, snap, "h", id, nil, false, 110); err != nil {
		t.Fatal(err)
	}
	_, ver3, changed, err := s.PollAvailabilityIfChanged(ctx, snap.Revision, ver2)
	if err != nil || !changed || ver3 == ver2 {
		t.Fatalf("state transition did not bump scheduling version: v2=%d v3=%d changed=%v err=%v", ver2, ver3, changed, err)
	}
}

func TestUSMClockExpiresByTTL(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	stale, _ := json.Marshal(struct {
		Boots, Clock uint32
		Observed     int64
		Host         string
	}{1, 10, time.Now().Add(-31 * 24 * time.Hour).Unix(), config.HostIdentity(snap.Hosts[0])})
	fresh, _ := json.Marshal(struct {
		Boots, Clock uint32
		Observed     int64
		Host         string
	}{1, 10, time.Now().Unix(), config.HostIdentity(snap.Hosts[0])})
	staleStr, freshStr := string(stale), string(fresh)
	if err := appendFixture(s, ctx, transaction{State: map[string]*string{
		"snmp:usm-clock:stale": &staleStr,
		"snmp:usm-clock:fresh": &freshStr,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if v, err := s.State(ctx, "snmp:usm-clock:stale"); err != nil || v != "" {
		t.Fatalf("stale USM clock survived prune: %q %v", v, err)
	}
	if v, err := s.State(ctx, "snmp:usm-clock:fresh"); err != nil || v == "" {
		t.Fatalf("fresh USM clock pruned unexpectedly: %q %v", v, err)
	}
}

func TestStoreCloseDoesNotStarveUnderConcurrentWriters(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	val := "1"
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := uint64(1); ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				_, _, _ = s.AcceptAgent(ctx, snap, "h", fmt.Sprintf("sess-%d", i%4), []wire.Value{{ItemID: snap.Hosts[0].Items[0].ID, ID: i, Value: &val}})
			}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	closed := make(chan struct{})
	go func() {
		s.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Store.Close starved under concurrent writers")
	}
	close(stop)
	wg.Wait()
}

func TestBatchExceptUnsortedReservedAndPackedHistoryCheckpoint(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	// Verify packed multi-item history chunk round-trips cleanly.
	tx := transaction{}
	for item := int64(1); item <= 500; item++ {
		for sample := int64(1); sample <= 20; sample++ {
			tx.History = append(tx.History, Sample{ItemID: item, Clock: sample, Value: "v"})
		}
	}
	if err := appendFixture(s, ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	dir := s.dir
	s.Close()
	reopened, err := Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, item := range []int64{1, 250, 500} {
		rows, err := reopened.History(ctx, item, 0, 25)
		if err != nil || len(rows) != 20 {
			t.Fatalf("packed history checkpoint lost rows for item %d: len=%d err=%v", item, len(rows), err)
		}
	}
	// Verify BatchExcept handles unsorted reserved IDs safely.
	acceptOne(t, reopened, snap)
	in, err := reopened.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Commit(ctx, in, Result{Outputs: []Output{
		{Category: "metric", Stream: "s1", Payload: []byte("a")},
		{Category: "metric", Stream: "s2", Payload: []byte("b")},
		{Category: "metric", Stream: "s3", Payload: []byte("c")},
	}}); err != nil {
		t.Fatal(err)
	}
	batch, err := reopened.BatchExcept(ctx, "metric", 10, []int64{3, 1})
	if err != nil || len(batch.IDs) != 1 || batch.IDs[0] != 2 {
		t.Fatalf("BatchExcept mishandled unsorted reserved IDs: %+v %v", batch, err)
	}
}
