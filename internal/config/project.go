package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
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
			for i := range h.Items {
				it := &h.Items[i]
				nativeID := itemNativeID(*it)
				previous, ok := staticNative[nativeID]
				if !ok {
					previous, ok = staticSource[it.SourceID]
				}
				if !ok && it.PreviousKey != "" {
					previous, ok = static[it.PreviousKey]
				}
				if !ok {
					previous, ok = static[originalKey(*it)]
					if ok && previous.SourceID != "" && it.SourceID != "" && previous.SourceID != it.SourceID {
						ok = false
					}
				}
				if ok {
					if previous.HostObjectItem != it.HostObjectItem {
						ok = false
					}
					priorID := itemNativeID(previous)
					if nativeID != "" && priorID != "" && nativeID != priorID {
						ok = false
					}
				}
				if it.DiscoveryParent == 0 {
					it.ID = 0
				}
				if ok {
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
					oldRule := oldRules[tr.DiscoveryParent]
					var prior string
					if oldRule.Discovery != nil {
						for _, proto := range oldRule.Discovery.Triggers {
							if TriggerPrototypeIdentity(proto) == tr.DiscoveryPrototype {
								prior = nativeObjectID(proto.APISourceID, proto.SourceID, "trigger-prototype")
								break
							}
						}
					}
					for _, proto := range rule.Discovery.Triggers {
						native := nativeObjectID(proto.APISourceID, proto.SourceID, "trigger-prototype")
						if TriggerPrototypeIdentity(proto) == tr.DiscoveryPrototype && (prior == "" || native == "" || prior == native) {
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

func projectedDiscoveryRule(oldRules map[int64]Item, owner *Host, previous Item, cache map[int64]*Item, visiting map[int64]bool) (*Item, error) {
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
		oldParent := oldRules[previous.DiscoveryParent]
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
	} else {
		oldNative := itemNativeID(previous)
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
			if previous.SourceID != "" && item.SourceID != "" {
				if previous.SourceID == item.SourceID {
					next = item
				}
			} else if next == nil && originalKey(*item) == originalKey(previous) {
				next = item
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
	hosts := make(map[string]int, len(previous)+len(next.Hosts))
	for i := range next.Hosts {
		hosts[next.Hosts[i].Name] = i
	}
	oldHosts := map[string]Host{}
	var pending []Host
	for _, h := range previous {
		oldHosts[h.Name] = h
		if h.DiscoveryParent != 0 {
			pending = append(pending, h)
		}
	}
	// Multiple hosts discovered by one materialized rule share its projection.
	rules := map[string]map[int64]*Item{}
	oldRules := map[string]map[int64]Item{}
	for len(pending) > 0 {
		progress := false
		var remaining []Host
		for _, child := range pending {
			ownerIndex, ok := hosts[child.DiscoveryOwner]
			if !ok {
				remaining = append(remaining, child)
				continue
			}
			owner := &next.Hosts[ownerIndex]
			if rules[owner.Name] == nil {
				rules[owner.Name] = map[int64]*Item{}
				byID := map[int64]Item{}
				for _, item := range oldHosts[owner.Name].Items {
					if item.Discovery != nil {
						byID[item.ID] = item
					}
				}
				oldRules[owner.Name] = byID
			}
			byID := oldRules[owner.Name]
			oldRule := byID[child.DiscoveryParent]
			newRule, err := projectedDiscoveryRule(byID, owner, oldRule, rules[owner.Name], make(map[int64]bool))
			if err != nil {
				return err
			}
			if newRule == nil {
				progress = true
				continue
			}
			var before, after *HostPrototype
			for i := range oldRule.Discovery.Hosts {
				if oldRule.Discovery.Hosts[i].ID == child.DiscoveryPrototype {
					before = &oldRule.Discovery.Hosts[i]
					break
				}
			}
			for i := range newRule.Discovery.Hosts {
				if newRule.Discovery.Hosts[i].ID == child.DiscoveryPrototype {
					after = &newRule.Discovery.Hosts[i]
					break
				}
			}
			if before == nil || after == nil {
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
			if !sameDefinition(before, after) && child.DiscoveryDefinition != nil {
				// ponytail: recompile changed instances during publication; cache
				// equivalent bindings only if measured template refresh cost needs it.
				definition := *after
				definition.Host = *child.DiscoveryDefinition
				// Existing template links can outlive a prototype link edit. Keep
				// their last known catalog until rediscovery applies the new links.
				known := map[string]bool{}
				for _, tpl := range definition.Templates {
					known[tpl.Name] = true
				}
				for _, tpl := range before.Templates {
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
					child, err = RefreshDiscoveredHost(child, fresh)
					if err != nil {
						return err
					}
				}
			}
			// Older snapshots have no row binding. Keep their last valid host
			// until normal rediscovery supplies the missing context.
			hosts[child.Name] = len(next.Hosts)
			next.Hosts = append(next.Hosts, child)
			progress = true
		}
		if !progress {
			break
		}
		pending = remaining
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
