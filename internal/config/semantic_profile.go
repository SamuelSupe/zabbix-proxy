package config

import (
	"fmt"
	"strings"
)

func (c *Config) semanticProfile(h Host) (string, error) {
	if c.SemanticsVersion != "" {
		return c.SemanticsVersion, nil
	}
	sources := c.Sources
	// Prefer the exports actually linked to this host, including parent templates.
	// Unrelated imports in the same catalog must not change its execution profile.
	if len(h.Templates) > 0 {
		byName := make(map[string]*Template, len(c.Templates))
		for i := range c.Templates {
			byName[c.Templates[i].Name] = &c.Templates[i]
		}
		var linked []Source
		queue := append([]string(nil), h.Templates...)
		seen := map[string]bool{}
		for len(queue) > 0 {
			name := queue[0]
			queue = queue[1:]
			t := byName[name]
			if seen[name] || t == nil {
				continue
			}
			seen[name] = true
			queue = append(queue, t.Templates...)
			if t.Meta != nil {
				for _, loc := range t.Meta.Fields["name"] {
					if loc.Source.Version != "" {
						linked = append(linked, loc.Source)
					}
				}
			}
		}
		if len(linked) > 0 {
			sources = linked
		}
	}
	profile := ""
	for _, source := range sources {
		parts := strings.Split(source.Version, ".")
		if len(parts) < 2 {
			continue
		}
		version := strings.Join(parts[:2], ".")
		if profile != "" && profile != version {
			return "", fmt.Errorf("mixed Zabbix versions require an explicit semantics_version")
		}
		profile = version
	}
	if profile == "" {
		profile = "7.4"
	}
	return profile, nil
}
func assignItemProfile(it *Item, profile string) {
	it.SemanticsVersion = profile
	if it.Discovery != nil {
		if it.Discovery.Lifetime == "" {
			it.Discovery.Lifetime = "7d"
			if profile == "6.0" {
				it.Discovery.Lifetime = "30d"
			}
		}
		for i := range it.Discovery.Prototypes {
			assignItemProfile(&it.Discovery.Prototypes[i], profile)
		}
	}
}
