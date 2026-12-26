package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

type mockZabbixFrame struct {
	Raw     map[string]any
	Request string
	Host    string
	Session string
	Data    []map[string]any
}

type mockZabbixTrapper struct {
	ln       net.Listener
	tlsCfg   *native.TLSConfig
	mu       sync.Mutex
	frames   []mockZabbixFrame
	handler  func(mockZabbixFrame) map[string]any
	failLeft atomic.Int32
	wg       sync.WaitGroup
}

func startMockZabbixTrapper(t *testing.T, tlsCfg *native.TLSConfig, handler func(mockZabbixFrame) map[string]any) *mockZabbixTrapper {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mockZabbixTrapper{ln: ln, tlsCfg: tlsCfg, handler: handler}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			m.wg.Add(1)
			go func(c net.Conn) {
				defer m.wg.Done()
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				var rw io.ReadWriteCloser = c
				if m.tlsCfg != nil {
					tc := *m.tlsCfg
					tc.Deadline = time.Now().Add(5 * time.Second)
					tc.Context = context.Background()
					secure, err := native.TLS(c.(*net.TCPConn), tc, true)
					if err != nil {
						return
					}
					defer secure.Close()
					rw = secure
				}
				body, err := wire.Read(rw, 1<<20)
				if err != nil {
					return
				}
				var raw map[string]any
				if err := json.Unmarshal(body, &raw); err != nil {
					return
				}
				frame := mockZabbixFrame{
					Raw:     raw,
					Request: fmt.Sprint(raw["request"]),
				}
				if h, ok := raw["host"].(string); ok {
					frame.Host = h
				}
				if s, ok := raw["session"].(string); ok {
					frame.Session = s
				}
				if list, ok := raw["data"].([]any); ok {
					for _, elem := range list {
						if obj, ok := elem.(map[string]any); ok {
							frame.Data = append(frame.Data, obj)
						}
					}
				}
				m.mu.Lock()
				m.frames = append(m.frames, frame)
				m.mu.Unlock()
				if m.failLeft.Add(-1) >= 0 {
					return
				}
				var resp map[string]any
				if m.handler != nil {
					resp = m.handler(frame)
				}
				if resp == nil {
					switch frame.Request {
					case "agent data":
						resp = map[string]any{
							"response": "success",
							"info":     fmt.Sprintf("processed: %d; failed: 0; total: %d; seconds spent: 0.000100", len(frame.Data), len(frame.Data)),
						}
					case "active check heartbeat", "active checks":
						resp = map[string]any{"response": "success"}
					default:
						resp = map[string]any{"response": "failed", "info": "unsupported request"}
					}
				}
				_ = wire.JSON(rw, resp)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		m.wg.Wait()
	})
	return m
}

func (m *mockZabbixTrapper) addr() string { return m.ln.Addr().String() }

func (m *mockZabbixTrapper) snapshot() []mockZabbixFrame {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]mockZabbixFrame, len(m.frames))
	copy(out, m.frames)
	return out
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

func sendActiveAgentFrame(t *testing.T, addr string, req wire.Request) map[string]any {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := wire.JSON(conn, req); err != nil {
		t.Fatal(err)
	}
	body, err := wire.Read(conn, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestZabbixForwardRewritesItemIDToOriginalKeyFiltersHostObjectsDedupAndDowngradesHeartbeat(t *testing.T) {
	dir := t.TempDir()
	datawayToken := filepath.Join(dir, "dw.token")
	if err := os.WriteFile(datawayToken, []byte("test-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer dw.Close()

	mockServer := startMockZabbixTrapper(t, nil, func(f mockZabbixFrame) map[string]any {
		if f.Request == "active check heartbeat" {
			return map[string]any{"response": "failed", "info": "unsupported request"}
		}
		if f.Request == "agent data" {
			return map[string]any{
				"response": "success",
				"info":     fmt.Sprintf("processed: %d; failed: 0; total: %d; seconds spent: 0.000100", len(f.Data), len(f.Data)),
			}
		}
		return map[string]any{"response": "success"}
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	agentAddr := ln.Addr().String()
	ln.Close()
	adminLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminAddr := adminLn.Addr().String()
	adminLn.Close()

	cfgPath := filepath.Join(dir, "proxy.yaml")
	writeCfg := func(enabled bool, address string) {
		body := fmt.Sprintf(`reload_mode: auto
listen: %s
admin: %s
state_dir: %s
dataway:
  url: %s
  token_file: %s
zabbix_forward:
  enabled: %v
  address: %s
  timeout: 2s
  max_queue: 200
  batch: 10
  workers: 2
  forward_heartbeat: true
  tls_mode: unencrypted
  hosts: [web-01]
hosts:
  - host: web-01
    allowed_ips: [127.0.0.1/32]
    macros:
      "{$PORT}": "8080"
    items:
      - key: "net.tcp.service[http,,{$PORT}]"
        value_type: uint
        delay: 10s
      - key: "log[/var/log/app.log]"
        value_type: log
        delay: 10s
  - host: db-01
    allowed_ips: [127.0.0.1/32]
    items:
      - key: agent.ping
        value_type: uint
        delay: 10s
`, agentAddr, adminAddr, filepath.Join(dir, "state"), dw.URL, datawayToken, enabled, address)
		if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeCfg(true, mockServer.addr())

	c, err := config.Read(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, c.MaxPending)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(context.Background(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	waitUntil(t, 3*time.Second, func() bool {
		resp, err := http.Get("http://" + adminAddr + "/readyz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})

	snap, err := s.ActiveSnapshotView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var macroItemID, logItemID, hostObjItemID, dbItemID int64
	for _, h := range snap.Hosts {
		for _, it := range h.Items {
			if h.Name == "web-01" {
				if it.OriginalKey == "net.tcp.service[http,,{$PORT}]" {
					macroItemID = it.ID
				}
				if it.OriginalKey == "log[/var/log/app.log]" {
					logItemID = it.ID
				}
				if it.HostObjectItem {
					hostObjItemID = it.ID
				}
			}
			if h.Name == "db-01" && it.Key == "agent.ping" {
				dbItemID = it.ID
			}
		}
	}
	if macroItemID == 0 || logItemID == 0 || hostObjItemID == 0 || dbItemID == 0 {
		t.Fatalf("missing item IDs: macro=%d log=%d hostObj=%d db=%d", macroItemID, logItemID, hostObjItemID, dbItemID)
	}

	// Send Zabbix 7.0/7.4 style agent data (local itemid ONLY, no key/host inside data[]).
	v1 := "1"
	vLog := "disk error"
	vHostObj := "7.4.0"
	logSize := uint64(4096)
	mtime := int64(1700000100)
	req := wire.Request{
		Request: "agent data",
		Host:    "web-01",
		Session: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Version: "7.4.0",
		Variant: 2,
		Data: []wire.Value{
			{ID: 1, ItemID: macroItemID, Value: &v1, Clock: 1700000001, NS: 111},
			{ID: 2, ItemID: logItemID, Value: &vLog, Clock: 1700000002, NS: 222, State: 0, LastLogSize: &logSize, Mtime: &mtime, Timestamp: 1700000000, Source: "kernel", Severity: 4, EventID: 99},
			{ID: 3, ItemID: hostObjItemID, Value: &vHostObj, Clock: 1700000003, NS: 333},
		},
	}
	reply := sendActiveAgentFrame(t, agentAddr, req)
	if reply["response"] != "success" {
		t.Fatalf("unexpected agent reply: %#v", reply)
	}
	// Retry exact same frame -> must be deduplicated and NOT forwarded a second time.
	reply = sendActiveAgentFrame(t, agentAddr, req)
	if reply["response"] != "success" {
		t.Fatalf("unexpected retry reply: %#v", reply)
	}
	// Send data for db-01 which is NOT in zabbix_forward.hosts allowlist -> must NOT be forwarded.
	sendActiveAgentFrame(t, agentAddr, wire.Request{
		Request: "agent data",
		Host:    "db-01",
		Session: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Data:    []wire.Value{{ID: 1, ItemID: dbItemID, Value: &v1, Clock: 1700000004, NS: 444}},
	})

	// Send heartbeat -> Zabbix 6.0 mock returns unsupported -> should downgrade silently.
	sendActiveAgentFrame(t, agentAddr, wire.Request{Request: "active check heartbeat", Host: "web-01", Heartbeat: 60})

	waitUntil(t, 3*time.Second, func() bool {
		st := g.ForwardStatus()
		return st.Sent == 2 && st.HeartbeatUnsupported
	})

	// Send second heartbeat after downgrade -> must NOT hit mockServer again.
	beforeFrames := len(mockServer.snapshot())
	sendActiveAgentFrame(t, agentAddr, wire.Request{Request: "active check heartbeat", Host: "web-01", Heartbeat: 60})
	time.Sleep(100 * time.Millisecond)
	frames := mockServer.snapshot()
	if len(frames) != beforeFrames {
		t.Fatalf("expected downgraded heartbeat to be skipped, frames grew %d -> %d", beforeFrames, len(frames))
	}

	var dataItems []map[string]any
	for _, f := range frames {
		if f.Request == "agent data" {
			dataItems = append(dataItems, f.Data...)
		}
	}
	if len(dataItems) != 2 {
		t.Fatalf("expected exactly 2 forwarded items (HostObjectItem skipped, retry deduped, db-01 filtered), got %d: %#v", len(dataItems), dataItems)
	}
	for _, item := range dataItems {
		if _, hasItemID := item["itemid"]; hasItemID {
			t.Fatalf("forwarded item must omit itemid, got %#v", item)
		}
		if item["host"] != "web-01" {
			t.Fatalf("unexpected forwarded host: %#v", item)
		}
	}
	if dataItems[0]["key"] != "net.tcp.service[http,,{$PORT}]" {
		t.Fatalf("expected unexpanded OriginalKey, got %#v", dataItems[0]["key"])
	}
	if dataItems[1]["key"] != "log[/var/log/app.log]" || dataItems[1]["source"] != "kernel" || dataItems[1]["eventid"] != float64(99) || dataItems[1]["lastlogsize"] != float64(4096) {
		t.Fatalf("log metadata lost in forwarded item: %#v", dataItems[1])
	}

	// Verify /metrics exposes forward counters.
	resp, err := http.Get("http://" + adminAddr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metricsBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	metricsText := string(metricsBody)
	if !strings.Contains(metricsText, "zabbix_proxy_forward_enabled 1") || !strings.Contains(metricsText, "zabbix_proxy_forward_sent_total 2") {
		t.Fatalf("missing forward metrics:\n%s", metricsText)
	}

	// Hot-reload disable switch -> verify enabled becomes 0 without restart.
	writeCfg(false, mockServer.addr())
	if _, err := g.Reload(context.Background(), cfgPath, ""); err != nil {
		t.Fatal(err)
	}
	if g.ForwardStatus().Enabled {
		t.Fatal("expected zabbix_forward disabled after hot reload")
	}
}

func TestZabbixForwardRetryEvictionAndOutageIsolation(t *testing.T) {
	dir := t.TempDir()
	datawayToken := filepath.Join(dir, "dw.token")
	if err := os.WriteFile(datawayToken, []byte("test-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer dw.Close()

	// Closed port guarantees connection refused immediately.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := deadLn.Addr().String()
	deadLn.Close()

	agentLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	agentAddr := agentLn.Addr().String()
	agentLn.Close()
	adminLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminAddr := adminLn.Addr().String()
	adminLn.Close()

	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := fmt.Sprintf(`reload_mode: auto
listen: %s
admin: %s
state_dir: %s
dataway:
  url: %s
  token_file: %s
zabbix_forward:
  enabled: true
  address: %s
  timeout: 1s
  max_queue: 100
  batch: 25
  workers: 1
hosts:
  - host: edge-01
    allowed_ips: [127.0.0.1/32]
    items:
      - key: agent.ping
        value_type: uint
        delay: 10s
`, agentAddr, adminAddr, filepath.Join(dir, "state"), dw.URL, datawayToken, deadAddr)
	if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, c.MaxPending)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(context.Background(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	waitUntil(t, 3*time.Second, func() bool {
		resp, err := http.Get("http://" + adminAddr + "/readyz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})

	// Flood 150 values (> max_queue=100) while target Zabbix Server is down.
	values := make([]wire.Value, 150)
	v := "1"
	for i := range values {
		values[i] = wire.Value{ID: uint64(i + 1), Host: "edge-01", Key: "agent.ping", Value: &v, Clock: 1700001000 + int64(i), NS: 0}
	}
	start := time.Now()
	reply := sendActiveAgentFrame(t, agentAddr, wire.Request{
		Request: "agent data",
		Host:    "edge-01",
		Session: "cccccccccccccccccccccccccccccccc",
		Data:    values,
	})
	if reply["response"] != "success" {
		t.Fatalf("agent ACK failed during Zabbix Server outage: %#v", reply)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("agent ACK blocked by Zabbix Server outage: %s", time.Since(start))
	}

	waitUntil(t, 3*time.Second, func() bool {
		st := g.ForwardStatus()
		return st.Dropped >= 50 && st.Errors >= 1 && st.LastError != ""
	})
	// /readyz must stay 200 OK regardless of Zabbix Server outage.
	resp, err := http.Get("http://" + adminAddr + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected /readyz 200 during Zabbix Server outage, got %d", resp.StatusCode)
	}
}

func TestZabbixForwardTLSPSKAndConsoleEndpoints(t *testing.T) {
	dir := t.TempDir()
	pskHex := "0123456789abcdef0123456789abcdef"
	pskPath := filepath.Join(dir, "server.psk")
	if err := os.WriteFile(pskPath, []byte(pskHex+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dwToken := filepath.Join(dir, "dw.token")
	if err := os.WriteFile(dwToken, []byte("dw-secret-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	consoleToken := filepath.Join(dir, "console.token")
	if err := os.WriteFile(consoleToken, []byte("console-admin-token-1234567890abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mockPSK := startMockZabbixTrapper(t, &native.TLSConfig{
		ServerKeys: map[string]string{"fwd-psk-id": pskHex},
	}, nil)

	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := fmt.Sprintf(`reload_mode: manual
listen: 127.0.0.1:0
admin: 127.0.0.1:0
state_dir: %s
console:
  enabled: true
  origin: http://console.local
  token_file: %s
  probe_urls:
    - tcp://%s
dataway:
  url: http://127.0.0.1:8080
  token_file: %s
zabbix_forward:
  enabled: false
  address: %s
  tls_mode: psk
  psk_identity: fwd-psk-id
  psk_file: server.psk
hosts:
  - host: secure-01
    allowed_ips: [127.0.0.1/32]
    items:
      - key: agent.ping
        value_type: uint
        delay: 10s
`, filepath.Join(dir, "state"), consoleToken, mockPSK.addr(), dwToken, mockPSK.addr())
	if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, c.MaxPending)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(context.Background(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	g.mountConsole(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Login to console.
	loginReq, _ := http.NewRequest("POST", srv.URL+"/console/api/session", strings.NewReader(`{"token":"console-admin-token-1234567890abcdef"}`))
	loginReq.Header.Set("Origin", "http://console.local")
	loginResp, err := http.DefaultClient.Do(loginReq)
	if err != nil || loginResp.StatusCode != 200 {
		t.Fatalf("console login failed: %v %v", err, loginResp)
	}
	cookies := loginResp.Cookies()
	loginResp.Body.Close()

	call := func(method, path string, payload any) (*http.Response, []byte) {
		var r io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, srv.URL+path, r)
		req.Header.Set("Origin", "http://console.local")
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}

	// Read workspace revision.
	resp, bodyBytes := call("GET", "/console/api/workspace", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("workspace failed: %d %s", resp.StatusCode, bodyBytes)
	}
	var ws struct {
		Draft struct {
			Revision string `json:"revision"`
		} `json:"draft"`
	}
	if err := json.Unmarshal(bodyBytes, &ws); err != nil {
		t.Fatal(err)
	}

	// 1. Probe unauthorized address -> must be rejected by SSRF guard.
	resp, _ = call("POST", "/console/api/zabbix-forward-test", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled": true,
			"address": "127.0.0.1:19999",
		},
	})
	if resp.StatusCode != 422 {
		t.Fatalf("expected 422 for unauthorized forward probe target, got %d", resp.StatusCode)
	}

	// 2. Probe with untrusted PSK file -> must be rejected.
	resp, _ = call("POST", "/console/api/zabbix-forward-test", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled":      true,
			"address":      mockPSK.addr(),
			"tls_mode":     "psk",
			"psk_identity": "fwd-psk-id",
			"psk_file":     "/etc/passwd",
		},
	})
	if resp.StatusCode != 422 {
		t.Fatalf("expected 422 for untrusted psk_file, got %d", resp.StatusCode)
	}

	// 3. Probe authorized TLS-PSK target -> must succeed over real OpenSSL PSK.
	resp, bodyBytes = call("POST", "/console/api/zabbix-forward-test", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled":      true,
			"address":      mockPSK.addr(),
			"tls_mode":     "psk",
			"psk_identity": "fwd-psk-id",
			"psk_file":     "server.psk",
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 for authorized TLS-PSK probe, got %d: %s", resp.StatusCode, bodyBytes)
	}
	var probeRes ForwardProbeResult
	if err := json.Unmarshal(bodyBytes, &probeRes); err != nil || !probeRes.Reachable {
		t.Fatalf("unexpected probe result: %v %s", err, bodyBytes)
	}

	// 4. Enable dual-write via PUT /console/api/zabbix-forward, preview, and publish.
	resp, bodyBytes = call("PUT", "/console/api/zabbix-forward", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled":      true,
			"address":      mockPSK.addr(),
			"tls_mode":     "psk",
			"psk_identity": "fwd-psk-id",
			"psk_file":     "server.psk",
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("PUT zabbix-forward failed: %d %s", resp.StatusCode, bodyBytes)
	}
	var updatedDraft struct {
		Revision string `json:"revision"`
	}
	_ = json.Unmarshal(bodyBytes, &updatedDraft)

	resp, bodyBytes = call("POST", "/console/api/preview", map[string]any{"expected": updatedDraft.Revision})
	if resp.StatusCode != 200 {
		t.Fatalf("preview failed: %d %s", resp.StatusCode, bodyBytes)
	}
	var prev struct {
		PlanHash     string `json:"plan_hash"`
		CanHotReload bool   `json:"can_hot_reload"`
		NoChanges    bool   `json:"no_changes"`
	}
	_ = json.Unmarshal(bodyBytes, &prev)
	if !prev.CanHotReload || prev.NoChanges || prev.PlanHash == "" {
		t.Fatalf("unexpected preview: %s", bodyBytes)
	}

	resp, bodyBytes = call("POST", "/console/api/publish", map[string]any{
		"expected":  updatedDraft.Revision,
		"plan_hash": prev.PlanHash,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("publish failed: %d %s", resp.StatusCode, bodyBytes)
	}
	if !g.ForwardStatus().Enabled {
		t.Fatal("expected dual-write active after console publish")
	}

	// 5. Verify /console/api/status exposes zabbix_forward (including forward_heartbeat).
	resp, bodyBytes = call("GET", "/console/api/status", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(bodyBytes), `"zabbix_forward"`) || !strings.Contains(string(bodyBytes), `"forward_heartbeat":true`) {
		t.Fatalf("unexpected console status: %d %s", resp.StatusCode, bodyBytes)
	}
}

func TestZabbixForwardConsoleSSRFAndCrossHostPSKBlocked(t *testing.T) {
	dir := t.TempDir()
	hostPSK := filepath.Join(dir, "agent-host.psk")
	if err := os.WriteFile(hostPSK, []byte("0123456789abcdef0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fwdPSK := filepath.Join(dir, "forward.psk")
	if err := os.WriteFile(fwdPSK, []byte("fedcba9876543210fedcba9876543210\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dwToken := filepath.Join(dir, "dw.token")
	if err := os.WriteFile(dwToken, []byte("dw-secret-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	consoleToken := filepath.Join(dir, "console.token")
	if err := os.WriteFile(consoleToken, []byte("console-admin-token-1234567890abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := fmt.Sprintf(`reload_mode: manual
listen: 127.0.0.1:0
admin: 127.0.0.1:0
state_dir: %s
console:
  enabled: true
  origin: http://console.local
  token_file: %s
  probe_urls:
    - tcp://127.0.0.1:10051
    - https://127.0.0.1:19998
dataway:
  url: http://127.0.0.1:8080
  token_file: %s
zabbix_forward:
  enabled: false
  address: 127.0.0.1:10051
  tls_mode: psk
  psk_identity: fwd-id
  psk_file: forward.psk
hosts:
  - host: agent-01
    transport: psk
    psk_identity: agent-id
    psk_file: agent-host.psk
    items:
      - key: agent.ping
        value_type: uint
`, filepath.Join(dir, "state"), consoleToken, dwToken)
	if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, c.MaxPending)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(t.Context(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	g.mountConsole(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	loginReq, _ := http.NewRequest("POST", srv.URL+"/console/api/session", strings.NewReader(`{"token":"console-admin-token-1234567890abcdef"}`))
	loginReq.Header.Set("Origin", "http://console.local")
	loginResp, err := http.DefaultClient.Do(loginReq)
	if err != nil || loginResp.StatusCode != 200 {
		t.Fatalf("console login failed: %v %v", err, loginResp)
	}
	cookies := loginResp.Cookies()
	loginResp.Body.Close()

	call := func(method, path string, payload any) (*http.Response, []byte) {
		var r io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, srv.URL+path, r)
		req.Header.Set("Origin", "http://console.local")
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}

	_, wsBytes := call("GET", "/console/api/workspace", nil)
	var ws struct {
		Draft consoleDraft `json:"draft"`
	}
	if err := json.Unmarshal(wsBytes, &ws); err != nil {
		t.Fatal(err)
	}

	// 1. PUT /console/api/zabbix-forward with unauthorized address must be rejected.
	resp, _ := call("PUT", "/console/api/zabbix-forward", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled": true,
			"address": "127.0.0.1:19999",
		},
	})
	if resp.StatusCode != 422 {
		t.Fatalf("expected 422 for unauthorized forward address on PUT, got %d", resp.StatusCode)
	}

	// 2. HTTPS URL in probe_urls must not authorize TCP forward target on same host:port.
	resp, _ = call("PUT", "/console/api/zabbix-forward", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled": true,
			"address": "127.0.0.1:19998",
		},
	})
	if resp.StatusCode != 422 {
		t.Fatalf("expected 422 for https:// probe_urls entry used as TCP target, got %d", resp.StatusCode)
	}

	// 3. Reusing an agent host's psk_file for zabbix_forward must be rejected on probe & save.
	resp, _ = call("POST", "/console/api/zabbix-forward-test", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled":      true,
			"address":      "127.0.0.1:10051",
			"tls_mode":     "psk",
			"psk_identity": "agent-id",
			"psk_file":     "agent-host.psk",
		},
	})
	if resp.StatusCode != 422 {
		t.Fatalf("expected 422 for cross-host psk_file on probe, got %d", resp.StatusCode)
	}
	resp, _ = call("PUT", "/console/api/zabbix-forward", map[string]any{
		"expected": ws.Draft.Revision,
		"zabbix_forward": map[string]any{
			"enabled":      true,
			"address":      "127.0.0.1:10051",
			"tls_mode":     "psk",
			"psk_identity": "agent-id",
			"psk_file":     "agent-host.psk",
		},
	})
	if resp.StatusCode != 422 {
		t.Fatalf("expected 422 for cross-host psk_file on PUT, got %d", resp.StatusCode)
	}

	// 4. Bypassing via PUT /console/api/workspace + preview must also be rejected by prepareConsole.
	doc := cloneConsoleValue(ws.Draft.Document).(map[string]any)
	doc["zabbix_forward"] = map[string]any{
		"enabled": true,
		"address": "127.0.0.1:19999",
	}
	resp, savedBytes := call("PUT", "/console/api/workspace", map[string]any{
		"expected": ws.Draft.Revision,
		"document": doc,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("PUT workspace failed: %d %s", resp.StatusCode, savedBytes)
	}
	var savedDraft consoleDraft
	_ = json.Unmarshal(savedBytes, &savedDraft)
	resp, _ = call("POST", "/console/api/preview", map[string]any{"expected": savedDraft.Revision})
	if resp.StatusCode != 422 {
		t.Fatalf("expected prepareConsole/preview to reject unauthorized zabbix_forward.address, got %d", resp.StatusCode)
	}

	doc["zabbix_forward"] = map[string]any{
		"enabled":      true,
		"address":      "127.0.0.1:10051",
		"tls_mode":     "psk",
		"psk_identity": "agent-id",
		"psk_file":     "agent-host.psk",
	}
	resp, savedBytes = call("PUT", "/console/api/workspace", map[string]any{
		"expected": savedDraft.Revision,
		"document": doc,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("PUT workspace failed: %d %s", resp.StatusCode, savedBytes)
	}
	_ = json.Unmarshal(savedBytes, &savedDraft)
	resp, _ = call("POST", "/console/api/preview", map[string]any{"expected": savedDraft.Revision})
	if resp.StatusCode != 422 {
		t.Fatalf("expected prepareConsole/preview to reject cross-host zabbix_forward.psk_file, got %d", resp.StatusCode)
	}
}

func writeTestForwardPKI(t *testing.T, dir string) (caPath, clientCert, clientKey, validSrvCert, validSrvKey, mitmCert, mitmKey string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test-Zabbix-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	writePEM := func(name, typ string, der []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	caPath = writePEM("ca.pem", "CERTIFICATE", caDER)

	issue := func(prefix, cn string, ips []net.IP, dns []string, usage x509.ExtKeyUsage) (string, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
			IPAddresses:  ips,
			DNSNames:     dns,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kDER, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return writePEM(prefix+".pem", "CERTIFICATE", der), writePEM(prefix+".key", "EC PRIVATE KEY", kDER)
	}

	clientCert, clientKey = issue("client", "zabbix-proxy", nil, []string{"zabbix-proxy"}, x509.ExtKeyUsageClientAuth)
	validSrvCert, validSrvKey = issue("server-valid", "zabbix-server", []net.IP{net.ParseIP("127.0.0.1")}, nil, x509.ExtKeyUsageServerAuth)
	mitmCert, mitmKey = issue("server-mitm", "rogue-agent", nil, []string{"rogue-agent.local"}, x509.ExtKeyUsageServerAuth)
	return
}

func TestZabbixForwardTLSCertVerificationRejectsMITMAndHostModeFailClosed(t *testing.T) {
	dir := t.TempDir()
	caPath, clientCert, clientKey, validSrvCert, validSrvKey, mitmCert, mitmKey := writeTestForwardPKI(t, dir)

	validServer := startMockZabbixTrapper(t, &native.TLSConfig{
		CA: caPath, Cert: validSrvCert, Key: validSrvKey,
	}, nil)
	mitmServer := startMockZabbixTrapper(t, &native.TLSConfig{
		CA: caPath, Cert: mitmCert, Key: mitmKey,
	}, nil)

	pskFile := filepath.Join(dir, "host.psk")
	if err := os.WriteFile(pskFile, []byte("0123456789abcdef0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}

	g := &Gateway{
		Config: &config.Config{
			MaxFrame: 1 << 20,
			TLS:      config.TLS{CA: caPath, Cert: clientCert, Key: clientKey},
		},
	}
	f := newZabbixForwarder(g, nil)

	// 1. tls_mode: cert accepts matching IP SAN cert and rejects MITM cert signed by the same CA.
	res, err := f.Probe(t.Context(), config.ZabbixForward{
		Enabled: true,
		Address: validServer.addr(),
		TLSMode: "cert",
		Timeout: "3s",
	}, "h1")
	if err != nil || !res.Reachable {
		t.Fatalf("expected valid server cert to succeed: res=%+v err=%v", res, err)
	}

	if _, err := f.Probe(t.Context(), config.ZabbixForward{
		Enabled: true,
		Address: mitmServer.addr(),
		TLSMode: "cert",
		Timeout: "3s",
	}, "h1"); err == nil {
		t.Fatal("expected MITM cert signed by same CA with mismatched SAN to be rejected")
	}

	// 2. tls_mode: host fails closed when snapshot is nil or host is unknown (never downgrades to plaintext).
	if _, _, _, _, _, err := f.resolveTLS(config.ZabbixForward{TLSMode: "host"}, "__zabbix_proxy_probe__"); err == nil {
		t.Fatal("expected tls_mode=host without snapshot to fail closed")
	}

	snap := &config.Snapshot{
		Revision: 1,
		Hosts: []config.Host{
			{
				Name:        "mixed-psk",
				TLSAccept:   []string{"unencrypted", "psk"},
				PSKIdentity: "mixed-id",
				PSKFile:     pskFile,
			},
			{
				Name:      "mixed-cert",
				TLSAccept: []string{"unencrypted", "cert"},
				Subject:   "CN=zabbix-server",
			},
			{
				Name:      "plain-only",
				TLSAccept: []string{"unencrypted"},
			},
		},
	}
	g.current.Store(snap)

	if _, _, _, _, _, err := f.resolveTLS(config.ZabbixForward{TLSMode: "host"}, "nonexistent"); err == nil {
		t.Fatal("expected tls_mode=host for unknown host to fail closed")
	}
	mode, pskID, _, _, _, err := f.resolveTLS(config.ZabbixForward{TLSMode: "host"}, "mixed-psk")
	if err != nil || mode != "psk" || pskID != "mixed-id" {
		t.Fatalf("expected mixed-psk host to prefer psk over unencrypted, got mode=%q id=%q err=%v", mode, pskID, err)
	}
	mode, _, _, subj, _, err := f.resolveTLS(config.ZabbixForward{TLSMode: "host"}, "mixed-cert")
	if err != nil || mode != "cert" || subj != "CN=zabbix-server" {
		t.Fatalf("expected mixed-cert host to prefer cert over unencrypted, got mode=%q subj=%q err=%v", mode, subj, err)
	}
	// Host cert mode must verify Subject and reject MITM cert with CN=rogue-agent.
	if _, err := f.Probe(t.Context(), config.ZabbixForward{
		Enabled: true,
		Address: mitmServer.addr(),
		TLSMode: "host",
		Timeout: "3s",
	}, "mixed-cert"); err == nil {
		t.Fatal("expected host cert mode to reject mismatched Subject on MITM server")
	}
	if res, err := f.Probe(t.Context(), config.ZabbixForward{
		Enabled: true,
		Address: validServer.addr(),
		TLSMode: "host",
		Timeout: "3s",
	}, "mixed-cert"); err != nil || !res.Reachable {
		t.Fatalf("expected host cert mode to accept matching Subject: res=%+v err=%v", res, err)
	}

	// 3. TLS resolution & PSK read must fail before dialing TCP.
	var dialed atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dialed.Add(1)
			c.Close()
		}
	}()
	if _, err := f.Probe(t.Context(), config.ZabbixForward{
		Enabled:     true,
		Address:     ln.Addr().String(),
		TLSMode:     "psk",
		PSKIdentity: "missing",
		PSKFile:     filepath.Join(dir, "does-not-exist.psk"),
		Timeout:     "2s",
	}, "h1"); err == nil {
		t.Fatal("expected missing PSK file error")
	}
	time.Sleep(50 * time.Millisecond)
	if dialed.Load() != 0 {
		t.Fatalf("expected 0 TCP dials when PSK file is unreadable, got %d", dialed.Load())
	}
}

func TestZabbixForwardByteBudgetBatchCapAllowlistPurgeAndIdlePrune(t *testing.T) {
	hbOn := true
	hbOff := false
	g := &Gateway{Config: &config.Config{MaxFrame: 1 << 20}}
	f := newZabbixForwarder(g, &config.ZabbixForward{
		Enabled:          true,
		Address:          "127.0.0.1:10051",
		MaxQueue:         1000,
		Batch:            10,
		Workers:          2,
		ForwardHeartbeat: &hbOn,
	})
	f.maxQueueBytes = 2048
	f.maxBatchBytes = 1024
	f.idleTTL = 10 * time.Millisecond

	entryA := &agentHost{host: &config.Host{Name: "host-a", Items: []config.Item{{ID: 1, Key: "log.item", OriginalKey: "log.item", Mode: "active"}}}}
	entryB := &agentHost{host: &config.Host{Name: "host-b", Items: []config.Item{{ID: 2, Key: "log.item", OriginalKey: "log.item", Mode: "active"}}}}

	// 1. Byte budget caps queued memory and drops oversized single items.
	huge := strings.Repeat("X", 3000)
	f.EnqueueData("host-a", entryA, []wire.Value{{ItemID: 1, Value: &huge, Clock: 1}})
	if st := f.Status(); st.Queued != 0 || st.Dropped != 1 || !st.ForwardHeartbeat {
		t.Fatalf("expected oversized item dropped and forward_heartbeat=true: %+v", st)
	}

	chunk := strings.Repeat("A", 350) // ~520 bytes each -> at most 3 fit in 2048 bytes
	vals := make([]wire.Value, 6)
	for i := range vals {
		v := chunk
		vals[i] = wire.Value{ItemID: 1, Value: &v, Clock: int64(i + 1)}
	}
	f.EnqueueData("host-a", entryA, vals)
	f.mu.Lock()
	qb, qi := f.queuedBytes, f.queuedItems
	f.mu.Unlock()
	if qb > 2048 || qi == 0 || qi >= 6 {
		t.Fatalf("expected byte-bounded queue <= 2048 bytes (and <6 items), got items=%d bytes=%d", qi, qb)
	}

	// 2. claimWork respects maxBatchBytes (1024) even though cfg.Batch is 10.
	work, _ := f.claimWork(time.Now())
	if work == nil {
		t.Fatal("expected work to be claimed")
	}
	if forwardBatchBytes(work.batch) > 1024 || len(work.batch) >= qi {
		t.Fatalf("expected batch capped by byte budget <= 1024, got count=%d bytes=%d", len(work.batch), forwardBatchBytes(work.batch))
	}
	// Mark superseded completion on retarget: failed superseded batch counts as dropped, success counts as sent.
	f.Configure(&config.ZabbixForward{
		Enabled:          true,
		Address:          "127.0.0.1:10052",
		MaxQueue:         1000,
		Batch:            10,
		Workers:          2,
		ForwardHeartbeat: &hbOn,
	})
	beforeDrop := f.Status().Dropped
	f.completeData(*work, forwardServerResponse{}, fmt.Errorf("old target failed"))
	if f.Status().Dropped != beforeDrop+int64(len(work.batch)) {
		t.Fatalf("expected superseded failed batch to increment dropped, got %+v", f.Status())
	}

	// 3. Allowlist hot-reload purges removed host's data & heartbeat immediately.
	small := "ok"
	f.EnqueueData("host-a", entryA, []wire.Value{{ItemID: 1, Value: &small, Clock: 10}})
	f.EnqueueData("host-b", entryB, []wire.Value{{ItemID: 2, Value: &small, Clock: 11}})
	f.EnqueueHeartbeat("host-a", 60)
	f.EnqueueHeartbeat("host-b", 60)
	f.Configure(&config.ZabbixForward{
		Enabled:          true,
		Address:          "127.0.0.1:10052",
		MaxQueue:         1000,
		Batch:            10,
		Workers:          2,
		ForwardHeartbeat: &hbOn,
		Hosts:            []string{"host-a"},
	})
	f.mu.Lock()
	_, hasBQueue := f.queues["host-b"]
	_, hasBHB := f.heartbeats["host-b"]
	f.mu.Unlock()
	if hasBQueue || hasBHB {
		t.Fatalf("expected host-b purged on allowlist update: queue=%v hb=%v", hasBQueue, hasBHB)
	}

	// 4. Disabling forward_heartbeat clears pending heartbeats and updates Status().ForwardHeartbeat.
	f.Configure(&config.ZabbixForward{
		Enabled:          true,
		Address:          "127.0.0.1:10052",
		MaxQueue:         1000,
		Batch:            10,
		Workers:          2,
		ForwardHeartbeat: &hbOff,
		Hosts:            []string{"host-a"},
	})
	f.mu.Lock()
	hbLen := len(f.heartbeats)
	f.mu.Unlock()
	if hbLen != 0 || f.Status().ForwardHeartbeat {
		t.Fatalf("expected heartbeats cleared and forward_heartbeat=false, got hbLen=%d status=%+v", hbLen, f.Status())
	}

	// 5. Drain host-a and verify idle host queue is pruned after idleTTL.
	for {
		w, _ := f.claimWork(time.Now())
		if w == nil {
			break
		}
		f.completeData(*w, forwardServerResponse{Response: "success", Info: fmt.Sprintf("processed: %d; failed: 0", len(w.batch))}, nil)
	}
	time.Sleep(20 * time.Millisecond)
	_, _ = f.claimWork(time.Now())
	f.mu.Lock()
	remainingQueues := len(f.queues)
	f.mu.Unlock()
	if remainingQueues != 0 {
		t.Fatalf("expected drained idle host queues to be pruned, got %d remaining", remainingQueues)
	}
}
