package config

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type apiPrototypeBindings struct {
	items, triggers, hosts map[string]apiObjectBinding
	extraItems             []Item
	extraTriggers          []Trigger
	extraHosts             []HostPrototype
}

type apiPrototypeTarget struct {
	host      *Host
	rule      *Discovery
	bindings  *apiPrototypeBindings
	inherited bool
	owner     string
}

type apiItemPrototype struct {
	ID                                                                           string `json:"itemid"`
	Key                                                                          string `json:"key_"`
	Template                                                                     string `json:"templateid"`
	Master                                                                       string `json:"master_itemid"`
	Interface                                                                    string `json:"interfaceid"`
	ValueMap                                                                     string `json:"valuemapid"`
	ValueType                                                                    string `json:"value_type"`
	SNMPOID                                                                      string `json:"snmp_oid"`
	LogFormat                                                                    string `json:"logtimefmt"`
	Name, Type, Status, Discover, Delay, Timeout, History, Trends, Units, Params string
	apiPrototypeParents
	Tags          []Tag
	Preprocessing []struct {
		Type, Params string
		Handler      string `json:"error_handler"`
		Error        string `json:"error_handler_params"`
	}
}

// 7.4 returns [] for the relation that does not apply.
type apiPrototypeParent struct {
	ID string `json:"itemid"`
}

func (p *apiPrototypeParent) UnmarshalJSON(raw []byte) error {
	if string(raw) == "[]" {
		*p = apiPrototypeParent{}
		return nil
	}
	type parent apiPrototypeParent
	return json.Unmarshal(raw, (*parent)(p))
}

type apiPrototypeParents struct {
	Rule   apiPrototypeParent `json:"discoveryRule"`
	Nested apiPrototypeParent `json:"discoveryRulePrototype"`
}

func (p apiPrototypeParents) parentID() string {
	if p.Nested.ID != "" {
		if p.Rule.ID != "" {
			return ""
		}
		return p.Nested.ID
	}
	return p.Rule.ID
}

func apiPrototypeQuery(version string, rules []string, fields string) map[string]any {
	query := map[string]any{"output": strings.Fields(fields), "selectDiscoveryRule": []string{"itemid"}}
	if len(rules) > 0 {
		query["discoveryids"] = rules
	}
	if strings.HasPrefix(version, "7.4.") {
		query["selectDiscoveryRulePrototype"] = []string{"itemid"}
	}
	return query
}

func (p apiItemPrototype) export(master, iface string, valueMap *ValueMap, source string) (exportItem, error) {
	v := exportItem{UUID: source, Key: p.Key, Name: p.Name, Type: p.Type, Status: p.Status, Discover: p.Discover,
		ValueType: p.ValueType, Delay: p.Delay, Timeout: p.Timeout, History: p.History, Trends: p.Trends, Units: p.Units,
		Params: p.Params, SNMPOID: p.SNMPOID, LogTimeFormat: p.LogFormat, InterfaceRef: iface, Tags: p.Tags, resolvedValueMap: valueMap}
	v.Master.Key = master
	// API type numbers follow this order, which differs from export field names.
	kinds := strings.Fields(`MULTIPLIER RTRIM LTRIM TRIM REGEX BOOL_TO_DECIMAL OCTAL_TO_DECIMAL HEX_TO_DECIMAL
		SIMPLE_CHANGE CHANGE_PER_SECOND XMLPATH JSONPATH VALIDATE_RANGE VALIDATE_REGEX VALIDATE_NOT_REGEX
		ERROR_FIELD_JSON ERROR_FIELD_XML ERROR_FIELD_REGEX DISCARD_UNCHANGED DISCARD_UNCHANGED_HEARTBEAT
		JAVASCRIPT PROMETHEUS_PATTERN PROMETHEUS_TO_JSON CSV_TO_JSON STR_REPLACE CHECK_NOT_SUPPORTED XML_TO_JSON
		SNMP_WALK_VALUE SNMP_WALK_TO_JSON SNMP_GET_VALUE`)
	for _, step := range p.Preprocessing {
		id, err := strconv.Atoi(step.Type)
		if err != nil || id < 1 || id > len(kinds) {
			return exportItem{}, fmt.Errorf("key %s: unsupported preprocessing type %s", p.Key, step.Type)
		}
		kind := kinds[id-1]
		params := []string{step.Params}
		switch kind {
		case "REGEX", "VALIDATE_RANGE", "ERROR_FIELD_REGEX", "PROMETHEUS_PATTERN", "CSV_TO_JSON", "STR_REPLACE", "CHECK_NOT_SUPPORTED", "SNMP_WALK_VALUE", "SNMP_WALK_TO_JSON":
			params = strings.Split(step.Params, "\n")
		}
		v.Steps = append(v.Steps, struct {
			Type    string   `yaml:"type"`
			Params  []string `yaml:"parameters"`
			Handler string   `yaml:"error_handler"`
			Error   string   `yaml:"error_handler_params"`
		}{kind, params, step.Handler, step.Error})
	}
	return v, nil
}

func readAPIPrototypes(ctx context.Context, client *apiClient, hosts map[string]string, rules []string, targets map[string]apiPrototypeTarget, scope string) error {
	var itemRules, triggerRules, hostRules []string
	for _, id := range rules {
		t := targets[id]
		b := t.bindings
		if b.items == nil {
			b.items = map[string]apiObjectBinding{}
		}
		b.triggers, b.hosts = map[string]apiObjectBinding{}, map[string]apiObjectBinding{}
		hasItems := false
		for _, it := range t.rule.Prototypes {
			hasItems = hasItems || it.Discovery == nil
			binding := b.items[it.Key]
			binding.definition = it.SourceID
			b.items[it.Key] = binding
		}
		for _, tr := range t.rule.Triggers {
			b.triggers[triggerReference(tr.Name, tr.Expression, tr.Recovery)] = apiObjectBinding{definition: tr.SourceID}
		}
		for _, h := range t.rule.Hosts {
			b.hosts[h.Host.Name] = apiObjectBinding{definition: h.SourceID}
		}
		if t.inherited || hasItems {
			itemRules = append(itemRules, id)
		}
		if t.inherited || len(t.rule.Triggers) != 0 {
			triggerRules = append(triggerRules, id)
		}
		if t.inherited || len(t.rule.Hosts) != 0 {
			hostRules = append(hostRules, id)
		}
	}
	if len(itemRules) != 0 {
		if err := readAPIItemPrototypes(ctx, client, itemRules, targets, scope); err != nil {
			return err
		}
	}
	if len(triggerRules) != 0 {
		if err := readAPITriggerPrototypes(ctx, client, hosts, triggerRules, targets, scope); err != nil {
			return err
		}
	}
	if len(hostRules) != 0 {
		if err := readAPIHostPrototypes(ctx, client, hostRules, targets, scope); err != nil {
			return err
		}
	}
	for _, t := range targets {
		for _, p := range t.rule.Prototypes {
			if t.bindings.items[p.Key].native == "" {
				return fmt.Errorf("host %s: incomplete API item prototype selection for %s", t.host.Name, p.Key)
			}
		}
		for _, p := range t.rule.Triggers {
			if t.bindings.triggers[triggerReference(p.Name, p.Expression, p.Recovery)].native == "" {
				return fmt.Errorf("host %s: incomplete API trigger prototype selection for %s", t.host.Name, p.Name)
			}
		}
		for _, p := range t.rule.Hosts {
			if t.bindings.hosts[p.Host.Name].native == "" {
				return fmt.Errorf("host %s: incomplete API host prototype selection for %s", t.host.Name, p.Host.Name)
			}
		}
	}
	return nil
}

func readAPIItemPrototypes(ctx context.Context, client *apiClient, rules []string, targets map[string]apiPrototypeTarget, scope string) error {
	var values []apiItemPrototype
	query := apiPrototypeQuery(client.version, rules, "itemid key_ templateid master_itemid interfaceid valuemapid name type status discover value_type delay timeout history trends units params snmp_oid logtimefmt")
	query["selectPreprocessing"], query["selectTags"] = "extend", "extend"
	if err := client.call(ctx, "itemprototype.get", query, &values); err != nil {
		return err
	}
	keys := map[string]string{}
	var extras []apiItemPrototype
	for _, p := range values {
		t, ok := targets[p.parentID()]
		if !ok || p.ID == "" || p.Key == "" || keys[p.ID] != "" {
			return fmt.Errorf("inconsistent API item prototype selection")
		}
		binding, declared := t.bindings.items[p.Key]
		if binding.native != "" {
			return fmt.Errorf("duplicate API item prototype key %s", p.Key)
		}
		keys[p.ID] = p.Key
		binding.native = scope + "item-prototype:" + p.ID
		t.bindings.items[p.Key] = binding
		if declared {
			if apiNonzero(p.Template) {
				policy, err := newAPIPrototypePolicy(client.version, p.Status, p.Discover)
				if err != nil {
					return fmt.Errorf("host %s item prototype %s: %w", t.host.Name, p.Key, err)
				}
				policy.delay, policy.history, policy.trends = p.Delay, p.History, p.Trends
				policy.tags = tagMap(p.Tags)
				binding.policy = policy
				t.bindings.items[p.Key] = binding
			}
			continue
		}
		if !t.inherited || apiNonzero(p.Template) {
			return fmt.Errorf("host %s: item prototype %s differs between API and export", t.host.Name, p.Key)
		}
		extras = append(extras, p)
	}
	catalog, err := readPrototypeReferences(ctx, client, extras)
	if err != nil {
		return err
	}
	for _, p := range extras {
		t := targets[p.parentID()]
		master := keys[p.Master]
		if apiNonzero(p.Master) && master == "" {
			for key, binding := range t.host.apiItems {
				if binding.native == scope+"item:"+p.Master {
					master = key
					break
				}
			}
			if master == "" {
				return fmt.Errorf("host %s: incomplete API master for item prototype %s", t.host.Name, p.Key)
			}
		}
		iface, valueMap, err := catalog.lookup(t.host, p)
		if err != nil {
			return fmt.Errorf("host %s item prototype %s: %w", t.host.Name, p.Key, err)
		}
		v, err := p.export(master, iface, valueMap, t.bindings.items[p.Key].native)
		if err != nil {
			return fmt.Errorf("host %s: %w", t.host.Name, err)
		}
		it, err := convertItem(v)
		if err != nil {
			return fmt.Errorf("host %s: %w", t.host.Name, err)
		}
		it.Meta = apiPrototypeMeta(client.version, "itemprototype.get", "key name mode enabled discover value_type delay timeout history trends units formula master agent_interface snmp_interface snmp_oid log_time_format tags preprocessing value_map source_id")
		t.bindings.extraItems = append(t.bindings.extraItems, it)
	}
	return nil
}

func apiNonzero(id string) bool { return id != "" && id != "0" }

func apiPrototypeMeta(version, method, fields string) *Metadata {
	m := &Metadata{Fields: map[string][]Location{}}
	for _, field := range strings.Fields(fields) {
		m.Fields[field] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: method}}
	}
	return m
}

type prototypeAPIInterface struct {
	ID                               string `json:"interfaceid"`
	Type, IP, DNS, Port, UseIP, Main string
}
type prototypeAPIReferences struct {
	interfaces map[string]prototypeAPIInterface
	maps       map[string]*ValueMap
}

func readPrototypeReferences(ctx context.Context, client *apiClient, items []apiItemPrototype) (prototypeAPIReferences, error) {
	catalog := prototypeAPIReferences{interfaces: make(map[string]prototypeAPIInterface), maps: make(map[string]*ValueMap)}
	var interfaces, valueMaps []string
	seenInterfaces, seenMaps := make(map[string]bool), make(map[string]bool)
	for _, p := range items {
		if apiNonzero(p.Interface) && !seenInterfaces[p.Interface] {
			seenInterfaces[p.Interface] = true
			interfaces = append(interfaces, p.Interface)
		}
		if apiNonzero(p.ValueMap) && !seenMaps[p.ValueMap] {
			seenMaps[p.ValueMap] = true
			valueMaps = append(valueMaps, p.ValueMap)
		}
	}
	for ids := range slices.Chunk(interfaces, 256) {
		var rows []prototypeAPIInterface
		if err := client.call(ctx, "hostinterface.get", map[string]any{"interfaceids": ids, "output": strings.Fields("interfaceid type ip dns port useip main")}, &rows); err != nil {
			return catalog, err
		}
		for _, row := range rows {
			catalog.interfaces[row.ID] = row
		}
	}
	for ids := range slices.Chunk(valueMaps, 256) {
		var rows []struct {
			ID string `json:"valuemapid"`
			ValueMap
		}
		if err := client.call(ctx, "valuemap.get", map[string]any{"valuemapids": ids, "output": []string{"valuemapid", "name"}, "selectMappings": "extend"}, &rows); err != nil {
			return catalog, err
		}
		for _, row := range rows {
			catalog.maps[row.ID] = &row.ValueMap
		}
	}
	return catalog, nil
}
func (c prototypeAPIReferences) lookup(host *Host, p apiItemPrototype) (string, *ValueMap, error) {
	var iface string
	if apiNonzero(p.Interface) {
		v, exists := c.interfaces[p.Interface]
		if !exists {
			return "", nil, fmt.Errorf("incomplete API interface selection")
		}
		// Export assigns its own interface reference. Resolve the native endpoint
		// against the exported interface, including its primary role.
		matches := func(ip, dns, address string, useIP, main *bool) bool {
			return ip == v.IP && dns == v.DNS && strings.HasSuffix(address, ":"+v.Port) && Active(useIP) == (v.UseIP == "1") && Active(main) == (v.Main == "1")
		}
		var candidates []string
		if v.Type == "1" {
			for _, a := range host.AgentInterfaces {
				if matches(a.IP, a.DNS, a.Address, a.UseIP, a.Main) {
					candidates = append(candidates, a.ID)
				}
			}
		} else if v.Type == "2" {
			for _, a := range host.SNMPInterfaces {
				if matches(a.IP, a.DNS, a.Address, a.UseIP, a.Main) {
					candidates = append(candidates, a.ID)
				}
			}
		}
		if len(candidates) != 1 {
			return "", nil, fmt.Errorf("API interface %s does not identify one exported endpoint", p.Interface)
		}
		iface = candidates[0]
	}
	if !apiNonzero(p.ValueMap) {
		return iface, nil, nil
	}
	valueMap := c.maps[p.ValueMap]
	if valueMap == nil || valueMap.Name == "" {
		return "", nil, fmt.Errorf("incomplete API value map selection")
	}
	return iface, valueMap, nil
}

func readAPITriggerPrototypes(ctx context.Context, client *apiClient, hosts map[string]string, rules []string, targets map[string]apiPrototypeTarget, scope string) error {
	type triggerPrototype struct {
		apiTriggerIdentity
		Type, Discover, Priority string
		EventName                string `json:"event_name"`
		RecoveryMode             string `json:"recovery_mode"`
		CorrelationMode          string `json:"correlation_mode"`
		CorrelationTag           string `json:"correlation_tag"`
		ManualClose              string `json:"manual_close"`
		Tags                     []Tag
		Dependencies             []struct {
			ID string `json:"triggerid"`
		}
	}
	var values []triggerPrototype
	query := apiPrototypeQuery(client.version, rules, "triggerid templateid description expression recovery_expression status discover type priority event_name recovery_mode correlation_mode correlation_tag manual_close")
	query["selectFunctions"], query["selectItems"] = "extend", []string{"itemid", "hostid", "key_"}
	query["selectTags"], query["selectDependencies"] = "extend", []string{"triggerid"}
	if err := client.call(ctx, "triggerprototype.get", query, &values); err != nil {
		return err
	}
	refs := map[string]string{}
	var managed []int
	for i := range values {
		p := &values[i]
		if err := p.expand(hosts); err != nil {
			return err
		}
		t, ok := targets[p.parentID()]
		ref := triggerReference(p.Name, p.Expression, p.Recovery)
		if !ok || p.ID == "" || refs[p.ID] != "" {
			return fmt.Errorf("inconsistent API trigger prototype selection")
		}
		binding, declared := t.bindings.triggers[ref]
		if binding.native != "" {
			return fmt.Errorf("duplicate API trigger prototype %s", p.Name)
		}
		refs[p.ID] = ref
		binding.native = scope + "trigger-prototype:" + p.ID
		t.bindings.triggers[ref] = binding
		if !declared && (!t.inherited || apiNonzero(p.Template)) {
			return fmt.Errorf("host %s: trigger prototype %s differs between API and export", t.host.Name, p.Name)
		}
		if !declared || apiNonzero(p.Template) {
			managed = append(managed, i)
		}
	}
	missing := map[string]bool{}
	for _, i := range managed {
		p := values[i]
		for _, dep := range p.Dependencies {
			if refs[dep.ID] == "" {
				missing[dep.ID] = true
			}
		}
	}
	if len(missing) != 0 {
		var ids []string
		for id := range missing {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		var dependencies []apiTriggerIdentity
		query := map[string]any{"triggerids": ids, "output": strings.Fields("triggerid description expression recovery_expression"),
			"selectFunctions": "extend", "selectItems": strings.Fields("itemid hostid key_")}
		if err := client.call(ctx, "trigger.get", query, &dependencies); err != nil {
			return err
		}
		for _, dep := range dependencies {
			if !missing[dep.ID] || refs[dep.ID] != "" {
				return fmt.Errorf("inconsistent API trigger prototype dependency selection")
			}
			if err := dep.expand(hosts); err != nil {
				return err
			}
			refs[dep.ID] = triggerReference(dep.Name, dep.Expression, dep.Recovery)
		}
	}
	for _, i := range managed {
		p := values[i]
		t := targets[p.parentID()]
		ref := refs[p.ID]
		tr, err := convertTrigger(exportTrigger{UUID: t.bindings.triggers[ref].native, Name: p.Name, Expression: p.Expression, Recovery: p.Recovery,
			EventName: p.EventName, Status: p.Status, Discover: p.Discover, Type: p.Type, RecoveryMode: p.RecoveryMode,
			CorrelationMode: p.CorrelationMode, CorrelationTag: p.CorrelationTag, ManualClose: p.ManualClose, Tags: p.Tags})
		if err != nil {
			return err
		}
		tr.Severity, err = strconv.Atoi(p.Priority)
		if err != nil || tr.Severity < 0 || tr.Severity > 5 {
			return fmt.Errorf("host %s: invalid API trigger prototype priority for %s", t.host.Name, p.Name)
		}
		for _, dep := range p.Dependencies {
			if refs[dep.ID] == "" {
				return fmt.Errorf("host %s: unresolved API trigger prototype dependency for %s", t.host.Name, p.Name)
			}
			tr.Dependencies = append(tr.Dependencies, refs[dep.ID])
		}
		if apiNonzero(p.Template) {
			policy, err := newAPIPrototypePolicy(client.version, p.Status, p.Discover)
			if err != nil {
				return fmt.Errorf("host %s trigger prototype %s: %w", t.host.Name, p.Name, err)
			}
			if p.Tags == nil || p.Dependencies == nil {
				return fmt.Errorf("host %s trigger prototype %s: incomplete API tags or dependencies", t.host.Name, p.Name)
			}
			policy.tags, policy.trigger = tr.Tags, &tr
			binding := t.bindings.triggers[ref]
			binding.policy = policy
			t.bindings.triggers[ref] = binding
			continue
		}
		tr.Meta = apiPrototypeMeta(client.version, "triggerprototype.get", "id name expression recovery_expression event_name enabled discover event_mode recovery_mode correlation_mode correlation_tag manual_close severity tags dependencies")
		t.bindings.extraTriggers = append(t.bindings.extraTriggers, tr)
	}
	return nil
}

func (b apiObjectBinding) applyPrototypes(item *Item) {
	if b.prototypes == nil || item.Discovery == nil {
		return
	}
	p := b.prototypes
	d := item.Discovery
	for i := range d.Prototypes {
		it := &d.Prototypes[i]
		if b := p.items[it.Key]; b.native != "" && it.SourceID == b.definition {
			it.APISourceID = b.native
			if it.SourceID == "" {
				it.SourceID = b.native
			}
			if b.policy != nil {
				method := "itemprototype.get"
				if it.Discovery != nil {
					method = "discoveryruleprototype.get"
				}
				b.policy.applyItem(it, method)
			}
			b.applyPrototypes(it)
		}
	}
	for i := range d.Triggers {
		tr := &d.Triggers[i]
		if b := p.triggers[triggerReference(tr.Name, tr.Expression, tr.Recovery)]; b.native != "" && tr.SourceID == b.definition {
			tr.APISourceID = b.native
			if tr.SourceID == "" {
				tr.SourceID, tr.ID = b.native, b.native
			}
			if b.policy != nil {
				b.policy.applyTriggerPrototype(tr)
			}
		}
	}
	for i := range d.Hosts {
		h := &d.Hosts[i]
		if b := p.hosts[h.Host.Name]; b.native != "" && h.SourceID == b.definition {
			h.SourceID = b.native
			if b.policy != nil && !hasLocalField(d.Meta, "host_prototypes") {
				b.policy.applyFlags(&h.Host.Meta, &h.Host.Enabled, &h.Discover, "hostprototype.get")
			}
		}
	}
	for _, extra := range p.extraItems {
		if !slices.ContainsFunc(d.Prototypes, func(it Item) bool { return it.Key == extra.Key }) {
			extra.APISourceID = extra.SourceID
			// Extras belong to the shared API bindings. Detach their discovery
			// graph before applying host-local bindings to it.
			if extra.Discovery != nil {
				detached := *extra.Discovery
				extra.Discovery = &detached
			}
			p.items[extra.Key].applyPrototypes(&extra)
			d.Prototypes = append(d.Prototypes, extra)
		}
	}
	for _, extra := range p.extraTriggers {
		if !slices.ContainsFunc(d.Triggers, func(tr Trigger) bool {
			return triggerReference(tr.Name, tr.Expression, tr.Recovery) == triggerReference(extra.Name, extra.Expression, extra.Recovery)
		}) {
			extra.APISourceID = extra.SourceID
			d.Triggers = append(d.Triggers, extra)
		}
	}
	for _, extra := range p.extraHosts {
		if !slices.ContainsFunc(d.Hosts, func(h HostPrototype) bool { return h.Host.Name == extra.Host.Name }) {
			d.Hosts = append(d.Hosts, extra)
		}
	}
}
