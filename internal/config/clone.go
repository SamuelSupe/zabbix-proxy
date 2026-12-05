package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"unsafe"
)

// Detach mutable definitions. Runtime clones can reuse copies of the same
// immutable catalog. Source metadata is retained only for inspection.
type hostClone struct {
	metadata   bool
	shareRegex bool
	pools      *clonePools
}

func cloneSlice[T any](values []T, clone func(T) T) []T {
	out := slices.Clone(values)
	for i := range out {
		out[i] = clone(out[i])
	}
	return out
}

func clonePtr[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func cloneMapValues[K comparable, V any](source map[K]V, clone func(V) V) map[K]V {
	if source == nil {
		return nil
	}
	out := make(map[K]V, len(source))
	for k, v := range source {
		out[k] = clone(v)
	}
	return out
}

func (c hostClone) meta(m *Metadata) *Metadata {
	if !c.metadata || m == nil {
		return nil
	}
	return &Metadata{Fields: cloneMapValues(m.Fields, slices.Clone[[]Location])}
}

func (c hostClone) host(h Host) Host {
	h.apiItems, h.apiTriggers = nil, nil
	h.Meta = c.meta(h.Meta)
	if h.DiscoveryDefinition != nil {
		definition := c.host(*h.DiscoveryDefinition)
		h.DiscoveryDefinition = &definition
	}
	h.DeclaredMacroKeys = slices.Clone(h.DeclaredMacroKeys)
	h.MacroPriority = maps.Clone(h.MacroPriority)
	h.DiscoveryMacros = maps.Clone(h.DiscoveryMacros)
	h.Inventory = maps.Clone(h.Inventory)
	h.Groups = slices.Clone(h.Groups)
	h.AgentInterfaces = cloneSlice(h.AgentInterfaces, c.agentInterface)
	h.SNMPInterfaces = cloneSlice(h.SNMPInterfaces, c.snmpInterface)
	if !c.shareRegex {
		if c.pools == nil || len(h.RegularExpressions) == 0 {
			h.RegularExpressions = cloneRegularExpressions(h.RegularExpressions)
		} else {
			key := reflect.ValueOf(h.RegularExpressions).UnsafePointer()
			regex := c.pools.regex[key]
			if regex == nil {
				regex = cloneRegularExpressions(h.RegularExpressions)
				c.pools.regex[key] = regex
			}
			h.RegularExpressions = regex
		}
	}
	h.Enabled = clonePtr(h.Enabled)
	h.TLSAccept, h.Allowed, h.Templates = slices.Clone(h.TLSAccept), slices.Clone(h.Allowed), slices.Clone(h.Templates)
	h.Macros = maps.Clone(h.Macros)
	h.Tags = cloneMapValues(h.Tags, slices.Clone[[]string])
	h.Items = cloneSlice(h.Items, c.item)
	h.Triggers = cloneSlice(h.Triggers, c.trigger)
	return h
}

func (c hostClone) agentInterface(a AgentInterface) AgentInterface {
	a.Meta = c.meta(a.Meta)
	a.Main, a.UseIP = clonePtr(a.Main), clonePtr(a.UseIP)
	return a
}

func (c hostClone) snmpInterface(s SNMPInterface) SNMPInterface {
	s.Meta = c.meta(s.Meta)
	s.Main, s.UseIP, s.Combined, s.Retries = clonePtr(s.Main), clonePtr(s.UseIP), clonePtr(s.Combined), clonePtr(s.Retries)
	s.TrapSources = slices.Clone(s.TrapSources)
	return s
}

func cloneRegularExpressions(expressions map[string][]RegularExpression) map[string][]RegularExpression {
	return cloneMapValues(expressions, func(group []RegularExpression) []RegularExpression {
		return cloneSlice(group, func(r RegularExpression) RegularExpression {
			r.CaseSensitive = clonePtr(r.CaseSensitive)
			return r
		})
	})
}

func (c hostClone) template(t Template) Template {
	t.Meta = c.meta(t.Meta)
	t.Tags = cloneMapValues(t.Tags, slices.Clone[[]string])
	t.Macros = maps.Clone(t.Macros)
	t.Templates = slices.Clone(t.Templates)
	t.Items = cloneSlice(t.Items, c.item)
	t.Triggers = cloneSlice(t.Triggers, c.trigger)
	return t
}

func (c hostClone) trigger(t Trigger) Trigger {
	t.Meta = c.meta(t.Meta)
	t.ManualEnabled, t.Discover, t.Enabled = clonePtr(t.ManualEnabled), clonePtr(t.Discover), clonePtr(t.Enabled)
	t.Tags = cloneMapValues(t.Tags, slices.Clone[[]string])
	t.Dependencies = slices.Clone(t.Dependencies)
	return t
}

func (c hostClone) item(it Item) Item {
	it.Meta = c.meta(it.Meta)
	it.ManualEnabled, it.Discover, it.Enabled = clonePtr(it.ManualEnabled), clonePtr(it.Discover), clonePtr(it.Enabled)
	it.DiscoveryMacros = maps.Clone(it.DiscoveryMacros)
	it.Tags = cloneMapValues(it.Tags, slices.Clone[[]string])
	if v := clonePtr(it.ValueMap); v != nil {
		v.Mappings = slices.Clone(v.Mappings)
		it.ValueMap = v
	}
	it.Preprocessing = cloneSlice(it.Preprocessing, func(s Step) Step {
		s.Params = slices.Clone(s.Params)
		return s
	})
	it.Discovery = c.discovery(it.Discovery)
	return it
}

func (c hostClone) discovery(discovery *Discovery) *Discovery {
	d := clonePtr(discovery)
	if d != nil {
		d.Meta = c.meta(d.Meta)
		d.Context, d.MacroPaths = maps.Clone(d.Context), maps.Clone(d.MacroPaths)
		d.Filter = cloneFilter(d.Filter)
		d.Prototypes = cloneSlice(d.Prototypes, c.item)
		d.Triggers = cloneSlice(d.Triggers, c.trigger)
		d.Hosts = cloneSlice(d.Hosts, c.prototype)
		d.Overrides = cloneSlice(d.Overrides, func(o DiscoveryOverride) DiscoveryOverride {
			o.Filter = cloneFilter(o.Filter)
			o.Operations = cloneSlice(o.Operations, func(op OverrideOperation) OverrideOperation {
				op.Status, op.Discover, op.Period = clonePtr(op.Status), clonePtr(op.Discover), clonePtr(op.Period)
				op.History, op.Severity, op.Trends = clonePtr(op.History), clonePtr(op.Severity), clonePtr(op.Trends)
				op.Inventory = clonePtr(op.Inventory)
				op.Templates = slices.Clone(op.Templates)
				op.Tags = slices.Clone(op.Tags)
				return op
			})
			return o
		})
	}
	return d
}

func cloneFilter(filter *DiscoveryFilter) *DiscoveryFilter {
	f := clonePtr(filter)
	if f != nil {
		f.Conditions = slices.Clone(f.Conditions)
	}
	return f
}

func (c hostClone) prototype(p HostPrototype) HostPrototype {
	p.Host = c.host(p.Host)
	if c.pools == nil || len(p.Templates) == 0 {
		p.Templates = cloneSlice(p.Templates, c.template)
	} else {
		key := catalogIdentity{&p.Templates[0], len(p.Templates)}
		catalog := c.pools.catalogs[key]
		if catalog == nil {
			catalog = cloneSlice(p.Templates, c.template)
			c.pools.catalogs[key] = catalog
		}
		p.Templates = catalog
	}
	p.Macros = maps.Clone(p.Macros)
	p.Discover = clonePtr(p.Discover)
	return p
}

type catalogIdentity struct {
	first *Template
	count int
}

type clonePools struct {
	regex    map[unsafe.Pointer]map[string][]RegularExpression
	catalogs map[catalogIdentity][]Template
}

func runtimeHostCloner() hostClone {
	return hostClone{pools: &clonePools{
		regex:    make(map[unsafe.Pointer]map[string][]RegularExpression),
		catalogs: make(map[catalogIdentity][]Template),
	}}
}

func hasHostPrototypes(d *Discovery) bool {
	if d == nil {
		return false
	}
	if len(d.Hosts) > 0 {
		return true
	}
	for i := range d.Prototypes {
		if hasHostPrototypes(d.Prototypes[i].Discovery) {
			return true
		}
	}
	return false
}

// CloneItem detaches an item definition (including nested discovery prototypes)
// without re-running snapshot validation.
func CloneItem(it Item) Item {
	if hasHostPrototypes(it.Discovery) {
		return runtimeHostCloner().item(it)
	}
	return hostClone{}.item(it)
}

// CloneTrigger detaches a trigger definition without re-running snapshot validation.
func CloneTrigger(t Trigger) Trigger {
	return hostClone{}.trigger(t)
}

// CloneHost detaches a host definition without re-running snapshot validation.
func CloneHost(h Host) Host {
	return runtimeHostCloner().host(h)
}

func cloneSnapshot(s Snapshot) Snapshot {
	runtime := runtimeHostCloner()
	s.preparedProjection = nil
	s.SecretMacroNames = slices.Clone(s.SecretMacroNames)
	s.Hosts = cloneSlice(s.Hosts, runtime.host)
	s.Correlations = cloneSlice(s.Correlations, func(rule Correlation) Correlation {
		rule.Meta = nil
		rule.Filter.Conditions = slices.Clone(rule.Filter.Conditions)
		rule.Operations = slices.Clone(rule.Operations)
		return rule
	})
	s.Dataway = clonePtr(s.Dataway)
	s.HostObjects = cloneHostObjects(s.HostObjects)
	s.SNMPObjects = cloneSNMPObjects(s.SNMPObjects)
	s.InventoryEpochs = cloneMapValues(s.InventoryEpochs, maps.Clone[map[string]int64])
	s.AgentInterfaceEpochs = cloneMapValues(s.AgentInterfaceEpochs, maps.Clone[map[string]int64])
	s.SNMPInterfaceEpochs = cloneMapValues(s.SNMPInterfaceEpochs, maps.Clone[map[string]int64])
	s.AgentAvailabilityEpochs = maps.Clone(s.AgentAvailabilityEpochs)
	s.PreprocessingEpochs = maps.Clone(s.PreprocessingEpochs)
	s.Sources = slices.Clone(s.Sources)
	s.Origins = cloneSlice(s.Origins, func(o ObjectOrigin) ObjectOrigin {
		if o.SecretMacroScopes != nil {
			scopes := cloneMapValues(*o.SecretMacroScopes, slices.Clone[[]string])
			o.SecretMacroScopes = &scopes
		}
		o.RedactedFields = slices.Clone(o.RedactedFields)
		o.Fields = cloneMapValues(o.Fields, slices.Clone[[]Location])
		return o
	})
	return s
}

func cloneHostObjects(in *HostObjects) *HostObjects {
	out := clonePtr(in)
	if out != nil {
		out.Enabled = clonePtr(out.Enabled)
	}
	return out
}

func cloneSNMPObjects(in *SNMPObjects) *SNMPObjects {
	out := clonePtr(in)
	if out != nil {
		out.Enabled = clonePtr(out.Enabled)
	}
	return out
}

// Parsed snapshots are trees. Go callers can also supply cyclic pointers or
// slices pointing back to the same discovery rule. Check those edges before
// detaching, preserving the error contract of the former serialization boundary.
type definitionWalk map[any]bool

func (w definitionWalk) host(h *Host) error {
	if h == nil {
		return nil
	}
	if active, seen := w[h]; seen {
		if active {
			return fmt.Errorf("cyclic host definition")
		}
		return nil
	}
	w[h] = true
	if err := w.items(h.Items); err != nil {
		return err
	}
	if err := w.host(h.DiscoveryDefinition); err != nil {
		return err
	}
	w[h] = false
	return nil
}

func (w definitionWalk) items(items []Item) error {
	for i := range items {
		d := items[i].Discovery
		if d == nil {
			continue
		}
		if active, seen := w[d]; seen {
			if active {
				return fmt.Errorf("cyclic discovery definition")
			}
			continue
		}
		w[d] = true
		for j := range d.Hosts {
			p := &d.Hosts[j]
			if err := w.host(&p.Host); err != nil {
				return err
			}
			for k := range p.Templates {
				if err := w.items(p.Templates[k].Items); err != nil {
					return err
				}
			}
		}
		if err := w.items(d.Prototypes); err != nil {
			return err
		}
		w[d] = false
	}
	return nil
}

// The compiler owns these definitions after expansion. Prototype catalogs
// already contain runtime-only definitions and may be shared across hosts.
func clearHostMetadata(h *Host) {
	h.Meta = nil
	for i := range h.AgentInterfaces {
		h.AgentInterfaces[i].Meta = nil
	}
	for i := range h.SNMPInterfaces {
		h.SNMPInterfaces[i].Meta = nil
	}
	for i := range h.Triggers {
		h.Triggers[i].Meta = nil
	}
	clearItemMetadata(h.Items)
	if h.DiscoveryDefinition != nil {
		clearHostMetadata(h.DiscoveryDefinition)
	}
}

func clearItemMetadata(items []Item) {
	for i := range items {
		items[i].Meta = nil
		if d := items[i].Discovery; d != nil {
			d.Meta = nil
			for j := range d.Triggers {
				d.Triggers[j].Meta = nil
			}
			for j := range d.Hosts {
				clearHostMetadata(&d.Hosts[j].Host)
			}
			clearItemMetadata(d.Prototypes)
		}
	}
}
