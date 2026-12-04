package config

import (
	"fmt"
	"reflect"
	"slices"
)

// The export describes template defaults. The API reports fields that were
// customized on the inherited object on an individual host.
type apiHostPolicy struct {
	source                 Source
	enabled, discover      *bool
	delay, history, trends string
	discovery              *apiDiscoveryPolicy
	tags                   Tags
	trigger                *Trigger
}

func newAPIPrototypePolicy(version, status, discover string) (*apiHostPolicy, error) {
	if (status != "0" && status != "1") || (discover != "0" && discover != "1") {
		return nil, fmt.Errorf("expected status and discover to be 0 or 1")
	}
	enabled, shouldDiscover := status == "0", discover == "0"
	return &apiHostPolicy{
		source:  Source{Kind: "api", Name: "zabbix_api", Version: version},
		enabled: &enabled, discover: &shouldDiscover,
	}, nil
}

func changedAPIValue(value, template string) string {
	if value == template {
		return ""
	}
	return value
}

func (p *apiHostPolicy) setEnabled(status string, inherited *bool) error {
	if status != "0" && status != "1" {
		return fmt.Errorf("expected 0 or 1")
	}
	enabled := status == "0"
	if enabled != Active(inherited) {
		p.enabled = &enabled
	}
	return nil
}

func (h Host) applyInheritedPolicies(items []Item, triggers []Trigger) {
	for i := range items {
		item := &items[i]
		binding := h.apiItems[item.Key]
		p := binding.policy
		if p == nil || item.SourceID != binding.definition {
			continue
		}
		method := "item.get"
		if item.Discovery != nil && p.discovery != nil {
			method = "discoveryrule.get"
		}
		p.applyItem(item, method)
	}
	for i := range triggers {
		trigger := &triggers[i]
		binding := h.apiTriggers[triggerBindingKey(*trigger)]
		if p := binding.policy; p != nil && trigger.SourceID == binding.definition && p.applyField(&trigger.Meta, "enabled", "trigger.get.status") {
			trigger.Enabled = clonePtr(p.enabled)
		}
	}
}

func (p *apiHostPolicy) applyItem(item *Item, method string) {
	if item.Discovery != nil && p.discovery != nil {
		item.Discovery = p.applyDiscovery(item.Discovery, method)
	}
	for _, field := range []struct {
		key, value string
		dest       *string
	}{
		{"delay", p.delay, &item.Delay},
		{"history", p.history, &item.History},
		{"trends", p.trends, &item.Trends},
	} {
		if field.value != "" && field.value != *field.dest && p.applyField(&item.Meta, field.key, method+"."+field.key) {
			*field.dest = field.value
		}
	}
	p.applyFlags(&item.Meta, &item.Enabled, &item.Discover, method)
	p.applyTags(&item.Meta, &item.Tags, method)
}

func (p *apiHostPolicy) applyFlags(meta **Metadata, enabled, discover **bool, method string) {
	if p.enabled != nil && *p.enabled != Active(*enabled) && p.applyField(meta, "enabled", method+".status") {
		*enabled = clonePtr(p.enabled)
	}
	if p.discover != nil && *p.discover != Active(*discover) && p.applyField(meta, "discover", method+".discover") {
		*discover = clonePtr(p.discover)
	}
}

func (p *apiHostPolicy) applyTags(meta **Metadata, tags *Tags, method string) {
	if p.tags == nil || len(p.tags) == 0 && len(*tags) == 0 || reflect.DeepEqual(p.tags, *tags) {
		return
	}
	if p.applyField(meta, "tags", method+".tags") {
		*tags = MergeTags(p.tags)
	}
}

func (p *apiHostPolicy) applyTriggerPrototype(tr *Trigger) {
	const method = "triggerprototype.get"
	p.applyFlags(&tr.Meta, &tr.Enabled, &tr.Discover, method)
	p.applyTags(&tr.Meta, &tr.Tags, method)
	value := p.trigger
	if tr.Severity != value.Severity && p.applyField(&tr.Meta, "severity", method+".priority") {
		tr.Severity = value.Severity
	}
	if tr.EventMode != value.EventMode && p.applyField(&tr.Meta, "event_mode", method+".type") {
		tr.EventMode = value.EventMode
	}
	if tr.EventName != value.EventName && p.applyField(&tr.Meta, "event_name", method+".event_name") {
		tr.EventName = value.EventName
	}
	if !slices.Equal(tr.Dependencies, value.Dependencies) && p.applyField(&tr.Meta, "dependencies", method+".dependencies") {
		tr.Dependencies = slices.Clone(value.Dependencies)
	}
}

func hasLocalField(meta *Metadata, field string) bool {
	if meta == nil {
		return false
	}
	for _, ref := range meta.Fields[field] {
		if ref.Source.Kind != "api" {
			return true
		}
	}
	return false
}

// Source metadata records explicit local template overrides. Host declarations
// are merged after the native per-host policy and take priority there.
func (p *apiHostPolicy) applyField(meta **Metadata, field, path string) bool {
	if hasLocalField(*meta, field) {
		return false
	}
	*meta = mergeMeta(*meta, &Metadata{Fields: map[string][]Location{field: {{Source: p.source, Path: path}}}})
	return true
}
