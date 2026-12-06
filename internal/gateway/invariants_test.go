package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
)

// TestCounterexampleFixesGateway verifies CE-2 (consoleEffective redacts fallback
// hosts and templates containing inline secrets and SNMP credentials).
func TestCounterexampleFixesGateway(t *testing.T) {
	c := &config.Config{
		Hosts: []config.Host{{
			Name:   "broken-host",
			Macros: map[string]string{"{$DB_PASSWORD}": "host-raw-secret", "{$ENV}": "prod"},
			SNMPInterfaces: []config.SNMPInterface{{
				ID:             "snmp1",
				Community:      "snmp-inline-comm",
				AuthPassphrase: "snmp-inline-auth",
				PrivPassphrase: "snmp-inline-priv",
			}},
			// Trigger ExpandHostRedacted error via invalid template reference
			Templates: []string{"nonexistent-template"},
		}},
		Templates: []config.Template{{
			Name:   "T-Secrets",
			Macros: map[string]string{"{$API_TOKEN}": "tpl-raw-token", "{$PORT}": "443"},
			Items: []config.Item{{
				Key: "lld.net",
				Discovery: &config.Discovery{
					Hosts: []config.HostPrototype{{
						ID:     "hp1",
						Macros: map[string]string{"{$SECRET_KEY}": "hp-raw-secret"},
						Host: config.Host{
							Name: "dev-{#ID}",
							SNMPInterfaces: []config.SNMPInterface{{
								ID:        "s1",
								Community: "hp-inline-comm",
							}},
						},
					}},
				},
			}},
		}},
	}
	eff := consoleEffective(&assessment.Candidate{Merged: c})
	raw, err := json.Marshal(eff)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, secret := range []string{
		"host-raw-secret",
		"snmp-inline-comm",
		"snmp-inline-auth",
		"snmp-inline-priv",
		"tpl-raw-token",
		"hp-raw-secret",
		"hp-inline-comm",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("consoleEffective leaked secret %q: %s", secret, body)
		}
	}
	if !strings.Contains(body, "prod") || !strings.Contains(body, "443") {
		t.Fatalf("consoleEffective over-redacted non-secret values: %s", body)
	}
}
