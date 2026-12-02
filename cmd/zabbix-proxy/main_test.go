package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/gateway"

	"zabbix-proxy/internal/store"
)

func TestStartupWaitsForTransientOfflineManagementLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	holder, err := store.Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	type result struct {
		s   *store.Store
		err error
	}
	done := make(chan result, 1)
	go func() { s, err := openRunStore(ctx, path, 100); done <- result{s, err} }()
	select {
	case got := <-done:
		if got.s != nil {
			got.s.Close()
		}
		t.Fatal("startup failed or acquired an owned lock", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	holder.Close()
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.s.Close()
	if _, err := got.s.Status(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestStartupLockWaitHonorsCancellationWithoutTakingOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	holder, err := store.Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if s, err := openRunStore(ctx, path, 100); !errors.Is(err, context.DeadlineExceeded) || s != nil {
		if s != nil {
			s.Close()
		}
		t.Fatal(s, err)
	}
	if _, err := holder.Status(context.Background()); err != nil {
		t.Fatal("waiting caller changed existing writer", err)
	}
}

func TestStopControlCancelsAndJoinsReload(t *testing.T) {
	started := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the RPC so connection cancellation is observable at the server.
		io.Copy(io.Discard, r.Body)
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-r.Context().Done():
		case <-ctx.Done():
		}
	}))
	defer upstream.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	source := "state_dir: state\ndataway: {url: 'http://127.0.0.1:9'}\nhosts: [{host: h, allowed_ips: [127.0.0.1], items: [{key: k}]}]\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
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
	stop, err := serveControl(g, c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(stop)
	defer stop()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	source += fmt.Sprintf("zabbix_api: {url: '%s/api_jsonrpc.php', token_file: token, hosts: [h], interval: 60s}\n", upstream.URL)
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	complete := make(chan error, 1)
	go func() {
		_, err := callControl(ctx, c.StateDir, "reload-config", map[string]string{"path": path}, nil)
		complete <- err
	}()
	select {
	case <-started:
	case err := <-complete:
		t.Fatalf("reload returned before contacting upstream: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stop()
	if !g.ConfigurationStatus(ctx).UsingLastValid {
		t.Fatal("stop returned before cancelled reload recorded its result")
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "control.sock")); !os.IsNotExist(err) {
		t.Fatal("control socket still present", err)
	}
	if err := <-complete; err == nil {
		t.Fatal("cancelled reload succeeded")
	}
}
