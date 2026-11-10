package config

type Diagnostic struct {
	Severity string    `json:"severity"`
	Code     string    `json:"code"`
	Host     string    `json:"host,omitempty"`
	Object   string    `json:"object,omitempty"`
	Location *Location `json:"location,omitempty"`
	Message  string    `json:"message"`
	Action   string    `json:"action"`
}

func duplicateDiagnostics(c *Config) []Diagnostic {
	var out []Diagnostic
	check := func(kind, key string, m *Metadata, seen map[string]bool) {
		if seen[key] {
			d := Diagnostic{Severity: "error", Code: "duplicate_definition", Object: kind, Message: "Duplicate object in one source: " + key, Action: "Keep one definition per source; use a separate higher-priority source for an intentional overlay."}
			if m != nil {
				for _, field := range []string{"host", "name", "key", "id"} {
					if refs := m.Fields[field]; len(refs) > 0 {
						v := refs[len(refs)-1]
						d.Location = &v
						break
					}
				}
			}
			out = append(out, d)
		}
		seen[key] = true
	}
	hosts, templates := map[string]bool{}, map[string]bool{}
	items := func(list []Item) {
		seen := map[string]bool{}
		for _, it := range list {
			check("item", it.Key, it.Meta, seen)
		}
	}
	for _, h := range c.Hosts {
		check("host", h.Name, h.Meta, hosts)
		items(h.Items)
	}
	for _, t := range c.Templates {
		check("template", t.Name, t.Meta, templates)
		items(t.Items)
	}
	return out
}
