package config

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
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
