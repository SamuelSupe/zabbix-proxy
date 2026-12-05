package engine

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
)

func overrideBool(s string) (bool, error) {
	switch s {
	case "0", "ENABLED", "DISCOVER", "YES", "true":
		return true, nil
	case "1", "DISABLED", "NO_DISCOVER", "NO", "false":
		return false, nil
	}
	return false, fmt.Errorf("invalid override state %q", s)
}
func overrideStop(s string) (bool, error) {
	switch s {
	case "", "0", "NO", "CONTINUE", "false":
		return false, nil
	case "1", "YES", "STOP", "true":
		return true, nil
	}
	return false, fmt.Errorf("invalid override stop %q", s)
}
func overrideSeverity(s string) (int, error) {
	switch s {
	case "NOT_CLASSIFIED":
		return 0, nil
	case "INFO":
		return 1, nil
	case "WARNING":
		return 2, nil
	case "AVERAGE":
		return 3, nil
	case "HIGH":
		return 4, nil
	case "DISASTER":
		return 5, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 5 {
		return 0, fmt.Errorf("invalid override severity %q", s)
	}
	return n, nil
}
func overrideObject(s string) string {
	switch s {
	case "", "0", "ITEM_PROTOTYPE":
		return "item"
	case "4", "DISCOVERY_PROTOTYPE", "LLD_RULE_PROTOTYPE":
		return "discovery"
	case "3", "HOST_PROTOTYPE":
		return "host"
	case "1", "TRIGGER_PROTOTYPE":
		return "trigger"
	}
	return ""
}
func overrideMatch(op config.OverrideOperation, name string) (bool, error) {
	switch op.Operator {
	case "", "0", "EQUAL":
		return name == op.Value, nil
	case "1", "NOT_EQUAL":
		return name != op.Value, nil
	case "2", "LIKE":
		return strings.Contains(name, op.Value), nil
	case "3", "NOT_LIKE":
		return !strings.Contains(name, op.Value), nil
	case "8", "REGEXP", "MATCHES_REGEX":
		g, e := native.Regex(op.Value, name)
		return g != nil, e
	case "9", "NOT_REGEXP", "NOT_MATCHES_REGEX":
		g, e := native.Regex(op.Value, name)
		return g == nil, e
	}
	return false, fmt.Errorf("unsupported override operator %s", op.Operator)
}
func validateOverrides(h *config.Host, overrides []config.DiscoveryOverride) error {
	steps := map[int]bool{}
	names := map[string]bool{}
	for _, o := range overrides {
		step, err := strconv.Atoi(o.Step)
		if o.Name == "" || names[o.Name] || err != nil || step < 1 || steps[step] {
			return fmt.Errorf("LLD overrides require unique names and positive unique steps")
		}
		names[o.Name] = true
		steps[step] = true
		if _, err := overrideStop(o.Stop); err != nil {
			return err
		}
		dummy := map[string]string{}
		if o.Filter != nil {
			for _, c := range o.Filter.Conditions {
				dummy[c.Macro] = ""
			}
			if _, err := discoveryFilter(h, o.Filter, dummy); err != nil {
				return err
			}
		}
		for _, op := range o.Operations {
			object := overrideObject(op.Object)
			if object == "discovery" && h.SemanticsVersion != "7.4" {
				return fmt.Errorf("discovery prototype overrides require 7.4 semantics")
			}
			if object == "" {
				return fmt.Errorf("unsupported override object %s", op.Object)
			}
			if _, err := overrideMatch(op, ""); err != nil {
				return err
			}
			if op.Status != nil {
				if object == "discovery" {
					return fmt.Errorf("status override is unavailable for discovery prototypes")
				}
				if _, err := overrideBool(op.Status.Value); err != nil {
					return err
				}
			}
			if op.Discover != nil {
				if _, err := overrideBool(op.Discover.Value); err != nil {
					return err
				}
			}
			if op.Severity != nil {
				if object != "trigger" {
					return fmt.Errorf("severity override requires trigger prototype")
				}
				if _, err := overrideSeverity(op.Severity.Value); err != nil {
					return err
				}
			}
			if (op.Period != nil || op.History != nil || op.Trends != nil) && object != "item" {
				return fmt.Errorf("period/history override requires item prototype")
			}
			if op.Tags != nil && object != "item" && object != "trigger" && object != "host" {
				return fmt.Errorf("tags override requires item or trigger prototype")
			}
			if op.Templates != nil || op.Inventory != nil {
				if object != "host" {
					return fmt.Errorf("template/inventory override requires host prototype")
				}
				if op.Inventory != nil {
					if _, err := inventoryMode(op.Inventory.Mode); err != nil {
						return err
					}
				}
				for _, link := range op.Templates {
					if link.Name == "" {
						return fmt.Errorf("host template override requires template name")
					}
				}
			}
		}
	}
	return nil
}
func sortedOverrides(d *config.Discovery) []config.DiscoveryOverride {
	if len(d.Overrides) == 0 {
		return nil
	}
	ordered := append([]config.DiscoveryOverride(nil), d.Overrides...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, _ := strconv.Atoi(ordered[i].Step)
		b, _ := strconv.Atoi(ordered[j].Step)
		return a < b
	})
	return ordered
}
func rowOverrides(h *config.Host, ordered []config.DiscoveryOverride, filterPatterns [][]string, macros map[string]string, diagnostics *discoveryErrors) ([]config.OverrideOperation, error) {
	if len(ordered) == 0 {
		return nil, nil
	}
	var result []config.OverrideOperation
	for idx, o := range ordered {
		var patterns []string
		if idx < len(filterPatterns) {
			patterns = filterPatterns[idx]
		}
		match, err := discoveryFilterPrepared(h, o.Filter, patterns, macros)
		if err != nil {
			var unknown *lldFilterUnknown
			if errors.As(err, &unknown) {
				diagnostics.add(fmt.Sprintf("override %s: %s", o.Name, err))
				continue
			}
			return nil, err
		}
		if !match {
			continue
		}
		result = append(result, o.Operations...)
		stop, _ := overrideStop(o.Stop)
		if stop {
			break
		}
	}
	return result, nil
}
func overrideItem(it *config.Item, ops []config.OverrideOperation) error {
	for _, op := range ops {
		object := "item"
		if it.Discovery != nil {
			object = "discovery"
		}
		if overrideObject(op.Object) != object {
			continue
		}
		match, err := overrideMatch(op, it.Name)
		if err != nil {
			return err
		}
		if !match {
			continue
		}
		if op.Status != nil {
			v, _ := overrideBool(op.Status.Value)
			it.Enabled = &v
		}
		if op.Discover != nil {
			v, _ := overrideBool(op.Discover.Value)
			it.Discover = &v
		}
		if op.Period != nil {
			it.Delay = op.Period.Value
		}
		if op.History != nil {
			it.History = op.History.Value
		}
		if op.Trends != nil {
			it.Trends = op.Trends.Value
		}
		if len(op.Tags) > 0 {
			if it.Tags == nil {
				it.Tags = config.Tags{}
			}
			for _, tag := range op.Tags {
				it.Tags.Add(tag.Tag, tag.Value)
			}
		}
	}
	return nil
}
func overrideTrigger(t *config.Trigger, ops []config.OverrideOperation) error {
	for _, op := range ops {
		if overrideObject(op.Object) != "trigger" {
			continue
		}
		match, err := overrideMatch(op, t.Name)
		if err != nil {
			return err
		}
		if !match {
			continue
		}
		if op.Status != nil {
			v, _ := overrideBool(op.Status.Value)
			t.Enabled = &v
		}
		if op.Discover != nil {
			v, _ := overrideBool(op.Discover.Value)
			t.Discover = &v
		}
		if op.Severity != nil {
			t.Severity, _ = overrideSeverity(op.Severity.Value)
		}
		if len(op.Tags) > 0 {
			if t.Tags == nil {
				t.Tags = config.Tags{}
			}
			for _, tag := range op.Tags {
				t.Tags.Add(tag.Tag, tag.Value)
			}
		}
	}
	return nil
}

func inventoryMode(value string) (string, error) {
	return config.NormalizeInventoryMode(value)
}
func overrideHost(p *config.HostPrototype, ops []config.OverrideOperation, name string) error {
	if len(ops) == 0 {
		return nil
	}
	p.Host.Tags = config.MergeTags(p.Host.Tags)
	p.Host.Templates = append([]string(nil), p.Host.Templates...)
	for _, op := range ops {
		if overrideObject(op.Object) != "host" {
			continue
		}
		match, err := overrideMatch(op, name)
		if err != nil {
			return err
		}
		if !match {
			continue
		}
		if op.Status != nil {
			v, _ := overrideBool(op.Status.Value)
			p.Host.Enabled = &v
		}
		if op.Discover != nil {
			v, _ := overrideBool(op.Discover.Value)
			p.Discover = &v
		}
		if op.Inventory != nil {
			p.Host.InventoryMode, err = inventoryMode(op.Inventory.Mode)
			if err != nil {
				return err
			}
		}
		for _, tag := range op.Tags {
			p.Host.Tags.Add(tag.Tag, tag.Value)
		}
		for _, link := range op.Templates {
			found := false
			for _, name := range p.Host.Templates {
				found = found || name == link.Name
			}
			if !found {
				p.Host.Templates = append(p.Host.Templates, link.Name)
			}
		}
	}
	return nil
}
