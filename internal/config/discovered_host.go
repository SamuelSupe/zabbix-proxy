package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// HostIdentity anchors durable state to a stable configured or discovered host.
// Technical names may change; old queued snapshots must address the same state.
func HostIdentity(h Host) string {
	if h.StateIdentity != "" {
		return h.StateIdentity
	}
	if h.DiscoveryIdentity != "" {
		return h.DiscoveryIdentity
	}
	return h.Name
}

// DiscoveredHostIndex identifies the prior instance from the old naming pattern
// evaluated with the current row. Descriptive row changes do not create hosts.
func DiscoveredHostIndex(hosts []Host, fresh Host) (int, error) {
	if fresh.DiscoveryIdentity != "" {
		for i, old := range hosts {
			if HostIdentity(old) == fresh.DiscoveryIdentity && old.DiscoveryOwner == fresh.DiscoveryOwner && old.DiscoveryParent == fresh.DiscoveryParent && old.DiscoveryPrototype == fresh.DiscoveryPrototype {
				return i, nil
			}
		}
	}
	for i, old := range hosts {
		if old.DiscoveryOwner != fresh.DiscoveryOwner || old.DiscoveryParent != fresh.DiscoveryParent || old.DiscoveryPrototype != fresh.DiscoveryPrototype {
			continue
		}
		match := old.Name == fresh.Name
		if old.DiscoveryDefinition != nil {
			name, err := ExpandLLD(old.DiscoveryDefinition.Name, fresh.DiscoveryMacros, false, old.SemanticsVersion)
			if err != nil {
				return -1, err
			}
			match = strings.TrimSpace(name) == old.Name
		}
		if match {
			return i, nil
		}
	}
	return -1, nil
}

// DiscoveredHostUpdate binds a row to an index in the unchanged prior snapshot.
type DiscoveredHostUpdate struct {
	Index int
	Host  Host
}

// ReconcileDiscoveredHosts resolves renames as one set. A target occupied by a
// host moving away is available, including cycles. Conflicts retain the prior
// name of existing instances and do not block unrelated rows.
func ReconcileDiscoveredHosts(hosts, fresh []Host) ([]DiscoveredHostUpdate, []error) {
	if len(fresh) == 0 {
		return nil, nil
	}
	indices := make([]int, len(fresh))
	active := make([]bool, len(fresh))
	claimed := map[int]bool{}
	names := map[string]bool{}
	var errs []error
	rollback := func(i int, reason error) {
		errs = append(errs, reason)
		index := indices[i]
		if index < 0 {
			active[i] = false
			return
		}
		prior := hosts[index]
		before := fresh[i].Name
		fresh[i].Name = prior.Name
		rebindHost(&fresh[i], before, prior.Name)
		if fresh[i].DiscoveryDefinition != nil && prior.DiscoveryDefinition != nil {
			definition := *fresh[i].DiscoveryDefinition
			definition.Name = prior.DiscoveryDefinition.Name
			fresh[i].DiscoveryDefinition = &definition
		}
	}
	// Match against the original graph, never against a partially renamed set.
	fresh = append([]Host(nil), fresh...)
	for i := range fresh {
		index, err := DiscoveredHostIndex(hosts, fresh[i])
		indices[i] = index
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if index >= 0 && claimed[index] {
			errs = append(errs, fmt.Errorf("discovery rows claim the same host %s", hosts[index].Name))
			continue
		}
		active[i] = true
		if index >= 0 {
			claimed[index] = true
		}
		if names[fresh[i].Name] {
			rollback(i, fmt.Errorf("duplicate discovered host name %s", fresh[i].Name))
		} else {
			names[fresh[i].Name] = true
		}
	}
	occupied := map[string]int{}
	for i, h := range hosts {
		occupied[h.Name] = i
	}
	for {
		moving := map[int]bool{}
		for i := range fresh {
			if active[i] && indices[i] >= 0 && hosts[indices[i]].Name != fresh[i].Name {
				moving[indices[i]] = true
			}
		}
		blocked := false
		for i := range fresh {
			if !active[i] {
				continue
			}
			index, exists := occupied[fresh[i].Name]
			if exists && index != indices[i] && !moving[index] {
				rollback(i, fmt.Errorf("discovered host name collides with existing host %s", fresh[i].Name))
				blocked = true
			}
		}
		if !blocked {
			break
		}
	}
	var result []DiscoveredHostUpdate
	renames := map[string]string{}
	for i, next := range fresh {
		if active[i] && indices[i] >= 0 && hosts[indices[i]].Name != next.Name {
			renames[hosts[indices[i]].Name] = next.Name
		}
	}
	for i := range fresh {
		if !active[i] {
			continue
		}
		merged, err := mergeDiscoveredHost(hosts, indices[i], fresh[i], renames)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		result = append(result, DiscoveredHostUpdate{indices[i], merged})
	}
	return result, errs
}

func ReconcileDiscoveredHost(hosts []Host, fresh Host) (int, *Host, error) {
	updates, errs := ReconcileDiscoveredHosts(hosts, []Host{fresh})
	var err error
	if len(errs) > 0 {
		err = errs[0]
	}
	if len(updates) == 0 {
		return -1, nil, err
	}
	return updates[0].Index, &updates[0].Host, err
}

func mergeDiscoveredHost(hosts []Host, found int, fresh Host, renames map[string]string) (Host, error) {
	if found < 0 {
		return fresh, nil
	}
	old := hosts[found]
	fresh.DiscoveryIdentity = HostIdentity(old)
	fresh.Enabled = RediscoveredEnabled(old.Enabled, old.DiscoveryDisabled)
	fresh.DiscoveryDisabled = false
	body, err := json.Marshal(old)
	if err != nil {
		return Host{}, err
	}
	var detached Host
	if err = json.Unmarshal(body, &detached); err != nil {
		return Host{}, err
	}
	old = detached
	old.Name = fresh.Name
	prior := []Host{old}
	RebindHostReferences(prior, renames)
	old = prior[0]
	return RefreshDiscoveredHost(old, fresh)
}

// Rebind only expression host references, never collected keys, row data or
// frozen problem titles. Nested instances retain their existing identities.
func rebindHost(h *Host, before, after string) {
	hosts := []Host{*h}
	RebindHostReferences(hosts, map[string]string{before: after})
	*h = hosts[0]
}
