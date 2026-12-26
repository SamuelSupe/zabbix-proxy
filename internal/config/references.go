package config

import "strings"

// Rename only item-query host components, skipping quoted literals and item-key
// parameter brackets. Replacing arbitrary text would corrupt filesystem paths
// inside keys, regexp patterns, log searches, and literal URLs.
func rebindReferences(value string, names map[string]string) string {
	var out strings.Builder
	quote := byte(0)
	bracketDepth := 0
	for i := 0; i < len(value); {
		ch := value[i]
		if quote != 0 {
			out.WriteByte(ch)
			i++
			if ch == '\\' && i < len(value) {
				out.WriteByte(value[i])
				i++
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' {
			quote = ch
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == '[' {
			bracketDepth++
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == ']' {
			if bracketDepth > 0 {
				bracketDepth--
			}
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == '/' && bracketDepth == 0 && isItemRefBoundary(value, i) {
			if end := strings.IndexByte(value[i+1:], '/'); end >= 0 {
				end += i + 1
				if name, ok := names[value[i+1:end]]; ok {
					out.WriteByte('/')
					out.WriteString(name)
					out.WriteByte('/')
					i = end + 1
					continue
				}
			}
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func isItemRefBoundary(s string, slash int) bool {
	j := slash - 1
	for j >= 0 && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
		j--
	}
	return j < 0 || s[j] == '(' || s[j] == ','
}

// rebindEventNameReferences rewrites host references only inside Zabbix {?...}
// expression macros, preserving literal slash-delimited text in event names.
func rebindEventNameReferences(value string, names map[string]string) string {
	if len(names) == 0 || !strings.Contains(value, "{?") {
		return value
	}
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); {
		idx := strings.Index(value[i:], "{?")
		if idx < 0 {
			out.WriteString(value[i:])
			break
		}
		start := i + idx
		out.WriteString(value[i:start])
		end := macroEnd(value, start)
		if end < 0 {
			out.WriteString(value[start:])
			break
		}
		out.WriteString("{?")
		out.WriteString(rebindReferences(value[start+2:end-1], names))
		out.WriteByte('}')
		i = end
	}
	return out.String()
}

func rebindDependency(value string, names map[string]string) string {
	if strings.HasPrefix(value, "\x00") {
		parts := strings.Split(value, "\x00")
		if len(parts) == 4 {
			parts[2] = rebindReferences(parts[2], names)
			parts[3] = rebindReferences(parts[3], names)
			return strings.Join(parts, "\x00")
		}
	}
	return rebindReferences(value, names)
}

func rebindPrototypeReferences(d *Discovery, names map[string]string) {
	if d == nil || len(names) == 0 {
		return
	}
	for i := range d.Triggers {
		tr := &d.Triggers[i]
		tr.Expression = rebindReferences(tr.Expression, names)
		tr.Recovery = rebindReferences(tr.Recovery, names)
		tr.EventName = rebindEventNameReferences(tr.EventName, names)
		for j, dep := range tr.Dependencies {
			tr.Dependencies[j] = rebindDependency(dep, names)
		}
	}
	for i := range d.Prototypes {
		rebindPrototypeReferences(d.Prototypes[i].Discovery, names)
	}
}

// RebindHostReferences applies one simultaneous rename map across the graph,
// including other hosts' triggers and dependencies. Calculated formulas are
// text queries in Zabbix and must be updated explicitly. Frozen event names
// and received data live outside the configuration graph and are never changed.
func RebindHostReferences(hosts []Host, names map[string]string) {
	if len(names) == 0 {
		return
	}
	var host func(*Host)
	var item func(*Item)
	trigger := func(t *Trigger) {
		t.Expression = rebindReferences(t.Expression, names)
		t.Recovery = rebindReferences(t.Recovery, names)
		for i := range t.Dependencies {
			t.Dependencies[i] = rebindDependency(t.Dependencies[i], names)
		}
	}
	item = func(it *Item) {
		if it.Discovery == nil {
			return
		}
		for i := range it.Discovery.Triggers {
			trigger(&it.Discovery.Triggers[i])
		}
		for i := range it.Discovery.Prototypes {
			item(&it.Discovery.Prototypes[i])
		}
		for i := range it.Discovery.Hosts {
			host(&it.Discovery.Hosts[i].Host)
		}
	}
	host = func(h *Host) {
		if name, ok := names[h.DiscoveryOwner]; ok {
			h.DiscoveryOwner = name
		}
		for i := range h.Items {
			item(&h.Items[i])
		}
		for i := range h.Triggers {
			trigger(&h.Triggers[i])
		}
		if h.DiscoveryDefinition != nil {
			host(h.DiscoveryDefinition)
		}
	}
	for i := range hosts {
		host(&hosts[i])
	}
}
