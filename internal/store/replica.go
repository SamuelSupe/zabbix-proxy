package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var ErrReplicaUnavailable = errors.New("synchronous WAL replica unavailable")

const (
	replicaManifestFile = "replica.json"
	replicaPendingFile  = "replica.pending"
	MaxReplicaRecord    = maxRecord + 4096
)

// ReplicaAssignment is immutable within an epoch. Advancing it is an offline,
// fenced operation; the store never elects a primary.
type ReplicaAssignment struct {
	Domain  string `json:"domain"`
	Epoch   uint64 `json:"epoch"`
	Primary string `json:"primary"`
	Standby string `json:"standby"`
}

type ReplicaOptions struct {
	ReplicaAssignment
	Node string
	Send func(context.Context, []byte) error
}

type replicaHead struct {
	Sequence uint64
	Digest   string
}

type replicaPosition struct {
	Assignment ReplicaAssignment
	Sequence   uint64
	Previous   string
}

type replicaRecord struct {
	replicaPosition
	Tx     *transaction
	body   []byte
	digest string
}

func OpenReplicated(path string, max int, options ReplicaOptions) (*Store, error) {
	if options.Domain == "" || options.Epoch == 0 || options.Primary == "" || options.Standby == "" ||
		options.Primary == options.Standby || options.Node != options.Primary && options.Node != options.Standby ||
		(options.Node == options.Primary) != (options.Send != nil) {
		return nil, fmt.Errorf("invalid WAL replica assignment")
	}
	return open(path, max, &options)
}

func (s *Store) checkReplicaManifest() error {
	raw, err := os.ReadFile(filepath.Join(s.dir, replicaManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.replica == nil {
		return fmt.Errorf("replicated WAL requires run-cluster")
	}
	var previous ReplicaAssignment
	if err := json.Unmarshal(raw, &previous); err != nil {
		return err
	}
	next := s.replica.ReplicaAssignment
	if previous.Domain != next.Domain || next.Epoch < previous.Epoch || next.Epoch == previous.Epoch && previous != next {
		return fmt.Errorf("replica assignment conflicts with durable domain or epoch")
	}
	return nil
}

func (s *Store) openReplica(initialSeed string) error {
	pendingPath := filepath.Join(s.dir, replicaPendingFile)
	if f, err := os.Open(pendingPath); err == nil {
		body, err := io.ReadAll(io.LimitReader(f, MaxReplicaRecord+1))
		f.Close()
		if err != nil {
			return err
		}
		r, err := s.decodeReplicaRecord(body)
		if err != nil {
			return err
		}
		head := s.data.Replica
		switch {
		case head != nil && head.Sequence == r.Sequence && head.Digest == r.digest:
			if err := s.clearReplicaPending(); err != nil {
				return err
			}
		case s.replica.Node == s.replica.Primary && r.Assignment == s.replica.ReplicaAssignment &&
			head != nil && r.Sequence == head.Sequence+1 && r.Previous == head.Digest:
			r.Tx = nil
			s.pendingReplica = r
		default:
			return fmt.Errorf("unresolved replica intent belongs to another epoch or WAL history; seed from the fenced standby")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	raw, err := json.Marshal(s.replica.ReplicaAssignment)
	if err != nil {
		return err
	}
	if err := writeReplicaFile(s.dir, replicaManifestFile, raw); err != nil {
		return err
	}
	if s.data.Replica != nil {
		return nil
	}
	digest := initialSeed
	if digest == "" {
		var err error
		digest, err = s.seedDigest()
		if err != nil {
			return err
		}
	}
	s.data.Replica = &replicaHead{Digest: digest}
	return s.checkpoint()
}

// Both replicas must start from the same cold copy. A zero transaction index
// alone cannot distinguish an empty disk from a populated standalone WAL.
func (s *Store) seedDigest() (string, error) {
	h := sha256.New()
	// Independently initialized encrypted empty checkpoints have different
	// nonces, and both represent the same empty replication seed.
	if s.cipher != nil && s.sequence == 0 && s.data.Revision == 0 {
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	err := filepath.WalkDir(s.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(s.dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name != "." && name != "outbox" && filepath.Dir(name) != "outbox" {
				return filepath.SkipDir
			}
			return nil
		}
		if name != "checkpoint" && !strings.HasSuffix(name, ".wal") {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("invalid replica seed file %s", name)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %d\n", name, info.Size())
		_, err = io.Copy(h, f)
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func writeReplicaFile(dir, name string, body []byte) error {
	tmp := filepath.Join(dir, name+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := f.Write(body)
	if err == nil && n != len(body) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

func (s *Store) clearReplicaPending() error {
	// The local WAL already has the durable head. If the unlink is lost on
	// crash, openReplica recognizes the matching record and removes it again.
	return os.Remove(filepath.Join(s.dir, replicaPendingFile))
}

func (s *Store) decodeReplicaRecord(body []byte) (*replicaRecord, error) {
	if len(body) > MaxReplicaRecord {
		return nil, fmt.Errorf("replica transaction exceeds limit")
	}
	plain, err := s.cipher.unseal(body, "replica", 0)
	if err != nil {
		return nil, err
	}
	// Only envelopes near the record limit need an explicit payload length
	// check. The normal decode retains raw bytes for the snapshot field alone.
	if len(plain) > maxRecord-1024 {
		var bounded struct{ Tx json.RawMessage }
		if err := json.Unmarshal(plain, &bounded); err != nil {
			return nil, err
		}
		if len(bounded.Tx) > maxRecord-1024 {
			return nil, ErrRecordTooLarge
		}
	}
	var wire struct {
		replicaPosition
		Tx *transactionWire
	}
	if err := json.Unmarshal(plain, &wire); err != nil {
		return nil, err
	}
	if wire.Sequence == 0 || wire.Tx == nil {
		return nil, fmt.Errorf("invalid logical replica transaction")
	}
	t, err := wire.Tx.transaction()
	if err != nil {
		return nil, err
	}
	r := replicaRecord{replicaPosition: wire.replicaPosition, Tx: t}
	if t.Replica != nil || t.HistoryCopy || t.EncryptionCopy || len(t.Relocations) != 0 {
		return nil, fmt.Errorf("invalid logical replica transaction")
	}
	for _, out := range r.Tx.Outputs {
		if out.Ref != nil {
			return nil, fmt.Errorf("replica transaction contains a local WAL reference")
		}
	}
	sum := sha256.Sum256(body)
	r.body, r.digest = body, hex.EncodeToString(sum[:])
	return &r, nil
}

func (s *Store) replicate(ctx context.Context, t transaction) error {
	if s.replica.Node != s.replica.Primary {
		return fmt.Errorf("standby cannot originate WAL transactions")
	}
	for _, out := range t.Outputs {
		if s.channels[out.Category] == nil {
			return fmt.Errorf("invalid output category %q", out.Category)
		}
	}
	head := s.data.Replica
	position := replicaPosition{s.replica.ReplicaAssignment, head.Sequence + 1, head.Digest}
	release := s.reserveReplication()
	defer release()
	s.mu.Unlock()
	r, err := s.encodeReplicaRecord(position, t)
	if err != nil {
		s.mu.Lock()
		return err
	}
	err = writeReplicaFile(s.dir, replicaPendingFile, r.body)
	s.mu.Lock()
	if err != nil {
		s.fault = err
		return err
	}
	s.pendingReplica = r
	return s.finishReplication(ctx, &t)
}

func (s *Store) encodeReplicaRecord(position replicaPosition, t transaction) (*replicaRecord, error) {
	// Check the frame budget before writing the durable intent. A transaction
	// that cannot fit on disk must not pin the replica forever.
	payload, err := marshalTransaction(t)
	if err != nil {
		return nil, err
	}
	if len(payload) > maxRecord-1024 {
		return nil, ErrRecordTooLarge
	}
	// Replacing small inline payloads with WAL references can enlarge the core
	// transaction; reject batches whose post-preparation core record would fail.
	if len(t.Outputs) > 0 {
		var encodedPayloadBytes int
		for _, out := range t.Outputs {
			encodedPayloadBytes += ((len(out.Payload) + 2) / 3) * 4
		}
		if coreEstimate := len(payload) - encodedPayloadBytes + len(t.Outputs)*240; coreEstimate > maxRecord-1024 {
			return nil, ErrRecordTooLarge
		}
	}
	body, err := json.Marshal(struct {
		replicaPosition
		Tx json.RawMessage
	}{position, payload})
	if err != nil {
		return nil, err
	}
	body, err = s.cipher.seal(body, "replica", 0)
	if err != nil {
		return nil, err
	}
	if len(body) > MaxReplicaRecord {
		return nil, fmt.Errorf("replica transaction exceeds limit")
	}
	sum := sha256.Sum256(body)
	return &replicaRecord{replicaPosition: position, body: body, digest: hex.EncodeToString(sum[:])}, nil
}

// ResumeReplication resends exactly the last uncertain transaction. It must
// finish before the primary can accept new work or expose its domain runtime.
func (s *Store) ResumeReplication(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.replicaSending != nil {
		done := s.replicaSending
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if s.fault != nil {
		return s.fault
	}
	if s.closed || s.closing {
		return os.ErrClosed
	}
	if s.pendingReplica == nil {
		return nil
	}
	release := s.reserveReplication()
	defer release()
	return s.finishReplication(ctx, nil)
}

func (s *Store) reserveReplication() func() {
	// Writers wait on this intent before reserving another position. Read-only
	// callers can inspect the previous committed state while the peer replies.
	done := make(chan struct{})
	s.replicaSending = done
	return func() {
		s.replicaSending = nil
		close(done)
	}
}

func (s *Store) finishReplication(ctx context.Context, t *transaction) error {
	r := s.pendingReplica
	s.mu.Unlock()
	err := s.replica.Send(ctx, r.body)
	s.mu.Lock()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrReplicaUnavailable, err)
	}
	if t == nil {
		// After an uncertain reply the caller can reuse its inputs. Commit
		// from the durable bytes so both replicas apply the same transaction.
		s.mu.Unlock()
		pending, err := s.decodeReplicaRecord(r.body)
		s.mu.Lock()
		if err != nil {
			s.fault = err
			return err
		}
		t = pending.Tx
	}
	t.Replica = &replicaHead{Sequence: r.Sequence, Digest: r.digest}
	if err := s.appendLocal(*t); err != nil {
		s.fault = err
		return err
	}
	if err := s.outsideWriteLock(s.clearReplicaPending); err != nil {
		s.fault = err
		return err
	}
	s.pendingReplica = nil
	return nil
}

// ApplyReplica only accepts the configured primary and exact next record.
// Local checkpoint/segment offsets may differ, so output refs are rebuilt here.
func (s *Store) ApplyReplica(ctx context.Context, from string, body []byte) error {
	r, err := s.decodeReplicaRecord(body)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	if s.replica == nil || s.replica.Node != s.replica.Standby || from != s.replica.Primary ||
		r.Assignment != s.replica.ReplicaAssignment {
		return fmt.Errorf("replica source or epoch does not match standby assignment")
	}
	head := s.data.Replica
	if head.Sequence == r.Sequence && head.Digest == r.digest {
		return nil
	}
	if r.Sequence != head.Sequence+1 || r.Previous != head.Digest {
		return fmt.Errorf("replica WAL position diverged; a cold seed is required")
	}
	if err := s.maybeCheckpoint(); err != nil {
		return err
	}
	r.Tx.Replica = &replicaHead{Sequence: r.Sequence, Digest: r.digest}
	if err := s.appendLocal(*r.Tx); err != nil {
		s.fault = err
		return err
	}
	if r.Tx.Maintenance {
		s.replicaCompactWanted = true
		s.replicaCheckpointWanted = s.replicaCheckpointWanted || len(r.Tx.DropSnapshots) != 0
		if s.replicaMaintenance == nil {
			s.replicaMaintenance = make(chan struct{})
			go s.runReplicaMaintenance()
		}
	}
	return nil
}

func (s *Store) runReplicaMaintenance() {
	ctx := context.Background()
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { close(s.replicaMaintenance); s.replicaMaintenance = nil }()
	if err := s.ready(ctx); err != nil {
		return
	}
	for s.replicaCompactWanted || s.replicaCheckpointWanted {
		moved := false
		if s.replicaCompactWanted {
			s.replicaCompactWanted = false
			var err error
			moved, err = s.compactHistory(ctx)
			if err != nil {
				if s.fault == nil && !errors.Is(err, ErrRecordTooLarge) && !errors.Is(err, os.ErrClosed) {
					s.readFailure(err)
				}
				return
			}
		}
		if moved || s.replicaCheckpointWanted {
			s.replicaCheckpointWanted = false
			if err := s.checkpointLocked(ctx); err != nil {
				return
			}
		}
	}
	_ = s.maybeCheckpoint()
}
