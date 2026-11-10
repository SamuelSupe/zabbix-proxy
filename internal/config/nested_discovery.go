package config

import (
	"encoding/json"
	"fmt"
)

// Official exports store discovery prototypes in the host's flat discovery_rules
// list. Rebuild that tree before conversion, preserving ordinary prototype fields.
func nestDiscoveryRules(rules []exportItem) ([]exportItem, error) {
	byKey, children := map[string]exportItem{}, map[string][]string{}
	for _, rule := range rules {
		if _, exists := byKey[rule.Key]; exists {
			return nil, fmt.Errorf("duplicate discovery key %s", rule.Key)
		}
		byKey[rule.Key] = rule
		children[rule.ParentDiscovery.Key] = append(children[rule.ParentDiscovery.Key], rule.Key)
	}
	visited := map[string]bool{}
	var build func(string, int) (exportItem, error)
	build = func(key string, depth int) (exportItem, error) {
		if visited[key] || depth > 64 {
			return exportItem{}, fmt.Errorf("discovery prototype cycle or nesting exceeds 64 levels")
		}
		visited[key] = true
		rule := byKey[key]
		for _, child := range children[key] {
			v, err := build(child, depth+1)
			if err != nil {
				return rule, err
			}
			rule.nestedRules = append(rule.nestedRules, v)
		}
		return rule, nil
	}
	var roots []exportItem
	for _, key := range children[""] {
		v, err := build(key, 0)
		if err != nil {
			return nil, err
		}
		roots = append(roots, v)
	}
	if len(visited) != len(rules) {
		return nil, fmt.Errorf("discovery prototype has a missing parent or cyclic parent reference")
	}
	return roots, nil
}

// ExpandDiscoveryContext freezes known ancestor values in prototype fields.
// Native nested rules materialize these definitions before processing child rows;
// a child can override fallback macro values, but cannot rewrite frozen fields.
func ExpandDiscoveryContext(d *Discovery, macros map[string]string, profile string) (*Discovery, error) {
	body, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	var result Discovery
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	if err := FreezeDiscoveryContext(&result, macros, profile); err != nil {
		return nil, err
	}
	return &result, nil
}

// FreezeDiscoveryContext binds ancestor macros in an owned discovery definition.
func FreezeDiscoveryContext(d *Discovery, macros map[string]string, profile string) error {
	d.Context = copyMacros(macros)
	return freezeNestedPrototypes(d, macros, profile)
}

// ExpandItemLLD expands executable fields after name-based override matching.
// The same substitutions freeze known ancestor macros into nested prototypes.
func ExpandItemLLD(it *Item, macros map[string]string, profile string) error {
	for _, field := range []*string{&it.PreviousKey, &it.Key, &it.Master, &it.Delay, &it.Timeout, &it.History, &it.Trends, &it.Formula, &it.SNMPOID, &it.LogTimeFormat, &it.Source, &it.Service, &it.SNMPInterface, &it.AgentInterface, &it.Units, &it.Measurement, &it.Field} {
		v, err := ExpandLLD(*field, macros, false, profile)
		if err != nil {
			return err
		}
		*field = v
	}
	for i := range it.Preprocessing {
		step := &it.Preprocessing[i]
		v, err := ExpandLLD(step.ErrorValue, macros, false, profile)
		if err != nil {
			return err
		}
		step.ErrorValue = v
		for j, p := range step.Params {
			v, err := ExpandLLD(p, macros, j == 0 && (step.Type == "JSONPATH" || step.Type == "ERROR_FIELD_JSON"), profile)
			if err != nil {
				return err
			}
			step.Params[j] = v
		}
	}
	tags, err := it.Tags.Expand(func(v string) (string, error) { return ExpandLLD(v, macros, false, profile) })
	if err != nil {
		return err
	}
	it.Tags = tags
	return nil
}

func freezeNestedPrototypes(d *Discovery, macros map[string]string, profile string) error {
	for i := range d.Prototypes {
		it := &d.Prototypes[i]
		name, err := ExpandLLD(it.Name, macros, false, profile)
		if err != nil {
			return err
		}
		it.Name = name
		if err := ExpandItemLLD(it, macros, profile); err != nil {
			return err
		}
		if it.Discovery != nil {
			if err := freezeNestedPrototypes(it.Discovery, macros, profile); err != nil {
				return err
			}
		}
	}
	for i := range d.Triggers {
		tr := &d.Triggers[i]
		for _, field := range []*string{&tr.Name, &tr.EventName, &tr.Expression, &tr.Recovery} {
			v, err := ExpandLLD(*field, macros, false, profile)
			if err != nil {
				return err
			}
			*field = v
		}
		for j, dep := range tr.Dependencies {
			v, err := ExpandLLD(dep, macros, false, profile)
			if err != nil {
				return err
			}
			tr.Dependencies[j] = v
		}
		tags, err := tr.Tags.Expand(func(v string) (string, error) { return ExpandLLD(v, macros, false, profile) })
		if err != nil {
			return err
		}
		tr.Tags = tags
	}
	return nil
}
