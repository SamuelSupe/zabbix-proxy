package engine

import (
	"context"
	"encoding/json"
	"github.com/GuanceCloud/cliutils/point"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestNativeEventLLDComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --event-lld-only")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "event-lld.json"))
	if err != nil {
		t.Fatal(err)
	}
	if extra, e := os.ReadFile(filepath.Join(filepath.Dir(path), "event-lld-extra.json")); e == nil {
		var core, additional map[string]json.RawMessage
		if err := json.Unmarshal(body, &core); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(extra, &additional); err != nil {
			t.Fatal(err)
		}
		var a, b []json.RawMessage
		if err := json.Unmarshal(core["correlation"], &a); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(additional["correlation"], &b); err != nil {
			t.Fatal(err)
		}
		core["correlation"], _ = json.Marshal(append(a, b...))
		body, _ = json.Marshal(core)
	} else if !os.IsNotExist(e) {
		t.Fatal(e)
	}
	type event struct {
		Trigger string
		Value   int
		Closed  bool
	}
	var fixture struct {
		Version     string
		Correlation []struct {
			Name  string
			Rule  config.Correlation
			Tags  map[string][]config.Tag
			Steps []struct {
				Key    string
				Events []event
			}
		}
		Macros struct {
			Macros   []string
			Name     string
			Tags     []config.Tag
			ItemName string `json:"item_name"`
			ItemKey  string `json:"item_key"`
		}
		Filtered *struct {
			Initial      json.RawMessage
			InitialState map[string]int `json:"initial_state"`
		}
		Nested *struct {
			Initial      json.RawMessage
			InitialState map[string]int `json:"initial_state"`
			Lost         map[string]int
			Again        json.RawMessage
			Restored     map[string]int
		}
	}
	if err := json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	profile := strings.Join(strings.Split(fixture.Version, ".")[:2], ".")
	for _, test := range fixture.Correlation {
		t.Run(test.Name, func(t *testing.T) {
			h := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, Groups: []string{"suite"}, SemanticsVersion: profile}
			for _, key := range []string{"old", "new"} {
				tags := config.Tags{}
				for _, tag := range test.Tags[key] {
					tags.Add(tag.Tag, tag.Value)
				}
				h.Items = append(h.Items, config.Item{Key: key, ValueType: "uint"})
				h.Triggers = append(h.Triggers, config.Trigger{ID: key, Name: key, Expression: "last(/h/" + key + ")>0", EventMode: "MULTIPLE", RecoveryMode: "NONE", Tags: tags})
			}
			c := &config.Config{Correlations: []config.Correlation{test.Rule}, Hosts: []config.Host{h}}
			snap, err := c.Compile()
			if err != nil {
				t.Fatal(err)
			}
			state, err := store.Open(t.TempDir()+"/state", 1000)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			if err := state.Apply(context.Background(), snap); err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: state}
			defer e.Close()
			var actual []event
			indices := map[string]int{}
			for i, step := range test.Steps {
				for _, result := range feedSemantic(t, e, snap, step.Key, "1", 1700000000+int64(i), 0) {
					for _, output := range result.Outputs {
						if output.Category != "keyevent" {
							continue
						}
						decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
						points, err := decoder.Decode(output.Payload)
						point.PutDecoder(decoder)
						if err != nil {
							t.Fatal(err)
						}
						for _, p := range points {
							switch p.GetTag("event_kind") {
							case "trigger_problem":
								indices[p.GetTag("df_fault_id")] = len(actual)
								actual = append(actual, event{Trigger: p.GetTag("trigger_id"), Value: 1})
							case "trigger_recovery":
								j, ok := indices[p.GetTag("df_fault_id")]
								if !ok {
									t.Fatal("recovery has no problem", p)
								}
								actual[j].Closed = true
							}
						}
					}
				}
				if !reflect.DeepEqual(actual, step.Events) {
					t.Fatalf("step %d native=%+v gateway=%+v", i, step.Events, actual)
				}
			}
		})
	}
	t.Run("macro-locations", func(t *testing.T) {
		tags := config.Tags{}
		for i, macro := range fixture.Macros.Macros {
			tags.Add(strconv.Itoa(i), macro)
		}
		h := config.Host{VisibleName: "Visible host", SemanticsVersion: profile, AgentInterfaces: []config.AgentInterface{{ID: "if1", Address: "agent.example:10055"}}, Macros: map[string]string{"{$LABEL}": "Expanded"}, Items: []config.Item{{Key: fixture.Macros.ItemKey, Name: fixture.Macros.ItemName, ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "t", Name: "Problem", Severity: 3, EventName: strings.Join(fixture.Macros.Macros, " | "), Expression: "last(/h/value[Expanded])>0", Tags: tags}}}
		e, snap, _ := semanticEngine(t, h)
		defer e.Close()
		results := feedSemantic(t, e, snap, "value[Expanded]", "1", time.Now().Unix(), 0)
		found := false
		for _, r := range results {
			for _, o := range r.Outputs {
				if o.Category != "keyevent" {
					continue
				}
				decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
				points, err := decoder.Decode(o.Payload)
				point.PutDecoder(decoder)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range points {
					if p.GetTag("event_kind") != "trigger_problem" {
						continue
					}
					found = true
					title := p.Get("df_title")
					want := strings.ReplaceAll(fixture.Macros.Name, "macro.positions", "h")
					if title != want {
						t.Fatal("native title", want, "gateway", title)
					}
					for _, tag := range fixture.Macros.Tags {
						want := strings.ReplaceAll(tag.Value, "macro.positions", "h")
						if p.GetTag(tag.Tag) != want {
							t.Fatal(tag.Tag, want, p.GetTag(tag.Tag))
						}
					}
				}
			}
		}
		if !found {
			t.Fatal("no problem")
		}
	})
	if fixture.Filtered != nil {
		t.Run("nested-expanded-name-override", func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "nested-filtered-export.json"))
			if err != nil {
				t.Fatal(err)
			}
			c := &config.Config{}
			if err := c.ImportBytes(body); err != nil {
				t.Fatal(err)
			}
			e, snap, _ := semanticEngine(t, c.Hosts[0])
			defer e.Close()
			feedSemantic(t, e, snap, "databases", string(fixture.Filtered.Initial), time.Now().Unix(), 0)
			current, err := e.Store.Snapshot(context.Background(), 0)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]int{}
			for _, it := range current.Hosts[0].Items {
				if it.DiscoveryParent == 0 {
					continue
				}
				status := 0
				if !config.Active(it.Enabled) {
					status = 1
				}
				got[it.Key] = status
			}
			if !reflect.DeepEqual(got, fixture.Filtered.InitialState) {
				t.Fatal("native", fixture.Filtered.InitialState, "gateway", got)
			}
		})
	}
	if fixture.Nested == nil {
		return
	}
	t.Run("nested-lifecycle-overrides", func(t *testing.T) {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "nested-combinations-export.json"))
		if err != nil {
			t.Fatal(err)
		}
		c := &config.Config{}
		if err := c.ImportBytes(body); err != nil {
			t.Fatal(err)
		}
		e, snap, _ := semanticEngine(t, c.Hosts[0])
		defer e.Close()
		now := time.Now().Unix()
		check := func(want map[string]int) {
			t.Helper()
			current, err := e.Store.Snapshot(context.Background(), 0)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]int{}
			for _, it := range current.Hosts[0].Items {
				if it.DiscoveryParent == 0 {
					continue
				}
				status := 0
				if !config.Active(it.Enabled) {
					status = 1
				}
				got[it.Key] = status
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("native", want, "gateway", got)
			}
		}
		feedSemantic(t, e, snap, "databases", string(fixture.Nested.Initial), now, 0)
		check(fixture.Nested.InitialState)
		snap, _ = e.Store.Snapshot(context.Background(), 0)
		feedSemantic(t, e, snap, "databases", "[]", now+1, 0)
		check(fixture.Nested.Lost)
		snap, _ = e.Store.Snapshot(context.Background(), 0)
		feedSemantic(t, e, snap, "databases", string(fixture.Nested.Again), now+3, 0)
		check(fixture.Nested.Restored)
	})
}
