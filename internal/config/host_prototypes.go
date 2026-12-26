package config

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"sort"
	"strings"
)

type HostPrototype struct {
	SourceID         string `yaml:"source_id" json:"source_id,omitempty"`
	ID               string `yaml:"id" json:"id"`
	Host             Host   `yaml:"configuration" json:"configuration"`
	CustomInterfaces bool   `yaml:"custom_interfaces" json:"custom_interfaces"`
	Discover         *bool  `yaml:"discover" json:"discover,omitempty"`
	TLS              TLS    `yaml:"-" json:"tls"`
	Timezone         string `yaml:"-" json:"timezone"`
	Base             string `yaml:"-" json:"base,omitempty"`
	// Runtime catalogs are read-only and may be shared by several prototypes.
	Templates []Template        `yaml:"-" json:"template_catalog,omitempty"`
	Macros    map[string]string `yaml:"-" json:"global_macros,omitempty"`
}

type validatedPrototype struct {
	descendants int
	catalog     []Template
}

const maxHostPrototypeValidations = 1000

func (c *configPass) prepareHostPrototypes(owner *Host, inspect bool, depth int, validations *int, runtime bool) error {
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
			if *validations > maxHostPrototypeValidations {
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
				child.AgentInterfaces = cloneSlice(owner.AgentInterfaces, (hostClone{metadata: true}).agentInterface)
				child.SNMPInterfaces = cloneSlice(owner.SNMPInterfaces, (hostClone{metadata: true}).snmpInterface)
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
			if err := rejectLLDCredentialFilePaths(child); err != nil {
				return fmt.Errorf("host prototype %s: %w", child.Name, err)
			}
			catalog, err := c.validatePrototype(child, d.Overrides, owner.RegularExpressions, inspect, depth, validations, runtime)
			if err != nil {
				return err
			}
			child.Macros = copyMacros(child.Macros)
			if err = c.resolveSecretsScoped(&child, inspect, false, true); err != nil {
				return err
			}
			globals := Host{Name: child.Name, Macros: copyMacros(c.Macros)}
			if err = c.resolveSecretsScoped(&globals, inspect, true, false); err != nil {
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
			prototype.Host.RegularExpressions = owner.RegularExpressions
			prototype.Timezone = owner.Timezone
			prototype.Base = c.Base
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
			p := &d.Hosts[i]
			h := &p.Host
			globals := Host{Name: h.Name, Macros: p.Macros}
			if err := c.resolveSecrets(&globals, true); err != nil {
				return err
			}
			p.Macros = globals.Macros
			for j := range p.Templates {
				t := &p.Templates[j]
				definition := Host{Name: h.Name, Macros: t.Macros}
				if err := c.resolveSecrets(&definition, true); err != nil {
					return err
				}
				t.Macros = definition.Macros
				if err := c.redactPrototypeDefinitions(t.Items); err != nil {
					return err
				}
			}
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

func (c *configPass) validatePrototype(child Host, overrides []DiscoveryOverride, regex map[string][]RegularExpression, inspect bool, depth int, validations *int, runtime bool) ([]Template, error) {
	var key [32]byte
	// Without inline objects the linked, immutable templates determine the
	// subtree. Inline declarations can depend on explicit field provenance.
	memoize := len(child.Items)+len(child.Triggers)+len(child.apiItems)+len(child.apiTriggers) == 0
	if memoize {
		signature, err := json.Marshal(struct {
			Name, Profile string
			Templates     []string
			Macros        map[string]string
			Overrides     []DiscoveryOverride
			Depth         int
			Inspect       bool
		}{child.Name, child.SemanticsVersion, child.Templates, child.Macros, overrides, depth, inspect})
		if err != nil {
			return nil, err
		}
		key = sha256.Sum256(signature)
		if entry, ok := c.prototypes[key]; ok {
			*validations += entry.descendants
			if *validations > maxHostPrototypeValidations {
				return nil, fmt.Errorf("host prototype validation limit of 1000 exceeded")
			}
			if runtime {
				return entry.catalog, nil
			}
			return cloneSlice(entry.catalog, (hostClone{}).template), nil
		}
	}
	start := *validations
	if err := c.validateTemplateLinks(child); err != nil {
		return nil, err
	}
	expanded, err := c.expandHostWithRegex(child, regex, true)
	if err != nil {
		return nil, fmt.Errorf("host prototype %s: %w", child.Name, err)
	}
	if err := c.resolveSecrets(&expanded, inspect); err != nil {
		return nil, err
	}
	if err := c.prepareHostPrototypes(&expanded, inspect, depth+1, validations, runtime); err != nil {
		return nil, err
	}
	catalog, err := c.prototypeCatalog(child, overrides)
	if err != nil {
		return nil, err
	}
	for k := range catalog {
		macros := Host{Name: child.Name, Macros: copyMacros(catalog[k].Macros)}
		if err := c.resolveSecretsScoped(&macros, inspect, false, false); err != nil {
			return nil, err
		}
		catalog[k].Macros = macros.Macros
		if inspect {
			if err := c.redactPrototypeDefinitions(catalog[k].Items); err != nil {
				return nil, err
			}
		}
	}
	if memoize {
		if c.prototypes == nil {
			c.prototypes = make(map[[32]byte]validatedPrototype)
		}
		c.prototypes[key] = validatedPrototype{*validations - start, catalog}
		if !runtime {
			return cloneSlice(catalog, (hostClone{}).template), nil
		}
	}
	return catalog, nil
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
	definition := prototype.Host
	definition.RegularExpressions = nil
	host := clone.host(definition)
	if err := rejectLLDCredentialFilePaths(host); err != nil {
		return Host{}, err
	}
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
	// Fall back to whole-string expansion for context macros containing ':' or
	// single-macro host:port values.
	address := func(original string) (string, error) {
		if original == "" {
			return "", nil
		}
		name, port, err := net.SplitHostPort(original)
		if err != nil {
			expanded, expandErr := ExpandLLD(original, macros, false, host.SemanticsVersion)
			if expandErr != nil {
				return "", expandErr
			}
			if strings.Contains(expanded, "{$") {
				return expanded, nil
			}
			name, port, err = net.SplitHostPort(expanded)
			if err != nil {
				return "", err
			}
			return net.JoinHostPort(name, port), nil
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
	c := &Config{Base: prototype.Base, Timezone: prototype.Timezone, TLS: prototype.TLS, Templates: templates, Macros: prototype.Macros, Hosts: []Host{host}, RegularExpressions: prototype.Host.RegularExpressions}
	pass := newConfigPass(context.Background(), c)
	defer pass.close()
	snap, err := pass.compile(false)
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
	return p.prepareHostPrototypes(owner, false, 0, new(int), false)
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
			if isCredentialFileField(v.Type(), f.Name) {
				if strings.Contains(v.Field(i).String(), "{#") {
					return fmt.Errorf("LLD macros are not allowed in credential file path %s", f.Name)
				}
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
		if v.Type() == reflect.TypeOf(Tags{}) {
			tags, err := v.Interface().(Tags).Expand(expand)
			if err != nil {
				return err
			}
			v.Set(reflect.ValueOf(tags))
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
			if out.MapIndex(k).IsValid() {
				return fmt.Errorf("duplicate field after discovery macro expansion")
			}
			val := reflect.New(v.Type().Elem()).Elem()
			val.Set(iter.Value())
			if err := expandPrototypeStrings(val, expand); err != nil {
				return err
			}
			out.SetMapIndex(k, val)
		}
		v.Set(out)
	}
	return nil
}

var snmpInterfaceType = reflect.TypeFor[SNMPInterface]()

func isCredentialFileField(t reflect.Type, fieldName string) bool {
	if t == hostType && fieldName == "PSKFile" {
		return true
	}
	if t == snmpInterfaceType {
		switch fieldName {
		case "CommunityFile", "AuthPassphraseFile", "PrivPassphraseFile":
			return true
		}
	}
	return false
}

func rejectLLDCredentialFilePaths(h Host) error {
	if strings.Contains(h.PSKFile, "{#") {
		return fmt.Errorf("LLD macros are not allowed in psk_file")
	}
	for _, s := range h.SNMPInterfaces {
		for _, path := range []string{s.CommunityFile, s.AuthPassphraseFile, s.PrivPassphraseFile} {
			if strings.Contains(path, "{#") {
				return fmt.Errorf("LLD macros are not allowed in SNMP credential file paths")
			}
		}
	}
	return nil
}
