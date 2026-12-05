package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// EncryptState rewrites the live state through the existing checkpoint commit
// boundary. Stop the writer first. An interrupted migration can be run again.
func EncryptState(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	var replica *ReplicaOptions
	if raw, err := os.ReadFile(filepath.Join(path, replicaManifestFile)); err == nil {
		var assignment ReplicaAssignment
		if err := json.Unmarshal(raw, &assignment); err != nil {
			return err
		}
		replica = &ReplicaOptions{ReplicaAssignment: assignment, Node: assignment.Primary}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s, err := openState(path, 1, replica, true)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.pendingReplica != nil {
		return fmt.Errorf("resolve pending replication before encrypting state")
	}
	if err := s.sealCheckpoint(); err != nil {
		return err
	}
	liveInputs := make(map[recordRef]map[int]int64)
	for id, ref := range s.data.Inbox {
		if liveInputs[ref.Record] == nil {
			liveInputs[ref.Record] = make(map[int]int64)
		}
		liveInputs[ref.Record][ref.Index] = id
	}
	liveOutputs := make(map[recordRef]map[int]int64)
	for id, out := range s.data.Outbox {
		if liveOutputs[out.Ref.Record] == nil {
			liveOutputs[out.Ref.Record] = make(map[int]int64)
		}
		liveOutputs[out.Ref.Record][out.Ref.Index] = id
	}
	type historySlot struct {
		item int64
		pos  int
	}
	liveHistory := make(map[recordRef]map[int][]historySlot)
	for item, rows := range s.data.History {
		for pos, row := range rows {
			if liveHistory[row.Ref.Record] == nil {
				liveHistory[row.Ref.Record] = make(map[int][]historySlot)
			}
			liveHistory[row.Ref.Record][row.Ref.Index] = append(liveHistory[row.Ref.Record][row.Ref.Index], historySlot{item: item, pos: pos})
		}
	}
	err = s.walkLiveRecords(func(ref recordRef, _ liveCounts) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		record, err := s.read(ref)
		if err != nil {
			return err
		}
		writer := &s.journalWriter
		if ref.Channel != "" {
			writer = s.channels[ref.Channel]
		}
		// Copy only live entries and split when needed so adding EncryptionCopy
		// metadata cannot push a boundary-sized record past maxRecord.
		var batch transaction
		batch.EncryptionCopy = true
		var batchInputs []int64
		var batchOutputs []int64
		var batchHistory [][]historySlot
		flush := func() error {
			if len(batch.Inputs) == 0 && len(batch.History) == 0 && len(batch.Outputs) == 0 {
				return nil
			}
			next, err := writer.appendRecord(batch)
			if err != nil {
				return err
			}
			next.Channel = ref.Channel
			for idx, id := range batchInputs {
				s.data.Inbox[id] = valueRef{Record: next, Index: idx}
			}
			for idx, id := range batchOutputs {
				out := s.data.Outbox[id]
				out.Ref = valueRef{Record: next, Index: idx}
				s.data.Outbox[id] = out
			}
			for idx, slots := range batchHistory {
				for _, slot := range slots {
					row := &s.data.History[slot.item][slot.pos]
					row.OrderSeq, row.OrderIdx = row.order()
					row.Ref = valueRef{Record: next, Index: idx}
				}
			}
			batch = transaction{EncryptionCopy: true}
			batchInputs, batchOutputs, batchHistory = batchInputs[:0], batchOutputs[:0], batchHistory[:0]
			return nil
		}
		batchBytes := 64
		const splitLimit = maxRecord - (1 << 20)
		for idx, in := range record.Inputs {
			id, ok := liveInputs[ref][idx]
			if !ok {
				continue
			}
			est := 256 + 6*(len(in.Host)+len(in.Kind)+len(in.Value.Key)+len(in.Value.Host)+len(in.Value.Source))
			if in.Value.Value != nil {
				est += 6 * len(*in.Value.Value)
			}
			if batchBytes > 64 && batchBytes+est > splitLimit {
				if err := flush(); err != nil {
					return err
				}
				batchBytes = 64
			}
			batch.Inputs = append(batch.Inputs, in)
			batchInputs = append(batchInputs, id)
			batchBytes += est
		}
		for idx, sample := range record.History {
			slots := liveHistory[ref][idx]
			if len(slots) == 0 {
				continue
			}
			est := int(historySampleSize(sample))
			if batchBytes > 64 && batchBytes+est > splitLimit {
				if err := flush(); err != nil {
					return err
				}
				batchBytes = 64
			}
			batch.History = append(batch.History, sample)
			batchHistory = append(batchHistory, slots)
			batchBytes += est
		}
		for idx, out := range record.Outputs {
			id, ok := liveOutputs[ref][idx]
			if !ok {
				continue
			}
			est := 256 + 6*(len(out.Category)+len(out.Stream)+len(out.TriggerHost)+len(out.TriggerID)) + ((len(out.Payload)+2)/3)*4
			if batchBytes > 64 && batchBytes+est > splitLimit {
				if err := flush(); err != nil {
					return err
				}
				batchBytes = 64
			}
			batch.Outputs = append(batch.Outputs, out)
			batchOutputs = append(batchOutputs, id)
			batchBytes += est
		}
		return flush()
	})
	if err != nil {
		return err
	}
	s.data.Sequence = s.sequence
	s.data.Version = checkpointVersion
	s.cipher.allowPlain = false
	if err := s.validateLiveRecords(); err != nil {
		return err
	}
	return s.checkpoint()
}
