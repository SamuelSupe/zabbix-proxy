package store

import (
	"context"
	"fmt"
	"slices"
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
	active, err := s.activeView()
	if err != nil {
		return err
	}
	snap := *active
	found := false
	for hi, h := range active.Hosts {
		if h.Name != r.Host {
			continue
		}
		switch {
		case r.Item != "":
			for i := range h.Items {
				if h.Items[i].Key == r.Item && h.Items[i].DiscoveryParent != 0 {
					h.Items = slices.Clone(h.Items)
					it := &h.Items[i]
					it.ManualEnabled = &r.Enabled
					it.Enabled = &r.Enabled
					it.DiscoveryDisabled = false
					found = true
					break
				}
			}
		case r.Trigger != "":
			for i := range h.Triggers {
				if h.Triggers[i].ID == r.Trigger && h.Triggers[i].DiscoveryParent != 0 {
					h.Triggers = slices.Clone(h.Triggers)
					tr := &h.Triggers[i]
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
		if found {
			snap.Hosts = slices.Clone(active.Hosts)
			snap.Hosts[hi] = h
		}
		break
	}
	if !found {
		return fmt.Errorf("discovered object not found; edit configured objects in the source configuration")
	}
	snap.Revision++
	return s.append(ctx, transaction{Snapshot: &snap})
}
