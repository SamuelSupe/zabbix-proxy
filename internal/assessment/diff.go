package assessment

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"zabbix-proxy/internal/engine"

	"zabbix-proxy/internal/config"
)

type FieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}
type Change struct {
	Ref    string        `json:"ref"`
	Kind   string        `json:"kind"`
	Host   string        `json:"host"`
	Object string        `json:"object"`
	Action string        `json:"action"`
	Fields []FieldChange `json:"fields,omitempty"`
}
type Preview struct {
	NoChanges        bool                     `json:"no_changes,omitempty"`
	TemplateChanges  []Change                 `json:"template_changes,omitempty"`
	DatawayChange    *DatawayChange           `json:"dataway_change,omitempty"`
	CanHotReload     bool                     `json:"can_hot_reload"`
	Error            string                   `json:"error,omitempty"`
	SourcesChanged   bool                     `json:"sources_changed"`
	Report           Report                   `json:"report"`
	Baseline         string                   `json:"baseline"`
	Revision         int64                    `json:"active_revision"`
	PlanHash         string                   `json:"plan_hash"`
	Changes          []Change                 `json:"changes"`
	RestartRequired  []string                 `json:"restart_required"`
	DynamicReset     int                      `json:"discovered_objects_reset"`
	DynamicRetained  int                      `json:"discovered_objects_retained"`
	DiscoveryChanges []config.DiscoveryChange `json:"discovery_changes,omitempty"`
}

type DatawayChange struct {
	Before   config.Dataway `json:"before"`
	After    config.Dataway `json:"after"`
	Retarget bool           `json:"retarget"`
}

func Runtime(c *config.Config) map[string]any {
	return map[string]any{"console": c.Console, "reload_mode": c.ReloadMode, "listen": c.Listen, "admin": c.Admin, "state_dir": c.StateDir, "max_pending": c.MaxPending, "max_frame": c.MaxFrame, "workers": c.Workers, "tls": c.TLS, "snmp_traps": c.SNMPTraps}
}
func RestartFields(current, next *config.Config) []string {
	if current == nil || next == nil {
		return nil
	}
	a, b := Runtime(current), Runtime(next)
	var fields []string
	for k, v := range a {
		if Hash(v) != Hash(b[k]) {
			fields = append(fields, k)
		}
	}
	sort.Strings(fields)
	return fields
}

type objectKey struct{ kind, host, key string }

type diffIdentity struct {
	objectKey
	itemID int64
}

type comparableObject struct {
	key   objectKey
	value any
}

func objects(s *config.Snapshot) map[diffIdentity]comparableObject {
	if s == nil {
		return nil
	}
	count := len(s.Hosts) + len(s.Correlations) + 2
	for _, h := range s.Hosts {
		count += len(h.Items) + len(h.Triggers)
	}
	out := make(map[diffIdentity]comparableObject, count)
	add := func(kind, host, key, identity, indexKey string, id int64, v any) {
		out[diffIdentity{objectKey{kind, identity, indexKey}, id}] = comparableObject{objectKey{kind, host, key}, v}
	}
	for i := range s.Correlations {
		rule := &s.Correlations[i]
		add("correlation", "", rule.Name, "", rule.Name, 0, rule)
	}
	if s.HostObjects != nil {
		add("service", "", "host_objects", "", "host_objects", 0, s.HostObjects)
	}
	if s.SNMPObjects != nil {
		add("service", "", "snmp_objects", "", "snmp_objects", 0, s.SNMPObjects)
	}
	for i := range s.Hosts {
		h := &s.Hosts[i]
		identity := config.HostIdentity(*h)
		metadata := *h
		metadata.Items, metadata.Triggers = nil, nil
		metadata.DiscoveryDefinition = nil
		add("host", h.Name, h.Name, identity, identity, 0, &metadata)
		for j := range h.Items {
			it := &h.Items[j]
			if it.HostObjectItem {
				continue
			}
			key := it.OriginalKey
			if key == "" {
				key = it.Key
			}
			indexKey := key
			if it.ID != 0 {
				indexKey = ""
			}
			add("item", h.Name, key, identity, indexKey, it.ID, it)
		}
		for j := range h.Triggers {
			tr := &h.Triggers[j]
			add("trigger", h.Name, tr.ID, identity, tr.ID, 0, tr)
		}
	}
	return out
}

type diffField struct {
	index     int
	name      string
	omitEmpty bool
}

var diffTypeFields sync.Map

func jsonFields(t reflect.Type) []diffField {
	if cached, ok := diffTypeFields.Load(t); ok {
		return cached.([]diffField)
	}
	fields := make([]diffField, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, flags, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields = append(fields, diffField{i, name, strings.Contains(flags, "omitempty")})
	}
	diffTypeFields.Store(t, fields)
	return fields
}

func (f diffField) value(v reflect.Value) reflect.Value {
	value := v.Field(f.index)
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
		if value.IsNil() {
			return reflect.Value{}
		}
		if f.omitEmpty && (value.Kind() == reflect.Slice || value.Kind() == reflect.Map) && value.Len() == 0 {
			return reflect.Value{}
		}
	default:
		if f.omitEmpty && value.IsZero() {
			return reflect.Value{}
		}
	}
	return value
}

func diffValue(v reflect.Value) any {
	if v.IsValid() {
		return v.Interface()
	}
	return nil
}

func equivalentFields(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	switch a.Kind() {
	case reflect.Pointer, reflect.Interface:
		return equivalentFields(a.Elem(), b.Elem())
	case reflect.Struct:
		for _, field := range jsonFields(a.Type()) {
			if !equivalentFields(field.value(a), field.value(b)) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !equivalentFields(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a.Interface(), b.Interface())
	}
}

func (old comparableObject) changedFields(next comparableObject) []FieldChange {
	if reflect.DeepEqual(old.value, next.value) {
		return nil
	}
	a, b := reflect.ValueOf(old.value).Elem(), reflect.ValueOf(next.value).Elem()
	var changes []FieldChange
	for _, f := range jsonFields(a.Type()) {
		switch f.name {
		case "id", "original_key", "discovery_seen", "discovery_parent", "discovery_key", "discovery_macros",
			"discovery_prototype", "auto_id", "manual_enabled", "declared_macro_keys", "discovery_definition",
			"discovery_identity", "state_identity", "api_selection_name":
			continue
		case "api_source_id":
			if old.key.kind == "host" {
				continue
			}
		}
		before, after := f.value(a), f.value(b)
		if !equivalentFields(before, after) {
			changes = append(changes, FieldChange{f.name, SafeValue(f.name, diffValue(before)), SafeValue(f.name, diffValue(after))})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Field < changes[j].Field })
	return changes
}

func Diff(current, next *config.Snapshot) []Change {
	return diff(current, next, newPreviewRedactor(current, next, nil))
}

func diff(current, next *config.Snapshot, redact *previewRedactor) []Change {
	a, b := objects(current), objects(next)
	var out []Change
	add := func(old, next comparableObject, action string) {
		v := next
		if action == "remove" {
			v = old
		}
		var fields []FieldChange
		if action == "update" {
			fields = old.changedFields(next)
			if len(fields) == 0 {
				return
			}
		} else if v.key.kind == "correlation" {
			rule := v.value.(*config.Correlation)
			for _, f := range []FieldChange{{Field: "filter", After: rule.Filter}, {Field: "operations", After: rule.Operations}, {Field: "status", After: rule.Status}} {
				if action == "remove" {
					f.Before, f.After = f.After, nil
				}
				fields = append(fields, f)
			}
		}
		kind, host, key := v.key.kind, v.key.host, v.key.key
		change := Change{Ref: Hash([]string{kind, host, key})[:24], Kind: kind, Host: host, Object: SafeKey(key), Action: action, Fields: fields}
		redact.change(&change, old.key, next.key)
		out = append(out, change)
	}
	for k, old := range a {
		if next, ok := b[k]; ok {
			add(old, next, "update")
		} else {
			add(old, comparableObject{}, "remove")
		}
	}
	for k, next := range b {
		if _, ok := a[k]; !ok {
			add(comparableObject{}, next, "add")
		}
	}
	for _, name := range []string{"agent_availability", "snmp_availability"} {
		beforePolicy, afterPolicy := config.AgentAvailability{}, config.AgentAvailability{}
		if current != nil {
			beforePolicy = current.AgentAvailability
			if name == "snmp_availability" {
				beforePolicy = current.SNMPAvailability
			}
		}
		if next != nil {
			afterPolicy = next.AgentAvailability
			if name == "snmp_availability" {
				afterPolicy = next.SNMPAvailability
			}
		}
		bp, br, bu, _ := beforePolicy.Durations()
		ap, ar, au, _ := afterPolicy.Durations()
		policyChange := Change{Ref: Hash([]string{"service", "", name})[:24], Kind: "service", Object: name, Action: "update"}
		for _, field := range []struct {
			name          string
			before, after int64
		}{{"unreachable_period", bp, ap}, {"unreachable_delay", br, ar}, {"unavailable_delay", bu, au}} {
			if field.before != field.after {
				policyChange.Fields = append(policyChange.Fields, FieldChange{field.name, fmt.Sprintf("%ds", field.before), fmt.Sprintf("%ds", field.after)})
			}
		}
		if len(policyChange.Fields) > 0 {
			redact.change(&policyChange, objectKey{}, objectKey{})
			out = append(out, policyChange)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		left, right := a.Kind+a.Host+a.Object+a.Action, b.Kind+b.Host+b.Object+b.Action
		if left == right {
			return a.Ref < b.Ref
		}
		return left < right
	})
	return out
}
func BuildPreview(candidate *Candidate, current *config.Snapshot, boot *config.Config, baseline string) Preview {
	p := Preview{Report: candidate.Report, Baseline: baseline, Changes: []Change{}, RestartRequired: RestartFields(boot, candidate.Local)}
	if current != nil {
		p.SourcesChanged = Hash(current.Sources) != Hash(candidate.Report.Sources)
		p.Revision = current.Revision
	}
	if candidate.Error() == nil {
		p.CanHotReload = current != nil && len(p.RestartRequired) == 0
		next, impact, err := candidate.project(current)
		redact := newPreviewRedactor(current, next, candidate.Merged)
		if err != nil {
			d := config.Diagnostic{Severity: "error", Code: "projected_graph_invalid", Message: err.Error(), Action: "Correct the discovery/static object conflict or linked dependencies, then regenerate the preview."}
			var conflict *config.ProjectionConflict
			if errors.As(err, &conflict) {
				d.Code = "discovery_collision"
				d.Host = conflict.Host
				d.Object = conflict.Key
			}
			p.Report.Status = "blocked"
			p.Report.GraphValidation = "failed"
			p.Report.Diagnostics = append(append([]config.Diagnostic(nil), p.Report.Diagnostics...), d)
			redactReport(&p.Report, candidate.Merged)
			p.CanHotReload = false
			newPreviewRedactor(current, candidate.Snapshot, candidate.Merged).review(&p)
			return p
		}
		p.DynamicReset = impact.Reset
		p.DynamicRetained = impact.Retained
		for _, change := range impact.Rules {
			change.Rule = SafeKey(change.Rule)
			p.DiscoveryChanges = append(p.DiscoveryChanges, change)
		}
		p.Changes = diff(current, next, redact)
		if boot != nil {
			before := boot.Dataway
			if current != nil && current.Dataway != nil {
				before = *current.Dataway
			}
			after := candidate.Local.Dataway
			if before != after {
				p.DatawayChange = &DatawayChange{Before: before, After: after, Retarget: before.URL != after.URL || before.TokenFile != after.TokenFile || before.Prometheus.URL != "" && before.Prometheus.URL != after.Prometheus.URL || before.Prometheus.TokenFile != after.Prometheus.TokenFile || before.ZabbixServer.Address != "" && before.ZabbixServer.Address != after.ZabbixServer.Address}
				change := Change{Ref: Hash([]string{"service", "", "dataway"})[:24], Kind: "service", Object: "dataway", Action: "update"}
				for _, field := range []struct {
					name          string
					before, after any
				}{{"url", before.URL, after.URL}, {"token_file", before.TokenFile, after.TokenFile}, {"batch", before.Batch, after.Batch}, {"disabled", before.Disabled, after.Disabled}, {"prometheus", before.Prometheus, after.Prometheus}, {"zabbix_server", before.ZabbixServer, after.ZabbixServer}} {
					if Hash(field.before) != Hash(field.after) {
						change.Fields = append(change.Fields, FieldChange{field.name, field.before, field.after})
					}
				}
				redact.change(&change, objectKey{}, objectKey{})
				p.Changes = append(p.Changes, change)
			}
		}
		if boot != nil || current != nil {
			var before, after *config.ZabbixForward
			if current != nil {
				before = config.CloneZabbixForward(current.ZabbixForward)
			} else if boot != nil {
				before = config.CloneZabbixForward(boot.ZabbixForward)
			}
			if candidate.Local != nil && candidate.Local.ZabbixForward != nil {
				after = config.CloneZabbixForward(candidate.Local.ZabbixForward)
			}
			if change := zabbixForwardChange(before, after); change != nil {
				redact.change(change, objectKey{}, objectKey{})
				p.Changes = append(p.Changes, *change)
			}
		}
		if len(p.RestartRequired) > 0 {
			before, after := Runtime(boot), Runtime(candidate.Local)
			ch := Change{Ref: Hash([]string{"service", "", "runtime"})[:24], Kind: "service", Object: "runtime", Action: "update"}
			for _, field := range p.RestartRequired {
				ch.Fields = append(ch.Fields, FieldChange{Field: field, Before: SafeValue(field, before[field]), After: SafeValue(field, after[field])})
			}
			redact.change(&ch, objectKey{}, objectKey{})
			p.Changes = append(p.Changes, ch)
		}

		p.PlanHash = Hash(struct {
			Candidate string
			Revision  int64
			Baseline  string
		}{candidate.Report.CandidateHash, p.Revision, baseline})
		redact.review(&p)
	} else {
		newPreviewRedactor(current, candidate.Snapshot, candidate.Merged).review(&p)
	}
	return p
}

func (candidate *Candidate) project(current *config.Snapshot) (*config.Snapshot, config.ProjectionImpact, error) {
	if p := candidate.projection; p != nil && p.Snapshot != nil {
		if current == nil && p.Current == nil || current != nil && p.Current != nil &&
			current.Revision == p.Revision && current.Hash == p.Hash &&
			(current == p.Current || p.Revision != 0 && p.Hash != "") {
			return p.Snapshot, p.Impact, nil
		}
	}
	next, impact, err := config.ProjectConfiguration(current, candidate.Snapshot)
	if err == nil {
		err = engine.Validate(next)
	}
	return next, impact, err
}

func (p Preview) ValidationError() error {
	if p.Report.Status == "blocked" {
		return fmt.Errorf("preview blocked by %d diagnostic(s)", len(p.Report.Diagnostics))
	}
	return nil
}

func zabbixForwardChange(before, after *config.ZabbixForward) *Change {
	fields := func(f *config.ZabbixForward) map[string]any {
		var c *config.ZabbixForward
		if f == nil {
			c = &config.ZabbixForward{}
		} else {
			c = config.CloneZabbixForward(f)
		}
		c.Normalize()
		return map[string]any{
			"enabled":           c.Enabled,
			"address":           c.Address,
			"timeout":           c.Timeout,
			"max_queue":         c.MaxQueue,
			"batch":             c.Batch,
			"workers":           c.Workers,
			"forward_heartbeat": config.Active(c.ForwardHeartbeat),
			"tls_mode":          c.TLSMode,
			"psk_identity":      c.PSKIdentity,
			"psk_file":          c.PSKFile,
			"hosts":             c.Hosts,
		}
	}
	a, b := fields(before), fields(after)
	if Hash(a) == Hash(b) {
		return nil
	}
	change := Change{Ref: Hash([]string{"service", "", "zabbix_forward"})[:24], Kind: "service", Object: "zabbix_forward", Action: "update"}
	for _, key := range []string{"enabled", "address", "timeout", "max_queue", "batch", "workers", "forward_heartbeat", "tls_mode", "psk_identity", "psk_file", "hosts"} {
		if Hash(a[key]) == Hash(b[key]) {
			continue
		}
		av, bv := a[key], b[key]
		if key == "psk_file" {
			if s, _ := av.(string); s != "" {
				av = "<redacted>"
			}
			if s, _ := bv.(string); s != "" {
				bv = "<redacted>"
			}
		}
		change.Fields = append(change.Fields, FieldChange{Field: key, Before: av, After: bv})
	}
	if len(change.Fields) == 0 {
		return nil
	}
	return &change
}
