package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/gateway"
	"zabbix-proxy/internal/store"
)

func TestControlSocketHardening(t *testing.T) {
	ctx := t.Context()
	dir, err := os.MkdirTemp("", "zp-ctl-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := "state_dir: state\ndataway: {url: 'http://127.0.0.1:9'}\nhosts: [{host: h, allowed_ips: [127.0.0.1], items: [{key: k}]}]\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, err := gateway.New(ctx, c, db)
	if err != nil {
		t.Fatal(err)
	}

	// Symlink directory must be rejected.
	linkDir := filepath.Join(dir, "state-link")
	if err := os.Symlink(stateDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if stop, err := serveControl(g, linkDir); err == nil {
		stop()
		t.Fatal("expected symlink control socket directory to be rejected")
	}

	// Pre-existing non-socket file at control.sock must be rejected.
	sockPath := filepath.Join(stateDir, "control.sock")
	if err := os.WriteFile(sockPath, []byte("not-a-socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if stop, err := serveControl(g, stateDir); err == nil {
		stop()
		t.Fatal("expected non-socket control.sock to be rejected")
	}
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}

	// Loose 0755 directory must be tightened to 0700 and socket created as 0600.
	if err := os.Chmod(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	stop, err := serveControl(g, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	dirInfo, err := os.Lstat(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("expected state_dir permissions 0700, got %04o", dirInfo.Mode().Perm())
	}
	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if sockInfo.Mode().Perm() != 0600 {
		t.Fatalf("expected control.sock permissions 0600, got %04o", sockInfo.Mode().Perm())
	}

	var status map[string]any
	handled, err := callControl(ctx, stateDir, "status", nil, &status)
	if !handled || err != nil {
		t.Fatalf("expected same-UID control call to succeed: handled=%v err=%v", handled, err)
	}

	if runtime.GOOS == "linux" {
		rawLn, err := net.Listen("unix", filepath.Join(dir, "peer.sock"))
		if err != nil {
			t.Fatal(err)
		}
		defer rawLn.Close()
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := rawLn.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		client, err := net.Dial("unix", filepath.Join(dir, "peer.sock"))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		serverConn := <-accepted
		defer serverConn.Close()
		uid := uint32(os.Geteuid())
		if err := verifyControlPeer(serverConn, uid); err != nil {
			t.Fatalf("expected matching UID %d to be accepted: %v", uid, err)
		}
		if err := verifyControlPeer(serverConn, uid+1); err == nil {
			t.Fatalf("expected mismatched UID %d to be rejected", uid+1)
		}
	}
}
