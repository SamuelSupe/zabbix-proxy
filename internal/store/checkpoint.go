package store

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// The captured history slices can be read while in-order samples append beyond
// their lengths. Before overwriting existing entries, writers detach that item.
func (s *Store) detachHistory(id int64) {
	rows, frozen := s.data.History[id], s.checkpointHistory[id]
	if len(rows) > 0 && len(frozen) > 0 && &rows[0] == &frozen[0] {
		s.data.History[id] = slices.Clone(rows)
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
	p, e := json.Marshal(data)
	if e != nil {
		return e
	}
	name := filepath.Join(dir, "checkpoint.tmp")
	f, e := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	// Avoid duplicating the entire serialized index just to prepend its header.
	h := framePrefix(data.Sequence, p)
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
	if err := s.journalWriter.reclaim(live[""], data.Sequence); err != nil {
		return err
	}
	for cat, seq := range data.ChannelSequences {
		if err := s.channels[cat].reclaim(live[cat], seq); err != nil {
			return err
		}
	}
	return nil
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
