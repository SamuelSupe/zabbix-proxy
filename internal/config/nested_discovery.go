package config

import (
	"fmt"
	"net"
	"reflect"
	"strings"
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
	if err := (definitionWalk{}).items([]Item{{Discovery: d}}); err != nil {
		return nil, err
	}
	result := (hostClone{}).discovery(d)
	if result == nil {
		result = &Discovery{}
	}
	if err := FreezeDiscoveryContext(result, macros, profile); err != nil {
		return nil, err
	}
	return result, nil
}

// FreezeDiscoveryContext binds ancestor macros in an owned discovery definition.
func FreezeDiscoveryContext(d *Discovery, macros map[string]string, profile string) error {
	d.Context = copyMacros(macros)
	return freezeNestedPrototypes(d, macros, profile, nil)
}

// ExpandItemLLD expands executable fields after name-based override matching.
// The same substitutions freeze known ancestor macros into nested prototypes.
func ExpandItemLLD(it *Item, macros map[string]string, profile string) error {
	for _, field := range []*string{&it.PreviousKey, &it.Key, &it.Master, &it.Delay, &it.Timeout, &it.History, &it.Trends, &it.Formula, &it.SNMPOID, &it.LogTimeFormat, &it.Source, &it.Service, &it.SNMPInterface, &it.AgentInterface, &it.ICMPInterface, &it.Units, &it.Measurement, &it.Field} {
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

func expandHostPortLLD(original string, macros map[string]string, profile string) (string, error) {
	if original == "" {
		return "", nil
	}
	name, port, err := net.SplitHostPort(original)
	if err != nil {
		expanded, expandErr := ExpandLLD(original, macros, false, profile)
		if expandErr != nil {
			return "", expandErr
		}
		if strings.Contains(expanded, "{$") || strings.Contains(expanded, "{#") {
			return expanded, nil
		}
		name, port, err = net.SplitHostPort(expanded)
		if err != nil {
			return expanded, nil
		}
		return net.JoinHostPort(name, port), nil
	}
	name, err = ExpandLLD(name, macros, false, profile)
	if err != nil {
		return "", err
	}
	port, err = ExpandLLD(port, macros, false, profile)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(name, port), nil
}

func freezeFilterLLD(f *DiscoveryFilter, expand func(string) (string, error)) error {
	if f == nil {
		return nil
	}
	for i := range f.Conditions {
		v, err := expand(f.Conditions[i].Value)
		if err != nil {
			return err
		}
		f.Conditions[i].Value = v
	}
	return nil
}

func freezeNestedPrototypes(d *Discovery, macros map[string]string, profile string, seenCatalogs map[catalogIdentity]bool) error {
	expand := func(v string) (string, error) { return ExpandLLD(v, macros, false, profile) }
	for _, field := range []*string{&d.Lifetime, &d.EnabledLifetime} {
		v, err := expand(*field)
		if err != nil {
			return err
		}
		*field = v
	}
	if err := freezeFilterLLD(d.Filter, expand); err != nil {
		return err
	}
	for i := range d.Overrides {
		o := &d.Overrides[i]
		if err := freezeFilterLLD(o.Filter, expand); err != nil {
			return err
		}
		for j := range o.Operations {
			op := &o.Operations[j]
			v, err := expand(op.Value)
			if err != nil {
				return err
			}
			op.Value = v
			for _, target := range []*string{
				func() *string {
					if op.Status != nil {
						return &op.Status.Value
					}
					return nil
				}(),
				func() *string {
					if op.Discover != nil {
						return &op.Discover.Value
					}
					return nil
				}(),
				func() *string {
					if op.Period != nil {
						return &op.Period.Value
					}
					return nil
				}(),
				func() *string {
					if op.History != nil {
						return &op.History.Value
					}
					return nil
				}(),
				func() *string {
					if op.Severity != nil {
						return &op.Severity.Value
					}
					return nil
				}(),
				func() *string {
					if op.Trends != nil {
						return &op.Trends.Value
					}
					return nil
				}(),
				func() *string {
					if op.Inventory != nil {
						return &op.Inventory.Mode
					}
					return nil
				}(),
			} {
				if target != nil {
					v, err := expand(*target)
					if err != nil {
						return err
					}
					*target = v
				}
			}
			for k := range op.Tags {
				if op.Tags[k].Tag, err = expand(op.Tags[k].Tag); err != nil {
					return err
				}
				if op.Tags[k].Value, err = expand(op.Tags[k].Value); err != nil {
					return err
				}
			}
			for k := range op.Templates {
				if op.Templates[k].Name, err = expand(op.Templates[k].Name); err != nil {
					return err
				}
			}
		}
	}
	for i := range d.Hosts {
		hp := &d.Hosts[i]
		origAddr := hp.Host.Address
		origAgentAddrs := make([]string, len(hp.Host.AgentInterfaces))
		for k := range hp.Host.AgentInterfaces {
			origAgentAddrs[k] = hp.Host.AgentInterfaces[k].Address
		}
		origSNMPAddrs := make([]string, len(hp.Host.SNMPInterfaces))
		for k := range hp.Host.SNMPInterfaces {
			origSNMPAddrs[k] = hp.Host.SNMPInterfaces[k].Address
		}
		regex := hp.Host.RegularExpressions
		hp.Host.RegularExpressions = nil
		if err := expandPrototypeStrings(reflect.ValueOf(&hp.Host).Elem(), expand); err != nil {
			hp.Host.RegularExpressions = regex
			return err
		}
		hp.Host.RegularExpressions = regex
		var err error
		if hp.Host.Address, err = expandHostPortLLD(origAddr, macros, profile); err != nil {
			return err
		}
		for k := range hp.Host.AgentInterfaces {
			if hp.Host.AgentInterfaces[k].Address, err = expandHostPortLLD(origAgentAddrs[k], macros, profile); err != nil {
				return err
			}
		}
		for k := range hp.Host.SNMPInterfaces {
			if hp.Host.SNMPInterfaces[k].Address, err = expandHostPortLLD(origSNMPAddrs[k], macros, profile); err != nil {
				return err
			}
		}
		if len(hp.Templates) > 0 {
			cid := catalogIdentity{&hp.Templates[0], len(hp.Templates)}
			if seenCatalogs == nil {
				seenCatalogs = make(map[catalogIdentity]bool, 4)
			}
			if !seenCatalogs[cid] {
				seenCatalogs[cid] = true
				if err := expandPrototypeStrings(reflect.ValueOf(hp.Templates), expand); err != nil {
					return err
				}
				for t := range hp.Templates {
					for k := range hp.Templates[t].Items {
						if hp.Templates[t].Items[k].Discovery != nil {
							if err := freezeNestedPrototypes(hp.Templates[t].Items[k].Discovery, macros, profile, seenCatalogs); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		for k := range hp.Host.Items {
			if hp.Host.Items[k].Discovery != nil {
				if err := freezeNestedPrototypes(hp.Host.Items[k].Discovery, macros, profile, seenCatalogs); err != nil {
					return err
				}
			}
		}
	}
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
			if err := freezeNestedPrototypes(it.Discovery, macros, profile, seenCatalogs); err != nil {
				return err
			}
		}
	}
	for i := range d.Triggers {
		tr := &d.Triggers[i]
		for _, field := range []*string{&tr.Name, &tr.EventName} {
			v, err := expand(*field)
			if err != nil {
				return err
			}
			*field = v
		}
		if err := ExpandTriggerExpressions(tr, expand); err != nil {
			return err
		}
		tags, err := tr.Tags.Expand(expand)
		if err != nil {
			return err
		}
		tr.Tags = tags
	}
	return nil
}
