package config

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type apiNestedRule struct {
	apiItemPrototype
	Host                string `json:"hostid"`
	Flags               string
	Lifetime            string
	LifetimeType        string `json:"lifetime_type"`
	EnabledLifetime     string `json:"enabled_lifetime"`
	EnabledLifetimeType string `json:"enabled_lifetime_type"`
	Filter              *DiscoveryFilter
	MacroPaths          []exportLLDMacro `json:"lld_macro_paths"`
	Overrides           []struct {
		DiscoveryOverride
		Operations []struct {
			OverrideOperation
			Templates []struct {
				ID string `json:"templateid"`
			} `json:"optemplate"`
		} `json:"operations"`
	}
}

func bindAPINestedRules(ctx context.Context, client *apiClient, hosts, roots []string, targets map[string]apiPrototypeTarget, scope string) ([]string, error) {
	query := apiPrototypeQuery(client.version, nil, "itemid hostid key_ flags templateid name type status discover delay lifetime lifetime_type enabled_lifetime enabled_lifetime_type")
	// Flags 3 are definitions. Flags 7 are prototypes already materialized
	// inside a discovered rule, even though they still contain LLD macros.
	query["hostids"], query["filter"] = hosts, map[string]int{"flags": 3}
	query["selectFilter"], query["selectLLDMacroPaths"], query["selectOverrides"], query["selectPreprocessing"] = "extend", "extend", "extend", "extend"
	var rows []apiNestedRule
	if err := getAPI(ctx, client, "discoveryruleprototype.get", query, &rows); err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b apiNestedRule) int { return strings.Compare(a.ID, b.ID) })
	children := map[string][]int{}
	seen := map[string]bool{}
	for i, row := range rows {
		if row.Flags == "7" {
			continue
		}
		parent := row.parentID()
		if row.Flags != "3" || row.ID == "" || row.Key == "" || row.Type != "23" || seen[row.ID] || targets[row.ID].rule != nil || parent == "" {
			return nil, fmt.Errorf("inconsistent API discovery prototype selection")
		}
		seen[row.ID] = true
		children[parent] = append(children[parent], i)
	}
	templates, err := apiNestedOverrideTemplates(ctx, client, rows)
	if err != nil {
		return nil, err
	}
	// The root and every level share one API response. Group once so each
	// definition is visited only under its own parent.
	ids := roots
	for i := 0; i < len(ids); i++ {
		id := ids[i]
		target := targets[id]
		if len(children[id]) == 0 {
			continue
		}
		declared := make(map[string]*Item, len(target.rule.Prototypes))
		for j := range target.rule.Prototypes {
			it := &target.rule.Prototypes[j]
			declared[it.Key] = it
		}
		if target.bindings.items == nil {
			target.bindings.items = map[string]apiObjectBinding{}
		}
		for _, index := range children[id] {
			row := rows[index]
			it := declared[row.Key]
			native := scope + "item-prototype:" + row.ID
			if row.Host != target.owner || target.bindings.items[row.Key].native != "" || it != nil && it.Discovery == nil {
				return nil, fmt.Errorf("host %s: conflicting API discovery prototype %s", target.host.Name, row.Key)
			}
			inherited := apiNonzero(row.Template)
			binding := apiObjectBinding{native: native, prototypes: &apiPrototypeBindings{}}
			if it == nil {
				if !target.inherited || inherited {
					return nil, fmt.Errorf("host %s: discovery prototype %s differs between API and export", target.host.Name, row.Key)
				}
				extra, err := row.definition(native, client.version, templates)
				if err != nil {
					return nil, fmt.Errorf("host %s: %w", target.host.Name, err)
				}
				target.bindings.extraItems = append(target.bindings.extraItems, extra)
				it = &extra
			} else {
				binding.definition = it.SourceID
				if inherited {
					policy, err := row.policy(*it, client.version)
					if err != nil {
						return nil, fmt.Errorf("host %s discovery prototype %s: %w", target.host.Name, row.Key, err)
					}
					binding.policy = policy
				}
			}
			target.bindings.items[row.Key] = binding
			targets[row.ID] = apiPrototypeTarget{host: target.host, rule: it.Discovery, bindings: binding.prototypes, inherited: inherited || target.inherited, owner: target.owner}
			ids = append(ids, row.ID)
		}
	}
	if len(ids)-len(roots) != len(seen) {
		return nil, fmt.Errorf("incomplete API discovery prototype ancestry")
	}
	return ids, nil
}

func (r apiNestedRule) policy(it Item, version string) (*apiHostPolicy, error) {
	p, err := (apiDiscoveryRule{Status: r.Status, Delay: r.Delay, Lifetime: r.Lifetime, LifetimeType: r.LifetimeType,
		EnabledLifetime: r.EnabledLifetime, EnabledLifetimeType: r.EnabledLifetimeType, Filter: r.Filter}).policy(it, version)
	if err != nil {
		return nil, err
	}
	if r.Discover != "0" && r.Discover != "1" {
		return nil, fmt.Errorf("invalid inherited discovery prototype discover setting")
	}
	if discover := r.Discover == "0"; discover != Active(it.Discover) {
		if p == nil {
			p = &apiHostPolicy{source: Source{Kind: "api", Name: "zabbix_api", Version: version}}
		}
		p.discover = &discover
	}
	return p, nil
}

func (r apiNestedRule) definition(source, version string, templates map[string]string) (Item, error) {
	if r.Filter == nil || r.Preprocessing == nil || r.MacroPaths == nil || r.Overrides == nil ||
		(r.Status != "0" && r.Status != "1") || (r.Discover != "0" && r.Discover != "1") ||
		!validAPILLDMode(r.LifetimeType) || !validAPILLDMode(r.EnabledLifetimeType) {
		return Item{}, fmt.Errorf("incomplete API discovery prototype %s", r.Key)
	}
	v, err := r.apiItemPrototype.export("", "", nil, source)
	if err != nil {
		return Item{}, err
	}
	v.Lifetime, v.LifetimeType = r.Lifetime, r.LifetimeType
	v.EnabledLifetime, v.EnabledLifetimeType = r.EnabledLifetime, r.EnabledLifetimeType
	v.Filter, v.LLDMacros = canonicalLLDFilter(r.Filter), r.MacroPaths
	for _, raw := range r.Overrides {
		o := raw.DiscoveryOverride
		o.Filter = canonicalLLDFilter(o.Filter)
		for _, rawOp := range raw.Operations {
			op := rawOp.OverrideOperation
			for _, link := range rawOp.Templates {
				if templates[link.ID] == "" {
					return Item{}, fmt.Errorf("key %s: unresolved override template %s", r.Key, link.ID)
				}
				op.Templates = append(op.Templates, TemplateLink{Name: templates[link.ID]})
			}
			o.Operations = append(o.Operations, op)
		}
		v.Overrides = append(v.Overrides, o)
	}
	it, err := convertDiscovery(v)
	if err != nil {
		return it, err
	}
	it.Meta = apiPrototypeMeta(version, "discoveryruleprototype.get", "key name mode enabled discover value_type delay preprocessing source_id")
	it.Discovery.Meta = apiPrototypeMeta(version, "discoveryruleprototype.get", "lifetime lifetime_type enabled_lifetime enabled_lifetime_type filter macro_paths overrides")
	return it, nil
}

func apiNestedOverrideTemplates(ctx context.Context, client *apiClient, rules []apiNestedRule) (map[string]string, error) {
	var ids []string
	seen := map[string]bool{}
	for _, r := range rules {
		if r.Flags != "3" || apiNonzero(r.Template) {
			continue
		}
		for _, override := range r.Overrides {
			for _, operation := range override.Operations {
				for _, link := range operation.Templates {
					if !seen[link.ID] {
						ids = append(ids, link.ID)
						seen[link.ID] = true
					}
				}
			}
		}
	}
	names := map[string]string{}
	if len(ids) == 0 {
		return names, nil
	}
	var rows []struct {
		ID   string `json:"templateid"`
		Host string
	}
	if err := getAPI(ctx, client, "template.get", map[string]any{"templateids": ids, "output": []string{"templateid", "host"}}, &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !seen[row.ID] || row.Host == "" || names[row.ID] != "" {
			return nil, fmt.Errorf("inconsistent API discovery prototype override templates")
		}
		names[row.ID] = row.Host
	}
	if len(names) != len(ids) {
		return nil, fmt.Errorf("incomplete API discovery prototype override templates")
	}
	return names, nil
}
