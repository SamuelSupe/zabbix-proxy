package assessment

import "zabbix-proxy/internal/config"

// MonitorRule describes the effective trigger using the same secret masking as
// the console preview. Ref remains stable across expression and severity changes.
type MonitorRule struct {
	Ref    string         `json:"id"`
	Host   string         `json:"host"`
	Fields map[string]any `json:"definition"`
}

func MonitorRules(s *config.Snapshot) []MonitorRule {
	redact := newPreviewRedactor(nil, s, nil)
	var rules []MonitorRule
	for _, h := range s.Hosts {
		for _, t := range h.Triggers {
			id := t.ID
			if id == "" {
				id = t.Name
			}
			key := objectKey{"trigger", h.Name, id}
			c := Change{Kind: "trigger", Host: h.Name, Fields: []FieldChange{
				{Field: "name", After: t.Name}, {Field: "expression", After: t.Expression}, {Field: "recovery_expression", After: t.Recovery},
				{Field: "severity", After: t.Severity}, {Field: "enabled", After: config.Active(h.Enabled) && config.Active(t.Enabled)},
				{Field: "recovery_mode", After: t.RecoveryMode}, {Field: "event_mode", After: t.EventMode}, {Field: "dependencies", After: t.Dependencies},
			}}
			redact.change(&c, key, key)
			fields := make(map[string]any, len(c.Fields))
			for _, f := range c.Fields {
				fields[f.Field] = f.After
			}
			rules = append(rules, MonitorRule{Hash([]string{"trigger", h.Name, id})[:24], c.Host, fields})
		}
	}
	return rules
}
