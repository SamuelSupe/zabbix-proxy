package assessment

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
)

func TestSC2_SafeValueRedactsHostAddressTransformedSecretAndPSKIdentity(t *testing.T) {
	// 1. Host with AgentInterface whose address transforms a secret macro (so literal scrub cannot catch it).
	t.Setenv("ZBX_SC2_EP", "UPPER-SECRET-OLD")
	c := &config.Config{
		SecretMacros: map[string]config.SecretReference{
			"{$EP}": {Env: "ZBX_SC2_EP"},
		},
		Hosts: []config.Host{{
			Name:            "h1",
			Allowed:         []string{"127.0.0.1"},
			AgentInterfaces: []config.AgentInterface{{ID: "a1", Address: `{{$EP}.lowercase()}:10050`}},
			Items:           []config.Item{{Key: "agent.ping", Mode: "passive", ValueType: "uint", Delay: "30s"}},
		}},
	}
	before := PrepareConfig(context.Background(), c)
	if err := before.Error(); err != nil {
		t.Fatal(before.Report.Diagnostics)
	}
	before.Snapshot.Revision = 1

	t.Setenv("ZBX_SC2_EP", "UPPER-SECRET-NEW")
	after := PrepareConfig(context.Background(), c, before.Snapshot)
	if err := after.Error(); err != nil {
		t.Fatal(after.Report.Diagnostics)
	}
	preview := BuildPreview(after, before.Snapshot, c, "test")
	raw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, forbidden := range []string{"upper-secret-old", "upper-secret-new", "UPPER-SECRET-OLD", "UPPER-SECRET-NEW"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("preview leaked transformed secret %q: %s", forbidden, body)
		}
	}

	// 2. Host.PSKIdentity must stay redacted in Diff().
	a := &config.Snapshot{Hosts: []config.Host{{Name: "h1", Transport: "psk", PSKIdentity: "secret-psk-id-old", PSKFile: "/tmp/a.psk"}}}
	b := &config.Snapshot{Hosts: []config.Host{{Name: "h1", Transport: "psk", PSKIdentity: "secret-psk-id-new", PSKFile: "/tmp/a.psk"}}}
	changes := Diff(a, b)
	diffRaw, err := json.Marshal(changes)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diffRaw), "secret-psk-id-") {
		t.Fatalf("Diff exposed Host.PSKIdentity: %s", string(diffRaw))
	}
	foundPSKID := false
	for _, ch := range changes {
		for _, f := range ch.Fields {
			if f.Field == "psk_identity" {
				foundPSKID = true
				if f.Before != "<redacted>" || f.After != "<redacted>" {
					t.Fatalf("expected psk_identity redacted, got %+v", f)
				}
			}
		}
	}
	if !foundPSKID {
		t.Fatalf("expected psk_identity field change in Diff: %+v", changes)
	}
}

func TestSC3_BuildPreviewDoesNotFallBackToStaleBootZabbixForward(t *testing.T) {
	boot := &config.Config{
		Dataway:       config.Dataway{URL: "http://127.0.0.1:8080", Batch: 500},
		ZabbixForward: &config.ZabbixForward{Enabled: true, Address: "192.168.1.10:10051"},
		Hosts: []config.Host{{
			Name:    "app-01",
			Allowed: []string{"127.0.0.1/32"},
			Items:   []config.Item{{Key: "agent.ping", ValueType: "uint", Delay: "10s"}},
		}},
	}
	noFwd := &config.Config{
		Dataway: config.Dataway{URL: "http://127.0.0.1:8080", Batch: 500},
		Hosts:   boot.Hosts,
	}
	// Active snapshot already hot-reloaded to remove zabbix_forward (current.ZabbixForward == nil).
	currentCand := PrepareConfig(context.Background(), noFwd)
	if err := currentCand.Error(); err != nil {
		t.Fatal(currentCand.Report.Diagnostics)
	}
	currentCand.Snapshot.Revision = 2

	nextCand := PrepareConfig(context.Background(), noFwd, currentCand.Snapshot)
	if err := nextCand.Error(); err != nil {
		t.Fatal(nextCand.Report.Diagnostics)
	}
	preview := BuildPreview(nextCand, currentCand.Snapshot, boot, "active WAL snapshot")
	for _, ch := range preview.Changes {
		if ch.Kind == "service" && ch.Object == "zabbix_forward" {
			t.Fatalf("phantom zabbix_forward change from stale boot config: %+v", ch)
		}
	}
}

func TestSC7_ZabbixForwardDiffNoSpuriousFieldsAndDetectsDisabledEdits(t *testing.T) {
	// 1. Enabling from nil with defaults emits only enabled and address (no nil->"" or nil->default noise).
	ch := zabbixForwardChange(nil, &config.ZabbixForward{Enabled: true, Address: "192.168.1.20:10051"})
	if ch == nil {
		t.Fatal("expected zabbix_forward change")
	}
	if len(ch.Fields) != 2 {
		t.Fatalf("expected only enabled and address changes, got: %+v", ch.Fields)
	}
	if ch.Fields[0].Field != "enabled" || ch.Fields[0].Before != false || ch.Fields[0].After != true {
		t.Fatalf("unexpected enabled diff: %+v", ch.Fields[0])
	}
	if ch.Fields[1].Field != "address" || ch.Fields[1].Before != "" || ch.Fields[1].After != "192.168.1.20:10051" {
		t.Fatalf("unexpected address diff: %+v", ch.Fields[1])
	}

	// 2. Switching between nil and empty Hosts slice produces no diff.
	if ch := zabbixForwardChange(
		&config.ZabbixForward{Enabled: true, Address: "192.168.1.20:10051", Hosts: nil},
		&config.ZabbixForward{Enabled: true, Address: "192.168.1.20:10051", Hosts: []string{}},
	); ch != nil {
		t.Fatalf("expected nil vs empty Hosts to produce no diff, got %+v", ch)
	}

	// 3. Editing non-default fields while disabled with empty address/psk/hosts is detected.
	ch = zabbixForwardChange(
		&config.ZabbixForward{Enabled: false, TLSMode: "cert", Workers: 16},
		&config.ZabbixForward{Enabled: false, TLSMode: "unencrypted", Workers: 4},
	)
	if ch == nil {
		t.Fatal("expected diff for disabled zabbix_forward parameter edits")
	}
	fields := map[string]FieldChange{}
	for _, f := range ch.Fields {
		fields[f.Field] = f
	}
	if fields["workers"].Before != 16 || fields["workers"].After != 4 || fields["tls_mode"].Before != "cert" || fields["tls_mode"].After != "unencrypted" {
		t.Fatalf("unexpected disabled edit fields: %+v", ch.Fields)
	}
}
