package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"zabbix-proxy/internal/config"
)

// Each output channel owns segments and a sequence. The core checkpoint publishes
// all positions together so an input's history, state and outputs stay atomic.
type journalWriter struct {
	dir                          string
	cipher                       *stateCipher
	channel                      string
	journal                      *os.File
	buf                          []byte
	segment                      uint64
	offset                       int64
	sequence, checkpointSequence uint64
	bytesSinceCheckpoint         atomic.Int64
	recordsSinceCheckpoint       atomic.Uint64
	committed                    uint64
	maxRecordBytes               int
}

var outputCategories = [...]string{"metric", "logging", "keyevent", "object"}

func (s *Store) recoverChannels() error {
	s.channels = map[string]*journalWriter{}
	for _, category := range outputCategories {
		dir := filepath.Join(s.dir, "outbox", category)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return err
		}
		w := &journalWriter{dir: dir, cipher: s.cipher, channel: category, sequence: s.data.ChannelSequences[category], checkpointSequence: s.data.ChannelSequences[category]}
		s.channels[category] = w
		if s.checkpointMissing {
			ids, err := w.segments()
			if err != nil {
				return err
			}
			if len(ids) != 0 {
				return fmt.Errorf("coordinator checkpoint missing with existing %s WAL", category)
			}
		}
		if err := w.replay(func(t transaction, ref recordRef) error {
			// Outputs are prepared records. Only a core transaction may publish them;
			// a crash before that transaction leaves harmless, reclaimable orphans.
			if len(t.Updates) != 0 {
				ref.Channel = category
				s.apply(transaction{Updates: t.Updates}, ref)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("%s WAL: %w", category, err)
		}
		w.committed = w.sequence
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return syncDir(s.dir)
}

func (s *Store) recordPath(ref recordRef) (string, error) {
	if ref.Channel == "" {
		return filepath.Join(s.dir, segmentName(ref.Segment)), nil
	}
	for _, category := range outputCategories {
		if ref.Channel == category {
			return filepath.Join(s.dir, "outbox", category, segmentName(ref.Segment)), nil
		}
	}
	return "", fmt.Errorf("invalid WAL channel %q", ref.Channel)
}
func (s *Store) recordSequence(ref recordRef) uint64 {
	if ref.Channel == "" {
		return s.sequence
	}
	if w := s.channels[ref.Channel]; w != nil {
		return w.sequence
	}
	return 0
}
func (w *journalWriter) checkpointDue() bool {
	return w.recordsSinceCheckpoint.Load() >= 4096 || w.bytesSinceCheckpoint.Load() >= checkpointBytes
}

func (s *Store) maybeCheckpoint() error {
	if s.checkpointDone != nil {
		return nil
	}
	needed := s.checkpointDue()
	for _, w := range s.channels {
		needed = needed || w.checkpointDue()
	}
	if needed {
		if s.online {
			return s.startCheckpoint()
		}
		if err := s.checkpoint(); err != nil {
			s.fault = err
			return err
		}
	}
	return nil
}

// The write gate keeps sequence reservations and fsync single-writer while
// readers continue to use the last committed indexes during disk I/O.
func (s *Store) outsideWriteLock(write func() error) error {
	if !s.online {
		return write()
	}
	var done chan struct{}
	if s.replicaSending == nil {
		done = make(chan struct{})
		s.replicaSending = done
	}
	s.mu.Unlock()
	err := write()
	s.mu.Lock()
	if done != nil {
		s.replicaSending = nil
		close(done)
	}
	return err
}

func (s *Store) commitCore(t transaction) error {
	return s.commitCorePtr(&t)
}

func (s *Store) commitCorePtr(t *transaction) error {
	var ref recordRef
	err := s.outsideWriteLock(func() error {
		if err := t.prepareSnapshot(); err != nil {
			return err
		}
		var err error
		ref, err = s.journalWriter.appendRecord(*t)
		if err == nil && len(t.History) != 0 {
			t.historySizes = make([]uint32, len(t.History))
			for i, sample := range t.History {
				t.historySizes[i] = historySampleSize(sample)
			}
		}
		return err
	})
	if err != nil {
		if !errors.Is(err, ErrRecordTooLarge) {
			s.fault = err
		}
		return err
	}
	s.apply(*t, ref)
	return nil
}
func (s *Store) append(ctx context.Context, t transaction) error {
	if err := s.ready(ctx); err != nil {
		return err
	}
	if err := s.maybeCheckpoint(); err != nil {
		return err
	}
	if t.Snapshot != nil {
		if t.Snapshot.Sensitive && s.cipher == nil {
			return fmt.Errorf("external macro secrets require state encryption via %s", StateKeyEnvironment)
		}
		if t.snapshotRaw == nil {
			old, _ := s.activeView()
			if err := s.outsideWriteLock(func() error {
				// The write gate keeps identity stable while preparing this graph.
				t.Snapshot.Hosts = slices.Clone(t.Snapshot.Hosts)
				config.PrepareHostObjects(t.Snapshot)
				for hi := range t.Snapshot.Hosts {
					h := &t.Snapshot.Hosts[hi]
					for ii := range h.Items {
						it := &h.Items[ii]
						if it.HostObjectItem && it.ID == 0 {
							it.ID = s.itemID(&t, config.HostIdentity(*h), itemIdentityKey(*it))
						}
					}
				}
				preprocessingEpochs(t.Snapshot, old)
				return t.prepareSnapshot()
			}); err != nil {
				return err
			}
			if err := s.ready(ctx); err != nil {
				return err
			}
		}
	}
	if s.replica != nil {
		return s.replicate(ctx, t)
	}
	return s.appendLocal(t)
}

func (s *Store) appendLocal(t transaction) error {
	if len(t.Outputs) > 0 {
		// Validate categories before acquiring the write gate so caller errors
		// never transition the store into a permanent fault state.
		for _, out := range t.Outputs {
			if s.channels[out.Category] == nil {
				return fmt.Errorf("invalid output category %q", out.Category)
			}
		}
		var prepared []queuedOutput
		var validationErr error
		err := s.outsideWriteLock(func() error {
			// Replica encoding already validated the full logical transaction.
			if t.Replica == nil {
				if err := checkTransactionSizeBound(t); err != nil {
					if !errors.Is(err, ErrRecordTooLarge) {
						validationErr = err
					}
					return err
				}
			}
			var err error
			prepared, err = s.prepareOutputs(t.Outputs)
			return err
		})
		if err != nil {
			if validationErr == nil && !errors.Is(err, ErrRecordTooLarge) {
				s.fault = err
			}
			return err
		}
		t.Outputs = prepared
	}
	if err := s.commitCorePtr(&t); err != nil {
		return err
	}
	for _, prepared := range t.Outputs {
		w := s.channels[prepared.Category]
		w.committed = prepared.Ref.Record.Sequence
	}
	return nil
}

// checkTransactionSizeBound avoids a redundant full JSON marshal on normal
// commits while still enforcing exact maxRecord limits before preparing outputs.
func checkTransactionSizeBound(t transaction) error {
	var rawEst, coreEst int
	for _, out := range t.Outputs {
		base := 256 + 6*(len(out.Category)+len(out.Stream)+len(out.TriggerHost)+len(out.TriggerID))
		rawEst += base + ((len(out.Payload)+2)/3)*4
		coreEst += base + 240
	}
	for _, sample := range t.History {
		n := int(historySampleSize(sample))
		rawEst += n
		coreEst += n
	}
	for _, in := range t.Inputs {
		n := 512 + 6*(len(in.Host)+len(in.Kind)+len(in.Value.Key)+len(in.Value.Host)+len(in.Value.Source))
		if in.Value.Value != nil {
			n += 6 * len(*in.Value.Value)
		}
		if in.Close != nil {
			n += 64 + 6*(len(in.Close.TriggerID)+len(in.Close.Fault))
		}
		rawEst += n
		coreEst += n
	}
	for k, v := range t.State {
		n := 32 + 6*len(k)
		if v != nil {
			n += 6 * len(*v)
		}
		rawEst += n
		coreEst += n
	}
	for k := range t.Identity {
		n := 48 + 6*len(k)
		rawEst += n
		coreEst += n
	}
	for h, fields := range t.Hosts {
		n := 32 + 6*len(h)
		for fk := range fields {
			n += 32 + 6*len(fk)
		}
		rawEst += n
		coreEst += n
	}
	for _, u := range t.Updates {
		n := 96 + 6*(len(u.Action)+len(u.Error))
		rawEst += n
		coreEst += n
	}
	for _, d := range t.Dedup {
		n := 16 + 6*len(d)
		rawEst += n
		coreEst += n
	}
	addReceiptEst := func(r agentReceipt) {
		n := 64 + 6*len(r.Session) + 24*len(r.IDs)
		rawEst += n
		coreEst += n
	}
	if t.Receipt != nil {
		addReceiptEst(*t.Receipt)
	}
	for _, r := range t.Receipts {
		addReceiptEst(r)
	}
	for _, s := range t.DropReceipts {
		n := 16 + 6*len(s)
		rawEst += n
		coreEst += n
	}
	for _, ret := range t.Retention {
		n := 64
		if ret != nil {
			n += 6 * (len(ret.History) + len(ret.Trends))
		}
		rawEst += n
		coreEst += n
	}
	if t.snapshotRaw != nil {
		rawEst += len(t.snapshotRaw) + 64
		coreEst += len(t.snapshotRaw) + 64
	}
	extra := 1024 + 64*(len(t.Cursors)+len(t.Seen)+len(t.Prune)+len(t.Consume)+len(t.DropSnapshots)+len(t.DropCursors)+len(t.Relocations)*2)
	rawEst += extra
	coreEst += extra
	if t.Snapshot != nil && t.snapshotRaw == nil || rawEst > maxRecord/2 || coreEst > maxRecord/2 {
		p, err := marshalTransaction(t)
		if err != nil {
			return err
		}
		if len(p) > maxRecord {
			return ErrRecordTooLarge
		}
		if len(t.Outputs) > 0 {
			var encodedPayload int
			for _, out := range t.Outputs {
				encodedPayload += ((len(out.Payload) + 2) / 3) * 4
			}
			if len(p)-encodedPayload+len(t.Outputs)*240 > maxRecord {
				return ErrRecordTooLarge
			}
		}
	}
	return nil
}
func (s *Store) prepareOutputs(outputs []queuedOutput) ([]queuedOutput, error) {
	var groups [len(outputCategories)][]queuedOutput
	active := 0
	for _, out := range outputs {
		idx := categoryIndex(out.Category)
		if idx < 0 || s.channels[out.Category] == nil {
			return nil, fmt.Errorf("invalid output category %q", out.Category)
		}
		if len(groups[idx]) == 0 {
			active++
		}
		groups[idx] = append(groups[idx], out)
	}
	var refs [len(outputCategories)]recordRef
	var errs [len(outputCategories)]error
	if active == 1 {
		for idx, category := range outputCategories {
			if len(groups[idx]) == 0 {
				continue
			}
			ref, err := s.channels[category].appendRecord(transaction{Outputs: groups[idx]})
			if err != nil {
				return nil, err
			}
			ref.Channel = category
			refs[idx] = ref
		}
	} else {
		var wg sync.WaitGroup
		for idx, category := range outputCategories {
			if len(groups[idx]) == 0 {
				continue
			}
			wg.Add(1)
			go func(idx int, category string) {
				defer wg.Done()
				ref, err := s.channels[category].appendRecord(transaction{Outputs: groups[idx]})
				if err != nil {
					errs[idx] = err
					return
				}
				ref.Channel = category
				refs[idx] = ref
			}(idx, category)
		}
		wg.Wait()
		var tooLarge error
		for _, err := range errs {
			if err == nil {
				continue
			}
			if !errors.Is(err, ErrRecordTooLarge) {
				return nil, err
			}
			tooLarge = err
		}
		if tooLarge != nil {
			return nil, tooLarge
		}
	}
	var positions [len(outputCategories)]int
	prepared := make([]queuedOutput, len(outputs))
	for i, out := range outputs {
		idx := categoryIndex(out.Category)
		ref := valueRef{Record: refs[idx], Index: positions[idx]}
		positions[idx]++
		out.Ref = &ref
		out.PayloadBytes = len(out.Payload)
		out.Payload = nil
		prepared[i] = out
	}
	return prepared, nil
}

func categoryIndex(category string) int {
	for i, name := range outputCategories {
		if name == category {
			return i
		}
	}
	return -1
}
func (s *Store) appendDelivery(ctx context.Context, updates []deliveryUpdate) error {
	if err := s.ready(ctx); err != nil {
		return err
	}
	if err := s.maybeCheckpoint(); err != nil {
		return err
	}
	groups := map[string][]deliveryUpdate{}
	for _, u := range updates {
		out, ok := s.data.Outbox[u.ID]
		if !ok {
			return fmt.Errorf("outbox record %d no longer exists", u.ID)
		}
		if s.channels[out.Category] == nil {
			return fmt.Errorf("invalid output category %q", out.Category)
		}
		groups[out.Category] = append(groups[out.Category], u)
	}
	if s.replica != nil {
		// Keep delivery markers in the replicated core transaction. The four
		// payload WALs retain their independent batching and retry indexes.
		return s.replicate(ctx, transaction{Updates: updates})
	}
	for _, category := range outputCategories {
		if len(groups[category]) == 0 {
			continue
		}
		t := transaction{Updates: groups[category]}
		var ref recordRef
		w := s.channels[category]
		err := s.outsideWriteLock(func() error {
			var err error
			ref, err = w.appendRecord(t)
			return err
		})
		if err != nil {
			if !errors.Is(err, ErrRecordTooLarge) {
				s.fault = err
			}
			return err
		}
		w.committed = ref.Sequence
		ref.Channel = category
		s.apply(t, ref)
	}
	return nil
}
func (s *Store) migrateOutputs() error {
	var ids []int64
	for id, out := range s.data.Outbox {
		if out.Ref.Record.Channel == "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for len(ids) > 0 {
		if err := s.maybeCheckpoint(); err != nil {
			return err
		}
		var outputs []queuedOutput
		bytes := 0
		for len(ids) > 0 && len(outputs) < 500 {
			id := ids[0]
			v := s.data.Outbox[id]
			t, err := s.read(v.Ref.Record)
			if err != nil {
				return err
			}
			if v.Ref.Index < 0 || v.Ref.Index >= len(t.Outputs) || t.Outputs[v.Ref.Index].ID != id {
				return fmt.Errorf("invalid legacy output reference")
			}
			out := t.Outputs[v.Ref.Index]
			if len(outputs) > 0 && bytes+len(out.Payload) > maxBatchBytes {
				break
			}
			outputs = append(outputs, out)
			bytes += len(out.Payload)
			ids = ids[1:]
		}
		prepared, err := s.prepareOutputs(outputs)
		if err != nil {
			return err
		}
		moves := map[int64]valueRef{}
		for _, out := range prepared {
			moves[out.ID] = *out.Ref
		}
		if err := s.commitCore(transaction{Relocations: moves}); err != nil {
			return err
		}
		for _, out := range prepared {
			if w := s.channels[out.Category]; w != nil && out.Ref.Record.Sequence > w.committed {
				w.committed = out.Ref.Record.Sequence
			}
		}
	}
	return s.checkpoint()
}
