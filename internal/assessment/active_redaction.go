package assessment

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"zabbix-proxy/internal/config"
)

// Older snapshots only recorded whether external secrets were used. Without
// field provenance even a fragment returned by regsub can be sensitive.
func snapshotSecrets(s *config.Snapshot) (map[string]bool, map[string]bool, bool) {
	values, sensitiveHosts := map[string]bool{}, map[string]bool{}
	if s == nil {
		return values, sensitiveHosts, false
	}
	var scopes *map[string][]string
	for _, origin := range s.Origins {
		if origin.SecretMacroScopes != nil {
			scopes = origin.SecretMacroScopes
			break
		}
	}
	legacy := s.Sensitive && scopes == nil && len(s.SecretMacroNames) == 0
	add := func(value string) {
		if value != "" {
			values[value] = true
		}
	}
	addMacros := func(scope string, macros map[string]string) bool {
		names := s.SecretMacroNames
		if scopes != nil {
			names = (*scopes)[scope]
		}
		sensitive := false
		for name, value := range macros {
			if legacy || slices.Contains(names, name) || config.SensitiveMacroName(name) {
				add(value)
				sensitive = true
			}
		}
		return sensitive
	}
	type scopedTemplate struct {
		scope    string
		template *config.Template
	}
	visited := map[scopedTemplate]bool{}
	visitedDiscovery := map[*config.Discovery]bool{}
	visitedHost := map[*config.Host]bool{}
	var host func(config.Host) bool
	var items func([]config.Item)
	items = func(list []config.Item) {
		for _, it := range list {
			if d := it.Discovery; d != nil && !visitedDiscovery[d] {
				visitedDiscovery[d] = true
				items(d.Prototypes)
				for i := range d.Hosts {
					p := &d.Hosts[i]
					host(p.Host)
					addMacros(p.Host.Name, p.Macros)
					for j := range p.Templates {
						t := &p.Templates[j]
						key := scopedTemplate{p.Host.Name, t}
						if !visited[key] {
							visited[key] = true
							addMacros(p.Host.Name, t.Macros)
							items(t.Items)
						}
					}
				}
			}
		}
	}
	host = func(h config.Host) bool {
		sensitive := addMacros(h.Name, h.Macros)
		for _, iface := range h.SNMPInterfaces {
			add(iface.Community)
			add(iface.AuthPassphrase)
			add(iface.PrivPassphrase)
		}
		items(h.Items)
		if h.DiscoveryDefinition != nil && !visitedHost[h.DiscoveryDefinition] {
			visitedHost[h.DiscoveryDefinition] = true
			sensitive = host(*h.DiscoveryDefinition) || sensitive
		}
		return sensitive
	}
	for _, h := range s.Hosts {
		sensitiveHosts[h.Name] = host(h)
	}
	// Derived hosts can carry inherited credentials under a newly expanded
	// hostname. Match their stored values against credentials already scoped
	// and collected from the static graph, and propagate sensitivity transitively
	// across multi-hop nested discovered hosts.
	for _, h := range s.Hosts {
		if h.DiscoveryParent != 0 && !sensitiveHosts[h.Name] {
			for _, value := range h.Macros {
				if values[value] {
					sensitiveHosts[h.Name] = true
					break
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, h := range s.Hosts {
			if h.DiscoveryParent != 0 && !sensitiveHosts[h.Name] && sensitiveHosts[h.DiscoveryOwner] {
				sensitiveHosts[h.Name] = true
				changed = true
			}
		}
	}
	return values, sensitiveHosts, legacy
}

func redactActiveObjects(r *Report, s *config.Snapshot) {
	values, sensitiveHosts, legacy := snapshotSecrets(s)
	redactedHosts := map[string]bool{}
	for _, origin := range s.Origins {
		if origin.Kind == "host" && slices.Contains(origin.RedactedFields, "host") {
			redactedHosts[origin.Host] = true
		}
	}
	derivedHosts := map[string]bool{}
	derivedItems := map[string]bool{}
	for _, h := range s.Hosts {
		if legacy || !sensitiveHosts[h.Name] && !sensitiveHosts[h.DiscoveryOwner] {
			continue
		}
		// LLD rows can outlive the prototype and overrides that produced them.
		// Their stored values alone cannot identify a transformed secret.
		if h.DiscoveryParent != 0 {
			derivedHosts[h.Name] = true
			continue
		}
		for _, it := range h.Items {
			if it.DiscoveryParent != 0 {
				key := it.OriginalKey
				if key == "" {
					key = it.Key
				}
				markDerivedItem(derivedItems, h.Name, key, "item", it)
			}
		}
	}
	if legacy || len(derivedHosts)+len(derivedItems)+len(redactedHosts) > 0 {
		for i := range r.Objects {
			o := &r.Objects[i]
			if legacy || derivedHosts[o.Host] || derivedItems[o.Ref] {
				if o.Kind == "trigger_prototype" {
					o.Name = "<redacted>"
				}
				for _, field := range macroDisplayFields(o.Kind) {
					if _, ok := o.Effective[field]; ok {
						o.Effective[field] = "<redacted>"
					}
				}
			}
			if redactedHosts[o.Host] {
				if o.Kind == "host" {
					o.Name = "<redacted>"
				}
				o.Host = "<redacted>"
			}
		}
	}
	if len(values) > 0 {
		scrub := secretReplacer(slices.Collect(maps.Keys(values)))
		scrubObjects(r, scrub)
		if len(r.Sources) > 0 {
			r.Sources = slices.Clone(r.Sources)
			for i := range r.Sources {
				r.Sources[i].Name = scrub(r.Sources[i].Name)
			}
		}
	}
}

func markDerivedItem(refs map[string]bool, host, key, kind string, it config.Item) {
	refs[Hash([]string{kind, host, key})[:24]] = true
	if d := it.Discovery; d != nil {
		for _, p := range d.Prototypes {
			markDerivedItem(refs, host, key+"/prototype/"+p.Key, "item_prototype", p)
		}
		for _, tr := range d.Triggers {
			tkey := tr.ID
			if tkey == "" {
				tkey = tr.Name
			}
			refs[Hash([]string{"trigger_prototype", host, key + "/" + tkey})[:24]] = true
		}
	}
}

// Longer values must win when one credential is a prefix of another.
func secretReplacer(values []string) func(string) string {
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	seen := make(map[string]bool, len(values))
	pairs := make([]string, 0, 2*len(values)+2)
	pairs = append(pairs, "<redacted>", "<redacted>")
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			pairs = append(pairs, v, "<redacted>")
		}
	}
	return strings.NewReplacer(pairs...).Replace
}

func scrubObjects(r *Report, scrub func(string) string) {
	for i := range r.Objects {
		o := &r.Objects[i]
		o.Name, o.Host = scrub(o.Name), scrub(o.Host)
		for field, value := range o.Effective {
			o.Effective[field] = scrubPreviewValue(value, scrub)
		}
		for j := range o.Fields {
			f := &o.Fields[j]
			f.Field = scrub(f.Field)
			f.Winner.Path = scrub(f.Winner.Path)
			f.Winner.Source.Name = scrub(f.Winner.Source.Name)
			f.Overridden = slices.Clone(f.Overridden)
			for k := range f.Overridden {
				f.Overridden[k].Path = scrub(f.Overridden[k].Path)
				f.Overridden[k].Source.Name = scrub(f.Overridden[k].Source.Name)
			}
		}
	}
}

func macroDisplayFields(kind string) []string {
	switch kind {
	case "item", "item_prototype":
		return []string{"delay", "timeout", "history", "agent_interface", "snmp_interface", "snmp_oid", "icmp_interface"}
	case "agent_interface":
		return []string{"address", "ip", "dns"}
	case "snmp_interface":
		return []string{"address", "ip", "dns", "security_name", "security_level", "auth_protocol", "priv_protocol"}
	}
	return nil
}
