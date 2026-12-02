package config

import (
	"context"
	"fmt"
	"net"
	"reflect"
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

func (c *configPass) prepareHostPrototypes(owner *Host, inspect bool, depth int, validations *int) error {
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
			if err := c.ctx.Err(); err != nil {
				return err
			}
			*validations++
			if *validations > 1000 {
				return fmt.Errorf("host prototype validation limit of 1000 exceeded")
			}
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
			if err = c.resolveSecrets(&expanded, inspect); err != nil {
				return err
			}
			if err = c.prepareHostPrototypes(&expanded, inspect, depth+1, validations); err != nil {
				return err
			}
			catalog, err := c.prototypeCatalog(child, d.Overrides)
			if err != nil {
				return err
			}
			for k := range catalog {
				macros := Host{Name: child.Name, Macros: copyMacros(catalog[k].Macros)}
				if err = c.resolveSecrets(&macros, inspect); err != nil {
					return err
				}
				catalog[k].Macros = macros.Macros
				if inspect {
					if err := c.redactPrototypeDefinitions(catalog[k].Items); err != nil {
						return err
					}
				}
			}
			child.Macros = copyMacros(child.Macros)
			if err = c.resolveSecrets(&child, inspect); err != nil {
				return err
			}
			globals := Host{Name: child.Name, Macros: copyMacros(c.Macros)}
			if err = c.resolveSecrets(&globals, inspect); err != nil {
				return err
			}
			if inspect {
				if err := c.redactPrototypeDefinitions(child.Items); err != nil {
					return err
				}
			}
			prototype.Host = child
			prototype.Templates = catalog
			prototype.Macros = globals.Macros
			prototype.TLS = c.TLS
			prototype.Host.RegularExpressions = expanded.RegularExpressions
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

// Catalogs store the uninstantiated definitions too. In particular a linked
// template can contain a second generation with its own custom SNMP credentials.
func (c *configPass) redactPrototypeDefinitions(items []Item) error {
	for _, item := range items {
		d := item.Discovery
		if d == nil {
			continue
		}
		for i := range d.Hosts {
			h := &d.Hosts[i].Host
			if err := c.resolveSecrets(h, true); err != nil {
				return err
			}
			if err := c.redactPrototypeDefinitions(h.Items); err != nil {
				return err
			}
		}
		if err := c.redactPrototypeDefinitions(d.Prototypes); err != nil {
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

func (c *configPass) prototypeCatalog(host Host, overrides []DiscoveryOverride) ([]Template, error) {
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
		t, ok := c.templates[name]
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
		if err := (definitionWalk{}).items(t.Items); err != nil {
			return err
		}
		if err := items(t.Items); err != nil {
			return err
		}
		result = append(result, *t)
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
	return cloneSlice(result, (hostClone{}).template), nil
}

// InstantiateHost expands fields from one discovery row, then uses exactly the
// normal host compiler. Authentication policy comes from the discovery owner.
func InstantiateHost(prototype HostPrototype, macros map[string]string) (Host, error) {
	walk := definitionWalk{}
	if err := walk.host(&prototype.Host); err != nil {
		return Host{}, err
	}
	for i := range prototype.Templates {
		if err := walk.items(prototype.Templates[i].Items); err != nil {
			return Host{}, err
		}
	}
	clone := hostClone{}
	host := clone.host(prototype.Host)
	templates := cloneSlice(prototype.Templates, clone.template)
	expand := func(value string) (string, error) {
		return ExpandLLD(value, macros, false, prototype.Host.SemanticsVersion)
	}
	if err := expandPrototypeStrings(reflect.ValueOf(&host).Elem(), expand); err != nil {
		return Host{}, err
	}
	if err := expandPrototypeStrings(reflect.ValueOf(templates), expand); err != nil {
		return Host{}, err
	}
	var err error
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
	c := &Config{Timezone: prototype.Timezone, TLS: prototype.TLS, Templates: templates, Macros: prototype.Macros, Hosts: []Host{host}, RegularExpressions: prototype.Host.RegularExpressions}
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
	if err := (definitionWalk{}).items(owner.Items); err != nil {
		return err
	}
	owner.Items = cloneSlice(owner.Items, (hostClone{metadata: true}).item)
	p := newConfigPass(context.Background(), c)
	defer p.close()
	return p.prepareHostPrototypes(owner, false, 0, &p.validated)
}

func expandPrototypeStrings(v reflect.Value, expand func(string) (string, error)) error {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			return expandPrototypeStrings(v.Elem(), expand)
		}
	case reflect.String:
		if strings.Contains(v.String(), "{") {
			text, err := expand(v.String())
			if err != nil {
				return err
			}
			v.SetString(text)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || f.Tag.Get("json") == "-" || f.Name == "Discovery" {
				continue
			}
			if err := expandPrototypeStrings(v.Field(i), expand); err != nil {
				return err
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			if err := expandPrototypeStrings(v.Index(i), expand); err != nil {
				return err
			}
		}
	case reflect.Map:
		if v.Len() == 0 {
			return nil
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			name, err := expand(key)
			if err != nil {
				return err
			}
			k := reflect.ValueOf(name)
			if out.MapIndex(k).IsValid() || name == "discovery" && key != name {
				return fmt.Errorf("duplicate field after discovery macro expansion")
			}
			val := reflect.New(v.Type().Elem()).Elem()
			val.Set(iter.Value())
			if key != "discovery" {
				if err := expandPrototypeStrings(val, expand); err != nil {
					return err
				}
			}
			out.SetMapIndex(k, val)
		}
		if v.Type() == reflect.TypeOf(Tags{}) {
			tags := out.Interface().(Tags)
			if _, ok := tags[""]; ok {
				return fmt.Errorf("tag name must not be empty")
			}
			out = reflect.ValueOf(MergeTags(tags))
		}
		v.Set(out)
	}
	return nil
}
