package engine

import (
	"errors"
	"sort"
	"zabbix-proxy/internal/config"
)

// CheckConfiguration collects independent item/macro/expression failures before
// the final whole-graph check. It never substitutes a partial runnable snapshot.
func CheckConfiguration(c *config.Config, current ...*config.Snapshot) ([]config.Diagnostic, *config.Snapshot) {
	var out []config.Diagnostic
	metadata := map[string]*config.Metadata{}
	add := func(host, key, field string, m *config.Metadata, err error) {
		if err == nil {
			return
		}
		var failure *configurationFailure
		if errors.As(err, &failure) {
			host, key, field = failure.host, failure.key, failure.field
			m = metadata[host+"\x00"+key]
		}
		d := config.Diagnostic{Severity: "error", Code: "configuration_invalid", Host: host, Object: key, Message: err.Error(), Action: "Correct the indicated object and regenerate the preview."}
		var conflict *config.ProjectionConflict
		if errors.As(err, &conflict) {
			d.Code = "discovery_collision"
			d.Host = conflict.Host
			d.Object = conflict.Key
		}

		if m != nil {
			if refs := m.Fields[field]; len(refs) > 0 {
				v := refs[len(refs)-1]
				d.Location = &v
			}
		}
		out = append(out, d)
	}
	for _, src := range c.Hosts {
		h, err := c.ExpandHost(src)
		if err != nil {
			add(src.Name, src.Name, "templates", src.Meta, err)
			continue
		}
		var item func(config.Item, bool)
		item = func(it config.Item, prototype bool) {
			it.SemanticsVersion = h.SemanticsVersion
			if !prototype && !config.Active(it.Enabled) {
				return
			}
			if err := config.ExpandItem(&it, h.Macros, h.Name, h.MacroPriority); err != nil {
				add(h.Name, it.Key, "key", it.Meta, err)
			}
			metadata[h.Name+"\x00"+it.Key] = it.Meta
			basic := it
			basic.Preprocessing = nil
			basic.Discovery = nil
			if it.Mode == "nested" && it.Discovery != nil {
				basic.Discovery = &config.Discovery{}
			}
			add(h.Name, it.Key, "mode", it.Meta, validateItem(h, basic))
			for _, s := range it.Preprocessing {
				check := basic
				check.Preprocessing = []config.Step{s}
				add(h.Name, it.Key, "preprocessing", it.Meta, validateItem(h, check))
			}
			if it.Mode == "calculated" && !prototype {
				_, err := parseExpression(it.Formula)
				add(h.Name, it.Key, "formula", it.Meta, err)
			}
			if d := it.Discovery; d != nil {
				for _, p := range d.Prototypes {
					item(p, true)
				}
			}
		}
		for _, it := range h.Items {
			item(it, false)
		}
		for _, tr := range h.Triggers {
			if !config.Active(tr.Enabled) {
				continue
			}
			tr.Dependencies = append([]string(nil), tr.Dependencies...)
			if err := config.ExpandTrigger(&tr, h); err != nil {
				add(h.Name, tr.Name, "recovery_expression", tr.Meta, err)
				continue
			}
			metadata[h.Name+"\x00"+tr.ID] = tr.Meta
			for _, field := range []struct{ name, value string }{{"expression", tr.Expression}, {"recovery_expression", tr.Recovery}} {
				if field.value != "" {
					_, err := parseExpression(field.value)
					add(h.Name, tr.Name, field.name, tr.Meta, err)
				}
			}
		}
	}
	candidate, err := c.Compile()
	if err != nil {
		add("", "", "", nil, err)
	} else {
		snap := candidate
		if len(current) > 0 && current[0] != nil {
			snap, _, err = config.ProjectConfiguration(current[0], snap)
		}
		if err == nil {
			err = Validate(snap)
		}
		before := len(out)
		add("", "", "", nil, err)
		if len(current) > 0 && current[0] != nil && len(out) > before && out[len(out)-1].Code == "configuration_invalid" {
			out[len(out)-1].Code = "projected_graph_invalid"
		}
	}
	return out, candidate
}
func PreprocessingTypes() []string {
	var out []string
	for s := range supportedSteps {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
func ExpressionFunctions() []string {
	var out []string
	seen := map[string]bool{}
	for s := range functions {
		out = append(out, s)
		seen[s] = true
	}
	for s := range valueFunctions {
		if !seen[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

type configurationFailure struct {
	host, key, field string
	err              error
}

func (e *configurationFailure) Error() string { return e.err.Error() }
func locatedFailure(host, key, field string, err error) error {
	return &configurationFailure{host, key, field, err}
}
