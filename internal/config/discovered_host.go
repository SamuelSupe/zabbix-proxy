package config

import (
	"fmt"
	"reflect"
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
	var slabs mergeSlabs
	for i := range fresh {
		if !active[i] {
			continue
		}
		merged, err := mergeDiscoveredHost(hosts, indices[i], fresh[i], renames, &slabs, fresh)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		result = append(result, DiscoveredHostUpdate{indices[i], merged})
	}
	return result, errs
}

type mergeSlabs struct {
	items []Item
	bools []bool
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

func mergeDiscoveredHost(hosts []Host, found int, fresh Host, renames map[string]string, slabs *mergeSlabs, batch []Host) (Host, error) {
	if found < 0 {
		return fresh, nil
	}
	old := hosts[found]
	fresh.DiscoveryIdentity = HostIdentity(old)
	fresh.Enabled = RediscoveredEnabled(old.Enabled, old.DiscoveryDisabled)
	fresh.DiscoveryDisabled = false
	if len(renames) == 0 && old.DiscoveryIdentity != "" && unchangedDiscoveredHost(old, fresh) {
		if fresh.Enabled != nil {
			if slabs.bools == nil {
				slabs.bools = make([]bool, 0, len(batch))
			}
			idx := len(slabs.bools)
			slabs.bools = append(slabs.bools, *fresh.Enabled)
			fresh.Enabled = &slabs.bools[idx]
		}
		if len(fresh.Items) > 0 {
			if slabs.items == nil {
				total := 0
				for i := range batch {
					total += len(batch[i].Items)
				}
				slabs.items = make([]Item, 0, total)
			}
			start := len(slabs.items)
			slabs.items = append(slabs.items, fresh.Items...)
			end := len(slabs.items)
			fresh.Items = slabs.items[start:end:end]
		} else if fresh.Items != nil {
			fresh.Items = []Item{}
		}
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
	if !equalTriggerSliceExact(old.Triggers, fresh.Triggers) {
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

func equalBoolPtrExact(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalIntPtrExact(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalStringSliceExact(a, b []string) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalStringMapExact(a, b map[string]string) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func equalIntMapExact(a, b map[string]int) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func equalTagsExact(a, b Tags) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || !equalStringSliceExact(v, bv) {
			return false
		}
	}
	return true
}

func equalTriggerExact(a, b *Trigger) bool {
	if a.SourceID != b.SourceID || a.APISourceID != b.APISourceID || a.AutoID != b.AutoID ||
		a.CorrelationMode != b.CorrelationMode || a.CorrelationTag != b.CorrelationTag ||
		a.ManualClose != b.ManualClose || a.EventMode != b.EventMode ||
		a.DiscoveryPrototype != b.DiscoveryPrototype || a.DiscoveryParent != b.DiscoveryParent ||
		a.DiscoveryDisabled != b.DiscoveryDisabled || a.RecoveryMode != b.RecoveryMode ||
		a.ID != b.ID || a.Name != b.Name || a.EventName != b.EventName ||
		a.Expression != b.Expression || a.Recovery != b.Recovery || a.Severity != b.Severity {
		return false
	}
	if !equalBoolPtrExact(a.ManualEnabled, b.ManualEnabled) || !equalBoolPtrExact(a.Discover, b.Discover) ||
		!equalBoolPtrExact(a.Enabled, b.Enabled) || !equalTagsExact(a.Tags, b.Tags) ||
		!equalStringSliceExact(a.Dependencies, b.Dependencies) {
		return false
	}
	if a.Meta != b.Meta && !reflect.DeepEqual(a.Meta, b.Meta) {
		return false
	}
	return true
}

func equalTriggerSliceExact(a, b []Trigger) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalTriggerExact(&a[i], &b[i]) {
			return false
		}
	}
	return true
}

func equalStepsExact(a, b []Step) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].OnFail != b[i].OnFail || a[i].ErrorValue != b[i].ErrorValue ||
			!equalStringSliceExact(a[i].Params, b[i].Params) {
			return false
		}
	}
	return true
}

func equalValueMapExact(a, b *ValueMap) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Name != b.Name || (a.Mappings == nil) != (b.Mappings == nil) || len(a.Mappings) != len(b.Mappings) {
		return false
	}
	for i := range a.Mappings {
		if a.Mappings[i] != b.Mappings[i] {
			return false
		}
	}
	return true
}

func equalItemExactIgnoreID(a, b *Item) bool {
	if a.PreviousKey != b.PreviousKey || a.InventoryLink != b.InventoryLink || a.Units != b.Units ||
		a.HostObjectItem != b.HostObjectItem || a.Source != b.Source || a.Service != b.Service ||
		a.PreprocessingEpoch != b.PreprocessingEpoch || a.LogTimeFormat != b.LogTimeFormat ||
		a.SNMPOID != b.SNMPOID || a.ICMPInterface != b.ICMPInterface || a.AgentInterface != b.AgentInterface ||
		a.SNMPInterface != b.SNMPInterface || a.SemanticsVersion != b.SemanticsVersion ||
		a.DiscoveryKey != b.DiscoveryKey || a.DiscoveryParent != b.DiscoveryParent ||
		a.DiscoverySeen != b.DiscoverySeen || a.DiscoveryDisabled != b.DiscoveryDisabled ||
		a.SourceID != b.SourceID || a.APISourceID != b.APISourceID || a.Key != b.Key ||
		a.OriginalKey != b.OriginalKey || a.Name != b.Name || a.Mode != b.Mode ||
		a.ValueType != b.ValueType || a.Delay != b.Delay || a.Timeout != b.Timeout ||
		a.History != b.History || a.Trends != b.Trends || a.Master != b.Master ||
		a.Measurement != b.Measurement || a.Formula != b.Formula || a.Field != b.Field {
		return false
	}
	if !equalBoolPtrExact(a.ManualEnabled, b.ManualEnabled) || !equalBoolPtrExact(a.Enabled, b.Enabled) ||
		!equalBoolPtrExact(a.Discover, b.Discover) || !equalValueMapExact(a.ValueMap, b.ValueMap) ||
		!equalStringMapExact(a.DiscoveryMacros, b.DiscoveryMacros) || !equalTagsExact(a.Tags, b.Tags) ||
		!equalStepsExact(a.Preprocessing, b.Preprocessing) {
		return false
	}
	if a.Meta != b.Meta && !reflect.DeepEqual(a.Meta, b.Meta) {
		return false
	}
	if a.Discovery != b.Discovery && !reflect.DeepEqual(a.Discovery, b.Discovery) {
		return false
	}
	return true
}

func equalAgentInterfacesExact(a, b []AgentInterface) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Address != b[i].Address || a[i].IP != b[i].IP || a[i].DNS != b[i].DNS ||
			!equalBoolPtrExact(a[i].UseIP, b[i].UseIP) || !equalBoolPtrExact(a[i].Main, b[i].Main) {
			return false
		}
		if a[i].Meta != b[i].Meta && !reflect.DeepEqual(a[i].Meta, b[i].Meta) {
			return false
		}
	}
	return true
}

func equalSNMPInterfacesExact(a, b []SNMPInterface) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := &a[i], &b[i]
		if x.ID != y.ID || x.Address != y.Address || x.IP != y.IP || x.DNS != y.DNS ||
			x.Version != y.Version || x.Community != y.Community || x.CommunityFile != y.CommunityFile ||
			x.SecurityName != y.SecurityName || x.SecurityLevel != y.SecurityLevel ||
			x.AuthProtocol != y.AuthProtocol || x.AuthPassphrase != y.AuthPassphrase ||
			x.AuthPassphraseFile != y.AuthPassphraseFile || x.PrivProtocol != y.PrivProtocol ||
			x.PrivPassphrase != y.PrivPassphrase || x.PrivPassphraseFile != y.PrivPassphraseFile ||
			x.ContextName != y.ContextName || x.MaxRepetitions != y.MaxRepetitions ||
			x.Transport != y.Transport ||
			!equalBoolPtrExact(x.UseIP, y.UseIP) || !equalBoolPtrExact(x.Main, y.Main) ||
			!equalBoolPtrExact(x.Combined, y.Combined) || !equalIntPtrExact(x.Retries, y.Retries) ||
			!equalStringSliceExact(x.TrapSources, y.TrapSources) {
			return false
		}
		if x.Meta != y.Meta && !reflect.DeepEqual(x.Meta, y.Meta) {
			return false
		}
	}
	return true
}

func equalHostMetadataExact(a, b *Host, depth int) bool {
	if a.APISourceID != b.APISourceID || a.APISelectionName != b.APISelectionName ||
		a.PreviousName != b.PreviousName || a.SourceID != b.SourceID ||
		a.StateIdentity != b.StateIdentity || a.DiscoveryIdentity != b.DiscoveryIdentity ||
		a.DiscoveryOwner != b.DiscoveryOwner || a.DiscoveryParent != b.DiscoveryParent ||
		a.DiscoveryPrototype != b.DiscoveryPrototype || a.DiscoveryDisabled != b.DiscoveryDisabled ||
		a.InventoryMode != b.InventoryMode || a.Timezone != b.Timezone ||
		a.SemanticsVersion != b.SemanticsVersion || a.Name != b.Name || a.VisibleName != b.VisibleName ||
		a.Address != b.Address || a.TLSConnect != b.TLSConnect || a.Transport != b.Transport ||
		a.PSKIdentity != b.PSKIdentity || a.PSKFile != b.PSKFile || a.Issuer != b.Issuer || a.Subject != b.Subject {
		return false
	}
	if !equalBoolPtrExact(a.Enabled, b.Enabled) ||
		!equalStringSliceExact(a.DeclaredMacroKeys, b.DeclaredMacroKeys) ||
		!equalIntMapExact(a.MacroPriority, b.MacroPriority) ||
		!equalStringMapExact(a.DiscoveryMacros, b.DiscoveryMacros) ||
		!equalStringMapExact(a.Inventory, b.Inventory) ||
		!equalStringSliceExact(a.Groups, b.Groups) ||
		!equalAgentInterfacesExact(a.AgentInterfaces, b.AgentInterfaces) ||
		!equalSNMPInterfacesExact(a.SNMPInterfaces, b.SNMPInterfaces) ||
		!equalStringSliceExact(a.TLSAccept, b.TLSAccept) ||
		!equalStringSliceExact(a.Allowed, b.Allowed) ||
		!equalStringMapExact(a.Macros, b.Macros) ||
		!equalTagsExact(a.Tags, b.Tags) ||
		!equalStringSliceExact(a.Templates, b.Templates) {
		return false
	}
	if len(a.apiItems) != 0 || len(b.apiItems) != 0 || (a.apiItems == nil) != (b.apiItems == nil) {
		if !reflect.DeepEqual(a.apiItems, b.apiItems) {
			return false
		}
	}
	if len(a.apiTriggers) != 0 || len(b.apiTriggers) != 0 || (a.apiTriggers == nil) != (b.apiTriggers == nil) {
		if !reflect.DeepEqual(a.apiTriggers, b.apiTriggers) {
			return false
		}
	}
	if a.RegularExpressions != nil || b.RegularExpressions != nil {
		if !reflect.DeepEqual(a.RegularExpressions, b.RegularExpressions) {
			return false
		}
	}
	if a.Meta != b.Meta && !reflect.DeepEqual(a.Meta, b.Meta) {
		return false
	}
	if a.DiscoveryDefinition != b.DiscoveryDefinition {
		if a.DiscoveryDefinition == nil || b.DiscoveryDefinition == nil {
			return false
		}
		if depth >= 2 {
			return reflect.DeepEqual(a.DiscoveryDefinition, b.DiscoveryDefinition)
		}
		if !equalHostMetadataExact(a.DiscoveryDefinition, b.DiscoveryDefinition, depth+1) ||
			!equalTriggerSliceExact(a.DiscoveryDefinition.Triggers, b.DiscoveryDefinition.Triggers) ||
			len(a.DiscoveryDefinition.Items) != len(b.DiscoveryDefinition.Items) ||
			(a.DiscoveryDefinition.Items == nil) != (b.DiscoveryDefinition.Items == nil) {
			return false
		}
		for i := range a.DiscoveryDefinition.Items {
			if a.DiscoveryDefinition.Items[i].ID != b.DiscoveryDefinition.Items[i].ID ||
				!equalItemExactIgnoreID(&a.DiscoveryDefinition.Items[i], &b.DiscoveryDefinition.Items[i]) {
				return false
			}
		}
	}
	return true
}

// Rebind only expression host references, never collected keys, row data or
// frozen problem titles. Nested instances retain their existing identities.
func rebindHost(h *Host, before, after string) {
	hosts := []Host{*h}
	RebindHostReferences(hosts, map[string]string{before: after})
	*h = hosts[0]
}
