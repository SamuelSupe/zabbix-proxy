package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

func historySampleSize(sample Sample) uint32 {
	return uint32(96 + len(sample.Type) + len(sample.Value))
}

type historySegmentUsage struct {
	bytes        int64
	rows, legacy int
}

func (s *Store) trackHistorySegment(row historyRef, delta int) {
	id := row.Ref.Record.Segment
	u := s.historySegments[id]
	u.rows += delta
	if u.rows == 0 {
		delete(s.historySegments, id)
		return
	}
	if s.historySegments == nil {
		s.historySegments = make(map[uint64]historySegmentUsage)
	}
	u.bytes += int64(row.Bytes) * int64(delta)
	if row.Bytes == 0 {
		u.legacy += delta
	}
	s.historySegments[id] = u
}

// Bound each pass by both segment count and bytes to reclaim sparse segments
// together without reading an unbounded backlog into memory.
func (s *Store) compactHistory(ctx context.Context) (bool, error) {
	if s.compacting {
		return false, nil
	}
	segments, err := s.segments()
	if err != nil {
		return false, err
	}
	pinned := map[uint64]bool{}
	for _, ref := range s.data.Inbox {
		pinned[ref.Record.Segment] = true
	}
	for _, out := range s.data.Outbox {
		if out.Ref.Record.Channel == "" {
			pinned[out.Ref.Record.Segment] = true
		}
	}
	for id := range s.compactionChecked {
		if s.historySegments[id].rows == 0 {
			delete(s.compactionChecked, id)
		}
	}
	type candidate struct {
		path     string
		size     int64
		rows     int
		byRecord map[recordRef][]historyLocation
	}
	candidates := make(map[uint64]*candidate)
	var selected []uint64
	var selectedBytes int64
	for _, id := range segments {
		u := s.historySegments[id]
		if id > s.checkpointSequence || pinned[id] || u.rows == 0 || s.compactionChecked[id] == u.rows {
			continue
		}
		path := filepath.Join(s.dir, segmentName(id))
		info, err := os.Stat(path)
		if err != nil {
			return false, err
		}
		size := info.Size()
		if size <= segmentLimit && size >= 1<<20 && (u.legacy != 0 || u.bytes*2 <= size && size-u.bytes >= 1<<20) {
			if selectedBytes+size > 2*segmentLimit-4096 {
				break
			}
			candidates[id] = &candidate{path, size, u.rows, make(map[recordRef][]historyLocation)}
			selected = append(selected, id)
			selectedBytes += size
			if len(selected) == 8 {
				break
			}
		}
	}
	if len(selected) == 0 {
		return false, nil
	}
	for item, rows := range s.data.History {
		for _, row := range rows {
			if c := candidates[row.Ref.Record.Segment]; c != nil {
				ref := row.Ref.Record
				c.byRecord[ref] = append(c.byRecord[ref], historyLocation{item, row})
			}
		}
	}

	// Keep the source segments open to readers while replication continues.
	s.compacting = true
	defer func() { s.compacting = false }()
	s.readerLifetime.RLock()
	s.mu.Unlock()
	var samples []Sample
	var locations []historyLocation
	var dense []uint64
	for _, id := range selected {
		c := candidates[id]
		var rows []Sample
		var refs []historyLocation
		rows, refs, err = s.readHistorySegment(ctx, c.path, c.size, c.byRecord)
		if err != nil {
			break
		}
		if len(rows) == 0 {
			dense = append(dense, id)
			continue
		}
		samples = append(samples, rows...)
		locations = append(locations, refs...)
	}
	s.readerLifetime.RUnlock()
	s.mu.Lock()
	if err != nil {
		return false, err
	}
	if err := s.ready(ctx); err != nil {
		return false, err
	}
	if len(dense) != 0 && s.compactionChecked == nil {
		s.compactionChecked = make(map[uint64]int)
	}
	for _, id := range dense {
		s.compactionChecked[id] = candidates[id].rows
	}
	if len(samples) == 0 {
		return false, nil
	}

	// Replay ignores copies until the checkpoint publishes their references.
	// Both source and destination survive a crash before that publication.
	// The selected source budget and half-full limit keep this copy below
	// one segment, so the standby only competes with one WAL sync.
	var ref recordRef
	err = s.outsideWriteLock(func() error {
		var writeErr error
		ref, writeErr = s.journalWriter.appendRecord(transaction{HistoryCopy: true, History: samples})
		return writeErr
	})
	if err != nil {
		return false, err
	}
	s.data.Sequence = ref.Sequence
	moved := make(map[int64]map[valueRef]historyRef)
	for i, pos := range locations {
		if moved[pos.item] == nil {
			moved[pos.item] = make(map[valueRef]historyRef)
		}
		row := pos.row
		row.OrderSeq, row.OrderIdx = row.order()
		row.Ref = valueRef{ref, i}
		moved[pos.item][pos.row.Ref] = row
	}
	for item, refs := range moved {
		s.detachHistory(item)
		rows := s.data.History[item]
		for i := range rows {
			if row, ok := refs[rows[i].Ref]; ok {
				s.trackHistorySegment(rows[i], -1)
				s.trackHistorySegment(row, 1)
				rows[i] = row
			}
		}
	}
	return true, nil
}

type historyLocation struct {
	item int64
	row  historyRef
}

func (s *Store) readHistorySegment(ctx context.Context, path string, segmentBytes int64, byRecord map[recordRef][]historyLocation) ([]Sample, []historyLocation, error) {
	refs := make([]recordRef, 0, len(byRecord))
	for ref := range byRecord {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Offset < refs[j].Offset })
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var samples []Sample
	var locations []historyLocation
	var sampleBytes int64
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		record, err := s.readTransaction(f, ref)
		if err != nil {
			return nil, nil, err
		}
		for _, pos := range byRecord[ref] {
			i := pos.row.Ref.Index
			if i < 0 || i >= len(record.History) {
				return nil, nil, fmt.Errorf("invalid history WAL index")
			}
			sample := record.History[i]
			if sample.ItemID != pos.item || sample.Clock != pos.row.Clock || sample.NS != pos.row.NS {
				return nil, nil, fmt.Errorf("history WAL sample does not match its index")
			}
			encoded, err := json.Marshal(sample)
			if err != nil {
				return nil, nil, err
			}
			sampleBytes += int64(len(encoded) + 1)
			if sampleBytes*2 > segmentBytes || segmentBytes-sampleBytes < 1<<20 {
				return nil, nil, nil
			}
			pos.row.Bytes = historySampleSize(sample)
			samples = append(samples, sample)
			locations = append(locations, pos)
		}
	}
	return samples, locations, nil
}
