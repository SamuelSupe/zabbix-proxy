package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"zabbix-proxy/internal/native"
)

type ValueMap struct {
	Name     string         `yaml:"name" json:"name"`
	Mappings []ValueMapping `yaml:"mappings" json:"mappings"`
}
type ValueMapping struct {
	Type     string `yaml:"type" json:"type,omitempty"`
	Value    string `yaml:"value" json:"value,omitempty"`
	NewValue string `yaml:"newvalue" json:"newvalue"`
}

func bindValueMaps(h *exportHost) error {
	maps := map[string]*ValueMap{}
	for i := range h.ValueMaps {
		v := &h.ValueMaps[i]
		if _, exists := maps[v.Name]; exists || v.Name == "" {
			return fmt.Errorf("%s: empty or duplicate value map %q", h.Host+h.Template, v.Name)
		}
		if err := prepareItemInventory(&Item{ValueMap: v}); err != nil {
			return fmt.Errorf("%s: %w", h.Host+h.Template, err)
		}
		maps[v.Name] = v
	}
	var bind func(*exportItem) error
	bind = func(it *exportItem) error {
		if name := it.ValueMap.Name; name != "" {
			it.resolvedValueMap = maps[name]
			if it.resolvedValueMap == nil {
				return fmt.Errorf("%s key %s: missing value map %q", h.Host+h.Template, it.Key, name)
			}
		}
		for i := range it.Prototypes {
			if err := bind(&it.Prototypes[i]); err != nil {
				return err
			}
		}
		return nil
	}
	for _, items := range [][]exportItem{h.Items, h.Rules} {
		for i := range items {
			if err := bind(&items[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func prepareItemInventory(it *Item) error {
	var err error
	it.InventoryLink, err = InventoryField(it.InventoryLink)
	if err != nil {
		return err
	}
	if it.InventoryLink != "" && (it.ValueType == "log" || it.Discovery != nil) {
		return fmt.Errorf("inventory_link requires a numeric, string or text item")
	}
	if it.ValueMap != nil {
		seenDefault := false
		for i := range it.ValueMap.Mappings {
			m := &it.ValueMap.Mappings[i]
			switch m.Type {
			case "", "0", "EQUAL":
				m.Type = "EQUAL"
			case "1", "GREATER_OR_EQUAL":
				m.Type = "GREATER_OR_EQUAL"
			case "2", "LESS_OR_EQUAL":
				m.Type = "LESS_OR_EQUAL"
			case "3", "IN_RANGE":
				m.Type = "IN_RANGE"
			case "4", "REGEXP":
				m.Type = "REGEXP"
			case "5", "DEFAULT":
				m.Type = "DEFAULT"
			default:
				return fmt.Errorf("value map %s: invalid mapping type %q", it.ValueMap.Name, m.Type)
			}
			switch m.Type {
			case "REGEXP":
				if _, err := native.Regex(m.Value, ""); err != nil {
					return fmt.Errorf("value map %s: %w", it.ValueMap.Name, err)
				}
			case "GREATER_OR_EQUAL", "LESS_OR_EQUAL":
				if _, err := MappingNumber(m.Value); err != nil {
					return err
				}
			case "IN_RANGE":
				if _, err := MappingRanges(m.Value); err != nil {
					return err
				}
			case "DEFAULT":
				if seenDefault {
					return fmt.Errorf("value map %s: duplicate default mapping", it.ValueMap.Name)
				}
				seenDefault = true
			}
		}
	}
	return nil
}

// MappingNumber accepts the numeric suffixes used by Zabbix value maps.
func MappingNumber(s string) (float64, error) {
	s = strings.TrimSpace(s)
	multiplier := float64(1)
	if len(s) > 0 {
		suffixes := map[byte]float64{'K': 1024, 'M': 1048576, 'G': 1073741824, 'T': 1099511627776, 's': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}
		if n, ok := suffixes[s[len(s)-1]]; ok {
			multiplier = n
			s = s[:len(s)-1]
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	n *= multiplier
	if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
		return 0, fmt.Errorf("invalid value map number %q", s)
	}
	return n, nil
}

func MappingRanges(s string) ([][2]float64, error) {
	var out [][2]float64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		cut := -1
		for i := 1; i < len(part); i++ {
			if part[i] == '-' && part[i-1] != 'e' && part[i-1] != 'E' {
				cut = i
				break
			}
		}
		lo, hi := part, part
		if cut >= 0 {
			lo, hi = part[:cut], part[cut+1:]
		}
		a, err := MappingNumber(lo)
		if err != nil {
			return nil, err
		}
		b, err := MappingNumber(hi)
		if err != nil {
			return nil, err
		}
		if a > b {
			return nil, fmt.Errorf("invalid descending value map range %q", part)
		}
		out = append(out, [2]float64{a, b})
	}
	return out, nil
}
