package store

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	legacyLocalVersion   = 25
	legacyReplicaVersion = 26
	checkpointVersion    = 27
	frameHeader          = 28
	maxRecord            = 256 << 20
	segmentLimit         = 20 << 20
	checkpointBytes      = 64 << 20
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

func segmentName(n uint64) string { return fmt.Sprintf("%020d.wal", n) }
func syncDir(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func framePrefix(seq uint64, p []byte) [frameHeader]byte {
	var b [frameHeader]byte
	copy(b[:], "ZPW1")
	binary.LittleEndian.PutUint64(b[4:], uint64(len(p)))
	binary.LittleEndian.PutUint64(b[12:], seq)
	binary.LittleEndian.PutUint32(b[20:], crc32.Checksum(p, crcTable))
	binary.LittleEndian.PutUint32(b[24:], crc32.Checksum(b[:24], crcTable))
	return b
}
func frame(seq uint64, p []byte) []byte {
	h := framePrefix(seq, p)
	b := make([]byte, frameHeader+len(p))
	copy(b, h[:])
	copy(b[frameHeader:], p)
	return b
}

func readRecord(f *os.File, offset int64) ([]byte, uint64, int64, error) {
	return readFrame(f, offset, maxRecord, false)
}

func readCheckpoint(f *os.File) ([]byte, uint64, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if st.Size() < frameHeader {
		return nil, 0, io.ErrUnexpectedEOF
	}
	// A checkpoint is a full index, not a transaction. The actual file size
	// bounds allocation, and the declared length must match before reading.
	p, seq, _, err := readFrame(f, 0, uint64(st.Size()-frameHeader), true)
	return p, seq, err
}

func readFrame(f *os.File, offset int64, limit uint64, exact bool) ([]byte, uint64, int64, error) {
	var h [frameHeader]byte
	n, e := f.ReadAt(h[:], offset)
	if e != nil {
		if e == io.EOF && n > 0 {
			e = io.ErrUnexpectedEOF
		}
		return nil, 0, 0, e
	}
	if string(h[:4]) != "ZPW1" || crc32.Checksum(h[:24], crcTable) != binary.LittleEndian.Uint32(h[24:]) {
		return nil, 0, 0, fmt.Errorf("WAL header checksum mismatch at %s:%d", f.Name(), offset)
	}
	size := binary.LittleEndian.Uint64(h[4:])
	if exact && size != limit {
		return nil, 0, 0, fmt.Errorf("checkpoint length does not match file size")
	}
	if size > limit || size > uint64(int(^uint(0)>>1)-frameHeader) {
		return nil, 0, 0, fmt.Errorf("WAL record exceeds limit at %s:%d", f.Name(), offset)
	}
	p := make([]byte, int(size))
	if _, e = f.ReadAt(p, offset+frameHeader); e != nil {
		if e == io.EOF {
			e = io.ErrUnexpectedEOF
		}
		return nil, 0, 0, e
	}
	if crc32.Checksum(p, crcTable) != binary.LittleEndian.Uint32(h[20:]) {
		return nil, 0, 0, fmt.Errorf("WAL payload checksum mismatch at %s:%d", f.Name(), offset)
	}
	return p, binary.LittleEndian.Uint64(h[12:]), int64(frameHeader) + int64(size), nil
}
func (s *journalWriter) segments() ([]uint64, error) {
	entries, e := os.ReadDir(s.dir)
	if e != nil {
		return nil, e
	}
	var ids []uint64
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".wal") {
			continue
		}
		id, e := strconv.ParseUint(strings.TrimSuffix(name, ".wal"), 10, 64)
		if e != nil || id == 0 || name != segmentName(id) || !entry.Type().IsRegular() {
			return nil, fmt.Errorf("invalid WAL segment %s", name)
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
func (s *Store) recover() error {
	cp := filepath.Join(s.dir, "checkpoint")
	f, e := os.Open(cp)
	if e == nil {
		p, seq, err := readCheckpoint(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("checkpoint: %w", err)
		}
		if err = json.Unmarshal(p, &s.data); err != nil {
			return err
		}
		version := s.data.Version
		versionOK := version >= 1 && version <= legacyLocalVersion && s.data.Replica == nil ||
			version == legacyReplicaVersion && s.replica != nil && s.data.Replica != nil ||
			version == checkpointVersion && (s.data.Replica == nil || s.replica != nil)
		if !versionOK || s.data.Sequence != seq || s.data.Inbox == nil || s.data.Outbox == nil || s.data.Identity == nil || s.data.Snapshots == nil || s.data.History == nil || s.data.Cursors == nil || s.data.State == nil || s.data.Seen == nil || s.data.Hosts == nil {
			return fmt.Errorf("invalid checkpoint state")
		}
		s.sequence = seq
		s.checkpointSequence = seq
		s.rebuildIndexes()
	} else if !os.IsNotExist(e) {
		return e
	} else {
		s.checkpointMissing = true
	}
	return s.journalWriter.replay(func(t transaction, ref recordRef) error { s.apply(t, ref); return nil })
}

func (w *journalWriter) replay(apply func(transaction, recordRef) error) error {
	ids, e := w.segments()
	if e != nil {
		return e
	}
	for i, id := range ids {
		// Checkpointing closes the current segment before publishing the checkpoint;
		// subsequent writes always start in a segment strictly after this sequence.
		if id <= w.checkpointSequence {
			continue
		}
		if id != w.sequence+1 {
			return fmt.Errorf("WAL sequence gap before segment %d", id)
		}
		f, e := os.OpenFile(filepath.Join(w.dir, segmentName(id)), os.O_RDWR, 0600)
		if e != nil {
			return e
		}
		offset := int64(0)
		for {
			p, seq, size, e := readRecord(f, offset)
			if e == io.EOF {
				break
			}
			if e == io.ErrUnexpectedEOF && i == len(ids)-1 {
				if e = f.Truncate(offset); e == nil {
					e = f.Sync()
				}
				if e != nil {
					f.Close()
					return e
				}
				break
			}
			if e != nil {
				f.Close()
				return e
			}
			if seq != w.sequence+1 {
				f.Close()
				return fmt.Errorf("WAL sequence gap at %s:%d", f.Name(), offset)
			}
			var t transaction
			if e = json.Unmarshal(p, &t); e != nil {
				f.Close()
				return e
			}
			if e = apply(t, recordRef{Segment: id, Offset: offset, Size: uint32(size), Sequence: seq}); e != nil {
				f.Close()
				return e
			}
			w.sequence = seq
			offset += size
		}
		f.Close()
		if i == len(ids)-1 {
			f, e = os.OpenFile(filepath.Join(w.dir, segmentName(id)), os.O_RDWR|os.O_APPEND, 0600)
			if e != nil {
				return e
			}
			w.journal = f
			w.segment = id
			w.offset = offset
		}
	}
	return nil
}

func (s *Store) validateLiveRecords() error {
	// Checkpoint references may point into segments older than the checkpoint.
	// Missing/truncated payload files are never silently treated as an empty queue.
	expected := map[recordRef]int{}
	inbox := map[recordRef]int{}
	for _, in := range s.data.Inbox {
		inbox[in.Record]++
	}
	for _, out := range s.data.Outbox {
		expected[out.Ref.Record]++
	}
	refs := s.liveRecords()
	sort.Slice(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}
		if a.Segment != b.Segment {
			return a.Segment < b.Segment
		}
		return a.Offset < b.Offset
	})
	var segment *os.File
	defer func() {
		if segment != nil {
			segment.Close()
		}
	}()
	var previous recordRef
	var size int64
	for _, ref := range refs {
		if segment == nil || previous.Channel != ref.Channel || previous.Segment != ref.Segment {
			if segment != nil {
				segment.Close()
			}
			path, err := s.recordPath(ref)
			if err != nil {
				return err
			}
			segment, err = os.Open(path)
			if err != nil {
				return fmt.Errorf("missing live WAL segment: %w", err)
			}
			info, err := segment.Stat()
			if err != nil {
				return err
			}
			size = info.Size()
			previous = ref
		}
		if ref.Offset < 0 || ref.Size < frameHeader || ref.Offset+int64(ref.Size) > size || ref.Sequence > s.recordSequence(ref) {
			return fmt.Errorf("invalid live WAL reference")
		}
		t, e := readTransaction(segment, ref)
		if e != nil {
			return fmt.Errorf("invalid live WAL payload: %w", e)
		}
		inputs := 0
		for i, in := range t.Inputs {
			if stored, ok := s.data.Inbox[in.ID]; ok && stored == (valueRef{ref, i}) {
				if _, ok := s.data.Snapshots[in.Revision]; !ok {
					return fmt.Errorf("inbox configuration revision %d is missing", in.Revision)
				}
				s.inboxRevisions[in.ID] = in.Revision
				inputs++
			}
		}
		if inputs != inbox[ref] {
			return fmt.Errorf("missing live inbox payload")
		}
		found := 0
		for i, prepared := range t.Outputs {
			out, ok := s.data.Outbox[prepared.ID]
			if !ok || out.Ref.Record != ref {
				continue
			}
			if out.Ref.Index != i || out.Category != prepared.Category || prepared.Ref != nil || ref.Channel != "" && ref.Channel != out.Category {
				return fmt.Errorf("invalid live outbox reference")
			}
			found++
		}
		if found != expected[ref] {
			return fmt.Errorf("missing live outbox payload")
		}
	}
	return nil
}
func (w *journalWriter) appendRecord(t transaction) (recordRef, error) {
	p, e := json.Marshal(t)
	if e != nil {
		return recordRef{}, e
	}
	if len(p) > maxRecord {
		return recordRef{}, fmt.Errorf("transaction exceeds WAL record limit")
	}
	seq := w.sequence + 1
	b := frame(seq, p)
	if w.journal != nil && w.offset > 0 && w.offset+int64(len(b)) > segmentLimit {
		if e = w.journal.Close(); e != nil {
			return recordRef{}, e
		}
		w.journal = nil
	}
	if w.journal == nil {
		w.segment = seq
		w.offset = 0
		w.journal, e = os.OpenFile(filepath.Join(w.dir, segmentName(seq)), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e == nil {
			e = syncDir(w.dir)
		}
		if e != nil {
			return recordRef{}, e
		}
	}
	n, e := w.journal.Write(b)
	if e == nil && n != len(b) {
		e = io.ErrShortWrite
	}
	if e == nil {
		e = w.journal.Sync()
	}
	if e != nil {
		// A failed write/sync has an uncertain outcome. Freeze the writer until recovery;
		// otherwise another append could follow a partial record and hide acknowledged data.
		return recordRef{}, fmt.Errorf("WAL commit failed; restart required: %w", e)
	}
	ref := recordRef{Segment: w.segment, Offset: w.offset, Size: uint32(len(b)), Sequence: seq}
	w.offset += int64(len(b))
	w.bytesSinceCheckpoint += int64(len(b))
	w.sequence = seq
	return ref, nil
}
func (s *Store) read(ref recordRef) (t transaction, err error) {
	defer func() {
		if err != nil {
			err = s.readFailure(err)
		}
	}()
	writer := &s.journalWriter
	if ref.Channel != "" {
		writer = s.channels[ref.Channel]
	}
	if writer != nil && writer.journal != nil && writer.segment == ref.Segment {
		return readTransaction(writer.journal, ref)
	}
	path, e := s.recordPath(ref)
	if e != nil {
		return t, e
	}
	f, e := os.Open(path)
	if e != nil {
		return t, e
	}
	defer f.Close()
	return readTransaction(f, ref)
}

func readTransaction(f *os.File, ref recordRef) (t transaction, err error) {
	p, seq, size, e := readRecord(f, ref.Offset)
	if e != nil {
		return t, e
	}
	if seq != ref.Sequence || size != int64(ref.Size) {
		return t, fmt.Errorf("WAL reference mismatch")
	}
	e = json.Unmarshal(p, &t)
	return t, e
}

func (s *Store) readFailure(err error) error {
	s.fault = fmt.Errorf("WAL read failed; restart required: %w", err)
	return s.fault
}

func (s *Store) liveRecords() []recordRef {
	seen := map[recordRef]bool{}
	for _, v := range s.data.Inbox {
		seen[v.Record] = true
	}
	for _, v := range s.data.Outbox {
		seen[v.Ref.Record] = true
	}
	for _, rows := range s.data.History {
		for _, v := range rows {
			seen[v.Ref.Record] = true
		}
	}
	refs := make([]recordRef, 0, len(seen))
	for r := range seen {
		refs = append(refs, r)
	}
	return refs
}
func (w *journalWriter) seal() error {
	if w.journal == nil {
		return nil
	}
	if e := w.journal.Close(); e != nil {
		return e
	}
	w.journal = nil
	if w.offset == 0 {
		return os.Remove(filepath.Join(w.dir, segmentName(w.segment)))
	}
	return nil
}
func (s *Store) checkpoint() error {
	if err := s.journalWriter.seal(); err != nil {
		return err
	}
	if s.data.ChannelSequences == nil {
		s.data.ChannelSequences = map[string]uint64{}
	}
	for category, channel := range s.channels {
		if err := channel.seal(); err != nil {
			return err
		}
		s.data.ChannelSequences[category] = channel.sequence
	}
	p, e := json.Marshal(s.data)
	if e != nil {
		return e
	}
	name := filepath.Join(s.dir, "checkpoint.tmp")
	f, e := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	// Avoid duplicating the entire serialized index just to prepend its header.
	h := framePrefix(s.sequence, p)
	for _, part := range [][]byte{h[:], p} {
		n, err := f.Write(part)
		if err == nil && n != len(part) {
			err = io.ErrShortWrite
		}
		if err != nil {
			e = err
			break
		}
	}
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = os.Rename(name, filepath.Join(s.dir, "checkpoint")); e != nil {
		return e
	}
	if e = syncDir(s.dir); e != nil {
		return e
	}
	s.checkpointSequence = s.sequence
	s.checkpointMissing = false
	s.bytesSinceCheckpoint = 0
	refs := s.liveRecords()
	if err := s.journalWriter.reclaim(refs, ""); err != nil {
		return err
	}
	for category, channel := range s.channels {
		channel.checkpointSequence = channel.sequence
		channel.bytesSinceCheckpoint = 0
		if err := channel.reclaim(refs, category); err != nil {
			return err
		}
	}
	return nil
}
func (w *journalWriter) reclaim(refs []recordRef, category string) error {
	live := map[uint64]bool{}
	for _, r := range refs {
		if r.Channel == category {
			live[r.Segment] = true
		}
	}
	ids, err := w.segments()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !live[id] && id <= w.checkpointSequence {
			if err := os.Remove(filepath.Join(w.dir, segmentName(id))); err != nil {
				return err
			}
		}
	}
	return syncDir(w.dir)
}

// Checkpoint publishes a durable index before reclaiming any unreferenced segments.
func (s *Store) Checkpoint(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	if e := s.checkpoint(); e != nil {
		s.fault = e
		return e
	}
	return nil
}
