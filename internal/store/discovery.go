package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func (s *Store) discover(t *transaction, d *DiscoveryResult) error {
	snap := t.Snapshot
	if snap == nil {
		var err error
		snap, err = s.activeView()
		if err != nil {
			return err
		}
	}
	if d.ConfigHash != "" && d.ConfigHash != snap.Hash {
		return nil
	}
	var host *config.Host
	var rule *config.Item
	ruleIndex := 0
	ownerIndex := 0
	for i := range snap.Hosts {
		if snap.Hosts[i].Name == d.Host {
			ownerIndex = i
			host = &snap.Hosts[i]
			for j := range host.Items {
				if host.Items[j].ID == d.Rule.ID {
					ruleIndex = j
					rule = &host.Items[j]
					break
				}
			}
			break
		}
	}
	if rule == nil {
		return nil
	}
	if !sameDiscoveryDefinition(rule.Discovery, d.Rule.Discovery) {
		return nil
	}
	if t.Snapshot == nil {
		var err error
		snap, err = s.snapshot(0)
		if err != nil {
			return err
		}
		host = &snap.Hosts[ownerIndex]
		rule = &host.Items[ruleIndex]
	}
	parent := rule.ID
	checkKey := discoveryLastCheck(parent)
	lastCheck, _ := strconv.ParseInt(s.data.State[checkKey], 10, 64)
	if lastCheck <= 0 {
		lastCheck = d.CheckedAt
	}
	if check := strconv.FormatInt(d.CheckedAt, 10); check != s.data.State[checkKey] {
		t.State[checkKey] = &check
	}
	changed := false
	present := make(map[int64]bool, len(d.Items))
	var items *config.DiscoveredItems
	if len(d.Items) != 0 {
		items = config.IndexDiscoveredItems(host.Items)
	}
	for _, it := range d.Items {
		found, err := items.Match(it)
		if err != nil {
			return err
		}
		if items.Collides(it.Key, found) {
			return fmt.Errorf("LLD item key collides with item %s", it.Key)
		}

		if found >= 0 {
			previous := host.Items[found]
			it.ID = previous.ID
			if present[it.ID] {
				return fmt.Errorf("multiple LLD rows claim item %d", it.ID)
			}
			it.Enabled = config.RediscoveredEnabled(previous.Enabled, previous.DiscoveryDisabled)
			it.ManualEnabled = previous.ManualEnabled
			it.DiscoveryDisabled = false
			it.DiscoverySeen = previous.DiscoverySeen
			if !sameDiscoveryDefinition(previous, it) {
				changed = true
			}
			items.ReplaceKey(previous.Key, it.Key, found)
			host.Items[found] = it
		} else {
			if t.Identity == nil {
				t.Identity = map[string]int64{}
			}
			it.ID = s.data.NextItem + int64(len(t.Identity)) + 1
			items.ReplaceKey("", it.Key, len(host.Items))
			host.Items = append(host.Items, it)
			changed = true
		}
		key := identityKey(config.HostIdentity(*host), it.OriginalKey)
		if s.data.Identity[key] != it.ID {
			if t.Identity == nil {
				t.Identity = map[string]int64{}
			}
			t.Identity[key] = it.ID
		}
		present[it.ID] = true
		// Older WALs track the wall clock of each item. Drop that fallback
		// once the rule's checkpoint covers this instance.
		if _, legacy := s.data.Seen[it.ID]; legacy {
			if t.Seen == nil {
				t.Seen = map[int64]int64{}
			}
			t.Seen[it.ID] = 0
		}
	}

	hasMissing := false
	mark := func(key string, exists bool, legacy int64) {
		hasMissing = hasMissing || !exists
		previous := s.data.State[key]
		if exists {
			if previous != "" {
				t.State[key] = nil
			}
		} else if previous == "" {
			at := lastCheck
			if legacy > 0 {
				at = legacy
			}
			stamp := strconv.FormatInt(at, 10)
			t.State[key] = &stamp
		}
	}
	for _, it := range host.Items {
		if it.DiscoveryParent == parent {
			mark(lostItem(it.ID), present[it.ID], s.data.Seen[it.ID])
		}
	}
	triggerIDs := map[string]bool{}
	triggerIndex := make(map[string]int, len(host.Triggers))
	for i, tr := range host.Triggers {
		triggerIndex[tr.ID] = i
	}
	for _, tr := range d.Triggers {
		triggerIDs[tr.ID] = true
		if i, found := triggerIndex[tr.ID]; found {
			old := host.Triggers[i]
			tr.Enabled = config.RediscoveredEnabled(old.Enabled, old.DiscoveryDisabled)
			tr.ManualEnabled = old.ManualEnabled
			tr.DiscoveryDisabled = false
			if old.DiscoveryParent != parent {
				return fmt.Errorf("LLD trigger identity collision")
			}
			if !sameDiscoveryDefinition(old, tr) {
				changed = true
			}
			host.Triggers[i] = tr
		} else {
			triggerIndex[tr.ID] = len(host.Triggers)
			host.Triggers = append(host.Triggers, tr)
			changed = true
		}
	}
	for _, tr := range host.Triggers {
		if tr.DiscoveryParent == parent {
			mark(lostTrigger(config.HostIdentity(*host), tr.ID), triggerIDs[tr.ID], 0)
		}
	}

	presentHosts := map[string]bool{}
	updates, _ := config.ReconcileDiscoveredHosts(snap.Hosts, d.Hosts)
	renames := map[string]string{}
	updated := map[string]bool{}
	refreshedRules := map[string]map[int64]bool{}
	for _, update := range updates {
		found, child := update.Index, update.Host
		var before config.Host
		if found >= 0 {
			before = snap.Hosts[found]
		}
		prior := map[string]config.Item{}
		for _, it := range before.Items {
			prior[it.Key] = it
		}
		var rules map[int64]bool
		for j := range child.Items {
			it := &child.Items[j]
			if old, ok := prior[it.Key]; ok && old.HostObjectItem == it.HostObjectItem {
				it.ID = old.ID
			} else {
				// Unlinking clears template objects. Relinking creates a new identity and
				// must not revive the old object's history, log cursor or preprocessing.
				if t.Identity == nil {
					t.Identity = map[string]int64{}
				}
				it.ID = s.data.NextItem + int64(len(t.Identity)) + 1
				t.Identity[identityKey(config.HostIdentity(child), itemIdentityKey(*it))] = it.ID
			}
			if it.Discovery != nil {
				if rules == nil {
					rules = map[int64]bool{}
				}
				rules[it.ID] = true
			}
		}
		refreshedRules[child.Name] = rules
		presentHosts[config.HostIdentity(child)] = true
		updated[config.HostIdentity(child)] = true
		if found < 0 {
			snap.Hosts = append(snap.Hosts, child)
			changed = true
			continue
		}
		// The persisted host already includes supplemental checks. Compare the
		// new host in the same form to avoid publishing a revision on every LLD run.
		prepared := config.Snapshot{Hosts: []config.Host{child}, HostObjects: snap.HostObjects}
		config.PrepareHostObjects(&prepared)
		child = prepared.Hosts[0]
		for i := range child.Items {
			if item := &child.Items[i]; item.HostObjectItem && prior[item.Key].HostObjectItem {
				item.ID = prior[item.Key].ID
			}
		}
		remaining := map[string]bool{}
		for _, tr := range child.Triggers {
			remaining[tr.ID] = true
		}
		for _, tr := range before.Triggers {
			if !remaining[tr.ID] {
				identity := config.HostIdentity(before)
				t.State["trigger:"+identity+":"+tr.ID] = nil
				retired := strconv.FormatInt(s.data.NextInput, 10) + "/" + strconv.FormatInt(s.data.Revision+1, 10)
				t.State["trigger:retired:"+identity+":"+tr.ID] = &retired
			}
		}
		oldName := before.Name
		if !sameDiscoveryDefinition(before, child) {
			snap.Hosts[found] = child
			changed = true
		}
		if oldName != child.Name {
			renames[oldName] = child.Name
		}
	}
	if len(renames) != 0 {
		for i := range snap.Hosts {
			if !updated[config.HostIdentity(snap.Hosts[i])] {
				config.RebindHostReferences(snap.Hosts[i:i+1], renames)
			}
		}
	}

	var unlinkedRules map[int64]bool
	for _, child := range snap.Hosts {
		if child.DiscoveryOwner == d.Host && child.DiscoveryParent == parent {
			mark(lostHost(config.HostIdentity(child)), presentHosts[config.HostIdentity(child)], 0)
		}
		if rules, refreshed := refreshedRules[child.DiscoveryOwner]; refreshed && child.DiscoveryParent != 0 && !rules[child.DiscoveryParent] {
			if unlinkedRules == nil {
				unlinkedRules = map[int64]bool{}
			}
			unlinkedRules[child.DiscoveryParent] = true
		}
	}

	if hasMissing || len(unlinkedRules) != 0 {
		expired, err := s.expireDiscovery(t, snap, ownerIndex, *rule, d, unlinkedRules)
		if err != nil {
			return err
		}
		changed = changed || expired
	}
	if changed {
		snap.Revision = s.data.Revision + 1
		t.Snapshot = snap
	}
	if len(d.Nested) == 0 {
		return nil
	}
	hostIndex := make(map[string]int, len(snap.Hosts))
	for i, h := range snap.Hosts {
		hostIndex[h.Name] = i
	}
	nestedItems := make(map[string]map[string]*config.Item)
	// Work spawned by a committed input must be allowed to drain when external
	// admission is paused, just like the outputs produced by that input.
	for _, nested := range d.Nested {
		i, ok := hostIndex[nested.Host]
		if !ok || !config.Active(snap.Hosts[i].Enabled) {
			continue
		}
		items := nestedItems[nested.Host]
		if items == nil {
			host := &snap.Hosts[i]
			items = make(map[string]*config.Item, len(host.Items))
			for i := range host.Items {
				items[host.Items[i].Key] = &host.Items[i]
			}
			nestedItems[nested.Host] = items
		}
		item, exists := items[nested.Key]
		if !exists {
			return fmt.Errorf("nested input references missing discovery %s", nested.Key)
		}
		if !config.Active(item.Enabled) {
			continue
		}
		if item.ID == 0 || item.Mode != "nested" || item.Discovery == nil {
			return fmt.Errorf("nested input references missing discovery %s", nested.Key)
		}
		value := nested.Value
		t.Inputs = append(t.Inputs, Input{ID: s.data.NextInput + int64(len(t.Inputs)) + 1, Revision: snap.Revision, Host: nested.Host, ItemID: item.ID, Kind: "nested", Value: wire.Value{Value: &value, Clock: nested.Clock, NS: nested.NS}})
	}

	return nil
}

func sameDiscoveryDefinition[T any](a, b T) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	// Equivalent persisted definitions may differ only in omitted empty fields.
	before, _ := json.Marshal(a)
	after, _ := json.Marshal(b)
	return string(before) == string(after)
}

const discoveryLastCheckPrefix = "lld:lastcheck:"

func discoveryLastCheck(id int64) string { return discoveryLastCheckPrefix + strconv.FormatInt(id, 10) }

func lostHost(name string) string        { return "lld:lost:host:" + name }
func lostItem(id int64) string           { return "lld:lost:item:" + strconv.FormatInt(id, 10) }
func lostTrigger(host, id string) string { return "lld:lost:trigger:" + host + ":" + id }

type RetiredTrigger struct {
	Host    config.Host
	Trigger config.Trigger
	State   string
}

const discoveryDeadlineLimit int64 = 2145916800 // 2038-01-01 00:00:00 UTC

// expireDiscovery is scoped to the rule that just ran. Changes in other rules
// can only result from the deletion of a host, master item or parent rule.
func (s *Store) expireDiscovery(t *transaction, snap *config.Snapshot, ownerIndex int, rule config.Item, d *DiscoveryResult, unlinkedRules map[int64]bool) (bool, error) {
	remove, disable, err := config.DiscoveryLifetimes(rule)
	if err != nil {
		return false, err
	}
	protectDisabled := strings.HasPrefix(rule.SemanticsVersion, "7.")
	canDelete := func(enabled *bool, disabledByDiscovery bool) bool {
		return !protectDisabled || config.Active(enabled) || disabledByDiscovery
	}
	state := func(key string) string {
		if v, ok := t.State[key]; ok {
			if v == nil {
				return ""
			}
			return *v
		}
		return s.data.State[key]
	}
	expired := func(key string, ttl int64, itemID int64) bool {
		lost, err := strconv.ParseInt(state(key), 10, 64)
		if err != nil || lost <= 0 || ttl == -1 {
			return false
		}
		if seen := s.data.Seen[itemID]; seen > 0 && seen < lost {
			// Old WALs recorded the first miss in the lost marker.
			lost = seen
		}
		// Clamp before adding so the expiry calculation cannot overflow.
		return ttl == config.DiscoveryImmediately || d.CheckedAt > lost+min(ttl, discoveryDeadlineLimit-lost)
	}
	clearItem := func(item config.Item) {
		if item.DiscoveryParent != 0 {
			t.State[lostItem(item.ID)] = nil
		}
		if _, legacy := s.data.Seen[item.ID]; legacy {
			if t.Seen == nil {
				t.Seen = map[int64]int64{}
			}
			t.Seen[item.ID] = 0
		}
	}

	changed := false
	owner := &snap.Hosts[ownerIndex]
	ownerName := owner.Name
	itemIDs := make(map[string]int64, len(owner.Items))
	itemsByID := make(map[int64]config.Item, len(owner.Items))
	for _, item := range owner.Items {
		itemsByID[item.ID], itemIDs[item.Key] = item, item.ID
	}
	removed := map[int64]bool{}
	var removing func(int64) bool
	removing = func(id int64) bool {
		if result, visited := removed[id]; visited {
			return result
		}
		removed[id] = false
		item := itemsByID[id]
		master, hasMaster := itemIDs[item.Master]
		removed[id] = item.DiscoveryParent != 0 && removing(item.DiscoveryParent) ||
			item.Mode == "dependent" && hasMaster && removing(master) ||
			item.DiscoveryParent == rule.ID && canDelete(item.Enabled, item.DiscoveryDisabled) &&
				expired(lostItem(id), remove, id)
		return removed[id]
	}
	removedItems := false
	items := owner.Items[:0]
	for _, item := range owner.Items {
		key := lostItem(item.ID)
		if removing(item.ID) {
			clearItem(item)
			changed, removedItems = true, true
			continue
		}
		if item.DiscoveryParent == rule.ID && config.Active(item.Enabled) && expired(key, disable, item.ID) {
			enabled := false
			item.Enabled, item.DiscoveryDisabled = &enabled, true
			changed = true
		}
		items = append(items, item)
	}
	owner.Items = items

	var retired []RetiredTrigger
	retireTrigger := func(h config.Host, tr config.Trigger) {
		identity := config.HostIdentity(h)
		if tr.DiscoveryParent != 0 {
			t.State[lostTrigger(identity, tr.ID)] = nil
		}
		key := identity + ":" + tr.ID
		retired = append(retired, RetiredTrigger{Host: h, Trigger: tr, State: state("trigger:" + key)})
		t.State["trigger:"+key] = nil
		fence := strconv.FormatInt(s.data.NextInput, 10) + "/" + strconv.FormatInt(s.data.Revision+1, 10)
		t.State["trigger:retired:"+key] = &fence
		changed = true
	}
	triggers := owner.Triggers[:0]
	for _, tr := range owner.Triggers {
		key := lostTrigger(config.HostIdentity(*owner), tr.ID)
		ownRule := tr.DiscoveryParent == rule.ID
		removeTrigger := removed[tr.DiscoveryParent] ||
			ownRule && canDelete(tr.Enabled, tr.DiscoveryDisabled) && expired(key, remove, 0)
		if !removeTrigger && removedItems && tr.DiscoveryParent != 0 {
			// An item can be removed even if a trigger that references it
			// was manually disabled and protected from its own deadline.
			for _, expr := range []string{tr.Expression, tr.Recovery} {
				if expr == "" {
					continue
				}
				refs, err := d.References(expr)
				if err != nil {
					return false, err
				}
				for _, ref := range refs {
					if name, key, ok := strings.Cut(strings.TrimPrefix(ref, "/"), "/"); ok &&
						strings.HasPrefix(ref, "/") && (name == "" || name == ownerName) && removed[itemIDs[key]] {
						removeTrigger = true
						break
					}
				}
				if removeTrigger {
					break
				}
			}
		}
		if removeTrigger {
			retireTrigger(*owner, tr)
			continue
		}
		if ownRule && config.Active(tr.Enabled) && expired(key, disable, 0) {
			enabled := false
			tr.Enabled, tr.DiscoveryDisabled = &enabled, true
			changed = true
		}
		triggers = append(triggers, tr)
	}
	owner.Triggers = triggers

	hostIndices := make(map[string]int, len(snap.Hosts))
	for i, h := range snap.Hosts {
		hostIndices[h.Name] = i
	}
	removedHosts := map[int]bool{}
	var removingHost func(int) bool
	removingHost = func(i int) bool {
		if result, visited := removedHosts[i]; visited {
			return result
		}
		removedHosts[i] = false
		h := snap.Hosts[i]
		if h.DiscoveryParent != 0 {
			parent, exists := hostIndices[h.DiscoveryOwner]
			removedHosts[i] = unlinkedRules[h.DiscoveryParent] || exists && removingHost(parent) ||
				h.DiscoveryOwner == ownerName && (removed[h.DiscoveryParent] ||
					h.DiscoveryParent == rule.ID && canDelete(h.Enabled, h.DiscoveryDisabled) &&
						expired(lostHost(config.HostIdentity(h)), remove, 0))
		}
		return removedHosts[i]
	}
	for i := range snap.Hosts {
		removingHost(i)
	}
	hosts := snap.Hosts[:0]
	for i, h := range snap.Hosts {
		key := lostHost(config.HostIdentity(h))
		if removedHosts[i] {
			changed = true
			t.State[key] = nil
			for _, item := range h.Items {
				clearItem(item)
			}
			for _, tr := range h.Triggers {
				retireTrigger(h, tr)
			}
			continue
		}
		if h.DiscoveryOwner == ownerName && h.DiscoveryParent == rule.ID &&
			config.Active(h.Enabled) && expired(key, disable, 0) {
			enabled := false
			h.Enabled, h.DiscoveryDisabled = &enabled, true
			changed = true
		}
		hosts = append(hosts, h)
	}
	snap.Hosts = hosts

	if len(retired) != 0 {
		outputs, err := d.Recover(d.CheckedAt, retired)
		if err != nil {
			return false, err
		}
		for _, o := range outputs {
			t.Outputs = append(t.Outputs, queuedOutput{ID: s.data.NextOutput + int64(len(t.Outputs)) + 1, Output: o})
		}
	}
	return changed, nil
}
