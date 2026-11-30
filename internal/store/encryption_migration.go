package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
		replica = &ReplicaOptions{ReplicaAssignment: assignment, Node: assignment.Standby}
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
	refs := s.liveRecords()
	sort.Slice(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}
		return a.Sequence < b.Sequence
	})
	moved := make(map[recordRef]recordRef, len(refs))
	for _, ref := range refs {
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
		// This record supplies payload only. Recovery skips it unless the
		// encrypted checkpoint has published its new references.
		copy := transaction{EncryptionCopy: true, Inputs: record.Inputs, History: record.History, Outputs: record.Outputs}
		next, err := writer.appendRecord(copy)
		if err != nil {
			return err
		}
		next.Channel = ref.Channel
		moved[ref] = next
	}
	for id, ref := range s.data.Inbox {
		ref.Record = moved[ref.Record]
		s.data.Inbox[id] = ref
	}
	for id, value := range s.data.Outbox {
		value.Ref.Record = moved[value.Ref.Record]
		s.data.Outbox[id] = value
	}
	for _, rows := range s.data.History {
		for i := range rows {
			row := &rows[i]
			row.OrderSeq, row.OrderIdx = row.order()
			row.Ref.Record = moved[row.Ref.Record]
		}
	}
	s.data.Sequence = s.sequence
	s.data.Version = checkpointVersion
	s.cipher.allowPlain = false
	if err := s.validateLiveRecords(); err != nil {
		return err
	}
	return s.checkpoint()
}
