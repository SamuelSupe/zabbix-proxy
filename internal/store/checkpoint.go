package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

const chunkedCheckpointMagic = "ZPC1"

type checkpointRoot struct {
	Data        diskState
	HistoryRows int64
	StateKeys   int
}

type checkpointChunk struct {
	Item    int64             `json:",omitempty"`
	History []historyRef      `json:",omitempty"`
	State   map[string]string `json:",omitempty"`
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
func (s *Store) publishCheckpoint(data diskState) error {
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
	if err := s.reclaim(&s.journalWriter, live[""], data.Sequence); err != nil {
		return err
	}
	for cat, seq := range data.ChannelSequences {
		if err := s.reclaim(s.channels[cat], live[cat], seq); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) writeCheckpoint(f *os.File, data diskState) error {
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
		if _, err := f.Write(header[:]); err != nil {
			return err
		}
		_, err = f.Write(body)
		return err
	}
	rows := int64(0)
	for _, history := range data.History {
		rows += int64(len(history))
	}
	if rows <= 8192 && len(data.State) <= 4096 {
		return write("checkpoint", data)
	}
	if _, err := io.WriteString(f, chunkedCheckpointMagic); err != nil {
		return err
	}
	root := checkpointRoot{Data: data, HistoryRows: rows, StateKeys: len(data.State)}
	root.Data.History, root.Data.State = nil, nil
	if err := write("checkpoint:root", root); err != nil {
		return err
	}
	index := 0
	writeChunk := func(chunk checkpointChunk) error {
		index++
		return write("checkpoint:"+strconv.Itoa(index), chunk)
	}
	for item, history := range data.History {
		for start := 0; start < len(history); start += 4096 {
			if err := writeChunk(checkpointChunk{Item: item, History: history[start:min(start+4096, len(history))]}); err != nil {
				return err
			}
		}
	}
	state := make(map[string]string, 512)
	size := 0
	for key, value := range data.State {
		state[key] = value
		size += len(key) + len(value)
		if len(state) >= 512 || size >= 1<<20 {
			if err := writeChunk(checkpointChunk{State: state}); err != nil {
				return err
			}
			clear(state)
			size = 0
		}
	}
	if len(state) != 0 {
		return writeChunk(checkpointChunk{State: state})
	}
	return nil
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
	seq := uint64(0)
	read := func(section string, target any) error {
		if remaining := info.Size() - offset; remaining < frameHeader {
			return io.ErrUnexpectedEOF
		}
		body, sequence, size, err := readFrame(f, offset, uint64(info.Size()-offset-frameHeader), false)
		if err != nil {
			return err
		}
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
	d := root.Data
	d.History = make(map[int64][]historyRef)
	d.State = make(map[string]string)
	rows := int64(0)
	for index := 1; offset < info.Size(); index++ {
		var chunk checkpointChunk
		if err := read("checkpoint:"+strconv.Itoa(index), &chunk); err != nil {
			return 0, err
		}
		if len(chunk.History) != 0 && len(chunk.State) == 0 && chunk.Item > 0 {
			d.History[chunk.Item] = append(d.History[chunk.Item], chunk.History...)
			rows += int64(len(chunk.History))
		} else if len(chunk.State) != 0 && len(chunk.History) == 0 && chunk.Item == 0 {
			for key, value := range chunk.State {
				if _, exists := d.State[key]; exists {
					return 0, fmt.Errorf("duplicate state key in checkpoint chunks")
				}
				d.State[key] = value
			}
		} else {
			return 0, fmt.Errorf("invalid checkpoint chunk")
		}
	}
	if rows != root.HistoryRows || len(d.State) != root.StateKeys {
		return 0, fmt.Errorf("incomplete checkpoint chunks")
	}
	s.data = d
	return seq, nil
}
func (s *Store) published(data diskState) {
	s.checkpointSequence = data.Sequence
	s.checkpointMissing = false
	for cat, seq := range data.ChannelSequences {
		s.channels[cat].checkpointSequence = seq
	}
}

// The startup migration owns the store exclusively.
func (s *Store) checkpoint() error {
	if err := s.sealCheckpoint(); err != nil {
		return err
	}
	if err := s.publishCheckpoint(s.data); err != nil {
		return err
	}
	s.published(s.data)
	s.bytesSinceCheckpoint = 0
	for _, channel := range s.channels {
		channel.bytesSinceCheckpoint = 0
	}
	return nil
}
func (s *Store) startCheckpoint() error {
	if s.checkpointDone != nil {
		return nil
	}
	if err := s.sealCheckpoint(); err != nil {
		s.fault = err
		return err
	}
	data := freezeState(s.data)
	s.checkpointHistory = data.History
	done := make(chan struct{})
	s.checkpointDone = done
	s.bytesSinceCheckpoint = 0
	for _, w := range s.channels {
		w.bytesSinceCheckpoint = 0
	}
	go func() {
		err := s.publishCheckpoint(data)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			s.fault = err
		} else {
			s.published(data)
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
