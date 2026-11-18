package store

import (
	"context"
	"encoding/json"
	"strconv"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func (s *Store) QueueHostObjects(ctx context.Context, snap *config.Snapshot, clock int64) error {
	if snap.HostObjects == nil || !config.Active(snap.HostObjects.Enabled) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	if _, ok := s.data.Snapshots[snap.Revision]; !ok {
		return ErrEmpty
	}
	interval, err := config.Duration(snap.HostObjects.Interval)
	if err != nil {
		return err
	}
	t := transaction{State: map[string]*string{}}
	for step := range snap.Hosts {
		i := (s.hostObjectCursor + step) % len(snap.Hosts)
		h := snap.Hosts[i]
		if !config.Active(h.Enabled) || len(h.SNMPInterfaces) > 0 && !config.HasAgentItems(h) {
			continue
		}
		queued := "hostobject:queued:" + h.Name
		if s.data.State[queued] != "" {
			continue
		}
		key := "hostobject:schedule:" + h.Name
		var prev struct{ Next, Revision int64 }
		if raw := s.data.State[key]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &prev); err != nil {
				return err
			}
		}
		if prev.Revision == snap.Revision && clock < prev.Next {
			continue
		}
		if len(s.data.Inbox)+len(s.data.Outbox)+len(t.Inputs) >= s.MaxPending {
			s.hostObjectCursor = i
			if len(t.Inputs) == 0 {
				return ErrFull
			}
			break
		}
		id := s.data.NextInput + int64(len(t.Inputs)) + 1
		marker := strconv.FormatInt(id, 10)
		t.State[queued] = &marker
		prev.Next = clock + int64(interval.Seconds())
		prev.Revision = snap.Revision
		raw, _ := json.Marshal(prev)
		v := string(raw)
		t.State[key] = &v
		t.Inputs = append(t.Inputs, Input{ID: id, Kind: "host-object", Revision: snap.Revision, Host: h.Name, Value: wire.Value{Clock: clock}})
	}
	if len(t.Inputs) == 0 {
		return nil
	}
	return s.append(ctx, t)
}
