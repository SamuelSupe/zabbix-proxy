package config

import (
	"fmt"
	"gopkg.in/yaml.v3"
)

// Override operation names follow the Zabbix export contract. Pointer objects
// distinguish an omitted action from an explicit enabled/zero value.
type DiscoveryOverride struct {
	Name       string              `yaml:"name" json:"name"`
	Step       string              `yaml:"step" json:"step"`
	Stop       string              `yaml:"stop" json:"stop,omitempty"`
	Filter     *DiscoveryFilter    `yaml:"filter" json:"filter,omitempty"`
	Operations []OverrideOperation `yaml:"operations" json:"operations"`
}
type OverrideOperation struct {
	Object   string `yaml:"operationobject" json:"operationobject"`
	Operator string `yaml:"operator" json:"operator,omitempty"`
	Value    string `yaml:"value" json:"value,omitempty"`
	Status   *struct {
		Value string `yaml:"status" json:"status"`
	} `yaml:"opstatus" json:"opstatus,omitempty"`
	Discover *struct {
		Value string `yaml:"discover" json:"discover"`
	} `yaml:"opdiscover" json:"opdiscover,omitempty"`
	Period *struct {
		Value string `yaml:"delay" json:"delay"`
	} `yaml:"opperiod" json:"opperiod,omitempty"`
	History *struct {
		Value string `yaml:"history" json:"history"`
	} `yaml:"ophistory" json:"ophistory,omitempty"`
	Severity *struct {
		Value string `yaml:"severity" json:"severity"`
	} `yaml:"opseverity" json:"opseverity,omitempty"`
	// These actions are recognized so unsupported semantics cannot be dropped.
	Trends *struct {
		Value string `yaml:"trends" json:"trends"`
	} `yaml:"optrends" json:"optrends,omitempty"`
	Tags      []Tag              `yaml:"optag" json:"optag,omitempty"`
	Templates []TemplateLink     `yaml:"optemplate" json:"optemplate,omitempty"`
	Inventory *InventoryOverride `yaml:"opinventory" json:"opinventory,omitempty"`
}

type TemplateLink struct {
	Name string `yaml:"name" json:"name"`
}
type InventoryOverride struct {
	Mode string `yaml:"inventory_mode" json:"inventory_mode"`
}

// Zabbix exports flatten operation actions; its API nests them under opstatus,
// opperiod, etc. Normalize both inputs into the same explicit-action model.
func (o *OverrideOperation) UnmarshalYAML(n *yaml.Node) error {
	type operation OverrideOperation
	var raw struct {
		operation     `yaml:",inline"`
		StatusFlat    *string        `yaml:"status"`
		DiscoverFlat  *string        `yaml:"discover"`
		DelayFlat     *string        `yaml:"delay"`
		HistoryFlat   *string        `yaml:"history"`
		SeverityFlat  *string        `yaml:"severity"`
		TrendsFlat    *string        `yaml:"trends"`
		TagsFlat      []Tag          `yaml:"tags"`
		TemplatesFlat []TemplateLink `yaml:"templates"`
		InventoryFlat *string        `yaml:"inventory_mode"`
	}
	if err := n.Decode(&raw); err != nil {
		return err
	}
	*o = OverrideOperation(raw.operation)
	for i := 0; i < len(n.Content); i += 2 {
		switch n.Content[i].Value {
		case "operationobject", "operator", "value", "opstatus", "opdiscover", "opperiod", "ophistory", "opseverity", "optrends", "optag", "optemplate", "opinventory", "status", "discover", "delay", "history", "severity", "trends", "tags", "templates", "inventory_mode":
		default:
			return fmt.Errorf("unknown override action %s", n.Content[i].Value)
		}
	}
	if raw.StatusFlat != nil {
		if o.Status != nil {
			return fmt.Errorf("duplicate override status")
		}
		o.Status = &struct {
			Value string `yaml:"status" json:"status"`
		}{*raw.StatusFlat}
	}
	if raw.DiscoverFlat != nil {
		if o.Discover != nil {
			return fmt.Errorf("duplicate override discover")
		}
		o.Discover = &struct {
			Value string `yaml:"discover" json:"discover"`
		}{*raw.DiscoverFlat}
	}
	if raw.DelayFlat != nil {
		if o.Period != nil {
			return fmt.Errorf("duplicate override delay")
		}
		o.Period = &struct {
			Value string `yaml:"delay" json:"delay"`
		}{*raw.DelayFlat}
	}
	if raw.HistoryFlat != nil {
		if o.History != nil {
			return fmt.Errorf("duplicate override history")
		}
		o.History = &struct {
			Value string `yaml:"history" json:"history"`
		}{*raw.HistoryFlat}
	}
	if raw.SeverityFlat != nil {
		if o.Severity != nil {
			return fmt.Errorf("duplicate override severity")
		}
		o.Severity = &struct {
			Value string `yaml:"severity" json:"severity"`
		}{*raw.SeverityFlat}
	}
	if raw.TrendsFlat != nil {
		if o.Trends != nil {
			return fmt.Errorf("duplicate trends override")
		}
		o.Trends = &struct {
			Value string `yaml:"trends" json:"trends"`
		}{*raw.TrendsFlat}
	}
	if raw.TagsFlat != nil {
		if len(o.Tags) > 0 {
			return fmt.Errorf("duplicate override tags")
		}
		o.Tags = raw.TagsFlat
	}
	if raw.TemplatesFlat != nil {
		if len(o.Templates) > 0 {
			return fmt.Errorf("duplicate override templates")
		}
		o.Templates = raw.TemplatesFlat
	}
	if raw.InventoryFlat != nil {
		if o.Inventory != nil {
			return fmt.Errorf("duplicate override inventory_mode")
		}
		o.Inventory = &InventoryOverride{*raw.InventoryFlat}
	}
	return nil
}
