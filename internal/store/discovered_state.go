package store

import (
	"context"
	"fmt"
)

type DiscoveredStateRequest struct {
	Host    string `json:"host"`
	Item    string `json:"item,omitempty"`
	Trigger string `json:"trigger,omitempty"`
	Enabled bool   `json:"enabled"`
}

// SetDiscoveredState changes only the native-editable status of an existing
// discovered object. The override survives rediscovery and WAL recovery.
func (s *Store) SetDiscoveredState(ctx context.Context, r DiscoveredStateRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	if r.Host == "" || r.Item != "" && r.Trigger != "" {
		return fmt.Errorf("select one discovered host, item or trigger")
	}
	snap, err := s.snapshot(0)
	if err != nil {
		return err
	}
	found := false
	for hi := range snap.Hosts {
		h := &snap.Hosts[hi]
		if h.Name != r.Host {
			continue
		}
		switch {
		case r.Item != "":
			for i := range h.Items {
				it := &h.Items[i]
				if it.Key == r.Item && it.DiscoveryParent != 0 {
					it.ManualEnabled = &r.Enabled
					it.Enabled = &r.Enabled
					it.DiscoveryDisabled = false
					found = true
					break
				}
			}
		case r.Trigger != "":
			for i := range h.Triggers {
				tr := &h.Triggers[i]
				if tr.ID == r.Trigger && tr.DiscoveryParent != 0 {
					tr.ManualEnabled = &r.Enabled
					tr.Enabled = &r.Enabled
					tr.DiscoveryDisabled = false
					found = true
					break
				}
			}
		default:
			if h.DiscoveryParent != 0 {
				h.Enabled = &r.Enabled
				h.DiscoveryDisabled = false
				found = true
			}
		}
		break
	}
	if !found {
		return fmt.Errorf("discovered object not found; edit configured objects in the source configuration")
	}
	snap.Revision++
	return s.append(ctx, transaction{Snapshot: snap})
}
