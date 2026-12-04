package config

import (
	"context"
	"fmt"
	"slices"
	"strconv"
)

func readAPIHostPrototypes(ctx context.Context, client *apiClient, rules []string, targets map[string]apiPrototypeTarget, scope string) error {
	var values []struct {
		ID                           string `json:"hostid"`
		Template                     string `json:"templateid"`
		CustomInterfaces             string `json:"custom_interfaces"`
		InventoryMode                string `json:"inventory_mode"`
		Host, Name, Status, Discover string
		apiPrototypeParents
		Templates []struct {
			Name string `json:"host"`
		}
		GroupLinks []struct {
			ID string `json:"groupid"`
		}
		GroupPrototypes []struct{ Name string }
		Macros          []exportMacro
		Tags            []Tag
		Interfaces      []exportInterface
	}
	query := apiPrototypeQuery(client.version, rules, "hostid templateid host name status discover custom_interfaces inventory_mode")
	query["selectTemplates"], query["selectGroupLinks"], query["selectGroupPrototypes"] = []string{"host"}, []string{"groupid"}, []string{"name"}
	query["selectMacros"], query["selectTags"], query["selectInterfaces"] = []string{"macro", "value", "type"}, "extend", "extend"
	if err := getAPI(ctx, client, "hostprototype.get", query, &values); err != nil {
		return err
	}
	used, missingGroups := map[string]bool{}, map[string]bool{}
	var extra []int
	for i, p := range values {
		t, ok := targets[p.parentID()]
		if !ok || p.ID == "" || used[p.ID] {
			return fmt.Errorf("inconsistent API host prototype selection")
		}
		binding, declared := t.bindings.hosts[p.Host]
		if binding.native != "" {
			return fmt.Errorf("duplicate API host prototype %s", p.Host)
		}
		used[p.ID] = true
		binding.native = scope + "host-prototype:" + p.ID
		t.bindings.hosts[p.Host] = binding
		if declared {
			if apiNonzero(p.Template) {
				policy, err := newAPIPrototypePolicy(client.version, p.Status, p.Discover)
				if err != nil {
					return fmt.Errorf("host %s host prototype %s: %w", t.host.Name, p.Host, err)
				}
				binding.policy = policy
				t.bindings.hosts[p.Host] = binding
			}
			continue
		}
		if !t.inherited || apiNonzero(p.Template) {
			return fmt.Errorf("host %s: host prototype %s differs between API and export", t.host.Name, p.Host)
		}
		extra = append(extra, i)
		for _, g := range p.GroupLinks {
			missingGroups[g.ID] = true
		}
	}
	groups := map[string]string{}
	if len(missingGroups) > 0 {
		var ids []string
		for id := range missingGroups {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		var rows []struct {
			ID   string `json:"groupid"`
			Name string
		}
		if err := getAPI(ctx, client, "hostgroup.get", map[string]any{"groupids": ids, "output": []string{"groupid", "name"}}, &rows); err != nil {
			return err
		}
		for _, g := range rows {
			if !missingGroups[g.ID] || g.Name == "" || groups[g.ID] != "" {
				return fmt.Errorf("inconsistent API host prototype groups")
			}
			groups[g.ID] = g.Name
		}
		if len(groups) != len(missingGroups) {
			return fmt.Errorf("incomplete API host prototype groups")
		}
	}
	for _, i := range extra {
		p := values[i]
		t := targets[p.parentID()]
		for i := range p.Interfaces {
			p.Interfaces[i].Ref = "if" + strconv.Itoa(i+1)
		}
		host, err := convertHost(exportHost{Host: p.Host, Name: p.Name, Status: p.Status, InventoryMode: p.InventoryMode,
			Macros: p.Macros, Tags: p.Tags, Interfaces: p.Interfaces})
		if err != nil {
			return err
		}
		host.Meta = apiPrototypeMeta(client.version, "hostprototype.get", "host name enabled inventory_mode macros tags agent_interfaces snmp_interfaces groups templates")
		for _, template := range p.Templates {
			host.Templates = append(host.Templates, template.Name)
		}
		for _, g := range p.GroupLinks {
			host.Groups = append(host.Groups, groups[g.ID])
		}
		for _, g := range p.GroupPrototypes {
			host.Groups = append(host.Groups, g.Name)
		}
		discover := p.Discover != "1"
		id := t.bindings.hosts[p.Host].native
		t.bindings.extraHosts = append(t.bindings.extraHosts, HostPrototype{ID: id, SourceID: id, Host: host,
			CustomInterfaces: p.CustomInterfaces == "1", Discover: &discover})
	}
	return nil
}

func missingAPIPrototypeTemplates(base *Config) []string {
	known := map[string]bool{}
	for _, t := range base.Templates {
		known[t.Name] = true
	}
	var missing []string
	add := func(name string) {
		if !known[name] {
			known[name] = true
			missing = append(missing, name)
		}
	}
	var visit func(*apiPrototypeBindings)
	visit = func(b *apiPrototypeBindings) {
		if b == nil {
			return
		}
		for _, p := range b.extraHosts {
			for _, name := range p.Host.Templates {
				add(name)
			}
		}
		for _, p := range b.extraItems {
			if p.Discovery == nil {
				continue
			}
			for _, o := range p.Discovery.Overrides {
				for _, op := range o.Operations {
					for _, link := range op.Templates {
						add(link.Name)
					}
				}
			}
		}
		for _, child := range b.items {
			visit(child.prototypes)
		}
	}
	for _, h := range base.Hosts {
		for _, binding := range h.apiItems {
			visit(binding.prototypes)
		}
	}
	slices.Sort(missing)
	return missing
}
