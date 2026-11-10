package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestNativeEventEdgesComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --event-edges-only")
	}
	type event struct {
		Trigger string
		Step    int
		Closed  bool
		Rule    string
	}
	var fixture struct {
		Version     string
		Correlation []struct {
			Name, Host string
			Shared     bool
			Triggers   []struct {
				ID, Name, Expression string
				Tags                 []config.Tag
			}
			Rules []config.Correlation
			Steps []struct {
				Key, Value string
				Events     []event
			}
		}
		MacroCases []struct {
			Name   string
			Values []struct {
				Key   string `json:"key_"`
				Value string `json:"lastvalue"`
			}
			Events []struct {
				Name string
				Tags []config.Tag
			}
		} `json:"macro_cases"`
		Deep *struct {
			Rows     json.RawMessage
			Initial  map[string]int
			Values   map[string]string
			Again    json.RawMessage
			Restored map[string]int
		}
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "event-edges.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	profile := strings.Join(strings.Split(fixture.Version, ".")[:2], ".")
	engineFor := func(t *testing.T, c *config.Config) (*Engine, *config.Snapshot) {
		t.Helper()
		snap, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = Validate(snap); err != nil {
			t.Fatal(err)
		}
		state, err := store.Open(t.TempDir()+"/state", 10000)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { state.Close() })
		if err = state.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: state}
		t.Cleanup(func() { e.Close() })
		return e, snap
	}
	for _, test := range fixture.Correlation {
		t.Run(test.Name, func(t *testing.T) {
			h := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, SemanticsVersion: profile}
			keys := []string{"old", "new"}
			if test.Shared {
				keys = []string{"shared"}
			}
			for _, key := range keys {
				h.Items = append(h.Items, config.Item{Key: key, ValueType: "uint"})
			}
			names := map[string]string{}
			for _, tr := range test.Triggers {
				tags := config.Tags{}
				for _, tag := range tr.Tags {
					tags.Add(tag.Tag, tag.Value)
				}
				names[tr.ID] = tr.Name
				h.Triggers = append(h.Triggers, config.Trigger{ID: tr.ID, Name: tr.Name, Expression: strings.ReplaceAll(tr.Expression, "/"+test.Host+"/", "/h/"), EventMode: "MULTIPLE", RecoveryMode: "NONE", Tags: tags})
			}
			e, snap := engineFor(t, &config.Config{Hosts: []config.Host{h}, Correlations: test.Rules})
			var actual []event
			indices := map[string]int{}
			for seq, step := range test.Steps {
				for _, p := range eventPoints(t, feedSemantic(t, e, snap, step.Key, step.Value, 1700000000+int64(seq), 0)) {
					fault := p.GetTag("df_fault_id")
					if p.GetTag("event_kind") == "trigger_problem" {
						indices[fault] = len(actual)
						actual = append(actual, event{Trigger: names[p.GetTag("trigger_id")], Step: seq})
					} else {
						index, ok := indices[fault]
						if !ok {
							t.Fatal("orphan recovery", p)
						}
						actual[index].Closed = true
						actual[index].Rule, _ = p.Get("zabbix_correlation_name").(string)
					}
				}
				got := append([]event(nil), actual...)
				sort.Slice(got, func(i, j int) bool {
					if got[i].Step != got[j].Step {
						return got[i].Step < got[j].Step
					}
					return got[i].Trigger < got[j].Trigger
				})
				if !reflect.DeepEqual(got, step.Events) {
					t.Fatalf("step %d native=%+v gateway=%+v", seq, step.Events, got)
				}
			}
		})
	}
	loadHost := func(t *testing.T, file string) config.Host {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(filepath.Dir(path), file))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err = json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		for _, raw := range doc["zabbix_export"].(map[string]any)["hosts"].([]any) {
			items, _ := raw.(map[string]any)["items"].([]any)
			for _, rawItem := range items {
				item := rawItem.(map[string]any)
				if item["key"] == "trapped" && item["type"] == "TRAP" {
					item["type"] = "ZABBIX_ACTIVE"
					item["delay"] = "60s"
				}
			}
		}
		b, err = json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		c := &config.Config{}
		if err = c.ImportBytes(b); err != nil {
			t.Fatal(err)
		}
		h := c.Hosts[0]
		old := h.Name
		h.Name = "h"
		h.SemanticsVersion = profile
		h.Allowed = []string{"127.0.0.1"}
		for i := range h.Triggers {
			h.Triggers[i].Expression = strings.ReplaceAll(h.Triggers[i].Expression, "/"+old+"/", "/h/")
		}
		return h
	}
	for _, test := range fixture.MacroCases {
		t.Run("macros-"+test.Name, func(t *testing.T) {
			h := loadHost(t, "macro-"+test.Name+"-export.json")
			// Only trapper observation is adapted to the gateway's Agent input path;
			// passive/SNMP interface bindings and the native export remain unchanged.
			for i := range h.Items {
				if h.Items[i].Key == "trapped" {
					h.Items[i].Mode = "active"
				}
			}
			e, snap := engineFor(t, &config.Config{Hosts: []config.Host{h}})
			var results []store.Result
			for i, v := range test.Values {
				results = append(results, feedSemantic(t, e, snap, v.Key, v.Value, 1700000000+int64(i), 0)...)
			}
			got := map[string]string{}
			tags := map[string]map[string]string{}
			for _, p := range eventPoints(t, results) {
				if p.GetTag("event_kind") != "trigger_problem" {
					continue
				}
				kind := p.GetTag("case")
				got[kind], _ = p.Get("df_title").(string)
				tags[kind] = map[string]string{}
				for _, tag := range test.Events {
					for _, x := range tag.Tags {
						tags[kind][x.Tag] = p.GetTag(x.Tag)
					}
				}
			}
			for _, ev := range test.Events {
				kind := ""
				for _, tag := range ev.Tags {
					if tag.Tag == "case" {
						kind = tag.Value
					}
				}
				if got[kind] != ev.Name {
					t.Fatalf("%s native=%q gateway=%q", kind, ev.Name, got[kind])
				}
				for _, tag := range ev.Tags {
					if tags[kind][tag.Tag] != tag.Value {
						t.Fatalf("%s tag %s native=%q gateway=%q", kind, tag.Tag, tag.Value, tags[kind][tag.Tag])
					}
				}
			}
		})
	}
	if fixture.Deep != nil {
		t.Run("three-level-context-stop-lifecycle", func(t *testing.T) {
			h := loadHost(t, "deep-export.json")
			e, snap := engineFor(t, &config.Config{Hosts: []config.Host{h}})
			now := time.Now().Unix()
			check := func(want map[string]int) {
				t.Helper()
				current, err := e.Store.Snapshot(context.Background(), 0)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]int{}
				for _, it := range current.Hosts[0].Items {
					if it.DiscoveryParent != 0 {
						v := 0
						if !config.Active(it.Enabled) {
							v = 1
						}
						got[it.Key] = v
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatal("native", want, "gateway", got)
				}
			}
			feedSemantic(t, e, snap, "databases", string(fixture.Deep.Rows), now, 0)
			check(fixture.Deep.Initial)
			snap, _ = e.Store.Snapshot(context.Background(), 0)
			for key, want := range fixture.Deep.Values {
				results := feedSemantic(t, e, snap, key, "3", now+1, 0)
				found := false
				for _, r := range results {
					for _, sample := range r.History {
						if sample.Value == want {
							found = true
						}
					}
				}
				if !found {
					t.Fatal(key, "native", want, "gateway", results)
				}
			}
			feedSemantic(t, e, snap, "databases", string(fixture.Deep.Again), now+2, 0)
			check(fixture.Deep.Restored)
		})
	}
}
