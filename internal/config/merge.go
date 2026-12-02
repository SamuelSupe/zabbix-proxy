package config

import (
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
func mergeItems(base, over []Item) []Item {
	out := append([]Item(nil), base...)
	for _, v := range over {
		found := false
		for i, b := range out {
			if b.Key == v.Key {
				out[i] = overlay(b, v)
				found = true
				break
			}
		}
		if !found {
			out = append(out, v)
		}
	}
	return out
}
func mergeTriggers(base, over []Trigger) []Trigger {
	out := append([]Trigger(nil), base...)
	for _, v := range over {
		found := false
		for i, b := range out {
			if v.ID != "" && v.ID == b.ID || v.ID == "" && v.Name == b.Name {
				out[i] = overlay(b, v)
				found = true
				break
			}
		}
		if !found {
			out = append(out, v)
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
	out.Templates = append([]Template(nil), base.Templates...)
	for _, v := range local.Templates {
		found := false
		for i, b := range out.Templates {
			if b.Name == v.Name {
				out.Templates[i] = overlay(b, v)
				found = true
				break
			}
		}
		if !found {
			out.Templates = append(out.Templates, v)
		}
	}
	out.Hosts = append([]Host(nil), base.Hosts...)
	for _, v := range local.Hosts {
		index := -1
		for i, b := range out.Hosts {
			if b.APISelectionName != "" && b.APISelectionName == v.Name {
				index = i
				break
			}
		}
		if index < 0 {
			for i, b := range out.Hosts {
				if b.Name == v.Name {
					index = i
					break
				}
			}
		}
		if index < 0 {
			out.Hosts = append(out.Hosts, v)
			continue
		}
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
	for k, v := range base.Macros {
		out.Macros[k] = v
	}
	for k, v := range local.Macros {
		out.Macros[k] = v
	}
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
	add("host", h.Name, h.Meta)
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
		add("item", key, it.Meta, secrets.fields("delay", it.Delay, "timeout", it.Timeout, "history", it.History, "snmp_interface", it.SNMPInterface, "snmp_oid", it.SNMPOID, "icmp_interface", it.ICMPInterface)...)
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
				add("trigger_prototype", key+"/"+t.Name, t.Meta)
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
			key = t.Name
		}
		add("trigger", key, t.Meta)
	}
	return out
}
