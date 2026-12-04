package config

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAPILocalImportsAndExplicitFieldsShareOnePrecedenceModel(t *testing.T) {
	exported := `{"zabbix_export":{"version":"7.0","templates":[{"template":"T","name":"Visible T","items":[{"key":"k","type":"ZABBIX_ACTIVE","value_type":"FLOAT","delay":"30s","history":"1d"}]}],"hosts":[{"host":"h","interfaces":[{"interface_ref":"if1","ip":"192.0.2.1"},{"interface_ref":"if2","default":"NO","ip":"192.0.2.2"}],"items":[{"key":"passive","type":"ZABBIX_PASSIVE","interface_ref":"if2"}],"templates":[{"name":"T"}]}]}}`
	var variant atomic.Int32
	var exportClock atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Auth   string `json:"auth"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Method != "apiinfo.version" && req.Auth != "test-api-token" {
			t.Error("API token missing")
		}
		var result any
		switch req.Method {
		case "apiinfo.version":
			result = "7.0.32"
		case "host.get":
			result = []any{map[string]any{"hostid": "1", "host": "h", "status": "0", "tls_connect": "1", "tls_accept": "1", "inventory_mode": "1", "inventory": map[string]string{"name": "api-name", "os": "api-os", "hostid": "1"}, "parentTemplates": []any{map[string]string{"templateid": "2"}}}}
		case "template.get":
			result = []any{map[string]any{"templateid": "2", "host": "T", "parentTemplates": []any{}}}
		case "correlation.get":
			result = []any{map[string]any{"correlationid": "9", "name": "api-rule", "status": "0", "filter": map[string]any{"evaltype": "1", "conditions": []any{map[string]string{"type": "1", "tag": "recover"}, map[string]string{"type": "2", "groupid": "77", "operator": "0"}}}, "operations": []any{map[string]string{"type": "0"}}}}
		case "hostgroup.get":
			result = []any{map[string]string{"groupid": "77", "name": "Managed"}}
			if variant.Load() == 3 {
				result = []any{}
			}
		case "item.get":
			result = []any{
				map[string]string{"itemid": "11", "hostid": "1", "key_": "passive"},
				map[string]string{"itemid": "12", "hostid": "1", "key_": "k", "templateid": "21", "status": "1", "delay": "15s", "history": "2d", "trends": "0"},
			}
			if variant.Load() == 4 {
				result = []any{}
			}
		case "configuration.export":
			result = strings.Replace(exported, `"version":"7.0"`, fmt.Sprintf(`"version":"7.0","date":"2026-11-07T00:00:%02dZ"`, exportClock.Add(1)), 1)
		case "usermacro.get":
			result = []any{map[string]string{"macro": "{$FACTOR}", "value": "5", "type": "0"}}
		case "regexp.get":
			result = []any{map[string]any{"name": "ApiRegex", "expressions": []any{map[string]string{"expression": "^api", "expression_type": "3", "case_sensitive": "1", "exp_delimiter": ","}}}}
		default:
			t.Error(req.Method)
		}
		if variant.Load() == 1 && req.Method == "host.get" {
			result = []any{map[string]any{"hostid": "1", "host": "unexpected-host", "status": "0"}}
		}
		if variant.Load() == 2 && req.Method == "configuration.export" {
			result = `{"zabbix_export":{"version":"7.0","hosts":[]}}`
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer server.Close()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "api-token"), []byte("test-api-token"), 0600)
	os.WriteFile(filepath.Join(dir, "import.json"), []byte(`{"zabbix_export":{"version":"7.0","templates":[{"template":"T","items":[{"key":"k","type":"ZABBIX_ACTIVE","value_type":"FLOAT","delay":"20s"}]}]}}`), 0600)
	cfg := map[string]any{"dataway": map[string]string{"url": "http://127.0.0.1:9"}, "zabbix_api": map[string]any{"url": server.URL, "token_file": "api-token", "hosts": []string{"h"}, "sync_correlations": true}, "imports": []string{"import.json"}, "macros": map[string]string{"{$FACTOR}": "7"}, "templates": []any{map[string]any{"name": "T", "items": []any{map[string]string{"key": "k", "delay": "10s", "history": "1d"}}}}, "hosts": []any{map[string]any{"host": "h", "inventory": map[string]string{"name": "local-name"}, "allowed_ips": []string{"127.0.0.1"}, "items": []any{map[string]any{"key": "k", "enabled": true, "preprocessing": []any{map[string]any{"type": "MULTIPLIER", "parameters": []string{"{$FACTOR}"}}}}}}}}
	b, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "proxy.json")
	os.WriteFile(path, b, 0600)
	c, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := Fetch(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Templates[0].SourceID != "2" {
		t.Fatal("API template ID was not retained", merged.Templates[0])
	}
	if len(merged.Correlations) != 1 || merged.Correlations[0].SourceID != "9" || merged.Correlations[0].Filter.Conditions[1].Group != "Managed" {
		t.Fatal(merged.Correlations)
	}
	snap, err := merged.Compile()
	if err != nil {
		t.Fatal(err)
	}
	endpoint, e := AgentForItem(snap.Hosts[0], Item{AgentInterface: "if2"})
	if e != nil || endpoint.Address != "192.0.2.2:10050" {
		t.Fatal(endpoint, e)
	}
	foundPassive := false
	for _, item := range snap.Hosts[0].Items {
		if item.Key == "passive" {
			foundPassive = item.Mode == "passive" && item.AgentInterface == "if2"
		}
	}
	if !foundPassive {
		t.Fatal("API synchronization lost secondary Agent binding")
	}
	it := snap.Hosts[0].Items[0]
	if snap.Hosts[0].InventoryMode != "AUTOMATIC" || snap.Hosts[0].Inventory["os"] != "api-os" || snap.Hosts[0].Inventory["name"] != "local-name" {
		t.Fatal(snap.Hosts[0].Inventory)
	}
	if snap.Hosts[0].RegularExpressions["ApiRegex"][0].Expression != "^api" {
		t.Fatal(snap.Hosts[0].RegularExpressions)
	}
	if it.Delay != "10s" || it.History != "1d" || !Active(it.Enabled) || it.Trends != "0" || it.Preprocessing[0].Params[0] != "7" {
		t.Fatal(it)
	}
	if AgentConnect(snap.Hosts[0]) != "unencrypted" || !reflect.DeepEqual(AgentAccept(snap.Hosts[0]), []string{"unencrypted"}) {
		t.Fatal(snap.Hosts[0])
	}
	h, err := merged.ExpandHost(merged.Hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Meta.Fields["tls_connect"]) != 1 || len(h.Meta.Fields["tls_accept"]) != 1 {
		t.Fatal("API TLS provenance missing", h.Meta)
	}
	overridden := overlay(h, Host{Transport: "psk", Meta: &Metadata{Fields: map[string][]Location{"transport": {{Source: Source{Kind: "local"}, Path: "hosts[0].transport"}}}}})
	if AgentConnect(overridden) != "psk" || !AgentAccepts(overridden, "psk") || AgentAccepts(overridden, "unencrypted") {
		t.Fatal("legacy local transport did not override API directions", overridden)
	}
	for _, field := range []string{"tls_connect", "tls_accept"} {
		refs := overridden.Meta.Fields[field]
		if len(refs) != 2 || refs[1].Source.Kind != "local" || refs[1].Path != "hosts[0].transport" {
			t.Fatal("transport override source was lost", field, refs)
		}
	}
	overridden = overlay(h, Host{TLSConnect: "psk", TLSAccept: []string{"cert", "psk"}})
	if AgentConnect(overridden) != "psk" || !AgentAccepts(overridden, "cert") || AgentAccepts(overridden, "unencrypted") {
		t.Fatal(overridden)
	}
	refsInventory := h.Meta.Fields["inventory.name"]
	if len(refsInventory) != 2 || refsInventory[0].Source.Kind != "api" || refsInventory[1].Source.Kind != "local" {
		t.Fatal(refsInventory)
	}
	refs := h.Items[0].Meta.Fields["delay"]
	if len(refs) != 3 || refs[0].Source.Kind != "api" || refs[1].Source.Kind != "import" || refs[2].Source.Kind != "local" {
		t.Fatal(refs)
	}
	if refs := h.Items[0].Meta.Fields["trends"]; len(refs) == 0 || refs[len(refs)-1].Path != "item.get.trends" {
		t.Fatal("native host policy provenance missing", refs)
	}
	var previous []Location
	for i := 0; i < 30; i++ {
		stable, err := Fetch(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		refs := stable.Templates[0].Meta.Fields["name"]
		if len(refs) < 2 || !strings.HasSuffix(refs[1].Path, ".template") {
			t.Fatal("technical template name provenance is unstable", refs)
		}
		if i > 0 && !reflect.DeepEqual(previous, refs) {
			t.Fatal("unchanged API content changed its provenance", previous, refs)
		}
		previous = refs
	}
	for _, v := range []int32{1, 2, 3, 4} {
		variant.Store(v)
		if _, err := Fetch(context.Background(), c); err == nil {
			t.Fatal("partial or unexpected API selection accepted", v)
		}
	}
}

func TestAPIProbeVersionAuthenticationSearchBoundsAndRedaction(t *testing.T) {
	for _, version := range []string{"6.0.49", "7.0.32", "7.4.16"} {
		t.Run(version, func(t *testing.T) {
			const token = "api-probe-private-token"
			var rejected atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Method string         `json:"method"`
					Auth   string         `json:"auth"`
					Params map[string]any `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				var result any
				switch request.Method {
				case "apiinfo.version":
					if request.Auth != "" || r.Header.Get("Authorization") != "" {
						t.Error("version discovery transmitted credentials")
					}
					result = version
				case "host.get":
					if version == "7.4.16" {
						if request.Auth != "" || r.Header.Get("Authorization") != "Bearer "+token {
							t.Error("missing bearer authentication")
						}
					} else if request.Auth != token || r.Header.Get("Authorization") != "" {
						t.Error("missing legacy API authentication")
					}
					if request.Params["limit"] != float64(201) || request.Params["search"].(map[string]any)["host"] != "switch" {
						t.Error(request.Params)
					}
					if rejected.Load() {
						json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": -1, "message": "denied " + token}})
						return
					}
					rows := make([]APIHost, 201)
					for i := range rows {
						rows[i] = APIHost{ID: fmt.Sprint(i + 1), Host: fmt.Sprintf("switch-%03d", i), Status: "0"}
					}
					result = rows
				default:
					t.Error(request.Method)
				}
				json.NewEncoder(w).Encode(map[string]any{"result": result})
			}))
			defer server.Close()
			result, err := ProbeAPI(context.Background(), API{URL: server.URL}, token, "switch")
			if err != nil || result.Version != version || !result.Truncated || len(result.Hosts) != 200 {
				t.Fatal(result, err)
			}
			rejected.Store(true)
			if _, err = ProbeAPI(context.Background(), API{URL: server.URL}, token, "switch"); err == nil || strings.Contains(err.Error(), token) {
				t.Fatal("API token leaked in error", err)
			}
		})
	}
}

func TestAPIIncludesTemplatesLinkedOnlyByHostPrototypes(t *testing.T) {
	for _, overrideOnly := range []bool{false, true} {
		t.Run(fmt.Sprint("override-only=", overrideOnly), func(t *testing.T) {
			var exports int
			var denyPrototypeTemplate bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				var result any = []any{}
				switch req.Method {
				case "apiinfo.version":
					result = "7.4.16"
				case "host.get":
					result = []any{map[string]any{"hostid": "1", "host": "owner", "status": "0"}}
				case "configuration.export":
					exports++
					templates := []any{}
					ids, valid := req.Params["options"].(map[string]any)["templates"].([]any)
					if !valid {
						t.Error("native configuration.export requires a template array, including when empty")
					}
					if len(ids) > 0 {
						templates = []any{
							map[string]any{"template": "Child", "templates": []any{map[string]string{"name": "Base"}}},
							map[string]any{"template": "Base", "items": []any{map[string]string{"key": "agent.ping", "type": "ZABBIX_ACTIVE", "value_type": "UNSIGNED"}}},
						}
						if len(ids) != 2 {
							t.Error("prototype template ancestors missing from export", ids)
						}
					}
					prototype := map[string]any{"host": "child-{#NAME}", "templates": []any{map[string]string{"name": "Child"}}}
					rule := map[string]any{"key": "discover.hosts", "type": "ZABBIX_ACTIVE", "host_prototypes": []any{prototype}}
					if overrideOnly {
						delete(prototype, "templates")
						rule["overrides"] = []any{map[string]any{"name": "extra", "step": "1", "operations": []any{map[string]any{"operationobject": "HOST_PROTOTYPE", "operator": "LIKE", "value": "child-", "templates": []any{map[string]string{"name": "Child"}}}}}}
					}
					b, err := json.Marshal(map[string]any{"zabbix_export": map[string]any{"version": "7.4", "templates": templates, "hosts": []any{map[string]any{
						"host": "owner", "discovery_rules": []any{rule},
					}}}})
					if err != nil {
						t.Error(err)
					}
					result = string(b)
				case "template.get":
					if req.Params["filter"] != nil {
						if !denyPrototypeTemplate {
							result = []any{map[string]string{"templateid": "2", "host": "Child"}}
						}
					} else {
						for _, id := range req.Params["templateids"].([]any) {
							parents := []any{}
							if id == "2" {
								parents = []any{map[string]string{"templateid": "3"}}
							}
							result = append(result.([]any), map[string]any{"templateid": id, "parentTemplates": parents})
						}
					}
				case "discoveryrule.get":
					result = []any{map[string]any{"itemid": "10", "hostid": "1", "key_": "discover.hosts"}}
				case "hostprototype.get":
					result = []any{map[string]any{"hostid": "11", "host": "child-{#NAME}", "discoveryRule": map[string]string{"itemid": "10"}}}
				case "usermacro.get", "regexp.get", "discoveryruleprototype.get":
				default:
					t.Error(req.Method)
				}
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
			}))
			defer server.Close()
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("test-token"), 0600); err != nil {
				t.Fatal(err)
			}
			c := &Config{API: &API{URL: server.URL, TokenFile: token, Hosts: []string{"owner"}}, Hosts: []Host{{Name: "owner", Allowed: []string{"127.0.0.1"}}}}
			merged, err := Fetch(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			snap, err := merged.Compile()
			if err != nil {
				t.Fatal(err)
			}
			prototype := snap.Hosts[0].Items[0].Discovery.Hosts[0]
			if overrideOnly {
				prototype.Host.Templates = []string{"Child"}
			}
			child, err := InstantiateHost(prototype, map[string]string{"{#NAME}": "one"})
			if err != nil || child.Name != "child-one" || len(child.Items) != 1 || child.Items[0].Key != "agent.ping" || exports != 2 {
				t.Fatal(child, exports, err)
			}
			denyPrototypeTemplate = true
			if _, err := Fetch(context.Background(), c); err == nil {
				t.Fatal("incomplete prototype template selection was applied")
			}
		})
	}
}

func TestNativeAPIConfigurationSnapshot(t *testing.T) {
	endpoint := os.Getenv("ZABBIX_NATIVE_API_URL")
	if endpoint == "" {
		t.Skip("native configuration matrix API snapshot")
	}
	names := strings.Split(os.Getenv("ZABBIX_NATIVE_API_HOSTS"), ",")
	c := &Config{API: &API{URL: endpoint, TokenFile: os.Getenv("ZABBIX_NATIVE_API_TOKEN"), Hosts: names}}
	for _, name := range names {
		c.Hosts = append(c.Hosts, Host{Name: name, Allowed: []string{"127.0.0.1"}})
	}
	var baseline []*Snapshot
	if path := os.Getenv("ZABBIX_NATIVE_API_BASELINE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var snap Snapshot
		if err = json.Unmarshal(data, &snap); err != nil {
			t.Fatal(err)
		}
		baseline = append(baseline, &snap)
	}
	merged, err := Fetch(context.Background(), c, baseline...)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := merged.Compile()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(os.Getenv("ZABBIX_NATIVE_API_SNAPSHOT"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAPIRenameKeepsSelectionAndLocalPolicyWhenOldNameIsReused(t *testing.T) {
	var phase atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string
			Params struct {
				HostIDs []string `json:"hostids"`
				Filter  struct {
					Hosts []string `json:"host"`
				} `json:"filter"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		actual := "old"
		if phase.Load() > 0 {
			actual = "renamed"
		}
		var result any
		switch request.Method {
		case "apiinfo.version":
			result = "7.0.32"
		case "host.get":
			if phase.Load() > 0 && (len(request.Params.HostIDs) != 1 || request.Params.HostIDs[0] != "1") {
				t.Error("rename reselected by a reusable technical name")
			}
			id := "1"
			if phase.Load() == 2 {
				id = "2"
			}
			result = []any{map[string]any{"hostid": id, "host": actual, "status": "0", "parentTemplates": []any{}}}
		case "item.get":
			key := "k"
			if phase.Load() > 0 {
				key = "renamed.key"
			}
			result = []any{map[string]string{"itemid": "11", "hostid": "1", "key_": key}}
		case "configuration.export":
			key := "k"
			if phase.Load() > 0 {
				key = "renamed.key"
			}
			result = `{"zabbix_export":{"version":"7.0","hosts":[{"host":"` + actual + `","items":[{"key":"` + key + `","type":"ZABBIX_ACTIVE"}]}]}}`
		case "usermacro.get", "regexp.get":
			result = []any{}
		default:
			t.Error("unexpected API method", request.Method)
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("test-api-token"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &Config{API: &API{URL: server.URL, TokenFile: token, Hosts: []string{"old"}}, Dataway: Dataway{URL: "http://127.0.0.1:9"}, Hosts: []Host{{Name: "old", Allowed: []string{"192.0.2.0/24"}, Macros: map[string]string{"{$LOCAL}": "preserved"}}}}
	initial, err := Fetch(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := initial.Compile()
	if err != nil {
		t.Fatal(err)
	}
	baseline.Hosts[0].Items[0].ID = 41
	phase.Store(1)
	renamed, err := Fetch(context.Background(), c, baseline)
	if err != nil {
		t.Fatal(err)
	}
	if len(renamed.Hosts) != 1 || renamed.Hosts[0].Name != "renamed" || renamed.Hosts[0].APISelectionName != "old" || !reflect.DeepEqual(renamed.Hosts[0].Allowed, c.Hosts[0].Allowed) || renamed.Hosts[0].Macros["{$LOCAL}"] != "preserved" {
		t.Fatal("rename detached local authentication/configuration policy", renamed.Hosts)
	}
	if c.Hosts[0].Name != "old" {
		t.Fatal("API merge mutated source configuration")
	}
	next, err := renamed.Compile()
	if err != nil {
		t.Fatal(err)
	}
	projected, _, err := ProjectConfiguration(baseline, next)
	if err != nil || projected.Hosts[0].Items[0].ID != 41 || projected.Hosts[0].Items[0].Key != "renamed.key" || projected.Hosts[0].Items[0].SourceID != baseline.Hosts[0].Items[0].SourceID {
		t.Fatal("API item rename lost native identity", projected, err)
	}
	phase.Store(2)
	if _, err := Fetch(context.Background(), c, next); err == nil {
		t.Fatal("unexpected native ID replaced the selected host")
	}
}

func TestInheritedLLDPolicyHonorsExplicitLocalDiscoveryFields(t *testing.T) {
	apiExport := []byte(`zabbix_export:
  version: '7.4'
  templates:
  - template: T
    discovery_rules:
    - uuid: rule-id
      key: discover
      type: ZABBIX_ACTIVE
      delay: 60s
      lifetime: 1h
      enabled_lifetime_type: DISABLE_NEVER
      filter:
        conditions:
        - macro: '{#ID}'
          value: '^a$'
      item_prototypes:
      - key: 'value[{#ID}]'
        type: ZABBIX_ACTIVE
  hosts:
  - host: h
    templates:
    - name: T
`)
	base := &Config{}
	if err := base.importBytes(apiExport, Source{Kind: "api", Name: "zabbix_api"}); err != nil {
		t.Fatal(err)
	}
	rule := base.Templates[0].Items[0]
	apiRule := apiDiscoveryRule{
		Delay: "15s", Status: "1", Lifetime: "2h", LifetimeType: "0", EnabledLifetimeType: "1",
		Filter: &DiscoveryFilter{EvalType: "0", Conditions: []FilterCondition{{Macro: "{#ID}", Operator: "8", Value: "^b$"}}},
	}
	if err := apiRule.bindPolicy(&base.Hosts[0], rule, "7.4"); err != nil {
		t.Fatal(err)
	}
	local := &Config{}
	if err := local.importBytes([]byte(`zabbix_export:
  version: '7.4'
  templates:
  - template: T
    discovery_rules:
    - key: discover
      filter:
        conditions:
        - macro: '{#ID}'
          value: '^local$'
`), Source{Kind: "import", Name: "local-template.yaml"}); err != nil {
		t.Fatal(err)
	}
	merged := Merge(base, local)
	host, err := merged.ExpandHost(merged.Hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	item := host.Items[0]
	if item.Discovery == nil || item.Mode != "active" || Active(item.Enabled) || item.Delay != "15s" ||
		item.Discovery.Lifetime != "2h" || len(item.Discovery.Prototypes) != 1 ||
		item.Discovery.Filter == nil || len(item.Discovery.Filter.Conditions) != 1 || item.Discovery.Filter.Conditions[0].Value != "^local$" {
		t.Fatalf("local filter and native host settings were not merged: enabled %t, mode %s, delay %s, discovery %+v, filter %+v, fields %+v", Active(item.Enabled), item.Mode, item.Delay, item.Discovery, item.Discovery.Filter, item.Discovery.Meta.Fields)
	}
	refs := item.Discovery.Meta.Fields["lifetime"]
	if len(refs) == 0 || refs[len(refs)-1].Path != "discoveryrule.get.lifetime" {
		t.Fatal("native LLD policy provenance missing", refs)
	}
}

func TestFetchBoundsTemplateParentsBeforeExport(t *testing.T) {
	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprintf("wide=%t", wide), func(t *testing.T) {
			var rounds atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string
					Params json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				var result any
				switch req.Method {
				case "apiinfo.version":
					result = "7.4.0"
				case "host.get":
					result = []any{map[string]any{"hostid": "1", "host": "h", "parentTemplates": []any{map[string]string{"templateid": "1"}}}}
				case "template.get":
					round := rounds.Add(1)
					n := 1
					if wide {
						n = 10_000
					}
					parents := make([]map[string]string, n)
					for i := range parents {
						parents[i] = map[string]string{"templateid": fmt.Sprint(int(round) + i + 1)}
					}
					result = []any{map[string]any{"templateid": fmt.Sprint(round), "parentTemplates": parents}}
				default:
					t.Errorf("unexpected method %s", req.Method)
				}
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
			}))
			defer server.Close()
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte("token"), 0600); err != nil {
				t.Fatal(err)
			}
			c := Config{API: &API{URL: server.URL, TokenFile: file, Hosts: []string{"h"}}}
			if _, err := Fetch(context.Background(), &c); err == nil || !strings.Contains(err.Error(), "limit exceeded") {
				t.Fatal(err)
			}
			want := int32(64)
			if wide {
				want = 1
			}
			if rounds.Load() != want {
				t.Fatalf("%d rounds, want %d", rounds.Load(), want)
			}
		})
	}
}

func TestBulkAPISelectorsAndExportsAreBatched(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string                     `json:"method"`
			Params map[string]json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		var result any
		if req.Method == "configuration.export" {
			var opts struct{ Hosts, Templates []string }
			if err := json.Unmarshal(req.Params["options"], &opts); err != nil ||
				len(opts.Hosts) > apiExportBatchSize || len(opts.Templates) > apiExportBatchSize {
				t.Errorf("invalid export batch: %v, %v", opts, err)
			}
			hosts, templates := []map[string]string{}, []map[string]string{}
			for _, id := range opts.Hosts {
				hosts = append(hosts, map[string]string{"host": id})
			}
			for _, id := range opts.Templates {
				templates = append(templates, map[string]string{"template": id})
			}
			body, err := json.Marshal(map[string]any{"zabbix_export": map[string]any{
				"version": "7.4", "hosts": hosts, "templates": templates,
				"triggers": []map[string]string{{"name": "cross-host", "expression": "last(/host-0/k)>0"}},
			}})
			if err != nil {
				t.Error(err)
			}
			result = string(body)
		} else {
			var ids []string
			for _, key := range []string{"hostids", "templateids", "discoveryids", "triggerids", "groupids"} {
				if raw, ok := req.Params[key]; ok {
					if err := json.Unmarshal(raw, &ids); err != nil {
						t.Error(err)
					}
				}
			}
			if raw, ok := req.Params["filter"]; ok {
				var filter map[string][]string
				if err := json.Unmarshal(raw, &filter); err != nil {
					t.Error(err)
				}
				ids = filter["host"]
			}
			if len(ids) == 0 || len(ids) > apiGetBatchSize {
				t.Errorf("invalid %s batch of %d selectors", req.Method, len(ids))
			}
			result = ids
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"result": result}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client := &apiClient{endpoint: server.URL, http: server.Client(), version: "7.4.0"}
	ctx := context.Background()
	ids := make([]string, 2*apiGetBatchSize+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("host-%d", i)
	}
	for _, tc := range []struct{ method, selector string }{
		{"host.get", "filter.host"}, {"host.get", "hostids"}, {"template.get", "templateids"},
		{"item.get", "hostids"}, {"trigger.get", "hostids"}, {"trigger.get", "triggerids"},
		{"discoveryrule.get", "hostids"}, {"discoveryruleprototype.get", "hostids"},
		{"itemprototype.get", "discoveryids"}, {"triggerprototype.get", "discoveryids"},
		{"hostprototype.get", "discoveryids"}, {"hostgroup.get", "groupids"},
	} {
		t.Run(tc.method+"/"+tc.selector, func(t *testing.T) {
			query := map[string]any{tc.selector: ids}
			if tc.selector == "filter.host" {
				query = map[string]any{"filter": map[string]any{"host": ids}}
			}
			var got []string
			if err := getAPI(ctx, client, tc.method, query, &got); err != nil || !reflect.DeepEqual(got, ids) {
				t.Fatalf("merged %d of %d selectors: %v", len(got), len(ids), err)
			}
		})
	}
	templates := make([]string, apiExportBatchSize+1)
	for i := range templates {
		templates[i] = fmt.Sprintf("template-%d", i)
	}
	doc, err := exportAPI(ctx, client, ids, templates)
	if err != nil || len(doc.Hosts) != len(ids) || len(doc.Templates) != len(templates) || len(doc.Triggers) != 1 {
		t.Fatalf("incomplete merged export: %d hosts, %d templates, %d triggers: %v", len(doc.Hosts), len(doc.Templates), len(doc.Triggers), err)
	}
	for i, host := range doc.Hosts {
		if host.Host != ids[i] {
			t.Fatalf("unexpected host order at %d: %s", i, host.Host)
		}
	}
}

func TestExpandHostDetachesNestedAPIPolicyValues(t *testing.T) {
	disabled := false
	filter := &DiscoveryFilter{Conditions: []FilterCondition{{Macro: "{#N}", Value: "original"}}}
	c := Config{Hosts: []Host{{
		Name: "h",
		Items: []Item{{Key: "rule", SourceID: "source-rule", Discovery: &Discovery{
			Prototypes: []Item{{Key: "child", SourceID: "source-child", Discovery: &Discovery{}}},
		}}},
		apiItems: map[string]apiObjectBinding{
			"rule": {definition: "source-rule", native: "api-rule", prototypes: &apiPrototypeBindings{
				items: map[string]apiObjectBinding{
					"child": {definition: "source-child", native: "api-child", policy: &apiHostPolicy{
						enabled:   &disabled,
						discovery: &apiDiscoveryPolicy{replaceFilter: true, filter: filter},
					}},
				},
			}},
		},
	}}}
	a, err := c.ExpandHost(c.Hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	child := &a.Items[0].Discovery.Prototypes[0]
	if Active(child.Enabled) || child.Discovery.Filter.Conditions[0].Value != "original" {
		t.Fatal("policy was not applied")
	}
	*child.Enabled = true
	child.Discovery.Filter.Conditions[0].Value = "changed"
	b, err := c.ExpandHost(c.Hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	again := b.Items[0].Discovery.Prototypes[0]
	if Active(again.Enabled) || again.Discovery.Filter.Conditions[0].Value != "original" || disabled {
		t.Fatal("expansion wrote into the shared policy")
	}
}
