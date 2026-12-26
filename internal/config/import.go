package config

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type export struct {
	Version   string          `yaml:"version"`
	Hosts     []exportHost    `yaml:"hosts"`
	Templates []exportHost    `yaml:"templates"`
	Triggers  []exportTrigger `yaml:"triggers"`
}
type exportHost struct {
	UUID             string            `yaml:"uuid"`
	Discover         string            `yaml:"discover"`
	CustomInterfaces string            `yaml:"custom_interfaces"`
	InventoryMode    string            `yaml:"inventory_mode"`
	Inventory        map[string]string `yaml:"inventory"`
	ValueMaps        []ValueMap        `yaml:"valuemaps"`
	GroupLinks       []struct {
		Group struct {
			Name string `yaml:"name"`
		} `yaml:"group"`
	} `yaml:"group_links"`
	GroupPrototypes []struct {
		Name string `yaml:"name"`
	} `yaml:"group_prototypes"`
	Status string `yaml:"status"`

	Groups []struct {
		Name string `yaml:"name"`
	} `yaml:"groups"`
	Tags []Tag `yaml:"tags"`

	Meta      *Metadata `yaml:"-"`
	Host      string    `yaml:"host"`
	Template  string    `yaml:"template"`
	Name      string    `yaml:"name"`
	Templates []struct {
		Name string `yaml:"name"`
	} `yaml:"templates"`
	Macros     []exportMacro     `yaml:"macros"`
	Items      []exportItem      `yaml:"items"`
	Rules      []exportItem      `yaml:"discovery_rules"`
	Interfaces []exportInterface `yaml:"interfaces"`
	Triggers   []exportTrigger   `yaml:"triggers"`
}
type exportMacro struct {
	Macro string `yaml:"macro"`
	Value string `yaml:"value"`
	Type  string `yaml:"type"`
}
type exportItem struct {
	ParentDiscovery struct {
		Key string `yaml:"key"`
	} `yaml:"parent_discovery_rule"`
	nestedRules      []exportItem `yaml:"-"`
	resolvedValueMap *ValueMap    `yaml:"-"`
	InventoryLink    string       `yaml:"inventory_link"`
	Units            string       `yaml:"units"`
	ValueMap         struct {
		Name string `yaml:"name"`
	} `yaml:"valuemap"`
	LogTimeFormat string    `yaml:"logtimefmt"`
	SNMPOID       string    `yaml:"snmp_oid"`
	InterfaceRef  string    `yaml:"interface_ref"`
	Meta          *Metadata `yaml:"-"`
	Params        string    `yaml:"params"`
	UUID          string    `yaml:"uuid"`
	Name          string    `yaml:"name"`
	Key           string    `yaml:"key"`
	Type          string    `yaml:"type"`
	ValueType     string    `yaml:"value_type"`
	Delay         string    `yaml:"delay"`
	Timeout       string    `yaml:"timeout"`
	History       string    `yaml:"history"`
	Trends        string    `yaml:"trends"`
	Tags          []Tag     `yaml:"tags"`
	Status        string    `yaml:"status"`
	Discover      string    `yaml:"discover"`
	Master        struct {
		Key string `yaml:"key"`
	} `yaml:"master_item"`
	Steps []struct {
		Type    string   `yaml:"type"`
		Params  []string `yaml:"parameters"`
		Handler string   `yaml:"error_handler"`
		Error   string   `yaml:"error_handler_params"`
	} `yaml:"preprocessing"`
	Prototypes          []exportItem        `yaml:"item_prototypes"`
	Lifetime            string              `yaml:"lifetime"`
	LifetimeType        string              `yaml:"lifetime_type"`
	EnabledLifetime     string              `yaml:"enabled_lifetime"`
	EnabledLifetimeType string              `yaml:"enabled_lifetime_type"`
	Triggers            []exportTrigger     `yaml:"triggers"`
	Filter              *DiscoveryFilter    `yaml:"filter"`
	Overrides           []DiscoveryOverride `yaml:"overrides"`
	LLDMacros           []exportLLDMacro    `yaml:"lld_macro_paths"`
	TriggerPrototypes   []exportTrigger     `yaml:"trigger_prototypes"`
	HostPrototypes      []exportHost        `yaml:"host_prototypes"`
}
type exportLLDMacro struct {
	Macro string `yaml:"lld_macro" json:"lld_macro"`
	Path  string `yaml:"path" json:"path"`
}
type exportTrigger struct {
	Tags []Tag `yaml:"tags"`

	Meta            *Metadata `yaml:"-"`
	Status          string    `yaml:"status"`
	Discover        string    `yaml:"discover"`
	RecoveryMode    string    `yaml:"recovery_mode"`
	CorrelationMode string    `yaml:"correlation_mode"`
	CorrelationTag  string    `yaml:"correlation_tag"`
	ManualClose     string    `yaml:"manual_close"`
	UUID            string    `yaml:"uuid"`
	Name            string    `yaml:"name"`
	EventName       string    `yaml:"event_name"`
	Expression      string    `yaml:"expression"`
	Recovery        string    `yaml:"recovery_expression"`
	Priority        string    `yaml:"priority"`
	Dependencies    []struct {
		Name       string `yaml:"name"`
		Recovery   string `yaml:"recovery_expression"`
		Expression string `yaml:"expression"`
	} `yaml:"dependencies"`
	Type string `yaml:"type"`
}

func (c *Config) Import(path string) error {
	b, e := ReadSourceFile(path)
	if e != nil {
		return e
	}
	hash := digest(b)
	part := &Config{}
	if e := part.importBytes(b, Source{Kind: "import", Name: path, Digest: hash}); e != nil {
		return e
	}
	part.Files = map[string]string{path: hash}
	merged := Merge(c, part)
	c.Hosts = merged.Hosts
	c.Templates = merged.Templates
	c.Macros = merged.Macros
	c.Meta = merged.Meta
	c.Sources = merged.Sources
	c.Files = merged.Files
	c.Diagnostics = merged.Diagnostics
	return nil
}
func (c *Config) ImportBytes(b []byte) error {
	return c.importBytes(b, Source{Kind: "export", Name: "inline export", Digest: digest(b)})
}
func (c *Config) importBytes(b []byte, source Source) error {
	source.Format = exportFormat(b)
	x, e := decodeExport(b)
	if e != nil {
		return e
	}
	return c.importExport(x, source)
}

func (c *Config) importExport(x export, source Source) error {
	source.Version = x.Version
	c.Sources = append(c.Sources, source)
	if x.Version != "6.0" && x.Version != "7.0" && x.Version != "7.4" {
		return fmt.Errorf("unsupported export version %q", x.Version)
	}
	for i, t := range x.Templates {
		bindExport(&t, source, fmt.Sprintf("zabbix_export.templates[%d]", i))
		h, e := convertHost(t)
		if e != nil {
			return e
		}
		c.Templates = append(c.Templates, Template{Meta: h.Meta, Name: t.Template, Templates: h.Templates, Macros: h.Macros, Tags: h.Tags, Items: h.Items, Triggers: h.Triggers})
	}
	for i, t := range x.Hosts {
		bindExport(&t, source, fmt.Sprintf("zabbix_export.hosts[%d]", i))
		// 7.4 changed the host-export default from MANUAL to DISABLED.
		// Template-owned prototypes and local YAML have separate defaults.
		if x.Version == "6.0" || x.Version == "7.0" {
			hostInventoryExportDefaults(&t)
		}
		h, e := convertHost(t)
		if e != nil {
			return e
		}
		c.Hosts = append(c.Hosts, h)
	}
	var names []string
	for _, h := range x.Hosts {
		names = append(names, h.Host)
	}
	for _, t := range x.Templates {
		names = append(names, t.Template)
	}
	sort.Strings(names)
	for index, sourceTrigger := range x.Triggers {
		bind(sourceTrigger.Meta, source, fmt.Sprintf("zabbix_export.triggers[%d]", index))
		trigger, err := convertTrigger(sourceTrigger)
		if err != nil {
			return err
		}
		owner := ""
		for _, name := range names {
			if expressionHasHostRef(trigger.Expression, name) {
				owner = name
				break
			}
		}
		if owner == "" {
			return fmt.Errorf("trigger %s: no exported host or template owns its references", trigger.Name)
		}
		for i := range c.Templates {
			if c.Templates[i].Name == owner {
				c.Templates[i].Triggers = append(c.Templates[i].Triggers, trigger)
			}
		}
		for i := range c.Hosts {
			if c.Hosts[i].Name == owner {
				c.Hosts[i].Triggers = append(c.Hosts[i].Triggers, trigger)
			}
		}
	}
	return nil
}

func expressionHasHostRef(expr, name string) bool {
	if name == "" {
		return false
	}
	quoted := false
	bracketDepth := 0
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if quoted {
			if ch == '\\' && i+1 < len(expr) {
				i++
			} else if ch == '"' {
				quoted = false
			}
			continue
		}
		if ch == '"' {
			quoted = true
			continue
		}
		if ch == '[' {
			bracketDepth++
			continue
		}
		if ch == ']' {
			if bracketDepth > 0 {
				bracketDepth--
			}
			continue
		}
		if ch == '/' && bracketDepth == 0 && isItemRefBoundary(expr, i) && i+len(name)+1 < len(expr) && expr[i+1:i+1+len(name)] == name && expr[i+1+len(name)] == '/' {
			return true
		}
	}
	return false
}

func hostInventoryExportDefaults(h *exportHost) {
	if h.InventoryMode == "" {
		h.InventoryMode = "MANUAL"
	}
	for _, rules := range [][]exportItem{h.Items, h.Rules} {
		for i := range rules {
			for j := range rules[i].HostPrototypes {
				hostInventoryExportDefaults(&rules[i].HostPrototypes[j])
			}
		}
	}
}
func convertHost(t exportHost) (Host, error) {
	h := Host{Meta: mappedMeta(t.Meta, map[string]string{"host": "host", "template": "name", "interfaces": "snmp_interfaces", "discovery_rules": "items"}), InventoryMode: t.InventoryMode, Name: t.Host, VisibleName: t.Name, Macros: map[string]string{}}
	tags, tagErr := tagMap(t.Tags)
	if tagErr != nil {
		return h, tagErr
	}
	h.Tags = tags
	h.Inventory = t.Inventory
	if err := bindValueMaps(&t); err != nil {
		return h, err
	}
	if h.Name == "" {
		h.Name = t.Template
	}
	if t.Status == "DISABLED" || t.Status == "1" {
		off := false
		h.Enabled = &off
	}
	for _, group := range t.Groups {
		h.Groups = append(h.Groups, group.Name)
	}
	for _, p := range t.Templates {
		h.Templates = append(h.Templates, p.Name)
	}
	for _, m := range t.Macros {
		h.Macros[m.Macro] = importedMacro(m.Type, m.Value)
	}

	for _, a := range t.Interfaces {
		ip := a.IP
		if ip == "" && (a.Meta == nil || len(a.Meta.Fields["ip"]) == 0) {
			ip = "127.0.0.1"
		}
		address := ip
		useIP := a.UseIP != "NO" && a.UseIP != "0"
		if a.UseIP == "NO" || a.UseIP == "0" {
			address = a.DNS
		}
		port := a.Port
		if a.Type == "SNMP" || a.Type == "2" {
			if port == "" {
				port = "161"
			}
			main := a.Main != "NO" && a.Main != "0"
			combined := a.Details.Bulk != "NO" && a.Details.Bulk != "0"
			maxRepetitions := 0
			if a.Details.MaxRepetitions != "" {
				var err error
				maxRepetitions, err = strconv.Atoi(a.Details.MaxRepetitions)
				if err != nil {
					return h, fmt.Errorf("invalid SNMP max repetitions")
				}
			}
			h.SNMPInterfaces = append(h.SNMPInterfaces, SNMPInterface{Meta: snmpInterfaceMeta(a), ID: a.Ref, Main: &main, Address: net.JoinHostPort(address, port), IP: ip, DNS: a.DNS, UseIP: &useIP, Version: strings.ReplaceAll(strings.ToLower(a.Details.Version), "_", ""), Community: a.Details.Community, SecurityName: a.Details.SecurityName, SecurityLevel: a.Details.SecurityLevel, AuthProtocol: a.Details.AuthProtocol, AuthPassphrase: a.Details.AuthPassphrase, PrivProtocol: a.Details.PrivProtocol, PrivPassphrase: a.Details.PrivPassphrase, ContextName: a.Details.ContextName, MaxRepetitions: maxRepetitions, Combined: &combined})
			continue
		}
		if a.Type != "" && a.Type != "AGENT" && a.Type != "1" {
			continue
		}
		if port == "" {
			port = "10050"
		}
		main := a.Main != "NO" && a.Main != "0"
		h.AgentInterfaces = append(h.AgentInterfaces, AgentInterface{Meta: endpointMetadata(mappedMeta(a.Meta, map[string]string{"interface_ref": "id", "default": "main", "ip": "address", "dns": "address", "port": "address", "useip": "address"}), a.Meta), ID: a.Ref, Main: &main, Address: net.JoinHostPort(address, port), IP: ip, DNS: a.DNS, UseIP: &useIP})
	}
	if len(h.AgentInterfaces) > 0 && h.Meta != nil {
		h.Meta.Fields["agent_interfaces"] = h.Meta.Fields["snmp_interfaces"]
		if len(h.SNMPInterfaces) == 0 {
			delete(h.Meta.Fields, "snmp_interfaces")
		}
	}

	for _, v := range t.Items {
		it, e := convertItem(v)
		if e != nil {
			return h, fmt.Errorf("%s: %w", h.Name, e)
		}
		h.Items = append(h.Items, it)
		for _, tr := range v.Triggers {
			r, e := convertTrigger(tr)
			if e != nil {
				return h, e
			}
			h.Triggers = append(h.Triggers, r)
		}
	}
	roots, err := nestDiscoveryRules(t.Rules)
	if err != nil {
		return h, err
	}
	for _, v := range roots {
		it, err := convertDiscovery(v)
		if err != nil {
			return h, err
		}
		h.Items = append(h.Items, it)
	}
	for _, tr := range t.Triggers {
		r, e := convertTrigger(tr)
		if e != nil {
			return h, e
		}
		h.Triggers = append(h.Triggers, r)
	}
	return h, nil
}
func convertDiscovery(v exportItem) (Item, error) {
	it, e := convertItem(v)
	if e != nil {
		return it, e
	}
	it.ValueType = "text"
	it.Discovery = &Discovery{Lifetime: v.Lifetime, LifetimeType: v.LifetimeType, EnabledLifetime: v.EnabledLifetime, EnabledLifetimeType: v.EnabledLifetimeType, Filter: v.Filter, MacroPaths: map[string]string{}}
	if it.Meta != nil {
		d := &Metadata{Fields: map[string][]Location{}}
		for _, field := range [][2]string{
			{"lifetime", "lifetime"}, {"lifetime_type", "lifetime_type"}, {"enabled_lifetime", "enabled_lifetime"},
			{"enabled_lifetime_type", "enabled_lifetime_type"}, {"filter", "filter"}, {"lld_macro_paths", "macro_paths"},
			{"host_prototypes", "host_prototypes"}, {"item_prototypes", "item_prototypes"},
			{"trigger_prototypes", "trigger_prototypes"}, {"overrides", "overrides"},
		} {
			if refs := it.Meta.Fields[field[0]]; len(refs) > 0 {
				d.Fields[field[1]] = refs
				if len(it.Meta.Fields["discovery"]) == 0 {
					it.Meta.Fields["discovery"] = refs
				}
			}
		}
		if len(d.Fields) > 0 {
			it.Discovery.Meta = d
		}
	}
	for _, p := range v.LLDMacros {
		it.Discovery.MacroPaths[p.Macro] = p.Path
	}
	for _, prototype := range v.HostPrototypes {
		child, err := convertHost(prototype)
		if err != nil {
			return it, err
		}
		for _, group := range prototype.GroupLinks {
			child.Groups = append(child.Groups, group.Group.Name)
		}
		for _, group := range prototype.GroupPrototypes {
			child.Groups = append(child.Groups, group.Name)
		}
		id := prototype.UUID
		if id == "" {
			id = v.Key + ":" + prototype.Host
		}
		discover := prototype.Discover != "NO_DISCOVER" && prototype.Discover != "1"
		it.Discovery.Hosts = append(it.Discovery.Hosts, HostPrototype{ID: id, Host: child, CustomInterfaces: prototype.CustomInterfaces == "YES" || prototype.CustomInterfaces == "1", Discover: &discover})
	}

	it.Discovery.Overrides = v.Overrides
	addTrigger := func(tr exportTrigger) error {
		t, e := convertTrigger(tr)
		if e != nil {
			return e
		}
		it.Discovery.Triggers = append(it.Discovery.Triggers, t)
		return nil
	}
	for _, tr := range v.TriggerPrototypes {
		if e := addTrigger(tr); e != nil {
			return it, e
		}
	}
	for _, p := range v.Prototypes {
		pi, e := convertItem(p)
		if e != nil {
			return it, e
		}
		it.Discovery.Prototypes = append(it.Discovery.Prototypes, pi)
		for _, tr := range p.TriggerPrototypes {
			if e := addTrigger(tr); e != nil {
				return it, e
			}
		}
	}
	for _, child := range v.nestedRules {
		nested, err := convertDiscovery(child)
		if err != nil {
			return it, err
		}
		it.Discovery.Prototypes = append(it.Discovery.Prototypes, nested)
	}
	return it, nil

}

func convertItem(v exportItem) (Item, error) {
	it := Item{LogTimeFormat: v.LogTimeFormat, SNMPOID: v.SNMPOID, Meta: mappedMeta(v.Meta, map[string]string{"type": "mode", "params": "formula", "master_item": "master", "status": "enabled", "uuid": "source_id", "interface_ref": "snmp_interface", "logtimefmt": "log_time_format", "valuemap": "value_map"}), SourceID: v.UUID, Name: v.Name, Key: v.Key, Delay: v.Delay, Timeout: v.Timeout, History: v.History, Trends: v.Trends, Formula: v.Params, Master: v.Master.Key}
	tags, tagErr := tagMap(v.Tags)
	if tagErr != nil {
		return it, tagErr
	}
	it.Tags = tags
	it.InventoryLink, it.Units, it.ValueMap = v.InventoryLink, v.Units, v.resolvedValueMap
	if v.Discover == "NO_DISCOVER" || v.Discover == "1" {
		off := false
		it.Discover = &off
	}
	switch v.Type {
	case "", "ZABBIX_PASSIVE", "0":
		it.Mode = "passive"
	case "ZABBIX_ACTIVE", "7":
		it.Mode = "active"
	case "CALCULATED", "15":
		it.Mode = "calculated"
	case "NESTED", "23":
		it.Mode = "nested"
	case "DEPENDENT", "18":
		it.Mode = "dependent"
	case "SIMPLE", "3":
		if !isICMPKey(v.Key) {
			return it, fmt.Errorf("key %s: unsupported simple check", v.Key)
		}
		it.Mode = "icmp"
		it.ICMPInterface = v.InterfaceRef
		it.Meta = mappedMeta(it.Meta, map[string]string{"snmp_interface": "icmp_interface"})
	case "SNMP_AGENT", "20":
		it.Mode = "snmp"
	case "SNMP_TRAP", "17":
		it.Mode = "snmptrap"
	case "INTERNAL", "5":
		if it.Key != "zabbix[host,agent,available]" && it.Key != "zabbix[host,active_agent,available]" && it.Key != "zabbix[host,snmp,available]" {
			return it, fmt.Errorf("key %s: unsupported internal item", it.Key)
		}
		it.Mode = "internal"
	default:
		return it, fmt.Errorf("key %s: unsupported item type %s", v.Key, v.Type)
	}
	if it.Mode == "passive" {
		it.AgentInterface = v.InterfaceRef
		it.Meta = mappedMeta(it.Meta, map[string]string{"snmp_interface": "agent_interface"})
	} else if it.Mode == "snmp" || it.Mode == "snmptrap" {
		it.SNMPInterface = v.InterfaceRef
	}

	switch v.ValueType {
	case "FLOAT", "0":
		it.ValueType = "float"
	case "", "UNSIGNED", "3":
		it.ValueType = "uint"
	case "CHAR", "1":
		it.ValueType = "string"
	case "LOG", "2":
		it.ValueType = "log"
	case "TEXT", "4":
		it.ValueType = "text"
	default:
		return it, fmt.Errorf("key %s: unsupported value type %s", v.Key, v.ValueType)
	}
	if v.Status == "DISABLED" || v.Status == "1" {
		f := false
		it.Enabled = &f
	}
	for _, p := range v.Steps {
		step := Step{Type: canonicalStep(p.Type), Params: p.Params}
		switch p.Handler {
		case "", "ORIGINAL_ERROR", "0":
		case "DISCARD_VALUE", "1":
			step.OnFail = "discard"
		case "CUSTOM_VALUE", "2":
			step.OnFail = "value"
		case "CUSTOM_ERROR", "3":
			step.OnFail = "error"
		default:
			return it, fmt.Errorf("unsupported error handler %s", p.Handler)
		}
		step.ErrorValue = p.Error
		it.Preprocessing = append(it.Preprocessing, step)
	}
	return it, nil
}
func convertTrigger(v exportTrigger) (Trigger, error) {
	t := Trigger{CorrelationMode: v.CorrelationMode, CorrelationTag: v.CorrelationTag, ManualClose: v.ManualClose == "YES" || v.ManualClose == "1", Meta: mappedMeta(v.Meta, map[string]string{"uuid": "id", "priority": "severity", "status": "enabled", "type": "event_mode"}), ID: v.UUID, SourceID: v.UUID, Name: v.Name, EventName: v.EventName, Expression: v.Expression, Recovery: v.Recovery, RecoveryMode: v.RecoveryMode}
	tags, tagErr := tagMap(v.Tags)
	if tagErr != nil {
		return t, tagErr
	}
	t.Tags = tags
	if v.Discover == "NO_DISCOVER" || v.Discover == "1" {
		off := false
		t.Discover = &off
	}
	if v.Status == "DISABLED" || v.Status == "1" {
		off := false
		t.Enabled = &off
	}

	for _, d := range v.Dependencies {
		t.Dependencies = append(t.Dependencies, triggerReference(d.Name, d.Expression, d.Recovery))
	}
	switch v.Type {
	case "", "SINGLE", "0":
	case "MULTIPLE", "1":
		t.EventMode = "MULTIPLE"
	default:
		return t, fmt.Errorf("trigger %s: invalid event mode %s", v.Name, v.Type)
	}
	levels := map[string]int{"": 0, "NOT_CLASSIFIED": 0, "INFO": 1, "WARNING": 2, "AVERAGE": 3, "HIGH": 4, "DISASTER": 5}
	n, ok := levels[v.Priority]
	if !ok {
		return t, fmt.Errorf("trigger %s: invalid priority", v.Name)
	}
	t.Severity = n
	return t, nil
}

var xmlContainerElement = map[string]string{"valuemaps": "valuemap", "mappings": "mapping", "groups": "group", "tags": "tag", "host_prototypes": "host_prototype", "group_links": "group_link", "group_prototypes": "group_prototype", "hosts": "host", "templates": "template", "items": "item", "macros": "macro", "parameters": "parameter", "preprocessing": "step", "discovery_rules": "discovery_rule", "item_prototypes": "item_prototype", "triggers": "trigger", "interfaces": "interface", "conditions": "condition", "lld_macro_paths": "lld_macro_path", "dependencies": "dependency", "trigger_prototypes": "trigger_prototype", "overrides": "override", "operations": "operation"}

// XML exports encode plural containers as nested singular elements.
func xmlMap(b []byte) (map[string]any, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	nodes := 0
	var read func(xml.StartElement, int) (any, error)
	read = func(start xml.StartElement, depth int) (any, error) {
		nodes++
		if depth > 64 || nodes > 200_000 {
			return nil, fmt.Errorf("XML export exceeds 64 levels or 200000 elements")
		}
		m := map[string]any{}
		var txt strings.Builder
		for {
			tok, e := d.Token()
			if e != nil {
				return nil, e
			}
			switch t := tok.(type) {
			case xml.CharData:
				txt.Write(t)
			case xml.StartElement:
				v, e := read(t, depth+1)
				if e != nil {
					return nil, e
				}
				if old, ok := m[t.Name.Local]; ok {
					if a, ok := old.([]any); ok {
						m[t.Name.Local] = append(a, v)
					} else {
						m[t.Name.Local] = []any{old, v}
					}
				} else {
					m[t.Name.Local] = v
				}
			case xml.EndElement:
				if k, ok := xmlContainerElement[start.Name.Local]; ok && (len(m) > 0 || strings.TrimSpace(txt.String()) == "") {
					v, exists := m[k]
					if len(m) > 1 || (len(m) == 1 && !exists) {
						var unexpected []string
						for child := range m {
							if child != k {
								unexpected = append(unexpected, child)
							}
						}
						sort.Strings(unexpected)
						return nil, fmt.Errorf("XML container <%s> contains unexpected element <%s>", start.Name.Local, unexpected[0])
					}
					if !exists {
						return []any{}, nil
					}
					if a, ok := v.([]any); ok {
						return a, nil
					}
					return []any{v}, nil
				}
				if len(m) == 0 {
					return txt.String(), nil
				}
				return m, nil
			}
		}
	}
	for {
		tok, e := d.Token()
		if e == io.EOF {
			return nil, fmt.Errorf("empty XML export")
		}
		if e != nil {
			return nil, e
		}
		if start, ok := tok.(xml.StartElement); ok {
			v, e := read(start, 1)
			if e != nil {
				return nil, e
			}
			return map[string]any{start.Name.Local: v}, nil
		}
	}
}

func bindExport(h *exportHost, source Source, path string) {
	bind(h.Meta, source, path)
	for i := range h.Interfaces {
		bind(h.Interfaces[i].Meta, source, fmt.Sprintf("%s.interfaces[%d]", path, i))
		bind(h.Interfaces[i].Details.Meta, source, fmt.Sprintf("%s.interfaces[%d].details", path, i))
	}
	if h.Meta != nil {
		for i, m := range h.Macros {
			h.Meta.Fields["macros."+m.Macro] = []Location{{Source: source, Path: fmt.Sprintf("%s.macros[%d].value", path, i)}}
		}
	}
	var item func(*exportItem, string)
	item = func(it *exportItem, p string) {
		bind(it.Meta, source, p)
		// Exports omit native defaults; applying the local YAML defaults would
		// silently shorten retention and give dependent prototypes a schedule.
		if it.History == "" {
			it.History = "31d"
			if source.Version == "6.0" {
				it.History = "90d"
			}
		}
		if it.Delay == "" {
			it.Delay = "1m"
			switch it.Type {
			case "DEPENDENT", "18", "NESTED", "23", "SNMP_TRAP", "17":
				it.Delay = "0"
			}
		}
		for i := range it.Prototypes {
			item(&it.Prototypes[i], fmt.Sprintf("%s.item_prototypes[%d]", p, i))
		}
		for i := range it.HostPrototypes {
			bindExport(&it.HostPrototypes[i], source, fmt.Sprintf("%s.host_prototypes[%d]", p, i))
		}
		for i := range it.Triggers {
			bind(it.Triggers[i].Meta, source, fmt.Sprintf("%s.triggers[%d]", p, i))
		}
		for i := range it.TriggerPrototypes {
			bind(it.TriggerPrototypes[i].Meta, source, fmt.Sprintf("%s.trigger_prototypes[%d]", p, i))
		}
	}
	for i := range h.Items {
		item(&h.Items[i], fmt.Sprintf("%s.items[%d]", path, i))
	}
	for i := range h.Rules {
		item(&h.Rules[i], fmt.Sprintf("%s.discovery_rules[%d]", path, i))
	}
	for i := range h.Triggers {
		bind(h.Triggers[i].Meta, source, fmt.Sprintf("%s.triggers[%d]", path, i))
	}
}

func looksLikeJSONObject(b []byte) bool {
	i := 0
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	if i >= len(b) || b[i] != '{' {
		return false
	}
	i++
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	return i < len(b) && (b[i] == '"' || b[i] == '}')
}

func decodeExport(b []byte) (export, error) {
	if looksLikeJSONObject(b) {
		exp, err := decodeJSONExport(b)
		if err == nil {
			return exp, nil
		}
		if _, ok := err.(*importAuditError); ok || json.Valid(b) {
			return exp, err
		}
	}
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("<")) {
		m, e := xmlMap(b)
		if e != nil {
			return export{}, e
		}
		b, e = yaml.Marshal(m)
		if e != nil {
			return export{}, e
		}
	}
	var doc exportDocument

	var node yaml.Node
	if err := yaml.Unmarshal(b, &node); err != nil {
		return export{}, err
	}
	if err := validateYAMLNode(&node); err != nil {
		return export{}, err
	}
	if err := node.Decode(&doc); err != nil {
		return export{}, err
	}
	if issues := auditExport(&node, reflect.TypeOf(doc), "", "", "", 1, new(int)); len(issues) > 0 {
		return doc.Export, &importAuditError{Issues: issues}
	}
	return doc.Export, nil
}

func exportFormat(b []byte) string {
	b = bytes.TrimSpace(b)
	if bytes.HasPrefix(b, []byte("<")) {
		return "xml"
	}
	if bytes.HasPrefix(b, []byte("{")) {
		return "json"
	}
	return "yaml"
}

func tagMap(tags []Tag) (Tags, error) {
	if tags == nil {
		return nil, nil
	}
	result := Tags{}
	for _, tag := range tags {
		if tag.Tag == "" {
			return nil, fmt.Errorf("tag name must not be empty")
		}
		result.Add(tag.Tag, tag.Value)
	}
	return result, nil
}
