package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestSynchronousWALRecoversLostReplicaReplyAndPromotesColdSeed(t *testing.T) {
	ctx := context.Background()
	aDir, bDir, cDir := t.TempDir(), t.TempDir(), t.TempDir()
	v1 := ReplicaAssignment{Domain: "linux", Epoch: 1, Primary: "a", Standby: "b"}
	open := func(path, node string, a ReplicaAssignment, send func(context.Context, []byte) error) *Store {
		t.Helper()
		s, err := OpenReplicated(path, 100, ReplicaOptions{ReplicaAssignment: a, Node: node, Send: send})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	b := open(bDir, "b", v1, nil)
	drop, dropBefore := false, false
	var last []byte
	send := func(ctx context.Context, data []byte) error {
		last = data
		if dropBefore {
			return fmt.Errorf("standby unavailable before sync")
		}
		if err := b.ApplyReplica(ctx, "a", data); err != nil {
			return err
		}
		if drop {
			return fmt.Errorf("standby response lost after sync")
		}
		return nil
	}
	a := open(aDir, "a", v1, send)
	snap := &config.Snapshot{Hash: "v1", Hosts: []config.Host{{Name: "h",
		Items: []config.Item{{Key: "sensor", Mode: "active"}}}}}
	if err := a.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	key := snap.Hosts[0].Items[0].ID
	value := "42"
	accept := func(s *Store, id uint64) error {
		_, _, err := s.AcceptAgent(ctx, snap, "h", "session", []wire.Value{{ItemID: key, ID: id, Value: &value}})
		return err
	}
	if err := accept(a, 1); err != nil {
		t.Fatal(err)
	}
	in, err := a.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	outputs := make([]Output, 0, len(outputCategories))
	for _, c := range outputCategories {
		outputs = append(outputs, Output{Category: c, Payload: []byte(c)})
	}
	if err := a.Commit(ctx, in, Result{Outputs: outputs, State: map[string]string{"calculated": "once"}}); err != nil {
		t.Fatal(err)
	}
	dropBefore = true
	if err := accept(a, 2); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatalf("accepted without a replica response: %v", err)
	}
	if err := accept(a, 3); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatalf("another input passed the uncertain transaction: %v", err)
	}
	a.Close()
	b.Close()
	b = open(bDir, "b", v1, nil)
	a = open(aDir, "a", v1, send)
	if status, err := b.Status(ctx); err != nil || status["inbox"] != 0 {
		t.Fatal(status, err)
	}
	if _, err := a.Status(ctx); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatalf("reopened primary became ready before retrying its unresolved intent: %v", err)
	}
	dropBefore = false
	if err := a.ResumeReplication(ctx); err != nil {
		t.Fatal(err)
	}
	if err := accept(a, 2); err != nil {
		t.Fatal(err)
	}
	st, err := a.Status(ctx)
	if err != nil || st["inbox"] != 1 || st["outbox"] != int64(len(outputs)) {
		t.Fatal(st, err)
	}
	in, err = a.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Commit(ctx, in, Result{}); err != nil {
		t.Fatal(err)
	}
	drop = true
	if err := accept(a, 3); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatal(err)
	}
	value = "99" // The caller may reuse its input after a failed acceptance.
	drop = false
	if err := a.ResumeReplication(ctx); err != nil {
		t.Fatal(err)
	}
	for _, replica := range []*Store{a, b} {
		in, err := replica.Next(ctx)
		if err != nil || in.Value.Value == nil || *in.Value.Value != "42" {
			t.Fatalf("retry must commit the original input on both replicas: %+v, %v", in, err)
		}
	}
	// Simulate a crash that persisted the committed WAL head but lost the unlink.
	a.Close()
	if err := os.WriteFile(filepath.Join(aDir, replicaPendingFile), last, 0600); err != nil {
		t.Fatal(err)
	}
	a = open(aDir, "a", v1, send)
	if err := accept(a, 3); err != nil {
		t.Fatal(err)
	}
	st, err = a.Status(ctx)
	if err != nil || st["inbox"] != 1 {
		t.Fatal(st, err)
	}
	a.Close()
	b.Close()
	seedReplica(t, bDir, cDir)
	v2 := ReplicaAssignment{Domain: "linux", Epoch: 2, Primary: "b", Standby: "c"}
	c := open(cDir, "c", v2, nil)
	b = open(bDir, "b", v2, func(ctx context.Context, data []byte) error {
		return c.ApplyReplica(ctx, "b", data)
	})
	if err := c.ApplyReplica(ctx, "b", last); err == nil {
		t.Fatal("standby accepted a stale epoch from its current peer")
	}
	for _, category := range outputCategories {
		batch, err := b.Batch(ctx, category, 10)
		if err != nil || string(batch.Payload) != category || len(batch.IDs) != 1 {
			t.Fatal(category, batch, err)
		}
		if err := b.Delivered(ctx, batch.IDs); err != nil {
			t.Fatal(err)
		}
	}
	st, err = c.Status(ctx)
	if err != nil || st["inbox"] != 1 || st["outbox"] != 0 {
		t.Fatal(st, err)
	}
	if state, err := c.State(ctx, "calculated"); err != nil || state != "once" {
		t.Fatal(state, err)
	}
	if _, err := Open(aDir, 100); err == nil {
		t.Fatal("replicated directory opened as a standalone writer")
	}
}

func TestReplicatedComputationBatchSurvivesLostReplyAndPromotion(t *testing.T) {
	ctx := context.Background()
	aDir, bDir, cDir := t.TempDir(), t.TempDir(), t.TempDir()
	placement := ReplicaAssignment{Domain: "linux", Epoch: 1, Primary: "a", Standby: "b"}
	open := func(dir, node string, send func(context.Context, []byte) error) *Store {
		t.Helper()
		s, err := OpenReplicated(dir, 100, ReplicaOptions{ReplicaAssignment: placement, Node: node, Send: send})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	b := open(bDir, "b", nil)
	drop := false
	var record []byte
	send := func(ctx context.Context, body []byte) error {
		record = body
		if err := b.ApplyReplica(ctx, "a", body); err != nil {
			return err
		}
		if drop {
			return errors.New("reply lost after batch was synced")
		}
		return nil
	}
	a := open(aDir, "a", send)
	snap := &config.Snapshot{Hash: "v1", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "sensor", Mode: "active"}}}}}
	if err := a.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	var values []wire.Value
	for i, value := range []string{"one", "two", "three"} {
		values = append(values, wire.Value{ID: uint64(i + 1), Key: "sensor", Value: &value})
	}
	if n, rejected, err := a.AcceptAgent(ctx, snap, "h", "session", values); err != nil || n != 3 || rejected != 0 {
		t.Fatal(n, rejected, err)
	}
	// Both nodes can upgrade an old checkpoint with accepted, unprocessed input.
	for _, s := range []*Store{a, b} {
		s.data.Version = legacyReplicaVersion
		if err := s.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	b = open(bDir, "b", nil)
	a = open(aDir, "a", send)
	stage := func() *ComputationBatch {
		t.Helper()
		batch, err := a.BeginComputation(ctx)
		if err != nil || len(batch.Inputs) != 3 {
			t.Fatal(batch, err)
		}
		for i := range batch.Inputs {
			in := &batch.Inputs[i]
			r := Result{Outputs: []Output{{Category: "metric", Payload: []byte(*in.Value.Value)}}, State: map[string]string{"last": *in.Value.Value}}
			if ok, err := batch.Stage(ctx, in, r); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
		return batch
	}
	batch := stage()
	if err := a.ResetRuntimeCaches(ctx); err != nil {
		t.Fatal(err)
	}
	if err := batch.Commit(ctx); !errors.Is(err, ErrComputationChanged) {
		t.Fatalf("stale computation was published: %v", err)
	}
	batch = stage()
	drop = true
	if err := batch.Commit(ctx); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatal(err)
	}
	var oldReader struct{ Tx struct{ Consume int64 } }
	if err := json.Unmarshal(record, &oldReader); err == nil {
		t.Fatal("old replica could silently ignore grouped input consumption")
	}
	a.Close()
	b.Close()
	seedReplica(t, bDir, cDir)
	placement.Epoch, placement.Primary, placement.Standby = 2, "b", "c"
	c := open(cDir, "c", nil)
	b = open(bDir, "b", func(ctx context.Context, body []byte) error { return c.ApplyReplica(ctx, "b", body) })
	if n, failed, err := b.AcceptAgent(ctx, snap, "h", "session", values); err != nil || n != 3 || failed != 0 {
		t.Fatal(n, failed, err)
	}
	for _, s := range []*Store{b, c} {
		if _, err := s.Next(ctx); !errors.Is(err, ErrEmpty) {
			t.Fatal("acknowledged input was queued again", err)
		}
		out, err := s.Batch(ctx, "metric", 100)
		if err != nil || len(out.IDs) != 3 || string(out.Payload) != "onetwothree" {
			t.Fatal(out, err)
		}
		if state, err := s.State(ctx, "last"); err != nil || state != "three" {
			t.Fatal(state, err)
		}
	}
}

func TestReplicaRejectsEmptyBackupForExistingState(t *testing.T) {
	ctx := context.Background()
	aDir, bDir := t.TempDir(), t.TempDir()
	a, err := Open(aDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	snap := &config.Snapshot{Hash: "existing", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "sensor", Mode: "active"}}}}}
	if err := a.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	a.Close()
	v1 := ReplicaAssignment{Domain: "linux", Epoch: 1, Primary: "a", Standby: "b"}
	b, err := OpenReplicated(bDir, 100, ReplicaOptions{ReplicaAssignment: v1, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err = OpenReplicated(aDir, 100, ReplicaOptions{ReplicaAssignment: v1, Node: "a", Send: func(ctx context.Context, data []byte) error {
		return b.ApplyReplica(ctx, "a", data)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	value := "1"
	if _, _, err := a.AcceptAgent(ctx, snap, "h", "session", []wire.Value{{ID: 1, ItemID: snap.Hosts[0].Items[0].ID, Value: &value}}); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatalf("accepted against an unseeded standby: %v", err)
	}
	if _, err := b.Snapshot(ctx, 0); !errors.Is(err, ErrEmpty) {
		t.Fatalf("divergent transaction changed standby: %v", err)
	}
	b.Close()
	changed := v1
	changed.Primary = "c"
	if s, err := OpenReplicated(bDir, 100, ReplicaOptions{ReplicaAssignment: changed, Node: "b"}); err == nil {
		s.Close()
		t.Fatal("same epoch accepted another primary")
	}
}

func seedReplica(t *testing.T, source, dest string) {
	t.Helper()
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStandbyCompactsSparseWAL(t *testing.T) {
	ctx := t.Context()
	r := ReplicaAssignment{Domain: "d", Epoch: 1, Primary: "a", Standby: "b"}
	standbyDir := t.TempDir()
	b, err := OpenReplicated(standbyDir, 100, ReplicaOptions{ReplicaAssignment: r, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{ReplicaAssignment: r, Node: "a", Send: func(ctx context.Context, p []byte) error { return b.ApplyReplica(ctx, "a", p) }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	snap := &config.Snapshot{Hash: "v1", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k", Mode: "active", History: "7d"}}}}}
	if err = a.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	id := snap.Hosts[0].Items[0].ID
	clock := time.Now().Unix()
	v := strings.Repeat("x", 2<<20)
	if n, _, e := a.AcceptAgent(ctx, snap, "h", "s", []wire.Value{{ItemID: id, ID: 1, Clock: clock, Value: &v}}); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	in, err := a.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Commit(ctx, in, Result{History: []Sample{{ItemID: id, Type: "text", Value: "small", Clock: clock}}}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{a, b} {
		if err = s.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if err = a.Prune(ctx, snap); err != nil {
			t.Fatal(err)
		}
	}
	bytes := func(s *Store) int64 {
		segs, e := s.segments()
		if e != nil {
			t.Fatal(e)
		}
		var total int64
		for _, seg := range segs {
			fi, e := os.Stat(filepath.Join(s.dir, segmentName(seg)))
			if e != nil {
				t.Fatal(e)
			}
			total += fi.Size()
		}
		rows, e := s.History(ctx, id, 0, 1)
		if e != nil || len(rows) != 1 || rows[0].Value != "small" {
			t.Fatal(rows, e)
		}
		return total
	}
	// Closing waits for the last replicated maintenance checkpoint. The
	// restarted standby must recover using only its own compacted segments.
	b.Close()
	recovered, err := OpenReplicated(standbyDir, 100, ReplicaOptions{ReplicaAssignment: r, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	x, y := bytes(a), bytes(recovered)
	t.Logf("same single live history sample after 3 maintenance passes: primary WAL %d bytes; standby WAL %d bytes", x, y)
	if x >= 1<<20 || y >= 1<<20 {
		t.Fatalf("sparse segment retained on primary or standby: %d, %d", x, y)
	}
}

func TestPendingIntentIOAllowsReadsAndFencesWriters(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	assignment := ReplicaAssignment{Domain: "d", Epoch: 1, Primary: "a", Standby: "b"}
	s, err := OpenReplicated(dir, 10, ReplicaOptions{ReplicaAssignment: assignment, Node: "a", Send: func(context.Context, []byte) error { return errors.New("unexpected send") }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Opening the temp intent blocks until there is a reader. Sync on the
	// pipe then fails, exercising the same uncertain-intent fault path.
	tmp := filepath.Join(dir, replicaPendingFile+".tmp")
	if err = syscall.Mkfifo(tmp, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- appendFixture(s, ctx, transaction{State: map[string]*string{"new": ptr("value")}}) }()
	deadline := time.Now().Add(3 * time.Second)
	reserved := false
	for !reserved && time.Now().Before(deadline) {
		if s.mu.TryLock() {
			reserved = s.replicaSending != nil
			s.mu.Unlock()
		}
		runtime.Gosched()
	}
	if reserved {
		if v, err := s.State(ctx, "new"); err != nil || v != "" {
			t.Error("reader saw an uncommitted value", v, err)
		}
		deadline, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		if err := appendFixture(s, deadline, transaction{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Error("writer bypassed intent", err)
		}
		cancel()
	}
	f, err := os.OpenFile(tmp, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := <-done; err == nil || s.fault != err {
		t.Fatal("pending write did not freeze the writer", err)
	}
	if !reserved {
		t.Fatal("pending I/O held store mutex")
	}
}

func TestStandbyRoutineMaintenanceSkipsCheckpoint(t *testing.T) {
	ctx := t.Context()
	a := ReplicaAssignment{Domain: "d", Epoch: 1, Primary: "a", Standby: "b"}
	b, err := OpenReplicated(t.TempDir(), 10, ReplicaOptions{ReplicaAssignment: a, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	p, err := OpenReplicated(t.TempDir(), 10, ReplicaOptions{ReplicaAssignment: a, Node: "a", Send: func(ctx context.Context, data []byte) error { return b.ApplyReplica(ctx, "a", data) }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, s := range []*Store{p, b} {
		if err := s.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before := b.checkpointSequence
	if err := appendFixture(p, ctx, transaction{Maintenance: true, State: map[string]*string{"old": nil}}); err != nil {
		t.Fatal(err)
	}
	b.Close()
	if b.checkpointSequence != before || b.data.Sequence <= before {
		t.Fatal("routine maintenance rewrote standby checkpoint", b.checkpointSequence, b.data.Sequence)
	}
}

func TestInterruptedPruneResumesAcrossReplicas(t *testing.T) {
	ctx := t.Context()
	r := ReplicaAssignment{Domain: "d", Epoch: 1, Primary: "a", Standby: "b"}
	backup, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{ReplicaAssignment: r, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	writes := 0
	opts := ReplicaOptions{ReplicaAssignment: r, Node: "a", Send: func(ctx context.Context, data []byte) error {
		if err := backup.ApplyReplica(ctx, "a", data); err != nil {
			return err
		}
		writes++
		if writes == 3 {
			return errors.New("lost second prune acknowledgement")
		}
		return nil
	}}
	dir := t.TempDir()
	primary, err := OpenReplicated(dir, 100, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	tx := transaction{State: make(map[string]*string)}
	for i := range 9000 {
		tx.State[fmt.Sprintf("trend:1:uint:%d", i*3600)] = ptr("1")
	}
	if err := appendFixture(primary, ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := primary.Prune(ctx, nil); !errors.Is(err, ErrReplicaUnavailable) {
		t.Fatal(err)
	}
	if len(primary.data.State) != 9000-4096 {
		t.Fatal("unacknowledged prune changed local state", len(primary.data.State))
	}
	primary.Close()
	primary, err = OpenReplicated(dir, 100, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	if err = primary.ResumeReplication(ctx); err != nil {
		t.Fatal(err)
	}
	if err = primary.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{primary, backup} {
		s.Close()
		if len(s.data.State) != 0 || len(s.trendKeys) != 0 || *s.data.Replica != *primary.data.Replica {
			t.Fatal("incomplete prune or divergent replica", len(s.data.State), s.data.Replica)
		}
	}
}
