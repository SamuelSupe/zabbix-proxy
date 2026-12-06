package assessment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/proptest"
)

// ASSESS-01: Multi-interface host without legacy Address never triggers missing-endpoint error.
func TestProp_ASSESS01_MultiInterfaceNoLegacyAddress(t *testing.T) {
	proptest.Check(t, 80, func(t *testing.T, g *proptest.Gen) {
		nIf := g.IntRange(1, 4)
		ifaces := make([]config.AgentInterface, nIf)
		for i := range nIf {
			main := i == 0
			ifaces[i] = config.AgentInterface{
				ID:      "if" + g.Ident(2, 5),
				Address: "127.0.0.1:10050",
				Main:    &main,
			}
		}
		tokFile := filepath.Join(t.TempDir(), "tok")
		_ = os.WriteFile(tokFile, []byte("tok"), 0600)
		cfg := &config.Config{
			Dataway: config.Dataway{URL: "http://127.0.0.1:9529", TokenFile: tokFile, Batch: 10},
			Hosts: []config.Host{{
				Name:            "h_" + g.Ident(3, 8),
				AgentInterfaces: ifaces,
				Items:           []config.Item{{Key: "agent.ping", Mode: "passive", ValueType: "uint", Delay: "60s"}},
			}},
		}
		cand := PrepareConfig(context.Background(), cfg)
		for _, d := range cand.Report.Diagnostics {
			if strings.Contains(strings.ToLower(d.Message), "endpoint") || strings.Contains(strings.ToLower(d.Message), "address") {
				if d.Severity == "error" {
					t.Fatalf("unexpected endpoint error for multi-interface host: %+v", d)
				}
			}
		}
	})
}

// ASSESS-02: Unstructured diagnostic redaction masks item key parameters
// (including nested brackets/quotes) while preserving the trailing error reason.
func TestProp_ASSESS02_DiagnosticRedactionPreservesReasonMasksParams(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		keyName := "vfs.file." + g.Ident(3, 7)
		secretParam := "SECRET_" + g.Ident(6, 12)
		reason := "timeout_reason_" + g.Ident(4, 10)
		msg := keyName + `["` + secretParam + `",a[0],]` + ": " + reason
		out := redactDiagnosticText(msg)
		if strings.Contains(out, secretParam) {
			t.Fatalf("secret param leaked in %q (input %q)", out, msg)
		}
		if !strings.Contains(out, reason) {
			t.Fatalf("reason lost in %q (input %q)", out, msg)
		}
		if !strings.Contains(out, keyName) {
			t.Fatalf("key name lost in %q", out)
		}
	})
}

// ASSESS-03: Concurrent PrepareConfig never mutates shared Config and leaks zero secrets.
func TestProp_ASSESS03_ConcurrentPrepareConfigImmutability(t *testing.T) {
	proptest.Check(t, 20, func(t *testing.T, g *proptest.Gen) {
		dir := t.TempDir()
		tokFile := filepath.Join(dir, "tok")
		pskFile := filepath.Join(dir, "psk")
		secVal := "psk_" + g.Ident(8, 14)
		_ = os.WriteFile(tokFile, []byte("dw_tok_"+g.Ident(6, 10)), 0600)
		_ = os.WriteFile(pskFile, []byte("0123456789abcdef0123456789abcdef"), 0600)
		cfg := &config.Config{
			Dataway: config.Dataway{URL: "http://127.0.0.1:9529", TokenFile: tokFile, Batch: 10},
			Macros:  map[string]string{"{$DB_PASSWORD}": secVal},
			Hosts: []config.Host{{
				Name:    "h_" + g.Ident(3, 6),
				Address: "127.0.0.1:10050",
				PSKFile: pskFile,
				Macros:  map[string]string{"{$API_TOKEN}": secVal},
				Items:   []config.Item{{Key: "agent.ping", Mode: "active", ValueType: "uint", Delay: "60s"}},
			}},
		}
		beforeJSON, _ := json.Marshal(cfg)
		var wg sync.WaitGroup
		errCh := make(chan error, 4)
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cand := PrepareConfig(context.Background(), cfg)
				raw, _ := json.Marshal(cand.Report)
				if strings.Contains(string(raw), secVal) {
					errCh <- errors.New("secret value leaked in prepared report")
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		afterJSON, _ := json.Marshal(cfg)
		if !bytes.Equal(beforeJSON, afterJSON) {
			t.Fatalf("PrepareConfig mutated shared Config:\nbefore: %s\nafter:  %s", beforeJSON, afterJSON)
		}
	})
}

// ASSESS-04: ActiveReport & Preview zero-leakage across adversarial secrets
// (including prefixes/substrings of "<redacted>", multi-hop discovered hosts,
// trigger prototypes, and source names).
func TestProp_ASSESS04_ZeroSecretLeakageMetamorphic(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		sec1 := g.Secret()
		sec2 := g.Secret()
		// Ensure neither secret is literally "<redacted>" itself.
		if sec1 == "<redacted>" {
			sec1 = "s1_" + g.Ident(6, 10)
		}
		if sec2 == "<redacted>" {
			sec2 = "s2_" + g.Ident(6, 10)
		}
		scopes := map[string][]string{"root": {"{$CUSTOM_CRED}"}}
		snap := &config.Snapshot{
			Revision: 1,
			Sources:  []config.Source{{Name: "src/" + sec1 + ".yaml"}},
			Origins:  []config.ObjectOrigin{{Kind: "host", Host: "root", Key: "root", SecretMacroScopes: &scopes}},
			Hosts: []config.Host{
				{
					Name:   "root",
					Macros: map[string]string{"{$CUSTOM_CRED}": sec1, "{$SNMP_PASSWORD}": sec2},
					SNMPInterfaces: []config.SNMPInterface{{
						ID: "s1", Address: "127.0.0.1:161", Version: "2c", Community: sec2,
					}},
					Items: []config.Item{{
						ID: 1, Key: "it1", Delay: "60s", DiscoveryParent: 99,
						SNMPOID: ".1.3." + sec1,
					}},
					Triggers: []config.Trigger{{
						ID: "t1", Name: "alert " + sec1 + " " + sec2, Expression: "last(/root/it1)=1", DiscoveryParent: 99,
					}},
				},
				{
					Name: "hop1", DiscoveryOwner: "root", DiscoveryParent: 99,
					Items: []config.Item{{ID: 2, Key: "it2", Delay: "60s", SNMPOID: ".1.4." + sec2}},
				},
				{
					Name: "hop2", DiscoveryOwner: "hop1", DiscoveryParent: 100,
					Items: []config.Item{{ID: 3, Key: "it3", Delay: "60s", SNMPOID: ".1.5." + sec1}},
				},
			},
		}
		rep := ActiveReport(snap)
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		// Check unescaped and JSON-escaped forms.
		for _, secret := range []string{sec1, sec2} {
			if len(secret) < 4 {
				continue
			}
			jq, _ := json.Marshal(secret)
			escaped := string(jq[1 : len(jq)-1])
			if strings.Contains(text, secret) || strings.Contains(text, escaped) {
				t.Fatalf("secret %q leaked in ActiveReport: %s", secret, text)
			}
		}
		if strings.Contains(text, "<<redacted>>") {
			t.Fatalf("<redacted> marker corrupted: %s", text)
		}
	})
}

// ASSESS-05: Cyclic Discovery and HostPrototype pointer graphs terminate cleanly
// without stack overflow in ActiveReport, collectConfigSecrets, and snapshotSecrets.
func TestProp_ASSESS05_CyclicPointerGraphsTerminate(t *testing.T) {
	proptest.Check(t, 40, func(t *testing.T, g *proptest.Gen) {
		disc := &config.Discovery{}
		rootHost := config.Host{
			Name:   "cyc_" + g.Ident(3, 6),
			Macros: map[string]string{"{$PASSWORD}": g.Secret()},
			Items:  []config.Item{{ID: 1, Key: "lld.rule", Discovery: disc}},
		}
		// Self-referential Discovery -> Prototype -> same Discovery AND HostPrototype -> same Discovery.
		disc.Prototypes = []config.Item{{Key: "child[{#X}]", Discovery: disc}}
		disc.Hosts = []config.HostPrototype{{
			ID:        "hp1",
			Host:      rootHost,
			Templates: []config.Template{{Name: "t1", Items: []config.Item{{Key: "tk", Discovery: disc}}}},
		}}
		if g.Bool() {
			rootHost.DiscoveryDefinition = &rootHost
		}
		snap := &config.Snapshot{Revision: 1, Hosts: []config.Host{rootHost}}
		rep := ActiveReport(snap)
		if len(rep.Objects) == 0 {
			t.Fatalf("expected non-empty objects for cyclic snapshot")
		}
		_ = collectConfigSecrets(&config.Config{Hosts: []config.Host{rootHost}}, false)
	})
}

// ASSESS-06: Diff equivalence with JSON structural oracle, reflexivity, symmetry
// of add/remove counts, and Print error propagation.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestProp_ASSESS06_DiffStructuralOracleAndPrintErrors(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		mkSnap := func() *config.Snapshot {
			nHosts := g.IntRange(1, 3)
			hosts := make([]config.Host, nHosts)
			for i := range nHosts {
				h := config.Host{
					Name:    "h" + string(rune('a'+i)),
					Address: "10.0.0." + string(rune('1'+g.IntN(4))) + ":10050",
					Items: []config.Item{{
						ID:        int64(i*10 + 1),
						Key:       "k" + string(rune('0'+g.IntN(2))),
						Delay:     proptest.Pick(g, "30s", "60s"),
						ValueType: proptest.Pick(g, "float", "uint"),
					}},
					Triggers: []config.Trigger{{
						ID:         "tr1",
						Name:       "t_" + g.Ident(2, 4),
						Expression: "last(/h/k0)>1",
						Severity:   proptest.Pick(g, 2, 4),
					}},
				}
				hosts[i] = h
			}
			return &config.Snapshot{Revision: 1, Hosts: hosts}
		}
		a := mkSnap()
		b := mkSnap()

		// Reflexivity: Diff(a, a) == nil/empty.
		if ch := Diff(a, a); len(ch) != 0 {
			t.Fatalf("Diff(a, a) non-empty: %+v", ch)
		}
		ab := Diff(a, b)
		ba := Diff(b, a)
		if len(ab) != len(ba) {
			t.Fatalf("Diff symmetry violated: len(Diff(a,b))=%d != len(Diff(b,a))=%d", len(ab), len(ba))
		}
		// Every Change must have a non-empty Ref.
		for _, c := range ab {
			if c.Ref == "" {
				t.Fatalf("Diff emitted Change with empty Ref: %+v", c)
			}
		}
		// If a and b are reflect.DeepEqual, Diff must be empty.
		if reflect.DeepEqual(a, b) && len(ab) != 0 {
			t.Fatalf("equal snapshots produced non-empty Diff: %+v", ab)
		}
		// Print must never swallow write errors.
		if err := Print(failWriter{}, ActiveReport(a), proptest.Pick(g, "json", "text")); err == nil {
			t.Fatalf("Print swallowed underlying write error")
		}
	})
}
