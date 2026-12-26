package assessment

import (
	"maps"
	"reflect"
	"slices"

	"zabbix-proxy/internal/config"
)

type previewRedactor struct {
	current, next *config.Snapshot
	merged        *config.Config
	initialized   bool
	masks         map[objectKey]map[string]bool
	redactedHosts map[string]bool
	scrub         func(string) string
}

func newPreviewRedactor(current, next *config.Snapshot, merged *config.Config) *previewRedactor {
	return &previewRedactor{current: current, next: next, merged: merged}
}

func (r *previewRedactor) initialize() {
	if r.initialized {
		return
	}
	r.initialized = true
	values := map[string]bool{}
	r.masks = map[objectKey]map[string]bool{}
	r.redactedHosts = map[string]bool{}
	mask := func(key objectKey, field string) {
		if r.masks[key] == nil {
			r.masks[key] = map[string]bool{}
		}
		r.masks[key][field] = true
	}
	for _, s := range []*config.Snapshot{r.current, r.next} {
		if s == nil {
			continue
		}
		for _, origin := range s.Origins {
			for _, field := range origin.RedactedFields {
				mask(objectKey{origin.Kind, origin.Host, origin.Key}, field)
				if origin.Kind == "host" && field == "host" {
					r.redactedHosts[origin.Host] = true
				}
				if origin.Kind == "agent_interface" {
					mask(objectKey{"host", origin.Host, origin.Host}, "agent_interfaces")
					mask(objectKey{"host", origin.Host, origin.Host}, "address")
				}
			}
		}
		secrets, hosts, legacy := snapshotSecrets(s)
		maps.Copy(values, secrets)
		for _, h := range s.Hosts {
			sensitive := hosts[h.Name] || hosts[h.DiscoveryOwner]
			if legacy || sensitive && h.DiscoveryParent != 0 {
				mask(objectKey{"host", h.Name, h.Name}, "agent_interfaces")
				mask(objectKey{"host", h.Name, h.Name}, "address")
			}
			if !legacy && !sensitive {
				continue
			}
			for _, it := range h.Items {
				if !legacy && h.DiscoveryParent == 0 && it.DiscoveryParent == 0 {
					continue
				}
				key := it.OriginalKey
				if key == "" {
					key = it.Key
				}
				for _, field := range macroDisplayFields("item") {
					mask(objectKey{"item", h.Name, key}, field)
				}
			}
		}
	}
	if c := r.merged; c != nil {
		for _, value := range collectConfigSecrets(c, false) {
			values[value] = true
		}
	}
	delete(values, "")
	if len(values) > 0 {
		r.scrub = secretReplacer(slices.Collect(maps.Keys(values)))
	}
}

func (r *previewRedactor) change(change *Change, old, next objectKey) {
	if r == nil {
		return
	}
	r.initialize()
	for i := range change.Fields {
		f := &change.Fields[i]
		if r.masks[old][f.Field] || r.masks[next][f.Field] {
			if f.Before != nil {
				f.Before = "<redacted>"
			}
			if f.After != nil {
				f.After = "<redacted>"
			}
		} else {
			if f.Field == "previous_host" {
				if s, ok := f.Before.(string); ok && r.redactedHosts[s] {
					f.Before = "<redacted>"
				}
				if s, ok := f.After.(string); ok && r.redactedHosts[s] {
					f.After = "<redacted>"
				}
			}
			if r.scrub != nil {
				f.Before = scrubPreviewValue(f.Before, r.scrub)
				f.After = scrubPreviewValue(f.After, r.scrub)
			}
		}
	}
	if r.masks[old]["host"] || r.masks[next]["host"] || r.redactedHosts[old.host] || r.redactedHosts[next.host] {
		change.Host = "<redacted>"
		if change.Kind == "host" || r.masks[old]["host"] || r.masks[next]["host"] {
			change.Object = "<redacted>"
		}
	}
	if r.scrub != nil {
		change.Host = r.scrub(change.Host)
		change.Object = r.scrub(change.Object)
	}
}

func (r *previewRedactor) review(p *Preview) {
	r.initialize()
	if r.scrub == nil && len(r.redactedHosts) == 0 {
		return
	}
	p.Report.Objects = slices.Clone(p.Report.Objects)
	for i := range p.Report.Objects {
		o := &p.Report.Objects[i]
		o.Fields = slices.Clone(o.Fields)
		o.Effective = maps.Clone(o.Effective)
		if r.redactedHosts[o.Host] {
			if o.Kind == "host" {
				o.Name = "<redacted>"
			}
			o.Host = "<redacted>"
		}
	}
	p.Report.Diagnostics = slices.Clone(p.Report.Diagnostics)
	var hostScrub func(string) string
	if len(r.redactedHosts) > 0 {
		hostScrub = secretReplacer(slices.Collect(maps.Keys(r.redactedHosts)))
	}
	for i := range p.Report.Diagnostics {
		d := &p.Report.Diagnostics[i]
		if r.redactedHosts[d.Host] {
			d.Host = "<redacted>"
		}
		if hostScrub != nil {
			d.Object = hostScrub(d.Object)
			d.Message = hostScrub(d.Message)
		}
	}
	for i := range p.DiscoveryChanges {
		d := &p.DiscoveryChanges[i]
		if r.redactedHosts[d.Host] {
			d.Host = "<redacted>"
		}
	}
	if r.scrub == nil {
		return
	}
	scrubObjects(&p.Report, r.scrub)
	for i := range p.Report.Diagnostics {
		d := &p.Report.Diagnostics[i]
		d.Host, d.Object, d.Message = r.scrub(d.Host), r.scrub(d.Object), r.scrub(d.Message)
		if d.Location != nil {
			loc := *d.Location
			loc.Path, loc.Source.Name = r.scrub(loc.Path), r.scrub(loc.Source.Name)
			d.Location = &loc
		}
	}
	p.Report.Sources = slices.Clone(p.Report.Sources)
	for i := range p.Report.Sources {
		p.Report.Sources[i].Name = r.scrub(p.Report.Sources[i].Name)
	}
	for i := range p.DiscoveryChanges {
		d := &p.DiscoveryChanges[i]
		d.Host, d.Rule = r.scrub(d.Host), r.scrub(d.Rule)
	}
	if p.DatawayChange != nil {
		v := *p.DatawayChange
		v.Before.URL, v.Before.TokenFile = r.scrub(v.Before.URL), r.scrub(v.Before.TokenFile)
		v.After.URL, v.After.TokenFile = r.scrub(v.After.URL), r.scrub(v.After.TokenFile)
		for _, dst := range []*config.Dataway{&v.Before, &v.After} {
			dst.Prometheus.URL = r.scrub(dst.Prometheus.URL)
			dst.Prometheus.TokenFile = r.scrub(dst.Prometheus.TokenFile)
			dst.ZabbixServer.Address = r.scrub(dst.ZabbixServer.Address)
		}
		p.DatawayChange = &v
	}
	p.Error = r.scrub(p.Error)
}

// RedactTemplateChanges scrubs sensitive macros and known secrets from unbound
// template diff output before returning a console preview.
func RedactTemplateChanges(changes []Change, before, after []config.Template, merged *config.Config) {
	if len(changes) == 0 {
		return
	}
	values := map[string]bool{}
	if merged != nil {
		for _, v := range collectConfigSecrets(merged, false) {
			values[v] = true
		}
	}
	for _, list := range [][]config.Template{before, after} {
		for _, tpl := range list {
			for k, v := range tpl.Macros {
				if v != "" && config.SensitiveMacroName(k) {
					values[v] = true
				}
			}
		}
	}
	var scrub func(string) string
	if len(values) > 0 {
		scrub = secretReplacer(slices.Collect(maps.Keys(values)))
	}
	for i := range changes {
		ch := &changes[i]
		for j := range ch.Fields {
			f := &ch.Fields[j]
			if f.Field == "macros" {
				f.Before = maskMacroMap(f.Before)
				f.After = maskMacroMap(f.After)
			}
			if scrub != nil {
				f.Before = scrubPreviewValue(f.Before, scrub)
				f.After = scrubPreviewValue(f.After, scrub)
			}
		}
		if scrub != nil {
			ch.Host = scrub(ch.Host)
			ch.Object = scrub(ch.Object)
		}
	}
}

func maskMacroMap(v any) any {
	m, ok := v.(map[string]string)
	if !ok || len(m) == 0 {
		return v
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		if val != "" && config.SensitiveMacroName(k) {
			out[k] = "<redacted>"
		} else {
			out[k] = val
		}
	}
	return out
}

// Displayable fields can contain strings inside typed lists and records.
func scrubPreviewValue(value any, scrub func(string) string) any {
	if value == nil {
		return nil
	}
	var copyValue func(reflect.Value) reflect.Value
	copyValue = func(v reflect.Value) reflect.Value {
		switch v.Kind() {
		case reflect.String:
			out := reflect.New(v.Type()).Elem()
			out.SetString(scrub(v.String()))
			return out
		case reflect.Pointer, reflect.Interface:
			if v.IsNil() {
				return v
			}
			if v.Kind() == reflect.Interface {
				return copyValue(v.Elem())
			}
			out := reflect.New(v.Type().Elem())
			out.Elem().Set(copyValue(v.Elem()))
			return out
		case reflect.Struct:
			out := reflect.New(v.Type()).Elem()
			out.Set(v)
			for _, field := range jsonFields(v.Type()) {
				out.Field(field.index).Set(copyValue(v.Field(field.index)))
			}
			return out
		case reflect.Slice:
			if v.IsNil() {
				return v
			}
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := range v.Len() {
				out.Index(i).Set(copyValue(v.Index(i)))
			}
			return out
		case reflect.Map:
			if v.IsNil() {
				return v
			}
			out := reflect.MakeMapWithSize(v.Type(), v.Len())
			iter := v.MapRange()
			for iter.Next() {
				out.SetMapIndex(copyValue(iter.Key()), copyValue(iter.Value()))
			}
			return out
		default:
			return v
		}
	}
	return copyValue(reflect.ValueOf(value)).Interface()
}
