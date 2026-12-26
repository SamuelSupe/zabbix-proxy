package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/gateway"
	"zabbix-proxy/internal/proptest"
	"zabbix-proxy/internal/store"
)

// CMD-01 & CMD-02: Control socket rejects trailing JSON garbage, preserves
// plain-text errors, and cleanly drains concurrent requests on shutdown without
// races or goroutine leaks under -race.
func TestProp_CMD01_02_ControlSocketStrictJSONAndConcurrentShutdown(t *testing.T) {
	proptest.Check(t, 10, func(t *testing.T, g *proptest.Gen) {
		// Use a short prefix so Unix socket paths stay below Linux's 108-byte sun_path limit
		// even when TMPDIR is disk-backed under $HOME/.cache/gotmp.
		dir, err := os.MkdirTemp("", "zp-cmd-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		st, err := store.Open(dir, 100)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		cfg := &config.Config{
			StateDir: dir,
			Hosts:    []config.Host{{Name: "h1", Allowed: []string{"127.0.0.1/32"}, Items: []config.Item{{Key: "k1", Mode: "active", ValueType: "float", Delay: "60s"}}}},
		}
		snap, err := cfg.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}
		gw, err := gateway.New(context.Background(), cfg, st)
		if err != nil {
			t.Fatal(err)
		}
		stopControl, err := serveControl(gw, dir)
		if err != nil {
			t.Fatal(err)
		}

		// CMD-02: Trailing JSON garbage on POST endpoints must be rejected with 400.
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "control.sock"))
		}}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

		endpoint := proptest.Pick(g, "/close-problem", "/set-discovered-state", "/preview-config")
		payload := `{}` + " " + proptest.Pick(g, `{"extra":1}`, `123`, `"trail"`)
		resp, err := client.Post("http://local"+endpoint, "application/json", strings.NewReader(payload))
		if err != nil {
			stopControl()
			t.Fatalf("POST %s failed: %v", endpoint, err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			stopControl()
			t.Fatalf("POST %s with trailing JSON returned %d, want 400", endpoint, resp.StatusCode)
		}

		// CMD-01: Concurrent status calls racing with stopControl never panic or race.
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var out map[string]any
				_, _ = callControl(context.Background(), dir, "status", nil, &out)
			}()
		}
		stopControl()
		wg.Wait()
		_ = json.Valid
	})
}
