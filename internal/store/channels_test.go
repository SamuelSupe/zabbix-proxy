package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChannelPreparationRequiresAtomicCorePublication(t *testing.T) {
	for _, publish := range []bool{false, true} {
		t.Run(fmt.Sprint(publish), func(t *testing.T) {
			ctx := context.Background()
			dir := filepath.Join(t.TempDir(), "state")
			s, snap := seedQueue(t, dir)
			acceptOne(t, s, snap)
			in, err := s.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			outputs := []Output{{Category: "metric", Payload: []byte("number")}, {Category: "logging", Payload: []byte("message")}, {Category: "keyevent", Payload: []byte("problem"), Stream: "fault"}}
			if publish {
				if err = s.Commit(ctx, in, Result{Outputs: outputs, State: map[string]string{"calculation": "committed"}}); err != nil {
					t.Fatal(err)
				}
			} else {
				var queued []queuedOutput
				for i, out := range outputs {
					queued = append(queued, queuedOutput{ID: int64(i + 1), Output: out})
				}
				if _, err = s.prepareOutputs(queued); err != nil {
					t.Fatal(err)
				}
			}
			s.Close()
			s, err = Open(dir, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			status, err := s.Status(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !publish {
				if status["inbox"] != 1 || status["outbox"] != 0 {
					t.Fatal(status)
				}
				if err = s.Commit(ctx, in, Result{Outputs: outputs, State: map[string]string{"calculation": "committed"}}); err != nil {
					t.Fatal(err)
				}
			} else if status["inbox"] != 0 || status["outbox"] != 3 {
				t.Fatal(status)
			}
			for _, out := range outputs {
				batch, err := s.Batch(ctx, out.Category, 10)
				if err != nil || len(batch.IDs) != 1 || string(batch.Payload) != string(out.Payload) {
					t.Fatal(batch, err)
				}
				ref := s.data.Outbox[batch.IDs[0]].Ref
				if ref.Record.Channel != out.Category {
					t.Fatal(ref)
				}
				path, err := s.recordPath(ref.Record)
				if err != nil {
					t.Fatal(err)
				}
				if filepath.Dir(path) != filepath.Join(dir, "outbox", out.Category) {
					t.Fatal(path)
				}
			}
			state, err := s.State(ctx, "calculation")
			if err != nil || state != "committed" {
				t.Fatal(state, err)
			}
			// Checkpoint/reopen must retain only published payloads, not the abandoned preparation.
			if err = s.Checkpoint(ctx); err != nil {
				t.Fatal(err)
			}
			s.Close()
			s, err = Open(dir, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			status, err = s.Status(ctx)
			if err != nil || status["inbox"] != 0 || status["outbox"] != 3 {
				t.Fatal(status, err)
			}
		})
	}
}

func TestOutputChannelDeliveryStateAndReclamationAreIndependent(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Commit(ctx, in, Result{Outputs: []Output{{Category: "metric", Payload: []byte("metric")}, {Category: "logging", Payload: []byte("log")}, {Category: "keyevent", Stream: "fault", Payload: []byte("problem")}, {Category: "keyevent", Stream: "fault", Payload: []byte("recovery")}}}); err != nil {
		t.Fatal(err)
	}
	if err = s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	metric, _ := s.Batch(ctx, "metric", 1)
	logs, _ := s.Batch(ctx, "logging", 1)
	events, _ := s.Batch(ctx, "keyevent", 1)
	metricPath, _ := s.recordPath(s.data.Outbox[metric.IDs[0]].Ref.Record)
	logPath, _ := s.recordPath(s.data.Outbox[logs.IDs[0]].Ref.Record)
	coreSequence := s.sequence
	if err = s.Delivered(ctx, metric.IDs); err != nil {
		t.Fatal(err)
	}
	if err = s.Retry(ctx, logs.IDs, time.Hour, "log unavailable"); err != nil {
		t.Fatal(err)
	}
	if err = s.Fail(ctx, events.IDs, "bad event"); err != nil {
		t.Fatal(err)
	}
	if s.sequence != coreSequence {
		t.Fatal("delivery state was appended to the core WAL")
	}
	if err = s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(metricPath); !os.IsNotExist(err) {
		t.Fatal("delivered metric segment still pinned by logs", err)
	}
	if _, err = os.Stat(logPath); err != nil {
		t.Fatal("pending logging segment reclaimed", err)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	status, err := s.Status(ctx)
	if err != nil || status["outbox_metric"] != 0 || status["outbox_logging"] != 1 || status["failed_keyevent"] != 1 {
		t.Fatal(status, err)
	}
	batch, err := s.Batch(ctx, "keyevent", 10)
	if err != nil || len(batch.IDs) != 0 {
		t.Fatal("recovery passed failed problem", batch, err)
	}
	batch, err = s.Batch(ctx, "logging", 10)
	if err != nil || len(batch.IDs) != 0 {
		t.Fatal("retry deadline was lost", batch, err)
	}
	if err = s.Replay(ctx); err != nil {
		t.Fatal(err)
	}
	batch, err = s.Batch(ctx, "keyevent", 10)
	if err != nil || len(batch.IDs) != 2 || string(batch.Payload) != "problemrecovery" {
		t.Fatal(batch, err)
	}
}

func TestInlineLegacyOutputsMigrateWithoutChangingDeliveryIdentity(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var outputs []queuedOutput
	for i, category := range outputCategories {
		outputs = append(outputs, queuedOutput{ID: int64(i + 1), Output: Output{Category: category, Stream: "original", Payload: []byte(category + "-unchanged")}})
	}
	// Write the original inline transaction format, including retry and failed state.
	if err = commitCoreFixture(s, transaction{Consume: inputIDs{in.ID}, Outputs: outputs}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Hour).Unix()
	if err = commitCoreFixture(s, transaction{Updates: []deliveryUpdate{{ID: 1, Action: "retry", Next: deadline, Error: "offline"}, {ID: 3, Action: "failed", Error: "invalid"}}}); err != nil {
		t.Fatal(err)
	}
	s.data.Version = 12
	if err = s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, category := range outputCategories {
		out := s.data.Outbox[int64(i+1)]
		if out.Ref.Record.Channel != category || out.Stream != "original" {
			t.Fatal(out)
		}
		tx, err := s.read(out.Ref.Record)
		if err != nil || string(tx.Outputs[out.Ref.Index].Payload) != category+"-unchanged" {
			t.Fatal(tx, err)
		}
	}
	if out := s.data.Outbox[1]; out.Attempts != 1 || out.Next != deadline || out.Error != "offline" {
		t.Fatal(out)
	}
	if out := s.data.Outbox[3]; !out.Failed || out.Error != "invalid" {
		t.Fatal(out)
	}
	if err = s.Replay(ctx); err != nil {
		t.Fatal(err)
	}
	batch, err := s.Batch(ctx, "keyevent", 10)
	if err != nil || len(batch.IDs) != 1 || batch.IDs[0] != 3 || string(batch.Payload) != "keyevent-unchanged" {
		t.Fatal(batch, err)
	}
}

func TestChannelWriteFailureLeavesInputUnconsumed(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w := s.channels["logging"]
	if _, err = w.appendRecord(transaction{Outputs: []queuedOutput{{ID: 99, Output: Output{Category: "logging", Payload: []byte("abandoned")}}}}); err != nil {
		t.Fatal(err)
	}
	w.journal.Close()
	result := Result{Outputs: []Output{{Category: "metric", Payload: []byte("metric")}, {Category: "logging", Payload: []byte("log")}}}
	if err = s.Commit(ctx, in, result); err == nil {
		t.Fatal("closed channel accepted a commit")
	}
	if len(s.data.Inbox) != 1 || len(s.data.Outbox) != 0 {
		t.Fatal("partial computation published")
	}
	if _, _, err = s.Accept(ctx, snap, "h", "", nil); err == nil {
		t.Fatal("uncertain writer kept acknowledging")
	}
	s.Close()
	s, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	status, err := s.Status(ctx)
	if err != nil || status["inbox"] != 1 || status["outbox"] != 0 {
		t.Fatal(status, err)
	}
	if err = s.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	for _, category := range []string{"metric", "logging"} {
		batch, err := s.Batch(ctx, category, 10)
		if err != nil || len(batch.IDs) != 1 || string(batch.Payload) == "abandoned" {
			t.Fatal(batch, err)
		}
	}
}

func TestRecoveryRejectsInvalidChannelPayloadReference(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	commitOne(t, s)
	for id, out := range s.data.Outbox {
		out.Ref.Index++
		s.data.Outbox[id] = out
	}
	if err := s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if reopened, err := Open(dir, 100); err == nil {
		reopened.Close()
		t.Fatal("invalid channel reference silently accepted")
	}
}

func TestMissingCoordinatorCheckpointCannotEraseChannelBacklog(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, snap := seedQueue(t, dir)
	acceptOne(t, s, snap)
	commitOne(t, s)
	batch, err := s.Batch(ctx, "metric", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := s.recordPath(s.data.Outbox[batch.IDs[0]].Ref.Record)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	s.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(dir, "checkpoint")); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(dir, 100); err == nil {
		reopened.Close()
		t.Fatal("missing coordinator discarded channel data")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("failed recovery modified backlog", err)
	}
}
