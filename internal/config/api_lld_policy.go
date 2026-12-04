package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

type apiDiscoveryRule struct {
	ID                  string `json:"itemid"`
	Host                string `json:"hostid"`
	Key                 string `json:"key_"`
	Template            string `json:"templateid"`
	Status, Delay       string
	Lifetime            string
	LifetimeType        string `json:"lifetime_type"`
	EnabledLifetime     string `json:"enabled_lifetime"`
	EnabledLifetimeType string `json:"enabled_lifetime_type"`
	Filter              *DiscoveryFilter
}

type apiDiscoveryPolicy struct {
	lifetime, lifetimeType, enabledLifetime, enabledLifetimeType string
	replaceFilter                                                bool
	filter                                                       *DiscoveryFilter
}

func (r apiDiscoveryRule) bindPolicy(host *Host, item Item, version string) error {
	p, err := r.policy(item, version)
	if err != nil || p == nil {
		return err
	}
	if host.apiItems == nil {
		host.apiItems = map[string]apiObjectBinding{}
	}
	host.apiItems[item.Key] = apiObjectBinding{definition: item.SourceID, policy: p}
	return nil
}

func (r apiDiscoveryRule) policy(item Item, version string) (*apiHostPolicy, error) {
	if r.Filter == nil || r.Delay == "" || r.Lifetime == "" {
		return nil, fmt.Errorf("incomplete inherited LLD policy")
	}
	p := apiHostPolicy{source: Source{Kind: "api", Name: "zabbix_api", Version: version}}
	if err := p.setEnabled(r.Status, item.Enabled); err != nil {
		return nil, fmt.Errorf("invalid inherited LLD status: %w", err)
	}
	p.delay = changedAPIValue(r.Delay, item.Delay)
	discovery := apiDiscoveryPolicy{lifetime: changedAPIValue(r.Lifetime, item.Discovery.Lifetime)}
	if strings.HasPrefix(version, "7.") {
		if !validAPILLDMode(r.LifetimeType) || !validAPILLDMode(r.EnabledLifetimeType) {
			return nil, fmt.Errorf("invalid inherited LLD lifetime type")
		}
		discovery.lifetimeType = changedAPIValue(r.LifetimeType, lifetimeMode(item.Discovery.LifetimeType, "0"))
		discovery.enabledLifetimeType = changedAPIValue(r.EnabledLifetimeType, lifetimeMode(item.Discovery.EnabledLifetimeType, "2"))
		if r.EnabledLifetimeType == "0" {
			if r.EnabledLifetime == "" {
				return nil, fmt.Errorf("incomplete inherited LLD disable lifetime")
			}
			discovery.enabledLifetime = changedAPIValue(r.EnabledLifetime, item.Discovery.EnabledLifetime)
		}
	}
	discovery.filter = canonicalLLDFilter(r.Filter)
	discovery.replaceFilter = !reflect.DeepEqual(discovery.filter, canonicalLLDFilter(item.Discovery.Filter))
	if !discovery.replaceFilter {
		discovery.filter = nil
	}
	if p.enabled == nil && p.delay == "" && discovery == (apiDiscoveryPolicy{}) {
		return nil, nil
	}
	p.discovery = &discovery
	return &p, nil
}

func validAPILLDMode(mode string) bool { return mode == "0" || mode == "1" || mode == "2" }

func (p *apiHostPolicy) applyDiscovery(current *Discovery, method string) *Discovery {
	// Each host can override the same shared template independently.
	out := *current
	fields := p.discovery
	for _, field := range []struct {
		name, value string
		dest        *string
	}{
		{"lifetime", fields.lifetime, &out.Lifetime},
		{"lifetime_type", fields.lifetimeType, &out.LifetimeType},
		{"enabled_lifetime", fields.enabledLifetime, &out.EnabledLifetime},
		{"enabled_lifetime_type", fields.enabledLifetimeType, &out.EnabledLifetimeType},
	} {
		if field.value != "" && p.applyField(&out.Meta, field.name, method+"."+field.name) {
			*field.dest = field.value
		}
	}
	if fields.replaceFilter && p.applyField(&out.Meta, "filter", method+".filter") {
		out.Filter = cloneFilter(fields.filter)
	}
	return &out
}

func lifetimeMode(mode, fallback string) string {
	switch mode {
	case "":
		return fallback
	case "AFTER", "DELETE_AFTER", "DISABLE_AFTER":
		return "0"
	case "NEVER", "DELETE_NEVER", "DISABLE_NEVER":
		return "1"
	case "IMMEDIATELY", "DELETE_IMMEDIATELY", "DISABLE_IMMEDIATELY":
		return "2"
	}
	return mode
}

// API and export use different labels and the API assigns generated IDs to
// filters without a custom expression. Neither difference is a host override.
func canonicalLLDFilter(filter *DiscoveryFilter) *DiscoveryFilter {
	if filter == nil || len(filter.Conditions) == 0 {
		return nil
	}
	out := *filter
	switch out.EvalType {
	case "", "AND_OR":
		out.EvalType = "0"
	case "AND":
		out.EvalType = "1"
	case "OR":
		out.EvalType = "2"
	case "FORMULA", "CUSTOM_EXPRESSION":
		out.EvalType = "3"
	}
	out.Conditions = slices.Clone(filter.Conditions)
	for i := range out.Conditions {
		c := &out.Conditions[i]
		switch c.Operator {
		case "", "MATCHES_REGEX":
			c.Operator = "8"
		case "NOT_MATCHES_REGEX":
			c.Operator = "9"
		case "EXISTS":
			c.Operator = "12"
		case "NOT_EXISTS":
			c.Operator = "13"
		}
		if out.EvalType != "3" {
			c.ID = ""
		}
	}
	return &out
}
