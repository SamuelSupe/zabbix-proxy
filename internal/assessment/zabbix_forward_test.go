package assessment

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestZabbixForwardPreviewIsHotReloadableAndRedactsPSKFile(t *testing.T) {
	dir := t.TempDir()
	psk := filepath.Join(dir, "forward.psk")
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
      - key: agent.ping
        value_type: uint
        delay: 10s
`
	nextYAML := baseYAML + `
zabbix_forward:
  enabled: true
  address: 192.168.1.20:10051
  tls_mode: psk
  psk_identity: proxy-fwd
  psk_file: forward.psk
`
	basePath := filepath.Join(dir, "base.yaml")
	nextPath := filepath.Join(dir, "next.yaml")
	if err := os.WriteFile(basePath, []byte(baseYAML), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nextPath, []byte(nextYAML), 0600); err != nil {
		t.Fatal(err)
	}
	base := Prepare(context.Background(), basePath)
	if err := base.Error(); err != nil {
		t.Fatal(err)
	}
	next := Prepare(context.Background(), nextPath, base.Snapshot)
	if err := next.Error(); err != nil {
		t.Fatal(err)
	}
	if base.Report.CandidateHash == next.Report.CandidateHash {
		t.Fatal("expected CandidateHash to change when zabbix_forward is enabled")
	}
	preview := BuildPreview(next, base.Snapshot, base.Local, "active WAL snapshot")
	if !preview.CanHotReload || len(preview.RestartRequired) != 0 {
		t.Fatalf("expected hot-reloadable preview, got can_hot_reload=%v restart=%v", preview.CanHotReload, preview.RestartRequired)
	}
	var found *Change
	for i := range preview.Changes {
		if preview.Changes[i].Kind == "service" && preview.Changes[i].Object == "zabbix_forward" {
			found = &preview.Changes[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected service/zabbix_forward change in preview, got %#v", preview.Changes)
	}
	var sawEnabled, sawAddress, sawPSKFile bool
	for _, f := range found.Fields {
		switch f.Field {
		case "enabled":
			sawEnabled = f.Before == false && f.After == true
		case "address":
			sawAddress = f.After == "192.168.1.20:10051"
		case "psk_file":
			sawPSKFile = f.After == "<redacted>"
		}
	}
	if !sawEnabled || !sawAddress || !sawPSKFile {
		t.Fatalf("unexpected zabbix_forward field changes: %#v", found.Fields)
	}
}
