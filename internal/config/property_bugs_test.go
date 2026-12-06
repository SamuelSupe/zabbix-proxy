package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"zabbix-proxy/internal/proptest"
)

// CFG-01 & CFG-12: Snapshot JSON pooling round-trip preserves exact equality
// and exact comparators match reflect.DeepEqual on randomized structs.
func TestProp_CFG01_12_SnapshotJSONRoundTripAndComparators(t *testing.T) {
	proptest.Check(t, 100, func(t *testing.T, g *proptest.Gen) {
		nHosts := g.IntRange(1, 4)
		sharedRegex := map[string][]RegularExpression{
			"re1": {{Expression: "^" + g.Ident(2, 6), Type: 3}},
		}
		sharedTpls := []Template{{
			Name:   "tpl_" + g.Ident(2, 5),
			Macros: map[string]string{"{$A}": g.Ident(2, 6)},
			Items:  []Item{{Key: "k_" + g.Ident(2, 5), Delay: "30s", ValueType: "float"}},
		}}
		hosts := make([]Host, nHosts)
		for i := range nHosts {
			en := g.Bool()
			hosts[i] = Host{
				Name:               fmt.Sprintf("h%d_%s", i, g.Ident(2, 5)),
				Address:            "127.0.0.1:10050",
				Enabled:            &en,
				RegularExpressions: sharedRegex,
				AgentInterfaces:    []AgentInterface{{ID: "a1", Address: "127.0.0.1:10050", Main: &en}},
				SNMPInterfaces:     []SNMPInterface{{ID: "s1", Address: "127.0.0.1:161", Version: "2c", Community: "pub"}},
				Items: []Item{{
					ID: int64(i + 1), Key: "lld.rule", Delay: "60s",
					Discovery: &Discovery{
						Hosts: []HostPrototype{{
							ID:        "hp1",
							Host:      Host{Name: "child-{#X}", RegularExpressions: sharedRegex},
							Templates: sharedTpls,
						}},
					},
				}},
				Triggers: []Trigger{{ID: "t1", Name: "tr_" + g.Ident(2, 5), Expression: "last(/h/k)>0"}},
			}
		}
		orig := Snapshot{Revision: int64(g.IntRange(1, 100)), Hash: g.Ident(8, 16), Hosts: hosts}
		raw, err := json.Marshal(orig)
		if err != nil {
			t.Fatalf("Marshal Snapshot: %v", err)
		}
		var dec Snapshot
		if err := json.Unmarshal(raw, &dec); err != nil {
			t.Fatalf("Unmarshal Snapshot: %v", err)
		}
		if !sameDefinition(orig, dec) {
			t.Fatalf("Snapshot JSON round-trip mismatch")
		}
		// Exact comparators vs reflect.DeepEqual oracle.
		a, b := orig.Hosts[0].Items[0], dec.Hosts[0].Items[0]
		b.ID = a.ID + 999
		if !equalItemExactIgnoreID(&a, &b) {
			t.Fatalf("equalItemExactIgnoreID failed on identical items differing only by ID")
		}
		b.Delay = "999s"
		if equalItemExactIgnoreID(&a, &b) {
			t.Fatalf("equalItemExactIgnoreID missed Delay difference")
		}
		ta, tb := orig.Hosts[0].Triggers[0], dec.Hosts[0].Triggers[0]
		if equalTriggerExact(&ta, &tb) != reflect.DeepEqual(ta, tb) {
			t.Fatalf("equalTriggerExact diverged from reflect.DeepEqual")
		}
	})
}

// CFG-02: Quoted trigger macro expansion preserves dependency linkage across
// arbitrary quotes, backslashes, and UTF-8 in macro values.
func TestProp_CFG02_QuotedTriggerMacroDependencyPreservation(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		val := g.String(1, 20)
		// Strip NULs since Zabbix config strings exclude NUL.
		val = strings.ReplaceAll(val, "\x00", "")
		if val == "" {
			val = `a"b\c`
		}
		h := Host{
			Name:   "h1",
			Macros: map[string]string{"{$MSG}": val},
			Items:  []Item{{Key: "k1", ValueType: "text"}},
		}
		parent := Trigger{ID: "p1", Name: "parent {$MSG}", Expression: `find(/h1/k1,,"like","{$MSG}")=1`}
		child := Trigger{ID: "c1", Name: "child {$MSG}", Expression: `find(/h1/k1,,"like","{$MSG}")=1`, Dependencies: []string{parent.Name}}
		if err := ExpandTrigger(&parent, h); err != nil {
			t.Fatalf("ExpandTrigger parent failed for val=%q: %v", val, err)
		}
		if err := ExpandTrigger(&child, h); err != nil {
			t.Fatalf("ExpandTrigger child failed for val=%q: %v", val, err)
		}
		if len(child.Dependencies) != 1 || child.Dependencies[0] != parent.Name {
			t.Fatalf("dependency link broken: parent=%q child.Deps=%v (val=%q)", parent.Name, child.Dependencies, val)
		}
		if strings.Contains(parent.Expression, "{$MSG}") {
			t.Fatalf("macro left unexpanded in expression: %q", parent.Expression)
		}
	})
}

// CFG-03 & CFG-11: ProjectConfiguration preserves durable item IDs across
// renames (previous_key/source_id) and mergeTriggers preserves first-match order.
func TestProp_CFG03_11_IdentityStabilityAndMergeTriggers(t *testing.T) {
	proptest.Check(t, 100, func(t *testing.T, g *proptest.Gen) {
		// Part A: Item rename via previous_key retains exact durable ID.
		origID := int64(g.IntRange(10, 99999))
		oldKey := "k.old." + g.Ident(3, 6)
		newKey := "k.new." + g.Ident(3, 6)
		cur := &Snapshot{
			Revision: 1,
			Hosts: []Host{{
				Name:  "h1",
				Items: []Item{{ID: origID, Key: oldKey, OriginalKey: oldKey, Mode: "active", ValueType: "float", Delay: "60s"}},
			}},
		}
		cand := &Snapshot{
			Revision: 2,
			Hosts: []Host{{
				Name:  "h1",
				Items: []Item{{Key: newKey, OriginalKey: newKey, PreviousKey: oldKey, Mode: "active", ValueType: "float", Delay: "60s"}},
			}},
		}
		next, _, err := ProjectConfiguration(cur, cand)
		if err != nil {
			t.Fatalf("ProjectConfiguration failed: %v", err)
		}
		if len(next.Hosts) != 1 || len(next.Hosts[0].Items) != 1 || next.Hosts[0].Items[0].ID != origID {
			t.Fatalf("item ID drifted on rename: got %d want %d", next.Hosts[0].Items[0].ID, origID)
		}

		// Part B: mergeTriggers differential oracle vs brute-force sequential overlay.
		nBase := g.IntRange(1, 6)
		base := make([]Trigger, nBase)
		for i := range nBase {
			base[i] = Trigger{
				ID:         fmt.Sprintf("id%d", i),
				Name:       fmt.Sprintf("n%d", g.IntRange(0, 2)),
				Expression: fmt.Sprintf("last(/h/k)>%d", i),
				Severity:   i % 5,
			}
		}
		nOver := g.IntRange(1, 5)
		over := make([]Trigger, nOver)
		for i := range nOver {
			if g.Bool() {
				// ID overlay that may rename trigger.
				over[i] = Trigger{
					ID:       fmt.Sprintf("id%d", g.IntRange(0, nBase)),
					Name:     fmt.Sprintf("n%d", g.IntRange(0, 3)),
					Severity: g.IntRange(1, 5),
				}
			} else {
				// Name-only overlay (must hit earliest matching name in current slice).
				over[i] = Trigger{
					Name:     fmt.Sprintf("n%d", g.IntRange(0, 3)),
					Severity: g.IntRange(1, 5),
				}
			}
		}
		got := mergeTriggers(base, over)
		// Reference oracle: linear first-match scan.
		want := append([]Trigger(nil), base...)
		for _, v := range over {
			pos := -1
			for j, existing := range want {
				if v.ID != "" {
					if existing.ID == v.ID {
						pos = j
						break
					}
				} else if existing.Name == v.Name {
					pos = j
					break
				}
			}
			if pos < 0 {
				want = append(want, v)
			} else {
				want[pos] = overlay(want[pos], v)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("mergeTriggers diverged from linear oracle:\ngot:  %+v\nwant: %+v", got, want)
		}
	})
}

// CFG-04 & CFG-07: ExpandLLD with Windows backslashes/JSONPath escaping and
// macro context canonicalization.
func TestProp_CFG04_07_LLDBackslashAndJSONPathEscaping(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		// Windows path value with backslashes and quotes.
		winPath := `C:\Program Files\` + g.Ident(2, 6) + `\` + g.Ident(2, 6) + `\"`
		macros := map[string]string{"{#FSNAME}": winPath}
		// Plain LLD expansion returns exact value.
		out, err := ExpandLLD("{#FSNAME}", macros, false, "7.4")
		if err != nil {
			t.Fatalf("ExpandLLD plain failed: %v", err)
		}
		if out != winPath {
			t.Fatalf("ExpandLLD plain mangled path: got %q want %q", out, winPath)
		}
		// JSONPath LLD expansion escapes backslashes and quotes so JSONPath string literal stays valid.
		jpOut, err := ExpandLLD(`$.disks[?(@.name=="{#FSNAME}")]`, macros, true, "7.4")
		if err != nil {
			t.Fatalf("ExpandLLD jsonPath failed: %v", err)
		}
		if !strings.Contains(jpOut, escapeJSONPathMacro(winPath)) {
			t.Fatalf("ExpandLLD jsonPath did not escape properly: %q", jpOut)
		}
		// CanonicalMacroKey idempotence.
		key := `{$M:` + strconv.Quote(winPath) + `}`
		c1, err := CanonicalMacroKey(key)
		if err != nil {
			t.Fatalf("CanonicalMacroKey(%q) failed: %v", key, err)
		}
		c2, err := CanonicalMacroKey(c1)
		if err != nil || c1 != c2 {
			t.Fatalf("CanonicalMacroKey not idempotent: %q -> %q -> (%q, %v)", key, c1, c2, err)
		}
	})
}

// CFG-06 & CFG-08: Cyclic YAML aliases, duplicate JSON keys, and cyclic
// Discovery/Host pointer definitions always return explicit errors (never panic/OOM).
func TestProp_CFG06_08_CyclesAndAdversarialImportsRejected(t *testing.T) {
	proptest.Check(t, 60, func(t *testing.T, g *proptest.Gen) {
		// Cyclic YAML alias bomb.
		depth := g.IntRange(10, 20)
		var y strings.Builder
		y.WriteString("a0: &a0 [x, x]\n")
		for i := 1; i <= depth; i++ {
			fmt.Fprintf(&y, "a%d: &a%d [*a%d, *a%d]\n", i, i, i-1, i-1)
		}
		var cfg Config
		if err := cfg.ImportBytes([]byte(y.String())); err == nil {
			t.Fatalf("YAML alias bomb (depth %d) was accepted", depth)
		}

		// Duplicate JSON keys rejected.
		dupJSON := fmt.Sprintf(`{"zabbix_export":{"version":"7.4","hosts":[{"host":"h1","name":"a","name":"%s"}]}}`, g.Ident(2, 6))
		if _, err := decodeExport([]byte(dupJSON)); err == nil {
			t.Fatalf("duplicate JSON key was accepted: %s", dupJSON)
		}

		// Cyclic in-memory Discovery / Host graph rejected by ProjectConfiguration.
		d := &Discovery{}
		d.Prototypes = []Item{{Key: "p[{#X}]", Discovery: d}}
		cyclic := &Snapshot{Revision: 1, Hosts: []Host{{Name: "h1", Items: []Item{{ID: 1, Key: "r", Discovery: d}}}}}
		if _, _, err := ProjectConfiguration(nil, cyclic); err == nil {
			t.Fatalf("cyclic Discovery graph accepted by ProjectConfiguration")
		}
	})
}

// CFG-09 & CFG-10: semanticProfile is strictly isolated from unlinked templates,
// and SensitiveMacroName recognizes all secret-indicating patterns case-insensitively.
func TestProp_CFG09_10_SemanticProfileIsolationAndSecretNames(t *testing.T) {
	proptest.Check(t, 100, func(t *testing.T, g *proptest.Gen) {
		unlinkedVersions := []string{"6.0", "7.0", "7.4"}
		nUnlinked := g.IntRange(1, 5)
		templates := make([]Template, nUnlinked)
		for i := range nUnlinked {
			ver := proptest.Pick(g, unlinkedVersions...)
			templates[i] = Template{
				Name: fmt.Sprintf("unlinked_%d_%s", i, g.Ident(2, 5)),
				Meta: &Metadata{Fields: map[string][]Location{"template": {{Source: Source{Version: ver}}}}},
			}
		}
		baseCfg := &Config{
			Hosts: []Host{{
				Name:    "local_h",
				Allowed: []string{"127.0.0.1/32"},
				Items:   []Item{{Key: "agent.ping", Mode: "active", ValueType: "uint", Delay: "60s"}},
			}},
		}
		withExtra := &Config{
			Hosts:     baseCfg.Hosts,
			Templates: templates,
		}
		s1, err1 := baseCfg.Compile()
		s2, err2 := withExtra.Compile()
		if err1 != nil || err2 != nil {
			t.Fatalf("Compile failed: %v / %v", err1, err2)
		}
		if s1.Hosts[0].SemanticsVersion != "7.4" || s2.Hosts[0].SemanticsVersion != "7.4" {
			t.Fatalf("semanticProfile polluted by unlinked templates: base=%q extra=%q", s1.Hosts[0].SemanticsVersion, s2.Hosts[0].SemanticsVersion)
		}

		// SensitiveMacroName property: any macro containing PASSWORD/TOKEN/SECRET/KEY/PASSPHRASE/COMMUNITY is sensitive.
		kw := proptest.Pick(g, "PASSWORD", "TOKEN", "SECRET", "PASSPHRASE", "COMMUNITY", "PRIVATE_KEY")
		macro := fmt.Sprintf("{$%s_%s}", strings.ToUpper(g.Ident(2, 4)), kw)
		if !SensitiveMacroName(macro) {
			t.Fatalf("SensitiveMacroName(%q) = false, want true", macro)
		}
	})
}

// CFG-13: Nested LLD FreezeDiscoveryContext MUST NOT pre-expand parent LLD
// tokens inside filter conditions (v1.0.1 -> v1.0.2 regression #1).
func TestProp_CFG13_NestedDiscoveryFilterNotPreExpanded(t *testing.T) {
	proptest.Check(t, 100, func(t *testing.T, g *proptest.Gen) {
		parentVal := g.Ident(4, 10)
		macroRef := `{$LIMIT:"{#PARENT}"}`
		d := &Discovery{
			Filter: &DiscoveryFilter{
				EvalType:   "AND",
				Conditions: []FilterCondition{{Macro: "{#CHILD}", Value: macroRef, Operator: "MATCHES_REGEX"}},
			},
			Overrides: []DiscoveryOverride{{
				Name:   "ov1",
				Filter: &DiscoveryFilter{EvalType: "AND", Conditions: []FilterCondition{{Macro: "{#CHILD}", Value: macroRef}}},
			}},
			Prototypes: []Item{{
				Name: "item {#PARENT} {#CHILD}",
				Key:  "metric[{#PARENT},{#CHILD}]",
			}},
		}
		frozen, err := ExpandDiscoveryContext(d, map[string]string{"{#PARENT}": parentVal}, "7.4")
		if err != nil {
			t.Fatalf("ExpandDiscoveryContext failed: %v", err)
		}
		// Prototype executable fields DO freeze parent macro.
		if !strings.Contains(frozen.Prototypes[0].Key, parentVal) {
			t.Fatalf("prototype key did not freeze parent macro: %q", frozen.Prototypes[0].Key)
		}
		// Filter conditions MUST keep literal user-macro context token intact!
		if frozen.Filter.Conditions[0].Value != macroRef {
			t.Fatalf("rule filter condition pre-expanded: got %q want %q", frozen.Filter.Conditions[0].Value, macroRef)
		}
		if frozen.Overrides[0].Filter.Conditions[0].Value != macroRef {
			t.Fatalf("override filter condition pre-expanded: got %q want %q", frozen.Overrides[0].Filter.Conditions[0].Value, macroRef)
		}
	})
}
