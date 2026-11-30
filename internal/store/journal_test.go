package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func seedQueue(t *testing.T, dir string) (*Store, *config.Snapshot) {
	t.Helper()
	s, e := Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	snap := &config.Snapshot{Hash: "seed", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "log", History: "7d"}}}}}
	if e = s.Apply(context.Background(), snap); e != nil {
		t.Fatal(e)
	}
	return s, snap
}
func acceptOne(t *testing.T, s *Store, snap *config.Snapshot) {
	t.Helper()
	v := "original"
	size := uint64(42)
	_, _, e := s.Accept(context.Background(), snap, "h", "session", []wire.Value{{ID: 1, ItemID: snap.Hosts[0].Items[0].ID, Value: &v, Clock: 1700000000, LastLogSize: &size}})
	if e != nil {
		t.Fatal(e)
	}
}
func commitOne(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	in, e := s.Next(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Commit(ctx, in, Result{History: []Sample{{ItemID: in.ItemID, Clock: in.Value.Clock, Value: "123", Type: "uint"}}, Outputs: []Output{{Category: "metric", Payload: []byte("point")}}, State: map[string]string{"problem": "open"}}); e != nil {
		t.Fatal(e)
	}
}

func TestCheckpointKeepsLivePayloadAndReclaimsAfterDelivery(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	commitOne(t, s)
	oldSegment := s.segment
	if e := s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e := Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	b, e := s.Batch(ctx, "metric", 10)
	if e != nil || string(b.Payload) != "point" {
		t.Fatal(b, e)
	}
	hs, e := s.History(ctx, snap.Hosts[0].Items[0].ID, 0, 10)
	if e != nil || len(hs) != 1 || hs[0].Value != "123" {
		t.Fatal(hs, e)
	}
	if e = s.Delivered(ctx, b.IDs); e != nil {
		t.Fatal(e)
	}
	if e = s.Prune(ctx, snap); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(dir, segmentName(oldSegment))); !os.IsNotExist(e) {
		t.Fatalf("unreferenced segment not reclaimed: %v", e)
	}
	s.Close()
	s, e = Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	acceptOne(t, s, snap)
	status, e := s.Status(ctx)
	if e != nil || status["inbox"] != 0 || status["outbox"] != 0 || status["history"] != 0 {
		t.Fatal(status, e)
	}
	state, e := s.State(ctx, "problem")
	if e != nil || state != "open" {
		t.Fatal(state, e)
	}
}

func TestCheckpointLargerThanTransactionLimitRecoversLiveQueues(t *testing.T) {
	if os.Getenv("ZABBIX_WAL_TEST_LARGE_CHECKPOINT") != "1" {
		t.Skip("set ZABBIX_WAL_TEST_LARGE_CHECKPOINT=1 for the 256 MiB format boundary")
	}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	defer s.Close()
	acceptOne(t, s, snap)
	commitOne(t, s)
	value := "queued across checkpoint"
	if n, failed, err := s.Accept(ctx, snap, "h", "session", []wire.Value{{ID: 2, Key: "log", Value: &value}}); err != nil || n != 1 || failed != 0 {
		t.Fatal(n, failed, err)
	}
	// Reuse the padding string so the fixture needs little memory before encoding.
	padding := strings.Repeat("x", 8<<20)
	for i := 0; i <= maxRecord/len(padding); i++ {
		s.data.State[fmt.Sprintf("padding:%d", i)] = padding
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	in, err := s.Next(ctx)
	if err != nil || in.Value.Value == nil || *in.Value.Value != value {
		t.Fatal(in, err)
	}
	out, err := s.Batch(ctx, "metric", 10)
	if err != nil || string(out.Payload) != "point" {
		t.Fatal(out, err)
	}
	if state, err := s.State(ctx, "padding:32"); err != nil || state != padding {
		t.Fatal(len(state), err)
	}
	if err := s.Commit(ctx, in, Result{}); err != nil {
		t.Fatal(err)
	}
}

func TestTornTailRecoversOnlyCompleteTransactions(t *testing.T) {
	for _, bytesWritten := range []int{1, frameHeader - 1, frameHeader, frameHeader + 3} {
		t.Run(fmt.Sprintf("%d_bytes", bytesWritten), func(t *testing.T) {
			ctx := context.Background()
			dir := filepath.Join(t.TempDir(), "state")
			s, snap := seedQueue(t, dir)
			acceptOne(t, s, snap)
			seq, seg := s.sequence, s.segment
			s.Close()
			// A crash can leave a prefix of the next transaction, but not invalidate the
			// preceding acknowledged record. Recovery must not publish any of its fields.
			p, _ := json.Marshal(transaction{State: map[string]*string{"partial": ptr("bad")}})
			b := frame(seq+1, p)
			f, e := os.OpenFile(filepath.Join(dir, segmentName(seg)), os.O_APPEND|os.O_WRONLY, 0600)
			if e != nil {
				t.Fatal(e)
			}
			f.Write(b[:bytesWritten])
			f.Close()
			s, e = Open(dir, 100)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			in, e := s.Next(ctx)
			if e != nil || *in.Value.Value != "original" {
				t.Fatal(in, e)
			}
			value, e := s.State(ctx, "partial")
			if e != nil || value != "" {
				t.Fatal(value, e)
			}
			commitOne(t, s)
			if e = s.Checkpoint(ctx); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func ptr(v string) *string { return &v }

func TestCorruptionAndMissingSegmentFailClosed(t *testing.T) {
	for _, mode := range []string{"checksum", "checkpoint-checksum", "checkpoint-short", "checkpoint-trailing", "missing"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s, snap := seedQueue(t, dir)
			acceptOne(t, s, snap)
			seg := s.segment
			offset := s.data.Inbox[1].Record.Offset
			if mode != "checksum" {
				if e := s.Checkpoint(context.Background()); e != nil {
					t.Fatal(e)
				}
			}
			s.Close()
			path := filepath.Join(dir, segmentName(seg))
			if mode == "checkpoint-short" || mode == "checkpoint-trailing" {
				checkpoint := filepath.Join(dir, "checkpoint")
				info, err := os.Stat(checkpoint)
				if err != nil {
					t.Fatal(err)
				}
				size := info.Size() - 1
				if mode == "checkpoint-trailing" {
					size = info.Size() + 1
				}
				if err := os.Truncate(checkpoint, size); err != nil {
					t.Fatal(err)
				}
			} else if mode == "missing" {
				os.Remove(path)
			} else {
				f, e := os.OpenFile(path, os.O_RDWR, 0600)
				if e != nil {
					t.Fatal(e)
				}
				f.WriteAt([]byte{0xff}, offset+frameHeader+3)
				f.Close()
			}
			if recovered, e := Open(dir, 100); e == nil {
				recovered.Close()
				t.Fatal("corruption silently accepted")
			}
		})
	}
}
func TestWriterLockAndFailedAppend(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	defer s.Close()
	if other, e := Open(dir, 100); !errors.Is(e, ErrLocked) {
		if other != nil {
			other.Close()
		}
		t.Fatal(e)
	}
	// Closing the descriptor causes a concrete write failure, exercising the same
	// no-ACK/no-publication boundary as ENOSPC or a failing fsync.
	s.journal.Close()
	v := "1"
	size := uint64(12)
	if n, _, e := s.Accept(ctx, snap, "h", "s", []wire.Value{{ID: 1, ItemID: snap.Hosts[0].Items[0].ID, Value: &v, LastLogSize: &size}}); e == nil || n != 0 {
		t.Fatal(n, e)
	}
	if len(s.data.Inbox) != 0 || len(s.data.AgentReceipts) != 0 || len(s.data.Cursors) != 0 {
		t.Fatal("failed write published state")
	}
	if _, _, e := s.Accept(ctx, snap, "h", "s", nil); e == nil {
		t.Fatal("uncertain writer was reused")
	}
}
func TestEmptyTailCheckpointCanContinue(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	seq := s.sequence
	if e := s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	s.Close()
	if e := os.WriteFile(filepath.Join(dir, segmentName(seq+1)), []byte("ZP"), 0600); e != nil {
		t.Fatal(e)
	}
	s, e := Open(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	acceptOne(t, s, snap)
}

func TestProcessKillAtDurableBoundaries(t *testing.T) {
	if dir := os.Getenv("ZABBIX_WAL_CRASH_DIR"); dir != "" {
		stage := os.Getenv("ZABBIX_WAL_CRASH_STAGE")
		s, snap := seedQueue(t, dir)
		acceptOne(t, s, snap)
		if stage != "receive" {
			commitOne(t, s)
		}
		if stage == "delivery" {
			b, e := s.Batch(context.Background(), "metric", 10)
			if e != nil {
				t.Fatal(e)
			}
			if e = s.Delivered(context.Background(), b.IDs); e != nil {
				t.Fatal(e)
			}
		}
		if stage == "checkpoint" {
			if e := s.Checkpoint(context.Background()); e != nil {
				t.Fatal(e)
			}
		}
		os.Stdout.WriteString("COMMITTED\n")
		select {}
	}
	for _, stage := range []string{"receive", "compute", "delivery", "checkpoint"} {
		t.Run(stage, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcessKillAtDurableBoundaries$")
			cmd.Env = append(os.Environ(), "ZABBIX_WAL_CRASH_DIR="+dir, "ZABBIX_WAL_CRASH_STAGE="+stage)
			stdout, e := cmd.StdoutPipe()
			if e != nil {
				t.Fatal(e)
			}
			cmd.Stderr = os.Stderr
			if e = cmd.Start(); e != nil {
				t.Fatal(e)
			}
			defer cmd.Process.Kill()
			line, e := bufio.NewReader(stdout).ReadString('\n')
			if e != nil || line != "COMMITTED\n" {
				cmd.Wait()
				t.Fatal(line, e)
			}
			if e = cmd.Process.Kill(); e != nil {
				t.Fatal(e)
			}
			cmd.Wait()
			s, e := Open(dir, 100)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			snap, e := s.Snapshot(ctx, 0)
			if e != nil {
				t.Fatal(e)
			}
			acceptOne(t, s, snap)
			status, e := s.Status(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if stage == "receive" {
				if status["inbox"] != 1 || status["outbox"] != 0 {
					t.Fatal(status)
				}
			} else {
				expected := int64(1)
				if stage == "delivery" {
					expected = 0
				}
				if status["inbox"] != 0 || status["outbox"] != expected || status["history"] != 1 {
					t.Fatal(status)
				}
				state, e := s.State(ctx, "problem")
				if e != nil || state != "open" {
					t.Fatal(state, e)
				}
			}
			size, _, e := s.Cursor(ctx, snap.Hosts[0].Items[0].ID)
			if e != nil || size != 42 {
				t.Fatal(size, e)
			}
		})
	}
}

func TestInterruptedRecordInSealedSegmentIsCorruption(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	seg, seq := s.segment, s.sequence
	s.Close()
	f, e := os.OpenFile(filepath.Join(dir, segmentName(seg)), os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	io.WriteString(f, "ZP")
	f.Close()
	if e = os.WriteFile(filepath.Join(dir, segmentName(seq+1)), nil, 0600); e != nil {
		t.Fatal(e)
	}
	if s, e = Open(dir, 100); e == nil {
		s.Close()
		t.Fatal("non-tail truncation silently discarded")
	}
}

func TestRealDiskFullRecovery(t *testing.T) {
	root := os.Getenv("ZABBIX_WAL_TEST_TMPFS")
	if root == "" {
		t.Skip("requires a dedicated bounded tmpfs in OrbStack")
	}
	dir, e := os.MkdirTemp(root, "wal-full-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	s, snap := seedQueue(t, filepath.Join(dir, "state"))
	acceptOne(t, s, snap)
	filler := filepath.Join(dir, "filler")
	f, e := os.Create(filler)
	if e != nil {
		t.Fatal(e)
	}
	block := make([]byte, 65536)
	for written := 0; written < 64<<20; written += len(block) {
		_, e = f.Write(block)
		if e != nil {
			break
		}
	}
	f.Close()
	if !errors.Is(e, syscall.ENOSPC) {
		t.Fatal(e)
	}
	value := strings.Repeat("unacknowledged", 8192)
	cursor := uint64(999)
	n, _, e := s.Accept(context.Background(), snap, "h", "session", []wire.Value{{ID: 2, ItemID: snap.Hosts[0].Items[0].ID, Value: &value, LastLogSize: &cursor}})
	if e == nil || n != 0 {
		t.Fatalf("disk-full input was acknowledged: %d %v", n, e)
	}
	s.Close()
	if e = os.Remove(filler); e != nil {
		t.Fatal(e)
	}
	s, e = Open(filepath.Join(dir, "state"), 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	got, _, e := s.Cursor(context.Background(), snap.Hosts[0].Items[0].ID)
	if e != nil || got != 42 {
		t.Fatal(got, e)
	}
	in, e := s.Next(context.Background())
	if e != nil || *in.Value.Value != "original" {
		t.Fatal(in, e)
	}
	commitOne(t, s)
	n, _, e = s.Accept(context.Background(), snap, "h", "session", []wire.Value{{ID: 2, ItemID: snap.Hosts[0].Items[0].ID, Value: &value, LastLogSize: &cursor}})
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
}

func TestDiskFullCheckpointKeepsPreviousIndexAndSegments(t *testing.T) {
	root := os.Getenv("ZABBIX_WAL_TEST_TMPFS")
	if root == "" {
		t.Skip("requires a dedicated bounded tmpfs in OrbStack")
	}
	dir, e := os.MkdirTemp(root, "checkpoint-full-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	stateDir := filepath.Join(dir, "state")
	ctx := context.Background()
	s, snap := seedQueue(t, stateDir)
	acceptOne(t, s, snap)
	if e = s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
	previous, e := os.ReadFile(filepath.Join(stateDir, "checkpoint"))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Touch(ctx, "h", "last_config"); e != nil {
		t.Fatal(e)
	}
	f, e := os.Create(filepath.Join(dir, "filler"))
	if e != nil {
		t.Fatal(e)
	}
	for written := 0; written < 64<<20; written += 65536 {
		_, e = f.Write(make([]byte, 65536))
		if e != nil {
			break
		}
	}
	f.Close()
	if !errors.Is(e, syscall.ENOSPC) {
		t.Fatal(e)
	}
	if e = s.Checkpoint(ctx); e == nil {
		t.Fatal("checkpoint unexpectedly succeeded on full filesystem")
	}
	current, e := os.ReadFile(filepath.Join(stateDir, "checkpoint"))
	if e != nil || !bytes.Equal(previous, current) {
		t.Fatal("failed checkpoint replaced published index", e)
	}
	s.Close()
	if e = os.Remove(filepath.Join(dir, "filler")); e != nil {
		t.Fatal(e)
	}
	s, e = Open(stateDir, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	in, e := s.Next(ctx)
	if e != nil || *in.Value.Value != "original" {
		t.Fatal(in, e)
	}
	if s.data.Hosts["h"]["last_config"] == 0 {
		t.Fatal("post-checkpoint transaction lost")
	}
	commitOne(t, s)
	if e = s.Checkpoint(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestRuntimeReadCorruptionStopsAcknowledgements(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	defer s.Close()
	acceptOne(t, s, snap)
	commitOne(t, s)
	var ref recordRef
	for _, v := range s.data.Outbox {
		ref = v.Ref.Record
		break
	}
	path, e := s.recordPath(ref)
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.OpenFile(path, os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.WriteAt([]byte{0xff}, ref.Offset+frameHeader+3)
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Batch(ctx, "metric", 1); e == nil {
		t.Fatal("corrupted outbox accepted")
	}
	value := "must not acknowledge"
	if n, _, e := s.Accept(ctx, snap, "h", "new", []wire.Value{{ID: 2, ItemID: snap.Hosts[0].Items[0].ID, Value: &value}}); e == nil || n != 0 {
		t.Fatal(n, e)
	}
	if _, e = s.Status(ctx); e == nil {
		t.Fatal("corrupted storage remained ready")
	}
}

func TestOldCheckpointUpgradeKeepsAcceptedQueueAndPublishesReaderBarrier(t *testing.T) {
	for version := 1; version <= legacyLocalVersion; version++ {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := context.Background()
			dir := filepath.Join(t.TempDir(), "state")
			s, snap := seedQueue(t, dir)
			acceptOne(t, s, snap)
			s.data.Version = version
			if e := s.Checkpoint(ctx); e != nil {
				t.Fatal(e)
			}
			s.Close()
			s, e := Open(dir, 100)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			in, e := s.Next(ctx)
			if e != nil || *in.Value.Value != "original" {
				t.Fatal(in, e)
			}
			f, e := os.Open(filepath.Join(dir, "checkpoint"))
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()
			payload, _, _, e := readRecord(f, 0)
			if e != nil {
				t.Fatal(e)
			}
			var state struct{ Version int }
			if e = json.Unmarshal(payload, &state); e != nil || state.Version != checkpointVersion {
				t.Fatal(state, e)
			}
			if n, _, e := s.Accept(ctx, snap, "h", "session", []wire.Value{in.Value}); e != nil || n != 1 {
				t.Fatal(n, e)
			}
			status, e := s.Status(ctx)
			if e != nil || status["inbox"] != 1 {
				t.Fatal(status, e)
			}
		})
	}
}

func TestAgentReceiptUpgradePreservesHolesAcrossCheckpointAndTail(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	s.data.Version = 24
	s.data.Dedup = map[string]bool{`{"Host":"h","Session":"session","ID":1}`: true}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if err := commitCoreFixture(s, transaction{Dedup: []string{`{"Host":"h","Session":"session","ID":3}`}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	v := "gap"
	item := snap.Hosts[0].Items[0].ID
	retry := []wire.Value{{ID: 3, ItemID: item, Value: &v}, {ID: 1, ItemID: item, Value: &v}, {ID: 2, ItemID: item, Value: &v}}
	if accepted, failed, err := s.Accept(ctx, snap, "h", "session", retry); err != nil || failed != 0 || accepted != 3 {
		t.Fatal(accepted, failed, err)
	}
	if len(s.data.Inbox) != 1 {
		t.Fatal("only the previously unseen ID should enqueue", len(s.data.Inbox))
	}
	if err = s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err = s.Accept(ctx, snap, "h", "session", retry); err != nil || len(s.data.Inbox) != 1 {
		t.Fatal("a committed retry was enqueued after restart", len(s.data.Inbox), err)
	}
	if _, _, err = s.Accept(ctx, snap, "h", "other", retry); err != nil || len(s.data.Inbox) != 4 {
		t.Fatal("a new Agent session inherited another session's receipts", len(s.data.Inbox), err)
	}
}

func TestPrunePreservesInFlightAndQueuedSnapshotsAndRetiredRetention(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, old := seedQueue(t, dir)
	lease, release, err := s.AcquireSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	middle := &config.Snapshot{Hash: "shorter-history", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "log", History: "2h"}}}}}
	latest := &config.Snapshot{Hash: "removed", Hosts: []config.Host{{Name: "h"}}}
	for _, snap := range []*config.Snapshot{middle, latest} {
		if err := s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
	}
	current, err := s.ActiveSnapshotView(ctx)
	if err != nil || current.Revision != latest.Revision || lease.Revision != old.Revision {
		t.Fatal("active publication changed the in-flight view", current, lease, err)
	}
	copy, err := s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	copy.Hosts[0].Name = "mutated detached copy"
	if current.Hosts[0].Name != "h" {
		t.Fatal("detached snapshot mutated the active view")
	}
	if err := s.Prune(ctx, latest); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Snapshot(ctx, middle.Revision); !errors.Is(err, ErrEmpty) {
		t.Fatal("unreferenced configuration remains", err)
	}
	now := time.Now()
	value := "old-config"
	item := old.Hosts[0].Items[0].ID
	values := []wire.Value{
		{ID: 1, ItemID: item, Value: &value, Clock: now.Add(-3 * time.Hour).Unix()},
		{ID: 2, ItemID: item, Value: &value, Clock: now.Add(-time.Hour).Unix()},
	}
	if n, bad, err := s.Accept(ctx, lease, "h", "session", values); err != nil || n != 2 || bad != 0 {
		t.Fatal("in-flight sample lost its revision", n, bad, err)
	}
	release()
	if err = s.Prune(ctx, latest); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Prune(ctx, latest); err != nil {
		t.Fatal(err)
	}
	for _, value := range values {
		in, err := s.Next(ctx)
		if err != nil || in.Revision != old.Revision || in.Value.Clock != value.Clock {
			t.Fatal(in, err)
		}
		snap, err := s.Snapshot(ctx, in.Revision)
		if err != nil || snap.Hash != old.Hash {
			t.Fatal("queued sample no longer has its original configuration", snap, err)
		}
		if err = s.Commit(ctx, in, Result{History: []Sample{{ItemID: in.ItemID, Clock: in.Value.Clock, Value: *in.Value.Value}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Prune(ctx, latest); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Snapshot(ctx, old.Revision); !errors.Is(err, ErrEmpty) {
		t.Fatal("drained configuration was not reclaimed", err)
	}
	rows, err := s.History(ctx, item, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Clock != values[1].Clock {
		t.Fatal("retired history did not follow its last configured duration", rows, err)
	}
}

func TestSparseHistoryCompactionSurvivesUnpublishedCopyAndPreservesTieOrder(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	item := snap.Hosts[0].Items[0].ID
	clock := time.Now().Unix()
	commit := func(id uint64, raw, value string, out []Output) {
		t.Helper()
		if n, _, err := s.Accept(ctx, snap, "h", "session", []wire.Value{{ItemID: item, ID: id, Value: &raw, Clock: clock}}); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		in, err := s.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Commit(ctx, in, Result{History: []Sample{{ItemID: item, Clock: clock, Value: value}}, Outputs: out}); err != nil {
			t.Fatal(err)
		}
		if err = s.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
	}
	commit(1, strings.Repeat("x", 2<<20), "first", []Output{{Category: "metric", Payload: []byte("queued before compaction")}})
	oldPath := filepath.Join(dir, segmentName(s.data.History[item][0].Ref.Record.Segment))
	commit(2, "short", "second", nil)
	s.mu.Lock()
	_, compactErr := s.compactHistory(ctx)
	s.mu.Unlock()
	if compactErr != nil {
		t.Fatal(compactErr)
	}
	if segmentName(s.data.History[item][0].Ref.Record.Segment) == filepath.Base(oldPath) {
		t.Fatal("expected a prepared history copy in a new segment")
	}
	// Close leaves the prepared copy after the old checkpoint, as a crash here
	// would. Replay must read each original sample exactly once.
	s.Close()
	assertHistory := func() {
		t.Helper()
		rows, err := s.History(ctx, item, 0, 10)
		if err != nil || len(rows) != 2 || rows[0].Value != "second" || rows[1].Value != "first" {
			t.Fatal(rows, err)
		}
	}
	var err error
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	assertHistory()
	if err = s.Prune(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatal("sparse segment was not reclaimed", err)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertHistory()
	batch, err := s.Batch(ctx, "metric", 1)
	if err != nil || string(batch.Payload) != "queued before compaction" {
		t.Fatal("pending outbox payload changed during compaction", batch, err)
	}
}

func TestCompactionReclaimsMixedRetentionTransaction(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(dir, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "mixed-retention", Hosts: []config.Host{{Name: "h", Items: []config.Item{
		{Key: "short", History: "1d", Trends: "0"}, {Key: "long", History: "30d", Trends: "0"},
	}}}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	short, long := snap.Hosts[0].Items[0].ID, snap.Hosts[0].Items[1].ID
	clock := time.Now().Add(-48 * time.Hour).Unix()
	var oldPaths []string
	for i := int64(0); i < 3; i++ {
		mixed := transaction{History: []Sample{
			{ItemID: short, Clock: clock + i, Value: strings.Repeat("x", 2<<20)},
			{ItemID: long, Clock: clock + i, Value: "retained"},
		}}
		if err := appendFixture(s, ctx, mixed); err != nil {
			t.Fatal(err)
		}
		rows := s.data.History[long]
		oldPaths = append(oldPaths, filepath.Join(dir, segmentName(rows[len(rows)-1].Ref.Record.Segment)))
		if err := s.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Prune(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for _, oldPath := range oldPaths {
		if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
			t.Fatal("expired members pinned a mixed segment", oldPath, err)
		}
	}
	rows, err := s.History(ctx, long, 0, 10)
	if err != nil || len(rows) != 3 || rows[0].Clock != clock+2 ||
		rows[1].Clock != clock+1 || rows[2].Clock != clock ||
		rows[0].Value != "retained" || rows[1].Value != "retained" || rows[2].Value != "retained" {
		t.Fatal("retained member failed to survive compaction", rows, err)
	}
}

func TestCheckpointReplaysConcurrentLateSamplesAndPrune(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, snap := seedQueue(t, dir)
	defer s.Close()
	id := snap.Hosts[0].Items[0].ID
	add := func(clock int64) transaction {
		return transaction{History: []Sample{{ItemID: id, Clock: clock, Value: strconv.FormatInt(clock, 10)}}}
	}
	for _, clock := range []int64{10, 20, 30} {
		if err := appendFixture(s, ctx, add(clock)); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	// Keep the boundary deterministic: the tail is durable before the captured
	// checkpoint finishes, regardless of how quickly the filesystem responds.
	err := s.startCheckpoint()
	if err == nil {
		err = s.append(ctx, add(15))
	}
	if err == nil {
		err = s.append(ctx, transaction{Prune: map[int64]int64{id: 15}})
	}
	if err == nil {
		err = s.append(ctx, add(40))
	}
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	restored, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	rows, err := restored.History(ctx, id, 0, -1)
	if err != nil || len(rows) != 4 {
		t.Fatal(rows, err)
	}
	for i, want := range []int64{40, 30, 20, 15} {
		if rows[i].Clock != want || rows[i].Value != strconv.FormatInt(want, 10) {
			t.Fatal(rows)
		}
	}
}

func appendFixture(s *Store, ctx context.Context, tx transaction) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.append(ctx, tx)
}

func commitCoreFixture(s *Store, tx transaction) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitCore(tx)
}
