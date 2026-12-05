package config

import (
	"container/heap"
	"reflect"
	"strings"
)

// Only declared fields override parsed configuration. Programmatic callers keep
// the historical nonzero-field behavior when no source metadata is available.
func overlay[T any](base, over T) T {
	out := base
	dst := reflect.ValueOf(&out).Elem()
	src := reflect.ValueOf(over)
	var meta *Metadata
	if f := src.FieldByName("Meta"); f.IsValid() && !f.IsNil() {
		meta = f.Interface().(*Metadata)
	}
	for i := 0; i < src.NumField(); i++ {
		field := src.Type().Field(i)
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == "-" || field.Name == "Meta" {
			continue
		}
		value := src.Field(i)
		present := !value.IsZero()
		if (value.Kind() == reflect.Slice || value.Kind() == reflect.Map) && !value.IsNil() {
			present = true
		}
		if meta != nil {
			_, present = meta.Fields[name]
		}
		if !present {
			continue
		}
		switch field.Name {
		case "AgentInterfaces":
			interfaces := value.Interface().([]AgentInterface)
			if len(interfaces) == 0 {
				dst.Field(i).Set(value)
				break
			}
			merged := append([]AgentInterface(nil), dst.Field(i).Interface().([]AgentInterface)...)
			for _, a := range interfaces {
				found := false
				for j, old := range merged {
					if old.ID == a.ID {
						merged[j] = overlay(old, a)
						found = true
						break
					}
				}
				if !found {
					merged = append(merged, a)
				}
			}
			dst.Field(i).Set(reflect.ValueOf(merged))
		case "SNMPInterfaces":
			interfaces := value.Interface().([]SNMPInterface)
			if len(interfaces) == 0 {
				dst.Field(i).Set(value)
				break
			}
			merged := append([]SNMPInterface(nil), dst.Field(i).Interface().([]SNMPInterface)...)
			for _, s := range interfaces {
				found := false
				for j, old := range merged {
					if old.ID == s.ID {
						merged[j] = overlay(old, s)
						found = true
						break
					}
				}
				if !found {
					merged = append(merged, s)
				}
			}
			dst.Field(i).Set(reflect.ValueOf(merged))
		case "Items":
			dst.Field(i).Set(reflect.ValueOf(mergeItems(dst.Field(i).Interface().([]Item), value.Interface().([]Item))))
		case "Triggers":
			dst.Field(i).Set(reflect.ValueOf(mergeTriggers(dst.Field(i).Interface().([]Trigger), value.Interface().([]Trigger))))
		case "Discovery":
			a, b := dst.Field(i).Interface().(*Discovery), value.Interface().(*Discovery)
			if a != nil && b != nil {
				v := overlay(*a, *b)
				dst.Field(i).Set(reflect.ValueOf(&v))
			} else {
				dst.Field(i).Set(value)
			}
		case "Macros":
			dst.Field(i).Set(reflect.ValueOf(mergeMacroMaps(dst.Field(i).Interface().(map[string]string), value.Interface().(map[string]string))))
		default:
			if value.Kind() == reflect.Map && value.Len() > 0 {
				merged := reflect.MakeMap(value.Type())
				old := dst.Field(i)
				for _, k := range old.MapKeys() {
					merged.SetMapIndex(k, old.MapIndex(k))
				}
				for _, k := range value.MapKeys() {
					merged.SetMapIndex(k, value.MapIndex(k))
				}
				dst.Field(i).Set(merged)
			} else {
				dst.Field(i).Set(value)
			}
		}
	}
	if dst.Type() == reflect.TypeOf(Host{}) {
		h := any(over).(Host)
		present := h.Transport != ""
		if meta != nil {
			_, present = meta.Fields["transport"]
		}
		if present {
			connect, accept := false, false
			if meta != nil {
				_, connect = meta.Fields["tls_connect"]
				_, accept = meta.Fields["tls_accept"]
			} else {
				connect = h.TLSConnect != ""
				accept = h.TLSAccept != nil
			}
			if meta != nil {
				meta = mergeMeta(nil, meta)
				if !connect {
					meta.Fields["tls_connect"] = meta.Fields["transport"]
				}
				if !accept {
					meta.Fields["tls_accept"] = meta.Fields["transport"]
				}
			}
			if !connect {
				dst.FieldByName("TLSConnect").SetString("")
			}
			if !accept {
				dst.FieldByName("TLSAccept").Set(reflect.Zero(dst.FieldByName("TLSAccept").Type()))
			}
		}
	}

	if f := dst.FieldByName("Meta"); f.IsValid() {
		var old *Metadata
		if !f.IsNil() {
			old = f.Interface().(*Metadata)
		}
		m := mergeMeta(old, meta)
		if m != nil {
			f.Set(reflect.ValueOf(m))
		}
	}
	return out
}
func mergeNamed[T any](base, over []T, key func(T) string) []T {
	if len(over) == 0 {
		return append([]T(nil), base...)
	}
	out := append(make([]T, 0, len(base)+len(over)), base...)
	index := make(map[string]int, len(base)+len(over))
	for i, v := range base {
		if k := key(v); index[k] == 0 {
			index[k] = i + 1
		}
	}
	for _, v := range over {
		k := key(v)
		if i := index[k]; i != 0 {
			out[i-1] = overlay(out[i-1], v)
		} else {
			out = append(out, v)
			index[k] = len(out)
		}
	}
	return out
}

func mergeItems(base, over []Item) []Item {
	return mergeNamed(base, over, func(it Item) string { return it.Key })
}

// An ID-based overlay can rename a trigger. Keep the original first-match
// order for name-based overlays even when several triggers share that name.
type triggerPositions []int

func (p triggerPositions) Len() int           { return len(p) }
func (p triggerPositions) Less(i, j int) bool { return p[i] < p[j] }
func (p triggerPositions) Swap(i, j int)      { p[i], p[j] = p[j], p[i] }
func (p *triggerPositions) Push(v any)        { *p = append(*p, v.(int)) }
func (p *triggerPositions) Pop() any {
	list := *p
	last := len(list) - 1
	*p = list[:last]
	return list[last]
}

type triggerIndex struct {
	key        func(Trigger) string
	first      map[string]int
	duplicates map[string]*triggerPositions
}

func newTriggerIndex(key func(Trigger) string, capacity int) triggerIndex {
	return triggerIndex{key, make(map[string]int, capacity), map[string]*triggerPositions{}}
}

func (m triggerIndex) add(key string, position int) {
	first := m.first[key]
	if first == 0 {
		m.first[key] = position
		return
	}
	if position < first {
		m.first[key], position = position, first
	}
	list := m.duplicates[key]
	if list == nil {
		list = new(triggerPositions)
		m.duplicates[key] = list
	}
	heap.Push(list, position)
}

func (m triggerIndex) match(key string, out []Trigger) int {
	if first := m.first[key]; first != 0 && m.key(out[first-1]) == key {
		return first
	}
	// Old entries from renames are discarded once.
	list := m.duplicates[key]
	for list != nil && list.Len() > 0 {
		position := heap.Pop(list).(int)
		if m.key(out[position-1]) == key {
			m.first[key] = position
			return position
		}
	}
	delete(m.first, key)
	return 0
}

func mergeTriggers(base, over []Trigger) []Trigger {
	byID := func(t Trigger) string { return t.ID }
	byName := func(t Trigger) string { return t.Name }
	var useIDs, useNames bool
	for _, t := range over {
		useIDs = useIDs || t.ID != ""
		useNames = useNames || t.ID == ""
	}
	if !useNames {
		return mergeNamed(base, over, byID)
	}
	if !useIDs {
		return mergeNamed(base, over, byName)
	}

	out := append(make([]Trigger, 0, len(base)+len(over)), base...)
	ids, names := newTriggerIndex(byID, cap(out)), newTriggerIndex(byName, cap(out))
	add := func(t Trigger, position int) {
		if t.ID != "" {
			ids.add(t.ID, position)
		}
		names.add(t.Name, position)
	}
	for i, t := range out {
		add(t, i+1)
	}
	for _, v := range over {
		var position int
		if v.ID == "" {
			position = names.match(v.Name, out)
		} else {
			position = ids.match(v.ID, out)
		}
		if position == 0 {
			out = append(out, v)
			add(v, len(out))
			continue
		}
		old := out[position-1]
		next := overlay(old, v)
		out[position-1] = next
		if old.ID != next.ID && next.ID != "" {
			ids.add(next.ID, position)
		}
		if old.Name != next.Name {
			names.add(next.Name, position)
		}
	}
	return out
}

func Merge(base, local *Config) *Config {
	out := *local
	out.pass = nil
	out.Correlations = mergeCorrelations(base.Correlations, local.Correlations)
	if local.Meta != nil {
		if _, explicit := local.Meta.Fields["correlations"]; explicit && len(local.Correlations) == 0 {
			out.Correlations = []Correlation{}
		}
	}
	out.Meta = mergeMeta(base.Meta, local.Meta)
	out.Templates = mergeNamed(base.Templates, local.Templates, func(t Template) string { return t.Name })
	out.Hosts = append([]Host(nil), base.Hosts...)
	names, selections := map[string]int{}, map[string]int{}
	addHost := func(h Host, position int) {
		if names[h.Name] == 0 {
			names[h.Name] = position
		}
		if h.APISelectionName != "" && selections[h.APISelectionName] == 0 {
			selections[h.APISelectionName] = position
		}
	}
	for i, h := range out.Hosts {
		addHost(h, i+1)
	}
	for _, v := range local.Hosts {
		position := selections[v.Name]
		if position == 0 {
			position = names[v.Name]
		}
		if position == 0 {
			out.Hosts = append(out.Hosts, v)
			addHost(v, len(out.Hosts))
			continue
		}
		index := position - 1
		baseHost := out.Hosts[index]
		if baseHost.APISelectionName == v.Name && baseHost.Name != v.Name {
			v.Name = baseHost.Name
			if v.Meta != nil {
				v.Meta = mergeMeta(nil, v.Meta)
				delete(v.Meta.Fields, "host")
			}
		}
		out.Hosts[index] = overlay(baseHost, v)
	}
	out.Macros = map[string]string{}
	out.RegularExpressions = map[string][]RegularExpression{}
	for k, v := range base.RegularExpressions {
		out.RegularExpressions[k] = v
	}
	for k, v := range local.RegularExpressions {
		out.RegularExpressions[k] = v
	}
	if local.Meta != nil {
		if _, explicit := local.Meta.Fields["regular_expressions"]; explicit && len(local.RegularExpressions) == 0 {
			out.RegularExpressions = map[string][]RegularExpression{}
		}
	}
	out.Macros = mergeMacroMaps(base.Macros, local.Macros)
	if local.Meta != nil {
		if _, explicit := local.Meta.Fields["macros"]; explicit && len(local.Macros) == 0 {
			out.Macros = map[string]string{}
		}
	}
	out.Sources = append(append([]Source(nil), base.Sources...), local.Sources...)
	out.Files = map[string]string{}
	for _, c := range []*Config{base, local} {
		for k, v := range c.Files {
			out.Files[k] = v
		}
	}
	out.Diagnostics = append(append([]Diagnostic(nil), base.Diagnostics...), local.Diagnostics...)
	return &out
}
func hostOrigins(h Host, secrets secretFamilies) []ObjectOrigin {
	var out []ObjectOrigin
	add := func(kind, key string, m *Metadata, mask ...string) {
		if m != nil || len(mask) != 0 {
			origin := ObjectOrigin{Kind: kind, Host: h.Name, Key: key, RedactedFields: mask}
			if m != nil {
				origin.Fields = m.Fields
			}
			out = append(out, origin)
		}
	}
	add("host", h.Name, h.Meta, secrets.fields("host", h.Name, "previous_host", h.PreviousName, "address", h.Address)...)
	main, _ := AgentForItem(h, Item{})
	for _, a := range h.AgentInterfaces {
		address := a.Address
		if a.ID == main.ID && h.Address != "" {
			address = h.Address
		}
		add("agent_interface", a.ID, a.Meta, secrets.endpointFields(address, a.IP, a.DNS)...)
	}
	for _, s := range h.SNMPInterfaces {
		id := s.ID
		if id == "" && len(h.SNMPInterfaces) == 1 {
			id = "snmp1"
		}
		mask := secrets.endpointFields(s.Address, s.IP, s.DNS)
		mask = append(mask, secrets.fields("security_name", s.SecurityName, "security_level", s.SecurityLevel, "auth_protocol", s.AuthProtocol, "priv_protocol", s.PrivProtocol)...)
		add("snmp_interface", id, s.Meta, mask...)
	}
	var item func(Item, string)
	item = func(it Item, key string) {
		add("item", key, it.Meta, secrets.fields("delay", it.Delay, "timeout", it.Timeout, "history", it.History, "agent_interface", it.AgentInterface, "snmp_interface", it.SNMPInterface, "snmp_oid", it.SNMPOID, "icmp_interface", it.ICMPInterface)...)
		if d := it.Discovery; d != nil {
			add("discovery", key, d.Meta)
			for _, p := range d.Prototypes {
				if p.Delay == "" {
					p.Delay = it.Delay
				}
				if p.Timeout == "" {
					p.Timeout = it.Timeout
				}
				if p.History == "" {
					p.History = it.History
				}
				item(p, key+"/prototype/"+p.Key)
			}
			for _, t := range d.Triggers {
				tkey := t.ID
				if tkey == "" {
					tkey = digest([]byte(HostIdentity(h) + "\x00" + t.Name))[:32]
				}
				add("trigger_prototype", key+"/"+tkey, t.Meta, secrets.fields("name", t.Name, "expression", t.Expression, "recovery_expression", t.Recovery, "event_name", t.EventName)...)
			}
			for _, p := range d.Hosts {
				add("host_prototype", key+"/"+p.Host.Name, p.Host.Meta)
			}
		}
	}
	for _, it := range h.Items {
		item(it, it.Key)
	}
	for _, t := range h.Triggers {
		key := t.ID
		if key == "" {
			key = digest([]byte(HostIdentity(h) + "\x00" + t.Name))[:32]
		}
		add("trigger", key, t.Meta, secrets.fields("name", t.Name, "expression", t.Expression, "recovery_expression", t.Recovery, "event_name", t.EventName)...)
	}
	return out
}

func mergeMacroMaps(base, over map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		merged[k] = v
	}
	if len(over) == 0 {
		return merged
	}
	canonBase := make(map[string][]string, len(base))
	for k := range base {
		if c, err := canonicalMacroKey(k); err == nil {
			canonBase[c] = append(canonBase[c], k)
		}
	}
	for k, v := range over {
		if c, err := canonicalMacroKey(k); err == nil {
			if prevs, ok := canonBase[c]; ok {
				for _, prev := range prevs {
					if prev != k {
						delete(merged, prev)
					}
				}
				delete(canonBase, c)
			}
		}
		merged[k] = v
	}
	return merged
}
