package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestHostPrototypeGenerationProjectionAndLostLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Unix()
	owner := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "discover.hosts", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1h", EnabledLifetimeType: "DISABLE_IMMEDIATELY", Hosts: []config.HostPrototype{{ID: "child", Host: config.Host{Name: "child-{#NAME}", Templates: []string{"T"}, Groups: []string{"Discovered/{#NAME}"}}}}}}}}
	c := &config.Config{HostObjects: &config.HostObjects{}, Hosts: []config.Host{owner}, Templates: []config.Template{{Name: "T", Items: []config.Item{{Key: "agent.ping", Mode: "active", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "ping", Expression: `last(/T/agent.ping)>0`}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(snap); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/state"
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	feedSemantic(t, e, snap, "discover.hosts", `[{"{#NAME}":"one"}]`, now, 0)
	current, err := s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts) != 2 {
		t.Fatal(current, err)
	}
	child := current.Hosts[1]
	id := child.Items[0].ID
	if child.Name != "child-one" || child.Groups[0] != "Discovered/one" || id == 0 || child.Triggers[0].Expression != `last(/child-one/agent.ping)>0` {
		t.Fatal(child)
	}
	if len(child.Items) <= 1 || !child.Items[1].HostObjectItem {
		t.Fatal("discovered host is missing its host-object checks")
	}
	feedSemantic(t, e, current, "discover.hosts", `[{"{#NAME}":"one"}]`, now, 1)
	if unchanged, err := s.Snapshot(ctx, 0); err != nil || unchanged.Revision != current.Revision {
		t.Fatal("identical discovery republished the discovered host", err)
	}
	value := "1"
	if _, failed, err := s.Accept(ctx, current, child.Name, "", []wire.Value{{Key: "agent.ping", Value: &value, Clock: now}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	if kinds := eventKinds(t, drainSemantic(t, e)); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
	// A service-only publication retains generated hosts and IDs; a conflicting
	// configured hostname is rejected by the same preview/commit projection.
	c.Timezone = "UTC"
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	projected, _, err := config.ProjectConfiguration(current, next)
	if err != nil || len(projected.Hosts) != 2 {
		t.Fatal(projected, err)
	}
	c.Hosts = append(c.Hosts, config.Host{Name: "child-one", Allowed: []string{"127.0.0.1"}})
	conflict, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = config.ProjectConfiguration(current, conflict); err == nil {
		t.Fatal("configured host took ownership of discovered host")
	}
	c.Hosts = c.Hosts[:1]
	feedSemantic(t, e, current, "discover.hosts", `[]`, now+1, 0)
	current, err = s.Snapshot(ctx, 0)
	if err != nil || config.Active(current.Hosts[1].Enabled) {
		t.Fatal(current, err)
	}
	if _, failed, err := s.Accept(ctx, current, child.Name, "", []wire.Value{{Key: "agent.ping", Value: &value, Clock: now + 2}}); err != nil || failed != 1 {
		t.Fatal("disabled discovered host accepted values", failed, err)
	}
	s.Close()
	s, err = store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	feedSemantic(t, e, current, "discover.hosts", `[{"{#NAME}":"one"}]`, now+3, 0)
	current, err = s.Snapshot(ctx, 0)
	if err != nil || !config.Active(current.Hosts[1].Enabled) || current.Hosts[1].Items[0].ID != id {
		t.Fatal(current, err)
	}
	feedSemantic(t, e, current, "discover.hosts", `[]`, now+4, 0, time.Now().Unix()+3601)
	current, err = s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts) != 1 {
		t.Fatal(current, err)
	}
	problems, err := s.Problems(ctx)
	if err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
}

func TestHostPrototypeTemplateInventoryOverrides(t *testing.T) {
	owner := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "discover.hosts", ValueType: "text", Discovery: &config.Discovery{Hosts: []config.HostPrototype{{ID: "child", Host: config.Host{Name: "child-{#NAME}", Templates: []string{"Base"}}}}, Overrides: []config.DiscoveryOverride{{Name: "extra", Step: "1", Operations: []config.OverrideOperation{{Object: "3", Operator: "EQUAL", Value: "child-a", Templates: []config.TemplateLink{{Name: "Extra"}}, Inventory: &config.InventoryOverride{Mode: "AUTOMATIC"}, Tags: []config.Tag{{Tag: "role", Value: "{#NAME}"}}}}}}}}}}
	c := config.Config{Hosts: []config.Host{owner}, Templates: []config.Template{{Name: "Base", Macros: map[string]string{"{$BASE}": "base"}, Items: []config.Item{{Key: "base[{$BASE}]", ValueType: "uint"}}}, {Name: "Extra", Macros: map[string]string{"{$EXTRA}": "extra"}, Items: []config.Item{{Key: "extra[{$EXTRA}]", ValueType: "uint"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir()+"/state", 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	feedSemantic(t, e, snap, "discover.hosts", `[{"{#NAME}":"a"}]`, time.Now().Unix(), 0)
	current, err := s.Snapshot(context.Background(), 0)
	if err != nil || len(current.Hosts) != 2 {
		t.Fatal(current, err)
	}
	child := current.Hosts[1]
	if child.InventoryMode != "AUTOMATIC" || len(child.Items) != 2 || !child.Tags.Has("role", "a") || child.Items[0].Key != "base[base]" || child.Items[1].Key != "extra[extra]" {
		t.Fatal(child)
	}
	// The owner snapshot remains immutable; one row cannot add links to later rows.
	if len(snap.Hosts[0].Items[0].Discovery.Hosts[0].Host.Templates) != 1 {
		t.Fatal("prototype mutated")
	}
	c.Templates[1].Items = append(c.Templates[1].Items, config.Item{Key: "new-extra", ValueType: "uint"})
	updated, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	projected, impact, err := config.ProjectConfiguration(current, updated)
	if err != nil || impact.Reset != 0 {
		t.Fatal(impact, err)
	}
	if err = s.Apply(context.Background(), projected); err != nil {
		t.Fatal(err)
	}
	refreshed, err := s.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	child = refreshed.Hosts[1]
	if len(child.Items) != 3 || len(child.Templates) != 2 || child.InventoryMode != "AUTOMATIC" || !child.Tags.Has("role", "a") {
		t.Fatal("template refresh lost applied host overrides", child)
	}
	c.Templates[1].Items[0].Preprocessing = []config.Step{{Type: "UNSUPPORTED_OPERATION"}}
	invalid, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(invalid); err == nil {
		t.Fatal("unsupported override-only template passed validation")
	}

}

func TestNestedDiscoveryDurableRowsProjectionAndCascade(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Unix()
	c := &config.Config{}
	body := `{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","discovery_rules":[{"name":"root","key":"databases","type":"ZABBIX_ACTIVE","lifetime_type":"DELETE_IMMEDIATELY","lld_macro_paths":[{"lld_macro":"{#DB}","path":"$.database"}]},{"name":"child {#DB}","key":"tables[{#DB}]","type":"NESTED","parent_discovery_rule":{"key":"databases"},"lifetime_type":"DELETE_IMMEDIATELY","preprocessing":[{"type":"JSONPATH","parameters":["$.tables"]}],"lld_macro_paths":[{"lld_macro":"{#TABLE}","path":"$.name"}],"item_prototypes":[{"key":"table[{#DB},{#TABLE}]","type":"ZABBIX_ACTIVE"},{"key":"retired[{#DB},{#TABLE}]","type":"ZABBIX_ACTIVE"}]}]}]}}`
	if err := c.ImportBytes([]byte(body)); err != nil {
		t.Fatal(err)
	}
	c.Hosts[0].Allowed = []string{"127.0.0.1"}
	c.Hosts[0].Macros = map[string]string{
		"{$FILTER}": `^[abc]$`, `{$FILTER:"one"}`: `^drop$`,
		"{$OVERRIDE}": `^a$`, `{$OVERRIDE:"one"}`: `^b$`,
	}
	nested := c.Hosts[0].Items[0].Discovery.Prototypes[0].Discovery
	nested.Prototypes[0].Name = "table {#DB}/{#TABLE}"
	nested.Filter = &config.DiscoveryFilter{
		Conditions: []config.FilterCondition{{Macro: "{#TABLE}", Value: `{$FILTER:"{#DB}"}`}},
	}
	nested.Overrides = []config.DiscoveryOverride{{
		Name: "poll faster", Step: "1",
		Filter: &config.DiscoveryFilter{
			Conditions: []config.FilterCondition{{Macro: "{#TABLE}", Value: `{$OVERRIDE:"{#DB}"}`}},
		},
		Operations: []config.OverrideOperation{{
			Object: "ITEM_PROTOTYPE", Operator: "REGEXP", Value: "^table",
			Period: &struct {
				Value string `yaml:"delay" json:"delay"`
			}{"2s"},
		}},
	}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	statePath := t.TempDir() + "/state"
	s, err := store.Open(statePath, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer func() { e.Close() }()
	value := `[{"database":"one","tables":[{"name":"a"},{"name":"b","{#DB}":"shadow"},{"name":"drop"}]},{"database":"two","tables":[{"name":"c"}]}]`
	if _, failed, err := s.Accept(ctx, snap, "h", "", []wire.Value{{Key: "databases", Value: &value, Clock: now}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Status(ctx); err != nil || status["inbox"] != 2 {
		t.Fatalf("full inbox must commit nested rules atomically: %v, %v", status, err)
	}
	s.Close()
	e.Close()
	s, err = store.Open(statePath, 1000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: s}
	drainSemantic(t, e)
	current, err := s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]int64{}
	for _, it := range current.Hosts[0].Items {
		keys[it.Key] = it.ID
		if it.Key == "table[one,a]" && it.Delay != "2s" || it.Key == "table[one,b]" && it.Delay == "2s" {
			t.Fatalf("nested override did not use its literal user macro context: %s delay=%s", it.Key, it.Delay)
		}
	}
	for _, key := range []string{"tables[one]", "tables[two]", "table[one,a]", "table[one,b]", "table[two,c]"} {
		if keys[key] == 0 {
			t.Fatal("missing nested item", key, keys)
		}
	}
	if keys["table[one,drop]"] != 0 {
		t.Fatal("nested filter expanded the LLD token inside its user macro context", keys)
	}
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	projected, impact, err := config.ProjectConfiguration(current, next)
	if err != nil || impact.Reset != 0 {
		t.Fatal(projected, impact, err)
	}
	if err = s.Apply(ctx, projected); err != nil {
		t.Fatal(err)
	}
	current, _ = s.Snapshot(ctx, 0)
	if len(current.Hosts[0].Items) != len(keys) {
		t.Fatal("publication lost nested descendants", current.Hosts[0].Items)
	}
	// Deleting a leaf prototype must prune it from every materialized nested
	// rule without waiting for another root value or recreating sibling items.
	child := c.Hosts[0].Items[0].Discovery.Prototypes[0].Discovery
	child.Prototypes = child.Prototypes[:1]
	next, err = c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	current, err = s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts[0].Items) != len(keys)-3 {
		t.Fatal("nested prototype deletion retained stale items", current, err)
	}
	for _, item := range current.Hosts[0].Items {
		if item.ID != keys[item.Key] {
			t.Fatalf("unaffected item %s changed ID to %d", item.Key, item.ID)
		}
	}
	feedSemantic(t, e, current, "databases", `[]`, now+1, 0)
	current, err = s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts[0].Items) != 1 {
		t.Fatal("deletion left orphan descendants", current, err)
	}
}

func TestNestedDiscoveryOnTemplateOfDiscoveredHost(t *testing.T) {
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, SemanticsVersion: "7.4", Items: []config.Item{{Key: "hosts", ValueType: "text", Discovery: &config.Discovery{Hosts: []config.HostPrototype{{Host: config.Host{Name: "child-{#NAME}", Templates: []string{"T"}}}}}}}}}, Templates: []config.Template{{Name: "T", Items: []config.Item{{Key: "children[{#NAME}]", Mode: "nested", ValueType: "text", Preprocessing: []config.Step{{Type: "JSONPATH", Params: []string{"$.rows"}}}, Discovery: &config.Discovery{Lifetime: "1h", EnabledLifetimeType: "DISABLE_NEVER", Prototypes: []config.Item{{Key: "leaf[{#NAME},{#LEAF}]", Mode: "active", ValueType: "uint"}}}}}}}}
	disabled := false
	c.Templates[0].Items[0].Discovery.Hosts = []config.HostPrototype{{
		Host: config.Host{Name: "leaf-host-{#LEAF}", Enabled: &disabled},
	}}
	c.Hosts[0].Items[0].Discovery.LifetimeType = "DELETE_IMMEDIATELY"
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir()+"/state", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer e.Close()
	feedSemantic(t, e, snap, "hosts", `[{"{#NAME}":"one","rows":[{"{#LEAF}":"a"}]}]`, time.Now().Unix(), 0)
	current, err := s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts) != 3 {
		t.Fatal("failed to materialize the child and grandchild hosts", err)
	}
	keys := map[string]bool{}
	for _, item := range current.Hosts[1].Items {
		keys[item.Key] = true
	}
	if !keys["children[one]"] || !keys["leaf[one,a]"] {
		t.Fatal(keys)
	}
	c.Templates[0].Items = append(c.Templates[0].Items, config.Item{Key: "extra", Mode: "active", ValueType: "uint"})
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	projected, impact, err := config.ProjectConfiguration(current, next)
	if err != nil || impact.Reset != 0 || len(projected.Hosts) != 3 {
		t.Fatal("template update discarded discovered graph", impact, err)
	}
	if err = s.Apply(ctx, projected); err != nil {
		t.Fatal(err)
	}
	current, err = s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]int64{}
	for _, it := range current.Hosts[1].Items {
		before[it.Key] = it.ID
	}
	feedSemantic(t, e, current, "hosts", `[{"{#NAME}":"one","rows":[{"{#LEAF}":"b"}]}]`, time.Now().Unix()+1, 0)
	current, err = s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int64{}
	for _, it := range current.Hosts[1].Items {
		found[it.Key] = it.ID
	}
	if found["leaf[one,a]"] != before["leaf[one,a]"] || found["leaf[one,b]"] == 0 || len(found) != 4 {
		t.Fatal("rediscovery lost retained nested resources", found, before)
	}
	if hostByName(current, "leaf-host-a") == nil || hostByName(current, "leaf-host-b") == nil {
		t.Fatal("nested host prototypes were not materialized")
	}
	feedSemantic(t, e, current, "hosts", `[]`, time.Now().Unix()+2, 0)
	current, err = s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts) != 1 || current.Hosts[0].Name != "h" {
		t.Fatal("removing the parent host left an orphaned descendant", err)
	}
}

// Publishing a template applies its fields immediately, but copied owner macros
// remain the values from the last discovery until a new row is processed.
func TestDiscoveredHostMacroRefreshTiming(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{Macros: map[string]string{"{$GLOBAL}": "43"}, Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$OWNER}": "13"}, Templates: []string{"Root"}, Items: []config.Item{{Key: "hosts", ValueType: "text", Discovery: &config.Discovery{Hosts: []config.HostPrototype{{Host: config.Host{Name: "child-{#NAME}", Templates: []string{"Child"}}}}}}}}}, Templates: []config.Template{{Name: "Root", Macros: map[string]string{"{$SCOPE}": "23"}}, {Name: "Child", Macros: map[string]string{"{$SCOPE}": "31"}, Items: []config.Item{{Key: "value", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"{$OWNER}"}}}}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(t.TempDir()+"/state", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err = state.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: state}
	defer e.Close()
	now := time.Now().Unix()
	feedSemantic(t, e, snap, "hosts", `[{"{#NAME}":"one"}]`, now, 0)
	current, err := state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := current.Hosts[1]
	valueID := func(h config.Host) int64 {
		for _, it := range h.Items {
			if it.Key == "value" {
				return it.ID
			}
		}
		return 0
	}
	id := valueID(child)
	if child.Macros["{$OWNER}"] != "13" || child.Macros["{$SCOPE}"] != "31" || child.Macros["{$GLOBAL}"] != "43" || len(child.DeclaredMacroKeys) != 1 || child.DeclaredMacroKeys[0] != "{$OWNER}" {
		t.Fatal("owner template/global values were promoted to direct macros", child)
	}
	c.Hosts[0].Macros["{$OWNER}"] = "19"
	c.Templates[1].Items = append(c.Templates[1].Items, config.Item{Key: "extra", ValueType: "uint"})
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	current, err = state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	child = current.Hosts[1]
	if len(child.Items) != 2 || child.Macros["{$OWNER}"] != "13" || valueID(child) != id {
		t.Fatal("publication changed copied macros or removed identity", child)
	}
	value := "2"
	if _, bad, err := state.Accept(ctx, current, child.Name, "", []wire.Value{{Key: "value", Value: &value, Clock: now + 1}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	drainSemantic(t, e)
	history, err := state.History(ctx, id, 0, 1)
	if err != nil || len(history) != 1 || history[0].Value != "26" {
		t.Fatal(history, err)
	}
	feedSemantic(t, e, current, "hosts", `[{"{#NAME}":"one"}]`, now+2, 0)
	current, err = state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	child = current.Hosts[1]
	if child.Macros["{$OWNER}"] != "19" || valueID(child) != id || child.DiscoveryDefinition == nil {
		t.Fatal(child)
	}
	if _, bad, err := state.Accept(ctx, current, child.Name, "", []wire.Value{{Key: "value", Value: &value, Clock: now + 3}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	drainSemantic(t, e)
	history, err = state.History(ctx, id, 0, 1)
	if err != nil || len(history) != 1 || history[0].Value != "38" {
		t.Fatal(history, err)
	}
}

func TestHostRenameKeepsLateCollectionAndProblemState(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "hosts", ValueType: "text", Discovery: &config.Discovery{Hosts: []config.HostPrototype{{ID: "p", Host: config.Host{Name: "child-{#ID}", Templates: []string{"T"}}}}}}}}}, Templates: []config.Template{{Name: "T", Items: []config.Item{{Key: "base", ValueType: "uint"}}, Triggers: []config.Trigger{{Name: "Base", EventName: "Problem {HOST.HOST}", Expression: "last(//base)>0", ManualClose: true}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir() + "/state"
	state, err := store.Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { state.Close() }()
	if err = state.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: state}
	defer func() { e.Close() }()
	now := time.Now().Unix()
	row := `[{"{#ID}":"a"}]`
	feedSemantic(t, e, snap, "hosts", row, now, 0)
	old, err := state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	value := "2"
	if _, bad, err := state.Accept(ctx, old, "child-a", "", []wire.Value{{Key: "base", Value: &value, Clock: now}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	created := drainSemantic(t, e)
	var problemStream string
	for _, result := range created {
		for _, output := range result.Outputs {
			if output.TriggerID != "" {
				problemStream = output.Stream
			}
		}
	}
	problems, err := state.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	fault := problems[0].Fault
	c.Hosts[0].Items[0].Discovery.Hosts[0].Host.Name = "renamed-{#ID}"
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, next, "hosts", row, now+1, 0)
	current, err := state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var before, after config.Host
	for _, h := range old.Hosts {
		if h.Name == "child-a" {
			before = h
		}
	}
	for _, h := range current.Hosts {
		if h.Name == "renamed-a" {
			after = h
		}
	}
	if after.Name == "" || after.Items[0].ID != before.Items[0].ID {
		t.Fatal("renaming recreated item", before, after)
	}
	// A passive job accepted after the rename still belongs to its old immutable
	// snapshot. It must contribute history without reopening the same problem.
	if _, bad, err := state.AcceptCollected(ctx, old, "child-a", []wire.Value{{Key: "base", Value: &value, Clock: now + 2}}, nil, ""); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	for _, r := range drainSemantic(t, e) {
		if len(r.Outputs) > 1 {
			t.Fatal("late collection duplicated problem", r.Outputs)
		}
	}
	e.Close()
	state.Close()
	state, err = store.Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: state}
	problems, err = state.Problems(ctx)
	if err != nil || len(problems) != 1 || problems[0].Host != "renamed-a" || problems[0].Fault != fault || problems[0].Name != "Problem child-a" {
		t.Fatal(problems, err)
	}
	current, err = state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	value = "0"
	if _, bad, err := state.Accept(ctx, current, "renamed-a", "", []wire.Value{{Key: "base", Value: &value, Clock: now + 3}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	results := drainSemantic(t, e)
	kinds := eventKinds(t, results)
	if len(kinds) != 1 || kinds[0] != "trigger_recovery" {
		t.Fatal(kinds)
	}
	for _, result := range results {
		for _, output := range result.Outputs {
			if output.TriggerID != "" && (problemStream == "" || output.Stream != problemStream) {
				t.Fatal("rename broke problem delivery ordering", output.Stream, problemStream)
			}
		}
	}
	points := eventPoints(t, results)
	if len(points) != 1 || points[0].GetTag("host") != "renamed-a" || points[0].GetTag("df_fault_id") != fault {
		t.Fatal("recovery lost the current name or original fault association", points)
	}
	problems, err = state.Problems(ctx)
	if err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
}

// Changing "create enabled" must not schedule nested work for an existing
// disabled host; such work previously could poison the durable inbox.
func TestDisabledDiscoveredHostDoesNotQueueNestedWork(t *testing.T) {
	disabled := false
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "hosts", ValueType: "text", Discovery: &config.Discovery{Hosts: []config.HostPrototype{{ID: "p", Host: config.Host{Name: "child-{#ID}", Enabled: &disabled, Templates: []string{"T"}}}}}}}}}, Templates: []config.Template{{Name: "T", Items: []config.Item{{Key: "children", Mode: "nested", ValueType: "text", Preprocessing: []config.Step{{Type: "JSONPATH", Params: []string{"$.children"}}}, Discovery: &config.Discovery{Prototypes: []config.Item{{Key: "leaf[{#LEAF}]", ValueType: "uint"}}}}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(t.TempDir()+"/state", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	ctx := context.Background()
	if err = state.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: state}
	defer e.Close()
	row := `[{"{#ID}":"a","children":[{"{#LEAF}":"x"}]}]`
	clock := time.Now().Unix()
	feedSemantic(t, e, snap, "hosts", row, clock, 0)
	enabled := true
	c.Hosts[0].Items[0].Discovery.Hosts[0].Host.Enabled = &enabled
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, next, "hosts", row, clock+1, 0)
	current, err := state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Hosts) != 2 || config.Active(current.Hosts[1].Enabled) || len(current.Hosts[1].Items) != 1 {
		t.Fatal("create status changed an existing host or ran its nested rule", current.Hosts)
	}
	status, err := state.Status(ctx)
	if err != nil || status["inbox"] != 0 {
		t.Fatal(status, err)
	}
}

func TestReusedHostNameDoesNotAliasRenamedHost(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "hosts", ValueType: "text", Discovery: &config.Discovery{Hosts: []config.HostPrototype{{ID: "p", Host: config.Host{Name: "node-{#ID}", Templates: []string{"T"}}}}}}}}}, Templates: []config.Template{{Name: "T", Items: []config.Item{{Key: "base", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "t", Expression: "last(/T/base)>0"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(t.TempDir()+"/state", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err = state.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: state}
	defer e.Close()
	now := time.Now().Unix()
	rows := `[{"{#ID}":"a","{#ALIAS}":"alias-a"}]`
	feedSemantic(t, e, snap, "hosts", rows, now, 0)
	old, err := state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	value := "2"
	if _, bad, err := state.Accept(ctx, old, "node-a", "", []wire.Value{{Key: "base", Value: &value, Clock: now}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	drainSemantic(t, e)
	disabled := false
	proto := &c.Hosts[0].Items[0].Discovery.Hosts[0]
	proto.Host.Name = "{#ALIAS}"
	proto.Host.Enabled = &disabled
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, next, "hosts", `[{"{#ID}":"a","{#ALIAS}":"alias-a"},{"{#ID}":"b","{#ALIAS}":"node-a"}]`, now+1, 0)
	current, err := state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, current, "hosts", `[{"{#ID}":"a","{#ALIAS}":"alias-a"},{"{#ID}":"b","{#ALIAS}":"node-a"}]`, now+2, 0)
	current, err = state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var renamed, reused config.Host
	for _, h := range current.Hosts {
		if h.Name == "alias-a" {
			renamed = h
		}
		if h.Name == "node-a" {
			reused = h
		}
	}
	if renamed.Name == "" || reused.Name == "" || config.HostIdentity(renamed) == config.HostIdentity(reused) || renamed.Items[0].ID == reused.Items[0].ID {
		t.Fatal("reused name aliased original identity", renamed, reused)
	}
	c.Hosts[0].Macros = map[string]string{"{$UNUSED}": "1"}
	next, err = c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, bad, err := state.AcceptCollected(ctx, old, "node-a", []wire.Value{{Key: "base", Value: &value, Clock: now + 3}}, nil, ""); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	drainSemantic(t, e)
	problems, err := state.Problems(ctx)
	if err != nil || len(problems) != 1 || problems[0].Host != "alias-a" {
		t.Fatal("old problem leaked to reused name", problems, err)
	}
	if err := state.SetDiscoveredState(ctx, store.DiscoveredStateRequest{Host: "node-a", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	current, err = state.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	value = "9"
	if _, bad, err := state.Accept(ctx, current, "node-a", "", []wire.Value{{Key: "base", Value: &value, Clock: now + 4}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	drainSemantic(t, e)
	problems, err = state.Problems(ctx)
	if err != nil || len(problems) != 2 || problems[0].Fault == problems[1].Fault {
		t.Fatal("same-batch rename rewrote the new host's own references", problems, err)
	}

	history, err := state.History(ctx, reused.Items[0].ID, 0, 10)
	if err != nil || len(history) != 1 || history[0].Value != "9" {
		t.Fatal("new host inherited old history", history, err)
	}
}

func BenchmarkNestedRowMaterialization(b *testing.B) {
	var rows []map[string]any
	for i := 0; i < 180; i++ {
		rows = append(rows, map[string]any{"{#DB}": fmt.Sprint(i), "tables": []map[string]string{{"{#TABLE}": "data"}}})
	}
	body, _ := json.Marshal(rows)
	d := &config.Discovery{}
	for i := 0; i < 24; i++ {
		d.Prototypes = append(d.Prototypes, config.Item{Key: fmt.Sprintf("metric%d[{#DB},{#TABLE}]", i), ValueType: "uint", Delay: "30s", Mode: "active"})
	}
	h := config.Host{Name: "benchmark", SemanticsVersion: "7.4"}
	rule := config.Item{ID: 1, Key: "databases", Mode: "active", Discovery: &config.Discovery{Prototypes: []config.Item{
		{Key: "tables[{#DB}]", Mode: "nested", ValueType: "text", Discovery: d},
	}}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := discover(&h, rule, string(body), 100, nil, 1); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRediscoverHostsWithUnrelatedHosts(b *testing.B) {
	h := config.Host{Name: "owner", SemanticsVersion: "7.4"}
	rule := config.Item{ID: 1, Discovery: &config.Discovery{Hosts: []config.HostPrototype{{
		ID: "prototype", Host: config.Host{Name: "device-{#ID}", Allowed: []string{"127.0.0.1"}},
	}}}}
	existing := make([]config.Host, 0, 1270)
	for i := range 1200 {
		existing = append(existing, config.Host{Name: fmt.Sprintf("unrelated-%d", i)})
	}
	var rows []map[string]string
	for i := range 70 {
		id := fmt.Sprint(i)
		rows = append(rows, map[string]string{"{#ID}": id})
		name := "device-" + id
		existing = append(existing, config.Host{Name: name, DiscoveryIdentity: name,
			DiscoveryOwner: h.Name, DiscoveryParent: rule.ID, DiscoveryPrototype: "prototype"})
	}
	body, _ := json.Marshal(rows)
	value := string(body)
	b.ReportAllocs()
	for b.Loop() {
		got, err := discover(&h, rule, value, 100, existing, 1)
		if err != nil || len(got.Hosts) != len(rows) {
			b.Fatal("rediscovery failed", err)
		}
	}
}
