package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportSNMPDetailsAcceptsEmptyJSONArray(t *testing.T) {
	var d exportSNMPDetails
	if err := json.Unmarshal([]byte(`[]`), &d); err != nil {
		t.Fatalf("exportSNMPDetails rejected JSON empty array: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"version":"SNMPV2","community":"public"}`), &d); err != nil {
		t.Fatalf("exportSNMPDetails rejected valid object: %v", err)
	}
	if d.Version != "SNMPV2" || d.Community != "public" {
		t.Fatalf("unexpected decoded SNMP details: %+v", d)
	}
}

func TestNestedDiscoveryTriggerPrototypesExpandedAndAssignedIDs(t *testing.T) {
	c := &Config{Hosts: []Host{{
		Name:    "h",
		Allowed: []string{"127.0.0.1"},
		Items: []Item{{
			Key:       "outer.lld",
			ValueType: "text",
			Discovery: &Discovery{
				Prototypes: []Item{{
					Key:       "inner.lld[{#OUTER}]",
					Mode:      "nested",
					ValueType: "text",
					Discovery: &Discovery{
						Prototypes: []Item{{Key: "metric[{#OUTER},{#INNER}]", ValueType: "uint"}},
						Triggers: []Trigger{{
							Name:       "High {#OUTER}/{#INNER}",
							Expression: "last(//metric[{#OUTER},{#INNER}])>90",
						}},
					},
				}},
			},
		}},
	}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	inner := snap.Hosts[0].Items[0].Discovery.Prototypes[0]
	if len(inner.Discovery.Triggers) != 1 || inner.Discovery.Triggers[0].ID == "" {
		t.Fatalf("nested LLD trigger prototype did not receive compiled ID: %+v", inner.Discovery.Triggers)
	}
}

func TestPreviousKeyOnStaticLLDRuleRetainsDiscoveredHosts(t *testing.T) {
	current := &Snapshot{
		Revision: 1,
		Hosts: []Host{
			{
				Name:    "parent",
				Allowed: []string{"127.0.0.1"},
				Items: []Item{{
					ID:          10,
					Key:         "old.lld",
					OriginalKey: "old.lld",
					Mode:        "active",
					ValueType:   "text",
					Discovery:   &Discovery{Hosts: []HostPrototype{{ID: "proto1", Host: Host{Name: "child-{#ID}"}}}},
				}},
			},
			{
				Name:               "child-1",
				Allowed:            []string{"127.0.0.1"},
				DiscoveryParent:    10,
				DiscoveryOwner:     "parent",
				DiscoveryPrototype: "proto1",
				Items:              []Item{{ID: 11, Key: "ping", ValueType: "uint"}},
			},
		},
	}
	candidate := &Snapshot{
		Hosts: []Host{{
			Name:    "parent",
			Allowed: []string{"127.0.0.1"},
			Items: []Item{{
				Key:         "new.lld",
				OriginalKey: "new.lld",
				PreviousKey: "old.lld",
				Mode:        "active",
				ValueType:   "text",
				Discovery:   &Discovery{Hosts: []HostPrototype{{ID: "proto1", Host: Host{Name: "child-{#ID}"}}}},
			}},
		}},
	}
	projected, _, err := ProjectConfiguration(current, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if len(projected.Hosts) != 2 || projected.Hosts[1].Name != "child-1" || projected.Hosts[1].DiscoveryParent != 10 {
		t.Fatalf("renamed LLD rule via previous_key lost or failed to rebind discovered host: %+v", projected.Hosts)
	}
}

func TestRebindReferencesApostropheAndCanonicalMacroMerge(t *testing.T) {
	got := rebindReferences(`Host's CPU on {?last(/Tpl/system.cpu.util)}`, map[string]string{"Tpl": "web-1"})
	want := `Host's CPU on {?last(/web-1/system.cpu.util)}`
	if got != want {
		t.Fatalf("apostrophe broke template reference rebinding: got=%q want=%q", got, want)
	}

	merged := mergeMacroMaps(
		map[string]string{`{$LIMIT:"/var"}`: "80", `{$KEEP}`: "1"},
		map[string]string{`{$LIMIT: "/var"}`: "90"},
	)
	if len(merged) != 2 || merged[`{$LIMIT: "/var"}`] != "90" || merged[`{$KEEP}`] != "1" {
		t.Fatalf("canonical macro merge kept duplicate keys: %#v", merged)
	}
}

func TestResolveSecretsScopedPreservesGlobalTemplateHostPrecedence(t *testing.T) {
	t.Setenv("R2_SECRET_GLOBAL", "global-val")
	t.Setenv("R2_SECRET_ONLY_GLOBAL", "only-global-val")
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	if err := os.WriteFile(path, []byte(`
dataway:
  url: http://127.0.0.1:9529
  token_file: token
secret_macros:
  '{$S}': {env: R2_SECRET_GLOBAL}
  '{$T}': {env: R2_SECRET_GLOBAL}
  '{$G}': {env: R2_SECRET_ONLY_GLOBAL}
templates:
  - name: ChildTpl
    macros:
      '{$S}': 'template-val'
      '{$T}': 'template-val'
    items:
      - key: k
        value_type: text
        preprocessing:
          - type: REPLACE
            parameters: ['x', '{$S}:{$T}:{$G}']
hosts:
  - host: parent
    allowed_ips: [127.0.0.1]
    items:
      - key: discover
        value_type: text
        discovery:
          host_prototypes:
            - id: p1
              configuration:
                host: 'child-{#ID}'
                allowed_ips: [127.0.0.1]
                templates: [ChildTpl]
                macros:
                  '{$S}': 'host-val'
`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	proto := snap.Hosts[0].Items[0].Discovery.Hosts[0]
	h, err := InstantiateHost(proto, map[string]string{"{#ID}": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Items) != 1 || len(h.Items[0].Preprocessing) != 1 {
		t.Fatalf("unexpected instantiated host items: %+v", h.Items)
	}
	got := h.Items[0].Preprocessing[0].Params[1]
	if got != "host-val:template-val:only-global-val" {
		t.Fatalf("host prototype secret macro precedence broken: got=%q want=%q (macros=%#v)", got, "host-val:template-val:only-global-val", h.Macros)
	}
}

func TestReconcileDiscoveredHostsRollbackOnFailure(t *testing.T) {
	existing := []Host{{
		Name:               "node-1",
		Allowed:            []string{"127.0.0.1"},
		DiscoveryOwner:     "owner",
		DiscoveryParent:    10,
		DiscoveryPrototype: "p",
		DiscoveryIdentity:  "node-1",
		Tags:               Tags{"env": {"prod"}},
		Items:              []Item{{ID: 1, Key: "agent.ping", OriginalKey: "agent.ping", ValueType: "uint"}},
	}}
	// Two fresh discovered hosts colliding on the same name forces a reconciliation error;
	// existing slice must remain untouched.
	fresh := []Host{
		{
			Name:               "node-1",
			Allowed:            []string{"127.0.0.1"},
			DiscoveryOwner:     "owner",
			DiscoveryParent:    10,
			DiscoveryPrototype: "p",
			DiscoveryIdentity:  "node-1",
			Tags:               Tags{"env": {"changed"}},
			Items:              []Item{{Key: "agent.ping", ValueType: "uint"}},
		},
		{
			Name:               "node-1",
			Allowed:            []string{"127.0.0.1"},
			DiscoveryOwner:     "owner",
			DiscoveryParent:    10,
			DiscoveryPrototype: "p",
			DiscoveryIdentity:  "node-2",
			Tags:               Tags{"env": {"collision"}},
			Items:              []Item{{Key: "agent.ping", ValueType: "uint"}},
		},
	}
	updates, errs := ReconcileDiscoveredHosts(existing, fresh)
	if len(errs) == 0 {
		t.Fatalf("expected reconciliation collision error, got updates=%+v", updates)
	}
	if !existing[0].Tags.Has("env", "prod") || strings.Join(existing[0].Tags["env"], ",") != "prod" {
		t.Fatalf("failed reconciliation mutated existing host tags: %#v", existing[0].Tags)
	}
}
