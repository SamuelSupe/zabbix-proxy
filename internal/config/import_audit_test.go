package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestImportedAgentInterfacesKeepBindingsAndLocalOverrides(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		c := &Config{}
		body := fmt.Sprintf(`{"zabbix_export":{"version":%q,"hosts":[{"host":"h","interfaces":[{"interface_ref":"if1","type":"AGENT","default":"YES","ip":"192.0.2.1"},{"interface_ref":"if2","type":"AGENT","default":"NO","useip":"NO","dns":"secondary.example","port":"10051"}],"items":[{"key":"main","type":"ZABBIX_PASSIVE"},{"key":"second","type":"ZABBIX_PASSIVE","interface_ref":"if2"},{"key":"zabbix[host,agent,available]","type":"INTERNAL"}],"discovery_rules":[{"key":"lld","type":"ZABBIX_PASSIVE","interface_ref":"if2","item_prototypes":[{"key":"prototype[{#N}]","type":"ZABBIX_PASSIVE","interface_ref":"if2"}]}]}]}}`, version)
		if err := c.ImportBytes([]byte(body)); err != nil {
			t.Fatal(err)
		}
		local := filepath.Join(t.TempDir(), "local.yaml")
		os.WriteFile(local, []byte("host_objects: {enabled: false}\ndataway: {url: http://127.0.0.1:9}\nhosts:\n- host: h\n  allowed_ips: [127.0.0.1]\n  agent_interfaces:\n  - {id: if2, address: '192.0.2.22:10052'}\n"), 0600)
		overlay, err := Read(local)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := Merge(c, overlay).Compile()
		if err != nil {
			t.Fatal(version, err)
		}
		h := snap.Hosts[0]
		if h.Address != "192.0.2.1:10050" || len(h.AgentInterfaces) != 2 {
			t.Fatal(h)
		}
		for _, it := range h.Items {
			if it.Mode != "passive" {
				continue
			}
			a, err := AgentForItem(h, it)
			want := "192.0.2.22:10052"
			if it.Key == "main" {
				want = "192.0.2.1:10050"
			}
			if err != nil || a.Address != want {
				t.Fatal(version, it, a, err)
			}
			if it.Discovery != nil && it.Discovery.Prototypes[0].AgentInterface != "if2" {
				t.Fatal(it)
			}
		}
		c.Hosts[0].Allowed = []string{"127.0.0.1"}
		c.Hosts[0].Address = "192.0.2.99:10050"
		snap, err = c.Compile()
		if err != nil || snap.Hosts[0].AgentInterfaces[0].Address != "192.0.2.99:10050" {
			t.Fatal(snap, err)
		}
		c.Hosts[0].Items[0].AgentInterface = "missing"
		if _, err = c.Compile(); err == nil {
			t.Fatal("dangling Agent interface was accepted")
		}
	}
}

func TestExportedInterfaceOmittedDefaultsRemainUsable(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		c := &Config{}
		body := fmt.Sprintf(`{"zabbix_export":{"version":%q,"hosts":[{"host":"h","interfaces":[{"interface_ref":"if1"}],"items":[{"key":"agent.ping","type":"ZABBIX_PASSIVE","interface_ref":"if1"}]}]}}`, version)
		if err := c.ImportBytes([]byte(body)); err != nil {
			t.Fatal(err)
		}
		c.Hosts[0].Allowed = []string{"127.0.0.1"}
		snap, err := c.Compile()
		if err != nil || snap.Hosts[0].Address != "127.0.0.1:10050" {
			t.Fatal(version, snap, err)
		}
		body = strings.Replace(body, `"interface_ref":"if1"}`, `"interface_ref":"if1","ip":""}`, 1)
		c = &Config{}
		if err := c.ImportBytes([]byte(body)); err != nil {
			t.Fatal(err)
		}
		c.Hosts[0].Allowed = []string{"127.0.0.1"}
		if _, err := c.Compile(); err == nil {
			t.Fatal("explicit empty endpoint became a default address")
		}
	}
}

func TestItemExportDefaultsPreserveRetentionAndDependentScheduling(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		t.Run(version, func(t *testing.T) {
			c := &Config{}
			err := c.ImportBytes([]byte(`zabbix_export:
  version: '` + version + `'
  hosts:
    - host: h
      items:
        - {name: master, key: master, type: ZABBIX_ACTIVE}
        - {name: dependent, key: dependent, type: DEPENDENT, master_item: {key: master}}
        - {name: no-history, key: no-history, type: ZABBIX_ACTIVE, history: '0'}
      discovery_rules:
        - name: rows
          key: rows
          type: ZABBIX_ACTIVE
          item_prototypes:
            - {name: 'raw {#ID}', key: 'raw[{#ID}]', type: ZABBIX_ACTIVE}
            - {name: 'scaled {#ID}', key: 'scaled[{#ID}]', type: DEPENDENT, master_item: {key: 'raw[{#ID}]'}}
`))
			if err != nil {
				t.Fatal(err)
			}
			c.Hosts[0].Allowed = []string{"127.0.0.1"}
			snap, err := c.Compile()
			if err != nil {
				t.Fatal(err)
			}
			history := "31d"
			if version == "6.0" {
				history = "90d"
			}
			for _, it := range snap.Hosts[0].Items {
				if it.Key == "no-history" {
					if it.History != "0" {
						t.Fatal(it)
					}
					continue
				}
				check := func(item Item) {
					t.Helper()
					if item.History != history || item.Mode == "dependent" && item.Delay != "0" || item.Mode == "active" && item.Delay != "1m" {
						t.Fatal(item)
					}
				}
				check(it)
				if it.Discovery != nil {
					for _, proto := range it.Discovery.Prototypes {
						check(proto)
					}
				}
			}
		})
	}
}

func TestInventoryExportDefaultsRespectSourceVersionAndPrototypeOwner(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		c := &Config{}
		body := fmt.Sprintf(`{"zabbix_export":{"version":%q,"hosts":[{"host":"h","inventory":{"name":"seed"},"discovery_rules":[{"key":"lld","type":"ZABBIX_ACTIVE","host_prototypes":[{"host":"child"}]}]}],"templates":[{"template":"T","discovery_rules":[{"key":"lld","type":"ZABBIX_ACTIVE","host_prototypes":[{"host":"child"}]}]}]}}`, version)
		if err := c.ImportBytes([]byte(body)); err != nil {
			t.Fatal(err)
		}
		c.Hosts[0].Allowed = []string{"127.0.0.1"}
		s, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		want := "MANUAL"
		if version == "7.4" {
			want = "DISABLED"
		}
		if s.Hosts[0].InventoryMode != want {
			t.Fatal(version, s.Hosts[0].InventoryMode, want)
		}
		if mode := c.Templates[0].Items[0].Discovery.Hosts[0].Host.InventoryMode; mode != "" {
			t.Fatal("template prototype default changed", version, mode)
		}
		if mode := c.Hosts[0].Items[0].Discovery.Hosts[0].Host.InventoryMode; version != "7.4" && mode != "MANUAL" {
			t.Fatal("host prototype default missing", version, mode)
		}
	}
}

func TestInventoryValueMapsAndWizardMetadataAcrossExportFormats(t *testing.T) {
	for format, body := range map[string]string{
		"json": `{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","inventory_mode":"AUTOMATIC","inventory":{"name":"seed","os":"Linux"},"macros":[{"macro":"{$X}","value":"1","config":{"type":"TEXT","label":"Setup"}}],"valuemaps":[{"name":"States","mappings":[{"value":"1","newvalue":"Up"}]}],"items":[{"key":"k","type":"ZABBIX_ACTIVE","value_type":"UNSIGNED","inventory_link":"ASSET_TAG","units":"B","valuemap":{"name":"States"}}]}],"templates":[{"template":"T","wizard_ready":"YES","readme":"Setup guide"}]}}`,
		"yaml": "zabbix_export:\n  version: '7.4'\n  hosts:\n  - host: h\n    inventory_mode: AUTOMATIC\n    inventory: {name: seed, os: Linux}\n    valuemaps:\n    - name: States\n      mappings: [{value: '1', newvalue: Up}]\n    items:\n    - {key: k, type: ZABBIX_ACTIVE, value_type: UNSIGNED, inventory_link: ASSET_TAG, units: B, valuemap: {name: States}}\n",
		"xml":  `<zabbix_export><version>7.4</version><hosts><host><host>h</host><inventory_mode>AUTOMATIC</inventory_mode><inventory><name>seed</name><os>Linux</os></inventory><valuemaps><valuemap><name>States</name><mappings><mapping><value>1</value><newvalue>Up</newvalue></mapping></mappings></valuemap></valuemaps><items><item><key>k</key><type>ZABBIX_ACTIVE</type><value_type>UNSIGNED</value_type><inventory_link>ASSET_TAG</inventory_link><units>B</units><valuemap><name>States</name></valuemap></item></items></host></hosts></zabbix_export>`,
	} {
		t.Run(format, func(t *testing.T) {
			c := &Config{}
			if err := c.ImportBytes([]byte(body)); err != nil {
				t.Fatal(err)
			}
			c.Hosts[0].Allowed = []string{"127.0.0.1"}
			s, err := c.Compile()
			if err != nil {
				t.Fatal(err)
			}
			h := s.Hosts[0]
			it := h.Items[0]
			if h.InventoryMode != "AUTOMATIC" || h.Inventory["name"] != "seed" || h.Inventory["os"] != "Linux" || it.InventoryLink != "asset_tag" || it.Units != "B" || it.ValueMap == nil || it.ValueMap.Mappings[0].NewValue != "Up" {
				t.Fatal(h, it)
			}
		})
	}
}

func TestExportAuditReportsEveryUnknownExecutionField(t *testing.T) {
	for name, body := range map[string]string{
		"yaml": "zabbix_export:\n  version: '7.4'\n  hosts:\n    - host: h\n      items:\n        - key: cpu\n          future_execution: yes\n          preprocessing:\n            - type: MULTIPLIER\n              parameters: ['2']\n              future_policy: true\n",
		"json": `{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","items":[{"key":"cpu","future_execution":true,"preprocessing":[{"type":"MULTIPLIER","parameters":["2"],"future_policy":true}]}]}]}}`,
		"xml":  `<zabbix_export><version>7.4</version><hosts><host><host>h</host><items><item><key>cpu</key><future_execution>yes</future_execution><preprocessing><step><type>MULTIPLIER</type><parameters><parameter>2</parameter></parameters><future_policy>yes</future_policy></step></preprocessing></item></items></host></hosts></zabbix_export>`,
	} {
		t.Run(name, func(t *testing.T) {
			c := &Config{}
			if err := c.ImportBytes([]byte(body)); err == nil {
				t.Fatal("execution fields were discarded")
			}
			path := filepath.Join(t.TempDir(), "export."+name)
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			issues := ReviewImport(path)
			if len(issues) != 2 {
				t.Fatalf("%+v", issues)
			}
			for _, d := range issues {
				if d.Host != "h" || d.Object != "cpu" || d.Location == nil || (name != "xml" && d.Location.Line == 0) || !strings.Contains(d.Location.Path, "items[0]") {
					t.Fatalf("%+v", d)
				}
			}
		})
	}
}

func TestMultiValueTagsAndHostOverridesAcrossExportFormats(t *testing.T) {
	for name, body := range map[string]string{
		"json": `{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","tags":[{"tag":"role","value":"a"},{"tag":"role","value":"b"}],"triggers":[{"name":"T","event_name":"Value {ITEM.VALUE}","expression":"last(//k)>0"}],"discovery_rules":[{"key":"lld","overrides":[{"name":"extra","step":"1","operations":[{"operationobject":"HOST_PROTOTYPE","templates":[{"name":"Extra"}],"inventory_mode":"AUTOMATIC"}]}]}]}]}}`,
		"yaml": "zabbix_export:\n  version: '7.4'\n  hosts:\n  - host: h\n    tags: [{tag: role, value: a}, {tag: role, value: b}]\n    triggers: [{name: T, event_name: 'Value {ITEM.VALUE}', expression: 'last(//k)>0'}]\n    discovery_rules:\n    - key: lld\n      overrides:\n      - name: extra\n        step: '1'\n        operations:\n        - operationobject: HOST_PROTOTYPE\n          templates: [{name: Extra}]\n          inventory_mode: AUTOMATIC\n",
		"xml":  `<zabbix_export><version>7.4</version><hosts><host><host>h</host><tags><tag><tag>role</tag><value>a</value></tag><tag><tag>role</tag><value>b</value></tag></tags><triggers><trigger><name>T</name><event_name>Value {ITEM.VALUE}</event_name><expression>last(//k)&gt;0</expression></trigger></triggers><discovery_rules><discovery_rule><key>lld</key><overrides><override><name>extra</name><step>1</step><operations><operation><operationobject>HOST_PROTOTYPE</operationobject><templates><template><name>Extra</name></template></templates><inventory_mode>AUTOMATIC</inventory_mode></operation></operations></override></overrides></discovery_rule></discovery_rules></host></hosts></zabbix_export>`,
	} {
		t.Run(name, func(t *testing.T) {
			c := &Config{}
			if err := c.ImportBytes([]byte(body)); err != nil {
				t.Fatal(err)
			}
			h := c.Hosts[0]
			if !h.Tags.Has("role", "a") || !h.Tags.Has("role", "b") || len(h.Tags["role"]) != 2 || h.Triggers[0].EventName != "Value {ITEM.VALUE}" {
				t.Fatal(h)
			}
			op := h.Items[0].Discovery.Overrides[0].Operations[0]
			if len(op.Templates) != 1 || op.Templates[0].Name != "Extra" || op.Inventory == nil || op.Inventory.Mode != "AUTOMATIC" {
				t.Fatal(op)
			}
		})
	}
}

func TestXMLExportComplexityBoundaries(t *testing.T) {
	for _, depth := range []int{64, 65} {
		_, err := xmlMap([]byte(strings.Repeat("<n>", depth) + "v" + strings.Repeat("</n>", depth)))
		if (err == nil) != (depth == 64) {
			t.Errorf("depth %d: %v", depth, err)
		}
	}
	// Use a broad, shallow document so the element budget is independent of depth.
	if _, err := xmlMap([]byte("<root>" + strings.Repeat("<n/>", 200_000) + "</root>")); err == nil || !strings.Contains(err.Error(), "200000") {
		t.Fatal(err)
	}
}

func TestReadReviewRetainsRepeatedImportPrecedenceAndDigests(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := `{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","items":[{"key":"k","type":"ZABBIX_ACTIVE","delay":"5s"}]}]}}`
	a := file("a.json", first)
	file("b.json", strings.Replace(first, "5s", "9s", 1))
	main := file("proxy.yaml", "dataway: {url: http://localhost}\nimports: [a.json, b.json, ./a.json]\n")
	c, err := ReadReview(main)
	if err != nil || len(c.Hosts) != 1 || c.Hosts[0].Items[0].Delay != "5s" || len(c.Files) != 3 || c.Files[a] != digest([]byte(first)) {
		t.Fatal(c, err)
	}
	file("a.json", first+" ")
	if err := c.Unchanged(); err == nil {
		t.Fatal("updated import digest was accepted")
	}

	big := file("big.yaml", "")
	if err := os.Truncate(big, maxSourceFileBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSourceFile(big); err == nil {
		t.Fatal("accepted oversized source")
	}
}

func TestYAMLExpansionLimitsAtImportBoundaries(t *testing.T) {
	// A cycle crossing a custom unmarshaler must fail before starting Decode.
	localCycle := "hosts:\n- host: h\n  items:\n  - &rule\n    key: r\n    discovery:\n      item_prototypes: [*rule]\n"
	exportCycle := "zabbix_export:\n  version: '7.4'\n  hosts:\n  - host: h\n    discovery_rules:\n    - &rule {key: r, item_prototypes: [*rule]}\n"
	var dag strings.Builder
	dag.WriteString("d0: &d0 [leaf]\n")
	for level := 1; level <= 25; level++ {
		fmt.Fprintf(&dag, "d%d: &d%d [*d%d, *d%d]\n", level, level, level-1, level-1)
	}
	for _, tc := range []struct {
		name, body, message string
		local               bool
	}{
		{"local cycle", localCycle, "cyclic YAML", true},
		{"export cycle", exportCycle, "cyclic YAML", false},
		{"local alias DAG", dag.String(), "expanded nodes", true},
		{"export alias DAG", "zabbix_export: {version: '7.4'}\n" + dag.String(), "expanded nodes", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.local {
				path := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
					t.Fatal(err)
				}
				_, err = ReadReview(path)
			} else {
				_, err = decodeExport([]byte(tc.body))
			}
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("wanted %q, got %v", tc.message, err)
			}
		})
	}
}

func TestJSONExportFastPathKeepsSyntaxAndComplexityChecks(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"zabbix_export":{"version":"7.4","version":"7.0"}}`, "duplicate JSON export field"},
		{`{"zabbix_export":{"version":"7.4","description":` + strings.Repeat("[", 66) + "0" + strings.Repeat("]", 66) + "}}", "maximum nesting"},
		{`{"zabbix_export":{"version":"7.4","description":[` + strings.Repeat("0,", maxSourceNodes) + "0]}}", "node count"},
	} {
		if _, err := decodeExport([]byte(tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("wanted %q, got %v", tc.want, err)
		}
	}
	doc, err := decodeExport([]byte("{zabbix_export: {version: '7.4'}}"))
	if err != nil || doc.Version != "7.4" {
		t.Fatal(doc, err)
	}
}

func BenchmarkDecodeExportJSON(b *testing.B) {
	var body strings.Builder
	body.WriteString(`{"zabbix_export":{"version":"7.4","hosts":[`)
	for i := range 128 {
		if i != 0 {
			body.WriteByte(',')
		}
		fmt.Fprintf(&body, `{"host":"host-%d","items":[`, i)
		for j := range 40 {
			if j != 0 {
				body.WriteByte(',')
			}
			fmt.Fprintf(&body, `{"key":"key-%d","name":"Check","type":"ZABBIX_ACTIVE","delay":"10s","history":"7d"}`, j)
		}
		body.WriteString("]}")
	}
	body.WriteString("]}}")
	data := []byte(body.String())
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for range b.N {
		if _, err := decodeExport(data); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDirectYAMLCaptureAndFieldWalkRejectCyclicNodes(t *testing.T) {
	node := &yaml.Node{Kind: yaml.AliasNode}
	node.Alias = node
	_, captureErr := capture(node, false, &exportItem{})
	for _, err := range []error{knownFields(node, reflect.TypeFor[Item]()), captureErr} {
		if err == nil || !strings.Contains(err.Error(), "cyclic YAML") {
			t.Fatal(err)
		}
	}
}
