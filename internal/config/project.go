package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

type DiscoveryChange struct {
	Host            string `json:"host"`
	Rule            string `json:"rule"`
	Action          string `json:"action"`
	Reason          string `json:"reason"`
	Items           int    `json:"items"`
	Triggers        int    `json:"triggers"`
	RemovedItems    int    `json:"removed_items,omitempty"`
	RemovedTriggers int    `json:"removed_triggers,omitempty"`
}
type ProjectionImpact struct {
	Retained int
	Reset    int
	Rules    []DiscoveryChange
}
type ProjectionConflict struct{ Host, Key, Kind string }

func (e *ProjectionConflict) Error() string {
	return fmt.Sprintf("host %s: retained discovery %s conflicts with configured object %s", e.Host, e.Kind, e.Key)
}
func originalKey(it Item) string {
	if it.OriginalKey != "" {
		return it.OriginalKey
	}
	return it.Key
}
func sameDefinition(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	// JSON omitempty treats empty and nil optional collections identically on
	// restored snapshots. Preserve that equivalence for mismatched structures.
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	return err == nil && bytes.Equal(x, y)
}
func ruleDefinition(it Item) Item { it.ID = 0; it.DiscoverySeen = 0; it.DiscoveryParent = 0; return it }

func discoveryContextChanged(before, after Host, oldRule, newRule Item) bool {
	if !sameDefinition(before.RegularExpressions, after.RegularExpressions) {
		return true
	}
	if maps.Equal(before.Macros, after.Macros) && maps.Equal(before.MacroPriority, after.MacroPriority) {
		return false
	}
	encoded, err := json.Marshal([]Item{ruleDefinition(oldRule), ruleDefinition(newRule)})
	if err != nil {
		return true
	}
	definition := string(encoded)
	keys := map[string]bool{}
	for key := range before.Macros {
		keys[key] = true
	}
	for key := range after.Macros {
		keys[key] = true
	}
	for key := range keys {
		left, lok := before.Macros[key]
		right, rok := after.Macros[key]
		if lok == rok && left == right && before.MacroPriority[key] == after.MacroPriority[key] {
			continue
		}
		name, _, _, err := macroParts(key)
		if err != nil || strings.ContainsAny(name, "\\\"") {
			return true
		}
		// A context or regex-context change can affect any discovered row using
		// that macro family, even when its context still contains an LLD macro.
		if strings.Contains(definition, "{$"+name+"}") || strings.Contains(definition, "{$"+name+":") {
			return true
		}
	}
	return false
}

// ProjectConfiguration is the common dry-run and commit projection. It keeps
// durable IDs and existing instances until rediscovery applies prototype edits.
// Deleted prototypes are removed immediately. Callers validate the complete graph.
func ProjectConfiguration(current, candidate *Snapshot) (*Snapshot, ProjectionImpact, error) {
	next, impact, err := projectConfiguration(current, candidate)
	if err == nil && candidate.preparedProjection != nil && current != nil {
		*candidate.preparedProjection = PreparedProjection{current, current.Revision, current.Hash, next, impact}
	}
	return next, impact, err
}

func projectConfiguration(current, candidate *Snapshot) (*Snapshot, ProjectionImpact, error) {
	impact := ProjectionImpact{}
	if candidate == nil {
		return nil, impact, fmt.Errorf("missing candidate snapshot")
	}
	walk := definitionWalk{}
	for _, s := range []*Snapshot{candidate, current} {
		if s != nil {
			for i := range s.Hosts {
				if err := walk.host(&s.Hosts[i]); err != nil {
					return nil, impact, err
				}
			}
		}
	}
	next := cloneSnapshot(*candidate)
	if current == nil {
		return &next, impact, nil
	}
	previous := cloneSlice(current.Hosts, runtimeHostCloner().host)
	if err := alignHostIdentities(previous, &next, current.Revision); err != nil {
		return nil, impact, err
	}
	if err := projectDiscoveredHosts(previous, &next); err != nil {
		return nil, impact, err
	}
	hosts := map[string]*Host{}
	for i := range next.Hosts {
		hosts[next.Hosts[i].Name] = &next.Hosts[i]
	}

	for _, old := range previous {
		h := hosts[old.Name]
		static := map[string]Item{}
		staticSource := map[string]Item{}
		staticNative := map[string]Item{}
		oldRules := map[int64]Item{}
		for _, it := range old.Items {
			if it.DiscoveryParent == 0 {
				static[originalKey(it)] = it
				if it.SourceID != "" {
					staticSource[it.SourceID] = it
				}
				if id := itemNativeID(it); id != "" {
					staticNative[id] = it
				}
			}
			if it.Discovery != nil {
				oldRules[it.ID] = it
			}
		}
		newRules := map[int64]Item{}
		keys := map[string]bool{}
		existingItems := map[string]Item{}
		triggerIDs := map[string]bool{}
		existingTriggers := map[string]Trigger{}
		if h != nil {
			// Pass 1: reserve prior static item IDs claimed via explicit identity
			// (native ID, source_id, or previous_key) so fallback key matching
			// cannot assign the same durable ID to two items.
			reserved := map[int64]int{}
			explicitMatch := func(it *Item) (Item, bool) {
				nativeID := itemNativeID(*it)
				if nativeID != "" {
					if prev, ok := staticNative[nativeID]; ok && prev.HostObjectItem == it.HostObjectItem {
						return prev, true
					}
				}
				if it.SourceID != "" {
					if prev, ok := staticSource[it.SourceID]; ok && prev.HostObjectItem == it.HostObjectItem {
						priorID := itemNativeID(prev)
						if nativeID == "" || priorID == "" || nativeID == priorID {
							return prev, true
						}
					}
				}
				if it.PreviousKey != "" {
					if prev, ok := static[it.PreviousKey]; ok && prev.HostObjectItem == it.HostObjectItem {
						priorID := itemNativeID(prev)
						if nativeID == "" || priorID == "" || nativeID == priorID {
							return prev, true
						}
					}
				}
				return Item{}, false
			}
			for i := range h.Items {
				it := &h.Items[i]
				if it.DiscoveryParent != 0 {
					continue
				}
				if prev, ok := explicitMatch(it); ok && prev.ID != 0 {
					if owner, exists := reserved[prev.ID]; exists && owner != i {
						return nil, impact, fmt.Errorf("host %s: item identity is claimed twice: %s", old.Name, originalKey(prev))
					}
					reserved[prev.ID] = i
				}
			}
			claimed := map[int64]bool{}
			for i := range h.Items {
				it := &h.Items[i]
				nativeID := itemNativeID(*it)
				previous, ok := explicitMatch(it)
				if !ok {
					previous, ok = static[originalKey(*it)]
					if ok {
						if owner, exists := reserved[previous.ID]; exists && owner != i {
							ok = false
						}
						if ok && previous.SourceID != "" && it.SourceID != "" && previous.SourceID != it.SourceID {
							ok = false
						}
						if ok && previous.HostObjectItem != it.HostObjectItem {
							ok = false
						}
						priorID := itemNativeID(previous)
						if ok && nativeID != "" && priorID != "" && nativeID != priorID {
							ok = false
						}
					}
				}
				if it.DiscoveryParent == 0 {
					it.ID = 0
				}
				if ok && previous.ID != 0 {
					if claimed[previous.ID] {
						return nil, impact, fmt.Errorf("host %s: item identity is claimed twice: %s", old.Name, originalKey(previous))
					}
					claimed[previous.ID] = true
					it.ID = previous.ID
					if err := bindPrototypeRuntimeIDs(previous, it); err != nil {
						return nil, impact, err
					}
				}
				keys[it.Key] = true
				existingItems[it.Key] = *it
				if it.Discovery != nil && it.ID != 0 {
					newRules[it.ID] = *it
				}
			}
			for _, tr := range h.Triggers {
				triggerIDs[tr.ID] = true
				existingTriggers[tr.ID] = tr
			}
		}
		changes := map[int64]*DiscoveryChange{}
		var order []int64
		var projectionErr error
		visiting := make(map[int64]bool)
		var change func(int64) *DiscoveryChange
		change = func(parent int64) *DiscoveryChange {
			if c := changes[parent]; c != nil {
				return c
			}
			if visiting[parent] {
				projectionErr = fmt.Errorf("host %s: discovery parent cycle at item %d", old.Name, parent)
				return &DiscoveryChange{Action: "reset"}
			}
			visiting[parent] = true
			defer delete(visiting, parent)
			previous, exists := oldRules[parent]
			name := originalKey(previous)
			if !exists {
				name = fmt.Sprintf("itemid:%d", parent)
			}
			c := &DiscoveryChange{Host: old.Name, Rule: name, Action: "reset", Reason: "rule_removed"}
			if exists && previous.DiscoveryParent != 0 && change(previous.DiscoveryParent).Action == "retain" {
				ancestor := previous.DiscoveryParent
				nested, err := projectNestedRule(oldRules[ancestor], newRules[ancestor], previous)
				if err != nil {
					projectionErr = err
				}
				if nested != nil {
					newRules[parent] = *nested
				}
			}

			if h == nil {
				c.Reason = "host_removed"
			} else if rule, ok := newRules[parent]; ok {
				c.Action = "retain"
				c.Reason = "unchanged_rule"
				if discoveryContextChanged(old, *h, previous, rule) {
					c.Reason = "macro_context_changed"
				} else if !sameDefinition(ruleDefinition(previous), ruleDefinition(rule)) {
					c.Reason = "rule_changed"
				}

			}
			changes[parent] = c
			order = append(order, parent)
			return c
		}
		for _, it := range old.Items {
			if it.DiscoveryParent == 0 {
				continue
			}
			c := change(it.DiscoveryParent)
			c.Items++
			retain := c.Action == "retain"
			if retain {
				previous, nextRule := oldRules[it.DiscoveryParent], newRules[it.DiscoveryParent]
				oldPrototype := ItemPrototype(previous, it)
				if oldPrototype != nil {
					if it.SourceID == "" {
						it.SourceID = oldPrototype.SourceID
					}
					if it.DiscoveryKey == "" {
						it.DiscoveryKey = oldPrototype.Key
					}
					retain = ItemPrototypeExists(nextRule, *oldPrototype)
				}
			}
			if retain && it.Discovery != nil {
				retain = change(it.ID).Action == "retain"
				if retain {
					it = newRules[it.ID]
				}
			}
			if retain {
				if keys[it.Key] {
					existing := existingItems[it.Key]
					if existing.DiscoveryParent != it.DiscoveryParent || existing.ID != it.ID {
						return nil, impact, &ProjectionConflict{old.Name, originalKey(it), "item"}
					}
					impact.Retained++
					continue
				}
				keys[it.Key] = true
				h.Items = append(h.Items, it)
				impact.Retained++
			} else {
				c.RemovedItems++
				impact.Reset++
			}
		}
		oldTriggerProtos := map[int64]map[string]string{}
		newTriggerProtos := map[int64]map[string][]string{}
		for _, tr := range old.Triggers {
			if tr.DiscoveryParent == 0 {
				continue
			}
			c := change(tr.DiscoveryParent)
			c.Triggers++
			retain := c.Action == "retain"
			if retain && tr.DiscoveryPrototype != "" {
				retain = false
				if rule := newRules[tr.DiscoveryParent]; rule.Discovery != nil {
					oldIdx, ok := oldTriggerProtos[tr.DiscoveryParent]
					if !ok {
						oldIdx = map[string]string{}
						if oldRule := oldRules[tr.DiscoveryParent]; oldRule.Discovery != nil {
							for _, proto := range oldRule.Discovery.Triggers {
								id := TriggerPrototypeIdentity(proto)
								if _, exists := oldIdx[id]; !exists {
									oldIdx[id] = nativeObjectID(proto.APISourceID, proto.SourceID, "trigger-prototype")
								}
							}
						}
						oldTriggerProtos[tr.DiscoveryParent] = oldIdx
					}
					newIdx, ok := newTriggerProtos[tr.DiscoveryParent]
					if !ok {
						newIdx = make(map[string][]string, len(rule.Discovery.Triggers))
						for _, proto := range rule.Discovery.Triggers {
							id := TriggerPrototypeIdentity(proto)
							newIdx[id] = append(newIdx[id], nativeObjectID(proto.APISourceID, proto.SourceID, "trigger-prototype"))
						}
						newTriggerProtos[tr.DiscoveryParent] = newIdx
					}
					prior := oldIdx[tr.DiscoveryPrototype]
					for _, native := range newIdx[tr.DiscoveryPrototype] {
						if prior == "" || native == "" || prior == native {
							retain = true
							break
						}
					}
				}
			}
			if retain {
				if triggerIDs[tr.ID] {
					if existingTriggers[tr.ID].DiscoveryParent != tr.DiscoveryParent {
						return nil, impact, &ProjectionConflict{old.Name, tr.ID, "trigger"}
					}
					impact.Retained++
					continue
				}
				triggerIDs[tr.ID] = true
				h.Triggers = append(h.Triggers, tr)
				impact.Retained++
			} else {
				c.RemovedTriggers++
				impact.Reset++
			}
		}
		if projectionErr != nil {
			return nil, impact, projectionErr
		}
		for _, parent := range order {
			if c := changes[parent]; c.Action == "retain" && c.RemovedItems+c.RemovedTriggers > 0 {
				c.Action = "partial"
				c.Reason = "prototype_removed"
			}
			impact.Rules = append(impact.Rules, *changes[parent])
		}
	}
	return &next, impact, nil
}

// A materialized nested rule belongs to the same discovery row across
// publications. Keep the instance and its bound macros, but use the current
// prototype graph to remove deleted descendants before the next sample.
func projectNestedRule(oldParent, newParent, previous Item) (*Item, error) {
	before := prototypeDefinition(oldParent, previous)
	after := matchingItemPrototype(newParent, before)
	if after == nil || after.Discovery == nil {
		return nil, nil
	}
	if !reflect.DeepEqual(before.Discovery, after.Discovery) {
		d, err := ExpandDiscoveryContext(after.Discovery, previous.Discovery.Context, previous.SemanticsVersion)
		if err != nil {
			return nil, err
		}
		previous.Discovery = d
	}
	return &previous, nil
}

func projectedDiscoveryRule(oldRules map[int64]*Item, owner *Host, previous Item, cache map[int64]*Item, visiting map[int64]bool) (*Item, error) {
	if previous.Discovery == nil {
		return nil, nil
	}
	if rule, ok := cache[previous.ID]; ok {
		return rule, nil
	}
	if visiting[previous.ID] {
		return nil, fmt.Errorf("host %s: discovery parent cycle at item %d", owner.Name, previous.ID)
	}
	visiting[previous.ID] = true
	defer delete(visiting, previous.ID)
	var next *Item
	if previous.DiscoveryParent != 0 {
		oldParentPtr := oldRules[previous.DiscoveryParent]
		if oldParentPtr != nil {
			oldParent := *oldParentPtr
			parent, err := projectedDiscoveryRule(oldRules, owner, oldParent, cache, visiting)
			if err != nil {
				return nil, err
			}
			if parent != nil {
				next, err = projectNestedRule(oldParent, *parent, previous)
				if err != nil {
					return nil, err
				}
			}
		}
	} else {
		oldNative := itemNativeID(previous)
		prevOrigKey := originalKey(previous)
		matchRank := 0
		for i := range owner.Items {
			item := &owner.Items[i]
			if item.Discovery == nil || item.DiscoveryParent != 0 {
				continue
			}
			native := itemNativeID(*item)
			if oldNative != "" && native != "" {
				if oldNative == native {
					next = item
					break
				}
				continue
			}
			if previous.SourceID != "" && item.SourceID != "" && previous.SourceID == item.SourceID {
				if matchRank < 3 {
					next = item
					matchRank = 3
				}
				continue
			}
			if item.PreviousKey != "" && item.PreviousKey == prevOrigKey {
				if matchRank < 2 {
					next = item
					matchRank = 2
				}
				continue
			}
			if matchRank < 1 && (previous.SourceID == "" || item.SourceID == "" || previous.SourceID == item.SourceID) && originalKey(*item) == prevOrigKey {
				next = item
				matchRank = 1
			}
		}
		if next != nil {
			next.ID = previous.ID
			if err := bindPrototypeRuntimeIDs(previous, next); err != nil {
				return nil, err
			}
		}
	}
	cache[previous.ID] = next
	return next, nil
}

// Rebuild only changed host definitions from the row that originally bound the
// prototype. Template changes must not delete a discovered host or its problems.
func projectDiscoveredHosts(previous []Host, next *Snapshot) error {
	var pending []int
	for i := range previous {
		if previous[i].DiscoveryParent != 0 {
			if pending == nil {
				pending = make([]int, 0, len(previous)-i)
			}
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	hosts := make(map[string]int, len(next.Hosts)+len(pending))
	for i := range next.Hosts {
		hosts[next.Hosts[i].Name] = i
	}
	oldHosts := make(map[string]int, min(len(previous), 16))
	for i := range previous {
		h := &previous[i]
		for j := range h.Items {
			if h.Items[j].Discovery != nil {
				oldHosts[h.Name] = i
				break
			}
		}
	}
	next.Hosts = slices.Grow(next.Hosts, len(pending))
	// Multiple hosts discovered by one materialized rule share its projection.
	type protoCacheKey struct {
		owner     string
		parent    int64
		prototype string
	}
	type protoPair struct {
		before, after *HostPrototype
		same          bool
		sameChecked   bool
	}
	rules := map[string]map[int64]*Item{}
	oldRules := map[string]map[int64]*Item{}
	protos := map[protoCacheKey]*protoPair{}
	visiting := map[int64]bool{}
	var lastOwner string
	var lastOwnerRules, lastOldRules map[int64]*Item
	var lastPK protoCacheKey
	var lastPair *protoPair
	var remaining []int
	for len(pending) > 0 {
		progress := false
		remaining = remaining[:0]
		for _, prevIdx := range pending {
			child := &previous[prevIdx]
			ownerIndex, ok := hosts[child.DiscoveryOwner]
			if !ok {
				remaining = append(remaining, prevIdx)
				continue
			}
			owner := &next.Hosts[ownerIndex]
			var ownerRules, byID map[int64]*Item
			if owner.Name == lastOwner && lastOwnerRules != nil {
				ownerRules = lastOwnerRules
				byID = lastOldRules
			} else {
				ownerRules = rules[owner.Name]
				if ownerRules == nil {
					ownerRules = map[int64]*Item{}
					rules[owner.Name] = ownerRules
					byID = map[int64]*Item{}
					if oldIdx, hasOld := oldHosts[owner.Name]; hasOld {
						oldOwner := &previous[oldIdx]
						for i := range oldOwner.Items {
							if oldOwner.Items[i].Discovery != nil {
								byID[oldOwner.Items[i].ID] = &oldOwner.Items[i]
							}
						}
					}
					oldRules[owner.Name] = byID
				} else {
					byID = oldRules[owner.Name]
				}
				lastOwner = owner.Name
				lastOwnerRules = ownerRules
				lastOldRules = byID
			}
			pk := protoCacheKey{owner.Name, child.DiscoveryParent, child.DiscoveryPrototype}
			var pair *protoPair
			if lastPair != nil && pk == lastPK {
				pair = lastPair
			} else {
				oldRule := byID[child.DiscoveryParent]
				newRule, cached := ownerRules[child.DiscoveryParent]
				if !cached {
					if oldRule == nil {
						ownerRules[child.DiscoveryParent] = nil
					} else {
						clear(visiting)
						var err error
						newRule, err = projectedDiscoveryRule(byID, owner, *oldRule, ownerRules, visiting)
						if err != nil {
							return err
						}
					}
				}
				if newRule == nil || oldRule == nil {
					progress = true
					continue
				}
				pair = protos[pk]
				if pair == nil {
					pair = &protoPair{}
					for i := range oldRule.Discovery.Hosts {
						if oldRule.Discovery.Hosts[i].ID == child.DiscoveryPrototype {
							pair.before = &oldRule.Discovery.Hosts[i]
							break
						}
					}
					for i := range newRule.Discovery.Hosts {
						if newRule.Discovery.Hosts[i].ID == child.DiscoveryPrototype {
							pair.after = &newRule.Discovery.Hosts[i]
							break
						}
					}
					protos[pk] = pair
				}
				lastPK = pk
				lastPair = pair
			}
			if pair.before == nil || pair.after == nil {
				progress = true
				continue
			}
			if index, ok := hosts[child.Name]; ok {
				existing := &next.Hosts[index]
				if existing.DiscoveryOwner != child.DiscoveryOwner || existing.DiscoveryParent != child.DiscoveryParent || existing.DiscoveryPrototype != child.DiscoveryPrototype {
					return &ProjectionConflict{child.Name, child.Name, "host"}
				}
				progress = true
				continue
			}
			projectedChild := *child
			if child.DiscoveryDefinition != nil {
				if !pair.sameChecked {
					pair.same = sameDefinition(pair.before, pair.after)
					pair.sameChecked = true
				}
				if !pair.same {
					definition := *pair.after
					definition.Host = *child.DiscoveryDefinition
					definition.Templates = slices.Clip(definition.Templates)
					// Existing template links can outlive a prototype link edit. Keep
					// their last known catalog until rediscovery applies the new links.
					known := make(map[string]bool, len(definition.Templates))
					for _, tpl := range definition.Templates {
						known[tpl.Name] = true
					}
					for _, tpl := range pair.before.Templates {
						if !known[tpl.Name] {
							definition.Templates = append(definition.Templates, tpl)
						}
					}
					fresh, err := InstantiateHost(definition, child.DiscoveryMacros)
					if err != nil {
						return fmt.Errorf("refresh discovered host %s: %w", child.Name, err)
					}
					// Renames need the next discovery result; a publication must not
					// silently rename an existing identity from an old row binding.
					if fresh.Name == child.Name {
						fresh.DiscoveryOwner, fresh.DiscoveryParent, fresh.DiscoveryPrototype = child.DiscoveryOwner, child.DiscoveryParent, child.DiscoveryPrototype
						fresh.DiscoveryIdentity = child.DiscoveryIdentity
						fresh.Enabled = child.Enabled
						fresh.DiscoveryMacros = child.DiscoveryMacros
						fresh.DiscoveryDefinition = child.DiscoveryDefinition
						if child.DiscoveryDisabled {
							fresh.Enabled = child.Enabled
							fresh.DiscoveryDisabled = true
						}
						projectedChild, err = RefreshDiscoveredHost(projectedChild, fresh)
						if err != nil {
							return err
						}
					}
				}
			}
			// Older snapshots have no row binding. Keep their last valid host
			// until normal rediscovery supplies the missing context.
			hosts[projectedChild.Name] = len(next.Hosts)
			next.Hosts = append(next.Hosts, projectedChild)
			progress = true
		}
		if !progress {
			break
		}
		pending, remaining = remaining, pending[:0]
	}
	return nil
}

// RefreshDiscoveredHost uses the same graph projection as publication. Rediscovery
// of an unchanged host prototype must not erase its nested rules and instances.
func RefreshDiscoveredHost(before, fresh Host) (Host, error) {
	owner, parent, prototype := fresh.DiscoveryOwner, fresh.DiscoveryParent, fresh.DiscoveryPrototype
	before.DiscoveryParent, fresh.DiscoveryParent = 0, 0
	next, _, err := ProjectConfiguration(&Snapshot{Hosts: []Host{before}}, &Snapshot{Hosts: []Host{fresh}})
	if err != nil {
		return Host{}, err
	}
	result := next.Hosts[0]
	result.DiscoveryOwner, result.DiscoveryParent, result.DiscoveryPrototype = owner, parent, prototype
	return result, nil
}
