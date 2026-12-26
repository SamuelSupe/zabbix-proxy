package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"unicode/utf8"
)

var invalidUTF8JSONDelta = func() int {
	raw, _ := json.Marshal("\xff")
	return len(raw) - 3
}()

func historySampleSize(sample Sample) uint32 {
	// Include the array separator in the per-row budget.
	var digits [24]byte
	number := func(v int64) int { return len(strconv.AppendInt(digits[:0], v, 10)) }
	n := len(`{"ItemID":,"Clock":,"NS":,"Value":"","Type":""},`) +
		number(sample.ItemID) + number(sample.Clock) + number(sample.NS) +
		historyJSONStringSize(sample.Value) + historyJSONStringSize(sample.Type)
	if log := sample.Log; log != nil {
		n += len(`,"log":{"Source":"","Severity":,"EventID":,"Timestamp":}`) +
			historyJSONStringSize(log.Source) + number(int64(log.Severity)) + number(log.EventID) + number(log.Timestamp)
	}
	return uint32(n)
}

func historyJSONStringSize(value string) int {
	n := len(value)
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case c == '\\' || c == '"' || c == '\b' || c == '\f' || c == '\n' || c == '\r' || c == '\t':
			n++
		case c < ' ' || c == '<' || c == '>' || c == '&':
			n += 5
		case c >= utf8.RuneSelf:
			r, width := utf8.DecodeRuneInString(value[i:])
			if width == 1 {
				n += invalidUTF8JSONDelta
			} else if r == '\u2028' || r == '\u2029' {
				n += 6 - width
			}
			i += width - 1
		}
	}
	return n
}

type historySegmentUsage struct {
	bytes        int64
	rows, legacy int
	hasClock     bool
	minClock     int64
	maxClock     int64
}

func (s *Store) trackHistorySegment(item int64, row historyRef, delta int) {
	id := row.Ref.Record.Segment
	if s.historySegmentItems == nil {
		s.historySegmentItems = make(map[uint64]map[int64]int)
	}
	items := s.historySegmentItems[id]
	if items == nil {
		items = make(map[int64]int)
		s.historySegmentItems[id] = items
	}
	items[item] += delta
	if items[item] == 0 {
		delete(items, item)
	}
	u := s.historySegments[id]
	u.rows += delta
	if u.rows == 0 {
		delete(s.historySegments, id)
		delete(s.historySegmentItems, id)
		delete(s.compactionChecked, id)
		return
	}
	if s.historySegments == nil {
		s.historySegments = make(map[uint64]historySegmentUsage)
	}
	u.bytes += int64(row.Bytes) * int64(delta)
	if row.Bytes == 0 {
		u.legacy += delta
	}
	if delta > 0 {
		if !u.hasClock {
			u.hasClock = true
			u.minClock = row.Clock
			u.maxClock = row.Clock
		} else {
			if row.Clock < u.minClock {
				u.minClock = row.Clock
			}
			if row.Clock > u.maxClock {
				u.maxClock = row.Clock
			}
		}
	}
	s.historySegments[id] = u
}

// Bound each pass by both segment count and bytes to reclaim sparse segments
// together without reading an unbounded backlog into memory.
func (s *Store) compactHistory(ctx context.Context) (bool, error) {
	if s.compacting {
		return false, nil
	}
	s.compacting = true
	defer func() { s.compacting = false }()
	through := s.checkpointSequence
	if through == 0 {
		return false, nil
	}
	// Sealed segment sizes are immutable. Recheck liveness after discovery.
	var inspect map[uint64]bool
	for id, u := range s.historySegments {
		if id <= through && s.compactionChecked[id] != u.rows {
			if inspect == nil {
				inspect = make(map[uint64]bool)
			}
			inspect[id] = true
		}
	}
	epoch := s.pinReader()
	s.mu.Unlock()
	segments, err := s.segments()
	var sizes map[uint64]int64
	if err == nil && len(inspect) > 0 {
		sizes = make(map[uint64]int64, len(inspect))
		for _, id := range segments {
			if !inspect[id] {
				continue
			}
			info, statErr := os.Stat(filepath.Join(s.dir, segmentName(id)))
			if statErr != nil {
				err = statErr
				break
			}
			sizes[id] = info.Size()
		}
	}
	s.unpinReader(epoch)
	s.mu.Lock()
	if err != nil {
		return false, err
	}
	if err := s.ready(ctx); err != nil {
		return false, err
	}
	hasOld := false
	for _, id := range segments {
		if id <= through {
			hasOld = true
			break
		}
	}
	if !hasOld {
		return false, nil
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
	reclaimable := false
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
		if id <= through && !pinned[id] && u.rows == 0 {
			reclaimable = true
		}
		if id > through || pinned[id] || u.rows == 0 || s.compactionChecked[id] == u.rows {
			continue
		}
		path := filepath.Join(s.dir, segmentName(id))
		size := sizes[id]
		if size >= 1<<20 && (u.legacy != 0 || u.bytes*2 <= size && size-u.bytes >= 1<<20) {
			if len(selected) > 0 && selectedBytes+u.bytes > segmentLimit-4096 {
				continue
			}
			candidates[id] = &candidate{path, size, u.rows, make(map[recordRef][]historyLocation)}
			selected = append(selected, id)
			selectedBytes += u.bytes
			if len(selected) == 8 {
				break
			}
		}
	}
	if len(selected) == 0 {
		return reclaimable, nil
	}
	items := make(map[int64]bool)
	hasBounds := true
	var segMin, segMax int64
	for idx, id := range selected {
		u := s.historySegments[id]
		if !u.hasClock {
			hasBounds = false
		} else if idx == 0 {
			segMin, segMax = u.minClock, u.maxClock
		} else {
			segMin = min(segMin, u.minClock)
			segMax = max(segMax, u.maxClock)
		}
		for item := range s.historySegmentItems[id] {
			items[item] = true
		}
	}
	for item := range items {
		rows := s.data.History[item]
		if hasBounds && len(rows) > 0 {
			start := sort.Search(len(rows), func(i int) bool { return rows[i].Clock >= segMin })
			end := sort.Search(len(rows), func(i int) bool { return rows[i].Clock > segMax })
			rows = rows[start:end]
		}
		for _, row := range rows {
			if c := candidates[row.Ref.Record.Segment]; c != nil {
				ref := row.Ref.Record
				c.byRecord[ref] = append(c.byRecord[ref], historyLocation{item, row})
			}
		}
	}

	// Pin the captured locations while replication continues.
	epoch = s.pinReader()
	s.mu.Unlock()
	var samples []Sample
	var locations []historyLocation
	var dense []uint64
	budget := int64(segmentLimit - 4096)
	for _, id := range selected {
		if budget == 0 {
			break
		}
		c := candidates[id]
		var part historyCopy
		part, err = s.readHistorySegment(ctx, c.path, c.size, c.byRecord, budget)
		if err != nil {
			break
		}
		if part.dense {
			dense = append(dense, id)
			continue
		}
		budget -= part.bytes
		samples = append(samples, part.samples...)
		locations = append(locations, part.locations...)
	}
	s.unpinReader(epoch)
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
		if u, ok := s.historySegments[id]; ok && u.rows == candidates[id].rows {
			s.compactionChecked[id] = u.rows
		}
	}
	if len(samples) == 0 {
		return reclaimable, nil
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
		if !errors.Is(err, ErrRecordTooLarge) {
			s.fault = err
		}
		return false, err
	}
	s.data.Sequence = ref.Sequence
	for i, pos := range locations {
		rows := s.data.History[pos.item]
		j := sort.Search(len(rows), func(j int) bool { return !historyNewer(pos.row, rows[j]) })
		if j == len(rows) || rows[j].Ref != pos.row.Ref {
			continue
		}
		s.detachHistory(pos.item)
		row := pos.row
		row.OrderSeq, row.OrderIdx = row.order()
		row.Ref = valueRef{ref, i}
		s.trackHistorySegment(pos.item, s.data.History[pos.item][j], -1)
		s.trackHistorySegment(pos.item, row, 1)
		s.data.History[pos.item][j] = row
	}
	return true, nil
}

type historyLocation struct {
	item int64
	row  historyRef
}

type historyCopy struct {
	samples   []Sample
	locations []historyLocation
	bytes     int64
	dense     bool
}

func (s *Store) readHistorySegment(ctx context.Context, path string, segmentBytes int64, byRecord map[recordRef][]historyLocation, budget int64) (historyCopy, error) {
	refs := make([]recordRef, 0, len(byRecord))
	for ref := range byRecord {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Offset < refs[j].Offset })
	f, err := os.Open(path)
	if err != nil {
		return historyCopy{}, err
	}
	defer f.Close()
	var part historyCopy
	var total int64
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return historyCopy{}, err
		}
		var record struct{ History []Sample }
		if err := s.readTransactionInto(f, ref, &record); err != nil {
			return historyCopy{}, err
		}
		for _, pos := range byRecord[ref] {
			i := pos.row.Ref.Index
			if i < 0 || i >= len(record.History) {
				return historyCopy{}, fmt.Errorf("invalid history WAL index")
			}
			sample := record.History[i]
			if sample.ItemID != pos.item || sample.Clock != pos.row.Clock || sample.NS != pos.row.NS {
				return historyCopy{}, fmt.Errorf("history WAL sample does not match its index")
			}
			size := historySampleSize(sample)
			n := int64(size)
			total += n
			if n > segmentLimit-4096 || total > segmentBytes/2 || segmentBytes-total < 1<<20 {
				return historyCopy{dense: true}, nil
			}
			// Keep only a budgeted prefix, but check the density of the whole segment.
			if total <= budget {
				part.bytes = total
				pos.row.Bytes = size
				part.samples = append(part.samples, sample)
				part.locations = append(part.locations, pos)
			}
		}
	}
	return part, nil
}
