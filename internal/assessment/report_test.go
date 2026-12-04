package assessment

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"zabbix-proxy/internal/config"
)

func TestConfigurationReviewsMatchRunnableExamples(t *testing.T) {
	for _, name := range []string{"compatibility-expansion", "event-correlation"} {
		t.Run(name, func(t *testing.T) {
			candidate := Prepare(context.Background(), filepath.Join("..", "..", "examples", name+".yaml"))
			if candidate.Report.Status != "ready" || candidate.Report.GraphValidation != "passed" {
				t.Fatal(candidate.Report)
			}
			active := ActiveReport(candidate.Snapshot)
			if active.Counts["correlation"] != len(candidate.Snapshot.Correlations) {
				t.Fatal("durable review lost global correlation rules", active.Counts)
			}
			for _, object := range active.Objects {
				if object.Kind == "correlation" && len(object.Fields) == 0 {
					t.Fatal("durable correlation source missing", object)
				}
				if object.Kind == "host" {
					accept, _ := object.Effective["tls_accept"].([]string)
					if object.Effective["tls_connect"] != "unencrypted" || len(accept) != 1 || accept[0] != "unencrypted" {
						t.Fatal("report omitted effective Agent directions", object)
					}
				}
			}
		})
	}
}

func TestMigrationReportEnumeratesFailuresWithoutLeakingMacroValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	bad := `zabbix_export:
  version: '7.0'
  templates:
    - template: Unsupported
      items:
        - {key: 'http.secret["password]inside",[nested,private]]', type: HTTP_AGENT}
        - key: active.bad
          type: ZABBIX_ACTIVE
          preprocessing:
            - {type: FUTURE_POLICY_ONE}
            - {type: FUTURE_POLICY_TWO}
      triggers:
        - {name: Multiple, expression: 'last(/Unsupported/active.bad)>0', type: MULTIPLE}
`
	os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte(bad), 0600)
	body := `dataway: {url: 'http://127.0.0.1:9'}
imports: [bad.yaml]
macros: {'{$PASSWORD}': 'never-print-this-secret'}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    items: [{key: '{$PASSWORD}', mode: unsupported}]
`
	os.WriteFile(path, []byte(body), 0600)
	candidate := Prepare(context.Background(), path)
	if candidate.Report.Status != "blocked" || candidate.Report.FullyCompatible || len(candidate.Report.Diagnostics) < 5 {
		t.Fatal(candidate.Report)
	}
	encoded, _ := json.Marshal(candidate.Report)
	if strings.Contains(string(encoded), "never-print-this-secret") || strings.Contains(string(encoded), "password]inside") || strings.Contains(string(encoded), "nested,private") {
		t.Fatal("diagnostic leaked credentials", string(encoded))
	}
	if !strings.Contains(string(encoded), "unsupported item type HTTP_AGENT") {
		t.Fatal("missing specific import failure", candidate.Report.Diagnostics)
	}
	for _, d := range candidate.Report.Diagnostics {
		if strings.Contains(d.Message, "http.secret") && !strings.Contains(d.Message, "http.secret[<redacted>]: unsupported item type HTTP_AGENT") {
			t.Fatal("item parameters must be redacted without losing the reason", d)
		}
	}
	codes := map[string]bool{}
	for _, d := range candidate.Report.Diagnostics {
		codes[d.Code] = true
		if d.Code == "unsupported_export" && d.Location == nil {
			t.Fatal("missing object source", d)
		}
	}
	if !codes["unsupported_export"] || !codes["configuration_invalid"] {
		t.Fatal(codes)
	}
	if len(candidate.Report.Capabilities) < 9 || len(candidate.Report.Preprocessing) == 0 || candidate.Report.GraphValidation != "not_run" {
		t.Fatal("missing coverage limitations")
	}
}
func TestUnstructuredDiagnosticOnlyRestoresReasonsAfterCompleteKeys(t *testing.T) {
	for input, want := range map[string]string{
		`key a[first]: private]: invalid key`:                                        "key a[<redacted>]",
		`host h key db.read["token]suffix",[a,b]]: unsupported preprocessing FUTURE`: "host h key db.read[<redacted>]: unsupported preprocessing FUTURE",
		`key a[secret]: key b["second"]: invalid timeout`:                            "key a[<redacted>]: key b[<redacted>]: invalid timeout",
		`key a["unfinished]: do not reveal`:                                          "key a[<redacted>]",
	} {
		if got := redactDiagnosticText(input); got != want {
			t.Errorf("%q: %q", input, got)
		}
	}
}

func TestStagingRenamePreservesPlanAndPreviewDoesNotOpenWAL(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "candidate.yaml"), filepath.Join(dir, "proxy.yaml")
	body := `state_dir: state
dataway: {url: 'http://127.0.0.1:9'}
hosts: [{host: h, allowed_ips: [127.0.0.1], items: [{key: k}]}]
`
	os.WriteFile(a, []byte(body), 0600)
	first := Prepare(context.Background(), a)
	if err := first.Error(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(a, b); err != nil {
		t.Fatal(err)
	}
	second := Prepare(context.Background(), b)
	if err := second.Error(); err != nil {
		t.Fatal(err)
	}
	if first.Report.CandidateHash != second.Report.CandidateHash {
		t.Fatal("renaming staging file changed semantic candidate hash")
	}
	plan := BuildPreview(second, nil, nil, "initial")
	if len(plan.Changes) != 3 || plan.PlanHash == "" {
		t.Fatal(plan)
	}
	if _, err := os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
		t.Fatal("preview created WAL state", err)
	}
}

func TestMalformedSourceDoesNotEchoCredentialValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	os.WriteFile(path, []byte("max_pending: literal-password-never-log-this\n"), 0600)
	candidate := Prepare(context.Background(), path)
	b, _ := json.Marshal(candidate.Report)
	if candidate.Error() == nil || strings.Contains(string(b), "literal-password-never-log-this") || candidate.Report.Diagnostics[0].Location.Line != 1 {
		t.Fatal(string(b))
	}
}

func TestAPIErrorMessagesRedactAuthenticationToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": -1, "message": "rejected literal-private-api-token"}})
	}))
	defer server.Close()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "token"), []byte("literal-private-api-token"), 0600)
	cfg := map[string]any{"dataway": map[string]string{"url": "http://127.0.0.1:9"}, "zabbix_api": map[string]any{"url": server.URL, "token_file": "token", "hosts": []string{"h"}}}
	b, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "proxy.json")
	os.WriteFile(path, b, 0600)
	candidate := Prepare(context.Background(), path)
	b, _ = json.Marshal(candidate.Report)
	if candidate.Error() == nil || strings.Contains(string(b), "literal-private-api-token") {
		t.Fatal(string(b))
	}
}

func TestTriggerCycleDiagnosticLocatesTheDependencyDefinition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	body := `dataway: {url: 'http://127.0.0.1:9'}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    items: [{key: k}]
    triggers:
      - {id: a, name: A, expression: 'last(//k)>1', dependencies: [b]}
      - {id: b, name: B, expression: 'last(//k)>2', dependencies: [a]}
`
	os.WriteFile(path, []byte(body), 0600)
	candidate := Prepare(context.Background(), path)
	if candidate.Error() == nil {
		t.Fatal("dependency cycle allowed")
	}
	located := false
	for _, d := range candidate.Report.Diagnostics {
		if d.Host == "h" && (d.Object == "a" || d.Object == "b") && d.Location != nil && d.Location.Line > 0 && strings.HasSuffix(d.Location.Path, ".dependencies") {
			located = true
		}
	}
	if !located {
		t.Fatal(candidate.Report.Diagnostics)
	}
}

func TestReviewUsesRuntimeMacroAndDisabledTriggerRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	body := `dataway: {url: 'http://127.0.0.1:9'}
macros: {'{$LITERAL}': '"{$UNDEFINED}"'}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    items: [{key: k}]
    triggers:
      - {id: literal, expression: 'last(//k)={$LITERAL}'}
      - {id: disabled, enabled: false, expression: '{$UNDEFINED}'}
`
	os.WriteFile(path, []byte(body), 0600)
	candidate := Prepare(context.Background(), path)
	if err := candidate.Error(); err != nil {
		t.Fatal(candidate.Report.Diagnostics)
	}
}

func TestReviewAcceptsPassiveBindingsWithoutLegacyHostAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	os.WriteFile(path, []byte(`host_objects: {enabled: false}
dataway: {url: 'http://127.0.0.1:9'}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    agent_interfaces:
      - {id: main, main: true, address: '127.0.0.1:10050'}
      - {id: secondary, main: false, address: '127.0.0.1:10051'}
    items:
      - key: discovery
        mode: passive
        value_type: text
        agent_interface: secondary
        discovery:
          item_prototypes:
            - {key: 'test[{#N}]', mode: passive, agent_interface: secondary}
`), 0600)
	candidate := Prepare(context.Background(), path)
	if err := candidate.Error(); err != nil || candidate.Report.GraphValidation != "passed" {
		t.Fatal(err, candidate.Report.Diagnostics)
	}
}

func TestCandidateHashBindsExplicitOverridePolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	body := `dataway: {url: 'http://127.0.0.1:9'}
templates:
  - name: T
    items: [{key: k}]
    triggers: [{id: tr, name: High, expression: 'last(/T/k)>5', severity: 0}]
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    templates: [T]
    triggers: [{id: tr}]
`
	os.WriteFile(path, []byte(body), 0600)
	inherited := Prepare(context.Background(), path)
	if err := inherited.Error(); err != nil {
		t.Fatal(inherited.Report.Diagnostics)
	}
	explicit := strings.Replace(body, "triggers: [{id: tr}]", "triggers: [{id: tr, severity: 0}]", 1)
	os.WriteFile(path, []byte(explicit), 0600)
	overridden := Prepare(context.Background(), path)
	if err := overridden.Error(); err != nil {
		t.Fatal(overridden.Report.Diagnostics)
	}
	if inherited.Snapshot.Hash != overridden.Snapshot.Hash {
		t.Fatal("fixture changed the effective configuration")
	}
	if inherited.Report.CandidateHash == overridden.Report.CandidateHash {
		t.Fatal("different source overlay policy shared a reviewed candidate hash")
	}
	os.WriteFile(path, []byte("# moving source lines is not a semantic policy change\n"+explicit), 0600)
	commented := Prepare(context.Background(), path)
	if err := commented.Error(); err != nil {
		t.Fatal(commented.Report.Diagnostics)
	}
	if commented.Report.CandidateHash != overridden.Report.CandidateHash {
		t.Fatal("line numbers invalidated a semantically identical plan")
	}
}

func TestSecretReferenceWorksThroughMigrationReview(t *testing.T) {
	t.Setenv("ZBX_REVIEW_SECRET", "resolved-review")
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	body := `dataway: {url: 'http://127.0.0.1:9'}
secret_macros: {'{$PASSWORD}': {env: ZBX_REVIEW_SECRET}}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    items: [{key: 'counter[{$PASSWORD}]', value_type: uint}]
`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	candidate := Prepare(context.Background(), path)
	if candidate.Error() != nil || candidate.Report.Status != "ready" {
		t.Fatal(candidate.Report.Diagnostics)
	}
	encoded, _ := json.Marshal(candidate.Report)
	if strings.Contains(string(encoded), "resolved-review") {
		t.Fatal("resolved secret leaked into compatibility report")
	}
}

func TestPreparationSharesVaultAndRedactsEffectiveValues(t *testing.T) {
	var calls atomic.Int32
	var offline atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if offline.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"data":{"data":{"key":"81234s"}}}`)
	}))
	defer server.Close()
	c := &config.Config{Vault: &config.Vault{URL: server.URL}, SecretMacros: map[string]config.SecretReference{"{$X}": {Vault: "app:key"}}}
	for i := range 100 {
		c.Hosts = append(c.Hosts, config.Host{Name: fmt.Sprint("h", i), Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k", Delay: "{$X}"}}})
	}
	ready := PrepareConfig(context.Background(), c)
	if ready.Error() != nil || calls.Load() != 1 || ready.Snapshot.Hosts[0].Items[0].Delay != "81234s" {
		t.Fatal(ready.Report.Diagnostics, calls.Load())
	}
	assertSafe := func(r Report) {
		t.Helper()
		body, err := json.Marshal(r)
		if err != nil || strings.Contains(string(body), "81234s") {
			t.Fatal("report contains secret", err)
		}
		for _, o := range r.Objects {
			if o.Kind == "item" && o.Effective["delay"] != "<redacted>" {
				t.Fatal(o)
			}
		}
	}
	assertSafe(ready.Report)
	data, err := json.Marshal(ready.Snapshot)
	var restored config.Snapshot
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	assertSafe(ActiveReport(&restored))
	restored.SecretMacroNames = nil
	assertSafe(ActiveReport(&restored))
	if restored.Hosts[0].Items[0].Delay != "81234s" {
		t.Fatal("report changed snapshot")
	}

	offline.Store(true)
	// Distinct references still share a single transport failure in this pass.
	for i := range c.Hosts {
		c.SecretMacros[c.Hosts[i].Name+"/{$X}"] = config.SecretReference{Vault: fmt.Sprintf("app/%d:key", i)}
	}
	blocked := PrepareConfig(context.Background(), c)
	if blocked.Error() == nil || calls.Load() != 2 || blocked.Snapshot != nil {
		t.Fatal(blocked.Report.Status, calls.Load())
	}
	offline.Store(false)
	c.Hosts = c.Hosts[:1]
	if retry := PrepareConfig(context.Background(), c); retry.Error() != nil || calls.Load() != 3 {
		t.Fatal(retry.Report.Diagnostics, calls.Load())
	}
}

func TestConcurrentPreparationsLeaveSourceAndActiveValuesIntact(t *testing.T) {
	t.Setenv("ZBX_WAVE2_TIME", "71s")
	c := config.Config{HostObjects: &config.HostObjects{}, SecretMacros: map[string]config.SecretReference{"{$DELAY}": {Env: "ZBX_WAVE2_TIME"}}, Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k", Delay: "{$DELAY}"}}}}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			candidate := PrepareConfig(context.Background(), &c)
			if err := candidate.Error(); err != nil {
				t.Error(candidate.Report.Diagnostics)
				return
			}
			r := ActiveReport(candidate.Snapshot)
			if r.Counts["host"] != 1 {
				t.Error(r.Counts)
			}
		}()
	}
	wg.Wait()
	if len(c.ResolvedSecrets) != 0 || c.HostObjects.Interval != "" || c.Hosts[0].Items[0].Delay != "{$DELAY}" {
		t.Fatal("review mutated shared input")
	}
	s := config.Snapshot{Hosts: []config.Host{{Name: "h", Macros: map[string]string{"{$LITERAL}": "twice"}, Items: []config.Item{{Key: "k", OriginalKey: "original", SNMPOID: "{$LITERAL}", Mode: "snmp"}}}}}
	for _, o := range ActiveReport(&s).Objects {
		if o.Kind == "item" && (o.Name != "original" || o.Effective["snmp_oid"] != "{$LITERAL}") {
			t.Fatal("compiled field expanded twice", o)
		}
	}
}

func TestActiveReportMasksTransformedSecretAndInheritedPrototypeDelay(t *testing.T) {
	t.Setenv("ZBX_REVIEW_CREDENTIAL", "private-fragment-73s")
	// The durable delay no longer contains the original value or macro name.
	c := config.Config{SecretMacros: map[string]config.SecretReference{"{$X}": {Env: "ZBX_REVIEW_CREDENTIAL"}}, Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "rule", Delay: `{{$X}.regsub("([0-9]+s)$","\\1")}`, Discovery: &config.Discovery{Prototypes: []config.Item{{Key: "row"}}}}}}}}
	s, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if s.Hosts[0].Items[0].Delay != "73s" {
		t.Fatal("runtime delay changed")
	}
	// Discovered rows and hosts persist after a prototype changes. Only the
	// effective interval may survive the next configuration publication.
	s.Hosts[0].Items[0].ID = 42
	s.Hosts[0].Items = append(s.Hosts[0].Items,
		config.Item{Key: "previous-row", Delay: "73s", DiscoveryParent: 42, Discovery: &config.Discovery{Prototypes: []config.Item{{Key: "nested"}}}},
		config.Item{Key: "ordinary", Delay: "15s"})
	s.Hosts = append(s.Hosts, config.Host{Name: "child", DiscoveryParent: 42, Macros: s.Hosts[0].Macros, Items: []config.Item{{Key: "child-row", Delay: "73s"}}})
	r := ActiveReport(s)
	seen := map[string]bool{}
	for _, o := range r.Objects {
		if o.Kind != "item" && o.Kind != "item_prototype" {
			continue
		}
		seen[o.Name] = true
		want := "<redacted>"
		if o.Name == "ordinary" {
			want = "15s"
		}
		if o.Effective["delay"] != want {
			t.Fatal(o)
		}
	}
	if len(seen) != 6 {
		t.Fatalf("missing reported items: %v", seen)
	}
}

func TestPreviewScrubsRotatedSecretsAndTransformedFields(t *testing.T) {
	t.Setenv("ZBX_PREVIEW_ADDRESS", "secret-old")
	t.Setenv("ZBX_PREVIEW_DELAY", "old-credential-11s")
	c := &config.Config{
		SecretMacros: map[string]config.SecretReference{
			"{$ENDPOINT}": {Env: "ZBX_PREVIEW_ADDRESS"},
			"{$SCHEDULE}": {Env: "ZBX_PREVIEW_DELAY"},
		},
		Hosts: []config.Host{{Name: "proxy-host", Allowed: []string{"127.0.0.1"},
			AgentInterfaces: []config.AgentInterface{{ID: "agent", Address: "{$ENDPOINT}:10050"}},
			Items:           []config.Item{{Key: "k", Delay: `{{$SCHEDULE}.regsub("([0-9]+s)$","\\1")}`}}}},
	}
	before := PrepareConfig(context.Background(), c)
	if err := before.Error(); err != nil {
		t.Fatal(before.Report.Diagnostics)
	}
	before.Snapshot.Revision = 5
	t.Setenv("ZBX_PREVIEW_ADDRESS", "secret-new")
	t.Setenv("ZBX_PREVIEW_DELAY", "new-credential-13s")
	after := PrepareConfig(context.Background(), c, before.Snapshot)
	if err := after.Error(); err != nil {
		t.Fatal(after.Report.Diagnostics)
	}
	if after.projection == nil || after.projection.Snapshot == nil {
		t.Fatal("preparation did not capture the validated projection")
	}
	sameRevision := *before.Snapshot
	projected, _, err := after.project(&sameRevision)
	if err != nil || projected != after.projection.Snapshot {
		t.Fatal("preview did not reuse the validated projection", err)
	}
	sameRevision.Revision++
	projected, _, err = after.project(&sameRevision)
	if err != nil || projected == after.projection.Snapshot {
		t.Fatal("preview reused projection for another revision", err)
	}

	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			p := BuildPreview(after, before.Snapshot, c, "test")
			body, err := json.Marshal(p)
			if err != nil || !p.CanHotReload {
				t.Error("preview is unavailable", err, p.Report.Diagnostics)
				return
			}
			for _, forbidden := range []string{"secret-old", "secret-new", "old-credential", "new-credential", `"11s"`, `"13s"`} {
				if strings.Contains(string(body), forbidden) {
					t.Errorf("preview contains sensitive value %q", forbidden)
				}
			}
			masked := map[string]bool{}
			for _, change := range p.Changes {
				for _, field := range change.Fields {
					if field.Before == "<redacted>" && field.After == "<redacted>" {
						masked[field.Field] = true
					}
				}
			}
			if !masked["agent_interfaces"] || !masked["delay"] {
				t.Error("missing masked endpoint or delay change", p.Changes)
			}
		})
	}
	wg.Wait()
	if before.Snapshot.Hosts[0].AgentInterfaces[0].Address != "secret-old:10050" ||
		after.Snapshot.Hosts[0].AgentInterfaces[0].Address != "secret-new:10050" {
		t.Fatal("preview changed a runtime endpoint")
	}
}

func TestPreviewScrubsKnownSecretsWithoutFieldProvenance(t *testing.T) {
	before := &config.Snapshot{Hosts: []config.Host{{Name: "h",
		AgentInterfaces: []config.AgentInterface{{Address: "secret-old:10050"}},
		Macros:          map[string]string{"{$INLINE_SECRET}": "secret-old"}}}}
	after := &config.Snapshot{Hosts: []config.Host{{Name: "h",
		AgentInterfaces: []config.AgentInterface{{Address: "secret-new:10050"}},
		Macros:          map[string]string{"{$INLINE_SECRET}": "secret-new"}}}}
	p := BuildPreview(&Candidate{Snapshot: after, Report: Report{Status: "ready"}}, before, nil, "test")
	if !p.CanHotReload || len(p.Changes) == 0 {
		t.Fatal(p)
	}
	body, err := json.Marshal(p)
	if err != nil || strings.Contains(string(body), "secret-old") || strings.Contains(string(body), "secret-new") {
		t.Fatal("unmasked values without origin metadata", err)
	}
}

func TestActiveReportScopesAnExplicitSecretMacroToItsHost(t *testing.T) {
	t.Setenv("ZBX_SCOPE_VALUE", "private-value")
	c := &config.Config{
		SecretMacros: map[string]config.SecretReference{"hostB/{$ENV}": {Env: "ZBX_SCOPE_VALUE"}},
		Hosts: []config.Host{
			{Name: "hostA", Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$ENV}": "1"}, Items: []config.Item{{Key: "k", Delay: "{$ENV}"}}},
			{Name: "hostB", Allowed: []string{"127.0.0.1"}, Address: "{$ENV}:10050"},
		},
	}
	s, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var restored config.Snapshot
	if err := json.Unmarshal(body, &restored); err != nil {
		t.Fatal(err)
	}
	// The store can publish updated origins without replacing the old
	// definition or its legacy secret flags on an unchanged hash.
	restored.Sensitive, restored.SecretMacroNames = false, nil
	r := ActiveReport(&restored)
	seen := false
	for _, o := range r.Objects {
		if o.Kind == "item" && o.Host == "hostA" && o.Name == "k" {
			seen = true
			if o.Effective["delay"] != "1" {
				t.Fatal("unrelated plain macro was masked", o)
			}
		}
	}
	if !seen {
		t.Fatal("host A item missing")
	}
	body, err = json.Marshal(r)
	if err != nil || strings.Contains(string(body), "private-value") {
		t.Fatal("active report disclosed a host-scoped credential", err)
	}
}

func BenchmarkDiffUnchanged(b *testing.B) {
	before := &config.Snapshot{Hosts: make([]config.Host, 400)}
	for hi := range before.Hosts {
		h := &before.Hosts[hi]
		h.Name = fmt.Sprintf("host-%d", hi)
		h.Items = make([]config.Item, 40)
		for i := range h.Items {
			h.Items[i] = config.Item{ID: int64(hi*len(h.Items) + i + 1), Key: fmt.Sprintf("key-%d", i),
				Delay: "10s", History: "7d", Tags: config.Tags{"service": {"metrics"}}}
		}
	}
	body, err := json.Marshal(before)
	if err != nil {
		b.Fatal(err)
	}
	var after config.Snapshot
	if err := json.Unmarshal(body, &after); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if changes := Diff(before, &after); len(changes) != 0 {
			b.Fatal(len(changes))
		}
	}
}
