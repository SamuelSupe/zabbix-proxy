package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestConsoleTestRedactsSecretMacros(t *testing.T) {
	const secret = "super-secret-console-macro-value"
	t.Setenv("CONSOLE_TEST_SECRET_FIXTURE", secret)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "state.key")
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(store.StateKeyEnvironment, keyPath)
	path := filepath.Join(dir, "proxy.yaml")
	source := configBody("manual", 1, `secret_macros: {'{$SECRET}': {env: CONSOLE_TEST_SECRET_FIXTURE}}`)
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(t.Context(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	reqBody, _ := json.Marshal(map[string]any{
		"expected": draft.Revision,
		"host":     "h",
		"item": map[string]any{
			"key":        "probe",
			"value_type": "text",
			"preprocessing": []any{
				map[string]any{"type": "REPLACE", "parameters": []string{"TOKEN", "{$SECRET}"}},
			},
		},
		"samples": []any{map[string]any{"value": "TOKEN", "clock": 100}},
	})
	w := httptest.NewRecorder()
	g.consoleAPI(w, httptest.NewRequest("POST", "/console/api/test", bytes.NewReader(reqBody)))
	if w.Code != 200 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), secret) {
		t.Fatalf("console /api/test leaked secret macro: %s", w.Body.String())
	}
	var results []struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &results); err != nil || len(results) != 1 || results[0].Value != "<redacted>" {
		t.Fatalf("expected redacted placeholder, got %s (err=%v)", w.Body.String(), err)
	}
}

func TestConsoleBlocksArbitraryImportsCredentialPathsAndUntrustedSNMP(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(path, []byte(configBody("manual", 1, "")), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte("templates: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}

	// Reject arbitrary import path.
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	draft.Document["imports"] = []any{outside}
	if _, cleanup, err := g.prepareConsole(ctx, draft); err == nil {
		cleanup()
		t.Fatal("expected arbitrary import path to be rejected")
	}

	// Reject arbitrary host psk_file.
	draft, _ = g.consoleDraft()
	host := draft.Document["hosts"].([]any)[0].(map[string]any)
	host["psk_file"] = outside
	if _, cleanup, err := g.prepareConsole(ctx, draft); err == nil {
		cleanup()
		t.Fatal("expected arbitrary psk_file to be rejected")
	}

	// Reject arbitrary SNMP community_file.
	draft, _ = g.consoleDraft()
	host = draft.Document["hosts"].([]any)[0].(map[string]any)
	host["snmp_interfaces"] = []any{map[string]any{
		"id":             "snmp1",
		"address":        "127.0.0.1:161",
		"version":        "2c",
		"community_file": outside,
	}}
	if _, cleanup, err := g.prepareConsole(ctx, draft); err == nil {
		cleanup()
		t.Fatal("expected arbitrary SNMP community_file to be rejected")
	}

	// allowConsoleSNMPTarget rejects endpoints not in active snapshot and accepts normalized matches.
	active := &config.Snapshot{Hosts: []config.Host{{
		Name:           "r1",
		SNMPInterfaces: []config.SNMPInterface{{ID: "s1", Address: "192.0.2.10:161", Transport: "udp"}},
	}}}
	if err := allowConsoleSNMPTarget(active, config.SNMPInterface{Address: "192.0.2.99:161"}); err == nil {
		t.Fatal("expected unauthorized SNMP collect endpoint to be rejected")
	}
	if err := allowConsoleSNMPTarget(active, config.SNMPInterface{Address: "[::ffff:192.0.2.10]:161"}); err != nil {
		t.Fatalf("expected normalized IPv4-mapped SNMP endpoint to be allowed: %v", err)
	}
}

func TestConsoleTrailingSlashNormalization(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "dw.token")
	if err := os.WriteFile(tokenFile, []byte("tok"), 0600); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: &config.Config{
		Path:    filepath.Join(dir, "proxy.yaml"),
		Console: config.Console{ProbeURLs: []string{"https://probe.example/"}},
	}}
	if err := g.allowConsoleProbe("https://probe.example", "https://active.example/"); err != nil {
		t.Fatalf("allowConsoleProbe failed trailing slash match against ProbeURLs: %v", err)
	}
	if err := g.allowConsoleProbe("https://active.example", "https://active.example/"); err != nil {
		t.Fatalf("allowConsoleProbe failed trailing slash match against active: %v", err)
	}
	if _, err := g.consoleTokenPath("dataway", "https://active.example", "dw.token", "https://active.example/", tokenFile); err != nil {
		t.Fatalf("consoleTokenPath failed trailing slash normalization: %v", err)
	}
}

func TestReplicatedManualModeDoesNotAutoPublishOnResume(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(path, []byte(configBody("manual", 2, "")), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	initial, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	snapBefore, err := s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an unapproved on-disk change while keeping the previous in-memory config.
	if err := os.WriteFile(path, []byte(configBody("manual", 5, "")), 0600); err != nil {
		t.Fatal(err)
	}
	resumed, err := newGateway(ctx, initial.source.Load(), s, true)
	if err != nil {
		t.Fatal(err)
	}
	snapAfter, err := s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if snapAfter.Revision != snapBefore.Revision {
		t.Fatalf("replicated manual mode auto-published on resume: rev %d -> %d", snapBefore.Revision, snapAfter.Revision)
	}
	if status := resumed.ConfigurationStatus(ctx); !status.Pending {
		t.Fatalf("expected unapproved change to be staged as pending, got %+v", status)
	}
}

func TestClusterRelayReservedSlotsPreventStarvation(t *testing.T) {
	c := clusterNode{
		config: clusterConfig{
			Node:  "self",
			Nodes: map[string]string{"peer": "peer"},
			Domains: map[string]domainPlacement{
				"a": {Primary: "self", Epoch: 1},
				"b": {Primary: "self", Epoch: 1},
			},
			MaxFrame: 1 << 20,
		},
		local: map[string]*clusterDomain{"a": {}, "b": {}},
		relayReserved: map[string]chan struct{}{
			"a": make(chan struct{}, 1),
			"b": make(chan struct{}, 1),
		},
		relaySlots: make(chan struct{}, 1),
	}
	// Domain A takes its reserved slot and the shared slot.
	slotA1 := c.dispatchRelay("a")
	slotA2 := c.dispatchRelay("a")
	if slotA1 == nil || slotA2 == nil {
		t.Fatal("expected domain a to acquire 2 slots")
	}
	if c.dispatchRelay("a") != nil {
		t.Fatal("domain a should be saturated")
	}
	// Domain B must still acquire its dedicated reserved slot.
	slotB := c.dispatchRelay("b")
	if slotB == nil {
		t.Fatal("stalled domain a starved healthy domain b's reserved relay slot")
	}
	<-slotA1
	<-slotA2
	<-slotB
}

func TestClusterPrimaryFailsFastOnPermanentError(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	s.Close() // Permanent closed/faulted store; ResumeReplication returns non-ErrReplicaUnavailable error.

	c := &clusterNode{}
	local := &clusterDomain{config: &config.Config{StateDir: dir}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err = c.runPrimary(ctx, "dom", local, s)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected runPrimary to fail fast on permanent error, got %v", err)
	}
}

func TestGatewayAdvanceCurrentNeverRegresses(t *testing.T) {
	g := &Gateway{}
	s2 := &config.Snapshot{Revision: 2}
	s1 := &config.Snapshot{Revision: 1}
	s3 := &config.Snapshot{Revision: 3}
	g.advanceCurrent(s2)
	g.advanceCurrent(s1)
	if g.current.Load().Revision != 2 {
		t.Fatalf("current regressed to %d", g.current.Load().Revision)
	}
	g.advanceCurrent(s3)
	if g.current.Load().Revision != 3 {
		t.Fatalf("current did not advance to 3, got %d", g.current.Load().Revision)
	}
}

func TestReadProxySourceTCPConnAndFallback(t *testing.T) {
	// Plain io.Reader fallback.
	ip, err := readProxySource(strings.NewReader("PROXY TCP4 198.51.100.7 192.0.2.1 12345 10051\r\nNEXT"))
	if err != nil || ip != "198.51.100.7" {
		t.Fatalf("fallback readProxySource got %q err=%v", ip, err)
	}

	// Real TCPConn using MSG_PEEK must leave payload bytes intact.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("PROXY TCP6 2001:db8::5 2001:db8::1 54321 10051\r\nZBXDpayload"))
	}()
	srv, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ip, err = readProxySource(srv.(*net.TCPConn))
	if err != nil || ip != "2001:db8::5" {
		t.Fatalf("TCPConn readProxySource got %q err=%v", ip, err)
	}
	rest, err := io.ReadAll(srv)
	if err != nil || string(rest) != "ZBXDpayload" {
		t.Fatalf("trailing socket payload corrupted: %q err=%v", string(rest), err)
	}
}

func TestTrapPeerIndexAndMacOSPing6Summary(t *testing.T) {
	h := trapHost("router", config.SNMPInterface{Version: "2c", Community: "pub", TrapSources: []string{"Router.Example"}})
	idx := indexTrapPeers(&config.Snapshot{Hosts: []config.Host{h}})
	if !idx.hasHostnames {
		t.Fatal("expected hasHostnames=true for hostname trap source with snmptrap items")
	}
	var peers trapPeerCache
	routes := idx.matchSource("router.example", &peers)
	if len(routes) != 1 {
		t.Fatalf("expected case-insensitive hostname match, got %v", routes)
	}
	matched := idx.routes[routes[0]].matchItems("interface linkDown on eth0")
	if len(matched) != 1 || matched[0].Key != `snmptrap["linkDown"]` {
		t.Fatalf("pre-indexed trap match failed: %+v", matched)
	}
	fb := idx.routes[routes[0]].matchItems("unrelated notification")
	if len(fb) != 1 || fb[0].Key != "snmptrap.fallback" {
		t.Fatalf("pre-indexed fallback match failed: %+v", fb)
	}

	// Host with only IP trap source must not set hasHostnames.
	hIP := trapHost("iponly", config.SNMPInterface{Version: "2c", Community: "pub"})
	if indexTrapPeers(&config.Snapshot{Hosts: []config.Host{hIP}}).hasHostnames {
		t.Fatal("IP-only trap host should not require DNS resolution")
	}

	// macOS ping6 std-dev output format.
	res, err := parsePingSummary("3 packets transmitted, 3 packets received, 0.0% packet loss\nround-trip min/avg/max/std-dev = 0.062/0.125/0.200/0.010 ms\n")
	if err != nil || res.received != 3 || res.seconds <= 0 {
		t.Fatalf("macOS ping6 summary failed: %+v err=%v", res, err)
	}
}

func TestCredentialCacheDigestAndFingerprintTransientError(t *testing.T) {
	dir := t.TempDir()
	psk := filepath.Join(dir, "a.psk")
	if err := os.WriteFile(psk, []byte(strings.Repeat("ab", 16)), 0600); err != nil {
		t.Fatal(err)
	}
	var cache credentialFiles
	d1, err := cache.readDigest(psk, maxPSKFileBytes)
	if err != nil || d1 != pskDigest(strings.Repeat("ab", 16)) {
		t.Fatalf("d1=%q err=%v", d1, err)
	}
	g1 := cache.gen.Load()
	d2, err := cache.readDigest(psk, maxPSKFileBytes)
	if err != nil || d2 != d1 || cache.gen.Load() != g1 {
		t.Fatalf("cached digest changed or bumped gen: d2=%q gen=%d->%d", d2, g1, cache.gen.Load())
	}
	if err := os.Remove(psk); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.readDigest(psk, maxPSKFileBytes); err == nil {
		t.Fatal("expected error on removed credential")
	}
	if cache.gen.Load() <= g1 {
		t.Fatal("expected gen bump when cached credential was deleted")
	}

	// fingerprint must not cache transient unreadable files.
	missing := filepath.Join(dir, "missing.yaml")
	gw := &Gateway{}
	gw.watched.Store(&config.Config{Path: missing})
	fc := map[string]watchedFile{}
	now := time.Now()
	fp1 := gw.fingerprint(fc, now)
	if _, cached := fc[missing]; cached {
		t.Fatal("unreadable file should not be cached in watchedFile map")
	}
	if err := os.WriteFile(missing, []byte("hosts: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fp2 := gw.fingerprint(fc, now.Add(time.Second))
	if fp1 == fp2 {
		t.Fatal("fingerprint did not change after unreadable file became readable")
	}
}
