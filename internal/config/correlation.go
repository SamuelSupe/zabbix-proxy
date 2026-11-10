package config

import (
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"sort"
	"strconv"
	"strings"
)

type Correlation struct {
	Meta        *Metadata              `yaml:"-" json:"-"`
	SourceID    string                 `yaml:"source_id" json:"source_id,omitempty"`
	Name        string                 `yaml:"name" json:"name"`
	Description string                 `yaml:"description" json:"description,omitempty"`
	Status      string                 `yaml:"status" json:"status,omitempty"`
	Filter      CorrelationFilter      `yaml:"filter" json:"filter"`
	Operations  []CorrelationOperation `yaml:"operations" json:"operations"`
}
type CorrelationFilter struct {
	EvalType   string                 `yaml:"evaltype" json:"evaltype"`
	Formula    string                 `yaml:"formula" json:"formula,omitempty"`
	Conditions []CorrelationCondition `yaml:"conditions" json:"conditions"`
}
type CorrelationCondition struct {
	Type     string `yaml:"type" json:"type"`
	Tag      string `yaml:"tag" json:"tag,omitempty"`
	OldTag   string `yaml:"oldtag" json:"oldtag,omitempty"`
	NewTag   string `yaml:"newtag" json:"newtag,omitempty"`
	Value    string `yaml:"value" json:"value,omitempty"`
	Group    string `yaml:"group" json:"group,omitempty"`
	GroupID  string `yaml:"groupid" json:"groupid,omitempty"`
	Operator string `yaml:"operator" json:"operator,omitempty"`
	ID       string `yaml:"formulaid" json:"formulaid,omitempty"`
}
type CorrelationOperation struct {
	Type string `yaml:"type" json:"type"`
}

func (c *Correlation) UnmarshalYAML(n *yaml.Node) error {
	type plain Correlation
	var v plain
	m, e := capture(n, true, &v)
	*c = Correlation(v)
	c.Meta = m
	return e
}
func (c Correlation) Active() bool { return c.Status == "" || c.Status == "0" || c.Status == "ENABLED" }
func (c Correlation) Identity() string {
	if c.SourceID != "" {
		return c.SourceID
	}
	return digest([]byte("correlation\x00" + c.Name))[:32]
}
func normalizeCorrelations(source []Correlation) ([]Correlation, error) {
	body, e := json.Marshal(source)
	if e != nil {
		return nil, e
	}
	var rules []Correlation
	if e = json.Unmarshal(body, &rules); e != nil {
		return nil, e
	}
	names := map[string]bool{}
	ids := map[string]bool{}
	for i := range rules {
		c := &rules[i]
		c.Meta = source[i].Meta
		if c.Name == "" || names[c.Name] {
			return nil, fmt.Errorf("correlation names must be nonempty and unique")
		}
		names[c.Name] = true
		if c.SourceID != "" {
			if ids[c.SourceID] {
				return nil, fmt.Errorf("correlation source IDs must be unique")
			}
			ids[c.SourceID] = true
		}
		if c.Status == "ENABLED" || c.Status == "" {
			c.Status = "0"
		}
		if c.Status == "DISABLED" {
			c.Status = "1"
		}
		if c.Status != "0" && c.Status != "1" {
			return nil, fmt.Errorf("correlation %s: invalid status", c.Name)
		}
		f := &c.Filter
		for n, v := range map[string]string{"AND_OR": "0", "AND": "1", "OR": "2", "FORMULA": "3", "CUSTOM_EXPRESSION": "3", "": "0"} {
			if f.EvalType == n {
				f.EvalType = v
				break
			}
		}
		if f.EvalType != "0" && f.EvalType != "1" && f.EvalType != "2" && f.EvalType != "3" {
			return nil, fmt.Errorf("correlation %s: invalid evaluation type", c.Name)
		}
		if len(f.Conditions) == 0 || len(f.Conditions) > 100 || len(c.Operations) == 0 || len(c.Operations) > 2 {
			return nil, fmt.Errorf("correlation %s: requires 1..100 conditions and 1..2 operations", c.Name)
		}
		answers := map[string]bool{}
		for j := range f.Conditions {
			v := &f.Conditions[j]
			for n, kind := range []string{"OLD_EVENT_TAG", "NEW_EVENT_TAG", "NEW_EVENT_HOSTGROUP", "EVENT_TAG_PAIR", "OLD_EVENT_TAG_VALUE", "NEW_EVENT_TAG_VALUE"} {
				if v.Type == kind {
					v.Type = strconv.Itoa(n)
				}
			}
			switch v.Type {
			case "0", "1", "4", "5":
				if v.Tag == "" {
					return nil, fmt.Errorf("correlation %s: tag required", c.Name)
				}
			case "2":
				if v.Group == "" {
					return nil, fmt.Errorf("correlation %s: resolved host group name required", c.Name)
				}
			case "3":
				if v.OldTag == "" || v.NewTag == "" {
					return nil, fmt.Errorf("correlation %s: oldtag and newtag required", c.Name)
				}
			default:
				return nil, fmt.Errorf("correlation %s: invalid condition type", c.Name)
			}
			if v.Type == "2" || v.Type == "4" || v.Type == "5" {
				for n, op := range []string{"EQUAL", "NOT_EQUAL", "LIKE", "NOT_LIKE"} {
					if v.Operator == op {
						v.Operator = strconv.Itoa(n)
					}
				}
				if v.Operator == "" {
					v.Operator = "0"
				}
				if v.Operator != "0" && v.Operator != "1" && (v.Type == "2" || v.Operator != "2" && v.Operator != "3") {
					return nil, fmt.Errorf("correlation %s: invalid condition operator", c.Name)
				}
			}
			if v.ID == "" {
				v.ID = "C" + strings.Repeat("A", j+1)
			}
			if strings.Trim(v.ID, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || answers[v.ID] {
				return nil, fmt.Errorf("correlation %s: invalid or duplicate formula ID", c.Name)
			}
			answers[v.ID] = true
		}
		if f.EvalType == "3" {
			if _, e := ConditionFormula(f.Formula, answers); e != nil {
				return nil, fmt.Errorf("correlation %s: %w", c.Name, e)
			}
		}
		seen := map[string]bool{}
		for j := range c.Operations {
			op := &c.Operations[j]
			if op.Type == "CLOSE_OLD" {
				op.Type = "0"
			}
			if op.Type == "CLOSE_NEW" {
				op.Type = "1"
			}
			if op.Type != "0" && op.Type != "1" || seen[op.Type] {
				return nil, fmt.Errorf("correlation %s: invalid or duplicate operation", c.Name)
			}
			seen[op.Type] = true
		}
	}
	if len(rules) > 1000 {
		return nil, fmt.Errorf("correlation rule limit exceeded")
	}
	sort.SliceStable(rules, func(i, j int) bool {
		a, ae := strconv.ParseUint(rules[i].SourceID, 10, 64)
		b, be := strconv.ParseUint(rules[j].SourceID, 10, 64)
		if (ae == nil) != (be == nil) {
			return ae == nil
		}
		if ae == nil && be == nil && a != b {
			return a < b
		}
		return rules[i].Name < rules[j].Name
	})
	return rules, nil
}
func mergeCorrelations(base, local []Correlation) []Correlation {
	out := append([]Correlation(nil), base...)
	for _, v := range local {
		found := false
		for i, b := range out {
			if b.Name == v.Name {
				out[i] = overlay(b, v)
				found = true
				break
			}
		}
		if !found {
			out = append(out, v)
		}
	}
	return out
}
