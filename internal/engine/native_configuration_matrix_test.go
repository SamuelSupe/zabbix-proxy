package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

// Native object IDs anchor comparisons across publication, discovery, key/name
// changes and restart. Matching values alone would miss silent recreation.
func TestNativeConfigurationMatrixComparison(t *testing.T) {
	compareNativeConfigurationMatrix(t, "configuration-matrix.json")
}
func TestNativeIdentityClosureComparison(t *testing.T) {
	compareNativeConfigurationMatrix(t, "identity-closure.json")
}

type nativeDiscoveryStatus struct {
	Host, Item, TriggerName string
	Enabled                 bool
}

func setNativeDiscoveryStatus(t *testing.T, state *store.Store, snap *config.Snapshot, actions []nativeDiscoveryStatus) {
	t.Helper()
	for _, action := range actions {
		request := store.DiscoveredStateRequest{Host: action.Host, Item: action.Item, Enabled: action.Enabled}
		if action.TriggerName != "" {
			h := hostByName(snap, action.Host)
			if h == nil {
				t.Fatal("manual host missing", action.Host)
			}
			for _, tr := range h.Triggers {
				if tr.Name == action.TriggerName {
					request.Trigger = tr.ID
					break
				}
			}
			if request.Trigger == "" {
				t.Fatal("manual trigger missing", action.TriggerName)
			}
		}
		if err := state.SetDiscoveredState(context.Background(), request); err != nil {
			t.Fatal(err)
		}
	}
}

func compareNativeConfigurationMatrix(t *testing.T, fixtureFile string) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --configuration-matrix-only")
	}
	dir := filepath.Dir(path)
	type itemView struct {
		ID, Name, Delay, Value, State string
		Enabled                       bool
	}
	type hostView struct {
		Host, Name string
		Enabled    bool
		Macros     map[string]string
		Items      map[string]itemView
		Triggers   map[string]bool
	}
	type problemView struct{ ID, Name string }
	var fixture struct {
		Stages []struct {
			Group, Name, Config, Root, Rule string
			Snapshot                        bool
			Rows                            json.RawMessage
			BeforeSamples                   []struct{ Host, Key, Value string }
			Manual                          []nativeDiscoveryStatus
			Hosts                           map[string]hostView
			Problems                        map[string]map[string]problemView
		}
		Graphs []struct {
			Name, Config string
			Links        []string
			Accepted     bool
		}
	}
	read := func(file string, value any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, value); err != nil {
			t.Fatal(err)
		}
	}
	read(fixtureFile, &fixture)
	load := func(file string) *config.Config {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, file))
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
		return c
	}
	for _, graph := range fixture.Graphs {
		t.Run(graph.Name, func(t *testing.T) {
			c := load(graph.Config)
			c.Hosts[0].Templates = graph.Links
			_, err := c.Compile()
			if (err == nil) != graph.Accepted {
				t.Fatalf("native accepted=%v; gateway=%v", graph.Accepted, err)
			}
		})
	}
	ctx := context.Background()
	stateDir := t.TempDir() + "/state"
	state, err := store.Open(stateDir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: state}
	defer func() { e.Close(); state.Close() }()
	var snap *config.Snapshot
	ids, hosts, faults := map[string]int64{}, map[string]string{}, map[string]string{}
	priorNames := map[string]string{}
	usedIDs, usedHosts, usedFaults := map[int64]string{}, map[string]string{}, map[string]string{}
	clock := time.Now().Unix()
	send := func(host, key, value string) {
		t.Helper()
		if _, bad, err := state.Accept(ctx, snap, host, "", []wire.Value{{Key: key, Value: &value, Clock: clock}}); err != nil || bad != 0 {
			t.Fatal(host, key, bad, err)
		}
		drainSemantic(t, e)
		snap, err = state.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, phase := range fixture.Stages {
		if !t.Run(phase.Name, func(t *testing.T) {
			clock++
			var candidate *config.Snapshot
			if phase.Snapshot {
				read(phase.Config, &candidate)
			} else {
				candidate, err = load(phase.Config).Compile()
				if err != nil {
					t.Fatal(err)
				}
			}
			if err = Validate(candidate); err != nil {
				t.Fatal(err)
			}
			if err = state.Apply(ctx, candidate); err != nil {
				t.Fatal(err)
			}
			snap, err = state.Snapshot(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			setNativeDiscoveryStatus(t, state, snap, phase.Manual)
			snap, err = state.Snapshot(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(phase.Rows) > 0 && string(phase.Rows) != "null" {
				send(phase.Root, phase.Rule, string(phase.Rows))
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			root := hostByName(snap, phase.Root)
			if root == nil {
				t.Fatal("root missing", phase.Root)
			}
			for _, sample := range phase.BeforeSamples {
				send(sample.Host, sample.Key, sample.Value)
			}
			selected := append([]config.Host(nil), snap.Hosts...)
			for _, h := range selected {
				for _, it := range h.Items {
					if config.Active(h.Enabled) && it.Discovery == nil && it.Mode == "active" && config.Active(it.Enabled) {
						send(h.Name, it.Key, "2")
					}
				}
			}
			if err = e.Schedule(ctx, snap, clock); err != nil {
				t.Fatal(err)
			}
			drainSemantic(t, e)

			byName := map[string]string{}
			expectedCount, duplicateNames := 0, 0
			for nativeID, expected := range phase.Hosts {
				var actual *config.Host
				for i := range selected {
					h := &selected[i]
					if phase.Group == "configured" && strings.HasSuffix(h.SourceID, ":host:"+nativeID) || phase.Group == "items" && h.Name == phase.Root || phase.Group != "items" && phase.Group != "configured" && h.DiscoveryOwner == phase.Root && h.Macros["{$ROW}"] == expected.Macros["{$ROW}"] {
						actual = h
						break
					}
				}
				if actual == nil {
					t.Fatal("missing native host", nativeID, expected.Host)
				}
				h := *actual
				byName[h.Name] = nativeID
				expectedCount++
				identity := config.HostIdentity(h)
				if old, ok := hosts[nativeID]; ok && old != identity {
					t.Fatal("host recreated", nativeID, old, identity)
				}
				if old, ok := usedHosts[identity]; ok && old != nativeID {
					t.Fatal("host identity reused", identity, old, nativeID)
				}
				hosts[nativeID], usedHosts[identity] = identity, nativeID
				if phase.Name == "names-duplicate" {
					if h.Name == "matrix-duplicate" {
						duplicateNames++
					} else if h.Name != priorNames[nativeID] && h.Name != expected.Host {
						t.Fatal("invalid duplicate-name fallback", h.Name)
					}
				} else if h.Name != expected.Host {
					t.Fatal("host rename", expected.Host, h.Name)
				}
				priorNames[nativeID] = h.Name
				if config.Active(h.Enabled) != expected.Enabled || h.VisibleName != expected.Name {
					t.Fatal("host fields", expected, h.Name, h.VisibleName)
				}
				count := 0
				for _, it := range h.Items {
					if it.Discovery != nil {
						continue
					}
					count++
					want, ok := expected.Items[it.Key]
					if !ok {
						t.Fatal("unexpected item", h.Name, it.Key)
					}
					if prior, ok := ids[want.ID]; ok && prior != it.ID {
						t.Fatal("surviving item recreated", it.Key, prior, it.ID)
					}
					if prior, ok := usedIDs[it.ID]; ok && prior != want.ID {
						t.Fatal("new prototype reused deleted identity", it.Key, prior, want.ID)
					}
					ids[want.ID], usedIDs[it.ID] = it.ID, want.ID
					if it.Name != want.Name || it.Delay != want.Delay || config.Active(it.Enabled) != want.Enabled {
						t.Fatal("item fields", it.Key, it.Name, it.Delay, config.Active(it.Enabled), want)
					}
					if it.Mode == "calculated" && want.State != "" {
						raw, err := state.State(ctx, fmt.Sprintf("item:%d", it.ID))
						if err != nil {
							t.Fatal(err)
						}
						var current struct{ Error string }
						if raw != "" {
							if err = json.Unmarshal([]byte(raw), &current); err != nil {
								t.Fatal(err)
							}
						}
						if (current.Error != "") != (want.State == "1") {
							t.Fatal("calculated support state", it.Key, want.State, current.Error)
						}
					}
					history, err := state.History(ctx, it.ID, 0, 1)
					if err != nil || len(history) == 0 || history[0].Value != want.Value {
						t.Fatal("preprocessing/history", it.Key, want.Value, history, err)
					}
				}
				if expected.Triggers != nil {
					if len(h.Triggers) != len(expected.Triggers) {
						t.Fatal("trigger count", h.Name, len(h.Triggers), expected.Triggers)
					}
					for _, tr := range h.Triggers {
						want, exists := expected.Triggers[tr.Name]
						if !exists || config.Active(tr.Enabled) != want {
							t.Fatal("trigger status", tr.Name, config.Active(tr.Enabled), expected.Triggers)
						}
					}
				}
				if count != len(expected.Items) {
					t.Fatal("missing items", h.Name, count, len(expected.Items))
				}
			}
			actualCount := 0
			for _, h := range snap.Hosts {
				if phase.Group == "configured" && byName[h.Name] != "" || phase.Group == "items" && h.Name == phase.Root || phase.Group != "items" && phase.Group != "configured" && h.DiscoveryOwner == phase.Root {
					actualCount++
				}
			}
			if expectedCount != actualCount || phase.Name == "names-duplicate" && duplicateNames != 1 {
				t.Fatal("host count/conflict resolution", expectedCount, actualCount, duplicateNames)
			}
			problems, err := state.Problems(ctx)
			if err != nil {
				t.Fatal(err)
			}
			observed := 0
			expectedProblems := 0
			for _, ps := range phase.Problems {
				expectedProblems += len(ps)
			}
			for _, problem := range problems {
				nativeID, ok := byName[problem.Host]
				if !ok {
					continue
				}
				h := hostByName(snap, problem.Host)
				description := ""
				for _, tr := range h.Triggers {
					if tr.ID == problem.TriggerID {
						description = tr.Name
						break
					}
				}
				want, ok := phase.Problems[nativeID][description]
				if !ok {
					t.Fatal("unexpected problem", problem, description)
				}
				if want.Name != problem.Name {
					t.Fatal("problem title", want.Name, problem.Name)
				}
				if old, ok := faults[want.ID]; ok && old != problem.Fault {
					t.Fatal("problem reopened", want.ID, old, problem.Fault)
				}
				if old, ok := usedFaults[problem.Fault]; ok && old != want.ID {
					t.Fatal("deleted problem identity reused", old, want.ID)
				}
				faults[want.ID], usedFaults[problem.Fault] = problem.Fault, want.ID
				observed++
			}
			if observed != expectedProblems {
				t.Fatal("problem count", expectedProblems, observed)
			}
			e.Close()
			state.Close()
			state, err = store.Open(stateDir, 10000)
			if err != nil {
				t.Fatal(err)
			}
			e = &Engine{Store: state}
		}) {
			return
		}
	}
}

func hostByName(snap *config.Snapshot, name string) *config.Host {
	for i := range snap.Hosts {
		if snap.Hosts[i].Name == name {
			return &snap.Hosts[i]
		}
	}
	return nil
}
