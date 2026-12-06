package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type Source struct {
	Format  string `json:"format,omitempty"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Digest  string `json:"digest,omitempty"`
}
type Location struct {
	Source Source `json:"source"`
	Path   string `json:"path"`
	Line   int    `json:"line,omitempty"`
}
type Metadata struct {
	Fields map[string][]Location `json:"fields"`
}
type ObjectOrigin struct {
	SecretMacroScopes *map[string][]string  `json:"secret_macro_scopes,omitempty"`
	RedactedFields    []string              `json:"redacted_fields,omitempty"`
	Kind              string                `json:"kind"`
	Host              string                `json:"host,omitempty"`
	Key               string                `json:"key"`
	Fields            map[string][]Location `json:"fields"`
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func capture(n *yaml.Node, strict bool, target any) (*Metadata, error) {
	if err := validateYAMLNode(n); err != nil {
		return nil, err
	}
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if strict {
		if err := checkKnownFields(n, reflect.TypeOf(target).Elem(), 1, new(int)); err != nil {
			return nil, err
		}
	}
	if err := n.Decode(target); err != nil {
		return nil, err
	}
	m := &Metadata{Fields: map[string][]Location{}}
	allowed := map[string]bool{}
	t := reflect.TypeOf(target).Elem()
	for i := 0; i < t.NumField(); i++ {
		tag := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		if tag != "-" && tag != "" {
			allowed[tag] = true
		}
	}
	var collectMerged func(node *yaml.Node, depth int) error
	collectMerged = func(node *yaml.Node, depth int) error {
		if depth > maxSourceDepth {
			return fmt.Errorf("line %d: YAML merge depth exceeds limit", node.Line)
		}
		for node != nil && node.Kind == yaml.AliasNode {
			node = node.Alias
		}
		if node == nil {
			return nil
		}
		if node.Kind == yaml.SequenceNode {
			for _, elem := range node.Content {
				if err := collectMerged(elem, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if node.Kind != yaml.MappingNode {
			return nil
		}
		for j := 0; j+1 < len(node.Content); j += 2 {
			field, fval := node.Content[j], node.Content[j+1]
			if field.Value == "<<" {
				if err := collectMerged(fval, depth+1); err != nil {
					return err
				}
				continue
			}
			if strict && !allowed[field.Value] {
				return fmt.Errorf("line %d: unknown field %s", field.Line, field.Value)
			}
			if _, exists := m.Fields[field.Value]; !exists {
				m.Fields[field.Value] = []Location{{Line: field.Line}}
			}
		}
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		if key.Value == "<<" {
			if err := collectMerged(v, 1); err != nil {
				return nil, err
			}
			continue
		}
		if strict && !allowed[key.Value] {
			return nil, fmt.Errorf("line %d: unknown field %s", key.Line, key.Value)
		}
		m.Fields[key.Value] = []Location{{Line: key.Line}}
		if v.Kind == yaml.MappingNode && (key.Value == "macros" || key.Value == "tags" || key.Value == "inventory") {
			for j := 0; j+1 < len(v.Content); j += 2 {
				m.Fields[key.Value+"."+v.Content[j].Value] = []Location{{Line: v.Content[j].Line}}
			}
		}
	}
	return m, nil
}
func unmarshalMeta[P any](n *yaml.Node, strict bool, dst *P, meta **Metadata) error {
	m, e := capture(n, strict, dst)
	*meta = m
	return e
}
func (c *Config) UnmarshalYAML(n *yaml.Node) error {
	type plain Config
	var p plain
	e := unmarshalMeta(n, true, &p, &p.Meta)
	*c = Config(p)
	return e
}
func (h *Host) UnmarshalYAML(n *yaml.Node) error {
	type plain Host
	var p plain
	e := unmarshalMeta(n, true, &p, &p.Meta)
	*h = Host(p)
	return e
}
func (t *Template) UnmarshalYAML(n *yaml.Node) error {
	type plain Template
	var p plain
	e := unmarshalMeta(n, true, &p, &p.Meta)
	*t = Template(p)
	return e
}
func (i *Item) UnmarshalYAML(n *yaml.Node) error {
	type plain Item
	var p plain
	e := unmarshalMeta(n, true, &p, &p.Meta)
	*i = Item(p)
	return e
}
func (t *Trigger) UnmarshalYAML(n *yaml.Node) error {
	type plain Trigger
	var p plain
	e := unmarshalMeta(n, true, &p, &p.Meta)
	*t = Trigger(p)
	return e
}
func (d *Discovery) UnmarshalYAML(n *yaml.Node) error {
	type plain Discovery
	var p plain
	e := unmarshalMeta(n, true, &p, &p.Meta)
	*d = Discovery(p)
	return e
}
func (h *exportHost) UnmarshalYAML(n *yaml.Node) error {
	type plain exportHost
	var p plain
	e := unmarshalMeta(n, false, &p, &p.Meta)
	*h = exportHost(p)
	return e
}
func (i *exportItem) UnmarshalYAML(n *yaml.Node) error {
	type plain exportItem
	var p plain
	e := unmarshalMeta(n, false, &p, &p.Meta)
	*i = exportItem(p)
	return e
}
func (t *exportTrigger) UnmarshalYAML(n *yaml.Node) error {
	type plain exportTrigger
	var p plain
	e := unmarshalMeta(n, false, &p, &p.Meta)
	*t = exportTrigger(p)
	return e
}

func bind(m *Metadata, source Source, path string) {
	if m == nil {
		return
	}
	for field, refs := range m.Fields {
		for i := range refs {
			refs[i].Source = source
			if source.Format == "xml" {
				refs[i].Line = 0
			}
			refs[i].Path = path + "." + field
		}
		m.Fields[field] = refs
	}
}
func bindHost(h *Host, source Source, path string) {
	bind(h.Meta, source, path)
	for j := range h.AgentInterfaces {
		bind(h.AgentInterfaces[j].Meta, source, fmt.Sprintf("%s.agent_interfaces[%d]", path, j))
	}
	for j := range h.SNMPInterfaces {
		bind(h.SNMPInterfaces[j].Meta, source, fmt.Sprintf("%s.snmp_interfaces[%d]", path, j))
	}
	for j := range h.Items {
		bindItem(&h.Items[j], source, fmt.Sprintf("%s.items[%d]", path, j))
	}
	for j := range h.Triggers {
		bind(h.Triggers[j].Meta, source, fmt.Sprintf("%s.triggers[%d]", path, j))
	}
}
func bindItem(it *Item, source Source, path string) {
	bind(it.Meta, source, path)
	if d := it.Discovery; d != nil {
		bind(d.Meta, source, path+".discovery")
		for i := range d.Prototypes {
			bindItem(&d.Prototypes[i], source, fmt.Sprintf("%s.discovery.item_prototypes[%d]", path, i))
		}
		for i := range d.Triggers {
			bind(d.Triggers[i].Meta, source, fmt.Sprintf("%s.discovery.trigger_prototypes[%d]", path, i))
		}
		for i := range d.Hosts {
			bindHost(&d.Hosts[i].Host, source, fmt.Sprintf("%s.discovery.host_prototypes[%d].configuration", path, i))
		}
	}
}
func (c *Config) bindSource(source Source) {
	c.Sources = append(c.Sources, source)
	bind(c.Meta, source, "config")
	for i := range c.Hosts {
		bindHost(&c.Hosts[i], source, fmt.Sprintf("hosts[%d]", i))
	}
	for i := range c.Templates {
		t := &c.Templates[i]
		path := fmt.Sprintf("templates[%d]", i)
		bind(t.Meta, source, path)
		for j := range t.Items {
			bindItem(&t.Items[j], source, fmt.Sprintf("%s.items[%d]", path, j))
		}
		for j := range t.Triggers {
			bind(t.Triggers[j].Meta, source, fmt.Sprintf("%s.triggers[%d]", path, j))
		}
	}
	for i := range c.Correlations {
		bind(c.Correlations[i].Meta, source, fmt.Sprintf("correlations[%d]", i))
	}
}
func mergeMeta(a, b *Metadata) *Metadata {
	if a == nil && b == nil {
		return nil
	}
	out := &Metadata{Fields: map[string][]Location{}}
	for _, m := range []*Metadata{a, b} {
		if m != nil {
			for k, v := range m.Fields {
				out.Fields[k] = append(out.Fields[k], v...)
			}
		}
	}
	return out
}
func mappedMeta(m *Metadata, rename map[string]string) *Metadata {
	if m == nil {
		return nil
	}
	out := &Metadata{Fields: map[string][]Location{}}
	keys := make([]string, 0, len(m.Fields))
	for key := range m.Fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m.Fields[k]
		key := k
		if n, ok := rename[k]; ok {
			key = n
		}
		out.Fields[key] = append(out.Fields[key], v...)
	}
	return out
}
func (c *Config) Unchanged() error {
	dependencyMu.Lock()
	files := maps.Clone(c.Files)
	dependencyMu.Unlock()
	var paths []string
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		b, e := ReadSourceFile(path)
		if e != nil {
			return fmt.Errorf("configuration source unavailable during preparation: %w", e)
		}
		if digest(b) != files[path] {
			return fmt.Errorf("configuration source changed during preparation: %s", path)
		}
	}
	return nil
}

// ExpandHost applies inheritance and resolves values for execution.
func (c *Config) ExpandHost(h Host) (Host, error) {
	if c.pass != nil {
		return c.pass.expandEffective(h, false)
	}
	return c.ExpandHostContext(context.Background(), h)
}

// ExpandHostContext applies inheritance and resolves secrets within ctx.
func (c *Config) ExpandHostContext(ctx context.Context, h Host) (Host, error) {
	p, finish := c.passFor(ctx)
	defer finish()
	return p.expandEffective(h, false)
}

// ExpandHostRedacted applies inheritance for inspection without reading secret sources.
func (c *Config) ExpandHostRedacted(h Host) (Host, error) {
	if c.pass != nil {
		return c.pass.expandEffective(h, true)
	}
	p := newConfigPass(context.Background(), c)
	return p.expandEffective(h, true)
}

func (c *configPass) expandEffective(h Host, inspect bool) (Host, error) {
	if err := c.ctx.Err(); err != nil {
		return Host{}, err
	}
	expanded, err := c.expandHost(h)
	if err != nil {
		return Host{}, err
	}
	if expanded.SemanticsVersion == "" {
		expanded.SemanticsVersion, err = c.semanticProfile(h)
		if err != nil {
			return Host{}, err
		}
	}
	expanded.Timezone = c.Timezone
	if expanded.Timezone == "" {
		expanded.Timezone = "UTC"
	}
	if err = c.resolveSecrets(&expanded, inspect); err != nil {
		return Host{}, err
	}
	if err = c.prepareHostPrototypes(&expanded, inspect, 0, new(int), false); err != nil {
		return Host{}, err
	}
	if inspect && expanded.DiscoveryDefinition != nil {
		definition := expanded.DiscoveryDefinition
		for definition != nil {
			if err := c.resolveSecrets(definition, true); err != nil {
				return Host{}, err
			}
			if err := c.redactPrototypeDefinitions(definition.Items); err != nil {
				return Host{}, err
			}
			definition = definition.DiscoveryDefinition
		}
	}
	return expanded, nil
}

func knownFields(n *yaml.Node, t reflect.Type) error {
	if err := validateYAMLNode(n); err != nil {
		return err
	}
	return checkKnownFields(n, t, 1, new(int))
}

func checkKnownFields(n *yaml.Node, t reflect.Type, depth int, visits *int) error {
	*visits++
	if depth > maxSourceDepth || *visits > maxSourceNodes {
		return fmt.Errorf("line %d: YAML field validation exceeds complexity limit", n.Line)
	}
	if n.Kind == yaml.AliasNode {
		return checkKnownFields(n.Alias, t, depth+1, visits)
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Slice {
		for _, child := range n.Content {
			if err := checkKnownFields(child, t.Elem(), depth+1, visits); err != nil {
				return err
			}
		}
		return nil
	}
	if t.Kind() != reflect.Struct || n.Kind != yaml.MappingNode {
		return nil
	}
	fields := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if tag != "" && tag != "-" {
			fields[tag] = f.Type
		}
	}
	unmarshal := reflect.TypeOf((*yaml.Unmarshaler)(nil)).Elem()
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i].Value, n.Content[i+1]
		if key == "<<" {
			if value.Kind == yaml.SequenceNode {
				for _, elem := range value.Content {
					if err := checkKnownFields(elem, t, depth+1, visits); err != nil {
						return err
					}
				}
			} else if err := checkKnownFields(value, t, depth+1, visits); err != nil {
				return err
			}
			continue
		}
		field, ok := fields[key]
		if !ok {
			return fmt.Errorf("line %d: unknown field %s", n.Content[i].Line, key)
		}
		base := field
		for base.Kind() == reflect.Pointer || base.Kind() == reflect.Slice {
			base = base.Elem()
		}
		if reflect.PointerTo(base).Implements(unmarshal) {
			continue
		}
		if err := checkKnownFields(value, field, depth+1, visits); err != nil {
			return err
		}
	}
	return nil
}
