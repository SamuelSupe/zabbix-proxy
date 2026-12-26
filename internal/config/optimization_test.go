package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectConfigurationPreventsDuplicateItemIDOnRenameAndReuse(t *testing.T) {
	current := &Snapshot{
		Revision: 1,
		Hosts: []Host{{
			Name: "web",
			Items: []Item{
				{ID: 10, Key: "old.cpu", OriginalKey: "old.cpu", Mode: "active", ValueType: "float"},
			},
		}},
	}
	candidate := &Snapshot{
		Hosts: []Host{{
			Name: "web",
			Items: []Item{
				{Key: "new.cpu", OriginalKey: "new.cpu", PreviousKey: "old.cpu", Mode: "active", ValueType: "float"},
				{Key: "old.cpu", OriginalKey: "old.cpu", Mode: "active", ValueType: "float"},
			},
		}},
	}
	projected, _, err := ProjectConfiguration(current, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if projected.Hosts[0].Items[0].ID != 10 {
		t.Fatalf("renamed item did not keep ID 10: %+v", projected.Hosts[0].Items[0])
	}
	if projected.Hosts[0].Items[1].ID != 0 {
		t.Fatalf("new item reusing old key stole ID 10: %+v", projected.Hosts[0].Items[1])
	}
}

func TestCompileRejectsDuplicateItemSourceID(t *testing.T) {
	c := &Config{Hosts: []Host{{
		Name:    "web",
		Allowed: []string{"127.0.0.1"},
		Items: []Item{
			{Key: "a", PreviousKey: "old.key", Mode: "active", ValueType: "uint"},
			{Key: "b", PreviousKey: "old.key", Mode: "active", ValueType: "uint"},
		},
	}}}
	if _, err := c.Compile(); err == nil || !strings.Contains(err.Error(), "duplicate item source_id") {
		t.Fatalf("expected duplicate item source_id error, got %v", err)
	}
}

func TestAlignHostIdentitiesRenameOverRemovedHost(t *testing.T) {
	previous := []Host{
		{Name: "old-web", StateIdentity: "old-web"},
		{Name: "web", StateIdentity: "web"},
	}
	next := &Snapshot{
		Hash:  "v2",
		Hosts: []Host{{Name: "web", PreviousName: "old-web"}},
	}
	if err := alignHostIdentities(previous, next, 1); err != nil {
		t.Fatal(err)
	}
	if next.Hosts[0].StateIdentity != "old-web" {
		t.Fatalf("renamed host bound to removed host instead of previous_host: got %q", next.Hosts[0].StateIdentity)
	}
}

func TestSemanticProfileMixedCatalogWithLocalHostAndHostMeta(t *testing.T) {
	dir := t.TempDir()
	t6 := filepath.Join(dir, "t6.yaml")
	t7 := filepath.Join(dir, "t7.yaml")
	if err := os.WriteFile(t6, []byte(`zabbix_export:
  version: '6.0'
  templates:
  - template: T6
    items:
    - name: A
      key: a
      type: ZABBIX_ACTIVE
      value_type: UNSIGNED
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(t7, []byte(`zabbix_export:
  version: '7.0'
  templates:
  - template: T7
    items:
    - name: B
      key: b
      type: ZABBIX_ACTIVE
      value_type: UNSIGNED
`), 0600); err != nil {
		t.Fatal(err)
	}
	proxy := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(proxy, []byte(`
dataway:
  url: http://127.0.0.1:9529
  token_file: token
imports:
  - t6.yaml
  - t7.yaml
hosts:
  - host: h6
    allowed_ips: [127.0.0.1]
    templates: [T6]
  - host: h7
    allowed_ips: [127.0.0.1]
    templates: [T7]
  - host: local-only
    allowed_ips: [127.0.0.1]
    items:
      - key: ping
        value_type: uint
`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(proxy)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatalf("mixed catalog with local-only host failed: %v", err)
	}
	got := map[string]string{}
	for _, h := range snap.Hosts {
		got[h.Name] = h.SemanticsVersion
	}
	if got["h6"] != "6.0" || got["h7"] != "7.0" || got["local-only"] != "7.4" {
		t.Fatalf("unexpected semantics versions: %#v", got)
	}
}

func TestXMLImportEmptyContainersAndSignificantWhitespace(t *testing.T) {
	var c Config
	err := c.ImportBytes([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<zabbix_export>
  <version>7.0</version>
  <templates>
    <template>
      <template>T</template>
      <tags/>
      <items>
        <item>
          <name>k</name>
          <key>k</key>
          <type>ZABBIX_ACTIVE</type>
          <value_type>TEXT</value_type>
          <tags></tags>
          <triggers/>
          <preprocessing>
            <step>
              <type>STR_REPLACE</type>
              <parameters>
                <parameter> </parameter>
                <parameter>_</parameter>
              </parameters>
            </step>
          </preprocessing>
        </item>
      </items>
    </template>
  </templates>
</zabbix_export>`))
	if err != nil {
		t.Fatalf("XML import with empty containers failed: %v", err)
	}
	if len(c.Templates) != 1 || len(c.Templates[0].Items) != 1 || len(c.Templates[0].Items[0].Preprocessing) != 1 {
		t.Fatalf("unexpected parsed template: %+v", c.Templates)
	}
	params := c.Templates[0].Items[0].Preprocessing[0].Params
	if len(params) != 2 || params[0] != " " || params[1] != "_" {
		t.Fatalf("whitespace parameter was trimmed: %#v", params)
	}
}

func TestMacroSNMPCredentialPathAndContextMacroAgentAddress(t *testing.T) {
	dir := t.TempDir()
	credsDir := filepath.Join(dir, "creds")
	if err := os.MkdirAll(credsDir, 0700); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(credsDir, "comm.secret")
	if err := os.WriteFile(secretPath, []byte("mycomm\n"), 0600); err != nil {
		t.Fatal(err)
	}
	proxy := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(proxy, []byte(`
dataway:
  url: http://127.0.0.1:9529
  token_file: token
hosts:
  - host: switch
    allowed_ips: [127.0.0.1]
    macros:
      '{$COMM_FILE}': '`+secretPath+`'
      '{$AGENT_IP:"mgmt"}': '127.0.0.1'
    agent_interfaces:
      - id: main
        address: '{$AGENT_IP:"mgmt"}:10050'
    snmp_interfaces:
      - id: snmp1
        address: '127.0.0.1:161'
        community_file: '{$COMM_FILE}'
    items:
      - key: uptime
        mode: snmp
        snmp_oid: '1.3.6.1.2.1.1.3.0'
        value_type: uint
`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(proxy)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Hosts[0].SNMPInterfaces[0].CommunityFile != secretPath {
		t.Fatalf("macro-expanded absolute community_file was prefixed with base dir: %q", snap.Hosts[0].SNMPInterfaces[0].CommunityFile)
	}
	if snap.Hosts[0].AgentInterfaces[0].Address != "127.0.0.1:10050" {
		t.Fatalf("context-macro agent address failed: %q", snap.Hosts[0].AgentInterfaces[0].Address)
	}
}

func TestYAMLMergeKeyRejectsUnknownFieldsAndMalformedSecretMacroKeys(t *testing.T) {
	dir := t.TempDir()
	badMerge := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badMerge, []byte(`
hosts:
  - &base
    host: a
    unknown_field_xyz: 123
  - <<: *base
    host: b
`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(badMerge); err == nil {
		t.Fatal("unknown field inside YAML merge key was accepted")
	}

	c := &Config{
		SecretMacros: map[string]SecretReference{
			"NOT_A_MACRO": {Env: "FOO"},
		},
		Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}}},
	}
	if _, err := c.Compile(); err == nil {
		t.Fatal("malformed secret_macros key was silently ignored")
	}
}

func TestExpandPrototypeStringsMergesMultiValuedTags(t *testing.T) {
	proto := HostPrototype{
		Host: Host{
			Name:    "node-{#NAME}",
			Allowed: []string{"127.0.0.1"},
			Tags: Tags{
				"env":        {"prod"},
				"{#TAG_KEY}": {"canary"},
			},
			Items: []Item{{Key: "agent.ping", ValueType: "uint"}},
		},
	}
	h, err := InstantiateHost(proto, map[string]string{"{#NAME}": "1", "{#TAG_KEY}": "env"})
	if err != nil {
		t.Fatalf("multi-valued tag merge failed: %v", err)
	}
	if !h.Tags.Has("env", "prod") || !h.Tags.Has("env", "canary") {
		t.Fatalf("expected merged tag values, got %#v", h.Tags)
	}
}
