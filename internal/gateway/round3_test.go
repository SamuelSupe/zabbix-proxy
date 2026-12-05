package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestScanAgentRouteHostEdgeCases(t *testing.T) {
	// Empty top-level "host":"" must fall back to data[0].host.
	host, ok := scanAgentRouteHost([]byte(`{"request":"agent data","host":"","data":[{"host":"worker-1","key":"k","value":"1"}]}`))
	if !ok || host != "worker-1" {
		t.Fatalf("empty top-level host: got (%q, %v), want (worker-1, true)", host, ok)
	}
	// Duplicate "data" key must reset previous data[0].host so last "data" wins.
	host, ok = scanAgentRouteHost([]byte(`{"request":"agent data","data":[{"host":"first"}],"data":[{"host":"second"}]}`))
	if !ok || host != "second" {
		t.Fatalf("duplicate data key: got (%q, %v), want (second, true)", host, ok)
	}
	// Duplicate "data" followed by empty array must clear previous data[0].host.
	host, ok = scanAgentRouteHost([]byte(`{"request":"agent data","data":[{"host":"first"}],"data":[]}`))
	if !ok || host != "" {
		t.Fatalf("duplicate empty data key: got (%q, %v), want (\"\", true)", host, ok)
	}
	// Malformed JSON must return ok=false so caller rejects it.
	for _, bad := range []string{
		`{"host":"a" "b":1}`,
		`{"host":"a",}`,
		`{"host":"a"} trailing`,
		`{"host":"a","data":[{"host":"b"} garbage]}`,
		`{"host":123}`,
	} {
		if _, ok := scanAgentRouteHost([]byte(bad)); ok {
			t.Fatalf("expected scanAgentRouteHost to reject malformed/non-string JSON %s", bad)
		}
	}
}

func TestProtectSNMPCredentialsPreservesLLDMacros(t *testing.T) {
	dir := t.TempDir()
	g := &Gateway{Config: &config.Config{Path: filepath.Join(dir, "proxy.yaml"), StateDir: dir}}
	doc := map[string]any{
		"hosts": []any{
			map[string]any{
				"host": "h1",
				"snmp_interfaces": []any{
					map[string]any{
						"id":              "snmp1",
						"version":         "2c",
						"address":         "127.0.0.1:161",
						"community":       "{#SNMP_COMM}",
						"auth_passphrase": "plain-secret-password",
					},
				},
			},
		},
	}
	if err := g.protectSNMPCredentials(doc); err != nil {
		t.Fatal(err)
	}
	iface := doc["hosts"].([]any)[0].(map[string]any)["snmp_interfaces"].([]any)[0].(map[string]any)
	if iface["community"] != "{#SNMP_COMM}" {
		t.Fatalf("LLD macro in SNMP community was corrupted: %#v", iface["community"])
	}
	if iface["auth_passphrase"] != nil {
		t.Fatalf("plaintext SNMP auth passphrase was not moved to file: %#v", iface["auth_passphrase"])
	}
	if iface["auth_passphrase_file"] == "" || iface["auth_passphrase_file"] == nil {
		t.Fatalf("expected auth_passphrase_file to be written, got %#v", iface)
	}
}

func TestProxyFromMatchesIPv4MappedIPv6CIDR(t *testing.T) {
	dir := t.TempDir()
	clusterPath := filepath.Join(dir, "cluster.yaml")
	body := `
node: n1
listen: 127.0.0.1:10051
internal_listen: 127.0.0.1:10052
nodes:
  n1: https://127.0.0.1:10052
  n2: https://127.0.0.1:10053
internal_tls:
  ca: ca.pem
  cert: cert.pem
  key: key.pem
proxy_from:
  - "::ffff:10.20.0.0/112"
domains:
  d1:
    primary: n1
    standby: n2
    epoch: 1
    config: proxy.yaml
`
	if err := os.WriteFile(clusterPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	_, prefixes, err := readCluster(clusterPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(prefixes) != 1 || prefixes[0].String() != "10.20.0.0/16" {
		t.Fatalf("expected IPv4-in-IPv6 CIDR to unmap to 10.20.0.0/16, got %v", prefixes)
	}
}

func TestConsoleCollectBlocksMacroFunctionSecretExfiltrationAndVaultMarker(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "state.key")
	if err := os.WriteFile(keyFile, []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZABBIX_PROXY_STATE_KEY_FILE", keyFile)
	secretFile := filepath.Join(dir, "secret.txt")
	secretVal := "TopSecretRound3Value"
	if err := os.WriteFile(secretFile, []byte(secretVal+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "console.token")
	if err := os.WriteFile(tokenFile, []byte("console-secret-token-1234567890\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "proxy.yaml")
	body := `
listen: 127.0.0.1:0
admin: 127.0.0.1:0
state_dir: ` + filepath.Join(dir, "state") + `
reload_mode: manual
console:
  enabled: true
  origin: https://console.example
  token_file: ` + tokenFile + `
dataway:
  url: http://127.0.0.1:1
  batch: 1
secret_macros:
  "{$SECRET}":
    file: ` + secretFile + `
hosts:
  - host: h1
    address: 127.0.0.1:1
    allowed_ips: ["127.0.0.1"]
    macros:
      "{$SECRET}": ""
    items:
      - key: agent.ping
        mode: active
        value_type: text
`
	if err := os.WriteFile(cfgPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(cfgPath)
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

	// 1. Verify prepareConsole blocks injected Vault/secret marker in draft.
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	draft.Document["macros"] = map[string]any{"{$LEAK}": "\x00zabbix-secret:foo"}
	if _, _, err := g.prepareConsole(ctx, draft); err == nil {
		t.Fatal("expected prepareConsole to reject injected secret macro marker")
	}

	// 2. Authenticate and call POST /console/api/collect with {{$SECRET}.btoa()}.
	loginReq := httptest.NewRequest(http.MethodPost, "https://console.example/console/api/session", strings.NewReader(`{"token":"console-secret-token-1234567890"}`))
	loginReq.Header.Set("Origin", "https://console.example")
	loginRec := httptest.NewRecorder()
	g.consoleSession(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("console login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()

	reqBody, _ := json.Marshal(map[string]any{
		"host": "h1",
		"item": map[string]any{
			"key":        "probe[{{$SECRET}.btoa()}]",
			"mode":       "passive",
			"value_type": "text",
		},
	})
	req := httptest.NewRequest(http.MethodPost, "https://console.example/console/api/collect", bytes.NewReader(reqBody))
	req.Header.Set("Origin", "https://console.example")
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	g.consoleAPI(rec, req)
	respText := rec.Body.String()
	b64Secret := base64.StdEncoding.EncodeToString([]byte(secretVal))
	if strings.Contains(respText, secretVal) || strings.Contains(respText, b64Secret) {
		t.Fatalf("console /collect leaked secret or transformed secret: %s", respText)
	}
}
