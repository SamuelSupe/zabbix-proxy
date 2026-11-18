package store

import (
	"bytes"
	"context"
	"slices"
	"time"

	"errors"
	"path/filepath"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestDurableAcceptanceAndReplay(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state")
	s, e := Open(path, 2)
	if e != nil {
		t.Fatal(e)
	}
	snap := &config.Snapshot{Hash: "first", Hosts: []config.Host{{Name: "host", Items: []config.Item{{Key: "counter", OriginalKey: "counter"}}}}}
	if e = s.Apply(ctx, snap); e != nil {
		t.Fatal(e)
	}
	item := snap.Hosts[0].Items[0].ID
	value := "18446744073709551615"
	size := uint64(900)
	v := wire.Value{ID: 1, ItemID: item, Value: &value, Clock: 1700000000, LastLogSize: &size}
	if n, f, e := s.Accept(ctx, snap, "host", "session", []wire.Value{v}); n != 1 || f != 0 || e != nil {
		t.Fatalf("accept %d %d %v", n, f, e)
	}
	s.Close()
	s, e = Open(path, 2)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if n, _, e := s.Accept(ctx, snap, "host", "session", []wire.Value{v}); n != 1 || e != nil {
		t.Fatal(n, e)
	}
	status, _ := s.Status(ctx)
	if status["inbox"] != 1 {
		t.Fatal(status)
	}
	got, _, e := s.Cursor(ctx, item)
	if e != nil || got != size {
		t.Fatal(got, e)
	}
	in, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	r := Result{Outputs: []Output{{Category: "metric", Payload: []byte("data")}}, State: map[string]string{"test": "committed"}}
	if e = s.Commit(ctx, in, r); e != nil {
		t.Fatal(e)
	}
	if e = s.Commit(ctx, in, r); e == nil {
		t.Fatal("duplicate processing committed")
	}
	if _, e = s.Next(ctx); e != ErrEmpty {
		t.Fatal(e)
	}
	b, e := s.Batch(ctx, "metric", 10)
	if e != nil || len(b.IDs) != 1 {
		t.Fatal(b, e)
	}
	if e = s.Delivered(ctx, b.IDs); e != nil {
		t.Fatal(e)
	}
	if n, _, e := s.Accept(ctx, snap, "host", "session", []wire.Value{v}); n != 1 || e != nil {
		t.Fatal(n, e)
	}
	status, _ = s.Status(ctx)
	if status["inbox"] != 0 || status["outbox"] != 0 {
		t.Fatal(status)
	}
}
func TestFullBatchRollsBackDedupAndCursor(t *testing.T) {
	ctx := context.Background()
	s, e := Open(filepath.Join(t.TempDir(), "state"), 1)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "x", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if e = s.Apply(ctx, snap); e != nil {
		t.Fatal(e)
	}
	id := snap.Hosts[0].Items[0].ID
	v := "1"
	size := uint64(20)
	a := wire.Value{ID: 1, ItemID: id, Value: &v, LastLogSize: &size}
	b := a
	b.ID = 2
	if _, _, e = s.Accept(ctx, snap, "h", "s", []wire.Value{a, b}); !errors.Is(e, ErrFull) {
		t.Fatal(e)
	}
	status, _ := s.Status(ctx)
	if status["inbox"] != 0 {
		t.Fatal(status)
	}
	size, _, e = s.Cursor(ctx, id)
	if e != nil || size != 0 {
		t.Fatal(size, e)
	}
	if n, _, e := s.Accept(ctx, snap, "h", "s", []wire.Value{a}); n != 1 || e != nil {
		t.Fatal(n, e)
	}
}
func TestSnapshotIdentitySurvivesChange(t *testing.T) {
	ctx := context.Background()
	s, e := Open(filepath.Join(t.TempDir(), "state"), 10)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	a := &config.Snapshot{Hash: "a", Hosts: []config.Host{{Name: "h", Items: []config.Item{{OriginalKey: "key[{$PATH}]", Key: "key[old]"}}}}}
	if e = s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	b := &config.Snapshot{Hash: "b", Hosts: []config.Host{{Name: "h", Items: []config.Item{{OriginalKey: "key[{$PATH}]", Key: "key[new]"}}}}}
	if e = s.Apply(ctx, b); e != nil {
		t.Fatal(e)
	}
	if a.Hosts[0].Items[0].ID != b.Hosts[0].Items[0].ID {
		t.Fatal("identity changed")
	}
	old, e := s.Snapshot(ctx, a.Revision)
	if e != nil || old.Hosts[0].Items[0].Key != "key[old]" {
		t.Fatal(old, e)
	}
}

func TestFailedProblemBlocksItsRecoveryOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state")
	s, e := Open(path, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "stream", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if e = s.Apply(ctx, snap); e != nil {
		t.Fatal(e)
	}
	value := "1"
	if _, _, e = s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: snap.Hosts[0].Items[0].ID, Value: &value}}); e != nil {
		t.Fatal(e)
	}
	in, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Commit(ctx, in, Result{Outputs: []Output{
		{Stream: "a", Category: "keyevent", Payload: []byte("problem")},
		{Stream: "a", Category: "keyevent", Payload: []byte("recovery")},
		{Stream: "b", Category: "keyevent", Payload: []byte("unrelated")},
	}}); e != nil {
		t.Fatal(e)
	}

	b, e := s.Batch(ctx, "keyevent", 1)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Fail(ctx, b.IDs, "invalid payload"); e != nil {
		t.Fatal(e)
	}
	if e = s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(path, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()

	b, e = s.Batch(ctx, "keyevent", 10)
	if e != nil || string(b.Payload) != "unrelated" {
		t.Fatal(b, e)
	}
	if e = s.Replay(ctx); e != nil {
		t.Fatal(e)
	}
	b, e = s.Batch(ctx, "keyevent", 10)
	if e != nil || string(b.Payload) != "problemrecoveryunrelated" {
		t.Fatal(b, e)
	}
}

func TestBatchByteLimitSurvivesOldCheckpoint(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	in, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	sizes := []int{maxBatchBytes / 2, maxBatchBytes / 2, 1, maxBatchBytes + 1}
	var outputs []Output
	for i, size := range sizes {
		outputs = append(outputs, Output{Category: "metric", Payload: bytes.Repeat([]byte{byte('a' + i)}, size)})
	}
	if e = s.Commit(ctx, in, Result{Outputs: outputs}); e != nil {
		t.Fatal(e)
	}
	// Older version-1 checkpoints lack the optional payload-size hint.
	for id, v := range s.data.Outbox {
		v.PayloadBytes = 0
		s.data.Outbox[id] = v
	}
	if e = s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	for _, want := range []struct {
		ids     int
		payload []byte
	}{{2, append(append([]byte{}, outputs[0].Payload...), outputs[1].Payload...)}, {1, outputs[2].Payload}, {1, outputs[3].Payload}} {
		batch, e := s.Batch(ctx, "metric", 100)
		if e != nil || len(batch.IDs) != want.ids || !bytes.Equal(batch.Payload, want.payload) {
			t.Fatalf("batch: count=%d bytes=%d error=%v", len(batch.IDs), len(batch.Payload), e)
		}
		if e = s.Delivered(ctx, batch.IDs); e != nil {
			t.Fatal(e)
		}
	}
	batch, e := s.Batch(ctx, "metric", 100)
	if e != nil || len(batch.IDs) != 0 {
		t.Fatal(batch.IDs, e)
	}
}

func TestQueueStatusAcrossCheckpointAndReplay(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	defer func() { s.Close() }()
	acceptOne(t, s, snap)
	in, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Commit(ctx, in, Result{History: []Sample{{ItemID: in.ItemID, Clock: 1, Value: "old"}, {ItemID: in.ItemID, Clock: time.Now().Unix(), Value: "current"}}, Outputs: []Output{{Category: "metric", Payload: []byte("m")}, {Category: "keyevent", Stream: "a", Payload: []byte("problem")}, {Category: "keyevent", Stream: "a", Payload: []byte("recovery")}}}); e != nil {
		t.Fatal(e)
	}
	check := func(pending, failed, history int64) {
		t.Helper()
		v, e := s.Status(ctx)
		if e != nil || v["inbox"] != 0 || v["outbox"] != pending || v["failed"] != failed || v["history"] != history {
			t.Fatal(v, e)
		}
	}
	check(3, 0, 2)
	problem, e := s.Batch(ctx, "keyevent", 1)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e = s.Fail(ctx, problem.IDs, "bad data"); e != nil {
			t.Fatal(e)
		}
	}
	check(2, 1, 2)
	if e = s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	metric, e := s.Batch(ctx, "metric", 10)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Delivered(ctx, metric.IDs); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	check(1, 1, 2)
	blocked, e := s.Batch(ctx, "keyevent", 10)
	if e != nil || len(blocked.IDs) != 0 {
		t.Fatal(blocked.IDs, e)
	}
	if e = s.Replay(ctx); e != nil {
		t.Fatal(e)
	}
	check(2, 0, 2)
	events, e := s.Batch(ctx, "keyevent", 10)
	if e != nil || string(events.Payload) != "problemrecovery" {
		t.Fatal(events, e)
	}
	if e = s.Delivered(ctx, events.IDs); e != nil {
		t.Fatal(e)
	}
	check(0, 0, 2)
	if e = s.Prune(ctx, snap); e != nil {
		t.Fatal(e)
	}
	check(0, 0, 1)
	s.Close()
	s, e = Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	check(0, 0, 1)
}

func TestQuarantinedStreamSurvivesDeliveredIndexCompaction(t *testing.T) {
	ctx := context.Background()
	s, snap := seedQueue(t, filepath.Join(t.TempDir(), "state"))
	defer s.Close()
	acceptOne(t, s, snap)
	in, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	outputs := []Output{{Category: "keyevent", Stream: "a", Payload: []byte("problem")}, {Category: "keyevent", Stream: "a", Payload: []byte("recovery")}}
	for i := 0; i < 5000; i++ {
		outputs = append(outputs, Output{Category: "keyevent", Payload: []byte("unrelated")})
	}
	if e = s.Commit(ctx, in, Result{Outputs: outputs}); e != nil {
		t.Fatal(e)
	}
	problem, e := s.Batch(ctx, "keyevent", 1)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Fail(ctx, problem.IDs, "bad"); e != nil {
		t.Fatal(e)
	}
	remaining, e := s.Batch(ctx, "keyevent", 6000)
	if e != nil || len(remaining.IDs) != 5000 {
		t.Fatal(len(remaining.IDs), e)
	}
	if e = s.Delivered(ctx, remaining.IDs); e != nil {
		t.Fatal(e)
	}
	blocked, e := s.Batch(ctx, "keyevent", 6000)
	if e != nil || len(blocked.IDs) != 0 {
		t.Fatal(blocked.IDs, e)
	}
	if e = s.Replay(ctx); e != nil {
		t.Fatal(e)
	}
	replay, e := s.Batch(ctx, "keyevent", 10)
	if e != nil || string(replay.Payload) != "problemrecovery" {
		t.Fatal(replay, e)
	}
}

func TestReceivedBatchReadDoesNotExposeCachedPointers(t *testing.T) {
	ctx := context.Background()
	s, snap := seedQueue(t, filepath.Join(t.TempDir(), "state"))
	defer s.Close()
	acceptOne(t, s, snap)
	first, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	*first.Value.Value = "changed"
	*first.Value.LastLogSize = 999
	first.Host = "other"
	again, e := s.Next(ctx)
	if e != nil || *again.Value.Value != "original" || *again.Value.LastLogSize != 42 || again.Host != "h" {
		t.Fatal(again, e)
	}
}

func TestLatestHistoryRespectsWindowAndArrivalOrderAcrossRecovery(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	id := snap.Hosts[0].Items[0].ID
	commit := func(samples []Sample) {
		t.Helper()
		v := "1"
		if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: id, Value: &v}}); err != nil {
			t.Fatal(err)
		}
		in, err := s.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range samples {
			samples[i].ItemID = id
		}
		if err = s.Commit(ctx, in, Result{History: samples}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(until, ns int64, want string) {
		t.Helper()
		values, err := s.HistoryAt(ctx, id, 10, until, ns, 1)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			if len(values) != 0 {
				t.Fatal(values)
			}
			return
		}
		if len(values) != 1 || values[0].Value != want {
			t.Fatal(values, want)
		}
	}
	commit([]Sample{{Clock: 10, NS: 2, Value: "first"}, {Clock: 20, Value: "future"}, {Clock: 10, NS: 1, Value: "older"}, {Clock: 10, NS: 2, Value: "same record later"}})
	check(10, 2, "same record later")
	commit([]Sample{{Clock: 9, NS: 9, Value: "before window"}, {Clock: 10, NS: 2, Value: "later transaction"}, {Clock: 10, NS: 3, Value: "after ns"}})
	for phase := 0; phase < 2; phase++ {
		check(10, 2, "later transaction")
		check(10, 1, "older")
		check(10, 0, "")
		check(20, 0, "future")
		values, err := s.HistoryAt(ctx, id, 10, 10, 2, 2)
		if err != nil || len(values) != 2 || values[0].Value != "later transaction" || values[1].Value != "same record later" {
			t.Fatal(values, err)
		}
		if phase == 0 {
			// A pre-index checkpoint can contain references in arrival order.
			rows := s.data.History[id]
			for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
				rows[i], rows[j] = rows[j], rows[i]
			}
			if err := s.Checkpoint(ctx); err != nil {
				t.Fatal(err)
			}
			s.Close()
			var err error
			s, err = Open(dir, 100)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	s.Close()
}

func TestTimerCoalescesAcrossFullQueueRestartAndCompletion(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	s.MaxPending = 1
	snap.Hash = "timer"
	snap.Hosts[0].Triggers = []config.Trigger{{ID: "timer", Expression: "now()>0"}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if err := s.QueueTimer(ctx, snap); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.Next(ctx)
	if err != nil || first.Kind != "timer" {
		t.Fatal(first, err)
	}
	s.Close()
	s, err = Open(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.QueueTimer(ctx, snap); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(ctx)
	if err != nil || status["inbox"] != 1 {
		t.Fatal(status, err)
	}
	if err = s.Commit(ctx, first, Result{}); err != nil {
		t.Fatal(err)
	}
	if err = s.QueueTimer(ctx, snap); err != nil {
		t.Fatal(err)
	}
	next, err := s.Next(ctx)
	if err != nil || next.ID <= first.ID {
		t.Fatal(next, err)
	}
}

func TestAdmissionPinsRevisionAndRejectsDisabledItemWithoutCursorMutation(t *testing.T) {
	ctx := context.Background()
	s, old := seedQueue(t, filepath.Join(t.TempDir(), "state"))
	defer s.Close()
	value := "1"
	batch := []wire.Value{{Key: old.Hosts[0].Items[0].Key, Value: &value}}
	if n, failed, err := s.Accept(ctx, old, "h", "", batch); err != nil || n != 1 || failed != 0 {
		t.Fatal(n, failed, err)
	}
	next, err := s.Snapshot(ctx, old.Revision)
	if err != nil {
		t.Fatal(err)
	}
	next.Hash = "disabled"
	off := false
	next.Hosts[0].Items[0].Enabled = &off
	if err = s.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	cursor := uint64(999)
	batch[0].LastLogSize = &cursor
	if n, failed, err := s.Accept(ctx, next, "h", "", batch); err != nil || n != 0 || failed != 1 {
		t.Fatal(n, failed, err)
	}
	if size, _, err := s.Cursor(ctx, next.Hosts[0].Items[0].ID); err != nil || size != 0 {
		t.Fatal(size, err)
	}
	if n, failed, err := s.Accept(ctx, old, "h", "", batch); err != nil || n != 1 || failed != 0 {
		t.Fatal("old collection configuration was not retained", n, failed, err)
	}
	in, err := s.Next(ctx)
	if err != nil || in.Revision != old.Revision {
		t.Fatal(in, err)
	}
}

func TestHostObjectScheduleFitsPartialCapacity(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "object-queue", HostObjects: &config.HostObjects{Interval: "10s"}, Hosts: []config.Host{{Name: "a"}, {Name: "b"}, {Name: "c"}}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"a", "b", "c"} {
		if err := s.QueueHostObjects(ctx, snap, 1700000000+10*int64(i)); err != nil {
			t.Fatal(err)
		}
		in, err := s.Next(ctx)
		if err != nil || in.Host != want {
			t.Fatal(in, err)
		}
		if err = s.Commit(ctx, in, Result{State: map[string]string{"hostobject:queued:" + in.Host: ""}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProblemsUsesFrozenNamesAndLegacySingleFault(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "problems", Hosts: []config.Host{{Name: "h", Triggers: []config.Trigger{{ID: "a", Name: "new label", ManualClose: true}, {ID: "b", Name: "legacy"}}}}}
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	m := `{"Problem":true,"Faults":["two","one"],"FaultNames":{"one":"frozen"}}`
	legacy := `{"Problem":true,"Fault":"old"}`
	if err = s.append(ctx, transaction{State: map[string]*string{"trigger:h:a": &m, "trigger:h:b": &legacy}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Problems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Problem{{"h", "a", "frozen", "one", true}, {"h", "a", "new label", "two", true}, {"h", "b", "legacy", "old", false}}
	if !slices.Equal(got, want) {
		t.Fatalf("problems %+v, want %+v", got, want)
	}
}
