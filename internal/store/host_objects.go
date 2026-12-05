package store

import (
	"context"
	"encoding/json"
	"strconv"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

type hostObjectScheduleEntry struct {
	next, revision int64
	invalid        bool
}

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
	cursor := s.hostObjectCursor
	bytes := 0
	for step := range snap.Hosts {
		i := (s.hostObjectCursor + step) % len(snap.Hosts)
		h := &snap.Hosts[i]
		estimate := 512 + 18*len(h.Name)
		if len(t.Inputs) >= maxScheduledInputs || bytes != 0 && bytes+estimate > maxScheduleBytes {
			cursor = i
			break
		}
		if !config.Active(h.Enabled) || len(h.SNMPInterfaces) > 0 && !config.HasAgentItems(*h) {
			continue
		}
		if _, queued := s.hostObjectQueued[h.Name]; queued {
			continue
		}
		var prev struct{ Next, Revision int64 }
		if cached, ok := s.hostObjectSchedules[h.Name]; ok {
			if cached.invalid {
				raw := s.data.State["hostobject:schedule:"+h.Name]
				if err := json.Unmarshal([]byte(raw), &prev); err != nil {
					return err
				}
			}
			prev.Next = cached.next
			prev.Revision = cached.revision
		}
		if prev.Revision == snap.Revision && clock < prev.Next {
			continue
		}
		queued := "hostobject:queued:" + h.Name
		key := "hostobject:schedule:" + h.Name
		if len(s.data.Inbox)+len(s.data.Outbox)+len(t.Inputs) >= s.MaxPending {
			cursor = i
			if len(t.Inputs) == 0 && len(t.State) == 0 {
				s.hostObjectCursor = i
				return ErrFull
			}
			break
		}
		bytes += estimate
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
	if err := s.append(ctx, t); err != nil {
		return err
	}
	s.hostObjectCursor = cursor
	return nil
}
