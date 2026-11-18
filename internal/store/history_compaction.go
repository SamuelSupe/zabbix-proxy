package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Move at most one sealed segment per maintenance pass. Queue payloads stay
// in their original segments until processing or delivery releases them.
func (s *Store) compactHistory() error {
	segments, err := s.segments()
	if err != nil {
		return err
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
	records := map[recordRef]bool{}
	liveBytes := map[uint64]int64{}
	for _, rows := range s.data.History {
		for _, row := range rows {
			ref := row.Ref.Record
			if ref.Segment <= s.checkpointSequence && !pinned[ref.Segment] && !records[ref] {
				records[ref] = true
				liveBytes[ref.Segment] += int64(ref.Size)
			}
		}
	}
	for _, id := range segments {
		if liveBytes[id] == 0 {
			continue
		}
		path := filepath.Join(s.dir, segmentName(id))
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		size := info.Size()
		if size <= segmentLimit && liveBytes[id]*2 <= size && size-liveBytes[id] >= 1<<20 {
			return s.copyHistorySegment(id, path)
		}
	}
	return nil
}

func (s *Store) copyHistorySegment(segment uint64, path string) error {
	type location struct {
		item  int64
		index int
	}
	byRecord := map[recordRef][]location{}
	for item, rows := range s.data.History {
		for i, row := range rows {
			if row.Ref.Record.Segment == segment {
				byRecord[row.Ref.Record] = append(byRecord[row.Ref.Record], location{item, i})
			}
		}
	}
	refs := make([]recordRef, 0, len(byRecord))
	for ref := range byRecord {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Offset < refs[j].Offset })
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	var samples []Sample
	var moved []location
	for _, ref := range refs {
		payload, sequence, size, err := readRecord(f, ref.Offset)
		if err != nil {
			return err
		}
		if sequence != ref.Sequence || size != int64(ref.Size) {
			return fmt.Errorf("history WAL reference mismatch")
		}
		var record transaction
		if err = json.Unmarshal(payload, &record); err != nil {
			return err
		}
		for _, pos := range byRecord[ref] {
			row := s.data.History[pos.item][pos.index]
			i := row.Ref.Index
			if i < 0 || i >= len(record.History) {
				return fmt.Errorf("invalid history WAL index")
			}
			sample := record.History[i]
			if sample.ItemID != pos.item || sample.Clock != row.Clock || sample.NS != row.NS {
				return fmt.Errorf("history WAL sample does not match its index")
			}
			samples = append(samples, sample)
			moved = append(moved, pos)
		}
	}
	// Replay ignores prepared copies until a durable checkpoint points at them.
	// Both source and destination survive a crash before that publication.
	// Small frames also let the next checkpoint reclaim independently expired rows.
	for start := 0; start < len(samples); start += 512 {
		end := min(start+512, len(samples))
		ref, err := s.journalWriter.appendRecord(transaction{HistoryCopy: true, History: samples[start:end]})
		if err != nil {
			return err
		}
		s.data.Sequence = ref.Sequence
		for i, pos := range moved[start:end] {
			s.detachHistory(pos.item)
			row := &s.data.History[pos.item][pos.index]
			row.OrderSeq, row.OrderIdx = row.order()
			row.Ref = valueRef{ref, i}
		}
	}
	return nil
}
