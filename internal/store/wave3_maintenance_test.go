package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func awaitStoreCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("store did not reach the expected synchronization point")
		}
		runtime.Gosched()
	}
}

func awaitStoreResult(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("store operation did not complete")
	}
}

func waitForReclaim(t *testing.T, s *Store) {
	t.Helper()
	awaitStoreCondition(t, func() bool {
		s.readerPinMu.Lock()
		defer s.readerPinMu.Unlock()
		return s.readerCond != nil
	})
}

func TestCheckpointReclaimIgnoresNewReadersAndCloseDrains(t *testing.T) {
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	ctx := t.Context()
	item := snap.Hosts[0].Items[0].ID
	if err := appendFixture(s, ctx, transaction{History: []Sample{{ItemID: item, Clock: 1, Value: "old"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	oldEpoch := s.pinReader()
	old := s.data.History[item][0].Ref.Record
	s.mu.Unlock()
	releaseOld := sync.OnceFunc(func() { s.unpinReader(oldEpoch) })
	defer releaseOld()
	oldPath, err := s.recordPath(old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.readPinned(old); err != nil {
		t.Fatal(err)
	}
	if err := appendFixture(s, ctx, transaction{
		History: []Sample{{ItemID: item, Clock: 2, Value: "new"}},
		Prune:   map[int64]int64{item: 2},
		State:   map[string]*string{"committed": ptr("value")},
	}); err != nil {
		t.Fatal(err)
	}
	published := make(chan error, 1)
	go func() { published <- s.Checkpoint(ctx) }()
	waitForReclaim(t, s)
	if record, err := s.readPinned(old); err != nil || record.History[0].Value != "old" {
		t.Fatal("old reader lost its captured segment", record.History, err)
	}
	read := make(chan error, 1)
	releaseNewReader := make(chan struct{})
	releaseNew := sync.OnceFunc(func() { close(releaseNewReader) })
	defer releaseNew()
	go func() {
		s.mu.Lock()
		epoch := s.pinReader()
		s.mu.Unlock()
		defer s.unpinReader(epoch)
		rows, err := s.History(ctx, item, 0, 1)
		if err == nil && (len(rows) != 1 || rows[0].Value != "new") {
			err = fmt.Errorf("new reader returned %v", rows)
		}
		if err == nil {
			var value string
			value, err = s.State(ctx, "committed")
			if err == nil && value != "value" {
				err = fmt.Errorf("State returned %q", value)
			}
		}
		if err == nil {
			err = appendFixture(s, ctx, transaction{State: map[string]*string{"written": ptr("yes")}})
		}
		read <- err
		<-releaseNewReader
	}()
	awaitStoreResult(t, read)
	select {
	case err := <-published:
		t.Fatalf("checkpoint completed while the old reader held its pin: %v", err)
	default:
	}
	releaseOld()
	awaitStoreResult(t, published)
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete WAL survived reclaim", err)
	}
	closed := make(chan struct{})
	go func() {
		s.Close()
		close(closed)
	}()
	awaitStoreCondition(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.closed
	})
	select {
	case <-closed:
		t.Fatal("Close returned with an active reader")
	default:
	}
	if _, err := s.State(ctx, "committed"); !errors.Is(err, os.ErrClosed) {
		t.Fatal("Close still admits readers", err)
	}
	releaseNew()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not drain")
	}
}

func TestCheckpointCadenceAfterSlowReclaim(t *testing.T) {
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	item := snap.Hosts[0].Items[0].ID
	ctx := t.Context()
	if err := appendFixture(s, ctx, transaction{History: []Sample{{ItemID: item, Clock: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	epoch := s.pinReader()
	s.mu.Unlock()
	release := sync.OnceFunc(func() { s.unpinReader(epoch) })
	defer release()
	if err := appendFixture(s, ctx, transaction{Prune: map[int64]int64{item: 2}}); err != nil {
		t.Fatal(err)
	}
	published := make(chan error, 1)
	go func() { published <- s.Checkpoint(ctx) }()
	waitForReclaim(t, s)
	for range 4096 {
		if err := appendFixture(s, ctx, transaction{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := appendFixture(s, ctx, transaction{State: map[string]*string{"tail": ptr("kept")}}); err != nil {
		t.Fatal(err)
	}
	release()
	awaitStoreResult(t, published)
	s.mu.Lock()
	err := s.maybeCheckpoint()
	retriggered := s.checkpointDone != nil
	captured, sequence := s.checkpointSequence, s.data.Sequence
	s.mu.Unlock()
	if err != nil || retriggered || sequence-captured != 4097 {
		t.Fatal("checkpoint immediately retriggered or advanced past its durable capture", err, retriggered, captured, sequence)
	}
	s.Close()
	recovered, err := Open(s.dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if value, err := recovered.State(ctx, "tail"); err != nil || value != "kept" {
		t.Fatal("tail lost after cadence reset", value, err)
	}
	// A new full window must still trigger a checkpoint.
	recovered.mu.Lock()
	err = recovered.maybeCheckpoint()
	started := recovered.checkpointDone != nil
	recovered.mu.Unlock()
	if err != nil || !started {
		t.Fatal("automatic checkpoint did not rearm", started, err)
	}
}

func TestHistorySampleSizeMatchesWALJSON(t *testing.T) {
	for _, sample := range []Sample{
		{},
		{ItemID: -1 << 63, Clock: 1<<63 - 1, NS: -99, Value: "\x00\b\f\n\r\t\\\"<>&\u2028\u2029漢\xff", Type: "log",
			Log: &LogMetadata{Source: "a<&é\xff", Severity: -99, EventID: 1<<63 - 1, Timestamp: -1 << 63}},
	} {
		raw, err := json.Marshal(sample)
		if err != nil || int(historySampleSize(sample)) != len(raw)+1 {
			t.Fatalf("row size %d, encoded size %d, %v", historySampleSize(sample), len(raw)+1, err)
		}
	}
}

func TestCompactionDoesNotRewriteDenseSegmentAfterBudgetCutoff(t *testing.T) {
	for _, secondary := range []bool{false, true} {
		t.Run(fmt.Sprintf("secondary=%t", secondary), func(t *testing.T) {
			s, _ := seedQueue(t, t.TempDir())
			defer s.Close()
			ctx := t.Context()
			// Escaping stores six bytes per input byte. Legacy checkpoints carry
			// the old estimate, so both segments pass the initial density filter.
			escaped := func(mebibytes int) string { return strings.Repeat("\x00", (mebibytes<<20)/6) }
			addSegment := func(liveRows, liveMiB, expiredMiB int, item int64) recordRef {
				t.Helper()
				tx := transaction{History: []Sample{{ItemID: item, Clock: 1, Value: escaped(expiredMiB)}}}
				value := escaped(liveMiB)
				for i := 0; i < liveRows; i++ {
					tx.History = append(tx.History, Sample{ItemID: item, Clock: int64(i + 2), Value: value})
				}
				if err := appendFixture(s, ctx, tx); err != nil {
					t.Fatal(err)
				}
				if err := s.Checkpoint(ctx); err != nil {
					t.Fatal(err)
				}
				return s.data.History[item][1].Ref.Record
			}
			var sparse recordRef
			var dense recordRef
			prune := map[int64]int64{2: 2}
			if secondary {
				sparse = addSegment(1, 14, 16, 1)
				dense = addSegment(3, 4, 4, 2)
				prune[1] = 2
			} else {
				dense = addSegment(6, 4, 18, 2)
			}
			if err := appendFixture(s, ctx, transaction{Prune: prune}); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			// Represent the persisted 24b29e9 estimates for the logically
			// identical rows. Their byte counts exclude JSON escape expansion.
			for i, row := range s.data.History[2] {
				row.Bytes = 96 + uint32((4<<20)/6)
				s.data.History[2][i] = row
			}
			s.rebuildIndexes()
			before := s.data.Sequence
			_, err := s.compactHistory(ctx)
			after := s.data.Sequence
			checked := s.compactionChecked[dense.Segment]
			rows := s.data.History[2]
			s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if checked != len(rows) {
				t.Fatal("the candidate was not classified dense", checked, len(rows))
			}
			for _, row := range rows {
				if row.Ref.Record != dense {
					t.Fatal("compaction rewrote a prefix of a dense segment", dense, row.Ref.Record)
				}
			}
			if secondary {
				if after != before+1 || s.data.History[1][0].Ref.Record == sparse {
					t.Fatal("the first sparse segment was not relocated", before, after)
				}
			} else if after != before {
				t.Fatal("dense segment caused a WAL append", before, after)
			}
		})
	}
}

func TestCheckpointMapsRoundTripAndRejectMissingChunk(t *testing.T) {
	d := emptyState()
	d.Sequence, d.Revision = 42, 900
	ref := valueRef{Record: recordRef{Segment: 2, Sequence: 5}, Index: 1}
	const entries = 900
	for i := int64(1); i <= entries; i++ {
		key := strconv.FormatInt(i, 10)
		d.Inbox[i], d.Outbox[i] = ref, delivery{Ref: ref, Category: "metric", Stream: key}
		d.Snapshots[i] = json.RawMessage(`{"revision":` + key + `,"hash":"` + strings.Repeat("a", 1200) + `"}`)
		d.Identity[key] = i
		d.AgentReceipts[key] = receiptIDs{{1, 2}, {4, 5}}
		d.State[key] = "kept"
	}
	d.History[1] = []historyRef{{Ref: ref, Clock: 15}}
	for _, format := range []string{"current", "legacy-root", "legacy-single"} {
		t.Run(format, func(t *testing.T) {
			s := &Store{}
			f, err := os.CreateTemp(t.TempDir(), "checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			write := func(value any) {
				t.Helper()
				b, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.Write(frame(d.Sequence, b)); err != nil {
					t.Fatal(err)
				}
			}
			switch format {
			case "current":
				if err := s.writeCheckpoint(f, d); err != nil {
					t.Fatal(err)
				}
			case "legacy-root":
				if _, err := f.WriteString(chunkedCheckpointMagic); err != nil {
					t.Fatal(err)
				}
				root := checkpointRoot{Data: d, HistoryRows: 1, StateKeys: len(d.State)}
				root.Data.History, root.Data.State = nil, nil
				write(root)
				write(checkpointChunk{Item: 1, History: d.History[1]})
				write(checkpointChunk{State: d.State})
			case "legacy-single":
				write(d)
			}
			seq, err := s.loadCheckpoint(f)
			if err != nil || seq != d.Sequence || !reflect.DeepEqual(s.data, d) {
				t.Fatal("checkpoint maps changed during recovery", seq, err)
			}
			if format != "current" {
				return
			}
			info, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			end := info.Size()
			offset := int64(len(chunkedCheckpointMagic))
			raw, _, size, err := readFrame(f, offset, uint64(end-offset-frameHeader), false)
			var root checkpointRoot
			if err != nil || json.Unmarshal(raw, &root) != nil || root.Maps == nil ||
				root.Data.Outbox != nil || root.Data.Inbox != nil || root.Data.Snapshots != nil ||
				root.Data.Identity != nil || root.Data.AgentReceipts != nil {
				t.Fatal("current checkpoint did not split the large maps", err)
			}
			frames := 0
			for offset += size; offset < end; {
				_, _, size, err = readFrame(f, offset, uint64(end-offset-frameHeader), false)
				if err != nil || size > checkpointChunkBytes+frameHeader {
					t.Fatal("invalid checkpoint chunk", size, err)
				}
				frames++
				if offset+size == end {
					break
				}
				offset += size
			}
			if frames < 12 {
				t.Fatal("expected multiple chunks for all large maps", frames)
			}
			if err := f.Truncate(offset); err != nil {
				t.Fatal(err)
			}
			if _, err := s.loadCheckpoint(f); err == nil {
				t.Fatal("checkpoint accepted a missing final map frame")
			}
		})
	}
}

func TestStandbyRepeatsCompactionRequestedDuringPublication(t *testing.T) {
	ctx := t.Context()
	assignment := ReplicaAssignment{Domain: "compact", Epoch: 1, Primary: "a", Standby: "b"}
	b, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{ReplicaAssignment: assignment, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{ReplicaAssignment: assignment, Node: "a", Send: func(ctx context.Context, p []byte) error {
		return b.ApplyReplica(ctx, "a", p)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	large := strings.Repeat("x", 2<<20)
	var paths []string
	for item := int64(1); item <= 2; item++ {
		if err := appendFixture(a, ctx, transaction{History: []Sample{
			{ItemID: item, Clock: 1, Value: large}, {ItemID: item, Clock: 2, Value: "kept"},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := b.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
		path, err := b.recordPath(b.data.History[item][0].Ref.Record)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	b.mu.Lock()
	epoch := b.pinReader()
	b.mu.Unlock()
	release := sync.OnceFunc(func() { b.unpinReader(epoch) })
	defer release()
	for item := int64(1); item <= 2; item++ {
		if err := appendFixture(a, ctx, transaction{Maintenance: true, Prune: map[int64]int64{item: 2}}); err != nil {
			t.Fatal(err)
		}
		if item == 1 {
			waitForReclaim(t, b)
		}
	}
	b.mu.Lock()
	done := b.replicaMaintenance
	b.mu.Unlock()
	release()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("standby maintenance did not drain")
	}
	for i, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("standby did not reclaim both sparse segments", path, err)
		}
		rows, err := b.History(ctx, int64(i+1), 0, -1)
		if err != nil || len(rows) != 1 || rows[0].Value != "kept" {
			t.Fatal("standby lost retained history", len(rows), err)
		}
	}
}
