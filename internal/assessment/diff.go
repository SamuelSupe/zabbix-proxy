package assessment

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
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

type comparableObject struct {
	kind, host, key string
	fields          map[string]any
}

func objects(s *config.Snapshot) map[string]comparableObject {
	out := map[string]comparableObject{}
	if s == nil {
		return out
	}
	hostIDs := map[string]string{}
	for _, h := range s.Hosts {
		hostIDs[h.Name] = config.HostIdentity(h)
	}
	add := func(kind, host, key string, v any) {
		identity := host
		if value, exists := hostIDs[host]; exists {
			identity = value
		}
		indexKey := key
		if kind == "host" {
			indexKey = identity
		}
		if item, ok := v.(config.Item); ok && item.ID != 0 {
			indexKey = "item:" + strconv.FormatInt(item.ID, 10)
		}
		b, _ := json.Marshal(v)
		var fields map[string]any
		json.Unmarshal(b, &fields)
		delete(fields, "id")
		delete(fields, "original_key")
		delete(fields, "discovery_seen")
		delete(fields, "discovery_parent")
		delete(fields, "discovery_key")
		delete(fields, "discovery_macros")
		delete(fields, "discovery_prototype")
		delete(fields, "auto_id")
		delete(fields, "manual_enabled")
		out[Hash([]string{kind, identity, indexKey})] = comparableObject{kind, host, key, fields}
	}
	for _, rule := range s.Correlations {
		add("correlation", "", rule.Name, rule)
	}
	if s.HostObjects != nil {
		add("service", "", "host_objects", s.HostObjects)
	}
	if s.SNMPObjects != nil {
		add("service", "", "snmp_objects", s.SNMPObjects)
	}
	for _, h := range s.Hosts {
		metadata := h
		metadata.DeclaredMacroKeys = nil
		metadata.DiscoveryMacros = nil
		metadata.DiscoveryDefinition = nil
		metadata.DiscoveryIdentity = ""
		metadata.StateIdentity = ""
		metadata.APISelectionName = ""
		metadata.APISourceID = ""
		metadata.Items = nil
		metadata.Triggers = nil
		add("host", h.Name, h.Name, metadata)
		for _, it := range h.Items {
			if it.HostObjectItem {
				continue
			}
			key := it.OriginalKey
			if key == "" {
				key = it.Key
			}
			add("item", h.Name, key, it)
		}
		for _, tr := range h.Triggers {
			add("trigger", h.Name, tr.ID, tr)
		}
	}
	return out
}
func Diff(current *config.Snapshot, next *config.Snapshot) []Change {
	a, b := objects(current), objects(next)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []Change
	for k := range keys {
		old, was := a[k]
		new, exists := b[k]
		v := new
		action := "update"
		if !was {
			action = "add"
		}
		if !exists {
			action = "remove"
			v = old
		}
		ch := Change{Ref: Hash([]string{v.kind, v.host, v.key})[:24], Kind: v.kind, Host: v.host, Object: SafeKey(v.key), Action: action}
		if v.kind == "correlation" && (!was || !exists) {
			for _, field := range []string{"filter", "operations", "status"} {
				var before, after any
				if was {
					before = old.fields[field]
				}
				if exists {
					after = new.fields[field]
				}
				ch.Fields = append(ch.Fields, FieldChange{field, SafeValue(field, before), SafeValue(field, after)})
			}
		}
		if was && exists {
			fields := map[string]bool{}
			for f := range old.fields {
				fields[f] = true
			}
			for f := range new.fields {
				fields[f] = true
			}
			for f := range fields {
				if Hash(old.fields[f]) != Hash(new.fields[f]) {
					ch.Fields = append(ch.Fields, FieldChange{f, SafeValue(f, old.fields[f]), SafeValue(f, new.fields[f])})
				}
			}
			if len(ch.Fields) == 0 {
				continue
			}
			sort.Slice(ch.Fields, func(i, j int) bool { return ch.Fields[i].Field < ch.Fields[j].Field })
		}
		out = append(out, ch)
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
		next, impact, err := config.ProjectConfiguration(current, candidate.Snapshot)
		if err == nil {
			err = engine.Validate(next)
		}
		if err != nil {
			d := config.Diagnostic{Severity: "error", Code: "projected_graph_invalid", Message: err.Error(), Action: "Correct the discovery/static object conflict or linked dependencies, then regenerate the preview."}
			var conflict *config.ProjectionConflict
			if errors.As(err, &conflict) {
				d.Code = "discovery_collision"
				d.Host = conflict.Host
				d.Object = SafeKey(conflict.Key)
			}
			p.Report.Status = "blocked"
			p.Report.GraphValidation = "failed"
			p.Report.Diagnostics = append(append([]config.Diagnostic(nil), p.Report.Diagnostics...), d)
			redactReport(&p.Report, candidate.Merged)
			p.CanHotReload = false
			return p
		}
		p.DynamicReset = impact.Reset
		p.DynamicRetained = impact.Retained
		for _, change := range impact.Rules {
			change.Rule = SafeKey(change.Rule)
			p.DiscoveryChanges = append(p.DiscoveryChanges, change)
		}
		p.Changes = Diff(current, next)
		if boot != nil {
			before := boot.Dataway
			if current != nil && current.Dataway != nil {
				before = *current.Dataway
			}
			after := candidate.Local.Dataway
			if before != after {
				p.DatawayChange = &DatawayChange{Before: before, After: after, Retarget: before.URL != after.URL || before.TokenFile != after.TokenFile}
				change := Change{Kind: "service", Object: "dataway", Action: "update"}
				for _, field := range []struct {
					name          string
					before, after any
				}{{"url", before.URL, after.URL}, {"token_file", before.TokenFile, after.TokenFile}, {"batch", before.Batch, after.Batch}} {
					if Hash(field.before) != Hash(field.after) {
						change.Fields = append(change.Fields, FieldChange{field.name, field.before, field.after})
					}
				}
				p.Changes = append(p.Changes, change)
			}
		}
		if len(p.RestartRequired) > 0 {
			before, after := Runtime(boot), Runtime(candidate.Local)
			ch := Change{Kind: "service", Object: "runtime", Action: "update"}
			for _, field := range p.RestartRequired {
				ch.Fields = append(ch.Fields, FieldChange{Field: field, Before: SafeValue(field, before[field]), After: SafeValue(field, after[field])})
			}
			p.Changes = append(p.Changes, ch)
		}

		p.PlanHash = Hash(struct {
			Candidate string
			Revision  int64
			Baseline  string
		}{candidate.Report.CandidateHash, p.Revision, baseline})
	}
	return p
}

func (p Preview) ValidationError() error {
	if p.Report.Status == "blocked" {
		return fmt.Errorf("preview blocked by %d diagnostic(s)", len(p.Report.Diagnostics))
	}
	return nil
}
