package store

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
)

func TestSC6_SNMPReachabilityStateKeyHashesCredentials(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const commSecret = "snmp-v2c-super-secret-community"
	const authSecret = "snmp-v3-auth-secret-passphrase"
	const privSecret = "snmp-v3-priv-secret-passphrase"

	snap := &config.Snapshot{
		Hash: "snmp-sec-1",
		Hosts: []config.Host{{
			Name: "sw1",
			SNMPInterfaces: []config.SNMPInterface{
				{ID: "v2", Address: "192.0.2.10:161", Version: "2c", Community: commSecret},
				{ID: "v3", Address: "192.0.2.11:161", Version: "3", SecurityName: "admin", SecurityLevel: "authPriv", AuthProtocol: "SHA256", AuthPassphrase: authSecret, PrivProtocol: "AES128", PrivPassphrase: privSecret},
			},
			Items: []config.Item{
				{Key: "sysUpTime.v2", Mode: "snmp", SNMPInterface: "v2", ValueType: "uint"},
				{Key: "sysUpTime.v3", Mode: "snmp", SNMPInterface: "v3", ValueType: "uint"},
			},
		}},
	}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for _, it := range snap.Hosts[0].Items {
		if _, _, err := s.AcceptSNMP(ctx, snap, "sw1", it.ID, nil, true, 1700000000); err != nil {
			t.Fatal(err)
		}
	}

	s.mu.Lock()
	reachKeys := 0
	for k := range s.data.State {
		if strings.HasPrefix(k, "snmp:reachability:") {
			reachKeys++
			for _, secret := range []string{commSecret, authSecret, privSecret} {
				if strings.Contains(k, secret) {
					s.mu.Unlock()
					t.Fatalf("snmp:reachability state key leaked plaintext credential %q: %q", secret, k)
				}
			}
		}
	}
	s.mu.Unlock()
	if reachKeys != 2 {
		t.Fatalf("expected 2 snmp:reachability keys, got %d", reachKeys)
	}

	// Rotating a credential must still change the endpoint hash and advance the interface epoch.
	oldEpoch := snap.SNMPInterfaceEpochs["sw1"]["v2"]
	snap2 := &config.Snapshot{
		Hash: "snmp-sec-2",
		Hosts: []config.Host{{
			Name: "sw1",
			SNMPInterfaces: []config.SNMPInterface{
				{ID: "v2", Address: "192.0.2.10:161", Version: "2c", Community: "rotated-community"},
				{ID: "v3", Address: "192.0.2.11:161", Version: "3", SecurityName: "admin", SecurityLevel: "authPriv", AuthProtocol: "SHA256", AuthPassphrase: authSecret, PrivProtocol: "AES128", PrivPassphrase: privSecret},
			},
			Items: []config.Item{
				{Key: "sysUpTime.v2", Mode: "snmp", SNMPInterface: "v2", ValueType: "uint"},
				{Key: "sysUpTime.v3", Mode: "snmp", SNMPInterface: "v3", ValueType: "uint"},
			},
		}},
	}
	if err := s.Apply(ctx, snap2); err != nil {
		t.Fatal(err)
	}
	if snap2.SNMPInterfaceEpochs["sw1"]["v2"] == oldEpoch {
		t.Fatal("credential rotation did not advance SNMP interface epoch")
	}
	if snap2.SNMPInterfaceEpochs["sw1"]["v3"] != snap.SNMPInterfaceEpochs["sw1"]["v3"] {
		t.Fatal("unchanged SNMPv3 interface unexpectedly changed epoch")
	}
}

func TestSC7_ApplyNormalizesZabbixForwardEmptyHostsAndDefaultDisabled(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := &config.Snapshot{
		Hash:  "same-rules",
		Hosts: []config.Host{{Name: "h1", Items: []config.Item{{Key: "k", Mode: "active", ValueType: "uint"}}}},
	}
	if err := s.Apply(ctx, base); err != nil {
		t.Fatal(err)
	}
	rev1 := base.Revision

	// Applying a default-disabled ZabbixForward over nil with identical hash must not advance revision.
	defDisabled := *base
	defDisabled.ZabbixForward = &config.ZabbixForward{Enabled: false, Hosts: []string{}}
	if err := s.Apply(ctx, &defDisabled); err != nil {
		t.Fatal(err)
	}
	if defDisabled.Revision != rev1 {
		t.Fatalf("default-disabled ZabbixForward bumped revision from %d to %d", rev1, defDisabled.Revision)
	}

	// Enabling forwarding bumps revision.
	enabled := *base
	enabled.ZabbixForward = &config.ZabbixForward{Enabled: true, Address: "192.168.1.10:10051", Hosts: nil}
	if err := s.Apply(ctx, &enabled); err != nil {
		t.Fatal(err)
	}
	rev2 := enabled.Revision
	if rev2 != rev1+1 {
		t.Fatalf("expected revision %d, got %d", rev1+1, rev2)
	}

	// Switching Hosts: nil -> []string{} must not bump revision.
	emptyHosts := *base
	emptyHosts.ZabbixForward = &config.ZabbixForward{Enabled: true, Address: "192.168.1.10:10051", Hosts: []string{}}
	if err := s.Apply(ctx, &emptyHosts); err != nil {
		t.Fatal(err)
	}
	if emptyHosts.Revision != rev2 {
		t.Fatalf("nil vs empty Hosts bumped revision from %d to %d", rev2, emptyHosts.Revision)
	}
}

func TestSC8_RecoverRejectsUnknownCheckpointChannelAndOutboxCategory(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*diskState)
	}{
		{
			name: "unknown channel sequence key",
			mutate: func(d *diskState) {
				d.ChannelSequences = map[string]uint64{"future_channel": 1}
			},
		},
		{
			name: "unknown outbox category",
			mutate: func(d *diskState) {
				d.Outbox[1] = delivery{Category: "future_channel"}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir, 100)
			if err != nil {
				t.Fatal(err)
			}
			s.Close()

			d := emptyState()
			d.Sequence = 0
			tc.mutate(&d)
			body, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			buf.Write(frame(0, body))
			if err := os.WriteFile(filepath.Join(dir, "checkpoint"), buf.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}

			reopened, err := Open(dir, 100)
			if reopened != nil {
				reopened.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "invalid checkpoint state") {
				t.Fatalf("expected invalid checkpoint state error, got: %v", err)
			}
		})
	}
}
