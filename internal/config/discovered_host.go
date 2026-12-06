package config

import (
	"fmt"
	"reflect"
	"slices"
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

type discoveredHostFamily struct {
	owner, prototype string
	parent           int64
}

func hostFamily(h Host) discoveredHostFamily {
	return discoveredHostFamily{h.DiscoveryOwner, h.DiscoveryPrototype, h.DiscoveryParent}
}

type discoveredHostPattern struct {
	name, profile string
}

type discoveredHostNames struct {
	first int
	names map[string]int
}

type discoveredHostGroup struct {
	identities, legacy map[string]int
	order              []discoveredHostPattern
	patterns           map[discoveredHostPattern]discoveredHostNames
}

// DiscoveredHosts indexes prior instances for repeated row matching.
type DiscoveredHosts struct {
	groups map[discoveredHostFamily]*discoveredHostGroup
}

func IndexDiscoveredHosts(hosts []Host) *DiscoveredHosts {
	return indexDiscoveredHostsFiltered(hosts, nil)
}

func indexDiscoveredHostsFiltered(hosts []Host, filter map[discoveredHostFamily]struct{}) *DiscoveredHosts {
	groupHint := min(len(hosts), 16)
	if filter != nil {
		groupHint = len(filter)
	}
	index := &DiscoveredHosts{groups: make(map[discoveredHostFamily]*discoveredHostGroup, groupHint)}
	remember := func(m map[string]int, key string, position int) {
		if _, exists := m[key]; !exists {
			m[key] = position
		}
	}
	for i := range hosts {
		h := &hosts[i]
		family := hostFamily(*h)
		if filter != nil {
			if _, want := filter[family]; !want {
				continue
			}
		}
		group := index.groups[family]
		if group == nil {
			capHint := min(len(hosts), 16)
			if filter != nil && len(filter) == 1 {
				capHint = min(len(hosts), 64)
			}
			group = &discoveredHostGroup{
				identities: make(map[string]int, capHint),
				legacy:     make(map[string]int),
				patterns:   make(map[discoveredHostPattern]discoveredHostNames, 4),
			}
			index.groups[family] = group
		}
		remember(group.identities, HostIdentity(*h), i)
		if h.DiscoveryDefinition == nil {
			remember(group.legacy, h.Name, i)
			continue
		}
		pattern := discoveredHostPattern{h.DiscoveryDefinition.Name, h.SemanticsVersion}
		entry, exists := group.patterns[pattern]
		if !exists {
			entry = discoveredHostNames{i, make(map[string]int, min(len(hosts), 32))}
			group.order = append(group.order, pattern)
			group.patterns[pattern] = entry
		}
		remember(entry.names, h.Name, i)
	}
	return index
}

func (d *DiscoveredHosts) Match(fresh Host) (int, error) {
	group := d.groups[hostFamily(fresh)]
	if group == nil {
		return -1, nil
	}
	if i, ok := group.identities[fresh.DiscoveryIdentity]; ok && fresh.DiscoveryIdentity != "" {
		return i, nil
	}
	match, ok := group.legacy[fresh.Name]
	if !ok {
		match = -1
	}
	for _, pattern := range group.order {
		entry := group.patterns[pattern]
		if match >= 0 && entry.first >= match {
			break
		}
		name, err := ExpandLLD(pattern.name, fresh.DiscoveryMacros, false, pattern.profile)
		if err != nil {
			return -1, err
		}
		if i, ok := entry.names[strings.TrimSpace(name)]; ok && (match < 0 || i < match) {
			match = i
		}
	}
	return match, nil
}

// DiscoveredHostIndex identifies the prior instance using its original naming pattern.
func DiscoveredHostIndex(hosts []Host, fresh Host) (int, error) {
	family := hostFamily(fresh)
	if fresh.DiscoveryIdentity != "" {
		for i, h := range hosts {
			if hostFamily(h) == family && HostIdentity(h) == fresh.DiscoveryIdentity {
				return i, nil
			}
		}
	}
	expanded := map[discoveredHostPattern]string{}
	for i, h := range hosts {
		if hostFamily(h) != family {
			continue
		}
		name := fresh.Name
		if h.DiscoveryDefinition != nil {
			pattern := discoveredHostPattern{h.DiscoveryDefinition.Name, h.SemanticsVersion}
			var ok bool
			name, ok = expanded[pattern]
			if !ok {
				var err error
				name, err = ExpandLLD(pattern.name, fresh.DiscoveryMacros, false, pattern.profile)
				if err != nil {
					return -1, err
				}
				name = strings.TrimSpace(name)
				expanded[pattern] = name
			}
		}
		if name == h.Name {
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
	claimed := make([]bool, len(hosts))
	names := make(map[string]bool, len(fresh))
	families := make(map[discoveredHostFamily]struct{}, min(len(fresh), 4))
	for i := range fresh {
		families[hostFamily(fresh[i])] = struct{}{}
	}
	var errs []error
	freshCloned := false
	rollback := func(i int, reason error) {
		errs = append(errs, reason)
		index := indices[i]
		if index < 0 {
			active[i] = false
			return
		}
		if !freshCloned {
			fresh = append([]Host(nil), fresh...)
			freshCloned = true
		}
		prior := hosts[index]
		before := fresh[i].Name
		fresh[i] = (hostClone{}).host(fresh[i])
		fresh[i].Name = prior.Name
		rebindHost(&fresh[i], before, prior.Name)
		if fresh[i].DiscoveryDefinition != nil && prior.DiscoveryDefinition != nil {
			definition := *fresh[i].DiscoveryDefinition
			definition.Name = prior.DiscoveryDefinition.Name
			fresh[i].DiscoveryDefinition = &definition
		}
	}
	// Match against the original graph, never against a partially renamed set.
	prior := indexDiscoveredHostsFiltered(hosts, families)
	for i := range fresh {
		index, err := prior.Match(fresh[i])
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
	var occupied map[string]int
	for i := range hosts {
		if freshCloned || names[hosts[i].Name] {
			if occupied == nil {
				capHint := len(fresh)
				if freshCloned {
					capHint = len(hosts)
				}
				occupied = make(map[string]int, capHint)
			}
			occupied[hosts[i].Name] = i
		}
	}
	var moving map[int]bool
	for i := range fresh {
		if active[i] && indices[i] >= 0 && hosts[indices[i]].Name != fresh[i].Name {
			if moving == nil {
				moving = map[int]bool{}
			}
			moving[indices[i]] = true
		}
	}
	// A blocked move leaves its old name occupied. Propagate that conflict
	// only to rows waiting for that name, preserving independent rename cycles.
	var waiting map[int][]int
	var blocked []int
	if occupied != nil {
		for i := range fresh {
			if target, exists := occupied[fresh[i].Name]; active[i] && exists && target != indices[i] {
				if moving[target] {
					if waiting == nil {
						waiting = map[int][]int{}
					}
					waiting[target] = append(waiting[target], i)
				} else {
					blocked = append(blocked, i)
				}
			}
		}
	}
	for i := 0; i < len(blocked); i++ {
		row := blocked[i]
		rollback(row, fmt.Errorf("discovered host name collides with existing host %s", fresh[row].Name))
		if waiting != nil {
			blocked = append(blocked, waiting[indices[row]]...)
		}
	}
	result := make([]DiscoveredHostUpdate, 0, len(fresh))
	var renames map[string]string
	if moving != nil {
		for i := range fresh {
			if active[i] && indices[i] >= 0 && hosts[indices[i]].Name != fresh[i].Name {
				if renames == nil {
					renames = map[string]string{}
				}
				renames[hosts[indices[i]].Name] = fresh[i].Name
			}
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

func mergeDiscoveredHost(hosts []Host, found int, fresh Host, renames map[string]string) (Host, error) {
	if found < 0 {
		return fresh, nil
	}
	old := hosts[found]
	fresh.DiscoveryIdentity = HostIdentity(old)
	fresh.Enabled = RediscoveredEnabled(old.Enabled, old.DiscoveryDisabled)
	fresh.DiscoveryDisabled = false
	if len(renames) == 0 && old.DiscoveryIdentity != "" && unchangedDiscoveredHost(old, fresh) {
		fresh.Enabled = clonePtr(fresh.Enabled)
		fresh.Items = slices.Clone(fresh.Items)
		j := 0
		for i := range old.Items {
			if !old.Items[i].HostObjectItem {
				fresh.Items[j].ID = old.Items[i].ID
				j++
			}
		}
		return fresh, nil
	}
	if err := (definitionWalk{}).host(&old); err != nil {
		return Host{}, err
	}
	old = (hostClone{}).host(old)
	old.Name = fresh.Name
	if len(renames) > 0 {
		prior := []Host{old}
		RebindHostReferences(prior, renames)
		old = prior[0]
	}
	return RefreshDiscoveredHost(old, fresh)
}

// Hosts with materialized descendants still require projection to reconcile
// those descendants, including checkpoints missing prototype identities.
func unchangedDiscoveredHost(old, fresh Host) bool {
	if !reflect.DeepEqual(old.Triggers, fresh.Triggers) {
		return false
	}
	for i := range old.Triggers {
		if old.Triggers[i].DiscoveryParent != 0 {
			return false
		}
	}
	if !equalHostMetadataExact(&old, &fresh, 0) {
		return false
	}
	j := 0
	for i := range old.Items {
		it := &old.Items[i]
		if it.HostObjectItem {
			continue
		}
		if it.DiscoveryParent != 0 || j == len(fresh.Items) || fresh.Items[j].HostObjectItem {
			return false
		}
		if !equalItemExactIgnoreID(it, &fresh.Items[j]) {
			return false
		}
		j++
	}
	return j == len(fresh.Items)
}

func equalTriggerExact(a, b *Trigger) bool {
	return reflect.DeepEqual(a, b)
}

func equalItemExactIgnoreID(a, b *Item) bool {
	ac, bc := *a, *b
	ac.ID, bc.ID = 0, 0
	return reflect.DeepEqual(ac, bc)
}

func equalAgentInterfacesExact(a, b []AgentInterface) bool {
	return reflect.DeepEqual(a, b)
}

func equalSNMPInterfacesExact(a, b []SNMPInterface) bool {
	return reflect.DeepEqual(a, b)
}

func equalHostMetadataExact(a, b *Host, _ int) bool {
	ac, bc := *a, *b
	ac.Items, bc.Items = nil, nil
	ac.Triggers, bc.Triggers = nil, nil
	return reflect.DeepEqual(ac, bc)
}

// Rebind only expression host references, never collected keys, row data or
// frozen problem titles. Nested instances retain their existing identities.
func rebindHost(h *Host, before, after string) {
	hosts := []Host{*h}
	RebindHostReferences(hosts, map[string]string{before: after})
	*h = hosts[0]
}
