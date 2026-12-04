package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestNextRevalidatesAfterConcurrentConsumption(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{Key: "log"}, {Key: "log"}}); err != nil {
		t.Fatal(err)
	}
	// Stall the file lookup after the queue prefix has been captured.
	s.readerMu.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			s.readerMu.Unlock()
		}
	}()
	read := make(chan error, 1)
	go func() {
		in, err := s.Next(ctx)
		if err == nil && in.ID != 2 {
			err = fmt.Errorf("returned consumed input %d", in.ID)
		}
		read <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.readerPinMu.Lock()
		pinned := len(s.activeReaders) != 0
		s.readerPinMu.Unlock()
		if pinned {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reader never pinned its prefix")
		}
		runtime.Gosched()
	}
	written := make(chan error, 1)
	go func() { written <- s.Commit(ctx, &Input{ID: 1}, Result{}) }()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled input read held the writer lock")
	}
	unlocked = true
	s.readerMu.Unlock()
	if err := <-read; err != nil {
		t.Fatal(err)
	}
}

func TestOversizedSparseSegmentAndUncertainCompactionWrite(t *testing.T) {
	for _, fail := range []bool{true, false} {
		t.Run(fmt.Sprint("failed-write-", fail), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			s, snap := seedQueue(t, dir)
			defer s.Close()
			id := snap.Hosts[0].Items[0].ID
			size := segmentLimit
			if fail {
				size = 2 << 20
			}
			tx := transaction{History: []Sample{{ItemID: id, Clock: 1, Value: strings.Repeat("x", size)}, {ItemID: id, Clock: time.Now().Unix(), Value: "survivor"}}}
			if err := appendFixture(s, ctx, tx); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(dir, segmentName(s.segment))
			if err := s.Checkpoint(ctx); err != nil {
				t.Fatal(err)
			}
			if err := appendFixture(s, ctx, transaction{Prune: map[int64]int64{id: 2}}); err != nil {
				t.Fatal(err)
			}
			if fail {
				if err := s.journal.Close(); err != nil {
					t.Fatal(err)
				}
				s.mu.Lock()
				_, err := s.compactHistory(ctx)
				s.mu.Unlock()
				if err == nil || s.fault != err {
					t.Fatalf("copy write did not latch its failure: %v, fault %v", err, s.fault)
				}
				if _, err := s.Status(ctx); !errors.Is(err, s.fault) {
					t.Fatal(err)
				}
			} else {
				if err := s.Prune(ctx, snap); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(old); !os.IsNotExist(err) {
					t.Fatalf("large sparse segment remains: %v", err)
				}
			}
			s.Close()
			restored, err := Open(dir, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			rows, err := restored.History(ctx, id, 0, -1)
			if err != nil || len(rows) != 1 || rows[0].Value != "survivor" {
				t.Fatal(rows, err)
			}
		})
	}
}

func TestRetentionBatchesRecoverWithoutRoutineCheckpoint(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, snap := seedQueue(t, dir)
	defer s.Close()
	id := snap.Hosts[0].Items[0].ID
	tx := transaction{State: map[string]*string{}, History: []Sample{{ItemID: id, Clock: 1}, {ItemID: id, Clock: time.Now().Unix()}}}
	val := "1"
	for i := range 9000 {
		tx.State[fmt.Sprintf("trend:%d:uint:%d", id, i*3600)] = &val
	}
	keep := fmt.Sprintf("trend:%d:uint:%d", id, time.Now().Unix()/3600*3600)
	tx.State[keep] = &val
	tx.State["snmp:receipt:expire"] = &val
	if err := appendFixture(s, ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.sequence
	s.Close()
	var err error
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.ExpireSNMPReceipts(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err = s.Prune(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if s.checkpointSequence != before || s.sequence != before+4 {
		t.Fatal("unexpected checkpoint or mutation count", s.checkpointSequence, s.sequence, before)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.data.State) != 1 || s.data.State[keep] != "1" || len(s.snmpReceipts) != 0 || len(s.trendKeys[id]) != 1 || s.historyCount != 1 {
		t.Fatal("retention tail did not recover", len(s.data.State), s.historyCount)
	}
}

func TestPinnedAvailabilityAndOrphanMarkers(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := config.Host{Name: "h", Address: "localhost:10050", SNMPInterfaces: []config.SNMPInterface{{ID: "a", Address: "localhost:161"}}, Items: []config.Item{{ID: 15, Key: "k", Mode: "passive", DiscoveryParent: 2}}, Triggers: []config.Trigger{{ID: "tr", DiscoveryParent: 2}}, DiscoveryParent: 2}
	// A recovered pre-epoch snapshot may still use the legacy SNMP state.
	initial := &config.Snapshot{Revision: 1, Hash: "old", Hosts: []config.Host{h}}
	if err := commitCoreFixture(s, transaction{Snapshot: initial}); err != nil {
		t.Fatal(err)
	}
	_, release, err := s.AcquireSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := config.AgentForItem(h, config.Item{})
	keys := []string{passiveKey(h, a, 0), snmpStateKey(h, h.SNMPInterfaces[0], 0), SNMPAvailabilityKey("h", "a"), lostItem(15), lostTrigger("h", "tr"), lostHost("h")}
	state := map[string]*string{}
	for _, k := range keys {
		state[k] = ptr("1")
	}
	if err := appendFixture(s, ctx, transaction{State: state}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, &config.Snapshot{Hash: "new"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if s.data.State[k] != "1" {
			t.Errorf("pinned revision lost %s", k)
		}
	}
	release()
	if err := s.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if s.data.State[k] != "" {
			t.Errorf("orphan survived: %s", k)
		}
	}
}

func TestBoundedAgentSessionsAndDelayedIDsAcrossRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, snap := seedQueue(t, dir)
	defer s.Close()
	base := time.Now().Unix()
	tx := transaction{}
	for i := range maxAgentSessions + 1 {
		tx.Receipts = append(tx.Receipts, agentReceipt{Session: identityKey("h", strconv.Itoa(i)), Observed: base + int64(i), IDs: []uint64{1}})
	}
	var ids []uint64
	for i := range maxReceiptRanges + 2 {
		ids = append(ids, 1+uint64(2*i))
	}
	last := strconv.Itoa(maxAgentSessions)
	tx.Receipts = append(tx.Receipts, agentReceipt{Session: identityKey("h", last), Observed: base + 100, IDs: ids}, agentReceipt{Session: identityKey("other", "0"), Observed: base, IDs: []uint64{1}})
	if err := appendFixture(s, ctx, tx); err != nil {
		t.Fatal(err)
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
	defer s.Close()
	if _, ok := s.data.State[agentReceiptLastSeen+identityKey("h", "0")]; ok {
		t.Fatal("evicted timestamp survived")
	}
	if len(s.data.AgentReceipts) != maxAgentSessions+1 || len(s.data.AgentReceipts[identityKey("h", last)]) != maxReceiptRanges {
		t.Fatal("session or range cap changed across checkpoint")
	}
	// ID 2 is behind the watermark. The recent even ID remains a hole.
	for _, id := range []uint64{2, ids[len(ids)-1] - 1, ids[len(ids)-1] - 1} {
		if n, bad, err := s.Accept(ctx, snap, "h", last, []wire.Value{{ID: id, Key: "log"}}); err != nil || n != 1 || bad != 0 {
			t.Fatal(n, bad, err)
		}
	}
	if n, bad, err := s.Accept(ctx, snap, "h", strings.Repeat("x", maxSessionBytes+1), []wire.Value{{ID: 1, Key: "log"}}); err != nil || n != 0 || bad != 1 {
		t.Fatal(n, bad, err)
	}
	if len(s.data.Inbox) != 1 {
		t.Fatal("unexpected deduplication result", len(s.data.Inbox))
	}
}

func TestCanceledAdmissionsDoNotWaitForWriter(t *testing.T) {
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &agentAdmission{ctx: ctx, snap: snap, host: "h", done: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	go s.commitAgentAdmissions([]*agentAdmission{r})
	select {
	case <-r.done:
		if !errors.Is(r.err, context.Canceled) {
			t.Fatal(r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled admission waited for the writer")
	}
}

func TestReplayBatchesPreserveQuarantinedStreamOrder(t *testing.T) {
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	acceptOne(t, s, snap)
	in, err := s.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const n = 2050
	outputs := make([]Output, n+1)
	ids := make([]int64, n)
	for i := range outputs {
		outputs[i] = Output{Category: "keyevent", Stream: "chain", Payload: []byte("x")}
		if i < n {
			ids[i] = int64(i + 1)
		}
	}
	if err := s.Commit(t.Context(), in, Result{Outputs: outputs}); err != nil {
		t.Fatal(err)
	}
	if err := s.Fail(t.Context(), ids, "bad"); err != nil {
		t.Fatal(err)
	}
	if got := s.outputIDs("keyevent"); len(got) != 0 {
		t.Fatal("quarantined stream still in active index", len(got))
	}
	out, err := s.Batch(t.Context(), "keyevent", n+1)
	if err != nil || len(out.IDs) != 0 {
		t.Fatal("failed predecessor bypassed", len(out.IDs), err)
	}
	w := s.channels["keyevent"]
	before := w.sequence
	if err = s.Replay(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err = s.Batch(t.Context(), "keyevent", n+1)
	if err != nil || !slices.Equal(out.IDs, append(ids, n+1)) || w.sequence-before != 3 {
		t.Fatal("batched replay lost order", len(out.IDs), w.sequence-before, err)
	}
}

func TestComputationSharesOutputSequenceWithSNMPPublisher(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	acceptOne(t, s, snap)
	batch, err := s.BeginComputation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := batch.Stage(ctx, &batch.Inputs[0], Result{Outputs: []Output{{Category: "object", Payload: []byte("computed")}}}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	tx := transaction{State: map[string]*string{}}
	for _, key := range []string{"snmp:receipt:x", "snmp:usm-clock:x", "snmp:trap-file:x", "timer:queued"} {
		tx.State[key] = ptr("1")
	}
	if err = appendFixture(s, ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishSNMPObject(ctx, snap, &snap.Hosts[0], &config.SNMPInterface{}, Output{Category: "object", Stream: "device", Payload: []byte("device")}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := s.Batch(ctx, "object", 2)
	if err != nil || !slices.Equal(out.IDs, []int64{1, 2}) || string(out.Payload) != "devicecomputed" {
		t.Fatal(out, err)
	}
}

func TestSchedulerAdvancesAcrossBoundedCommits(t *testing.T) {
	ctx := t.Context()
	for _, objects := range []bool{false, true} {
		t.Run(fmt.Sprintf("host_objects_%t", objects), func(t *testing.T) {
			s, err := Open(t.TempDir(), 2000)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			snap := &config.Snapshot{Revision: 1, Hash: "scheduled", HostObjects: &config.HostObjects{Interval: "60s"}}
			var checks []CalculatedCheck
			for i := range 2*maxScheduledInputs + 1 {
				h := config.Host{Name: strconv.Itoa(i)}
				it := config.Item{ID: int64(i + 1), Mode: "calculated", Key: "k", Delay: "60s"}
				h.Items = []config.Item{it}
				snap.Hosts = append(snap.Hosts, h)
				checks = append(checks, CalculatedCheck{Host: h.Name, Item: it})
			}
			if err := commitCoreFixture(s, transaction{Snapshot: snap}); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				if objects {
					err = s.QueueHostObjects(ctx, snap, 1000)
				} else {
					err = s.QueueCalculated(ctx, snap, checks, 1000)
				}
				if err != nil || len(s.data.Inbox) != min(len(checks), (i+1)*maxScheduledInputs) {
					t.Fatal(i, len(s.data.Inbox), err)
				}
			}
			seen := make(map[string]bool)
			for _, ref := range s.data.Inbox {
				if ref.Index != 0 {
					continue
				}
				record, err := s.read(ref.Record)
				if err != nil {
					t.Fatal(err)
				}
				for _, in := range record.Inputs {
					seen[in.Host] = true
				}
			}
			if len(seen) != len(checks) {
				t.Fatal("scheduled duplicate or omitted host", len(seen))
			}
		})
	}
}

func TestPollCacheTracksPinnedRevisionsAndOwnsReturnedData(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var revisions []int64
	var views []*admissionVersion
	var release []func()
	for i := range 3 {
		snap := &config.Snapshot{Hash: strconv.Itoa(i), Hosts: []config.Host{{Name: "h", Address: fmt.Sprintf("127.0.0.1:%d", 10050+i), Items: []config.Item{{Key: "k", Mode: "passive"}}}}}
		if err := s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		_, unpin, err := s.AcquireSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, unpin)
		revisions = append(revisions, snap.Revision)
		v, err := s.admission(snap.Revision)
		if err != nil {
			t.Fatal(err)
		}
		views = append(views, v)
	}
	for i, rev := range revisions {
		v, err := s.admission(rev)
		if err != nil || v != views[i] {
			t.Fatal("pinned admission was rebuilt", rev, err)
		}
		snap, err := s.Snapshot(ctx, rev)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AcceptPassive(ctx, snap, "h", snap.Hosts[0].Items[0].ID, nil, true, 100); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			got, err := s.PollAvailability(ctx, rev)
			if err != nil || len(got) != 1 {
				t.Fatal(got, err)
			}
			for k, v := range got {
				if v.Available != 1 {
					t.Fatal(v)
				}
				delete(got, k)
			}
		}
		release[i]()
	}
	if err := s.Prune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if len(s.admissions) != 1 {
		t.Fatal("obsolete views retained", len(s.admissions))
	}
}

func TestHeadPrunePreservesFrozenHistoryThroughLateInsert(t *testing.T) {
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	id := snap.Hosts[0].Items[0].ID
	tx := transaction{}
	for i := range 5000 {
		tx.History = append(tx.History, Sample{ItemID: id, Clock: int64(i)})
	}
	if err := appendFixture(s, t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	frozen := freezeState(s.data)
	s.checkpointHistory = frozen.History
	before := slices.Clone(frozen.History[id])
	if err := appendFixture(s, t.Context(), transaction{Prune: map[int64]int64{id: 1}}); err != nil {
		t.Fatal(err)
	}
	if &s.data.History[id][0] != &frozen.History[id][1] {
		t.Fatal("single head expiration copied the hot history slice")
	}
	if err := appendFixture(s, t.Context(), transaction{History: []Sample{{ItemID: id, Clock: 3, NS: 1}}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, frozen.History[id]) {
		t.Fatal("late insert mutated captured checkpoint")
	}
	if err := appendFixture(s, t.Context(), transaction{Prune: map[int64]int64{id: 4990}}); err != nil {
		t.Fatal(err)
	}
	rows := s.data.History[id]
	if len(rows) != 10 || cap(rows) > 32 {
		t.Fatal("history spike retained its allocation", len(rows), cap(rows))
	}
}
