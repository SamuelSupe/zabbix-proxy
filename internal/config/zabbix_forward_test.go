package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestZabbixForwardValidationDefaultsAndSnapshotHashStability(t *testing.T) {
	dir := t.TempDir()
	psk := filepath.Join(dir, "fwd.psk")
	if err := os.WriteFile(psk, []byte("0123456789abcdef0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	baseYAML := `
dataway:
  url: http://127.0.0.1:8080
hosts:
  - host: app-01
    allowed_ips: [127.0.0.1/32]
    items:
      - key: system.cpu.load[all,avg1]
        value_type: float
        delay: 10s
`
	basePath := filepath.Join(dir, "base.yaml")
	if err := os.WriteFile(basePath, []byte(baseYAML), 0600); err != nil {
		t.Fatal(err)
	}
	baseCfg, err := Read(basePath)
	if err != nil {
		t.Fatal(err)
	}
	baseSnap, err := baseCfg.Compile()
	if err != nil {
		t.Fatal(err)
	}

	fwdYAML := baseYAML + `
zabbix_forward:
  enabled: true
  address: 192.168.1.10:10051
  tls_mode: psk
  psk_identity: fwd-id
  psk_file: fwd.psk
  hosts: [app-01]
`
	fwdPath := filepath.Join(dir, "fwd.yaml")
	if err := os.WriteFile(fwdPath, []byte(fwdYAML), 0600); err != nil {
		t.Fatal(err)
	}
	fwdCfg, err := Read(fwdPath)
	if err != nil {
		t.Fatal(err)
	}
	if fwdCfg.ZabbixForward == nil || !fwdCfg.ZabbixForward.Enabled {
		t.Fatalf("expected zabbix_forward enabled, got %#v", fwdCfg.ZabbixForward)
	}
	if fwdCfg.ZabbixForward.Timeout != "5s" || fwdCfg.ZabbixForward.MaxQueue != 10000 || fwdCfg.ZabbixForward.Batch != 250 || fwdCfg.ZabbixForward.Workers != 4 || !Active(fwdCfg.ZabbixForward.ForwardHeartbeat) {
		t.Fatalf("unexpected defaults: %#v", fwdCfg.ZabbixForward)
	}
	if fwdCfg.ZabbixForward.PSKFile != psk {
		t.Fatalf("expected resolved psk_file %q, got %q", psk, fwdCfg.ZabbixForward.PSKFile)
	}
	fwdSnap, err := fwdCfg.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if fwdSnap.Hash != baseSnap.Hash {
		t.Fatalf("toggling zabbix_forward changed rule Snapshot.Hash: %s != %s", fwdSnap.Hash, baseSnap.Hash)
	}
	if fwdSnap.ZabbixForward == nil || fwdSnap.ZabbixForward.Address != "192.168.1.10:10051" {
		t.Fatalf("expected Snapshot.ZabbixForward populated, got %#v", fwdSnap.ZabbixForward)
	}

	invalidCases := []struct {
		name string
		fwd  ZabbixForward
		tls  TLS
	}{
		{"missing address when enabled", ZabbixForward{Enabled: true}, TLS{}},
		{"invalid port", ZabbixForward{Enabled: true, Address: "127.0.0.1:70000"}, TLS{}},
		{"timeout too small", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", Timeout: "500ms"}, TLS{}},
		{"max_queue too small", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", MaxQueue: 50}, TLS{}},
		{"workers too large", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", Workers: 128}, TLS{}},
		{"invalid tls_mode", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", TLSMode: "invalid"}, TLS{}},
		{"psk missing file", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", TLSMode: "psk", PSKIdentity: "id"}, TLS{}},
		{"cert missing global tls", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", TLSMode: "cert"}, TLS{}},
		{"duplicate hosts", ZabbixForward{Enabled: true, Address: "127.0.0.1:10051", Hosts: []string{"a", "a"}}, TLS{}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.fwd
			if err := f.Validate(tc.tls); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}
