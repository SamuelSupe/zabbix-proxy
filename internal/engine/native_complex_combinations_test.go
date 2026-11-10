package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

// Compare the executed graph, not just a successful import. Missing resources,
// override precedence and dependency suppression must match the native server.
func TestNativeComplexCombinationsComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --complex-combinations-only")
	}
	dir := filepath.Dir(path)
	var fixture struct {
		Cases []struct {
			Name, Host, Config string
			Rows               json.RawMessage
			Steps              []struct {
				Value string
				Items []struct {
					Key                                                               string `json:"key_"`
					Name, Status, Delay, History, Trends, Lastvalue, Lastclock, State string
					Tags                                                              config.Tags
				}
				Triggers []struct {
					TriggerID, Description, Status, Priority, Value, State string
					Tags                                                   config.Tags
					Dependencies                                           []struct{ Description string }
				}
				Problems []struct{ Name string }
				Rule     struct{ Error, State string }
				Rules    []struct {
					Key   string `json:"key_"`
					Error string
				}
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "complex-combinations.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, tc.Config))
			if err != nil {
				t.Fatal(err)
			}
			c := &config.Config{}
			if err = c.ImportBytes(raw); err != nil {
				t.Fatal(err)
			}
			for i := range c.Hosts {
				c.Hosts[i].Allowed = []string{"127.0.0.1"}
			}
			snap, err := c.Compile()
			if err != nil {
				t.Fatal(err)
			}
			if err = Validate(snap); err != nil {
				t.Fatal(err)
			}
			stateDir := t.TempDir() + "/state"
			state, err := store.Open(stateDir, 10000)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: state}
			defer func() { e.Close(); state.Close() }()
			if err = state.Apply(ctx, snap); err != nil {
				t.Fatal(err)
			}
			snap, _ = state.Snapshot(ctx, 0)
			clock := time.Now().Unix()
			send := func(key, value string) {
				t.Helper()
				clock++
				if _, bad, err := state.Accept(ctx, snap, tc.Host, "", []wire.Value{{Key: key, Value: &value, Clock: clock}}); err != nil || bad != 0 {
					t.Fatal(key, bad, err)
				}
				drainSemantic(t, e)
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			send("discover", string(tc.Rows))
			for step, want := range tc.Steps {
				h := hostByName(snap, tc.Host)
				for _, it := range h.Items {
					if it.Discovery == nil && it.Mode == "active" && config.Active(it.Enabled) {
						send(it.Key, want.Value)
					}
				}
				h = hostByName(snap, tc.Host)
				items := map[string]config.Item{}
				for _, it := range h.Items {
					if it.Discovery == nil {
						items[it.Key] = it
					}
				}
				if len(items) != len(want.Items) {
					t.Fatalf("step %d item count: native=%d gateway=%d (%v)", step, len(want.Items), len(items), items)
				}
				for _, expected := range want.Items {
					it, exists := items[expected.Key]
					if !exists {
						t.Fatal("missing item", expected.Key)
					}
					if it.Name != expected.Name || config.Active(it.Enabled) != (expected.Status == "0") || it.Delay != expected.Delay || it.History != expected.History || it.Trends != expected.Trends || !reflect.DeepEqual(config.MergeTags(it.Tags), config.MergeTags(expected.Tags)) {
						t.Fatalf("step %d item fields %s: native=%+v gateway=%+v", step, it.Key, expected, it)
					}
					history, err := state.History(ctx, it.ID, 0, 1)
					if err != nil {
						t.Fatal(err)
					}
					if expected.Lastclock != "0" && (len(history) == 0 || history[0].Value != expected.Lastvalue) {
						t.Fatal("history", step, it.Key, expected.Lastvalue, history)
					}
				}
				if len(h.Triggers) != len(want.Triggers) {
					t.Fatal("trigger count", len(h.Triggers), len(want.Triggers))
				}
				for _, expected := range want.Triggers {
					var tr *config.Trigger
					for i := range h.Triggers {
						if h.Triggers[i].Name == expected.Description {
							tr = &h.Triggers[i]
							break
						}
					}
					if tr == nil {
						t.Fatal("missing trigger", expected.Description)
					}
					severity, _ := strconv.Atoi(expected.Priority)
					if tr.Severity != severity || config.Active(tr.Enabled) != (expected.Status == "0") || !reflect.DeepEqual(config.MergeTags(tr.Tags), config.MergeTags(expected.Tags)) {
						t.Fatal("trigger fields", expected, tr)
					}
					dependencies := []string{}
					for _, id := range tr.Dependencies {
						for _, dep := range h.Triggers {
							if dep.ID == id || config.TriggerDependencyMatches(id, dep) {
								dependencies = append(dependencies, dep.Name)
							}
						}
					}
					wantDeps := []string{}
					for _, dep := range expected.Dependencies {
						wantDeps = append(wantDeps, dep.Description)
					}
					sort.Strings(dependencies)
					sort.Strings(wantDeps)
					if !reflect.DeepEqual(dependencies, wantDeps) {
						t.Fatal("dependencies", tr.Name, dependencies, wantDeps)
					}
					raw, err := state.State(ctx, "trigger:"+config.HostIdentity(*h)+":"+tr.ID)
					if err != nil {
						t.Fatal(err)
					}
					var st triggerState
					if raw != "" {
						if err = json.Unmarshal([]byte(raw), &st); err != nil {
							t.Fatal(err)
						}
					}
					if st.Problem != (expected.Value == "1") || st.Unknown != (expected.State == "1") {
						t.Fatal("trigger value", step, tr.Name, expected.Value, st)
					}
				}
				actualProblems, expectedProblems := []string{}, []string{}
				problems, err := state.Problems(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range problems {
					actualProblems = append(actualProblems, p.Name)
				}
				for _, p := range want.Problems {
					expectedProblems = append(expectedProblems, p.Name)
				}
				sort.Strings(actualProblems)
				sort.Strings(expectedProblems)
				if !reflect.DeepEqual(actualProblems, expectedProblems) {
					t.Fatal("problem names", step, expectedProblems, actualProblems)
				}
				diagnostics := map[string]string{}
				for _, rule := range want.Rules {
					diagnostics[rule.Key] = rule.Error
				}
				for _, it := range h.Items {
					if it.Discovery == nil {
						continue
					}
					raw, err := state.State(ctx, fmt.Sprintf("item:%d", it.ID))
					if err != nil {
						t.Fatal(err)
					}
					var status struct{ Error string }
					if raw != "" {
						if err = json.Unmarshal([]byte(raw), &status); err != nil {
							t.Fatal(err)
						}
					}
					expectedError := want.Rule.Error
					if want.Rules != nil {
						var exists bool
						expectedError, exists = diagnostics[it.Key]
						if !exists {
							t.Fatal("unexpected discovery rule", it.Key)
						}
						delete(diagnostics, it.Key)
					}
					if (status.Error != "") != (expectedError != "") {
						t.Fatal("LLD diagnostic", it.Key, expectedError, status.Error)
					}
				}
				if len(diagnostics) != 0 {
					t.Fatal("missing discovery rules", diagnostics)
				}
				e.Close()
				state.Close()
				state, err = store.Open(stateDir, 10000)
				if err != nil {
					t.Fatal(err)
				}
				e = &Engine{Store: state}
			}
		})
	}
}
