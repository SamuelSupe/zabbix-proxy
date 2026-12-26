package store

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

const chunkedCheckpointMagic = "ZPC1"

const checkpointChunkBytes = 1 << 20

// A nil Maps field identifies ZPC1 roots written before the shared maps
// were split into frames. Those roots still carry the maps in Data.
type checkpointRoot struct {
	Data        diskState
	HistoryRows int64
	StateKeys   int
	Maps        *checkpointMapCounts `json:",omitempty"`
}

type checkpointMapCounts struct {
	Outbox, Inbox, Snapshots, Identity, AgentReceipts int
}

type checkpointChunk struct {
	Item          int64                     `json:",omitempty"`
	History       []historyRef              `json:",omitempty"`
	Histories     map[int64][]historyRef    `json:",omitempty"`
	State         map[string]string         `json:",omitempty"`
	Outbox        map[int64]delivery        `json:",omitempty"`
	Inbox         map[int64]valueRef        `json:",omitempty"`
	Snapshots     map[int64]json.RawMessage `json:",omitempty"`
	Identity      map[string]int64          `json:",omitempty"`
	AgentReceipts map[string]receiptIDs     `json:",omitempty"`
}

func stateCheckpointSize(key, value string) int { return 8 + 6*(len(key)+len(value)) }
func outboxCheckpointSize(_ int64, v delivery) int {
	return 384 + 6*(len(v.Category)+len(v.Stream)+len(v.Error)+len(v.Ref.Record.Channel))
}
func inboxCheckpointSize(_ int64, v valueRef) int           { return 224 + 6*len(v.Record.Channel) }
func snapshotCheckpointSize(_ int64, v json.RawMessage) int { return 32 + len(v) }
func identityCheckpointSize(k string, _ int64) int          { return 32 + 6*len(k) }
func receiptCheckpointSize(k string, v receiptIDs) int      { return 8 + 6*len(k) + 45*len(v) }

func checkpointMapLarge[K comparable, V any](values map[K]V, size func(K, V) int) bool {
	if len(values) > 4096 {
		return true
	}
	bytes := 0
	for k, v := range values {
		bytes += size(k, v)
		if bytes >= checkpointChunkBytes {
			return true
		}
	}
	return false
}

func writeCheckpointMap[K cmp.Ordered, V any](values map[K]V, size func(K, V) int, write func(map[K]V) error) error {
	if len(values) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(values))
	chunk := make(map[K]V, min(512, len(values)))
	bytes := 0
	for _, k := range keys {
		v := values[k]
		entry := size(k, v)
		if len(chunk) != 0 && (len(chunk) >= 512 || bytes+entry > checkpointChunkBytes) {
			if err := write(chunk); err != nil {
				return err
			}
			clear(chunk)
			bytes = 0
		}
		chunk[k] = v
		bytes += entry
	}
	return write(chunk)
}

func mergeCheckpointMap[K comparable, V any](target, chunk map[K]V, limit int) error {
	if target == nil || len(chunk) > limit-len(target) {
		return fmt.Errorf("unexpected checkpoint map entries")
	}
	for k, v := range chunk {
		if _, exists := target[k]; exists {
			return fmt.Errorf("duplicate checkpoint map key")
		}
		target[k] = v
	}
	return nil
}

// The captured history slices can be read while in-order samples append beyond
// their lengths. Before overwriting existing entries, writers detach that item.
func (s *Store) detachHistory(id int64) {
	rows, frozen := s.data.History[id], s.checkpointHistory[id]
	// Pruning may have advanced the live slice into the frozen backing array.
	offset := cap(frozen) - cap(rows)
	if len(rows) > 0 && offset >= 0 && offset < len(frozen) && &rows[0] == &frozen[offset] {
		s.data.History[id] = slices.Clone(rows)
		delete(s.historyPrefix, id)
	}
}
func (s *Store) sealCheckpoint() error {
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
	return nil
}
func freezeState(d diskState) diskState {
	d.ChannelSequences = maps.Clone(d.ChannelSequences)
	d.Snapshots = maps.Clone(d.Snapshots)
	d.RetiredRetention = maps.Clone(d.RetiredRetention)
	d.Identity = maps.Clone(d.Identity)
	d.Inbox = maps.Clone(d.Inbox)
	d.Outbox = maps.Clone(d.Outbox)
	d.History = maps.Clone(d.History)
	d.Dedup = maps.Clone(d.Dedup)
	d.AgentReceipts = maps.Clone(d.AgentReceipts)
	for k, ids := range d.AgentReceipts {
		d.AgentReceipts[k] = slices.Clone(ids)
	}
	d.Cursors = maps.Clone(d.Cursors)
	d.State = maps.Clone(d.State)
	d.Seen = maps.Clone(d.Seen)
	d.Hosts = maps.Clone(d.Hosts)
	for k, h := range d.Hosts {
		d.Hosts[k] = maps.Clone(h)
	}
	return d
}

// WALs are sealed before capture. Only segments covered by this durable index
// may be reclaimed; newer transactions replay from the following segments.
func (s *Store) publishCheckpoint(data diskState, epoch uint64) error {
	dir := s.dir
	name := filepath.Join(dir, "checkpoint.tmp")
	f, e := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	e = s.writeCheckpoint(f, data)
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
	if e = os.Rename(name, filepath.Join(dir, "checkpoint")); e != nil {
		return e
	}
	if e = syncDir(dir); e != nil {
		return e
	}

	live := map[string]map[uint64]bool{}
	mark := func(r recordRef) {
		if live[r.Channel] == nil {
			live[r.Channel] = map[uint64]bool{}
		}
		live[r.Channel][r.Segment] = true
	}
	for _, v := range data.Inbox {
		mark(v.Record)
	}
	for _, v := range data.Outbox {
		mark(v.Ref.Record)
	}
	for _, rows := range data.History {
		for _, r := range rows {
			mark(r.Ref.Record)
		}
	}
	if err := s.reclaim(&s.journalWriter, live[""], data.Sequence, epoch); err != nil {
		return err
	}
	for cat, seq := range data.ChannelSequences {
		if w := s.channels[cat]; w != nil {
			if err := s.reclaim(w, live[cat], seq, epoch); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) writeCheckpoint(f *os.File, data diskState) error {
	bw := bufio.NewWriterSize(f, 256<<10)
	write := func(section string, value any) error {
		body, err := json.Marshal(value)
		if err != nil {
			return err
		}
		body, err = s.cipher.seal(body, section, data.Sequence)
		if err != nil {
			return err
		}
		header := framePrefix(data.Sequence, body)
		if _, err := bw.Write(header[:]); err != nil {
			return err
		}
		_, err = bw.Write(body)
		return err
	}
	rows := int64(0)
	for _, history := range data.History {
		rows += int64(len(history))
	}
	if rows <= 8192 && !checkpointMapLarge(data.State, stateCheckpointSize) &&
		!checkpointMapLarge(data.Outbox, outboxCheckpointSize) && !checkpointMapLarge(data.Inbox, inboxCheckpointSize) &&
		!checkpointMapLarge(data.Snapshots, snapshotCheckpointSize) && !checkpointMapLarge(data.Identity, identityCheckpointSize) &&
		!checkpointMapLarge(data.AgentReceipts, receiptCheckpointSize) {
		if err := write("checkpoint", data); err != nil {
			return err
		}
		return bw.Flush()
	}
	if _, err := bw.WriteString(chunkedCheckpointMagic); err != nil {
		return err
	}
	root := checkpointRoot{Data: data, HistoryRows: rows, StateKeys: len(data.State), Maps: &checkpointMapCounts{
		Outbox: len(data.Outbox), Inbox: len(data.Inbox), Snapshots: len(data.Snapshots),
		Identity: len(data.Identity), AgentReceipts: len(data.AgentReceipts),
	}}
	root.Data.History, root.Data.State = nil, nil
	root.Data.Outbox, root.Data.Inbox, root.Data.Snapshots, root.Data.Identity, root.Data.AgentReceipts = nil, nil, nil, nil, nil
	if err := write("checkpoint:root", root); err != nil {
		return err
	}
	index := 0
	writeChunk := func(chunk checkpointChunk) error {
		index++
		return write("checkpoint:"+strconv.Itoa(index), chunk)
	}
	// Pack small per-item history slices into shared frames while keeping every
	// frame strictly bounded by checkpointChunkBytes and deterministic in order.
	const historyRowEstimate = 256
	historyItems := slices.Sorted(maps.Keys(data.History))
	packed := make(map[int64][]historyRef)
	packedRows, packedBytes := 0, 32
	flushPacked := func() error {
		if len(packed) == 0 {
			return nil
		}
		if err := writeChunk(checkpointChunk{Histories: packed}); err != nil {
			return err
		}
		clear(packed)
		packedRows, packedBytes = 0, 32
		return nil
	}
	for _, item := range historyItems {
		history := data.History[item]
		if len(history) == 0 {
			continue
		}
		if len(history) >= 2048 || 32+len(history)*historyRowEstimate > checkpointChunkBytes/2 {
			if err := flushPacked(); err != nil {
				return err
			}
			for start := 0; start < len(history); start += 4096 {
				if err := writeChunk(checkpointChunk{Item: item, History: history[start:min(start+4096, len(history))]}); err != nil {
					return err
				}
			}
			continue
		}
		entryBytes := 32 + len(history)*historyRowEstimate
		if len(packed) != 0 && (len(packed) >= 512 || packedRows+len(history) > 2048 || packedBytes+entryBytes > checkpointChunkBytes) {
			if err := flushPacked(); err != nil {
				return err
			}
		}
		packed[item] = history
		packedRows += len(history)
		packedBytes += entryBytes
	}
	if err := flushPacked(); err != nil {
		return err
	}
	if err := writeCheckpointMap(data.State, stateCheckpointSize, func(m map[string]string) error {
		return writeChunk(checkpointChunk{State: m})
	}); err != nil {
		return err
	}
	if err := writeCheckpointMap(data.Outbox, outboxCheckpointSize, func(m map[int64]delivery) error {
		return writeChunk(checkpointChunk{Outbox: m})
	}); err != nil {
		return err
	}
	if err := writeCheckpointMap(data.Inbox, inboxCheckpointSize, func(m map[int64]valueRef) error {
		return writeChunk(checkpointChunk{Inbox: m})
	}); err != nil {
		return err
	}
	if err := writeCheckpointMap(data.Snapshots, snapshotCheckpointSize, func(m map[int64]json.RawMessage) error {
		return writeChunk(checkpointChunk{Snapshots: m})
	}); err != nil {
		return err
	}
	if err := writeCheckpointMap(data.Identity, identityCheckpointSize, func(m map[string]int64) error {
		return writeChunk(checkpointChunk{Identity: m})
	}); err != nil {
		return err
	}
	if err := writeCheckpointMap(data.AgentReceipts, receiptCheckpointSize, func(m map[string]receiptIDs) error {
		return writeChunk(checkpointChunk{AgentReceipts: m})
	}); err != nil {
		return err
	}
	return bw.Flush()
}

func (s *Store) loadCheckpoint(f *os.File) (uint64, error) {
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil {
		return 0, err
	}
	if string(magic[:]) != chunkedCheckpointMagic {
		p, seq, err := readCheckpoint(f)
		if err != nil {
			return 0, err
		}
		p, err = s.cipher.unseal(p, "checkpoint", seq)
		if err != nil {
			return 0, err
		}
		return seq, json.Unmarshal(p, &s.data)
	}
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	offset := int64(len(magic))
	br := bufio.NewReaderSize(io.NewSectionReader(f, offset, info.Size()-offset), 256<<10)
	seq := uint64(0)
	var scratch []byte
	read := func(section string, target any) error {
		if remaining := info.Size() - offset; remaining < frameHeader {
			return io.ErrUnexpectedEOF
		}
		var h [frameHeader]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if string(h[:4]) != "ZPW1" || crc32.Checksum(h[:24], crcTable) != binary.LittleEndian.Uint32(h[24:]) {
			return fmt.Errorf("WAL header checksum mismatch at %s:%d", f.Name(), offset)
		}
		payloadSize := binary.LittleEndian.Uint64(h[4:])
		limit := uint64(info.Size() - offset - frameHeader)
		if payloadSize > limit || payloadSize > uint64(int(^uint(0)>>1)-frameHeader) {
			return fmt.Errorf("WAL record exceeds limit at %s:%d", f.Name(), offset)
		}
		need := int(payloadSize)
		if cap(scratch) < need {
			scratch = make([]byte, need)
		}
		body := scratch[:need]
		if _, err := io.ReadFull(br, body); err != nil {
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if crc32.Checksum(body, crcTable) != binary.LittleEndian.Uint32(h[20:]) {
			return fmt.Errorf("WAL payload checksum mismatch at %s:%d", f.Name(), offset)
		}
		sequence := binary.LittleEndian.Uint64(h[12:])
		size := int64(frameHeader) + int64(payloadSize)
		if offset != int64(len(magic)) && sequence != seq {
			return fmt.Errorf("checkpoint chunk sequence mismatch")
		}
		seq = sequence
		offset += size
		body, err = s.cipher.unseal(body, section, seq)
		if err != nil {
			return err
		}
		return json.Unmarshal(body, target)
	}
	var root checkpointRoot
	if err := read("checkpoint:root", &root); err != nil {
		return 0, err
	}
	if root.Data.History != nil || root.Data.State != nil || root.HistoryRows < 0 || root.StateKeys < 0 {
		return 0, fmt.Errorf("invalid chunked checkpoint root")
	}
	capHint := func(n int) int {
		maxReasonable := int(info.Size() / 8)
		if n <= 0 {
			return 0
		}
		if n > maxReasonable {
			return maxReasonable
		}
		return n
	}
	d := root.Data
	d.History = make(map[int64][]historyRef)
	d.State = make(map[string]string, capHint(root.StateKeys))
	counts := root.Maps
	if counts != nil {
		if d.Outbox != nil || d.Inbox != nil || d.Snapshots != nil || d.Identity != nil || d.AgentReceipts != nil ||
			min(counts.Outbox, counts.Inbox, counts.Snapshots, counts.Identity, counts.AgentReceipts) < 0 {
			return 0, fmt.Errorf("invalid checkpoint map counts")
		}
		d.Outbox = make(map[int64]delivery, capHint(counts.Outbox))
		d.Inbox = make(map[int64]valueRef, capHint(counts.Inbox))
		d.Snapshots = make(map[int64]json.RawMessage, capHint(counts.Snapshots))
		d.Identity = make(map[string]int64, capHint(counts.Identity))
		d.AgentReceipts = make(map[string]receiptIDs, capHint(counts.AgentReceipts))
	}
	rows := int64(0)
	for index := 1; offset < info.Size(); index++ {
		var chunk checkpointChunk
		if err := read("checkpoint:"+strconv.Itoa(index), &chunk); err != nil {
			return 0, err
		}
		sections := 0
		for _, present := range [...]bool{len(chunk.History) != 0, len(chunk.Histories) != 0, len(chunk.State) != 0, len(chunk.Outbox) != 0,
			len(chunk.Inbox) != 0, len(chunk.Snapshots) != 0, len(chunk.Identity) != 0, len(chunk.AgentReceipts) != 0} {
			if present {
				sections++
			}
		}
		if sections != 1 || (chunk.Item > 0) != (len(chunk.History) != 0) || chunk.Item < 0 {
			return 0, fmt.Errorf("invalid checkpoint chunk")
		}
		var err error
		switch {
		case len(chunk.History) != 0:
			d.History[chunk.Item] = append(d.History[chunk.Item], chunk.History...)
			rows += int64(len(chunk.History))
			if rows > root.HistoryRows {
				return 0, fmt.Errorf("unexpected checkpoint history rows")
			}
		case len(chunk.Histories) != 0:
			for item, list := range chunk.Histories {
				if item <= 0 || len(list) == 0 {
					return 0, fmt.Errorf("invalid checkpoint chunk")
				}
				d.History[item] = append(d.History[item], list...)
				rows += int64(len(list))
				if rows > root.HistoryRows {
					return 0, fmt.Errorf("unexpected checkpoint history rows")
				}
			}
		case len(chunk.State) != 0:
			err = mergeCheckpointMap(d.State, chunk.State, root.StateKeys)
		case counts == nil:
			return 0, fmt.Errorf("unexpected checkpoint map chunk")
		case len(chunk.Outbox) != 0:
			err = mergeCheckpointMap(d.Outbox, chunk.Outbox, counts.Outbox)
		case len(chunk.Inbox) != 0:
			err = mergeCheckpointMap(d.Inbox, chunk.Inbox, counts.Inbox)
		case len(chunk.Snapshots) != 0:
			err = mergeCheckpointMap(d.Snapshots, chunk.Snapshots, counts.Snapshots)
		case len(chunk.Identity) != 0:
			err = mergeCheckpointMap(d.Identity, chunk.Identity, counts.Identity)
		case len(chunk.AgentReceipts) != 0:
			err = mergeCheckpointMap(d.AgentReceipts, chunk.AgentReceipts, counts.AgentReceipts)
		}
		if err != nil {
			return 0, err
		}
	}
	if rows != root.HistoryRows || len(d.State) != root.StateKeys || counts != nil && *counts != (checkpointMapCounts{
		len(d.Outbox), len(d.Inbox), len(d.Snapshots), len(d.Identity), len(d.AgentReceipts),
	}) {
		return 0, fmt.Errorf("incomplete checkpoint chunks")
	}
	s.data = d
	return seq, nil
}
func (s *Store) published(data diskState) {
	s.checkpointSequence = data.Sequence
	s.checkpointMissing = false
	for cat, seq := range data.ChannelSequences {
		if w := s.channels[cat]; w != nil {
			w.checkpointSequence = seq
		}
	}
}

// The startup migration owns the store exclusively.
func (s *Store) checkpoint() error {
	if err := s.sealCheckpoint(); err != nil {
		return err
	}
	if err := s.publishCheckpoint(s.data, s.advanceReaderEpoch()); err != nil {
		return err
	}
	s.published(s.data)
	s.resetCheckpointCadence()
	return nil
}
func (s *Store) resetCheckpointCadence() {
	s.recordsSinceCheckpoint.Store(0)
	s.bytesSinceCheckpoint.Store(0)
	for _, w := range s.channels {
		w.recordsSinceCheckpoint.Store(0)
		w.bytesSinceCheckpoint.Store(0)
	}
}

func (s *Store) startCheckpoint() error {
	if s.closing || s.closed {
		return os.ErrClosed
	}
	if s.checkpointDone != nil {
		return nil
	}
	if err := s.sealCheckpoint(); err != nil {
		s.fault = err
		return err
	}
	data := freezeState(s.data)
	epoch := s.advanceReaderEpoch()
	s.checkpointHistory = data.History
	done := make(chan struct{})
	s.checkpointDone = done
	s.resetCheckpointCadence()
	go func() {
		err := s.publishCheckpoint(data, epoch)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			s.fault = err
		} else {
			s.published(data)
			// Writes during publication are still replayable. Give the next
			// automatic checkpoint a fresh window to avoid continuous captures.
			s.resetCheckpointCadence()
		}
		s.checkpointHistory = nil
		s.checkpointDone = nil
		close(done)
	}()
	return nil
}
func (s *Store) waitCheckpoint(ctx context.Context) error {
	done := s.checkpointDone
	s.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	s.mu.Lock()
	return s.ready(ctx)
}
func (s *Store) checkpointLocked(ctx context.Context) error {
	for s.checkpointDone != nil {
		if err := s.waitCheckpoint(ctx); err != nil {
			return err
		}
	}
	if err := s.startCheckpoint(); err != nil {
		return err
	}
	return s.waitCheckpoint(ctx)
}

// Checkpoint returns after the captured index and its directory are durable.
func (s *Store) Checkpoint(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	return s.checkpointLocked(ctx)
}
