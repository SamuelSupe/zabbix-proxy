package assessment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
)

type Capability struct {
	Area     string `json:"area"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
	Evidence string `json:"evidence"`
}
type FieldSource struct {
	Field      string            `json:"field"`
	Winner     config.Location   `json:"winner"`
	Overridden []config.Location `json:"overridden,omitempty"`
}
type Object struct {
	Ref       string         `json:"ref"`
	Kind      string         `json:"kind"`
	Host      string         `json:"host,omitempty"`
	Name      string         `json:"name"`
	Enabled   bool           `json:"enabled"`
	Effective map[string]any `json:"effective,omitempty"`
	Fields    []FieldSource  `json:"field_sources,omitempty"`
}
type Report struct {
	View            string              `json:"view"`
	ActiveHash      string              `json:"active_hash,omitempty"`
	ActiveRevision  int64               `json:"active_revision,omitempty"`
	SchemaVersion   int                 `json:"schema_version"`
	Status          string              `json:"status"`
	FullyCompatible bool                `json:"fully_compatible"`
	CandidateHash   string              `json:"candidate_hash,omitempty"`
	Sources         []config.Source     `json:"sources"`
	Counts          map[string]int      `json:"counts"`
	Capabilities    []Capability        `json:"capabilities"`
	Preprocessing   []string            `json:"implemented_preprocessing"`
	Functions       []string            `json:"implemented_expression_functions"`
	Diagnostics     []config.Diagnostic `json:"diagnostics"`
	Objects         []Object            `json:"objects"`
	GraphValidation string              `json:"graph_validation"`
}
type Candidate struct {
	Local, Merged *config.Config
	Snapshot      *config.Snapshot
	Report        Report
	projection    *config.PreparedProjection
}

func Hash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func SafeKey(s string) string {
	if i := strings.IndexByte(s, '['); i >= 0 {
		return s[:i] + "[<redacted>]"
	}
	return s
}

// A compiler diagnostic may carry a parameterized key without a structured
// object. Keep its reason only after a complete parameter list and separator.
func redactDiagnosticText(s string) string {
	var out strings.Builder
	for {
		start := strings.IndexByte(s, '[')
		if start < 0 {
			out.WriteString(s)
			return out.String()
		}
		out.WriteString(s[:start])
		out.WriteString("[<redacted>]")
		quoted, depth := false, 1
		i := start + 1
		for ; i < len(s) && depth > 0; i++ {
			switch s[i] {
			case '\\':
				if quoted && i+1 < len(s) {
					i++
				}
			case '"':
				quoted = !quoted
			case '[':
				if !quoted {
					depth++
				}
			case ']':
				if !quoted {
					depth--
				}
			}
		}
		tail, _, _ := strings.Cut(s[i:], "[")
		if depth != 0 || !strings.HasPrefix(tail, ": ") || strings.Contains(tail, "]") {
			return out.String()
		}
		s = s[i:]
	}
}

func SafeValue(field string, v any) any {
	switch field {
	case "host", "previous_host", "filter", "operations", "status", "sync_correlations", "tls_connect", "tls_accept", "agent_interfaces", "agent_interface", "reload_mode", "listen", "admin", "state_dir", "max_pending", "max_frame", "workers", "mode", "value_type", "delay", "timeout", "history", "enabled", "discover", "severity", "recovery_mode":
		return v
	}
	if v == nil {
		return nil
	}
	return "<redacted>"
}
func origins(m *config.Metadata) []FieldSource {
	if m == nil {
		return nil
	}
	var out []FieldSource
	for field, refs := range m.Fields {
		if len(refs) == 0 {
			continue
		}
		out = append(out, FieldSource{Field: field, Winner: refs[len(refs)-1], Overridden: refs[:len(refs)-1]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}
func object(kind, host, key string, enabled bool, m *config.Metadata, fields map[string]any) Object {
	refs := origins(m)
	known := map[string]bool{}
	for _, f := range refs {
		known[f.Field] = true
	}
	for field := range fields {
		switch field {
		case "mode", "value_type", "delay", "timeout", "history", "enabled", "severity", "transport", "tls_connect", "tls_accept":
			if !known[field] {
				refs = append(refs, FieldSource{Field: field, Winner: config.Location{Source: config.Source{Kind: "default", Name: "built-in defaults"}, Path: kind + "." + field}})
			}
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Field < refs[j].Field })
	return Object{Ref: Hash([]string{kind, host, key})[:24], Kind: kind, Host: host, Name: SafeKey(key), Enabled: enabled, Fields: refs, Effective: fields}
}
func inventory(c *config.Config, compiled bool) []Object {
	out := []Object{object("service", "", "runtime", true, c.Meta, map[string]any{"imports": len(c.Imports), "api_configured": c.API != nil, "zabbix_forward_enabled": c.ZabbixForward != nil && c.ZabbixForward.Enabled})}
	for _, rule := range c.Correlations {
		out = append(out, object("correlation", "", rule.Name, rule.Active(), rule.Meta, map[string]any{"status": rule.Status, "conditions": len(rule.Filter.Conditions), "operations": rule.Operations}))
	}
	for _, src := range c.Hosts {
		h := src
		expandFields := !compiled
		if !compiled {
			expanded, err := c.ExpandHostRedacted(src)
			if err == nil {
				h = expanded
			} else {
				expandFields = false
			}
		}
		transport := h.Transport
		if transport == "" {
			transport = "unencrypted"
		}
		out = append(out, object("host", h.Name, h.Name, config.Active(h.Enabled), h.Meta, map[string]any{"transport": transport, "tls_connect": config.AgentConnect(h), "tls_accept": config.AgentAccept(h), "linked_templates": h.Templates}))
		for _, a := range h.AgentInterfaces {
			out = append(out, object("agent_interface", h.Name, a.ID, true, a.Meta, map[string]any{"address": a.Address, "ip": a.IP, "dns": a.DNS, "use_ip": a.UseIP, "main": a.Main}))
		}
		for _, s := range h.SNMPInterfaces {
			out = append(out, object("snmp_interface", h.Name, s.ID, true, s.Meta, map[string]any{"address": s.Address, "ip": s.IP, "dns": s.DNS, "use_ip": s.UseIP, "version": s.Version, "security_name": s.SecurityName, "security_level": s.SecurityLevel, "auth_protocol": s.AuthProtocol, "priv_protocol": s.PrivProtocol, "max_repetitions": s.MaxRepetitions, "combined_requests": config.Active(s.Combined), "community_configured": s.Community != "" || s.CommunityFile != "", "authentication_configured": s.AuthPassphrase != "" || s.AuthPassphraseFile != "", "privacy_configured": s.PrivPassphrase != "" || s.PrivPassphraseFile != ""}))
		}
		visitedDiscovery := map[*config.Discovery]bool{}
		var item func(config.Item, string, bool)
		item = func(it config.Item, key string, prototype bool) {
			kind := "item"
			// Rule prototypes retain macro expressions until a discovery row exists.
			if expandFields || compiled && prototype {
				for _, field := range []*string{&it.Delay, &it.History, &it.Timeout, &it.SNMPInterface, &it.ICMPInterface, &it.SNMPOID} {
					if strings.Contains(*field, "{") {
						if value, err := config.ExpandProfile(*field, h.Macros, h.Name, h.SemanticsVersion, h.MacroPriority); err == nil {
							*field = value
						}
					}
				}
			}
			if it.Delay == "" {
				it.Delay = "60s"
			}
			if it.Timeout == "" {
				it.Timeout = "3s"
			}
			if it.History == "" {
				it.History = "7d"
			}
			if prototype {
				kind = "item_prototype"
			}
			mode := it.Mode
			if mode == "" {
				mode = "active"
			}
			typ := it.ValueType
			if typ == "" {
				typ = "float"
			}
			fields := map[string]any{"mode": mode, "value_type": typ, "delay": it.Delay, "history": it.History, "timeout": it.Timeout, "enabled": config.Active(it.Enabled), "preprocessing_steps": len(it.Preprocessing)}
			if mode == "icmp" {
				fields["icmp_interface"] = it.ICMPInterface
			}
			if mode == "snmp" || mode == "snmptrap" {
				fields["snmp_interface"] = it.SNMPInterface
				fields["snmp_oid"] = SafeKey(it.SNMPOID)
			}
			out = append(out, object(kind, h.Name, key, config.Active(h.Enabled) && config.Active(it.Enabled), it.Meta, fields))
			if d := it.Discovery; d != nil && !visitedDiscovery[d] {
				visitedDiscovery[d] = true
				for _, p := range d.Prototypes {
					if p.Mode == "" {
						p.Mode = mode
					}
					if p.Delay == "" {
						p.Delay = it.Delay
					}
					if p.Timeout == "" {
						p.Timeout = it.Timeout
					}
					if p.History == "" {
						p.History = it.History
					}
					item(p, key+"/prototype/"+p.Key, true)
				}
				for _, tr := range d.Triggers {
					tkey := tr.ID
					if tkey == "" {
						tkey = tr.Name
					}
					obj := object("trigger_prototype", h.Name, key+"/"+tkey, config.Active(tr.Enabled), tr.Meta, map[string]any{"severity": tr.Severity})
					if tr.Name != "" {
						obj.Name = SafeKey(key) + "/" + SafeKey(tr.Name)
					}
					out = append(out, obj)
				}
			}
		}
		for _, it := range h.Items {
			key := it.Key
			if compiled && it.OriginalKey != "" {
				key = it.OriginalKey
			}
			item(it, key, false)
		}
		for _, tr := range h.Triggers {
			key := tr.ID
			if key == "" {
				key = tr.Name
			}
			out = append(out, object("trigger", h.Name, key, config.Active(h.Enabled) && config.Active(tr.Enabled), tr.Meta, map[string]any{"severity": tr.Severity, "dependencies": len(tr.Dependencies)}))
		}
	}
	for _, t := range c.Templates {
		out = append(out, object("template", "", t.Name, true, t.Meta, map[string]any{"source_id": t.SourceID, "linked_templates": t.Templates, "items": len(t.Items), "triggers": len(t.Triggers)}))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}
func capabilities() []Capability {
	return []Capability{
		{"passive_agent_availability", "partial", "zabbix[host,agent,available] tracks the main Agent interface; passive items bind separate interfaces: unknown, available and unavailable; persisted unreachable/retry timers, one recovery probe, response classification and configuration generations. Official Linux templates are importable; per-interface observations, generations and retry probes are isolated. Exhaustive timing qualification remains incomplete.", "Official three-version interface state comparison, six real Linux Agent/Agent 2 profiles and restart/configuration regressions; docs/passive-agent-availability-20261108.md."},
		{"agent_protocol", "partial", "6.0/7.0/7.4 Agent and Agent 2; active/passive; plain, certificate, TLS 1.2/1.3 PSK. Separate outgoing TLS and incoming accepted transports, API flags and fail-closed CRL validation are implemented. Linux log rotation qualified; real Windows eventlog remains unqualified.", "Real Linux Agents and negotiated TLS logs; docs/compatibility-extension-20261107.md."},
		{"configuration", "partial", "Local/import/API merge, field provenance, atomic publication and recursive host-prototype template links. Multi-valued tags and flexible/calendar intervals are preserved. Unknown execution fields block imports; full export fidelity is not certified.", "Configuration, import-audit and management regressions; docs/template-completion-20261107.md."},
		{"inventory", "partial", "All 70 inventory links, local/import/API fields, automatic/manual/disabled modes, display units/value maps and inventory macros in event tags. Updates commit atomically with processing and use configuration generations. Native cache timing and exhaustive configuration combinations remain unqualified.", "Official 6.0.49/7.0.32/7.4.16 inventory oracles; docs/configuration-inventory-20261108.md."},
		{"macros", "partial", "Context/PCRE2 macros, macro functions with version gates, nearest-template inheritance and file/environment/HashiCorp/CyberArk secret references. Discovered hosts copy only direct owner macros, with prototype macros taking precedence; copied values update on rediscovery. Same-distance conflicts use the smallest numeric source template ID when API/local IDs are available; exports without IDs require an explicit override; complete built-in, escaping and vault qualification remain open.", "Native semantic vectors plus macro, redaction and mock-vault regressions; docs/template-completion-20261107.md."},
		{"lld", "partial", "Item/trigger/host prototypes, groups, tags/trends overrides, stable identities and lost-resource disable/rediscovery/deletion. Host template/inventory/tag/status/discover overrides and 7.4 flat-export nested discovery prototypes are implemented; nested rows, inherited macros and deletion cascades commit through WAL. Template publication retains discovered graphs, unchanged IDs and problems while refreshing linked-template fields; applied row overrides and copied owner fields wait for rediscovery. Renames with stable prototype IDs retain item/history/problem identities, with separate persisted identities when old names are reused; unlink/relink clears template objects and creates new item generations. Create-status overrides affect new hosts, and rediscovery restores automatic lost disabling. Exhaustive rename/unlink/lifecycle combinations remain incomplete.", "Native 6.0.49/7.0.32/7.4.16 host graphs, macro precedence, template publication and rediscovery comparisons; docs/host-mutations-20261109.md. Stable-ID renames, collision isolation, unlink/relink, nested descendants and override transitions are qualified; exhaustive combinations remain unqualified."},
		{"preprocessing", "partial", "Official MATCHES_REGEX, NOT_MATCHES_REGEX and CHECK_REGEX_ERROR map to the corresponding regex operations listed below. Prometheus and XML conversion are supported; JavaScript provides HttpRequest, crypto, XML, logging and sleep. JSONPath includes boolean/container filtering and name-suffix chains. Change/throttling caches follow whole-chain errors/discards, configuration generations, restart and version-specific conversion resets. An isolated reusable Duktape worker caches bytecode and preserves globals; invocation function objects are recreated and four consecutive call failures reset the VM as in the fixed native releases. Timeouts kill and replace the worker. Exhaustive helper-object and cache/concurrency combinations remain unqualified.", "Expanded official 6.0.49/7.0.32/7.4.16 differential vectors; docs/template-completion-20261107.md."},
		{"calculated_items", "partial", "Compiled foreach filters/vectors, histograms, hourly persisted trends, calendar/timezone scheduling and exact uint equality/bit operations. forecast/timeleft fits and version-specific numeric limits are implemented. baselinewma/baselinedev use persisted seasonal trends with calendar/ISO-week alignment and missing-period semantics. trendstl decomposition and anomaly rates support native missing-hour fill, optional windows and deviation algorithms. Full typing/parameters and long-window qualification remain incomplete.", "Expanded three-version native calculation/trend vectors; DST, restart and dynamic-selection regressions."},
		{"triggers", "partial", "Unknown, dependencies, NONE/MULTIPLE, tag-based recovery, durable manual closure and time-driven expressions. Multi-value tags, formatted event-name expression macros, function values and log/time metadata are implemented with version/location gates. Global event correlation supports six native condition types, boolean filters and old/new closure with WAL problem state and recovery output. Complete event macro locations, batch-order equivalence and full lifecycle coverage remain incomplete.", "Three-version native tag-correlation/manual-closure comparison and restart regressions."},
		{"durability", "partial", "Local WAL with receipt/computation/delivery boundaries. Full 24-hour and host power-loss campaigns remain incomplete.", "SIGKILL, ENOSPC and retry regression harnesses."},
		{"dataway", "mock_verified", "Numeric metrics, all log values as logging with source/service, text/problem/recovery keyevents, and DataKit-compatible HOST objects on an independent object WAL; at-least-once delivery. Real DataWay waived by user.", "Mock decodes real Protobuf Points in all four categories."},
		{"snmp", "partial", "SNMP v1/v2c/v3 interfaces, scalar/combined/get/walk/dynamic-index/discovery collection, three SNMP preprocessing operations and Trap/Inform routing. Interface-specific unreachable/unavailable timers, bounded recovery probes, restart persistence and credential/endpoint generations use the shared WAL; full template semantics remain qualified separately.", "Real Net-SNMP authentication/privacy matrix; see docs/snmp.md for current qualification."},
		{"icmp", "partial", "Agentless reachability, packet loss and average round-trip time on the configured interface using the default icmpping, icmppingloss and icmppingsec keys.", "Official generic network and Cisco IOS templates; scripts/template-migration-qualification.py."},
		{"other_collectors", "out_of_scope", "Additional simple checks, Server-Proxy protocol, notifications and remote command actions are excluded.", "See the Agent, SNMP and ICMP capability entries."},
	}
}
func walkSecretHost(root config.Host, onMacros func(scope string, m map[string]string), onValue, onFile func(string)) {
	type scopedTemplate struct {
		scope    string
		template *config.Template
	}
	visited := map[scopedTemplate]bool{}
	visitedDiscovery := map[*config.Discovery]bool{}
	visitedHost := map[*config.Host]bool{}
	var walkItems func([]config.Item)
	var walkHost func(config.Host)
	walkItems = func(list []config.Item) {
		for _, it := range list {
			if d := it.Discovery; d != nil && !visitedDiscovery[d] {
				visitedDiscovery[d] = true
				walkItems(d.Prototypes)
				for i := range d.Hosts {
					p := &d.Hosts[i]
					walkHost(p.Host)
					onMacros(p.Host.Name, p.Macros)
					for j := range p.Templates {
						t := &p.Templates[j]
						key := scopedTemplate{p.Host.Name, t}
						if !visited[key] {
							visited[key] = true
							onMacros(p.Host.Name, t.Macros)
							walkItems(t.Items)
						}
					}
				}
			}
		}
	}
	walkHost = func(h config.Host) {
		onMacros(h.Name, h.Macros)
		onFile(h.PSKFile)
		for _, s := range h.SNMPInterfaces {
			onValue(s.Community)
			onValue(s.AuthPassphrase)
			onValue(s.PrivPassphrase)
			onFile(s.CommunityFile)
			onFile(s.AuthPassphraseFile)
			onFile(s.PrivPassphraseFile)
		}
		walkItems(h.Items)
		if h.DiscoveryDefinition != nil && !visitedHost[h.DiscoveryDefinition] {
			visitedHost[h.DiscoveryDefinition] = true
			walkHost(*h.DiscoveryDefinition)
		}
	}
	walkHost(root)
}

func collectConfigSecrets(c *config.Config, includeFiles bool) []string {
	if c == nil {
		return nil
	}
	secrets := append([]string(nil), c.ResolvedSecrets...)
	addValue := func(v string) {
		if v != "" {
			secrets = append(secrets, v)
		}
	}
	addMacros := func(_ string, m map[string]string) {
		for name, v := range m {
			if v != "" && config.SensitiveMacroName(name) {
				secrets = append(secrets, v)
			}
		}
	}
	seenFiles := map[string]bool{}
	addFile := func(path string) {
		if !includeFiles || path == "" || seenFiles[path] {
			return
		}
		seenFiles[path] = true
		if b, err := config.ReadRegularFile(path, 65536); err == nil {
			if value := strings.TrimSpace(string(b)); value != "" {
				secrets = append(secrets, value)
			}
		}
	}
	addMacros("", c.Macros)
	for _, h := range c.Hosts {
		walkSecretHost(h, addMacros, addValue, addFile)
	}
	for _, t := range c.Templates {
		walkSecretHost(config.Host{Macros: t.Macros, Items: t.Items}, addMacros, addValue, addFile)
	}
	addFile(c.Dataway.TokenFile)
	addFile(c.Dataway.Prometheus.TokenFile)
	addFile(c.Console.TokenFile)
	if c.API != nil {
		addFile(c.API.TokenFile)
	}
	if c.ZabbixForward != nil {
		addFile(c.ZabbixForward.PSKFile)
	}
	if c.Vault != nil {
		addFile(c.Vault.TokenFile)
	}
	return secrets
}

func redactReport(r *Report, c *config.Config) {
	if c == nil {
		return
	}
	secrets := collectConfigSecrets(c, true)
	scrub := secretReplacer(secrets)
	if len(secrets) > 0 {
		scrubObjects(r, scrub)
		r.Sources = slices.Clone(r.Sources)
		for i := range r.Sources {
			r.Sources[i].Name = scrub(r.Sources[i].Name)
		}
	}
	if len(r.Diagnostics) == 0 {
		return
	}
	// Use the full structured key, including quoted or nested brackets. Guessed
	// closing brackets in free-form errors can expose part of a parameter.
	keys := make(map[string]string)
	for _, d := range r.Diagnostics {
		if strings.Contains(d.Object, "[") {
			keys[d.Message] = d.Object
		}
	}
	for i := range r.Diagnostics {
		d := &r.Diagnostics[i]
		parts := []string{d.Message}
		key := keys[d.Message]
		if key != "" {
			parts = strings.Split(d.Message, key)
		}
		for j, part := range parts {
			parts[j] = redactDiagnosticText(part)
		}
		message := strings.Join(parts, SafeKey(key))
		d.Message = scrub(message)
		d.Object = scrub(SafeKey(d.Object))
		d.Host = scrub(d.Host)
		if d.Location != nil {
			loc := *d.Location
			loc.Path = scrub(loc.Path)
			loc.Source.Name = scrub(loc.Source.Name)
			d.Location = &loc
		}
	}
}
func Prepare(ctx context.Context, path string, current ...*config.Snapshot) *Candidate {
	c, err := config.ReadReview(path)
	r := Report{SchemaVersion: 1, View: "candidate", Status: "blocked", Counts: map[string]int{}, Capabilities: capabilities(), Preprocessing: engine.PreprocessingTypes(), Functions: engine.ExpressionFunctions(), Diagnostics: []config.Diagnostic{}, Objects: []Object{}, GraphValidation: "not_run"}
	out := &Candidate{Local: c, Report: r}
	if err != nil {
		out.Report.Diagnostics = append(out.Report.Diagnostics, loadDiagnostic(path, err))
		return out
	}
	return PrepareConfig(ctx, c, current...)
}
func PrepareConfig(ctx context.Context, c *config.Config, current ...*config.Snapshot) *Candidate {
	c, finishLocal := c.BeginPreparation(ctx)
	defer finishLocal()
	r := Report{SchemaVersion: 1, View: "candidate", Status: "blocked", Counts: map[string]int{}, Capabilities: capabilities(), Preprocessing: engine.PreprocessingTypes(), Functions: engine.ExpressionFunctions(), Diagnostics: []config.Diagnostic{}, Objects: []Object{}, GraphValidation: "not_run"}
	out := &Candidate{Local: c, Report: r}
	out.Report.Sources = c.Sources
	out.Report.Diagnostics = append(out.Report.Diagnostics, c.Diagnostics...)
	merged, err := config.Fetch(ctx, c, current...)
	if err != nil {
		out.Report.Diagnostics = append(out.Report.Diagnostics, config.Diagnostic{Severity: "error", Code: "api_sync", Message: err.Error(), Action: "Restore API access; no partial API result will be applied."})
		merged = c
	}
	if merged != c {
		var finish func()
		merged, finish = merged.BeginPreparation(ctx)
		defer finish()
	}
	out.Merged = merged
	out.Report.Sources = merged.Sources
	out.Report.Objects = inventory(merged, false)
	for _, o := range out.Report.Objects {
		out.Report.Counts[o.Kind]++
	}
	projection, releaseProjection := merged.CaptureProjection()
	diagnostics, snapshot := engine.CheckConfiguration(merged, current...)
	releaseProjection(snapshot)
	if len(current) == 0 || current[0] == nil {
		projection.Snapshot = snapshot
	}
	out.projection = projection
	out.Report.Diagnostics = append(out.Report.Diagnostics, diagnostics...)
	for _, d := range out.Report.Diagnostics {
		if d.Code == "discovery_collision" || d.Code == "projected_graph_invalid" {
			out.Report.GraphValidation = "failed"
		}
	}

	if ctx.Err() != nil {
		out.Report.Diagnostics = append(out.Report.Diagnostics, config.Diagnostic{Severity: "error", Code: "candidate_invalid", Message: ctx.Err().Error()})
	}
	if len(out.Report.Diagnostics) == 0 {
		out.Snapshot = snapshot
		err = merged.Unchanged()
		if err == nil {
			out.Report.Status = "ready"
			out.Report.GraphValidation = "passed"
			out.Report.CandidateHash = Hash(struct {
				Hash   string
				Config *config.Config
				Policy any
			}{out.Snapshot.Hash, merged, effectiveSourcePolicy(out.Snapshot.Origins)})
		} else {
			out.Report.Diagnostics = append(out.Report.Diagnostics, config.Diagnostic{Severity: "error", Code: "candidate_invalid", Message: err.Error(), Action: "Regenerate the candidate."})
		}
	}
	// Collapse repeated first-error diagnostics while retaining independent failures.
	seen := map[string]bool{}
	dedup := out.Report.Diagnostics[:0]
	for _, d := range out.Report.Diagnostics {
		k := d.Host + "\x00" + d.Object + "\x00" + d.Message
		if !seen[k] {
			dedup = append(dedup, d)
			seen[k] = true
		}
	}
	out.Report.Diagnostics = dedup
	redactReport(&out.Report, merged)
	return out
}
func (c *Candidate) Error() error {
	if c.Report.Status != "ready" {
		return fmt.Errorf("candidate blocked by %d diagnostic(s)", len(c.Report.Diagnostics))
	}
	return nil
}

// ActiveReport uses only durable snapshot metadata. It remains available while
// local files are invalid or the upstream API is unreachable.
func ActiveReport(s *config.Snapshot) Report {
	if s == nil {
		return Report{SchemaVersion: 1, Status: "active", View: "active", Counts: map[string]int{}, Capabilities: capabilities(), Preprocessing: engine.PreprocessingTypes(), Functions: engine.ExpressionFunctions(), Diagnostics: []config.Diagnostic{}, Objects: []Object{}, GraphValidation: "passed"}
	}
	r := Report{SchemaVersion: 1, Status: "active", View: "active", ActiveRevision: s.Revision, ActiveHash: s.Hash, Sources: s.Sources, Counts: map[string]int{}, Capabilities: capabilities(), Preprocessing: engine.PreprocessingTypes(), Functions: engine.ExpressionFunctions(), Diagnostics: []config.Diagnostic{}, GraphValidation: "passed", Objects: inventory(&config.Config{Hosts: s.Hosts, Correlations: s.Correlations}, true)}
	indexed := map[string]config.ObjectOrigin{}
	masks := make(map[string][]string)
	for _, origin := range s.Origins {
		ref := Hash([]string{origin.Kind, origin.Host, origin.Key})[:24]
		indexed[ref] = origin
		protoRef := ""
		if origin.Kind == "item" && strings.Contains(origin.Key, "/prototype/") {
			protoRef = Hash([]string{"item_prototype", origin.Host, origin.Key})[:24]
			indexed[protoRef] = origin
		}
		if len(origin.RedactedFields) > 0 {
			masks[ref] = origin.RedactedFields
			if protoRef != "" {
				masks[protoRef] = origin.RedactedFields
			}
		}
		if origin.Kind == "template" {
			r.Objects = append(r.Objects, object("template", "", origin.Key, true, &config.Metadata{Fields: origin.Fields}, nil))
		}
	}
	sort.Slice(r.Objects, func(i, j int) bool { return r.Objects[i].Ref < r.Objects[j].Ref })
	for i := range r.Objects {
		o := &r.Objects[i]
		if o.Kind == "service" {
			imports, api := 0, false
			for _, source := range s.Sources {
				if source.Kind == "import" {
					imports++
				}
				if source.Kind == "api" {
					api = true
				}
			}
			o.Effective = map[string]any{"import_sources": imports, "api_configured": api, "zabbix_forward_enabled": s.ZabbixForward != nil && s.ZabbixForward.Enabled}
		}
		r.Counts[o.Kind]++
		for _, field := range masks[o.Ref] {
			if field == "name" && o.Kind == "trigger_prototype" {
				if origin, ok := indexed[o.Ref]; ok {
					if idx := strings.LastIndex(origin.Key, "/"); idx >= 0 {
						o.Name = SafeKey(origin.Key[:idx]) + "/<redacted>"
					} else {
						o.Name = "<redacted>"
					}
				} else {
					o.Name = "<redacted>"
				}
				continue
			}
			if _, exists := o.Effective[field]; exists {
				o.Effective[field] = "<redacted>"
			}
		}
		if origin, ok := indexed[o.Ref]; ok {
			o.Fields = origins(&config.Metadata{Fields: origin.Fields})
		}
	}
	attachDiscoveryOrigins(&r, s)
	redactActiveObjects(&r, s)
	return r
}

// Instance values come from discovery execution, not built-in defaults. Keep
// this attribution at rule level rather than inventing a per-prototype match.
func attachDiscoveryOrigins(r *Report, s *config.Snapshot) {
	type origin struct {
		parent    int64
		rule, ref string
	}
	derived := map[string]origin{}
	for _, h := range s.Hosts {
		rules := map[int64]string{}
		for _, it := range h.Items {
			if it.Discovery != nil {
				key := it.OriginalKey
				if key == "" {
					key = it.Key
				}
				rules[it.ID] = key
			}
		}
		add := func(kind, key string, parent int64) {
			if parent == 0 {
				return
			}
			rule := rules[parent]
			if rule == "" {
				rule = fmt.Sprintf("itemid:%d", parent)
			}
			derived[Hash([]string{kind, h.Name, key})[:24]] = origin{parent, SafeKey(rule), Hash([]string{"item", h.Name, rule})[:24]}
		}
		for _, it := range h.Items {
			key := it.OriginalKey
			if key == "" {
				key = it.Key
			}
			add("item", key, it.DiscoveryParent)
		}
		for _, tr := range h.Triggers {
			add("trigger", tr.ID, tr.DiscoveryParent)
		}
	}
	for i := range r.Objects {
		o := &r.Objects[i]
		if d, ok := derived[o.Ref]; ok {
			if o.Effective == nil {
				o.Effective = map[string]any{}
			}
			o.Effective["discovery_parent"] = d.parent
			o.Effective["discovery_rule_ref"] = d.ref
			for j := range o.Fields {
				o.Fields[j].Winner = config.Location{Source: config.Source{Kind: "discovery", Name: "LLD " + d.rule}, Path: fmt.Sprintf("rule itemid:%d / %s", d.parent, o.Fields[j].Field)}
				o.Fields[j].Overridden = nil
			}
		}
	}
}

// Bind overlay declarations as well as effective values. An explicit empty/zero
// override can have the same current value as inheritance but a different effect
// on the next API refresh. File names and line offsets stay out of this signature
// so a reviewed staging file can still be renamed into the service path.
func effectiveSourcePolicy(origins []config.ObjectOrigin) any {
	type source struct{ Kind, Version, Path string }
	type object struct {
		Kind, Host, Key string
		Fields          map[string][]source
	}
	var policy []object
	for _, origin := range origins {
		if origin.SecretMacroScopes != nil && origin.Fields == nil {
			continue
		}
		o := object{Kind: origin.Kind, Host: origin.Host, Key: origin.Key, Fields: map[string][]source{}}
		for field, locations := range origin.Fields {
			for _, loc := range locations {
				o.Fields[field] = append(o.Fields[field], source{loc.Source.Kind, loc.Source.Version, loc.Path})
			}
		}
		policy = append(policy, o)
	}
	return policy
}
