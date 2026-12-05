package store

import (
	"cmp"
	"container/list"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	legacyLocalVersion   = 25
	legacyReplicaVersion = 26
	legacyChannelVersion = 27
	checkpointVersion    = 28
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
	return readFrame(f, offset, maxRecord+128, false)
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
		seq, err := s.loadCheckpoint(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("checkpoint: %w", err)
		}
		version := s.data.Version
		versionOK := version >= 1 && version <= legacyLocalVersion && s.data.Replica == nil ||
			version == legacyReplicaVersion && s.replica != nil && s.data.Replica != nil ||
			(version == legacyChannelVersion || version == checkpointVersion) && (s.data.Replica == nil || s.replica != nil)
		if !versionOK || s.data.Sequence != seq || s.data.Inbox == nil || s.data.Outbox == nil || s.data.Identity == nil || s.data.Snapshots == nil || s.data.History == nil || s.data.Cursors == nil || s.data.State == nil || s.data.Seen == nil || s.data.Hosts == nil {
			return fmt.Errorf("invalid checkpoint state")
		}
		s.sequence = seq
		s.checkpointSequence = seq
		if s.data.AgentReceipts == nil {
			s.data.AgentReceipts = make(map[string]receiptIDs)
		}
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
			p, e = w.cipher.unseal(p, "wal:"+w.channel, seq)
			if e != nil {
				f.Close()
				return e
			}
			var wire transactionWire
			if e = json.Unmarshal(p, &wire); e != nil {
				f.Close()
				return e
			}
			t, err := wire.transaction()
			if err != nil {
				f.Close()
				return err
			}
			if e = apply(*t, recordRef{Segment: id, Offset: offset, Size: uint32(size), Sequence: seq}); e != nil {
				f.Close()
				return e
			}
			w.sequence = seq
			w.recordsSinceCheckpoint.Add(1)
			w.bytesSinceCheckpoint.Add(size)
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
	var segment *os.File
	defer func() {
		if segment != nil {
			segment.Close()
		}
	}()
	var previous recordRef
	var size int64
	return s.walkLiveRecords(func(ref recordRef, counts liveCounts) error {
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
		if counts.inputs == 0 && counts.outputs == 0 {
			// History indexes are already recovered from the checkpoint. Keep
			// startup checksum and authentication checks without decoding values
			// that no inbox or delivery record needs to recover.
			if e := s.withTransactionPayload(segment, ref, func([]byte) error { return nil }); e != nil {
				return fmt.Errorf("invalid live history WAL payload: %w", e)
			}
			return nil
		}
		var partial struct {
			Inputs  []Input
			Outputs []queuedOutput
		}
		e := s.withTransactionPayload(segment, ref, func(payload []byte) error {
			return json.Unmarshal(payload, &partial)
		})
		if e != nil {
			return fmt.Errorf("invalid live WAL payload: %w", e)
		}
		inputs := 0
		for i, in := range partial.Inputs {
			if stored, ok := s.data.Inbox[in.ID]; ok && stored == (valueRef{ref, i}) {
				if _, ok := s.data.Snapshots[in.Revision]; !ok {
					return fmt.Errorf("inbox configuration revision %d is missing", in.Revision)
				}
				s.inboxRevisions[in.ID] = in.Revision
				inputs++
			}
		}
		if inputs != counts.inputs {
			return fmt.Errorf("missing live inbox payload")
		}
		found := 0
		for i, prepared := range partial.Outputs {
			out, ok := s.data.Outbox[prepared.ID]
			if !ok || out.Ref.Record != ref {
				continue
			}
			if out.Ref.Index != i || out.Category != prepared.Category || prepared.Ref != nil || ref.Channel != "" && ref.Channel != out.Category {
				return fmt.Errorf("invalid live outbox reference")
			}
			found++
		}
		if found != counts.outputs {
			return fmt.Errorf("missing live outbox payload")
		}
		return nil
	})
}

func isConsumeOnlyTransaction(t *transaction) bool {
	return len(t.Consume) == 1 &&
		t.Replica == nil && t.Snapshot == nil && len(t.DropSnapshots) == 0 &&
		len(t.Identity) == 0 && len(t.Inputs) == 0 && len(t.Dedup) == 0 &&
		t.Receipt == nil && len(t.Receipts) == 0 && len(t.DropReceipts) == 0 &&
		len(t.History) == 0 && !t.HistoryCopy && len(t.Outputs) == 0 &&
		len(t.Relocations) == 0 && len(t.Cursors) == 0 && len(t.DropCursors) == 0 &&
		len(t.State) == 0 && len(t.Seen) == 0 && len(t.Hosts) == 0 &&
		len(t.Updates) == 0 && len(t.Prune) == 0 && len(t.Retention) == 0 &&
		!t.Maintenance
}

func (w *journalWriter) appendRecord(t transaction) (recordRef, error) {
	var stackPlain [40]byte
	var p []byte
	var e error
	if isConsumeOnlyTransaction(&t) {
		p = append(stackPlain[:0], `{"Consume":`...)
		p = strconv.AppendInt(p, t.Consume[0], 10)
		p = append(p, '}')
	} else {
		p, e = marshalTransaction(t)
		if e != nil {
			return recordRef{}, e
		}
	}
	limit := maxRecord
	if w.maxRecordBytes > 0 {
		limit = w.maxRecordBytes
	}
	if len(p) > limit {
		return recordRef{}, ErrRecordTooLarge
	}
	seq := w.sequence + 1
	need := frameHeader + w.cipher.sealedSize(len(p))
	var b []byte
	if need <= 2<<20 {
		if cap(w.buf) < need {
			w.buf = make([]byte, need)
		}
		b = w.buf[:frameHeader]
	} else {
		b = make([]byte, frameHeader, need)
	}
	b, e = w.cipher.sealAppend(b, p, "wal:"+w.channel, seq)
	if e != nil {
		return recordRef{}, e
	}
	h := framePrefix(seq, b[frameHeader:])
	copy(b[:frameHeader], h[:])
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
	w.bytesSinceCheckpoint.Add(int64(len(b)))
	w.recordsSinceCheckpoint.Add(1)
	w.sequence = seq
	return ref, nil
}

// Pin while capturing references under mu. A published checkpoint only
// reclaims segments that were already unreferenced at its capture epoch.
func (s *Store) pinReader() uint64 {
	s.readerPinMu.Lock()
	defer s.readerPinMu.Unlock()
	if s.activeReaders == nil {
		s.activeReaders = make(map[uint64]int)
	}
	epoch := s.readerEpoch
	s.activeReaders[epoch]++
	return epoch
}

func (s *Store) unpinReader(epoch uint64) {
	s.readerPinMu.Lock()
	defer s.readerPinMu.Unlock()
	if s.activeReaders[epoch]--; s.activeReaders[epoch] == 0 {
		delete(s.activeReaders, epoch)
		if s.readerCond != nil {
			s.readerCond.Broadcast()
		}
	}
}

func (s *Store) advanceReaderEpoch() uint64 {
	s.readerPinMu.Lock()
	defer s.readerPinMu.Unlock()
	s.readerEpoch++
	return s.readerEpoch
}

func (s *Store) waitReaders(epoch uint64) {
	s.readerPinMu.Lock()
	defer s.readerPinMu.Unlock()
	for {
		pinned := false
		for active := range s.activeReaders {
			if active < epoch {
				pinned = true
				break
			}
		}
		if !pinned {
			return
		}
		if s.readerCond == nil {
			s.readerCond = sync.NewCond(&s.readerPinMu)
		}
		s.readerCond.Wait()
	}
}

// Startup and migration callers own the store exclusively.
func (s *Store) read(ref recordRef) (t transaction, err error) {
	epoch := s.pinReader()
	t, err = s.readPinned(ref)
	s.unpinReader(epoch)
	if err != nil {
		err = s.readFailure(err)
	}
	return t, err
}

// A shared lifetime pin prevents compaction or checkpoint publication from
// unlinking captured references while the queue lock is released for disk I/O.
func (s *Store) readPinned(ref recordRef) (t transaction, err error) {
	err = s.readPinnedInto(ref, &t)
	return t, err
}

func (s *Store) readPinnedInto(ref recordRef, target any) error {
	return s.readPinnedPayload(ref, func(payload []byte) error {
		return json.Unmarshal(payload, target)
	})
}

func (s *Store) readPinnedPayload(ref recordRef, consume func(payload []byte) error) error {
	plain, rb, n, err := s.readPinnedFrame(ref)
	if err != nil {
		return err
	}
	defer rb.release(s.cipher != nil, n)
	return consume(plain)
}

func (s *Store) readPinnedFrame(ref recordRef) ([]byte, recordBuf, int, error) {
	h, err := s.acquireReader(ref)
	if err != nil {
		return nil, recordBuf{}, 0, err
	}
	release := func() {
		s.readerMu.Lock()
		h.refs--
		closeFile := h.evicted && h.refs == 0
		s.readerMu.Unlock()
		if closeFile {
			h.file.Close()
		}
	}
	if ref.Offset < 0 || ref.Size < frameHeader || uint64(ref.Size)-frameHeader > maxRecord+128 {
		release()
		return nil, recordBuf{}, 0, fmt.Errorf("WAL reference mismatch")
	}
	rb := acquireRecordBuffer(int(ref.Size))
	n, readErr := h.file.ReadAt(rb.data, ref.Offset)
	name := h.file.Name()
	plain, err := s.decodeRecordFrame(name, ref, rb.data, n, readErr)
	release()
	if err != nil {
		rb.release(s.cipher != nil, n)
		return nil, recordBuf{}, 0, err
	}
	return plain, rb, n, nil
}

type recordBuf struct {
	data []byte
	p4   *[4 << 10]byte
	p32  *[32 << 10]byte
	p256 *[256 << 10]byte
}

func (rb recordBuf) release(scrub bool, n int) {
	if scrub && n > 0 && n <= len(rb.data) {
		clear(rb.data[:n])
	}
	switch {
	case rb.p4 != nil:
		recordBufPool4K.Put(rb.p4)
	case rb.p32 != nil:
		recordBufPool32K.Put(rb.p32)
	case rb.p256 != nil:
		recordBufPool256K.Put(rb.p256)
	}
}

var (
	recordBufPool4K   = sync.Pool{New: func() any { return new([4 << 10]byte) }}
	recordBufPool32K  = sync.Pool{New: func() any { return new([32 << 10]byte) }}
	recordBufPool256K = sync.Pool{New: func() any { return new([256 << 10]byte) }}
)

func acquireRecordBuffer(size int) recordBuf {
	switch {
	case size <= 4<<10:
		p := recordBufPool4K.Get().(*[4 << 10]byte)
		return recordBuf{data: p[:size], p4: p}
	case size <= 32<<10:
		p := recordBufPool32K.Get().(*[32 << 10]byte)
		return recordBuf{data: p[:size], p32: p}
	case size <= 256<<10:
		p := recordBufPool256K.Get().(*[256 << 10]byte)
		return recordBuf{data: p[:size], p256: p}
	default:
		return recordBuf{data: make([]byte, size)}
	}
}

func (s *Store) decodeRecordFrame(name string, ref recordRef, buf []byte, n int, readErr error) ([]byte, error) {
	if readErr != nil {
		if n < frameHeader {
			if readErr == io.EOF && n > 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, readErr
		}
	}
	header := buf[:frameHeader]
	if string(header[:4]) != "ZPW1" || crc32.Checksum(header[:24], crcTable) != binary.LittleEndian.Uint32(header[24:]) {
		return nil, fmt.Errorf("WAL header checksum mismatch at %s:%d", name, ref.Offset)
	}
	size := binary.LittleEndian.Uint64(header[4:])
	if size > maxRecord+128 || size > uint64(int(^uint(0)>>1)-frameHeader) {
		return nil, fmt.Errorf("WAL record exceeds limit at %s:%d", name, ref.Offset)
	}
	if readErr != nil {
		if readErr == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, readErr
	}
	seq := binary.LittleEndian.Uint64(header[12:])
	if seq != ref.Sequence || size != uint64(ref.Size)-frameHeader {
		return nil, fmt.Errorf("WAL reference mismatch")
	}
	payload := buf[frameHeader:]
	if crc32.Checksum(payload, crcTable) != binary.LittleEndian.Uint32(header[20:]) {
		return nil, fmt.Errorf("WAL payload checksum mismatch at %s:%d", name, ref.Offset)
	}
	return s.cipher.unseal(payload, "wal:"+ref.Channel, seq)
}

type readerKey struct {
	channel string
	segment uint64
}

type readerHandle struct {
	key     readerKey
	file    *os.File
	refs    int
	evicted bool
}

func (s *Store) acquireReader(ref recordRef) (*readerHandle, error) {
	key := readerKey{channel: ref.Channel, segment: ref.Segment}
	s.readerMu.Lock()
	if e := s.readerFiles[key]; e != nil {
		s.readerOrder.MoveToFront(e)
		h := e.Value.(*readerHandle)
		h.refs++
		s.readerMu.Unlock()
		return h, nil
	}
	s.readerMu.Unlock()
	path, err := s.recordPath(ref)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	s.readerMu.Lock()
	if e := s.readerFiles[key]; e != nil {
		s.readerOrder.MoveToFront(e)
		h := e.Value.(*readerHandle)
		h.refs++
		s.readerMu.Unlock()
		f.Close()
		return h, nil
	}
	if s.readerFiles == nil {
		s.readerFiles = make(map[readerKey]*list.Element)
	}
	var obsolete *os.File
	if s.readerOrder.Len() == 16 {
		obsolete = s.evictReader(s.readerOrder.Back().Value.(*readerHandle).key)
	}
	h := &readerHandle{key: key, file: f, refs: 1}
	s.readerFiles[key] = s.readerOrder.PushFront(h)
	s.readerMu.Unlock()
	if obsolete != nil {
		obsolete.Close()
	}
	return h, nil
}

// Called under readerMu.
func (s *Store) evictReader(key readerKey) *os.File {
	if entry := s.readerFiles[key]; entry != nil {
		h := entry.Value.(*readerHandle)
		h.evicted = true
		s.readerOrder.Remove(entry)
		delete(s.readerFiles, key)
		if h.refs == 0 {
			return h.file
		}
	}
	return nil
}

func (s *Store) readTransaction(f *os.File, ref recordRef) (t transaction, err error) {
	err = s.readTransactionInto(f, ref, &t)
	return t, err
}

func (s *Store) readTransactionInto(f *os.File, ref recordRef, target any) error {
	return s.withTransactionPayload(f, ref, func(p []byte) error {
		return json.Unmarshal(p, target)
	})
}

func (s *Store) withTransactionPayload(f *os.File, ref recordRef, consume func([]byte) error) error {
	if ref.Offset < 0 || ref.Size < frameHeader || uint64(ref.Size)-frameHeader > maxRecord+128 {
		return fmt.Errorf("WAL reference mismatch")
	}
	rb := acquireRecordBuffer(int(ref.Size))
	n, readErr := f.ReadAt(rb.data, ref.Offset)
	defer rb.release(s.cipher != nil, n)
	plain, err := s.decodeRecordFrame(f.Name(), ref, rb.data, n, readErr)
	if err != nil {
		return err
	}
	return consume(plain)
}

func (s *Store) readTransactionPayload(f *os.File, ref recordRef) ([]byte, error) {
	p, seq, size, e := readRecord(f, ref.Offset)
	if e != nil {
		return nil, e
	}
	if seq != ref.Sequence || size != int64(ref.Size) {
		return nil, fmt.Errorf("WAL reference mismatch")
	}
	return s.cipher.unseal(p, "wal:"+ref.Channel, seq)
}

func (s *Store) readFailure(err error) error {
	if IsTransientReadError(err) {
		return err
	}
	s.fault = fmt.Errorf("WAL read failed; restart required: %w", err)
	return s.fault
}

func IsTransientReadError(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.EINTR)
}

type liveCounts struct{ inputs, outputs int }

func (s *Store) walkLiveRecords(visit func(recordRef, liveCounts) error) error {
	type segmentKey struct {
		channel string
		id      uint64
	}
	type position struct {
		offset   int64
		sequence uint64
		size     uint32
	}
	groups := make(map[segmentKey]map[position]liveCounts)
	add := func(ref recordRef, inputs, outputs int) {
		key := segmentKey{ref.Channel, ref.Segment}
		group := groups[key]
		if group == nil {
			group = make(map[position]liveCounts)
			groups[key] = group
		}
		pos := position{ref.Offset, ref.Sequence, ref.Size}
		counts := group[pos]
		counts.inputs += inputs
		counts.outputs += outputs
		group[pos] = counts
	}
	for _, v := range s.data.Inbox {
		add(v.Record, 1, 0)
	}
	for _, v := range s.data.Outbox {
		add(v.Ref.Record, 0, 1)
	}
	for _, rows := range s.data.History {
		for _, v := range rows {
			add(v.Ref.Record, 0, 0)
		}
	}
	keys := slices.SortedFunc(maps.Keys(groups), func(a, b segmentKey) int {
		if c := strings.Compare(a.channel, b.channel); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	for _, key := range keys {
		group := groups[key]
		delete(groups, key)
		positions := slices.SortedFunc(maps.Keys(group), func(a, b position) int { return cmp.Compare(a.offset, b.offset) })
		for _, p := range positions {
			ref := recordRef{Channel: key.channel, Segment: key.id, Offset: p.offset, Size: p.size, Sequence: p.sequence}
			if err := visit(ref, group[p]); err != nil {
				return err
			}
		}
	}
	return nil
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
func (s *Store) reclaim(w *journalWriter, live map[uint64]bool, through, epoch uint64) error {
	ids, err := w.segments()
	if err != nil {
		return err
	}
	waited := false
	for _, id := range ids {
		if live[id] || id > through {
			continue
		}
		if !waited {
			s.waitReaders(epoch)
			waited = true
		}
		path := filepath.Join(w.dir, segmentName(id))
		s.readerMu.Lock()
		f := s.evictReader(readerKey{channel: w.channel, segment: id})
		s.readerMu.Unlock()
		if f != nil {
			f.Close()
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return syncDir(w.dir)
}
