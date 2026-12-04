package config

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestPrototypeValidationBudgetIsPerHost(t *testing.T) {
	owner := Template{Name: "owner", Items: []Item{{Key: "r", Discovery: &Discovery{}}}}
	for i := range 3 {
		owner.Items[0].Discovery.Hosts = append(owner.Items[0].Discovery.Hosts, HostPrototype{Host: Host{
			Name: fmt.Sprintf("child-%d-{#ID}", i), Templates: []string{"child"},
		}})
	}
	c := Config{Templates: []Template{owner, {Name: "child", Items: []Item{{Key: "value"}}}}}
	for i := range 400 {
		c.Hosts = append(c.Hosts, Host{Name: fmt.Sprintf("host-%d", i), Address: fmt.Sprintf("node-%d:10050", i), Allowed: []string{"127.0.0.1"}, Templates: []string{"owner"}})
	}
	view, finish := c.BeginPreparation(context.Background())
	defer finish()
	for _, host := range c.Hosts {
		if _, err := view.ExpandHost(host); err != nil {
			t.Fatal(err)
		}
	}
	s, err := view.Compile()
	if err != nil || len(s.Hosts) != 400 {
		t.Fatal(err)
	}
	if len(view.pass.prototypes) != 3 {
		t.Fatalf("expected three shared validation results, got %d", len(view.pass.prototypes))
	}
	if owner.Items[0].Discovery.Hosts[0].ID != "" {
		t.Fatal("lost discovery definitions or mutated the source")
	}
}

func TestPrototypeValidationChargesCachedBranchingSubtrees(t *testing.T) {
	c := Config{}
	for depth := range 7 {
		rule := Item{Key: "r", Discovery: &Discovery{}}
		for child := range 3 {
			h := Host{Name: fmt.Sprintf("child-%d", child)}
			if depth < 6 {
				h.Templates = []string{fmt.Sprintf("level-%d", depth+1)}
			}
			rule.Discovery.Hosts = append(rule.Discovery.Hosts, HostPrototype{Host: h})
		}
		c.Templates = append(c.Templates, Template{Name: fmt.Sprintf("level-%d", depth), Items: []Item{rule}})
	}
	c.Hosts = []Host{{Name: "owner", Templates: []string{"level-0"}}}
	if _, err := c.Compile(); err == nil || !strings.Contains(err.Error(), "validation limit") {
		t.Fatalf("branching expansion must exceed one host's budget: %v", err)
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

func TestHostPrototypeExpandsDiscoveryTag(t *testing.T) {
	for _, tags := range []struct {
		input Tags
		want  string
	}{
		{Tags{"discovery": {"{#ROLE}"}}, "database"},
		{Tags{"{#TAG}": {"{#VAL}"}}, "service"},
	} {
		host, err := InstantiateHost(HostPrototype{Host: Host{Name: "child-{#ID}", Tags: tags.input, Allowed: []string{"127.0.0.1"}}},
			map[string]string{"{#ID}": "1", "{#ROLE}": "database", "{#TAG}": "discovery", "{#VAL}": "service"})
		if err != nil || !host.Tags.Has("discovery", tags.want) {
			t.Fatal(host.Tags, err)
		}
	}
}

func TestDiscoveredHostIndexRetainsIdentityAndRuleContext(t *testing.T) {
	a := Host{Name: "child-a", DiscoveryIdentity: "stable-a", DiscoveryOwner: "owner", DiscoveryParent: 1, DiscoveryPrototype: "p",
		DiscoveryDefinition: &Host{Name: "child-{#ID}"}, DiscoveryMacros: map[string]string{"{#ID}": "a"},
		Items: []Item{{Key: "k", ID: 100}}}
	b := a
	b.Name, b.DiscoveryIdentity, b.DiscoveryParent = "child-b", "stable-b", 2
	fresh := a
	fresh.DiscoveryIdentity = ""
	fresh.Items = []Item{{Key: "k"}}
	index := IndexDiscoveredHosts([]Host{b, a})
	if got, err := index.Match(fresh); err != nil || got != 1 {
		t.Fatal(got, err)
	}
	updates, errs := ReconcileDiscoveredHosts([]Host{b, a}, []Host{fresh})
	if len(errs) != 0 || len(updates) != 1 || updates[0].Index != 1 || updates[0].Host.Items[0].ID != 100 ||
		updates[0].Host.DiscoveryIdentity != "stable-a" || fresh.Items[0].ID != 0 {
		t.Fatal(updates, errs)
	}
	updates[0].Host.Items[0].ID = 200
	if a.Items[0].ID != 100 {
		t.Fatal("reconciliation mutated the prior host")
	}
}

func BenchmarkReconcileDiscoveredHosts(b *testing.B) {
	hosts, fresh := make([]Host, 1_000), make([]Host, 1_000)
	for i := range hosts {
		id := strconv.Itoa(i)
		hosts[i] = Host{Name: "child-" + id, DiscoveryOwner: "parent", DiscoveryParent: 10, DiscoveryPrototype: "p",
			DiscoveryIdentity: "stable-" + id, DiscoveryDefinition: &Host{Name: "child-{#ID}"},
			DiscoveryMacros: map[string]string{"{#ID}": id}, Items: []Item{{Key: "k", ID: int64(i + 1)}}}
		fresh[i] = hosts[i]
		fresh[i].DiscoveryIdentity = ""
		fresh[i].Items = []Item{{Key: "k"}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if updates, errs := ReconcileDiscoveredHosts(hosts, fresh); len(updates) != len(hosts) || len(errs) != 0 {
			b.Fatal(len(updates), errs)
		}
	}
}
