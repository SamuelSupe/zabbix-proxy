package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestQuarantinedBacklogStaysOffActiveIndexAcrossRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, snap := seedQueue(t, dir)
	defer func() { s.Close() }()
	const blocked = 10000
	s.MaxPending = blocked + 10
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Quarantine the stream after some records are already indexed, then
	// append more while the failure is active.
	const initial = blocked / 2
	outputs := make([]Output, initial+1)
	for i := range outputs {
		outputs[i] = Output{Category: "keyevent", Stream: "chain", Payload: []byte("chain")}
	}
	if err := s.Commit(ctx, in, Result{Outputs: outputs}); err != nil {
		t.Fatal(err)
	}
	if err := s.Fail(ctx, []int64{1, 3}, "barrier"); err != nil {
		t.Fatal(err)
	}
	value := "next"
	if n, _, err := s.Accept(ctx, snap, "h", "session", []wire.Value{{ID: 2, ItemID: snap.Hosts[0].Items[0].ID, Value: &value}}); err != nil || n != 1 {
		t.Fatal("accept second input", n, err)
	}
	in, err = s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	outputs = make([]Output, blocked-initial+2)
	for i := range outputs[:len(outputs)-2] {
		outputs[i] = Output{Category: "keyevent", Stream: "chain", Payload: []byte("chain")}
	}
	outputs[len(outputs)-2] = Output{Category: "keyevent", Stream: "healthy", Payload: []byte("healthy")}
	outputs[len(outputs)-1] = Output{Category: "keyevent", Stream: "other", Payload: []byte("other")}
	if err := s.Commit(ctx, in, Result{Outputs: outputs}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	healthy := []int64{blocked + 2, blocked + 3}
	if ids := s.outputIDs("keyevent"); !slices.Equal(ids, healthy) || len(s.outboxOrder["keyevent"].blocked["chain"]) != blocked-1 {
		t.Fatal("healthy scan still contains quarantined records", len(ids))
	}
	batch, err := s.BatchExcept(ctx, "keyevent", 1, healthy[:1])
	if err != nil || !slices.Equal(batch.IDs, healthy[1:]) {
		t.Fatal("reserved ID or quarantine blocked a healthy stream", batch.IDs, err)
	}
	if err := s.Delivered(ctx, append(slices.Clone(healthy), 1)); err != nil {
		t.Fatal(err)
	}
	batch, err = s.Batch(ctx, "keyevent", blocked+1)
	if err != nil || !slices.Equal(batch.IDs, []int64{2}) {
		t.Fatal("first barrier clear did not expose only the prefix", batch.IDs, err)
	}
	if err := s.Retry(ctx, []int64{4}, time.Minute, "backoff"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetDeliveryBackoff(ctx, "keyevent"); err != nil {
		t.Fatal(err)
	}
	if err := s.Replay(ctx); err != nil {
		t.Fatal(err)
	}
	batch, err = s.Batch(ctx, "keyevent", blocked+1)
	if err != nil || len(batch.IDs) != blocked {
		t.Fatal("replay did not restore the stream", len(batch.IDs), err)
	}
	for i, id := range batch.IDs {
		if id != int64(i+2) {
			t.Fatalf("replay lost ID order at %d: %d", i, id)
		}
	}
}

func TestOversizedOutputTransactionDoesNotPrepareChannelsOrFault(t *testing.T) {
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	ctx := t.Context()
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The repeated slice bounds the fixture's input memory while its
	// serialized base64 payload exceeds the real transaction limit.
	payload := make([]byte, 3<<20)
	outputs := make([]Output, maxRecord/(4<<20)+1)
	for i := range outputs {
		outputs[i] = Output{Category: outputCategories[i%len(outputCategories)], Payload: payload}
	}
	before, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, in, Result{Outputs: outputs}); !errors.Is(err, ErrRecordTooLarge) {
		t.Fatal("unbounded computation reached channel preparation", err)
	}
	after, err := s.Status(ctx)
	if err != nil || after["inbox"] != before["inbox"] || after["wal_sequence"] != before["wal_sequence"] {
		t.Fatal("size error consumed or faulted the queue", after, err)
	}
	for cat, w := range s.channels {
		if int64(w.sequence) != before["wal_"+cat+"_sequence"] {
			t.Fatal("oversized transaction advanced channel", cat, w.sequence)
		}
	}
	if err := s.Commit(ctx, in, Result{Outputs: []Output{{Category: "metric", Payload: []byte("ok")}}}); err != nil {
		t.Fatal("retry could not consume original input", err)
	}
	batch, err := s.Batch(ctx, "metric", 1)
	if err != nil || string(batch.Payload) != "ok" {
		t.Fatal(batch, err)
	}
}

func TestCommittedQueriesContinueDuringReplicaSend(t *testing.T) {
	ctx := t.Context()
	entered := make(chan struct{})
	resume := make(chan struct{})
	block := false
	s, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{
		ReplicaAssignment: ReplicaAssignment{Domain: "reads", Epoch: 1, Primary: "a", Standby: "b"}, Node: "a",
		Send: func(context.Context, []byte) error {
			if block {
				close(entered)
				<-resume
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	snap := &config.Snapshot{Hash: "query", Hosts: []config.Host{{
		Name: "h", Triggers: []config.Trigger{{ID: "t", Name: "open"}},
	}}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	key := "trigger:h:t"
	if err := appendFixture(s, ctx, transaction{
		Cursors: map[int64]LogCursor{2: {Size: 3, Mtime: 4}},
		State:   map[string]*string{key: ptr(`{"Problem":true,"Fault":"old"}`), "trigger:retired:h:t": ptr("1/1")},
	}); err != nil {
		t.Fatal(err)
	}
	block = true
	writer := make(chan error, 1)
	go func() {
		writer <- appendFixture(s, ctx, transaction{Cursors: map[int64]LogCursor{2: {Size: 5}}, State: map[string]*string{key: nil}})
	}()
	sending := make(chan error, 1)
	go func() {
		<-entered
		sending <- nil
	}()
	awaitStoreResult(t, sending)
	queries := make(chan error, 1)
	go func() {
		size, mtime, err := s.Cursor(ctx, 2)
		if err != nil || size != 3 || mtime != 4 {
			queries <- fmt.Errorf("Cursor: %d, %d, %v", size, mtime, err)
			return
		}
		cursors, err := s.Cursors(ctx, []int64{2})
		if err != nil || cursors[2] != (LogCursor{3, 4}) {
			queries <- fmt.Errorf("Cursors: %v, %v", cursors, err)
			return
		}
		retired, err := s.TriggerRetired(ctx, &Input{ID: 1, Revision: 1}, "h", "t")
		if err != nil || !retired {
			queries <- fmt.Errorf("TriggerRetired: %t, %v", retired, err)
			return
		}
		states, err := s.TriggerStates(ctx, snap)
		if err != nil || states[key] == "" {
			queries <- fmt.Errorf("TriggerStates: %v, %v", states, err)
			return
		}
		problems, err := s.Problems(ctx)
		if err != nil || len(problems) != 1 || problems[0].Fault != "old" {
			queries <- fmt.Errorf("Problems: %v, %v", problems, err)
			return
		}
		queries <- nil
	}()
	awaitStoreResult(t, queries)
	release()
	awaitStoreResult(t, writer)
	if size, _, err := s.Cursor(ctx, 2); err != nil || size != 5 {
		t.Fatal("new cursor did not become visible", size, err)
	}
}
