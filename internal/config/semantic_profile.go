package config

import (
	"fmt"
	"strings"
)

func (c *Config) semanticProfile() (string, error) {
	if c.SemanticsVersion != "" {
		return c.SemanticsVersion, nil
	}
	profile := ""
	for _, source := range c.Sources {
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
