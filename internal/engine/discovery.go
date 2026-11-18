package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func discover(h *config.Host, rule config.Item, value string, clock int64, existing []config.Host, inputID int64) (*store.DiscoveryResult, error) {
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
	d := &store.DiscoveryResult{Host: h.Name, Rule: rule}
	seen := map[string]bool{}
	seenTriggers := map[string]bool{}
	hostRows := map[string]string{}
	var matchingHosts []config.Host
	if len(rule.Discovery.Hosts) > 0 {
		for _, prior := range existing {
			if prior.DiscoveryOwner == h.Name && prior.DiscoveryParent == rule.ID {
				matchingHosts = append(matchingHosts, prior)
			}
		}
	}
	priorIDs, discoveredIDs := map[string]int64{}, map[string]int64{}
	for _, item := range h.Items {
		priorIDs[item.Key] = item.ID
	}
	priorTriggers := map[string]string{}
	for _, tr := range h.Triggers {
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
	expandedBytes := 0
	if len(rows) > 10000 {
		return nil, fmt.Errorf("LLD row limit exceeded")
	}
	for _, row := range rows {
		macros := map[string]string{}
		for key, value := range rule.Discovery.Context {
			macros[key] = value
		}
		for k, v := range row {
			if strings.HasPrefix(k, "{#") && strings.HasSuffix(k, "}") {
				switch v.(type) {
				case string, json.Number, bool:
					macros[k] = fmt.Sprint(v)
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
		rowJSON := func() string {
			if rawRow == "" {
				data, _ := json.Marshal(row)
				rawRow = string(data)
			}
			return rawRow
		}
		for macro, path := range rule.Discovery.MacroPaths {
			path, err := config.ExpandLLD(path, rule.Discovery.Context, true, h.SemanticsVersion)
			if err != nil {
				return nil, err
			}
			v, e := jsonPath(rowJSON(), path)
			if e == nil {
				macros[macro] = v
			}
		}
		for _, value := range macros {
			if len(value) > 65536 {
				return nil, fmt.Errorf("LLD macro value exceeds 64 KiB")
			}
		}
		allowed, e := discoveryFilter(h, rule.Discovery.Filter, macros)
		if e != nil {
			var unknown *lldFilterUnknown
			if errors.As(e, &unknown) {
				d.Errors = append(d.Errors, e.Error())
				continue
			}
			return nil, e
		}
		if !allowed {
			continue
		}
		ops, warnings, err := rowOverrides(h, rule.Discovery, macros)
		if err != nil {
			return nil, err
		}
		d.Errors = append(d.Errors, warnings...)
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

		suppressed := map[string]bool{}
		rowStart := len(d.Items)
		for _, prototype := range rule.Discovery.Prototypes {
			b, _ := json.Marshal(prototype)
			var it config.Item
			json.Unmarshal(b, &it)

			it.DiscoveryKey = prototype.Key
			it.DiscoveryMacros = macros
			it.DiscoveryParent = rule.ID
			it.Name = replace(it.Name)
			if err := overrideItem(&it, ops); err != nil {
				return nil, err
			}
			if !config.Active(it.Discover) {
				suppressed[replace(it.Key)] = true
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

			if strings.Contains(it.Key, "{#") || strings.Contains(it.Key, "{$") {
				return nil, fmt.Errorf("unresolved LLD key %s", it.Key)
			}
			if seen[it.Key] {
				d.Errors = append(d.Errors, fmt.Sprintf("Cannot create item %q: item with the same key already exists", it.Key))
				suppressed[it.Key] = true
				continue
			}
			index, err := config.DiscoveredItemIndex(h.Items, it)
			if err != nil {
				return nil, err
			}
			collision := false
			for i, old := range h.Items {
				if old.Key == it.Key && i != index {
					collision = true
					break
				}
			}
			if collision {
				d.Errors = append(d.Errors, fmt.Sprintf("Cannot create item %q: item with the same key already exists", it.Key))
				suppressed[it.Key] = true
				continue
			}
			if index >= 0 {
				prior := h.Items[index]
				it.ID = prior.ID
				it.Enabled = config.RediscoveredEnabled(prior.Enabled, prior.DiscoveryDisabled)
				it.ManualEnabled = prior.ManualEnabled
			}
			seen[it.Key] = true
			if err := config.ExpandItem(&it, h.Macros, h.Name); err != nil {
				return nil, err
			}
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
			encoded, err := json.Marshal(it)
			if err != nil {
				return nil, err
			}
			expandedBytes += len(encoded)
			if len(encoded) > 1<<20 || expandedBytes > 32<<20 || len(d.Items) >= 10000 {
				return nil, fmt.Errorf("LLD expansion resource limit exceeded")
			}
			it.DiscoveryParent = rule.ID
			it.DiscoverySeen = clock
			d.Items = append(d.Items, it)
			discoveredIDs[it.Key] = it.ID
			if it.Mode == "nested" && config.Active(it.Enabled) {
				d.Nested = append(d.Nested, store.NestedInput{Host: h.Name, Key: it.Key, Value: rowJSON(), Clock: clock})
			}
		}
		// Export order need not put masters before dependents. A colliding or
		// suppressed master must not redirect a dependent to an unrelated item.
		for changed := true; changed; {
			changed = false
			kept := d.Items[:rowStart]
			for _, it := range d.Items[rowStart:] {
				if it.Mode == "dependent" && suppressed[it.Master] {
					suppressed[it.Key] = true
					changed = true
					continue
				}
				kept = append(kept, it)
			}
			d.Items = kept
		}
		var rowTriggers []config.Trigger
		for _, proto := range rule.Discovery.Triggers {
			b, _ := json.Marshal(proto)
			var tr config.Trigger
			json.Unmarshal(b, &tr)
			tr.Name = replace(tr.Name)
			tr.EventName = replace(tr.EventName)
			if err := overrideTrigger(&tr, ops); err != nil {
				return nil, err
			}
			if !config.Active(tr.Discover) {
				continue
			}
			tr.Expression = replace(tr.Expression)
			tr.Recovery = replace(tr.Recovery)
			for i, v := range tr.Dependencies {
				tr.Dependencies[i] = replace(v)
			}
			tr.Tags, _ = tr.Tags.Expand(func(value string) (string, error) { return replace(value), expansionError })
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
			tree, err := parseExpression(tr.Expression)
			if err != nil {
				return nil, err
			}
			// Identity follows the prototype and concrete referenced keys, not thresholds
			// or descriptive row attributes that may change on the next discovery.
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
			}
			walk(tree)
			skip := false
			for ref := range refs {
				if strings.HasPrefix(ref, "/") {
					parts := strings.SplitN(ref[1:], "/", 2)
					if len(parts) == 2 && (parts[0] == "" || parts[0] == h.Name) && suppressed[parts[1]] {
						skip = true
					}
				}
			}
			if skip {
				continue
			}
			var keys []string
			for k := range refs {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			tr.ID = stable("lld-trigger", config.HostIdentity(*h), strconv.FormatInt(rule.ID, 10), proto.ID,
				strings.Join(keys, "\x00"), strconv.FormatInt(inputID, 10))
			tr.DiscoveryPrototype = config.TriggerPrototypeIdentity(proto)
			// Existing item IDs survive a prototype key edit. Use those bindings
			// to keep the trigger and open problem attached to the same objects.
			binding := discoveryTriggerBindings(keys, h.Name, discoveredIDs)
			if id := priorTriggers[config.TriggerPrototypeIdentity(proto)+"\x00"+binding]; id != "" {
				tr.ID = id
				for _, old := range h.Triggers {
					if old.ID == id {
						tr.Enabled = config.RediscoveredEnabled(old.Enabled, old.DiscoveryDisabled)
						tr.ManualEnabled = old.ManualEnabled
						break
					}
				}
			}
			if seenTriggers[tr.ID] {
				return nil, fmt.Errorf("duplicate discovered trigger identity %s", tr.Name)
			}
			seenTriggers[tr.ID] = true
			tr.DiscoveryParent = rule.ID
			encoded, _ := json.Marshal(tr)
			expandedBytes += len(encoded)
			if len(rowTriggers)+len(d.Triggers) >= 10000 || expandedBytes > 32<<20 {
				return nil, fmt.Errorf("LLD trigger expansion resource limit exceeded")
			}
			rowTriggers = append(rowTriggers, tr)
		}
		for i := range rowTriggers {
			for j, dep := range rowTriggers[i].Dependencies {
				for k, proto := range rule.Discovery.Triggers {
					if dep == proto.ID {
						for _, candidate := range rowTriggers {
							if candidate.Expression == replace(rule.Discovery.Triggers[k].Expression) {
								rowTriggers[i].Dependencies[j] = candidate.ID
							}
						}
					}
				}
			}
		}
		d.Triggers = append(d.Triggers, rowTriggers...)
		for _, prototype := range rule.Discovery.Hosts {
			name := strings.TrimSpace(replace(prototype.Host.Name))
			if err := overrideHost(&prototype, ops, name); err != nil {
				return nil, err
			}
			if !config.Active(prototype.Discover) {
				continue
			}
			index, err := config.DiscoveredHostIndex(matchingHosts, config.Host{Name: name, DiscoveryOwner: h.Name, DiscoveryParent: rule.ID, DiscoveryPrototype: prototype.ID, DiscoveryMacros: macros})
			if err != nil {
				return nil, err
			}
			var prior config.Host
			if index >= 0 {
				prior = matchingHosts[index]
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
				d.Errors = append(d.Errors, err.Error())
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
			encoded, _ := json.Marshal(child)
			expandedBytes += len(encoded)
			if len(d.Hosts) >= 10000 || expandedBytes > 32<<20 {
				return nil, fmt.Errorf("LLD host expansion limit exceeded")
			}
			d.Hosts = append(d.Hosts, child)
			hostRows[config.HostIdentity(child)] = rowJSON()
		}

	}
	updates, errs := config.ReconcileDiscoveredHosts(existing, d.Hosts)
	for _, err := range errs {
		d.Errors = append(d.Errors, err.Error())
	}
	d.Hosts = nil
	for _, update := range updates {
		child := update.Host
		d.Hosts = append(d.Hosts, child)
		for _, item := range child.Items {
			if item.Mode == "nested" && config.Active(item.Enabled) && config.Active(child.Enabled) {
				d.Nested = append(d.Nested, store.NestedInput{Host: child.Name, Key: item.Key, Value: hostRows[config.HostIdentity(child)], Clock: clock})
			}
		}
	}
	return d, nil
}

func validateDiscovered(snap *config.Snapshot, d *store.DiscoveryResult) (*config.Snapshot, error) {
	b, _ := json.Marshal(snap)
	var candidate config.Snapshot
	if err := json.Unmarshal(b, &candidate); err != nil {
		return nil, err
	}
	for hi := range candidate.Hosts {
		h := &candidate.Hosts[hi]
		if h.Name != d.Host {
			continue
		}
		for _, it := range d.Items {
			index, err := config.DiscoveredItemIndex(h.Items, it)
			if err != nil {
				return nil, err
			}
			for i, old := range h.Items {
				if old.Key == it.Key && i != index {
					return nil, fmt.Errorf("discovered item collides with key %s", it.Key)
				}
			}
			if index < 0 {
				h.Items = append(h.Items, it)
			} else {
				it.ID = h.Items[index].ID
				h.Items[index] = it
			}
		}
		for _, tr := range d.Triggers {
			found := false
			for i, old := range h.Triggers {
				if old.ID == tr.ID {
					if old.DiscoveryParent != d.Rule.ID {
						return nil, fmt.Errorf("discovered trigger identity collision")
					}
					h.Triggers[i] = tr
					found = true
					break
				}
			}
			if !found {
				h.Triggers = append(h.Triggers, tr)
			}
		}
	}
	updates, errs := config.ReconcileDiscoveredHosts(candidate.Hosts, d.Hosts)
	for _, err := range errs {
		d.Errors = append(d.Errors, err.Error())
	}
	d.Hosts = nil
	renames := map[string]string{}
	created := map[string]bool{}
	for _, update := range updates {
		if update.Index < 0 {
			created[config.HostIdentity(update.Host)] = true
			candidate.Hosts = append(candidate.Hosts, update.Host)
		} else {
			renames[candidate.Hosts[update.Index].Name] = update.Host.Name
			candidate.Hosts[update.Index] = update.Host
		}
		d.Hosts = append(d.Hosts, update.Host)
	}
	for i := range candidate.Hosts {
		if !created[config.HostIdentity(candidate.Hosts[i])] {
			config.RebindHostReferences(candidate.Hosts[i:i+1], renames)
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
