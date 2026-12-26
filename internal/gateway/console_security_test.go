package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestConsoleDraftRedactionAndSentinelPreservation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "console.token")
	const adminToken = "console-security-test-token-1234567890"
	if err := os.WriteFile(tokenFile, []byte(adminToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dwToken := filepath.Join(dir, "dw.token")
	if err := os.WriteFile(dwToken, []byte("dw-token-value\n"), 0600); err != nil {
		t.Fatal(err)
	}

	const (
		hostComm   = "HostInlineCommunitySecret"
		hpComm     = "ProtoInlineCommunitySecret"
		hpAuth     = "ProtoAuthPassphraseSecret"
		hpPriv     = "ProtoPrivPassphraseSecret"
		globalPass = "GlobalMacroPasswordSecret"
		hostPass   = "HostMacroPasswordSecret"
		tplPass    = "TemplateMacroPasswordSecret"
		hpPass     = "HostProtoMacroPasswordSecret"
	)

	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := `reload_mode: manual
listen: 127.0.0.1:0
admin: 127.0.0.1:0
state_dir: ` + filepath.Join(dir, "state") + `
console:
  enabled: true
  origin: http://console.local
  token_file: ` + tokenFile + `
dataway:
  url: http://127.0.0.1:8080
  token_file: ` + dwToken + `
macros:
  "{$GLOBAL_PASSWORD}": "` + globalPass + `"
  "{$PLAIN_MACRO}": "visible-value"
  "{$SNMP_COMM}": "public"
templates:
  - name: t1
    macros:
      "{$TPL_TOKEN}": "` + tplPass + `"
hosts:
  - host: router-1
    allowed_ips: [127.0.0.1/32]
    macros:
      "{$DB_PASSWORD}": "` + hostPass + `"
    snmp_interfaces:
      - id: snmp1
        main: true
        address: 192.0.2.10:161
        version: 2c
        community: "` + hostComm + `"
      - id: snmp2
        address: 192.0.2.11:161
        version: 2c
        community: "{$SNMP_COMM}"
    items:
      - key: discover.if
        mode: active
        value_type: text
        delay: 60s
        discovery:
          lifetime: 1d
          item_prototypes:
            - key: "if.in[{#IF}]"
              value_type: uint
          host_prototypes:
            - id: hp1
              configuration:
                host: "proto-{#IF}"
                allowed_ips: [127.0.0.1/32]
                macros:
                  "{$HP_SECRET}": "` + hpPass + `"
                snmp_interfaces:
                  - id: psnmp1
                    main: true
                    address: 192.0.2.20:161
                    version: 3
                    security_name: user1
                    security_level: authPriv
                    auth_protocol: SHA256
                    priv_protocol: AES128
                    auth_passphrase: "` + hpAuth + `"
                    priv_passphrase: "` + hpPriv + `"
                  - id: psnmp2
                    address: 192.0.2.21:161
                    version: 2c
                    community: "` + hpComm + `"
`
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
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	g.mountConsole(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Authenticate.
	loginReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/console/api/session", strings.NewReader(`{"token":"`+adminToken+`"}`))
	loginReq.Header.Set("Origin", "http://console.local")
	loginResp, err := http.DefaultClient.Do(loginReq)
	if err != nil || loginResp.StatusCode != 200 {
		t.Fatalf("login failed: %v %v", err, loginResp)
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
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	// 1. GET /console/api/workspace must redact all inline SNMP secrets and sensitive macros in draft.document.
	resp, raw := call(http.MethodGet, "/console/api/workspace", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("workspace failed: %d %s", resp.StatusCode, raw)
	}
	for _, secret := range []string{hostComm, hpComm, hpAuth, hpPriv, globalPass, hostPass, tplPass, hpPass} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("GET /console/api/workspace leaked inline secret %q", secret)
		}
	}
	var ws struct {
		Draft consoleDraft `json:"draft"`
	}
	if err := json.Unmarshal(raw, &ws); err != nil {
		t.Fatal(err)
	}
	// Non-secret macro and SNMP macro reference remain visible.
	macros := ws.Draft.Document["macros"].(map[string]any)
	if macros["{$GLOBAL_PASSWORD}"] != consoleRedacted || macros["{$PLAIN_MACRO}"] != "visible-value" {
		t.Fatalf("unexpected top-level macros redaction: %#v", macros)
	}
	hostDoc := ws.Draft.Document["hosts"].([]any)[0].(map[string]any)
	ifaces := hostDoc["snmp_interfaces"].([]any)
	if ifaces[0].(map[string]any)["community"] != consoleRedacted {
		t.Fatalf("expected inline community redacted, got %#v", ifaces[0])
	}
	if ifaces[1].(map[string]any)["community"] != "{$SNMP_COMM}" {
		t.Fatalf("expected macro community preserved, got %#v", ifaces[1])
	}

	// 2. Submitting the redacted draft back via PUT /console/api/workspace must preserve real secrets
	// and migrate host + host_prototype SNMP secrets into private files (never writing "<redacted>").
	// Also inject a bogus "<redacted>" on a new interface that had no prior inline secret -> must be stripped.
	ifaces[0].(map[string]any)["address"] = "192.0.2.15:161"
	ifaces = append(ifaces, map[string]any{
		"id":        "snmp3",
		"address":   "192.0.2.12:161",
		"version":   "2c",
		"community": consoleRedacted,
	})
	hostDoc["snmp_interfaces"] = ifaces
	hostDoc["macros"].(map[string]any)["{$INHERITED_SECRET}"] = consoleRedacted

	resp, raw = call(http.MethodPut, "/console/api/workspace", map[string]any{
		"expected": ws.Draft.Revision,
		"document": ws.Draft.Document,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("PUT /console/api/workspace failed: %d %s", resp.StatusCode, raw)
	}
	for _, secret := range []string{hostComm, hpComm, hpAuth, hpPriv, globalPass, hostPass, tplPass, hpPass} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("PUT /console/api/workspace response leaked secret %q", secret)
		}
	}

	// Inspect the real on-disk draft.
	saved, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Document["macros"].(map[string]any)["{$GLOBAL_PASSWORD}"] != globalPass {
		t.Fatalf("real global secret macro lost on save: %#v", saved.Document["macros"])
	}
	savedHost := saved.Document["hosts"].([]any)[0].(map[string]any)
	savedMacros := savedHost["macros"].(map[string]any)
	if savedMacros["{$DB_PASSWORD}"] != hostPass {
		t.Fatalf("real host secret macro lost on save: %#v", savedMacros)
	}
	if _, exists := savedMacros["{$INHERITED_SECRET}"]; exists {
		t.Fatalf("spurious <redacted> macro sentinel was persisted: %#v", savedMacros)
	}
	savedIfaces := savedHost["snmp_interfaces"].([]any)
	checkSecretFile := func(iface map[string]any, field, want string) {
		t.Helper()
		if _, hasInline := iface[field]; hasInline {
			t.Fatalf("expected inline %s removed after protectSNMPCredentials: %#v", field, iface)
		}
		ref, _ := iface[field+"_file"].(string)
		if ref == "" {
			t.Fatalf("expected %s_file to be created: %#v", field, iface)
		}
		data, err := os.ReadFile(filepath.Join(dir, ref))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != want {
			t.Fatalf("secret file %s = %q, want %q", ref, string(data), want)
		}
	}
	checkSecretFile(savedIfaces[0].(map[string]any), "community", hostComm)
	if snmp3 := savedIfaces[2].(map[string]any); snmp3["community"] != nil || snmp3["community_file"] != nil {
		t.Fatalf("spurious <redacted> community sentinel persisted on snmp3: %#v", snmp3)
	}
	savedHP := savedHost["items"].([]any)[0].(map[string]any)["discovery"].(map[string]any)["host_prototypes"].([]any)[0].(map[string]any)
	savedHPCfg := savedHP["configuration"].(map[string]any)
	if savedHPCfg["macros"].(map[string]any)["{$HP_SECRET}"] != hpPass {
		t.Fatalf("host prototype secret macro lost on save: %#v", savedHPCfg["macros"])
	}
	hpIfaces := savedHPCfg["snmp_interfaces"].([]any)
	checkSecretFile(hpIfaces[0].(map[string]any), "auth_passphrase", hpAuth)
	checkSecretFile(hpIfaces[0].(map[string]any), "priv_passphrase", hpPriv)
	checkSecretFile(hpIfaces[1].(map[string]any), "community", hpComm)

	// Verify no .console-secrets file contains literal "<redacted>".
	secretEntries, err := os.ReadDir(filepath.Join(dir, ".console-secrets"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range secretEntries {
		b, err := os.ReadFile(filepath.Join(dir, ".console-secrets", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) == consoleRedacted {
			t.Fatalf("found literal %q persisted in %s", consoleRedacted, entry.Name())
		}
	}

	// 3. POST /console/api/restore must also protect inline SNMP credentials and redact HTTP response.
	relDir := filepath.Join(g.consoleDir(), "releases")
	if err := os.MkdirAll(relDir, 0700); err != nil {
		t.Fatal(err)
	}
	relBytes, _ := json.Marshal(consoleRelease{
		consoleReleaseSummary: consoleReleaseSummary{ID: "1001", At: "2026-01-01T00:00:00Z", Published: true},
		Before:                []byte(body),
	})
	if err := os.WriteFile(filepath.Join(relDir, "1001.json"), relBytes, 0600); err != nil {
		t.Fatal(err)
	}
	resp, raw = call(http.MethodPost, "/console/api/restore", map[string]any{
		"expected": saved.Revision,
		"release":  "1001",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("POST /console/api/restore failed: %d %s", resp.StatusCode, raw)
	}
	for _, secret := range []string{hostComm, hpComm, hpAuth, hpPriv, globalPass, hostPass, tplPass, hpPass} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("POST /console/api/restore leaked secret %q", secret)
		}
	}
	restored, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	restoredYAML, _ := yaml.Marshal(restored.Document)
	for _, secret := range []string{hostComm, hpComm, hpAuth, hpPriv} {
		if strings.Contains(string(restoredYAML), secret) {
			t.Fatalf("restored draft retained plaintext SNMP secret %q", secret)
		}
	}
}

func TestConsoleEffectiveStripsHostPrototypeRuntimePaths(t *testing.T) {
	cand := &assessment.Candidate{
		Merged: &config.Config{
			Hosts: []config.Host{{
				Name: "h1",
				Items: []config.Item{{
					Key:  "lld.rule",
					Mode: "active",
					Discovery: &config.Discovery{
						Hosts: []config.HostPrototype{{
							ID:   "hp1",
							Base: "/etc/zabbix-proxy/private",
							TLS:  config.TLS{CA: "/etc/secret/ca.pem", Cert: "/etc/secret/cert.pem", Key: "/etc/secret/key.pem"},
							Macros: map[string]string{
								"{$GLOBAL_SECRET}": "LeakGlobalSecret",
							},
							Templates: []config.Template{{
								Name:   "runtime-tpl",
								Macros: map[string]string{"{$API_TOKEN}": "LeakTplToken"},
							}},
							Host: config.Host{
								Name:   "proto-{#ID}",
								Macros: map[string]string{"{$DB_PASSWORD}": "LeakHostSecret"},
								SNMPInterfaces: []config.SNMPInterface{{
									ID: "s1", Address: "192.0.2.1:161", Community: "LeakComm",
								}},
							},
						}},
					},
				}},
			}},
		},
	}
	eff := consoleEffective(cand)
	raw, err := json.Marshal(eff)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, forbidden := range []string{
		"/etc/zabbix-proxy/private",
		"/etc/secret/ca.pem",
		"/etc/secret/key.pem",
		"LeakGlobalSecret",
		"LeakTplToken",
		"LeakHostSecret",
		"LeakComm",
		`"template_catalog"`,
		`"global_macros"`,
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("consoleEffective leaked %q: %s", forbidden, text)
		}
	}
}

func TestConsoleSecurityHeadersSessionRevocationAndLoginRateLimit(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "console.token")
	const adminToken = "console-auth-hardening-token-1234567890"
	if err := os.WriteFile(tokenFile, []byte(adminToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := `reload_mode: manual
listen: 127.0.0.1:0
admin: 127.0.0.1:0
state_dir: ` + filepath.Join(dir, "state") + `
console:
  enabled: true
  origin: http://console.local
  token_file: ` + tokenFile + `
dataway:
  url: http://127.0.0.1:8080
hosts:
  - host: h1
    allowed_ips: [127.0.0.1/32]
    items:
      - key: agent.ping
        value_type: uint
`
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
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	g.mountConsole(mux)

	// 1. Verify X-Frame-Options and CSP object-src 'none'.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://console.local/console/api/status", nil)
	mux.ServeHTTP(w, req)
	if w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing X-Frame-Options: DENY, got %q", w.Header().Get("X-Frame-Options"))
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "object-src 'none'") {
		t.Fatalf("CSP missing object-src 'none': %q", w.Header().Get("Content-Security-Policy"))
	}

	// 2. Login, verify authenticated, logout, and verify replayed cookie is rejected.
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "http://console.local/console/api/session", strings.NewReader(`{"token":"`+adminToken+`"}`))
	loginReq.Header.Set("Origin", "http://console.local")
	loginReq.RemoteAddr = "192.0.2.50:40001"
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 session cookie, got %d", len(cookies))
	}

	statusRec := httptest.NewRecorder()
	statusReq := httptest.NewRequest(http.MethodGet, "http://console.local/console/api/status", nil)
	statusReq.AddCookie(cookies[0])
	mux.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("authenticated status failed: %d", statusRec.Code)
	}

	logoutRec := httptest.NewRecorder()
	logoutReq := httptest.NewRequest(http.MethodDelete, "http://console.local/console/api/session", nil)
	logoutReq.Header.Set("Origin", "http://console.local")
	logoutReq.AddCookie(cookies[0])
	mux.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", logoutRec.Code)
	}

	replayRec := httptest.NewRecorder()
	replayReq := httptest.NewRequest(http.MethodGet, "http://console.local/console/api/status", nil)
	replayReq.AddCookie(cookies[0])
	mux.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected revoked cookie replay to return 401, got %d", replayRec.Code)
	}

	// 3. Brute-force rate limit: 10 failed logins from one IP -> 11th returns 429; other IP still allowed.
	for i := 0; i < consoleLoginMaxFailures; i++ {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "http://console.local/console/api/session", strings.NewReader(`{"token":"wrong-token-value-1234567890"}`))
		r.Header.Set("Origin", "http://console.local")
		r.RemoteAddr = "198.51.100.7:50000"
		mux.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}
	blockedRec := httptest.NewRecorder()
	blockedReq := httptest.NewRequest(http.MethodPost, "http://console.local/console/api/session", strings.NewReader(`{"token":"`+adminToken+`"}`))
	blockedReq.Header.Set("Origin", "http://console.local")
	blockedReq.RemoteAddr = "198.51.100.7:50001"
	mux.ServeHTTP(blockedRec, blockedReq)
	if blockedRec.Code != http.StatusTooManyRequests || blockedRec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After, got %d (%q)", blockedRec.Code, blockedRec.Body.String())
	}

	otherRec := httptest.NewRecorder()
	otherReq := httptest.NewRequest(http.MethodPost, "http://console.local/console/api/session", strings.NewReader(`{"token":"`+adminToken+`"}`))
	otherReq.Header.Set("Origin", "http://console.local")
	otherReq.RemoteAddr = "198.51.100.8:50002"
	mux.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("expected different client IP to succeed, got %d", otherRec.Code)
	}
}
