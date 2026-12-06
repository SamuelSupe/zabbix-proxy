package assessment

import (
	"encoding/json"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
)

// TestCounterexampleFixesAssessment verifies CE-3 (ActiveReport redacts derived
// trigger names on sensitive hosts) and CE-2b (RedactTemplateChanges masks secrets).
func TestCounterexampleFixesAssessment(t *testing.T) {
	t.Run("CE-3_ActiveReportRedactsDerivedTriggerOnSensitiveHost", func(t *testing.T) {
		scopes := map[string][]string{"db-host": {"{$DB_PASS}"}}
		s := &config.Snapshot{
			Revision: 1,
			Hosts: []config.Host{{
				Name:   "db-host",
				Macros: map[string]string{"{$DB_PASS}": "s3cr3t-raw"},
				Items:  []config.Item{{ID: 1, Key: "lld.rule", Delay: "10s"}},
				Triggers: []config.Trigger{{
					ID:              "trig-derived-1",
					Name:            "Transformed-X3CR3T-Name",
					DiscoveryParent: 1,
				}},
			}},
			Origins: []config.ObjectOrigin{
				{Kind: "host", Host: "db-host", Key: "db-host", SecretMacroScopes: &scopes},
			},
		}
		r := ActiveReport(s)
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "trig-derived-1") || strings.Contains(string(raw), "X3CR3T") {
			t.Fatalf("derived trigger name leaked in ActiveReport: %s", raw)
		}
	})

	t.Run("CE-2b_RedactTemplateChangesMasksSecrets", func(t *testing.T) {
		before := []config.Template{{
			Name:   "T1",
			Macros: map[string]string{"{$API_TOKEN}": "old-secret-token"},
			Items:  []config.Item{{Key: "k", Name: "uses old-secret-token", Delay: "10s"}},
		}}
		after := []config.Template{{
			Name:   "T1",
			Macros: map[string]string{"{$API_TOKEN}": "new-secret-token"},
			Items:  []config.Item{{Key: "k", Name: "uses new-secret-token", Delay: "30s"}},
		}}
		asSnap := func(ts []config.Template) *config.Snapshot {
			s := &config.Snapshot{}
			for _, tpl := range ts {
				s.Hosts = append(s.Hosts, config.Host{Name: tpl.Name, Macros: tpl.Macros, Items: tpl.Items})
			}
			return s
		}
		changes := Diff(asSnap(before), asSnap(after))
		RedactTemplateChanges(changes, before, after, nil)
		raw, err := json.Marshal(changes)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "old-secret-token") || strings.Contains(string(raw), "new-secret-token") {
			t.Fatalf("template diff leaked secret values: %s", raw)
		}
		if !strings.Contains(string(raw), "30s") {
			t.Fatalf("non-secret field was over-redacted: %s", raw)
		}
	})
}
