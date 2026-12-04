package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestImportedSecretResolvesAfterLocalOverlay(t *testing.T) {
	imported := &Config{}
	err := imported.ImportBytes([]byte(`zabbix_export:
  version: '7.4'
  templates:
    - template: T
      macros:
        - {macro: '{$SECRET}', type: SECRET_TEXT}
      items:
        - {key: 'counter[{$SECRET}]', type: ZABBIX_ACTIVE}
  hosts:
    - host: h
      templates: [{name: T}]
`))
	if err != nil {
		t.Fatal(err)
	}
	local := &Config{Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$SECRET}": "local"}}}}
	snap, err := Merge(imported, local).Compile()
	if err != nil || snap.Hosts[0].Items[0].Key != "counter[local]" {
		t.Fatal(snap, err)
	}
	local.Hosts[0].Macros = nil
	if _, err = Merge(imported, local).Compile(); err == nil {
		t.Fatal("masked secret became a value")
	}
	t.Setenv("ZBX_TEST_SECRET", "resolved")
	local.SecretMacros = map[string]SecretReference{"{$SECRET}": {Env: "ZBX_TEST_SECRET"}}
	snap, err = Merge(imported, local).Compile()
	if err != nil || snap.Hosts[0].Items[0].Key != "counter[resolved]" {
		t.Fatal(snap, err)
	}
}
func TestVaultSecretProvidersAndErrorRedaction(t *testing.T) {
	for _, provider := range []string{"hashicorp", "cyberark"} {
		t.Run(provider, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if provider == "hashicorp" {
					if r.URL.Path != "/v1/secret/data/macros" || r.Header.Get("X-Vault-Token") != "test-vault-token" {
						t.Error("wrong vault request")
					}
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]string{"password": "resolved-vault"}}})
				} else {
					if r.URL.Path != "/AIMWebService/api/Accounts" || r.URL.Query().Get("AppID") != "zabbix" {
						t.Error("wrong CyberArk query")
					}
					json.NewEncoder(w).Encode(map[string]string{"Content": "resolved-vault"})
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test-vault-token\n"), 0600); err != nil {
				t.Fatal(err)
			}
			path := "macros:password"
			if provider == "cyberark" {
				path = "AppID=zabbix&Query=Safe=passwordSafe;Object=test:Content"
			}
			c := &Config{Base: dir, Vault: &Vault{Provider: provider, URL: server.URL, TokenFile: "token"}, Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$A}": importedMacro("VAULT", path), "{$B}": importedMacro("VAULT", path)}, Items: []Item{{Key: "counter[{$A},{$B}]"}}}}}
			snap, err := c.Compile()
			if err != nil || snap.Hosts[0].Items[0].Key != "counter[resolved-vault,resolved-vault]" || calls.Load() != 1 {
				t.Fatal(snap, err, calls.Load())
			}
			if len(c.Files) != 1 || len(c.ResolvedSecrets) != 2 {
				t.Fatal("secret dependencies were not tracked")
			}
			c.Vault.URL = server.URL + "?sensitive-query"
			_, err = c.Compile()
			if err == nil || strings.Contains(err.Error(), "sensitive-query") {
				t.Fatal(err)
			}
		})
	}
}

func TestVaultPathsStayUnderConfiguredPrefix(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/base/v1/team/data/app/config" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"data":{"data":{"key":"value"}}}`)
	}))
	defer server.Close()
	c := Config{Vault: &Vault{URL: server.URL + "/base", Prefix: "/v1/team/data"}}
	for _, path := range []string{"../outside", "app/../other", "/absolute", "x?q", "x#f", `x\y`, "tab\tkey", "%2e%2e/other", "."} {
		_, err := c.ExpandHost(Host{Name: "h", Macros: map[string]string{"{$X}": importedMacro("VAULT", path+":key")}})
		if err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	h, err := c.ExpandHost(Host{Name: "h", Macros: map[string]string{"{$X}": importedMacro("VAULT", "app/config:key")}})
	if err != nil || h.Macros["{$X}"] != "value" || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}

func TestVaultSessionCancellationAndTransportReuse(t *testing.T) {
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer server.Close()
	c := Config{Vault: &Vault{URL: server.URL}, Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$A}": importedMacro("VAULT", "app:key")}}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.CompileContext(ctx); done <- err }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("compile did not observe cancellation")
	}
	if _, err := c.ExpandHostContext(ctx, c.Hosts[0]); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	var calls, connections atomic.Int32
	pooled := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"data":{"data":{"key":"value"}}}`)
	}))
	pooled.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	pooled.Start()
	defer pooled.Close()
	c.Vault.URL = pooled.URL
	c.Hosts[0].Macros["{$B}"] = importedMacro("VAULT", "second:key")
	view, finish := c.BeginPreparation(context.Background())
	defer finish()
	for i := 0; i < 3; i++ {
		if _, err := view.ExpandHost(c.Hosts[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := view.ExpandHostContext(context.Background(), c.Hosts[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := view.CompileContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || connections.Load() != 1 {
		t.Fatalf("%d requests, %d connections", calls.Load(), connections.Load())
	}
}

func TestVaultTLSFilesMustBeBoundedRegularFiles(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, make([]byte, (1<<20)+1), 0600); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("not a certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, v := range []Vault{{CA: fifo}, {CA: big}, {Cert: fifo, Key: small}, {Cert: small, Key: fifo}, {Cert: big, Key: small}, {Cert: small, Key: big}} {
		v.URL = "http://127.0.0.1"
		c := Config{Vault: &v}
		_, err := c.ExpandHost(Host{Name: "h", Macros: map[string]string{"{$X}": importedMacro("VAULT", "app:key")}})
		if err == nil || !strings.Contains(err.Error(), "cannot read vault") {
			t.Fatal(v, err)
		}
	}
}

func TestInspectionRedactsNestedPrototypeCatalogWithoutSecretIO(t *testing.T) {
	inline := "private-community"
	nested := HostPrototype{Host: Host{Name: "nested", SNMPInterfaces: []SNMPInterface{{Community: inline}}, Macros: map[string]string{"{$PASSWORD}": "private-password", "{$X}": importedMacro("VAULT", "private-path:key")}}, CustomInterfaces: true}
	child := HostPrototype{Host: Host{Name: "child", Templates: []string{"T"}}}
	c := Config{SecretMacros: map[string]SecretReference{"{$REF}": {File: "absent"}}, Templates: []Template{{Name: "T", Items: []Item{{Key: "nested-rule", Discovery: &Discovery{Hosts: []HostPrototype{nested}}}}}}}
	h := Host{Name: "owner", SNMPInterfaces: []SNMPInterface{{Community: inline}}, Items: []Item{{Key: "rule", Discovery: &Discovery{Hosts: []HostPrototype{child}}}}}
	expanded, err := c.ExpandHostRedacted(h)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(expanded)
	if err != nil || strings.Contains(string(body), "private-") || strings.Contains(string(body), "zabbix-secret") || expanded.Macros["{$REF}"] != "<redacted>" {
		t.Fatalf("redaction failed: %v", err)
	}
	if len(c.Files) > 0 || len(c.ResolvedSecrets) > 0 || h.SNMPInterfaces[0].Community != inline || nested.Host.Macros["{$PASSWORD}"] != "private-password" {
		t.Fatal("inspection modified source configuration")
	}
}

func TestCanceledVaultRequestCanRetryWithinPreparation(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"data":{"data":{"key":"available"}}}`)
	}))
	defer server.Close()
	c := Config{Vault: &Vault{URL: server.URL}, SecretMacros: map[string]SecretReference{"{$X}": {Vault: "app:key"}}}
	view, finish := c.BeginPreparation(context.Background())
	defer finish()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-started:
			cancel()
		case <-ctx.Done():
		}
	}()
	h := Host{Name: "h"}
	if _, err := view.ExpandHostContext(ctx, h); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	host, err := view.ExpandHost(h)
	if err != nil || host.Macros["{$X}"] != "available" || calls.Load() != 2 {
		t.Fatal(host, calls.Load(), err)
	}
}

func TestCyberArkRejectsMalformedRelativeURLs(t *testing.T) {
	for _, tc := range []struct{ prefix, selector string }{
		{"//other.example/", "account"},
		{"/api/", "../account"},
		{"/api/", "%2e%2e/account"},
		{"/api?", "AppID=proxy#fragment"},
		{"/api?", "AppID=proxy%0A"},
		{"/api?", "AppID=proxy\r"},
	} {
		c := Config{Vault: &Vault{Provider: "cyberark", URL: "http://127.0.0.1:1", Prefix: tc.prefix},
			SecretMacros: map[string]SecretReference{"{$X}": {Vault: tc.selector + ":Content"}}}
		if _, err := c.ExpandHost(Host{Name: "h"}); err == nil || !strings.Contains(err.Error(), "invalid CyberArk query") {
			t.Errorf("%q %q: %v", tc.prefix, tc.selector, err)
		}
	}
}

func TestRedactPrototypeDefinitionsIncludesNestedCatalogMacros(t *testing.T) {
	macros := func() map[string]string { return map[string]string{"{$SECRET}": "private"} }
	secondGeneration := Item{Discovery: &Discovery{Hosts: []HostPrototype{{Host: Host{Macros: macros()}, Macros: macros()}}}}
	rule := Item{Discovery: &Discovery{Hosts: []HostPrototype{{Macros: macros(), Templates: []Template{
		{Macros: macros(), Items: []Item{secondGeneration}},
	}}}}}
	p := newConfigPass(context.Background(), &Config{})
	if err := p.redactPrototypeDefinitions([]Item{rule}); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rule)
	if err != nil || strings.Contains(string(b), "private") || strings.Count(string(b), "<redacted>")+strings.Count(string(b), `\u003credacted\u003e`) != 4 {
		t.Fatal("nested prototype secrets were not redacted", err)
	}
}
