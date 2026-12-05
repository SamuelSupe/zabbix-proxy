package gateway

import (
	"crypto/tls"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestPollPlanReleaseHeldUnblocksSlot(t *testing.T) {
	c := &config.Config{Hosts: []config.Host{{
		Name:    "h",
		Allowed: []string{"127.0.0.1"},
		Address: "127.0.0.1:10050",
		Items:   []config.Item{{Key: "agent.ping", Mode: "passive", ValueType: "uint", Delay: "10s"}},
	}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	busy := &pollBusy{ids: map[int64]bool{}, slots: map[string]int{}}
	plan := newPollPlan(&Gateway{}, snap, nil, busy, now)
	slot := ""
	for s := range plan.bySlot {
		slot = s
		break
	}
	if slot == "" {
		t.Fatal("expected passive poll slot")
	}
	plan.refresh(map[string]store.PassiveAvailability{slot: {}})
	// Hold the slot as done while waiting for an availability refresh.
	plan.held[slot] = true
	for _, g := range plan.bySlot[slot] {
		plan.update(g)
	}
	if got := plan.next(now.Add(20*time.Second), 4, 2); got != nil {
		t.Fatalf("held slot should not be scheduled before releaseHeld, got %+v", got)
	}
	// When PollAvailabilityIfChanged returns changed=false, releaseHeld must unblock the slot.
	plan.releaseHeld()
	if got := plan.next(now.Add(20*time.Second), 4, 2); got == nil {
		t.Fatal("slot remained permanently blocked after releaseHeld")
	}
}

func TestConsoleSecurityHardeningRound2(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(path, []byte(configBody("manual", 1, "")), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("top-secret\n"), 0600); err != nil {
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
	g.Config.Console.Origin = "https://console.example"

	// 1. Modifying console.token_file in draft must be rejected by prepareConsole.
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	draft.Document["console"] = map[string]any{"token_file": outside}
	if _, cleanup, err := g.prepareConsole(ctx, draft); err == nil {
		cleanup()
		t.Fatal("expected modifying console.token_file to be rejected")
	}

	// 2. Arbitrary secret_macros file path must be rejected by prepareConsole.
	draft, _ = g.consoleDraft()
	draft.Document["secret_macros"] = map[string]any{
		"{$LEAK}": map[string]any{"file": outside},
	}
	if _, cleanup, err := g.prepareConsole(ctx, draft); err == nil {
		cleanup()
		t.Fatal("expected arbitrary secret_macros file path to be rejected")
	}

	// 3. Macro-expanded psk_file pointing outside config dir must be rejected.
	draft, _ = g.consoleDraft()
	host := draft.Document["hosts"].([]any)[0].(map[string]any)
	host["macros"] = map[string]any{"{$P}": outside}
	host["psk_file"] = "{$P}"
	if _, cleanup, err := g.prepareConsole(ctx, draft); err == nil {
		cleanup()
		t.Fatal("expected macro-expanded outside psk_file to be rejected")
	}

	// 4. Disabled host SNMP target must be rejected by allowConsoleSNMPTarget.
	disabled := false
	active := &config.Snapshot{Hosts: []config.Host{{
		Name:           "disabled-r1",
		Enabled:        &disabled,
		SNMPInterfaces: []config.SNMPInterface{{ID: "s1", Address: "192.0.2.10:161", Transport: "udp"}},
	}}}
	if err := allowConsoleSNMPTarget(active, config.SNMPInterface{Address: "192.0.2.10:161"}); err == nil {
		t.Fatal("expected disabled host SNMP endpoint to be rejected")
	}

	// 5. DELETE /console/api/session must set Secure flag on HTTPS / https origin.
	req := httptest.NewRequest("DELETE", "https://console.example/console/api/session", nil)
	req.TLS = &tls.ConnectionState{}
	w := httptest.NewRecorder()
	g.consoleAPI(w, req)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || cookies[0].MaxAge != -1 {
		t.Fatalf("DELETE session cookie missing Secure/MaxAge: %+v", cookies)
	}

	// 6. recordStage with empty CandidateHash must not falsely mark Pending.
	_, _ = g.recordStage(assessment.Preview{}, nil)
	if st := g.ConfigurationStatus(ctx); st.Pending {
		t.Fatalf("recordStage with empty CandidateHash marked Pending=true: %+v", st)
	}
}

func TestIndexTrapPeersIPv4InIPv6CIDR(t *testing.T) {
	h := trapHost("gw", config.SNMPInterface{
		Version:     "2c",
		Community:   "pub",
		TrapSources: []string{"::ffff:192.0.2.0/120"},
	})
	idx := indexTrapPeers(&config.Snapshot{Hosts: []config.Host{h}})
	var peers trapPeerCache
	if routes := idx.matchSource("192.0.2.42", &peers); len(routes) != 1 {
		t.Fatalf("IPv4-in-IPv6 CIDR failed to match IPv4 peer: routes=%v", routes)
	}
	if routes := idx.matchSource("192.0.3.42", &peers); len(routes) != 0 {
		t.Fatalf("IPv4-in-IPv6 CIDR matched out-of-range peer: routes=%v", routes)
	}
}
