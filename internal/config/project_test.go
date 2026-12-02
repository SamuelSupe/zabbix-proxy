package config

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func projectionFixture() (*Snapshot, *Snapshot) {
	rule := Item{ID: 1, Key: "discover", OriginalKey: "discover", Mode: "active", ValueType: "text", Delay: "1m", History: "1d", Discovery: &Discovery{Lifetime: "1d", Prototypes: []Item{{Key: "row[{#N}]", Name: `Limit {$LIMIT:"{#N}"}`}}}}
	current := &Snapshot{Revision: 4, Hash: "old", Hosts: []Host{{Name: "h", Macros: map[string]string{"{$LIMIT}": "5"}, Items: []Item{rule, {ID: 2, Key: "row[a]", OriginalKey: "row[a]", DiscoveryParent: 1, DiscoverySeen: 100, Tags: Tags{"zone": {"a"}}}}, Triggers: []Trigger{{ID: "derived", DiscoveryParent: 1, Expression: "last(//row[a])>0", Dependencies: []string{"parent"}}}}}}
	b, _ := json.Marshal(current)
	var next Snapshot
	json.Unmarshal(b, &next)
	next.Hash = "new"
	next.Revision = 0
	next.Hosts[0].Items = next.Hosts[0].Items[:1]
	next.Hosts[0].Items[0].ID = 0
	next.Hosts[0].Triggers = nil
	return current, &next
}
func TestProjectionRetainsExistingInstancesUntilRediscoveryAndIsDetached(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*Snapshot)
		retained bool
		reason   string
	}{
		{"host address", func(s *Snapshot) { s.Hosts[0].Address = "127.0.0.2:10050" }, true, "unchanged_rule"},
		{"macros", func(s *Snapshot) { s.Hosts[0].Macros = map[string]string{"{$LIMIT}": "10"} }, true, "macro_context_changed"},
		{"unrelated macro", func(s *Snapshot) { s.Hosts[0].Macros["{$AGENT.TIMEOUT}"] = "3s" }, true, "unchanged_rule"},
		{"macro regex context", func(s *Snapshot) { s.Hosts[0].Macros[`{$LIMIT:regex:"^a"}`] = "10" }, true, "macro_context_changed"},
		{"rule", func(s *Snapshot) { s.Hosts[0].Items[0].Discovery.Lifetime = "2d" }, true, "rule_changed"},
		{"remove rule", func(s *Snapshot) { s.Hosts[0].Items = nil }, false, "rule_removed"},
		{"remove host", func(s *Snapshot) { s.Hosts = nil }, false, "host_removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := projectionFixture()
			tc.change(next)
			beforeOld, _ := json.Marshal(old)
			beforeNext, _ := json.Marshal(next)
			projected, impact, err := ProjectConfiguration(old, next)
			if err != nil {
				t.Fatal(err)
			}
			if len(impact.Rules) != 1 || impact.Rules[0].Reason != tc.reason {
				t.Fatal(impact)
			}
			if tc.retained {
				if impact.Retained != 2 || impact.Reset != 0 || len(projected.Hosts[0].Items) != 2 || projected.Hosts[0].Items[1].ID != 2 || projected.Hosts[0].Items[0].ID != 1 {
					t.Fatal(projected, impact)
				}
				projected.Hosts[0].Items[0].Discovery.Lifetime = "10d"
				projected.Hosts[0].Items[1].Tags["zone"] = []string{"changed"}
				projected.Hosts[0].Triggers[0].Dependencies[0] = "changed"
			} else if impact.Reset != 2 || impact.Retained != 0 {
				t.Fatal(impact)
			}
			afterOld, _ := json.Marshal(old)
			afterNext, _ := json.Marshal(next)
			if string(beforeOld) != string(afterOld) || string(beforeNext) != string(afterNext) {
				t.Fatal("projection mutated its inputs")
			}
		})
	}
	old, next := projectionFixture()
	next.Hosts[0].Items = append(next.Hosts[0].Items, Item{Key: "row[a]"})
	if _, _, err := ProjectConfiguration(old, next); err == nil {
		t.Fatal("static/discovery collision accepted")
	}
}

func TestProjectionEnrichesPriorLLDIdentityBeforeUnlink(t *testing.T) {
	old, next := projectionFixture()
	for _, snap := range []*Snapshot{old, next} {
		rule := &snap.Hosts[0].Items[0]
		rule.SourceID = "rule-uuid"
		rule.Discovery.Prototypes[0].SourceID = "item-uuid"
		rule.Discovery.Triggers = []Trigger{{ID: "trigger-uuid", SourceID: "trigger-uuid"}}
	}
	old.Hosts[0].Items[1].SourceID = "item-uuid"
	old.Hosts[0].Triggers[0].DiscoveryPrototype = "trigger-uuid"
	rule := &next.Hosts[0].Items[0]
	rule.APISourceID = "api:source:discovery:1"
	rule.Discovery.Prototypes[0].APISourceID = "api:source:item-prototype:2"
	rule.Discovery.Triggers[0].APISourceID = "api:source:trigger-prototype:3"
	current, _, err := ProjectConfiguration(old, next)
	if err != nil {
		t.Fatal(err)
	}
	// A publish using the same declaration without API metadata must keep
	// the native identity already established by the earlier sync.
	trigger := &rule.Discovery.Triggers[0]
	native := trigger.APISourceID
	trigger.APISourceID = ""
	current, _, err = ProjectConfiguration(current, next)
	trigger.APISourceID = native
	if err != nil {
		t.Fatal(err)
	}
	rule.SourceID = rule.APISourceID
	rule.Discovery.Prototypes[0].SourceID = rule.Discovery.Prototypes[0].APISourceID
	tr := &rule.Discovery.Triggers[0]
	tr.SourceID, tr.ID = tr.APISourceID, tr.APISourceID
	projected, _, err := ProjectConfiguration(current, next)
	if err != nil {
		t.Fatal(err)
	}
	h := projected.Hosts[0]
	if len(h.Items) != 2 || h.Items[0].ID != 1 || h.Items[1].ID != 2 || len(h.Triggers) != 1 || h.Triggers[0].ID != "derived" {
		t.Fatalf("unlink recreated previously discovered objects: items %v, triggers %v", h.Items, h.Triggers)
	}
}

func TestProjectionSeparatesSameNamePrototypeReplacements(t *testing.T) {
	old, next := projectionFixture()
	for i, snap := range []*Snapshot{old, next} {
		rule := &snap.Hosts[0].Items[0]
		rule.SourceID = "api:source:discovery:1"
		rule.Discovery.Hosts = []HostPrototype{{ID: "discover:device-{#N}", Host: Host{Name: "device-{#N}"},
			SourceID: "api:source:host-prototype:" + strconv.Itoa(30+i)}}
		rule.Discovery.Triggers = []Trigger{{ID: "trigger-uuid", SourceID: "trigger-uuid",
			APISourceID: "api:source:trigger-prototype:" + strconv.Itoa(40+i)}}
	}
	old.Hosts[0].Triggers[0].DiscoveryPrototype = "trigger-uuid"
	old.Hosts = append(old.Hosts, Host{Name: "device-a", DiscoveryParent: 1, DiscoveryOwner: "h",
		DiscoveryIdentity: "original-device", DiscoveryPrototype: "discover:device-{#N}"})
	projected, _, err := ProjectConfiguration(old, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(projected.Hosts) != 1 || len(projected.Hosts[0].Triggers) != 0 {
		t.Fatalf("replacement retained instances from the deleted prototypes: %+v", projected.Hosts)
	}
	rule := projected.Hosts[0].Items[0].Discovery
	if rule.Hosts[0].ID == old.Hosts[1].DiscoveryPrototype || rule.Triggers[0].ID == "trigger-uuid" {
		t.Fatal("replacement would regenerate the previous runtime identity")
	}
	next.Hosts[0].Items[0].Discovery.Triggers[0].APISourceID = "api:source:trigger-prototype:42"
	again, _, err := ProjectConfiguration(projected, next)
	if err != nil {
		t.Fatal(err)
	}
	if id := again.Hosts[0].Items[0].Discovery.Triggers[0].ID; id == "trigger-uuid" || id == rule.Triggers[0].ID {
		t.Fatalf("second replacement reused a retired trigger identity %s", id)
	}
}

func TestBatchHostRenameCyclesAndBlockedChain(t *testing.T) {
	hosts := []Host{
		{Name: "a", DiscoveryIdentity: "id-a", DiscoveryOwner: "root", DiscoveryParent: 1, DiscoveryPrototype: "p"},
		{Name: "b", DiscoveryIdentity: "id-b", DiscoveryOwner: "root", DiscoveryParent: 1, DiscoveryPrototype: "p"},
		{Name: "reserved"},
	}
	for _, tc := range []struct {
		name, first, second   string
		errors                int
		wantFirst, wantSecond string
	}{
		{"swap", "b", "a", 0, "b", "a"},
		{"vacated target", "b", "free", 0, "b", "free"},
		{"blocked chain", "b", "reserved", 2, "a", "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh := append([]Host(nil), hosts[:2]...)
			fresh[0].Name = tc.first
			fresh[1].Name = tc.second
			updates, errs := ReconcileDiscoveredHosts(hosts, fresh)
			if len(updates) != 2 || len(errs) != tc.errors {
				t.Fatal(updates, errs)
			}
			if updates[0].Index != 0 || updates[1].Index != 1 || updates[0].Host.Name != tc.wantFirst || updates[1].Host.Name != tc.wantSecond {
				t.Fatal(updates)
			}
			if HostIdentity(updates[0].Host) != "id-a" || HostIdentity(updates[1].Host) != "id-b" || hosts[0].Name != "a" || hosts[1].Name != "b" {
				t.Fatal("identity or original snapshot changed", updates, hosts)
			}
		})
	}
}

func TestReferenceRenameLeavesLiteralSearchesAndEventTextIntact(t *testing.T) {
	hosts := []Host{{Name: "observer", Items: []Item{{Formula: `last(/a/value)+last(/b/value)`}}, Triggers: []Trigger{{Expression: `find(/a/log,,"like","/a/value")=1`, EventName: `literal /a/value {?last(/a/value)}`, Dependencies: []string{triggerReference("literal /a/value", `last(/a/value)>0`, "")}}}}}
	RebindHostReferences(hosts, map[string]string{"a": "b", "b": "a"})
	if got := hosts[0].Items[0].Formula; got != `last(/a/value)+last(/b/value)` {
		t.Fatal(got)
	}
	tr := hosts[0].Triggers[0]
	if tr.Expression != `find(/b/log,,"like","/a/value")=1` || tr.EventName != `literal /a/value {?last(/a/value)}` || tr.Dependencies[0] != triggerReference("literal /a/value", `last(/b/value)>0`, "") {
		t.Fatal(tr)
	}
}

func BenchmarkProjectDiscoveredHosts(b *testing.B) {
	owner := Host{Name: "owner", Items: []Item{{ID: 1, Key: "discover", Discovery: &Discovery{
		Hosts: []HostPrototype{{ID: "prototype", Host: Host{Name: "device-{#ID}"}}},
	}}}}
	previous := []Host{owner}
	for i := range 1000 {
		name := "device-" + strconv.Itoa(i)
		previous = append(previous, Host{Name: name, DiscoveryIdentity: name, DiscoveryOwner: owner.Name,
			DiscoveryParent: 1, DiscoveryPrototype: "prototype"})
	}
	b.ReportAllocs()
	for b.Loop() {
		candidate := Snapshot{Hosts: []Host{owner}}
		if err := projectDiscoveredHosts(previous, &candidate); err != nil {
			b.Fatal(err)
		}
		if len(candidate.Hosts) != len(previous) {
			b.Fatal("discovered hosts lost during projection")
		}
	}
}

func TestRediscoveredDatabaseKeepsIdentityAcrossUserMacroExpansion(t *testing.T) {
	old := Item{ID: 42, SourceID: "prototype", DiscoveryParent: 3, DiscoveryKey: `db.size["{$SESSION}","{#DB}"]`,
		OriginalKey: `db.size["{$SESSION}","orders"]`, Key: `db.size["production","orders"]`}
	fresh := Item{SourceID: old.SourceID, DiscoveryParent: 3, DiscoveryKey: old.DiscoveryKey, DiscoveryMacros: map[string]string{"{#DB}": "orders"}}
	items := IndexDiscoveredItems([]Item{old})
	if index, err := items.Match(fresh); err != nil || index != 0 {
		t.Fatal(index, err)
	}
	fresh.DiscoveryMacros["{#DB}"] = "users"
	if index, err := items.Match(fresh); err != nil || index != -1 {
		t.Fatal(index, err)
	}
}

func TestProjectionRejectsCyclicDiscoveryParents(t *testing.T) {
	for _, child := range []bool{false, true} {
		old := &Snapshot{Hosts: []Host{{Name: "owner", Items: []Item{
			{ID: 1, Key: "a", DiscoveryParent: 2, Discovery: &Discovery{}},
			{ID: 2, Key: "b", DiscoveryParent: 1, Discovery: &Discovery{}},
		}}}}
		if child {
			old.Hosts = append(old.Hosts, Host{Name: "child", DiscoveryOwner: "owner", DiscoveryParent: 1, DiscoveryPrototype: "p"})
		}
		next := &Snapshot{Hosts: []Host{{Name: "owner"}}}
		if s, _, err := ProjectConfiguration(old, next); err == nil || s != nil || !strings.Contains(err.Error(), "cycle") {
			t.Fatal(child, s, err)
		}
	}
}

func TestPrototypeValidationBudgetAcrossConfiguredHosts(t *testing.T) {
	rule := Item{Key: "r", Discovery: &Discovery{Hosts: make([]HostPrototype, 501)}}
	for i := range rule.Discovery.Hosts {
		rule.Discovery.Hosts[i].Host.Name = "child" + strconv.Itoa(i)
	}
	c := Config{Hosts: []Host{{Name: "first", Allowed: []string{"127.0.0.1"}, Items: []Item{rule}}, {Name: "second", Allowed: []string{"127.0.0.1"}, Items: []Item{rule}}}}
	if _, err := c.Compile(); err == nil || !strings.Contains(err.Error(), "validation limit") {
		t.Fatal(err)
	}
	if rule.Discovery.Hosts[0].ID != "" {
		t.Fatal("validation mutated the source")
	}
}

func TestTemplateRebindingPreservesQuotedLiterals(t *testing.T) {
	c := Config{Templates: []Template{{Name: "T"}}, Hosts: []Host{{Name: "h", Templates: []string{"T"}, Triggers: []Trigger{{Name: "t", Expression: `find(/T/key,,"like","/T/literal")=1`, Dependencies: []string{triggerReference("name /T/", `last(/T/key)`, "")}}}}}}
	h, err := c.ExpandHost(c.Hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	tr := h.Triggers[0]
	if tr.Expression != `find(/h/key,,"like","/T/literal")=1` || tr.Dependencies[0] != triggerReference("name /T/", "last(/h/key)", "") {
		t.Fatal(tr)
	}
}

func TestStructuralCloneRejectsInMemoryDefinitionCycles(t *testing.T) {
	h := Host{Name: "h"}
	h.DiscoveryDefinition = &h
	if _, _, err := ProjectConfiguration(nil, &Snapshot{Hosts: []Host{h}}); err == nil {
		t.Fatal("accepted cyclic host definition")
	}
	d := &Discovery{}
	d.Prototypes = []Item{{Key: "cycle", Discovery: d}}
	c := Config{Hosts: []Host{{Name: "h", Items: []Item{{Key: "r", Discovery: d}}}}}
	if _, err := c.Compile(); err == nil {
		t.Fatal("accepted cyclic discovery definition")
	}
}
