package assessment

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
