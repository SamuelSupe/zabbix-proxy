package config

import (
	"fmt"
	"reflect"
	"slices"
	"sync"
	"unsafe"
)

// Detach mutable definitions. Runtime clones can reuse copies of the same
// immutable catalog. Source metadata is retained only for inspection.
type hostClone struct {
	metadata   bool
	shareRegex bool
	pools      *clonePools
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

var (
	metadataPtrType = reflect.TypeFor[*Metadata]()
	hostType        = reflect.TypeFor[Host]()
	regexMapType    = reflect.TypeFor[map[string][]RegularExpression]()
	templateListTyp = reflect.TypeFor[[]Template]()
	cloneFieldsMap  sync.Map // map[reflect.Type][]int
)

func cloneStructFields(t reflect.Type) []int {
	if cached, ok := cloneFieldsMap.Load(t); ok {
		return cached.([]int)
	}
	var fields []int
	for i := range t.NumField() {
		f := t.Field(i)
		if f.IsExported() && !isPlainKind(f.Type.Kind()) {
			fields = append(fields, i)
		}
	}
	cloneFieldsMap.Store(t, fields)
	return fields
}

func (c hostClone) value(v reflect.Value) reflect.Value {
	t := v.Type()
	switch t {
	case metadataPtrType:
		if !c.metadata || v.IsNil() {
			return reflect.Zero(t)
		}
	case regexMapType:
		if c.shareRegex || v.IsNil() {
			return v
		}
		if c.pools != nil && v.Len() > 0 {
			key := v.UnsafePointer()
			if pooled, ok := c.pools.regex[key]; ok {
				return reflect.ValueOf(pooled)
			}
			cloned := c.cloneMap(v)
			c.pools.regex[key] = cloned.Interface().(map[string][]RegularExpression)
			return cloned
		}
		return c.cloneMap(v)
	case templateListTyp:
		if v.IsNil() {
			return v
		}
		if c.pools != nil && v.Len() > 0 {
			tpls := v.Interface().([]Template)
			key := catalogIdentity{&tpls[0], len(tpls)}
			if pooled, ok := c.pools.catalogs[key]; ok {
				return reflect.ValueOf(pooled)
			}
			cloned := c.cloneSliceVal(v)
			c.pools.catalogs[key] = cloned.Interface().([]Template)
			return cloned
		}
		return c.cloneSliceVal(v)
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(t.Elem())
		out.Elem().Set(c.value(v.Elem()))
		return out
	case reflect.Slice:
		return c.cloneSliceVal(v)
	case reflect.Map:
		return c.cloneMap(v)
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		if t == hostType {
			h := out.Addr().Interface().(*Host)
			h.apiItems, h.apiTriggers = nil, nil
		}
		for _, i := range cloneStructFields(t) {
			fv := v.Field(i)
			switch fv.Kind() {
			case reflect.Pointer, reflect.Slice, reflect.Map:
				if fv.IsNil() {
					continue
				}
			}
			out.Field(i).Set(c.value(fv))
		}
		return out
	default:
		return v
	}
}

func (c hostClone) cloneSliceVal(v reflect.Value) reflect.Value {
	if v.IsNil() {
		return v
	}
	n := v.Len()
	out := reflect.MakeSlice(v.Type(), n, n)
	reflect.Copy(out, v)
	elem := v.Type().Elem()
	if isPlainKind(elem.Kind()) {
		return out
	}
	if elem.Kind() == reflect.Struct {
		fields := cloneStructFields(elem)
		if len(fields) == 0 {
			return out
		}
		for i := range n {
			dst := out.Index(i)
			if elem == hostType {
				h := dst.Addr().Interface().(*Host)
				h.apiItems, h.apiTriggers = nil, nil
			}
			for _, f := range fields {
				fv := dst.Field(f)
				switch fv.Kind() {
				case reflect.Pointer, reflect.Slice, reflect.Map:
					if fv.IsNil() {
						continue
					}
				}
				fv.Set(c.value(fv))
			}
		}
		return out
	}
	for i := range n {
		out.Index(i).Set(c.value(v.Index(i)))
	}
	return out
}

func (c hostClone) cloneMap(v reflect.Value) reflect.Value {
	if v.IsNil() {
		return v
	}
	out := reflect.MakeMapWithSize(v.Type(), v.Len())
	iter := v.MapRange()
	for iter.Next() {
		out.SetMapIndex(iter.Key(), c.value(iter.Value()))
	}
	return out
}

func isPlainKind(k reflect.Kind) bool {
	return k != reflect.Pointer && k != reflect.Slice && k != reflect.Map && k != reflect.Struct && k != reflect.Interface && k != reflect.Array
}

func cloneTyped[T any](c hostClone, v T) T {
	return c.value(reflect.ValueOf(v)).Interface().(T)
}

func (c hostClone) host(h Host) Host {
	h.apiItems, h.apiTriggers = nil, nil
	return cloneTyped(c, h)
}
func (c hostClone) agentInterface(a AgentInterface) AgentInterface { return cloneTyped(c, a) }
func (c hostClone) snmpInterface(s SNMPInterface) SNMPInterface  { return cloneTyped(c, s) }
func (c hostClone) template(t Template) Template                 { return cloneTyped(c, t) }
func (c hostClone) trigger(t Trigger) Trigger                    { return cloneTyped(c, t) }
func (c hostClone) item(it Item) Item                            { return cloneTyped(c, it) }
func (c hostClone) discovery(d *Discovery) *Discovery            { return cloneTyped(c, d) }
func (c hostClone) prototype(p HostPrototype) HostPrototype      { return cloneTyped(c, p) }

func cloneRegularExpressions(e map[string][]RegularExpression) map[string][]RegularExpression {
	return cloneTyped(hostClone{}, e)
}
func cloneFilter(f *DiscoveryFilter) *DiscoveryFilter   { return cloneTyped(hostClone{}, f) }
func cloneHostObjects(in *HostObjects) *HostObjects     { return cloneTyped(hostClone{}, in) }
func cloneSNMPObjects(in *SNMPObjects) *SNMPObjects     { return cloneTyped(hostClone{}, in) }
func cloneSnapshot(s Snapshot) Snapshot {
	s.preparedProjection = nil
	s = cloneTyped(runtimeHostCloner(), s)
	for i := range s.Hosts {
		s.Hosts[i].apiItems, s.Hosts[i].apiTriggers = nil, nil
	}
	return s
}

// CloneItem detaches an item definition (including nested discovery prototypes)
// without re-running snapshot validation.
func CloneItem(it Item) Item { return runtimeHostCloner().item(it) }

// CloneTrigger detaches a trigger definition without re-running snapshot validation.
func CloneTrigger(t Trigger) Trigger { return hostClone{}.trigger(t) }

// CloneHost detaches a host definition without re-running snapshot validation.
func CloneHost(h Host) Host { return runtimeHostCloner().host(h) }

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
func clearHostMetadata(h *Host) { clearMetaVal(reflect.ValueOf(h)) }

func clearMetaVal(v reflect.Value) {
	if !v.IsValid() {
		return
	}
	if v.Type() == metadataPtrType {
		if v.CanSet() {
			v.SetZero()
		}
		return
	}
	if v.Type() == templateListTyp {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			clearMetaVal(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			clearMetaVal(v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				clearMetaVal(v.Field(i))
			}
		}
	}
}
