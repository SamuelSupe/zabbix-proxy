package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveryPortValidation(t *testing.T) {
	for _, endpoint := range []string{"http://receiver:0", "http://[::1]:65536", "http://receiver:99999/write"} {
		d := Dataway{URL: endpoint, Batch: 1}
		if d.Validate() == nil {
			t.Errorf("accepted invalid DataWay endpoint %s", endpoint)
		}
		d = Dataway{Disabled: true, Prometheus: PrometheusTarget{Enabled: true, URL: endpoint}}
		if d.Validate() == nil {
			t.Errorf("accepted invalid Remote Write endpoint %s", endpoint)
		}
	}
	d := Dataway{URL: "https://receiver", Batch: 500, Prometheus: PrometheusTarget{Enabled: true, URL: "http://[::1]:65535/write"}}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestMergeKeepsUnspecifiedFieldsAndExplicitDisable(t *testing.T) {
	off := false
	base := &Config{Hosts: []Host{{Name: "h", Address: "old:10050", Items: []Item{{Key: "k", Mode: "passive", ValueType: "uint", Delay: "10s"}}}}}
	local := &Config{Hosts: []Host{{Name: "h", Items: []Item{{Key: "k", Delay: "30s", Enabled: &off}}}}}
	merged := Merge(base, local)
	it := merged.Hosts[0].Items[0]
	if it.Mode != "passive" || it.Delay != "30s" || Active(it.Enabled) || merged.Hosts[0].Address != "old:10050" {
		t.Fatalf("%#v", merged.Hosts[0])
	}
}
func TestExportTemplateBinding(t *testing.T) {
	for _, body := range []string{`zabbix_export:
  version: '7.0'
  templates:
    - template: Linux
      items:
        - key: system.uptime
          type: ZABBIX_ACTIVE
          value_type: UNSIGNED
          triggers:
            - name: Restart
              expression: last(/Linux/system.uptime)<60
  hosts:
    - host: demo
      templates: [{name: Linux}]
`, `<?xml version="1.0"?><zabbix_export><version>7.0</version><templates><template><template>Linux</template><items><item><key>system.uptime</key><type>ZABBIX_ACTIVE</type><value_type>UNSIGNED</value_type><triggers><trigger><name>Restart</name><expression>last(/Linux/system.uptime)&lt;60</expression></trigger></triggers></item></items></template></templates><hosts><host><host>demo</host><templates><template><name>Linux</name></template></templates></host></hosts></zabbix_export>`} {
		c := &Config{}
		if e := c.ImportBytes([]byte(body)); e != nil {
			t.Fatal(e)
		}
		c.Hosts[0].Allowed = []string{"127.0.0.1"}
		s, e := c.Compile()
		if e != nil {
			t.Fatal(e)
		}
		if strings.HasPrefix(body, "<?xml") {
			for _, origin := range s.Origins {
				for _, refs := range origin.Fields {
					for _, ref := range refs {
						if ref.Source.Format == "xml" && ref.Line != 0 {
							t.Fatal("reported converted YAML line as original XML line", ref)
						}
					}
				}
			}
		}
		if s.Hosts[0].Triggers[0].Expression != "last(/demo/system.uptime)<60" {
			b, _ := json.Marshal(s)
			t.Fatal(string(b))
		}
	}
}
func TestCompileDoesNotMutateSourceAndRejectsCycles(t *testing.T) {
	c := &Config{Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$V}": "10"}}}}
	c.Hosts[0].Items = []Item{{Key: "k", Preprocessing: []Step{{Type: "MULTIPLIER", Params: []string{"{$V}"}}}}}
	a, e := c.Compile()
	if e != nil {
		t.Fatal(e)
	}
	c.Hosts[0].Macros["{$V}"] = "20"
	b, e := c.Compile()
	if e != nil {
		t.Fatal(e)
	}
	if a.Hosts[0].Items[0].Preprocessing[0].Params[0] != "10" || b.Hosts[0].Items[0].Preprocessing[0].Params[0] != "20" {
		t.Fatal("configuration was mutated")
	}
	c.Hosts[0].Items = []Item{{Key: "a", Mode: "dependent", Master: "b"}, {Key: "b", Mode: "dependent", Master: "a"}}
	if _, e = c.Compile(); e == nil {
		t.Fatal("dependency cycle accepted")
	}
}

func TestLocalTemplateOverlay(t *testing.T) {
	base := &Config{Templates: []Template{{Name: "base", Macros: map[string]string{"{$V}": "1"}, Items: []Item{{Key: "key", Mode: "active", ValueType: "uint", Delay: "10s"}}}}}
	local := &Config{Templates: []Template{{Name: "base", Macros: map[string]string{"{$V}": "2"}, Items: []Item{{Key: "key", Delay: "30s"}}}}, Hosts: []Host{{Name: "h", Templates: []string{"base"}, Allowed: []string{"127.0.0.1"}}}}
	c := Merge(base, local)
	s, e := c.Compile()
	if e != nil {
		t.Fatal(e)
	}
	h := s.Hosts[0]
	if h.Macros["{$V}"] != "2" || h.Items[0].Delay != "30s" || h.Items[0].ValueType != "uint" {
		t.Fatal(h)
	}
}

func TestContextMacrosExactRegexFallbackAndDeterministicValues(t *testing.T) {
	macros := map[string]string{"{$LIMIT}": "10", `{$LIMIT:/home}`: "20", `{$LIMIT:regex:"^/var/.*$"}`: "30", "{$LITERAL}": "{$LIMIT}"}
	for _, tc := range []struct{ source, want string }{{`{$LIMIT:"/home"}`, "20"}, {`{$LIMIT:/var/log}`, "30"}, {`{$LIMIT:/other}`, "10"}, {`{$LIMIT:"{#FSNAME}"}`, `{$LIMIT:"{#FSNAME}"}`}, {`{$LITERAL}`, "{$LIMIT}"}} {
		got, e := Expand(tc.source, macros, "h")
		if e != nil || got != tc.want {
			t.Fatal(tc.source, got, e)
		}
	}
	if got, err := ExpandFilterMacros(`{$LIMIT:"{#FSNAME}"}`, macros, "h", "7.4"); err != nil || got != "10" {
		t.Fatal("filter context was deferred instead of resolved literally", got, err)
	}
	macros[`{$LIMIT:"{#FSNAME}"}`] = "literal-context"
	if got, err := ExpandFilterMacros(`{$LIMIT:"{#FSNAME}"}`, macros, "h", "7.4"); err != nil || got != "literal-context" {
		t.Fatal(got, err)
	}
	if _, e := Expand("{$MISSING}", macros, "h"); e == nil {
		t.Fatal("unresolved macro accepted")
	}
	macros[`{$LIMIT:regex:"^/var"}`] = "40"
	if _, e := Expand("{$LIMIT:/var/log}", macros, "h"); e == nil {
		t.Fatal("ambiguous regex contexts accepted")
	}
}

func TestAllItemFieldsExpandAndCalculatedReferenceMacrosRemainLiteral(t *testing.T) {
	c := &Config{Macros: map[string]string{"{$PATH}": "/", "{$FACTOR}": "2", "{$TIME}": "10s"}, Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []Item{{Key: "k[{$PATH}]", Name: "{HOST.HOST}", Mode: "active", ValueType: "text"}, {Key: "dep", Mode: "dependent", Master: "k[{$PATH}]", Timeout: "{$TIME}", History: "1d", Preprocessing: []Step{{Type: "JSONPATH", Params: []string{"$.x"}, ErrorValue: "{$FACTOR}"}}}, {Key: "calc", Mode: "calculated", Formula: `last(//k[{$PATH}])*{$FACTOR}`}}}}}
	snap, e := c.Compile()
	if e != nil {
		t.Fatal(e)
	}
	for _, it := range snap.Hosts[0].Items {
		if it.Key == "dep" && (it.Master != "k[/]" || it.Timeout != "10s" || it.Preprocessing[0].ErrorValue != "2") {
			t.Fatal(it)
		}
		if it.Key == "calc" && it.Formula != `last(//k[{$PATH}])*2` {
			t.Fatal(it.Formula)
		}
	}
}

func TestMacroContextWhitespaceAndPCREEscapes(t *testing.T) {
	macros := map[string]string{"{$M}": "default", `{$M:A}`: "plain", `{$M:A }`: "trailing", `{$M:"a:\b\c"}`: "windows", `{$N:regex:"^\d+$"}`: "digits"}
	for _, tc := range []struct{ source, want string }{{`{$M: A}`, "plain"}, {`{$M: A }`, "trailing"}, {`{$M: "A" }`, "plain"}, {`{$M:"a:\b\c"}`, "windows"}, {`{$N:123}`, "digits"}} {
		v, err := Expand(tc.source, macros, "h")
		if err != nil || v != tc.want {
			t.Fatal(tc.source, v, err)
		}
	}
}

func TestDiscoveryPrototypeImportAndHostBinding(t *testing.T) {
	// Both export placements occur in real templates: a single-item trigger is
	// nested under its item prototype, and multi-item triggers belong to the rule.
	documents := []string{
		`{"zabbix_export":{"version":"VERSION","templates":[{"template":"T","discovery_rules":[{"key":"discover","type":"ZABBIX_ACTIVE","item_prototypes":[{"key":"k[{#N}]","type":"ZABBIX_ACTIVE","trigger_prototypes":[{"uuid":"child","name":"Child {#N}","expression":"last(/T/k[{#N}])>2","dependencies":[{"expression":"last(/T/k[{#N}])>1"}]}]}],"trigger_prototypes":[{"uuid":"parent","name":"Parent {#N}","expression":"last(/T/k[{#N}])>1"}],"overrides":[{"name":"disable","step":"1","stop":"YES","operations":[{"operationobject":"ITEM_PROTOTYPE","operator":"LIKE","value":"k","opstatus":{"status":"DISABLED"}}]}]}]}]}}`,
		`<zabbix_export><version>VERSION</version><templates><template><template>T</template><discovery_rules><discovery_rule><key>discover</key><type>ZABBIX_ACTIVE</type><item_prototypes><item_prototype><key>k[{#N}]</key><type>ZABBIX_ACTIVE</type><trigger_prototypes><trigger_prototype><uuid>child</uuid><name>Child {#N}</name><expression>last(/T/k[{#N}])&gt;2</expression><dependencies><dependency><expression>last(/T/k[{#N}])&gt;1</expression></dependency></dependencies></trigger_prototype></trigger_prototypes></item_prototype></item_prototypes><trigger_prototypes><trigger_prototype><uuid>parent</uuid><name>Parent {#N}</name><expression>last(/T/k[{#N}])&gt;1</expression></trigger_prototype></trigger_prototypes><overrides><override><name>disable</name><step>1</step><stop>YES</stop><operations><operation><operationobject>ITEM_PROTOTYPE</operationobject><operator>LIKE</operator><value>k</value><opstatus><status>DISABLED</status></opstatus></operation></operations></override></overrides></discovery_rule></discovery_rules></template></templates></zabbix_export>`,
	}
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		for i, doc := range documents {
			t.Run(version+fmt.Sprint(i), func(t *testing.T) {
				c := &Config{}
				if err := c.ImportBytes([]byte(strings.ReplaceAll(doc, "VERSION", version))); err != nil {
					t.Fatal(err)
				}
				c.Hosts = []Host{{Name: "h1", Templates: []string{"T"}, Allowed: []string{"127.0.0.1"}}, {Name: "h2", Templates: []string{"T"}, Allowed: []string{"127.0.0.1"}}}
				for round := 0; round < 2; round++ {
					snap, err := c.Compile()
					if err != nil {
						t.Fatal(err)
					}
					for _, h := range snap.Hosts {
						d := h.Items[0].Discovery
						if len(d.Triggers) != 2 || len(d.Overrides) != 1 || d.Overrides[0].Operations[0].Status.Value != "DISABLED" {
							t.Fatal(d)
						}
						for _, tr := range d.Triggers {
							if !strings.Contains(tr.Expression, "/"+h.Name+"/") {
								t.Fatal(h.Name, tr)
							}
							for _, dep := range tr.Dependencies {
								if !strings.Contains(dep, "/"+h.Name+"/") {
									t.Fatal(dep)
								}
							}
						}
					}
				}
				if !strings.Contains(c.Templates[0].Items[0].Discovery.Triggers[0].Expression, "/T/") {
					t.Fatal("source prototype mutated")
				}
			})
		}
	}
}

func TestReadImportPrecedenceExplicitClearsAndOrigins(t *testing.T) {
	dir := t.TempDir()
	importPath := filepath.Join(dir, "template.yaml")
	path := filepath.Join(dir, "proxy.yaml")
	imported := `zabbix_export:
  version: '7.0'
  templates:
    - template: T
      items:
        - key: k
          type: ZABBIX_ACTIVE
          delay: 30s
          preprocessing: [{type: MULTIPLIER, parameters: ['2']}]
      triggers:
        - uuid: tr
          name: High
          expression: last(/T/k)>5
          recovery_expression: last(/T/k)<3
          priority: HIGH
`
	local := `dataway: {url: 'http://127.0.0.1:9'}
imports: [template.yaml]
templates:
  - name: T
    items: [{key: k, delay: 10s, name: '', preprocessing: []}]
    triggers: [{id: tr, severity: 0, recovery_expression: '', dependencies: []}]
hosts: [{host: h, templates: [T], allowed_ips: [127.0.0.1]}]
`
	if err := os.WriteFile(importPath, []byte(imported), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(local), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	it := snap.Hosts[0].Items[0]
	if it.Mode != "active" || it.Delay != "10s" || len(it.Preprocessing) != 0 {
		t.Fatal(it)
	}
	tr := snap.Hosts[0].Triggers[0]
	if tr.Severity != 0 || tr.Recovery != "" {
		t.Fatal(tr)
	}
	h, err := c.ExpandHost(c.Hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	refs := h.Items[0].Meta.Fields["delay"]
	if len(refs) != 2 || refs[0].Source.Kind != "import" || refs[1].Source.Name != path || refs[0].Line == 0 || !strings.Contains(refs[0].Path, "templates[0].items[0].delay") {
		t.Fatal(refs)
	}
	if len(snap.Origins) == 0 || len(c.Files) != 2 {
		t.Fatal(snap.Origins, c.Files)
	}
	if err := os.WriteFile(importPath, []byte(imported+"\n# changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if c.Unchanged() == nil {
		t.Fatal("changed import not detected")
	}
}

func TestSourceMetadataKeepsYAMLStrictnessAndAliases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	for _, body := range []string{"tls: {unknown_tls_option: true}\n", "dataway: {url: 'http://127.0.0.1:9', misspelled_batch: 10}\n"} {
		os.WriteFile(path, []byte(body), 0600)
		if _, err := Read(path); err == nil {
			t.Fatal("unknown nested field accepted")
		}
	}
	body := `dataway: {url: 'http://127.0.0.1:9'}
templates:
  - name: T
    items:
      - &base {key: k, delay: 20s, value_type: uint}
hosts:
  - host: h
    templates: [T]
    allowed_ips: [127.0.0.1]
    items:
      - <<: *base
        delay: 10s
`
	os.WriteFile(path, []byte(body), 0600)
	c, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if it := snap.Hosts[0].Items[0]; it.Delay != "10s" || it.ValueType != "uint" {
		t.Fatal(it)
	}
}

// Interface references and explicitly empty/false local fields must survive an
// exported configuration overlay; otherwise an imported item can poll a different device.
func TestSNMPImportedInterfacesLocalOverlayAndMacroBinding(t *testing.T) {
	body := `zabbix_export:
  version: '7.4'
  hosts:
    - host: switch
      interfaces:
        - interface_ref: if1
          type: SNMP
          default: 'YES'
          useip: 'NO'
          dns: '{$DEVICE}'
          port: '161'
          details: {version: SNMPV3, securityname: user, securitylevel: AUTHPRIV, authprotocol: SHA256, authpassphrase: auth-secret, privprotocol: AES256C, privpassphrase: priv-secret, max_repetitions: '25'}
        - interface_ref: if2
          type: SNMP
          default: 'NO'
          ip: 192.0.2.20
          port: '1161'
          details: {version: SNMPV2, community: public}
      macros: [{macro: '{$DEVICE}', value: switch.example}]
      items:
        - key: device.name
          type: SNMP_AGENT
          snmp_oid: sysName.0
          interface_ref: if1
          value_type: CHAR
`
	base := &Config{}
	if err := base.ImportBytes([]byte(body)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "local.yaml")
	if err := os.WriteFile(path, []byte("dataway: {url: http://localhost:8080}\nhosts:\n  - host: switch\n    snmp_interfaces:\n      - id: if1\n        max_repetitions: 5\n        combined_requests: false\n        context_name: ''\n"), 0600); err != nil {
		t.Fatal(err)
	}
	local, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	merged := Merge(base, local)
	snapshot, err := merged.Compile()
	if err != nil {
		t.Fatal(err)
	}
	h := snapshot.Hosts[0]
	iface, err := SNMPForItem(h, h.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(h.SNMPInterfaces) != 2 || iface.Address != "switch.example:161" || iface.Version != "3" || iface.AuthProtocol != "SHA256" || iface.PrivProtocol != "AES256C" || iface.MaxRepetitions != 5 || iface.Combined == nil || *iface.Combined || h.Items[0].SNMPOID != "sysName.0" {
		t.Fatalf("wrong imported binding/overlay: %+v %+v", iface, h.Items[0])
	}
	if iface.IP != "127.0.0.1" || iface.DNS != "switch.example" || iface.UseIP == nil || *iface.UseIP {
		t.Fatal("unused native IP/DNS metadata lost", iface)
	}
	copy := h.SNMPInterfaces[0]
	copy.Address = "new-switch.example:161"
	h.SNMPInterfaces[0] = copy
	if err := ExpandSNMP(&h, ""); err != nil {
		t.Fatal(err)
	}
	if h.SNMPInterfaces[0].DNS != "new-switch.example" || h.SNMPInterfaces[0].IP != "127.0.0.1" {
		t.Fatal("address edit overwrote unused native metadata", h.SNMPInterfaces[0])
	}
	if HasAgentItems(h) {
		t.Fatal("SNMP-only host requires Agent authorization")
	}
	h.Items[0].SNMPInterface = "missing"
	if _, err := SNMPForItem(h, h.Items[0]); err == nil {
		t.Fatal("missing explicit interface silently used main")
	}
}

func TestReadReviewWaitsForBrieflyMissingPublishedSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	done := make(chan error, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			done <- err
			return
		}
		time.Sleep(25 * time.Millisecond)
		done <- os.WriteFile(path, []byte("dataway: {url: 'http://127.0.0.1:9'}\n"), 0600)
	}()
	c, err := ReadReview(path)
	if writeErr := <-done; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil || c == nil || c.Dataway.URL != "http://127.0.0.1:9" {
		t.Fatal(c, err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, err = ReadReview(path)
	var file *os.PathError
	if !errors.As(err, &file) || !os.IsNotExist(err) || file.Path != path {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("dataway: {url: 'http://127.0.0.1:8'}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if c.Unchanged() == nil {
		t.Fatal("replacement bytes passed the candidate source check")
	}
}

func TestCorrelationLocalOverlayAndFormulaValidation(t *testing.T) {
	base := &Config{Correlations: []Correlation{{Name: "r", SourceID: "7", Filter: CorrelationFilter{EvalType: "1", Conditions: []CorrelationCondition{{Type: "1", Tag: "new"}}}, Operations: []CorrelationOperation{{Type: "0"}}}}}
	local := &Config{Correlations: []Correlation{{Name: "r", Status: "DISABLED"}}}
	merged := Merge(base, local)
	snap, err := merged.Compile()
	if err != nil || len(snap.Correlations) != 1 || snap.Correlations[0].Active() || snap.Correlations[0].SourceID != "7" {
		t.Fatal(snap, err)
	}
	clear := &Config{Correlations: []Correlation{}, Meta: &Metadata{Fields: map[string][]Location{"correlations": {}}}}
	if snap, err := Merge(base, clear).Compile(); err != nil || len(snap.Correlations) != 0 {
		t.Fatal(snap, err)
	}
	for _, formula := range []string{"A and (B or not C)", "not (A or B) and C"} {
		if _, err := ConditionFormula(formula, map[string]bool{"A": true, "B": false, "C": true}); err != nil {
			t.Fatal(formula, err)
		}
	}
	for _, formula := range []string{"A+1", "A or missing()", "A", "A and X", "A and (B or not C"} {
		if _, err := ConditionFormula(formula, map[string]bool{"A": true, "B": false, "C": true}); err == nil {
			t.Fatal("invalid filter accepted", formula)
		}
	}
}

func TestImportedICMPUsesBoundInterface(t *testing.T) {
	h := Host{AgentInterfaces: []AgentInterface{{ID: "a", Address: "agent:10050"}}, SNMPInterfaces: []SNMPInterface{{ID: "s", Address: "switch:161"}}}
	for _, tc := range []struct{ ref, want string }{{"s", "switch:161"}, {"a", "agent:10050"}, {"", "agent:10050"}, {"missing", ""}} {
		it, err := convertItem(exportItem{Type: "3", Key: "icmppingloss", InterfaceRef: tc.ref})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ICMPEndpoint(h, it)
		if it.Mode != "icmp" || (err == nil) != (tc.want != "") || got.Address != tc.want {
			t.Errorf("interface %q = %+v, %v", tc.ref, got, err)
		}
	}
}

func TestQuotedTriggerMacroKeepsDependencyAndEscapedResult(t *testing.T) {
	expr := `count(//fan,#1,"eq","{$STATUS:\"critical\"}")=1`
	tr := Trigger{Name: "Fan", Expression: expr, Recovery: expr, Dependencies: []string{triggerReference("Fan", expr, expr)}}
	h := Host{Name: "host", Macros: map[string]string{`{$STATUS:"critical"}`: `fan "1"\off`}}
	if err := ExpandTrigger(&tr, h); err != nil {
		t.Fatal(err)
	}
	want := `count(//fan,#1,"eq","fan \"1\"\\off")=1`
	if tr.Expression != want || tr.Recovery != want || !TriggerDependencyMatches(tr.Dependencies[0], tr) {
		t.Fatal(tr)
	}
}

func TestSNMPAddressMacroWithIPv6AndHostnameValidation(t *testing.T) {
	for _, tc := range []struct{ address, value, want string }{
		{"{$SNMP_IP}:161", "2001:db8::5", "[2001:db8::5]:161"},
		{"[{$SNMP_IP}]:161", "2001:db8::5", "[2001:db8::5]:161"},
		{"[2001:db8::5]:161", "", "[2001:db8::5]:161"},
		{"{$SNMP_IP}", "router.example:161", "router.example:161"},
		{":161", "", ""},
		{"{$SNMP_IP}:161", "", ""},
		{"{$SNMP_IP}:161", "router\x00.example", ""},
		{"{$SNMP_IP}:161", "router\r\n.example", ""},
	} {
		host := Host{Name: "h", Macros: map[string]string{"{$SNMP_IP}": tc.value},
			SNMPInterfaces: []SNMPInterface{{Address: tc.address, Community: "public"}}}
		err := ExpandSNMP(&host, "")
		if tc.want == "" {
			if err == nil {
				t.Errorf("accepted invalid hostname in %q", tc.address)
			}
		} else if err != nil || host.SNMPInterfaces[0].Address != tc.want {
			t.Errorf("%q gave %q: %v", tc.address, host.SNMPInterfaces[0].Address, err)
		}
	}
}

func TestMergeTriggersPreservesFirstNameMatchAfterRename(t *testing.T) {
	base := []Trigger{{ID: "a", Name: "duplicate"}, {ID: "b", Name: "duplicate"}}
	over := []Trigger{{ID: "a", Name: "renamed"}, {Name: "duplicate", Expression: "2"},
		{ID: "a", Name: "duplicate"}, {Name: "duplicate", Expression: "1"}}
	got := mergeTriggers(base, over)
	if len(got) != 2 || got[0].ID != "a" || got[0].Expression != "1" || got[1].ID != "b" || got[1].Expression != "2" {
		t.Fatal(got)
	}
}
