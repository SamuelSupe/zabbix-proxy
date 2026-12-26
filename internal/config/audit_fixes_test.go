package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSC1_CredentialFilePathMacroTraversalAndLLDBlocked(t *testing.T) {
	base := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.secret")
	if err := os.WriteFile(outsideFile, []byte("top-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	credsDir := filepath.Join(base, "creds")
	if err := os.MkdirAll(credsDir, 0700); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(credsDir, "good.secret")
	if err := os.WriteFile(insideFile, []byte("public\n"), 0600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(credsDir, "escape.link")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(credsDir, "dangling.link")
	if err := os.Symlink(filepath.Join(outsideDir, "not-yet-created"), danglingLink); err != nil {
		t.Fatal(err)
	}
	insideLink := filepath.Join(credsDir, "inside.link")
	if err := os.Symlink(insideFile, insideLink); err != nil {
		t.Fatal(err)
	}

	// Valid macro-expanded paths strictly within base must succeed (relative, absolute, internal symlink).
	for _, tc := range []struct {
		name  string
		macro string
		tmpl  string
	}{
		{"relative inside base", "good.secret", "creds/{$F}"},
		{"absolute inside base", insideFile, "{$F}"},
		{"internal symlink", "inside.link", "creds/{$F}"},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			h := Host{
				Name:   "sw",
				Macros: map[string]string{"{$F}": tc.macro},
				SNMPInterfaces: []SNMPInterface{{
					ID:            "s1",
					Address:       "127.0.0.1:161",
					Version:       "2c",
					CommunityFile: tc.tmpl,
				}},
			}
			if err := ExpandSNMP(&h, base); err != nil {
				t.Fatalf("expected valid path inside base to succeed: %v", err)
			}
		})
	}

	// Macro-expanded paths escaping base via .., absolute path, symlink, dangling symlink, or NUL must fail.
	for _, tc := range []struct {
		name  string
		macro string
		tmpl  string
	}{
		{"parent traversal", "../../etc/passwd", "creds/{$F}"},
		{"absolute outside base", outsideFile, "{$F}"},
		{"symlink escape", "escape.link", "creds/{$F}"},
		{"dangling symlink", "dangling.link", "creds/{$F}"},
		{"nul byte", "good\x00.secret", "creds/{$F}"},
		{"lld macro in community_file", "", "creds/{#DEV}.secret"},
	} {
		t.Run("reject-snmp/"+tc.name, func(t *testing.T) {
			h := Host{
				Name:   "sw",
				Macros: map[string]string{"{$F}": tc.macro},
				SNMPInterfaces: []SNMPInterface{{
					ID:            "s1",
					Address:       "127.0.0.1:161",
					Version:       "2c",
					CommunityFile: tc.tmpl,
				}},
			}
			if err := ExpandSNMP(&h, base); err == nil {
				t.Fatalf("expected %s to be rejected, got resolved path %q", tc.name, h.SNMPInterfaces[0].CommunityFile)
			}
		})
	}

	// {HOST.HOST} traversal and empty-base absolute path injection must also be blocked.
	t.Run("reject-snmp/host-macro-traversal", func(t *testing.T) {
		h := Host{
			Name: "../../etc/passwd",
			SNMPInterfaces: []SNMPInterface{{
				ID:            "s1",
				Address:       "127.0.0.1:161",
				Version:       "2c",
				CommunityFile: "creds/{HOST.HOST}",
			}},
		}
		if err := ExpandSNMP(&h, base); err == nil {
			t.Fatalf("expected {HOST.HOST} traversal to be rejected, got %q", h.SNMPInterfaces[0].CommunityFile)
		}
	})
	t.Run("reject-snmp/empty-base-absolute-macro", func(t *testing.T) {
		h := Host{
			Name:   "sw",
			Macros: map[string]string{"{$F}": outsideFile},
			SNMPInterfaces: []SNMPInterface{{
				ID:            "s1",
				Address:       "127.0.0.1:161",
				Version:       "2c",
				CommunityFile: "{$F}",
			}},
		}
		if err := ExpandSNMP(&h, ""); err == nil {
			t.Fatalf("expected absolute macro path with empty base to be rejected, got %q", h.SNMPInterfaces[0].CommunityFile)
		}
	})

	// LLD macros in host prototype credential files (PSKFile and SNMP *_file) must be rejected at compile and instantiation time.
	for _, tc := range []struct {
		name  string
		proto Host
	}{
		{
			name: "prototype psk_file",
			proto: Host{
				Name:        "child-{#ID}",
				Transport:   "psk",
				PSKIdentity: "id",
				PSKFile:     "creds/{#ID}.psk",
			},
		},
		{
			name: "prototype community_file",
			proto: Host{
				Name: "child-{#ID}",
				SNMPInterfaces: []SNMPInterface{{
					ID:            "s1",
					Address:       "127.0.0.1:161",
					Version:       "2c",
					CommunityFile: "creds/{#ID}.comm",
				}},
			},
		},
		{
			name: "prototype auth_passphrase_file",
			proto: Host{
				Name: "child-{#ID}",
				SNMPInterfaces: []SNMPInterface{{
					ID:                 "s1",
					Address:            "127.0.0.1:161",
					Version:            "3",
					SecurityName:       "u",
					SecurityLevel:      "authNoPriv",
					AuthProtocol:       "SHA256",
					AuthPassphraseFile: "creds/{#ID}.auth",
				}},
			},
		},
		{
			name: "prototype priv_passphrase_file",
			proto: Host{
				Name: "child-{#ID}",
				SNMPInterfaces: []SNMPInterface{{
					ID:                 "s1",
					Address:            "127.0.0.1:161",
					Version:            "3",
					SecurityName:       "u",
					SecurityLevel:      "authPriv",
					AuthProtocol:       "SHA256",
					AuthPassphrase:     "authpass123",
					PrivProtocol:       "AES128",
					PrivPassphraseFile: "creds/{#ID}.priv",
				}},
			},
		},
	} {
		t.Run("reject-lld/"+tc.name, func(t *testing.T) {
			hp := HostPrototype{
				ID:               "hp1",
				Host:             tc.proto,
				CustomInterfaces: true,
				Base:             base,
			}
			if _, err := InstantiateHost(hp, map[string]string{"{#ID}": "../../../../etc/passwd"}); err == nil {
				t.Fatalf("InstantiateHost accepted LLD macro in %s", tc.name)
			}
			// Compile-time check via prepareHostPrototypes as well (SNMP interfaces).
			if len(tc.proto.SNMPInterfaces) > 0 {
				cfg := &Config{
					Base: base,
					Hosts: []Host{{
						Name:    "owner",
						Allowed: []string{"127.0.0.1"},
						Items: []Item{{
							Key:       "lld",
							Mode:      "active",
							ValueType: "text",
							Discovery: &Discovery{
								Lifetime: "1d",
								Hosts:    []HostPrototype{hp},
							},
						}},
					}},
				}
				if _, err := cfg.Compile(); err == nil {
					t.Fatalf("Compile accepted LLD macro in %s", tc.name)
				}
			}
		})
	}
}

func TestSC4_ReferenceRebindAndExportOwnershipIgnoreKeyPathsAndFreeText(t *testing.T) {
	// 1. Template expansion: template named "data" with filesystem key /data/db must NOT corrupt key param or free-text EventName.
	cfg := &Config{
		Templates: []Template{{
			Name: "data",
			Items: []Item{{
				Key:       "vfs.fs.size[/data/db,pfree]",
				Mode:      "active",
				ValueType: "float",
			}},
			Triggers: []Trigger{{
				ID:         "disk-low",
				Name:       "Low disk on /data/db",
				EventName:  "Mount /data/ full ({?last(/data/vfs.fs.size[/data/db,pfree])})",
				Expression: "last(/data/vfs.fs.size[/data/db,pfree])<10",
			}},
		}},
		Hosts: []Host{{
			Name:      "db-01",
			Allowed:   []string{"127.0.0.1"},
			Templates: []string{"data"},
		}},
	}
	snap, err := cfg.Compile()
	if err != nil {
		t.Fatal(err)
	}
	tr := snap.Hosts[0].Triggers[0]
	wantExpr := "last(/db-01/vfs.fs.size[/data/db,pfree])<10"
	wantEvent := "Mount /data/ full ({?last(/db-01/vfs.fs.size[/data/db,pfree])})"
	if tr.Expression != wantExpr {
		t.Fatalf("expression corrupted: got %q, want %q", tr.Expression, wantExpr)
	}
	if tr.EventName != wantEvent {
		t.Fatalf("event_name corrupted: got %q, want %q", tr.EventName, wantEvent)
	}

	// 2. Host rename: renaming "var" -> "var-02" must NOT corrupt unrelated host's /var/log item key.
	hosts := []Host{
		{
			Name: "web01",
			Triggers: []Trigger{{
				ID:         "t1",
				Expression: "last(/web01/vfs.fs.size[/var/log,pfree])<10 and last(/var/system.uptime)>0",
			}},
		},
	}
	RebindHostReferences(hosts, map[string]string{"var": "var-02"})
	wantRenamed := "last(/web01/vfs.fs.size[/var/log,pfree])<10 and last(/var-02/system.uptime)>0"
	if hosts[0].Triggers[0].Expression != wantRenamed {
		t.Fatalf("RebindHostReferences corrupted key path: got %q, want %q", hosts[0].Triggers[0].Expression, wantRenamed)
	}

	// 3. Export import: top-level trigger referencing /web01/vfs.fs.size[/var/log,pfree] must attach to web01, not host "var".
	imported := &Config{}
	exportJSON := `{
		"zabbix_export": {
			"version": "7.4",
			"hosts": [
				{"host": "var", "items": [{"key": "agent.ping", "type": "ZABBIX_ACTIVE"}]},
				{"host": "web01", "items": [{"key": "vfs.fs.size[/var/log,pfree]", "type": "ZABBIX_ACTIVE"}]}
			],
			"triggers": [
				{"name": "Log fs low", "expression": "last(/web01/vfs.fs.size[/var/log,pfree])<10"}
			]
		}
	}`
	if err := imported.ImportBytes([]byte(exportJSON)); err != nil {
		t.Fatal(err)
	}
	var varTriggers, webTriggers int
	for _, h := range imported.Hosts {
		switch h.Name {
		case "var":
			varTriggers = len(h.Triggers)
		case "web01":
			webTriggers = len(h.Triggers)
		}
	}
	if varTriggers != 0 || webTriggers != 1 {
		t.Fatalf("trigger attached to wrong host: var=%d web01=%d", varTriggers, webTriggers)
	}
}

func TestSC5_XMLContainerRejectsUnexpectedSiblingElements(t *testing.T) {
	cases := []struct {
		name string
		xml  string
	}{
		{
			name: "unexpected sibling inside items",
			xml:  `<zabbix_export><version>7.4</version><hosts><host><host>h</host><items><item><key>k</key><type>ZABBIX_ACTIVE</type></item><future_field>oops</future_field></items></host></hosts></zabbix_export>`,
		},
		{
			name: "unexpected child tag inside groups",
			xml:  `<zabbix_export><version>7.4</version><hosts><host><host>h</host><groups><host_group><name>Linux</name></host_group></groups></host></hosts></zabbix_export>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{}
			err := c.ImportBytes([]byte(tc.xml))
			if err == nil || !strings.Contains(err.Error(), "unexpected element") {
				t.Fatalf("expected unexpected element error, got: %v", err)
			}
			issues := ReviewImportBytes("export.xml", []byte(tc.xml))
			if len(issues) == 0 {
				t.Fatal("ReviewImportBytes silently ignored unexpected XML container child")
			}
		})
	}
}

func TestSC7_ZabbixForwardNormalizeEmptyHosts(t *testing.T) {
	f := &ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", Hosts: []string{}}
	f.Normalize()
	if f.Hosts != nil {
		t.Fatalf("expected empty Hosts to normalize to nil, got %#v", f.Hosts)
	}
	cloned := CloneZabbixForward(&ZabbixForward{Hosts: []string{}})
	if cloned.Hosts != nil {
		t.Fatalf("expected CloneZabbixForward to normalize empty Hosts to nil, got %#v", cloned.Hosts)
	}
}

func TestSC9_GlobalRegexCaseInsensitiveDelimiterAndPCRE2OptionVerbs(t *testing.T) {
	insensitive := false
	groups := map[string][]RegularExpression{
		"UpperDelim": {{
			Expression:    "appleAbanana",
			Type:          1,
			Delimiter:     "A",
			CaseSensitive: &insensitive,
		}},
		"PCRE2VerbTrue": {{
			Expression:    "(*CRLF)foo",
			Type:          3,
			CaseSensitive: &insensitive,
		}},
		"PCRE2VerbFalse": {{
			Expression:    "(*UTF)forbidden",
			Type:          4,
			CaseSensitive: &insensitive,
		}},
	}
	if err := ValidateRegularExpressions(groups); err != nil {
		t.Fatalf("ValidateRegularExpressions failed on valid patterns: %v", err)
	}
	// Type 1: must split on uppercase 'A' BEFORE lowercasing, producing ["apple", "banana"].
	if ok, err := MatchRegularExpression(groups, "@UpperDelim", "BANANA", false); err != nil || !ok {
		t.Fatalf("expected BANANA to match @UpperDelim: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchRegularExpression(groups, "@UpperDelim", "pple", false); err != nil || ok {
		t.Fatalf("expected pple NOT to match @UpperDelim (delimiter lowercasing bug): ok=%v err=%v", ok, err)
	}
	// Type 3 & 4 with PCRE2 start-of-pattern option verbs + case-insensitive matching.
	if ok, err := MatchRegularExpression(groups, "@PCRE2VerbTrue", "FOO", false); err != nil || !ok {
		t.Fatalf("expected FOO to match @PCRE2VerbTrue: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchRegularExpression(groups, "@PCRE2VerbFalse", "FORBIDDEN", false); err != nil || ok {
		t.Fatalf("expected FORBIDDEN to be rejected by @PCRE2VerbFalse: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchRegularExpression(nil, "(*UTF)hello", "HELLO", true); err != nil || !ok {
		t.Fatalf("expected direct (*UTF) pattern to match case-insensitively: ok=%v err=%v", ok, err)
	}
}

func TestSC10_DiscoveryLifetimesRejectsInvalidDisableVsDelete(t *testing.T) {
	invalid := []Discovery{
		{LifetimeType: "IMMEDIATELY", EnabledLifetimeType: "AFTER", EnabledLifetime: "1h"},
		{LifetimeType: "IMMEDIATELY", EnabledLifetimeType: "AFTER", EnabledLifetime: "0"},
		{LifetimeType: "AFTER", Lifetime: "0", EnabledLifetimeType: "AFTER", EnabledLifetime: "1h"},
		{LifetimeType: "AFTER", Lifetime: "0", EnabledLifetimeType: "AFTER", EnabledLifetime: "0"},
		{LifetimeType: "AFTER", Lifetime: "10s", EnabledLifetimeType: "AFTER", EnabledLifetime: "10s"},
	}
	for i, d := range invalid {
		rule := Item{SemanticsVersion: "7.4", Discovery: &d}
		if _, _, err := DiscoveryLifetimes(rule); err == nil {
			t.Errorf("case %d: expected error for %+v", i, d)
		}
	}
	valid := []Discovery{
		{LifetimeType: "IMMEDIATELY"},
		{LifetimeType: "IMMEDIATELY", EnabledLifetimeType: "NEVER"},
		{LifetimeType: "NEVER", EnabledLifetimeType: "AFTER", EnabledLifetime: "1h"},
		{LifetimeType: "AFTER", Lifetime: "0", EnabledLifetimeType: "IMMEDIATELY"},
		{LifetimeType: "AFTER", Lifetime: "10s", EnabledLifetimeType: "AFTER", EnabledLifetime: "5s"},
	}
	for i, d := range valid {
		rule := Item{SemanticsVersion: "7.4", Discovery: &d}
		if _, _, err := DiscoveryLifetimes(rule); err != nil {
			t.Errorf("valid case %d (%+v): unexpected error: %v", i, d, err)
		}
	}
}

func TestSC11_SNMPTrapsEngineIDAcceptsUppercase0XPrefix(t *testing.T) {
	if err := (SNMPTraps{EngineID: "0X80000000040102030405"}).Validate(); err != nil {
		t.Fatalf("expected uppercase 0X engine_id to validate: %v", err)
	}
	if err := (SNMPTraps{EngineID: "0x80000000040102030405"}).Validate(); err != nil {
		t.Fatalf("expected lowercase 0x engine_id to validate: %v", err)
	}
}
