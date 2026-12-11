package config

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type apiObjectBinding struct {
	definition string
	native     string
	policy     *apiHostPolicy
	prototypes *apiPrototypeBindings
}

func nativeObjectID(binding, source, kind string) string {
	if binding != "" {
		return binding
	}
	if _, rest, ok := strings.Cut(strings.TrimPrefix(source, "api:"), ":"); strings.HasPrefix(source, "api:") && ok && strings.HasPrefix(rest, kind+":") {
		return source
	}
	return ""
}

func itemNativeID(it Item) string {
	if it.Discovery != nil {
		return nativeObjectID(it.APISourceID, it.SourceID, "discovery")
	}
	return nativeObjectID(it.APISourceID, it.SourceID, "item")
}

// StreamItemID returns the source server ID, never a proxy-assigned item ID.
func StreamItemID(it Item) uint64 {
	scope := strings.Split(itemNativeID(it), ":")
	if len(scope) != 4 || scope[0] != "api" || scope[2] != "item" {
		return 0
	}
	id, err := strconv.ParseUint(scope[3], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func bindAPIItemIDs(ctx context.Context, base *Config, client *apiClient, hostIDs map[string]string, effective []Host, endpoint string) error {
	wanted := map[string]map[string]Item{}
	hosts := map[string]*Host{}
	var ids []string
	remaining := 0
	for hi := range base.Hosts {
		h := &base.Hosts[hi]
		id := hostIDs[h.Name]
		for _, it := range effective[hi].Items {
			if it.Discovery != nil {
				continue
			}
			if wanted[id] == nil {
				wanted[id] = map[string]Item{}
				hosts[id] = h
				ids = append(ids, id)
			}
			wanted[id][it.Key] = it
			remaining++
		}
	}
	if remaining == 0 {
		return nil
	}
	sort.Strings(ids)
	var values []struct {
		ID                             string `json:"itemid"`
		Host                           string `json:"hostid"`
		Key                            string `json:"key_"`
		Template                       string `json:"templateid"`
		Status, Delay, History, Trends string
	}
	if err := getAPI(ctx, client, "item.get", map[string]any{"hostids": ids, "filter": map[string]any{"flags": 0}, "output": []string{"itemid", "hostid", "key_", "templateid", "status", "delay", "history", "trends"}}, &values); err != nil {
		return err
	}
	seen := map[string]bool{}
	seenKeys := map[string]bool{}
	directItems := make(map[*Host]map[string]*Item, len(hosts))
	for _, h := range hosts {
		idx := make(map[string]*Item, len(h.Items))
		for i := range h.Items {
			if h.Items[i].SourceID == "" {
				if _, exists := idx[h.Items[i].Key]; !exists {
					idx[h.Items[i].Key] = &h.Items[i]
				}
			}
		}
		directItems[h] = idx
	}
	scope := "api:" + digest([]byte(endpoint))[:16] + ":item:"
	for _, v := range values {
		key := v.Host + "\x00" + v.Key
		if seenKeys[key] {
			return fmt.Errorf("duplicate API item key")
		}
		seenKeys[key] = true
		set, ok := wanted[v.Host]
		if !ok {
			return fmt.Errorf("unexpected API item owner")
		}
		it, ok := set[v.Key]
		if !ok {
			continue
		}
		if v.ID == "" || seen[v.ID] {
			return fmt.Errorf("duplicate or invalid API item identity")
		}
		seen[v.ID] = true
		h := hosts[v.Host]
		if h.apiItems == nil {
			h.apiItems = map[string]apiObjectBinding{}
		}
		source := scope + v.ID
		// Keep the existing direct-item declaration identity for local overlays.
		if direct := directItems[h][it.Key]; direct != nil && direct.SourceID == "" {
			direct.SourceID = source
			it.SourceID = source
		}
		binding := apiObjectBinding{definition: it.SourceID, native: source}
		if v.Template != "" && v.Template != "0" {
			p := apiHostPolicy{source: Source{Kind: "api", Name: "zabbix_api", Version: client.version}}
			if err := p.setEnabled(v.Status, it.Enabled); err != nil {
				return fmt.Errorf("host %s: invalid inherited item status: %w", h.Name, err)
			}
			p.delay = changedAPIValue(v.Delay, it.Delay)
			p.history = changedAPIValue(v.History, it.History)
			if it.ValueType == "float" || it.ValueType == "uint" {
				p.trends = changedAPIValue(v.Trends, it.Trends)
			}
			if p.enabled != nil || p.delay != "" || p.history != "" || p.trends != "" {
				binding.policy = &p
			}
		}
		h.apiItems[v.Key] = binding
		delete(set, v.Key)
		remaining--
	}
	if remaining != 0 {
		return fmt.Errorf("incomplete API item identity selection")
	}
	return nil
}

// Exported host definitions omit direct prototype UUIDs and the host policy
// for inherited rules. Read both from the same selected discovery-rule set.
func bindAPIPrototypeIDs(ctx context.Context, base *Config, client *apiClient, hostIDs, idToHost map[string]string, effective []Host, endpoint string) error {
	type expectedRule struct {
		item      *Item
		host      *Host
		inherited bool
	}
	wanted := map[string]map[string]expectedRule{}
	count := 0
	for hi := range base.Hosts {
		h := &base.Hosts[hi]
		direct := map[string]*Item{}
		for i := range h.Items {
			direct[h.Items[i].Key] = &h.Items[i]
		}
		id := hostIDs[h.Name]
		for i := range effective[hi].Items {
			it := &effective[hi].Items[i]
			if it.Discovery == nil {
				continue
			}
			declared := direct[it.Key]
			if declared != nil && (declared.Discovery == nil || declared.SourceID != "") {
				continue
			}
			if wanted[id] == nil {
				wanted[id] = map[string]expectedRule{}
			}
			target := expectedRule{item: it, host: h, inherited: declared == nil}
			if declared != nil {
				target.item = declared
			}
			wanted[id][it.Key] = target
			count++
		}
	}
	if count == 0 {
		return nil
	}
	var hosts []string
	for id := range wanted {
		hosts = append(hosts, id)
	}
	sort.Strings(hosts)
	fields := []string{"itemid", "hostid", "key_", "templateid", "status", "delay", "lifetime"}
	if strings.HasPrefix(client.version, "7.") {
		fields = append(fields, "lifetime_type", "enabled_lifetime", "enabled_lifetime_type")
	}
	query := map[string]any{"hostids": hosts, "output": fields, "selectFilter": "extend"}
	nested := strings.HasPrefix(client.version, "7.4.")
	if nested {
		query["filter"] = map[string]int{"flags": 1}
	}
	var rules []apiDiscoveryRule
	if err := getAPI(ctx, client, "discoveryrule.get", query, &rules); err != nil {
		return err
	}
	byRule := map[string]expectedRule{}
	seenIDs := map[string]bool{}
	seenKeys := map[string]bool{}
	var ids []string
	scope := "api:" + digest([]byte(endpoint))[:16] + ":"
	for _, r := range rules {
		set, ok := wanted[r.Host]
		if !ok {
			return fmt.Errorf("unexpected discovery owner in API identity selection")
		}
		target, found := set[r.Key]
		key := r.Host + "\x00" + r.Key
		if seenKeys[key] {
			return fmt.Errorf("duplicate API discovery key")
		}
		if !found {
			continue
		}
		seenKeys[key] = true
		if r.ID == "" || seenIDs[r.ID] {
			return fmt.Errorf("duplicate or invalid API discovery identity")
		}
		seenIDs[r.ID] = true
		delete(set, r.Key)
		count--
		if target.inherited {
			if r.Template == "" || r.Template == "0" {
				return fmt.Errorf("host %s: inherited LLD rule differs between API and export", target.host.Name)
			}
			if err := r.bindPolicy(target.host, *target.item, client.version); err != nil {
				return fmt.Errorf("host %s: %w", target.host.Name, err)
			}
		} else {
			target.item.SourceID = scope + "discovery:" + r.ID
		}
		if target.host.apiItems == nil {
			target.host.apiItems = map[string]apiObjectBinding{}
		}
		binding := target.host.apiItems[target.item.Key]
		binding.definition = target.item.SourceID
		binding.native = scope + "discovery:" + r.ID
		binding.prototypes = &apiPrototypeBindings{}
		target.host.apiItems[target.item.Key] = binding
		byRule[r.ID] = target
		ids = append(ids, r.ID)
	}
	if count != 0 {
		return fmt.Errorf("incomplete API discovery identity selection")
	}
	targets := make(map[string]apiPrototypeTarget, len(byRule))
	for id, target := range byRule {
		targets[id] = apiPrototypeTarget{
			host: target.host, rule: target.item.Discovery, bindings: target.host.apiItems[target.item.Key].prototypes,
			inherited: target.inherited, owner: hostIDs[target.host.Name],
		}
	}
	sort.Strings(ids)
	if nested {
		var err error
		ids, err = bindAPINestedRules(ctx, client, hosts, ids, targets, scope)
		if err != nil {
			return err
		}
	}
	return readAPIPrototypes(ctx, client, idToHost, ids, targets, scope)
}

type apiTriggerIdentity struct {
	ID         string `json:"triggerid"`
	Name       string `json:"description"`
	Expression string `json:"expression"`
	Recovery   string `json:"recovery_expression"`
	Template   string `json:"templateid"`
	Status     string `json:"status"`
	apiPrototypeParents
	Functions []struct {
		ID         string `json:"functionid"`
		ItemID     string `json:"itemid"`
		Name       string `json:"name"`
		LegacyName string `json:"function"`
		Parameter  string `json:"parameter"`
	} `json:"functions"`
	Items []struct {
		ID     string `json:"itemid"`
		HostID string `json:"hostid"`
		Key    string `json:"key_"`
	} `json:"items"`
	Hosts []struct {
		ID string `json:"hostid"`
	} `json:"hosts"`
}

func bindAPITriggers(ctx context.Context, base *Config, client *apiClient, hostIDs, idToHost map[string]string, effective []Host, endpoint string) error {
	wanted := map[string]Trigger{}
	owners := map[string]*Host{}
	for hi := range base.Hosts {
		h := &base.Hosts[hi]
		for _, t := range effective[hi].Triggers {
			key := hostIDs[h.Name] + "\x00" + triggerReference(t.Name, t.Expression, t.Recovery)
			if _, exists := wanted[key]; exists {
				return fmt.Errorf("duplicate API trigger definition")
			}
			wanted[key] = t
			owners[hostIDs[h.Name]] = h
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	var hosts []string
	for id := range owners {
		hosts = append(hosts, id)
	}
	sort.Strings(hosts)
	var values []apiTriggerIdentity
	if err := getAPI(ctx, client, "trigger.get", map[string]any{"hostids": hosts, "filter": map[string]any{"flags": 0}, "output": []string{"triggerid", "description", "expression", "recovery_expression", "templateid", "status"}, "selectFunctions": "extend", "selectItems": []string{"itemid", "hostid", "key_"}, "selectHosts": []string{"hostid"}}, &values, func(row apiTriggerIdentity) string { return row.ID }); err != nil {
		return err
	}
	seen := map[string]bool{}
	directTriggers := make(map[*Host]map[string]*Trigger, len(owners))
	for _, h := range owners {
		idx := make(map[string]*Trigger, len(h.Triggers))
		for i := range h.Triggers {
			t := &h.Triggers[i]
			if t.SourceID == "" {
				tref := triggerReference(t.Name, t.Expression, t.Recovery)
				if _, exists := idx[tref]; !exists {
					idx[tref] = t
				}
			}
		}
		directTriggers[h] = idx
	}
	scope := "api:" + digest([]byte(endpoint))[:16] + ":trigger:"
	for _, value := range values {
		if err := value.expand(idToHost); err != nil {
			return err
		}
		ref := triggerReference(value.Name, value.Expression, value.Recovery)
		for _, host := range value.Hosts {
			key := host.ID + "\x00" + ref
			target, ok := wanted[key]
			if !ok {
				if seen[key] {
					return fmt.Errorf("duplicate API trigger identity")
				}
				continue
			}
			if value.ID == "" {
				return fmt.Errorf("invalid API trigger identity")
			}
			h := owners[host.ID]
			if h.apiTriggers == nil {
				h.apiTriggers = map[string]apiObjectBinding{}
			}
			source := scope + value.ID
			if direct := directTriggers[h][ref]; direct != nil && direct.SourceID == "" {
				direct.SourceID, direct.ID = source, source
				target = *direct
			}
			binding := apiObjectBinding{definition: target.SourceID, native: source}
			if value.Template != "" && value.Template != "0" {
				p := apiHostPolicy{source: Source{Kind: "api", Name: "zabbix_api", Version: client.version}}
				if err := p.setEnabled(value.Status, target.Enabled); err != nil {
					return fmt.Errorf("host %s: invalid inherited trigger status: %w", h.Name, err)
				}
				if p.enabled != nil {
					binding.policy = &p
				}
			}
			h.apiTriggers[triggerBindingKey(target)] = binding
			seen[key] = true
			delete(wanted, key)
		}
	}
	if len(wanted) > 0 {
		return fmt.Errorf("incomplete API trigger identity selection")
	}
	return nil
}

func triggerBindingKey(t Trigger) string {
	if t.ID != "" {
		return t.ID
	}
	return triggerReference(t.Name, t.Expression, t.Recovery)
}

// Keep the runtime identity when a native ID is first enriched without a
// declaration change, and on every later sync using that native source ID.
func bindPrototypeRuntimeIDs(previous Item, next *Item) error {
	if previous.Discovery == nil || next.Discovery == nil {
		return nil
	}
	for i := range next.Discovery.Hosts {
		after := &next.Discovery.Hosts[i]
		matched := false
		for j := range previous.Discovery.Hosts {
			before := &previous.Discovery.Hosts[j]
			if after.SourceID != "" && before.SourceID == after.SourceID ||
				before.ID == after.ID && (before.SourceID == "" || after.SourceID == "") {
				after.ID = before.ID
				if after.SourceID == "" {
					after.SourceID = before.SourceID
				}
				matched = true
				break
			}
		}
		if native := nativeObjectID("", after.SourceID, "host-prototype"); !matched && native != "" {
			// A new API prototype must not reuse an exported ID based on its name.
			after.ID = native
		}
	}
	for i := range next.Discovery.Prototypes {
		after := &next.Discovery.Prototypes[i]
		matched := false
		for j := range previous.Discovery.Prototypes {
			before := &previous.Discovery.Prototypes[j]
			prior := nativeObjectID(before.APISourceID, before.SourceID, "item-prototype")
			native := nativeObjectID(after.APISourceID, after.SourceID, "item-prototype")
			if prior != "" && native != "" && prior != native {
				continue
			}
			if prior != "" && prior == native && before.SourceID != "" {
				after.SourceID = before.SourceID
			}
			if after.SourceID != "" && before.SourceID == "" && (before.Key == after.Key || after.PreviousKey != "" && before.Key == after.PreviousKey) {
				before.SourceID = after.SourceID
			}
			if before.SourceID != "" && before.SourceID == after.SourceID ||
				before.SourceID == "" && after.SourceID == "" && (before.Key == after.Key || after.PreviousKey != "" && before.Key == after.PreviousKey) {
				if err := bindPrototypeRuntimeIDs(*before, after); err != nil {
					return err
				}
				matched = true
				break
			}
		}
		if after.PreviousKey != "" && !matched {
			return fmt.Errorf("item prototype %s: previous_key %s does not identify an existing prototype", after.Key, after.PreviousKey)
		}
	}
	for i := range next.Discovery.Triggers {
		after := &next.Discovery.Triggers[i]
		native := nativeObjectID(after.APISourceID, after.SourceID, "trigger-prototype")
		matched := false
		for j := range previous.Discovery.Triggers {
			before := &previous.Discovery.Triggers[j]
			prior := nativeObjectID(before.APISourceID, before.SourceID, "trigger-prototype")
			if prior != "" && native != "" && prior != native {
				continue
			}
			if prior != "" && prior == native && before.SourceID != "" {
				after.SourceID = before.SourceID
			}
			if after.SourceID != "" && (before.SourceID == after.SourceID || before.SourceID == "" && before.Name == after.Name && before.Expression == after.Expression && before.Recovery == after.Recovery) {
				if before.SourceID == "" && before.ID != "" {
					after.SourceID = before.ID
				}
				after.ID = before.ID
				if after.APISourceID == "" {
					after.APISourceID = prior
				}
				matched = true
				break
			}
		}
		if !matched && native != "" {
			// Use the native identity for replacements even if the same UUID
			// was used by a previous generation of this prototype.
			after.ID, after.SourceID = native, native
		}
	}
	return nil
}

func TriggerPrototypeIdentity(t Trigger) string {
	if t.SourceID != "" {
		return t.SourceID
	}
	return t.ID
}

func bindLocalItemMigrations(it *Item) {
	if it.SourceID == "" && it.PreviousKey != "" {
		it.SourceID = "local-item:" + digest([]byte(it.PreviousKey))[:32]
	}
	if it.Discovery != nil {
		for i := range it.Discovery.Prototypes {
			bindLocalItemMigrations(&it.Discovery.Prototypes[i])
		}
	}
}

// expandExpression also expands user macros on some Server versions. Rebuild
// only the function-ID placeholders so exported macro definitions stay intact.
func (t *apiTriggerIdentity) expand(idToHost map[string]string) error {
	items := map[string]string{}
	for _, item := range t.Items {
		if host := idToHost[item.HostID]; host != "" {
			items[item.ID] = "/" + host + "/" + item.Key
		}
	}
	functions := map[string]string{}
	for _, f := range t.Functions {
		query := items[f.ItemID]
		if query == "" {
			return fmt.Errorf("incomplete API trigger item reference selection")
		}
		name := f.Name
		if name == "" {
			name = f.LegacyName
		}
		if name == "" {
			return fmt.Errorf("incomplete API trigger function selection")
		}
		functions[f.ID] = name + "(" + strings.Replace(f.Parameter, "$", query, 1) + ")"
	}
	rewrite := func(value string) (string, error) {
		var out strings.Builder
		quote := false
		for i := 0; i < len(value); {
			ch := value[i]
			if ch == '\\' && quote && i+1 < len(value) {
				out.WriteString(value[i : i+2])
				i += 2
				continue
			}
			if ch == '"' {
				quote = !quote
			}
			if !quote && ch == '{' {
				if end := strings.IndexByte(value[i+1:], '}'); end >= 0 {
					end += i + 1
					id := value[i+1 : end]
					if expression, exists := functions[id]; exists {
						out.WriteString(expression)
						i = end + 1
						continue
					}
				}
			}
			out.WriteByte(ch)
			i++
		}
		return out.String(), nil
	}
	var err error
	t.Expression, err = rewrite(t.Expression)
	if err != nil {
		return err
	}
	t.Recovery, err = rewrite(t.Recovery)
	return err
}
