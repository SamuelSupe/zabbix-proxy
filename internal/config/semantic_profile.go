package config

import (
	"fmt"
	"strings"
)

func (c *Config) semanticProfile(h Host) (string, error) {
	byName := make(map[string]*Template, len(c.Templates))
	for i := range c.Templates {
		byName[c.Templates[i].Name] = &c.Templates[i]
	}
	return resolveSemanticProfile(c.SemanticsVersion, c.Sources, byName, h)
}

func (c *configPass) semanticProfile(h Host) (string, error) {
	return resolveSemanticProfile(c.SemanticsVersion, c.Sources, c.templates, h)
}

func resolveSemanticProfile(explicit string, allSources []Source, byName map[string]*Template, h Host) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	// Prefer versioned exports actually bound to this host (host export itself
	// plus linked parent templates) so unrelated imports in the same catalog
	// do not alter or conflict with this host's execution profile.
	var linked []Source
	if h.Meta != nil {
		for _, loc := range h.Meta.Fields["host"] {
			if loc.Source.Version != "" {
				linked = append(linked, loc.Source)
			}
		}
	}
	if len(h.Templates) > 0 {
		queue := append([]string(nil), h.Templates...)
		seen := make(map[string]bool, len(h.Templates))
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
	}
	if len(linked) > 0 {
		return profileFromSources(linked, true)
	}
	// A host without versioned host/template metadata inherits a single
	// unambiguous catalog version, or defaults to 7.4 when unrelated exports
	// of different versions coexist in the catalog.
	profile, err := profileFromSources(allSources, false)
	if err != nil {
		return "7.4", nil
	}
	return profile, nil
}

func profileFromSources(sources []Source, strictMixed bool) (string, error) {
	profile := ""
	for _, source := range sources {
		parts := strings.Split(source.Version, ".")
		if len(parts) < 2 {
			continue
		}
		version := strings.Join(parts[:2], ".")
		if profile != "" && profile != version {
			if strictMixed {
				return "", fmt.Errorf("mixed Zabbix versions require an explicit semantics_version")
			}
			return "7.4", nil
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
