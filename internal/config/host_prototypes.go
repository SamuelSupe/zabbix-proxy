package config

import (
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
)

type HostPrototype struct {
	SourceID         string            `yaml:"source_id" json:"source_id,omitempty"`
	ID               string            `yaml:"id" json:"id"`
	Host             Host              `yaml:"configuration" json:"configuration"`
	CustomInterfaces bool              `yaml:"custom_interfaces" json:"custom_interfaces"`
	Discover         *bool             `yaml:"discover" json:"discover,omitempty"`
	TLS              TLS               `yaml:"-" json:"tls"`
	Timezone         string            `yaml:"-" json:"timezone"`
	Templates        []Template        `yaml:"-" json:"template_catalog,omitempty"`
	Macros           map[string]string `yaml:"-" json:"global_macros,omitempty"`
}

func (c *Config) prepareHostPrototypes(owner *Host, cache map[string]string, depth int) error {
	if depth > 8 {
		return fmt.Errorf("nested host prototype depth exceeds eight")
	}
	var prepare func(*Item, int) error
	prepare = func(item *Item, nesting int) error {
		if nesting > 64 {
			return fmt.Errorf("discovery nesting exceeds 64 levels")
		}
		d := item.Discovery
		if d == nil {
			return nil
		}
		for j := range d.Hosts {
			prototype := &d.Hosts[j]
			if prototype.ID == "" {
				prototype.ID = digest([]byte(HostIdentity(*owner) + "\x00" + item.Key + "\x00" + prototype.Host.Name))[:32]
			}
			child := prototype.Host
			inherited := map[string]string{}
			for _, key := range owner.DeclaredMacroKeys {
				inherited[key] = owner.Macros[key]
			}
			local, err := normalizeMacros(child.Macros)
			if err != nil {
				return err
			}
			for key, value := range local {
				inherited[key] = value
			}
			child.Macros = inherited
			if !prototype.CustomInterfaces {
				child.Address = owner.Address
				child.AgentInterfaces = owner.AgentInterfaces
				child.SNMPInterfaces = owner.SNMPInterfaces
			}
			child.Allowed = append([]string(nil), owner.Allowed...)
			child.Transport = owner.Transport
			child.TLSConnect = owner.TLSConnect
			child.TLSAccept = append([]string(nil), owner.TLSAccept...)
			child.PSKIdentity = owner.PSKIdentity
			child.PSKFile = owner.PSKFile
			child.Issuer = owner.Issuer
			child.Subject = owner.Subject
			child.SemanticsVersion = owner.SemanticsVersion
			if err := c.validateTemplateLinks(child); err != nil {
				return err
			}
			expanded, err := c.expandHost(child)
			if err != nil {
				return fmt.Errorf("host prototype %s: %w", child.Name, err)
			}
			if err = c.resolveSecrets(&expanded, cache); err != nil {
				return err
			}
			if err = c.prepareHostPrototypes(&expanded, cache, depth+1); err != nil {
				return err
			}
			catalog, err := c.prototypeCatalog(child, d.Overrides)
			if err != nil {
				return err
			}
			for k := range catalog {
				macros := Host{Name: child.Name, Macros: copyMacros(catalog[k].Macros)}
				if err = c.resolveSecrets(&macros, cache); err != nil {
					return err
				}
				catalog[k].Macros = macros.Macros
			}
			child.Macros = copyMacros(child.Macros)
			if err = c.resolveSecrets(&child, cache); err != nil {
				return err
			}
			globals := Host{Name: child.Name, Macros: copyMacros(c.Macros)}
			if err = c.resolveSecrets(&globals, cache); err != nil {
				return err
			}
			prototype.Host = child
			prototype.Templates = catalog
			prototype.Macros = globals.Macros
			prototype.TLS = c.TLS
			prototype.Host.RegularExpressions = c.RegularExpressions
			prototype.Timezone = owner.Timezone
		}
		for i := range d.Prototypes {
			if err := prepare(&d.Prototypes[i], nesting+1); err != nil {
				return err
			}
		}
		return nil
	}
	for i := range owner.Items {
		if err := prepare(&owner.Items[i], 0); err != nil {
			return err
		}
	}
	return nil
}

func copyMacros(source map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range source {
		out[k] = v
	}
	return out
}

func (c *Config) prototypeCatalog(host Host, overrides []DiscoveryOverride) ([]Template, error) {
	byName := map[string]Template{}
	for _, t := range c.Templates {
		byName[t.Name] = t
	}
	seen := map[string]bool{}
	visiting := map[string]bool{}
	var result []Template
	var visit func(string) error
	var items func([]Item) error
	var actions func([]DiscoveryOverride) error
	actions = func(overrides []DiscoveryOverride) error {
		for _, o := range overrides {
			for _, op := range o.Operations {
				for _, link := range op.Templates {
					if err := visit(link.Name); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	items = func(list []Item) error {
		for _, it := range list {
			if d := it.Discovery; d != nil {
				if err := actions(d.Overrides); err != nil {
					return err
				}
				for _, p := range d.Hosts {
					for _, name := range p.Host.Templates {
						if err := visit(name); err != nil {
							return err
						}
					}
					if err := items(p.Host.Items); err != nil {
						return err
					}
				}
				if err := items(d.Prototypes); err != nil {
					return err
				}
			}
		}
		return nil
	}
	visit = func(name string) error {
		if visiting[name] {
			return fmt.Errorf("host prototype %s: template cycle %s", host.Name, name)
		}
		if seen[name] {
			return nil
		}
		t, ok := byName[name]
		if !ok {
			return fmt.Errorf("host prototype %s: missing template %s", host.Name, name)
		}
		seen[name] = true
		visiting[name] = true
		defer delete(visiting, name)
		for _, parent := range t.Templates {
			if err := visit(parent); err != nil {
				return err
			}
		}
		if err := items(t.Items); err != nil {
			return err
		}
		result = append(result, t)
		return nil
	}
	for _, name := range host.Templates {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	if err := actions(overrides); err != nil {
		return nil, err
	}
	if err := items(host.Items); err != nil {
		return nil, err
	}
	body, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	var detached []Template
	err = json.Unmarshal(body, &detached)
	return detached, err
}

// InstantiateHost expands fields from one discovery row, then uses exactly the
// normal host compiler. Authentication policy comes from the discovery owner.
func InstantiateHost(prototype HostPrototype, macros map[string]string) (Host, error) {
	body, err := json.Marshal(struct {
		Host      Host
		Templates []Template
	}{prototype.Host, prototype.Templates})
	if err != nil {
		return Host{}, err
	}
	var data any
	if err = json.Unmarshal(body, &data); err != nil {
		return Host{}, err
	}
	var expand func(any) (any, error)
	expand = func(value any) (any, error) {
		switch value := value.(type) {
		case string:
			return ExpandLLD(value, macros, false, prototype.Host.SemanticsVersion)
		case []any:
			for i, child := range value {
				v, err := expand(child)
				if err != nil {
					return nil, err
				}
				value[i] = v
			}
		case map[string]any:
			result := make(map[string]any, len(value))
			for key, child := range value {
				if key == "discovery" {
					result[key] = child
					continue
				}
				expandedKey, err := ExpandLLD(key, macros, false, prototype.Host.SemanticsVersion)
				if err != nil {
					return nil, err
				}
				if _, exists := result[expandedKey]; exists || expandedKey == "discovery" && key != expandedKey {
					return nil, fmt.Errorf("duplicate field after discovery macro expansion")
				}
				v, err := expand(child)
				if err != nil {
					return nil, err
				}
				result[expandedKey] = v
			}
			return result, nil
		}
		return value, nil
	}
	data, err = expand(data)
	if err != nil {
		return Host{}, err
	}
	body, err = json.Marshal(data)
	if err != nil {
		return Host{}, err
	}
	var expanded struct {
		Host      Host
		Templates []Template
	}
	if err = json.Unmarshal(body, &expanded); err != nil {
		return Host{}, err
	}
	host := expanded.Host
	host.Name = strings.TrimSpace(host.Name)
	if host.Name == "" || strings.Contains(host.Name, "{#") {
		return host, fmt.Errorf("unresolved discovered hostname")
	}
	// Expand host/port separately because an IPv6 address supplied by LLD needs
	// brackets that were absent while the prototype contained a macro token.
	address := func(original string) (string, error) {
		if original == "" {
			return "", nil
		}
		name, port, err := net.SplitHostPort(original)
		if err != nil {
			return "", err
		}
		name, err = ExpandLLD(name, macros, false, host.SemanticsVersion)
		if err != nil {
			return "", err
		}
		port, err = ExpandLLD(port, macros, false, host.SemanticsVersion)
		if err != nil {
			return "", err
		}
		return net.JoinHostPort(name, port), nil
	}
	host.Address, err = address(prototype.Host.Address)
	if err != nil {
		return host, err
	}
	for i := range host.AgentInterfaces {
		host.AgentInterfaces[i].Address, err = address(prototype.Host.AgentInterfaces[i].Address)
		if err != nil {
			return host, err
		}
	}
	for i := range host.SNMPInterfaces {
		host.SNMPInterfaces[i].Address, err = address(prototype.Host.SNMPInterfaces[i].Address)
		if err != nil {
			return host, err
		}
	}
	enabled := host.Enabled
	host.Enabled = nil
	c := &Config{Timezone: prototype.Timezone, TLS: prototype.TLS, Templates: expanded.Templates, Macros: prototype.Macros, Hosts: []Host{host}, RegularExpressions: prototype.Host.RegularExpressions}
	snap, err := c.Compile()
	if err != nil {
		return host, err
	}
	if len(snap.Hosts) == 0 {
		return host, nil
	}
	child := snap.Hosts[0]
	for i := range child.Items {
		if child.Items[i].Discovery != nil {
			child.Items[i].Discovery, err = ExpandDiscoveryContext(child.Items[i].Discovery, macros, child.SemanticsVersion)
			if err != nil {
				return child, err
			}
		}
	}
	child.Enabled = enabled
	return child, nil
}

func prototypeTemplateNames(document export) []string {
	known := map[string]bool{}
	for _, t := range document.Templates {
		known[t.Template] = true
	}
	missing := map[string]bool{}
	var host func(exportHost)
	var item func(exportItem)
	host = func(h exportHost) {
		for _, it := range h.Items {
			item(it)
		}
		for _, it := range h.Rules {
			item(it)
		}
	}
	item = func(it exportItem) {
		for _, o := range it.Overrides {
			for _, op := range o.Operations {
				for _, link := range op.Templates {
					if !known[link.Name] {
						missing[link.Name] = true
					}
				}
			}
		}
		for _, prototype := range it.HostPrototypes {
			for _, link := range prototype.Templates {
				if !known[link.Name] {
					missing[link.Name] = true
				}
			}
			host(prototype)
		}
		for _, prototype := range it.Prototypes {
			item(prototype)
		}
	}
	for _, h := range document.Hosts {
		host(h)
	}
	for _, h := range document.Templates {
		host(h)
	}
	result := []string{}
	for name := range missing {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

// PrepareHostPrototypes detaches discovery definitions before preparing their
// nested catalogs in the owner's macro context. Validation must use the same
// preparation as compilation, including templates selected only by overrides.
func (c *Config) PrepareHostPrototypes(owner *Host) error {
	body, err := json.Marshal(owner.Items)
	if err != nil {
		return err
	}
	var detached []Item
	if err = json.Unmarshal(body, &detached); err != nil {
		return err
	}
	for i := range detached {
		restoreItemMeta(&detached[i], owner.Items[i])
	}
	owner.Items = detached
	return c.prepareHostPrototypes(owner, map[string]string{}, 0)
}
