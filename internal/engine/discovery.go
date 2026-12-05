package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type discoveryExpansion struct {
	*store.DiscoveryResult
	bytes int
}

func discover(h *config.Host, rule config.Item, value string, clock int64, existing []config.Host, inputID int64) (*discoveryExpansion, error) {
	var rows []map[string]any
	decode := func(target any) error {
		d := json.NewDecoder(strings.NewReader(value))
		d.UseNumber()
		if err := d.Decode(target); err != nil {
			return err
		}
		if err := d.Decode(new(any)); err != io.EOF {
			return fmt.Errorf("LLD trailing JSON")
		}
		return nil
	}
	if e := decode(&rows); e != nil {
		var wrapped struct {
			Data []map[string]any `json:"data"`
		}
		if e = decode(&wrapped); e != nil || wrapped.Data == nil {
			return nil, fmt.Errorf("LLD expects a JSON array or data array")
		}
		rows = wrapped.Data
	}
	if rows == nil {
		return nil, fmt.Errorf("LLD expects a JSON array, not null")
	}
	d := &discoveryExpansion{DiscoveryResult: &store.DiscoveryResult{Host: h.Name, Rule: rule}}
	var diagnostics discoveryErrors
	defer func() {
		d.Errors = diagnostics.messages()
	}()
	var items *config.DiscoveredItems
	if len(rule.Discovery.Prototypes) != 0 {
		items = config.IndexDiscoveredItems(h.Items)
	}
	seen := map[string]bool{}
	claimedItems := map[int64]bool{}
	seenTriggers := map[string]bool{}
	type nestedRow struct {
		text string
		size int
	}
	hostRows := map[string]nestedRow{}
	var matchingHosts []config.Host
	var matchingHostIndex *config.DiscoveredHosts
	var claimedMatching []bool
	if len(rule.Discovery.Hosts) > 0 {
		for _, prior := range existing {
			if prior.DiscoveryOwner == h.Name && prior.DiscoveryParent == rule.ID {
				matchingHosts = append(matchingHosts, prior)
			}
		}
		if len(matchingHosts) > 0 {
			matchingHostIndex = config.IndexDiscoveredHosts(matchingHosts)
			claimedMatching = make([]bool, len(matchingHosts))
		}
	}
	uniqueTriggerSource := map[string]int{}
	uniqueTriggerAPI := map[string]int{}
	for _, proto := range rule.Discovery.Triggers {
		if proto.SourceID != "" {
			uniqueTriggerSource[proto.SourceID]++
		}
		if proto.APISourceID != "" {
			uniqueTriggerAPI[proto.APISourceID]++
		}
	}
	priorIDs, discoveredIDs := map[string]int64{}, map[string]int64{}
	for _, item := range h.Items {
		priorIDs[item.Key] = item.ID
		if item.DiscoveryParent != rule.ID {
			discoveredIDs[item.Key] = item.ID
		}
	}
	priorTriggers := map[string]string{}
	triggersByID := map[string]*config.Trigger{}
	for i := range h.Triggers {
		tr := &h.Triggers[i]
		triggersByID[tr.ID] = tr
		if tr.DiscoveryParent != rule.ID {
			continue
		}
		refs, err := discoveryTriggerRefs(tr.Expression)
		if err != nil {
			return nil, err
		}
		prototype := tr.DiscoveryPrototype
		if prototype == "" {
			for _, p := range rule.Discovery.Triggers {
				if tr.ID == stable("lld-trigger", config.HostIdentity(*h), strconv.FormatInt(rule.ID, 10), p.ID, strings.Join(refs, "\x00")) {
					prototype = config.TriggerPrototypeIdentity(p)
					break
				}
			}
		}
		if prototype != "" {
			priorTriggers[prototype+"\x00"+discoveryTriggerBindings(refs, h.Name, priorIDs)] = tr.ID
		}
	}
	if len(rows) > 10000 {
		return nil, fmt.Errorf("LLD row limit exceeded")
	}
	ordered := sortedOverrides(rule.Discovery)
	ruleFilterPatterns, err := prepareDiscoveryFilter(h, rule.Discovery.Filter)
	if err != nil {
		return nil, err
	}
	var overrideFilterPatterns [][]string
	if len(ordered) > 0 {
		overrideFilterPatterns = make([][]string, len(ordered))
		for i, o := range ordered {
			p, err := prepareDiscoveryFilter(h, o.Filter)
			if err != nil {
				return nil, err
			}
			overrideFilterPatterns[i] = p
		}
	}
	paths := make(map[string]string, len(rule.Discovery.MacroPaths))
	for macro, path := range rule.Discovery.MacroPaths {
		var err error
		paths[macro], err = config.ExpandLLD(path, rule.Discovery.Context, true, h.SemanticsVersion)
		if err != nil {
			return nil, err
		}
	}
	appendNested := func(host, key, row string, rowBytes int) error {
		d.bytes += jsonSize(host, maxPreprocessBytes) + jsonSize(key, maxPreprocessBytes) + rowBytes + 64
		if d.bytes > maxPreprocessBytes {
			return fmt.Errorf("LLD nested expansion resource limit exceeded")
		}
		d.Nested = append(d.Nested, store.NestedInput{Host: host, Key: key, Value: row, Clock: clock})
		return nil
	}
	for _, row := range rows {
		macros := make(map[string]string, len(rule.Discovery.Context)+len(row)+len(paths))
		for key, value := range rule.Discovery.Context {
			macros[key] = value
		}
		for k, v := range row {
			if strings.HasPrefix(k, "{#") && strings.HasSuffix(k, "}") {
				switch x := v.(type) {
				case string:
					macros[k] = x
				case json.Number:
					macros[k] = string(x)
				case bool:
					macros[k] = strconv.FormatBool(x)
				default:
					if h.SemanticsVersion == "7.4" {
						encoded, err := json.Marshal(v)
						if err != nil {
							return nil, err
						}
						macros[k] = string(encoded)
					}
				}
			}
		}
		var rawRow string
		rawRowBytes := 0
		rowJSON := func() (string, error) {
			if rawRow == "" {
				v, err := jsonText(row)
				if err != nil {
					return "", err
				}
				rawRow = v
				rawRowBytes = jsonSize(v, maxPreprocessBytes)
			}
			return rawRow, nil
		}
		for macro, path := range paths {
			if strings.HasPrefix(path, "$") {
				if v, err := selectedJSONText(row, path); err == nil {
					macros[macro] = v
				}
			}
		}
		for _, value := range macros {
			if len(value) > 65536 {
				return nil, fmt.Errorf("LLD macro value exceeds 64 KiB")
			}
		}
		allowed, e := discoveryFilterPrepared(h, rule.Discovery.Filter, ruleFilterPatterns, macros)
		if e != nil {
			var unknown *lldFilterUnknown
			if errors.As(e, &unknown) {
				diagnostics.add(e.Error())
				continue
			}
			return nil, e
		}
		if !allowed {
			continue
		}
		ops, err := rowOverrides(h, ordered, overrideFilterPatterns, macros, &diagnostics)
		if err != nil {
			return nil, err
		}
		var expansionError error
		replace := func(value string) string {
			if expansionError != nil {
				return value
			}
			out, err := config.ExpandLLD(value, macros, false, h.SemanticsVersion)
			if err != nil {
				expansionError = err
			}
			return out
		}

		var suppressed map[string]bool
		markSuppressed := func(k string) {
			if suppressed == nil {
				suppressed = map[string]bool{}
			}
			suppressed[k] = true
		}
		rowStart := len(d.Items)
		for _, prototype := range rule.Discovery.Prototypes {
			it := config.CloneItem(prototype)
			it.DiscoveryKey = prototype.Key
			it.DiscoveryMacros = macros
			it.DiscoveryParent = rule.ID
			it.Name = replace(it.Name)
			if expansionError != nil {
				return nil, expansionError
			}
			if len(ops) > 0 {
				if err := overrideItem(&it, ops); err != nil {
					return nil, err
				}
			}
			if !config.Active(it.Discover) {
				key, err := config.ExpandProfile(replace(it.Key), h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority)
				if err == nil {
					markSuppressed(key)
				}
				continue
			}
			if err := config.ExpandItemLLD(&it, macros, h.SemanticsVersion); err != nil {
				return nil, err
			}
			it.OriginalKey = it.Key
			if it.Discovery != nil {
				if err := config.FreezeDiscoveryContext(it.Discovery, macros, h.SemanticsVersion); err != nil {
					return nil, err
				}
			}

			if err := config.ExpandItem(&it, h.Macros, h.Name, h.MacroPriority); err != nil {
				return nil, err
			}
			if strings.Contains(it.Key, "{#") || strings.Contains(it.Key, "{$") {
				return nil, fmt.Errorf("unresolved LLD key %s", it.OriginalKey)
			}
			if seen[it.Key] {
				diagnostics.collision(it.Key, "item with the same key already exists")
				markSuppressed(it.Key)
				continue
			}
			index, err := items.Match(it)
			if err != nil {
				return nil, err
			}
			if items.Collides(it.Key, index) {
				diagnostics.collision(it.Key, "item with the same key already exists")
				markSuppressed(it.Key)
				continue
			}
			if index >= 0 {
				prior := h.Items[index]
				if prior.ID != 0 && claimedItems[prior.ID] {
					diagnostics.collision(it.Key, "discovery rows claim the same prior item")
					markSuppressed(it.Key)
					continue
				}
				claimedItems[prior.ID] = true
				it.ID = prior.ID
				it.Enabled = config.RediscoveredEnabled(prior.Enabled, prior.DiscoveryDisabled)
				it.ManualEnabled = prior.ManualEnabled
			}
			seen[it.Key] = true
			if it.Mode == "" {
				it.Mode = rule.Mode
			}
			if it.ValueType == "" {
				it.ValueType = "float"
			}
			if it.Delay == "" {
				it.Delay = rule.Delay
			}
			if it.Timeout == "" {
				it.Timeout = rule.Timeout
			}
			if it.History == "" {
				it.History = rule.History
			}
			if it.Trends == "" {
				it.Trends = "365d"
			}
			if it.ValueType != "uint" && it.ValueType != "float" {
				it.Trends = "0"
			}
			it.DiscoverySeen = clock
			size, err := lldWireSize(&it)
			if err != nil {
				return nil, err
			}
			d.bytes += size
			if size > 1<<20 || d.bytes > 32<<20 || len(d.Items) >= 10000 {
				return nil, fmt.Errorf("LLD expansion resource limit exceeded")
			}
			d.Items = append(d.Items, it)
			discoveredIDs[it.Key] = it.ID
			if it.Mode == "nested" && config.Active(it.Enabled) {
				raw, err := rowJSON()
				if err != nil {
					return nil, err
				}
				if err = appendNested(h.Name, it.Key, raw, rawRowBytes); err != nil {
					return nil, err
				}
			}
		}
		// Export order need not put masters before dependents. A colliding or
		// suppressed master must not redirect a dependent to an unrelated item.
		if len(suppressed) > 0 {
			for changed := true; changed; {
				changed = false
				kept := d.Items[:rowStart]
				for _, it := range d.Items[rowStart:] {
					if it.Mode == "dependent" && suppressed[it.Master] {
						suppressed[it.Key] = true
						delete(seen, it.Key)
						if it.ID != 0 {
							delete(claimedItems, it.ID)
						}
						delete(discoveredIDs, it.Key)
						changed = true
						continue
					}
					kept = append(kept, it)
				}
				d.Items = kept
			}
		}
		var rowTriggers []config.Trigger
		rowTriggerIDs := map[string]string{}
		suppressedTriggerIDs := map[string]bool{}
		var suppressedTriggers []config.Trigger
		recordSuppressedTrigger := func(proto, expanded config.Trigger, hasExpanded bool) {
			if proto.ID != "" {
				suppressedTriggerIDs[proto.ID] = true
			}
			if proto.SourceID != "" {
				suppressedTriggerIDs[proto.SourceID] = true
			}
			if proto.APISourceID != "" {
				suppressedTriggerIDs[proto.APISourceID] = true
			}
			if hasExpanded {
				suppressedTriggers = append(suppressedTriggers, expanded)
			}
		}
		for _, proto := range rule.Discovery.Triggers {
			tr := config.CloneTrigger(proto)
			tr.Name = replace(tr.Name)
			tr.EventName = replace(tr.EventName)
			if expansionError != nil {
				return nil, expansionError
			}
			if err := overrideTrigger(&tr, ops); err != nil {
				return nil, err
			}
			if !config.Active(tr.Discover) {
				expanded := tr
				expanded.Enabled = nil
				ok := config.ExpandTriggerExpressions(&expanded, func(text string) (string, error) {
					return config.ExpandLLD(text, macros, false, h.SemanticsVersion)
				}) == nil && config.ExpandTrigger(&expanded, *h) == nil
				recordSuppressedTrigger(proto, expanded, ok)
				continue
			}
			if err := config.ExpandTriggerExpressions(&tr, func(text string) (string, error) { return config.ExpandLLD(text, macros, false, h.SemanticsVersion) }); err != nil {
				return nil, err
			}
			tr.Tags, err = tr.Tags.Expand(func(value string) (string, error) { return replace(value), expansionError })
			if err != nil {
				return nil, err
			}
			if expansionError != nil {
				return nil, expansionError
			}
			status := tr.Enabled
			tr.Enabled = nil
			err = config.ExpandTrigger(&tr, *h)
			tr.Enabled = status
			if err != nil {
				return nil, err
			}
			keys, err := discoveryTriggerRefs(tr.Expression)
			if err != nil {
				return nil, err
			}
			// Identity follows the prototype and concrete referenced keys, not thresholds
			// or descriptive row attributes that may change on the next discovery.
			skip := false
			for _, ref := range keys {
				if strings.HasPrefix(ref, "/") {
					parts := strings.SplitN(ref[1:], "/", 2)
					if len(parts) == 2 && (parts[0] == "" || parts[0] == h.Name) && suppressed[parts[1]] {
						skip = true
					}
				}
			}
			if skip {
				recordSuppressedTrigger(proto, tr, true)
				continue
			}
			tr.ID = stable("lld-trigger", config.HostIdentity(*h), strconv.FormatInt(rule.ID, 10), proto.ID,
				strings.Join(keys, "\x00"), strconv.FormatInt(inputID, 10))
			tr.DiscoveryPrototype = config.TriggerPrototypeIdentity(proto)
			// Existing item IDs survive a prototype key edit. Use those bindings
			// to keep the trigger and open problem attached to the same objects.
			binding := discoveryTriggerBindings(keys, h.Name, discoveredIDs)
			if id := priorTriggers[config.TriggerPrototypeIdentity(proto)+"\x00"+binding]; id != "" {
				tr.ID = id
				old := triggersByID[id]
				tr.Enabled = config.RediscoveredEnabled(old.Enabled, old.DiscoveryDisabled)
				tr.ManualEnabled = old.ManualEnabled
			}
			if seenTriggers[tr.ID] {
				return nil, fmt.Errorf("duplicate discovered trigger identity %s", tr.Name)
			}
			seenTriggers[tr.ID] = true
			tr.DiscoveryParent = rule.ID
			size, err := lldWireSize(&tr)
			if err != nil {
				return nil, err
			}
			d.bytes += size
			if len(rowTriggers)+len(d.Triggers) >= 10000 || d.bytes > 32<<20 {
				return nil, fmt.Errorf("LLD trigger expansion resource limit exceeded")
			}
			rowTriggers = append(rowTriggers, tr)
			if proto.ID != "" {
				rowTriggerIDs[proto.ID] = tr.ID
			}
			if proto.SourceID != "" && uniqueTriggerSource[proto.SourceID] == 1 {
				rowTriggerIDs[proto.SourceID] = tr.ID
			}
			if proto.APISourceID != "" && uniqueTriggerAPI[proto.APISourceID] == 1 {
				rowTriggerIDs[proto.APISourceID] = tr.ID
			}
		}
		for i := range rowTriggers {
			kept := rowTriggers[i].Dependencies[:0]
			for _, dep := range rowTriggers[i].Dependencies {
				if id := rowTriggerIDs[dep]; id != "" {
					kept = append(kept, id)
					continue
				}
				if suppressedTriggerIDs[dep] {
					continue
				}
				drop := false
				for _, sup := range suppressedTriggers {
					if config.TriggerDependencyMatches(dep, sup) {
						drop = true
						break
					}
				}
				if !drop {
					kept = append(kept, dep)
				}
			}
			rowTriggers[i].Dependencies = kept
		}
		d.Triggers = append(d.Triggers, rowTriggers...)
		for _, prototype := range rule.Discovery.Hosts {
			name := strings.TrimSpace(replace(prototype.Host.Name))
			if expansionError != nil {
				return nil, expansionError
			}
			if err := overrideHost(&prototype, ops, name); err != nil {
				return nil, err
			}
			if !config.Active(prototype.Discover) {
				continue
			}
			index := -1
			if matchingHostIndex != nil {
				probe := config.Host{Name: name, DiscoveryOwner: h.Name, DiscoveryParent: rule.ID, DiscoveryPrototype: prototype.ID, DiscoveryMacros: macros}
				index, err = matchingHostIndex.Match(probe)
				if err != nil {
					return nil, err
				}
				if index >= 0 && claimedMatching[index] {
					index, err = config.DiscoveredHostIndex(matchingHosts, probe)
					if err != nil {
						return nil, err
					}
				}
			}
			var prior config.Host
			if index >= 0 {
				prior = matchingHosts[index]
				claimedMatching[index] = true
				matchingHosts[index].DiscoveryParent = -1 // Exclude this instance from subsequent rows.
				prototype.Host.DiscoveryIdentity = config.HostIdentity(prior)
			} else {
				// A name can be reused after a rename. Anchor a new instance to
				// its durable input, rather than aliasing an older host's name.
				prototype.Host.DiscoveryIdentity = "lld/" + stable(strconv.FormatInt(inputID, 10), config.HostIdentity(*h), strconv.FormatInt(rule.ID, 10), prototype.ID, name)
			}
			child, err := config.InstantiateHost(prototype, macros)
			if err != nil {
				var conflict *config.TemplateLinkConflict
				if !errors.As(err, &conflict) {
					return nil, err
				}
				diagnostics.add(err.Error())
				// Native LLD unlinks obsolete templates before trying new links.
				// If linking fails, only the intersection remains on an existing
				// host; a newly created host remains without template items.
				var retained []string
				if index >= 0 {
					for _, name := range prototype.Host.Templates {
						for _, old := range prior.Templates {
							if name == old {
								retained = append(retained, name)
								break
							}
						}
					}
				}
				prototype.Host.Templates = retained
				child, err = config.InstantiateHost(prototype, macros)
				if err != nil {
					return nil, err
				}
			}
			child.DiscoveryOwner = h.Name
			child.DiscoveryParent = rule.ID
			child.DiscoveryPrototype = prototype.ID
			definition := prototype.Host
			child.DiscoveryDefinition = &definition
			child.DiscoveryMacros = map[string]string{}
			for key, value := range macros {
				child.DiscoveryMacros[key] = value
			}
			size, err := lldWireSize(&child)
			if err != nil {
				return nil, err
			}
			d.bytes += size
			if len(d.Hosts) >= 10000 || d.bytes > 32<<20 {
				return nil, fmt.Errorf("LLD host expansion limit exceeded")
			}
			d.Hosts = append(d.Hosts, child)
			needsRow := func(it config.Item) bool { return it.Mode == "nested" && (config.Active(it.Enabled) || it.DiscoveryDisabled) }
			if slices.ContainsFunc(child.Items, needsRow) || slices.ContainsFunc(prior.Items, needsRow) {
				raw, err := rowJSON()
				if err != nil {
					return nil, err
				}
				hostRows[config.HostIdentity(child)] = nestedRow{raw, rawRowBytes}
			}
		}

	}
	// Only same-rule identities and occupants of a requested name can
	// participate in this rename set. Preserve their original relative order.
	if len(d.Hosts) == 0 {
		return d, nil
	}
	names := make(map[string]bool, len(d.Hosts))
	for _, child := range d.Hosts {
		names[child.Name] = true
	}
	var relevant []config.Host
	for i := range existing {
		old := &existing[i]
		if names[old.Name] || old.DiscoveryOwner == h.Name && old.DiscoveryParent == rule.ID {
			relevant = append(relevant, *old)
		}
	}
	updates, errs := config.ReconcileDiscoveredHosts(relevant, d.Hosts)
	for _, err := range errs {
		diagnostics.add(err.Error())
	}
	d.Hosts = nil
	for _, update := range updates {
		child := update.Host
		d.Hosts = append(d.Hosts, child)
		for _, item := range child.Items {
			if item.Mode == "nested" && config.Active(item.Enabled) && config.Active(child.Enabled) {
				row := hostRows[config.HostIdentity(child)]
				if err := appendNested(child.Name, item.Key, row.text, row.size); err != nil {
					return nil, err
				}
			}
		}
	}
	return d, nil
}

func validateDiscovered(snap *config.Snapshot, d *store.DiscoveryResult) (*config.Snapshot, error) {
	if len(d.Items)+len(d.Triggers)+len(d.Hosts) == 0 {
		return snap, nil
	}
	candidate := *snap
	candidate.Hosts = append([]config.Host(nil), snap.Hosts...)
	changed := false
	for hi := range candidate.Hosts {
		h := &candidate.Hosts[hi]
		if h.Name != d.Host {
			continue
		}
		h.Items = append([]config.Item(nil), h.Items...)
		h.Triggers = append([]config.Trigger(nil), h.Triggers...)
		var items *config.DiscoveredItems
		if len(d.Items) != 0 {
			items = config.IndexDiscoveredItems(h.Items)
		}
		for _, it := range d.Items {
			index, err := items.Match(it)
			if err != nil {
				return nil, err
			}
			if items.Collides(it.Key, index) {
				return nil, fmt.Errorf("discovered item collides with key %s", it.Key)
			}
			if index < 0 {
				items.ReplaceKey("", it.Key, len(h.Items))
				h.Items = append(h.Items, it)
				changed = true
			} else {
				prior := h.Items[index]
				items.ReplaceKey(prior.Key, it.Key, index)
				it.ID, it.DiscoverySeen = prior.ID, prior.DiscoverySeen
				if !reflect.DeepEqual(prior, it) {
					h.Items[index] = it
					changed = true
				}
			}
		}
		triggerIndex := make(map[string]int, len(h.Triggers))
		for i, old := range h.Triggers {
			triggerIndex[old.ID] = i
		}
		for _, tr := range d.Triggers {
			if i, found := triggerIndex[tr.ID]; found {
				prior := h.Triggers[i]
				if prior.DiscoveryParent != d.Rule.ID {
					return nil, fmt.Errorf("discovered trigger identity collision")
				}
				tr.Enabled = config.RediscoveredEnabled(prior.Enabled, prior.DiscoveryDisabled)
				tr.ManualEnabled = prior.ManualEnabled
				tr.DiscoveryDisabled = false
				if !reflect.DeepEqual(prior, tr) {
					h.Triggers[i] = tr
					changed = true
				}
			} else {
				triggerIndex[tr.ID] = len(h.Triggers)
				h.Triggers = append(h.Triggers, tr)
				changed = true
			}
		}
	}
	prior := map[string]int{}
	if len(d.Hosts) > 0 {
		for i, h := range snap.Hosts {
			prior[config.HostIdentity(h)] = i
		}
	}
	renames := map[string]string{}
	updated := map[string]bool{}
	for _, child := range d.Hosts {
		index, found := prior[config.HostIdentity(child)]
		updated[config.HostIdentity(child)] = true
		if !found {
			candidate.Hosts = append(candidate.Hosts, child)
			changed = true
		} else {
			previous := candidate.Hosts[index]
			if previous.Name != child.Name {
				renames[previous.Name] = child.Name
			}
			if !reflect.DeepEqual(previous, child) {
				candidate.Hosts[index] = child
				changed = true
			}
		}
	}
	if !changed {
		return snap, nil
	}
	if len(renames) > 0 {
		for i := range candidate.Hosts {
			if !updated[config.HostIdentity(candidate.Hosts[i])] {
				candidate.Hosts[i] = config.CloneHost(candidate.Hosts[i])
				config.RebindHostReferences(candidate.Hosts[i:i+1], renames)
			}
		}
	}

	if _, err := buildPlan(&candidate); err != nil {
		return nil, fmt.Errorf("invalid discovered graph: %w", err)
	}
	return &candidate, nil
}

func discoveryTriggerRefs(expression string) ([]string, error) {
	tree, err := parseExpression(expression)
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	var walk func(*expr)
	walk = func(x *expr) {
		if x == nil {
			return
		}
		if len(x.args) > 0 {
			refs[x.args[0]] = true
		}
		walk(x.left)
		walk(x.right)
		for _, value := range x.values {
			walk(value)
		}
	}
	walk(tree)
	var keys []string
	for key := range refs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func discoveryTriggerBindings(refs []string, host string, items map[string]int64) string {
	var binding []string
	for _, ref := range refs {
		parts := strings.SplitN(strings.TrimPrefix(ref, "/"), "/", 2)
		bound := ref
		if len(parts) == 2 && (parts[0] == "" || parts[0] == host) {
			if id := items[parts[1]]; id != 0 {
				bound = "item:" + strconv.FormatInt(id, 10)
			}
		}
		binding = append(binding, bound)
	}
	sort.Strings(binding)
	return strings.Join(binding, "\x00")
}
