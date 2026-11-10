package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestNativeHostGraphComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --host-graph-only")
	}
	dir := filepath.Dir(path)
	type hostView struct {
		Enabled bool
		Macros  map[string]string
		Values  map[string]string
		Keys    []string
	}
	var fixture struct {
		Version   string
		Globals   map[string]string
		Rows      json.RawMessage
		Nested    bool
		Snapshots []struct {
			Name     string
			Hosts    map[string]hostView
			Problems int
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, "host-graph.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	load := func(file string) *config.Snapshot {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		c := &config.Config{Macros: fixture.Globals}
		if err = c.ImportBytes(raw); err != nil {
			t.Fatal(err)
		}
		c.Hosts[0].Allowed = []string{"127.0.0.1"}
		snap, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = Validate(snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}
	ctx := context.Background()
	stateDir := t.TempDir() + "/state"
	state, err := store.Open(stateDir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { state.Close() }()
	e := &Engine{Store: state}
	defer func() { e.Close() }()
	snap := load("host-graph-initial-export.json")
	if err = state.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	clock := time.Now().Unix()
	ids := map[string]int64{}
	faults := map[string]string{}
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
	root := snap.Hosts[0].Name
	send(root, "hosts", string(fixture.Rows))
	for phaseIndex, phase := range fixture.Snapshots {
		t.Run(phase.Name, func(t *testing.T) {
			clock++
			switch phase.Name {
			case "template", "owner_pending":
				file := phase.Name
				if file == "owner_pending" {
					file = "owner"
				}
				candidate := load("host-graph-" + file + "-export.json")
				projected, impact, err := config.ProjectConfiguration(snap, candidate)
				if err != nil || impact.Reset != 0 {
					t.Fatal("publication reset generated resources", impact, err)
				}
				if len(projected.Hosts) != len(snap.Hosts) {
					t.Fatal("publication removed discovered hosts", len(snap.Hosts), len(projected.Hosts))
				}
				if err = state.Apply(ctx, projected); err != nil {
					t.Fatal(err)
				}
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			case "owner":
				send(root, "hosts", string(fixture.Rows))
			case "lost":
				var rows []map[string]any
				if err := json.Unmarshal(fixture.Rows, &rows); err != nil {
					t.Fatal(err)
				}
				b, _ := json.Marshal(rows[:1])
				send(root, "hosts", string(b))
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			case "rediscovered":
				var rows []map[string]any
				if err := json.Unmarshal(fixture.Rows, &rows); err != nil {
					t.Fatal(err)
				}
				rows[1]["children"].([]any)[0].(map[string]any)["leaf"] = "b"
				b, _ := json.Marshal(rows)
				send(root, "hosts", string(b))
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			hosts := append([]config.Host(nil), snap.Hosts...)
			for _, h := range hosts {
				if h.Name == root || !config.Active(h.Enabled) {
					continue
				}
				for _, it := range h.Items {
					if it.Discovery == nil {
						send(h.Name, it.Key, "2")
					}
				}
			}
			got := map[string]hostView{}
			for _, h := range snap.Hosts {
				if h.Name == root {
					continue
				}
				v := hostView{Enabled: config.Active(h.Enabled), Macros: map[string]string{}, Values: map[string]string{}}
				for _, key := range h.DeclaredMacroKeys {
					v.Macros[key] = h.Macros[key]
				}
				for _, it := range h.Items {
					if it.Discovery != nil {
						continue
					}
					v.Keys = append(v.Keys, it.Key)
					key := h.Name + "/" + it.Key
					if old, ok := ids[key]; ok && old != it.ID {
						t.Fatal("item identity changed", key, old, it.ID)
					}
					ids[key] = it.ID
					history, err := state.History(ctx, it.ID, 0, 1)
					if err != nil || len(history) == 0 {
						t.Fatal("missing value", key, err)
					}
					v.Values[it.Key] = history[0].Value
				}
				sort.Strings(v.Keys)
				got[h.Name] = v
			}
			if !reflect.DeepEqual(got, phase.Hosts) {
				want, _ := json.MarshalIndent(phase.Hosts, "", "  ")
				actual, _ := json.MarshalIndent(got, "", "  ")
				t.Fatalf("native=%s\ngateway=%s", want, actual)
			}
			problems, err := state.Problems(ctx)
			if err != nil || len(problems) != phase.Problems {
				t.Fatal("problem count", phase.Problems, problems, err)
			}
			for _, p := range problems {
				key := p.Host + "/" + p.TriggerID
				if old, ok := faults[key]; ok && old != p.Fault {
					t.Fatal("configuration reopened a problem", p)
				}
				faults[key] = p.Fault
			}
			// Persist row bindings, macro origins and open problems across a restart
			// before applying the next template/owner mutation.
			if phaseIndex == 0 {
				e.Close()
				state.Close()
				state, err = store.Open(stateDir, 10000)
				if err != nil {
					t.Fatal(err)
				}
				e = &Engine{Store: state}
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestNativeHostMutationsComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --host-mutations-only")
	}
	dir := filepath.Dir(path)
	type hostView struct {
		Host      string
		Name      string
		Enabled   bool
		Inventory string `json:"inventory_mode"`
		Templates []string
		Tags      []config.Tag
		Items     map[string]string
		HostID    string `json:"hostid"`
	}
	type problemView struct {
		ID   string
		Name string
	}
	var fixture struct {
		Root      string
		Snapshots []struct {
			Name     string
			Config   string
			Rows     json.RawMessage
			Hosts    map[string]hostView
			Problems map[string]map[string]problemView
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "host-mutations.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stateDir := t.TempDir() + "/state"
	state, err := store.Open(stateDir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { state.Close() }()
	e := &Engine{Store: state}
	defer func() { e.Close() }()
	var snap *config.Snapshot
	ids := map[string]int64{}
	faults := map[string]string{}
	usedFaults := map[string]string{}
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
	for phaseIndex, phase := range fixture.Snapshots {
		if !t.Run(phase.Name, func(t *testing.T) {
			clock++
			if phase.Config != "" {
				raw, err := os.ReadFile(filepath.Join(dir, phase.Config))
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
				candidate, err := c.Compile()
				if err != nil {
					t.Fatal(err)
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
			}
			if len(phase.Rows) > 0 && string(phase.Rows) != "null" {
				send(fixture.Root, "hosts", string(phase.Rows))
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			hosts := append([]config.Host(nil), snap.Hosts...)
			for _, h := range hosts {
				if h.Macros["{$ROW}"] == "" || !config.Active(h.Enabled) {
					continue
				}
				for _, it := range h.Items {
					if it.Discovery == nil {
						send(h.Name, it.Key, "2")
					}
				}
			}
			got := map[string]hostView{}
			rowsByName := map[string]string{}
			triggerNames := map[string]string{}
			for _, h := range snap.Hosts {
				row := h.Macros["{$ROW}"]
				if row == "" {
					continue
				}
				rowsByName[h.Name] = row
				v := hostView{Host: h.Name, Name: h.VisibleName, Enabled: config.Active(h.Enabled), Templates: append([]string(nil), h.Templates...), Tags: []config.Tag{}, Items: map[string]string{}}
				v.Inventory = map[string]string{"DISABLED": "-1", "MANUAL": "0", "AUTOMATIC": "1"}[h.InventoryMode]
				for tag, values := range h.Tags {
					for _, value := range values {
						v.Tags = append(v.Tags, config.Tag{Tag: tag, Value: value})
					}
				}
				sort.Slice(v.Tags, func(i, j int) bool {
					a, b := v.Tags[i], v.Tags[j]
					if a.Tag != b.Tag {
						return a.Tag < b.Tag
					}
					return a.Value < b.Value
				})
				sort.Strings(v.Templates)
				expected, ok := phase.Hosts[row]
				if !ok {
					t.Fatal("unexpected discovered row", row, h.Name)
				}
				for _, it := range h.Items {
					if it.Discovery != nil {
						continue
					}
					nativeID := expected.Items[it.Key]
					if nativeID == "" {
						t.Fatal("unexpected template item", h.Name, it.Key)
					}
					if old, ok := ids[nativeID]; ok && old != it.ID {
						t.Fatal("surviving item identity changed", h.Name, it.Key, old, it.ID)
					}
					for prior, localID := range ids {
						if prior != nativeID && localID == it.ID {
							t.Fatal("relinked item reused removed identity", h.Name, it.Key, nativeID, prior, it.ID)
						}
					}
					ids[nativeID] = it.ID
					v.Items[it.Key] = nativeID
				}
				for _, tr := range h.Triggers {
					triggerNames[h.Name+"/"+tr.ID] = tr.Name
				}
				v.HostID = expected.HostID
				got[row] = v
			}
			if !reflect.DeepEqual(got, phase.Hosts) {
				actual, _ := json.MarshalIndent(got, "", "  ")
				expected, _ := json.MarshalIndent(phase.Hosts, "", "  ")
				t.Fatalf("native=%s\ngateway=%s", expected, actual)
			}
			ps, err := state.Problems(ctx)
			if err != nil {
				t.Fatal(err)
			}
			gotProblems := map[string]map[string]problemView{}
			for row := range got {
				gotProblems[row] = map[string]problemView{}
			}
			for _, p := range ps {
				row := rowsByName[p.Host]
				key := triggerNames[p.Host+"/"+p.TriggerID]
				expected, ok := phase.Problems[row][key]
				if !ok {
					t.Fatal("unexpected problem", p)
				}
				if old, ok := faults[expected.ID]; ok && old != p.Fault {
					t.Fatal("rename reopened problem", p, old)
				}
				if prior, ok := usedFaults[p.Fault]; ok && prior != expected.ID {
					t.Fatal("relink revived deleted problem", p, prior, expected.ID)
				}
				faults[expected.ID] = p.Fault
				usedFaults[p.Fault] = expected.ID
				gotProblems[row][key] = problemView{ID: expected.ID, Name: p.Name}
			}
			if !reflect.DeepEqual(gotProblems, phase.Problems) {
				t.Fatalf("problems native=%+v gateway=%+v", phase.Problems, gotProblems)
			}
			if phaseIndex == 0 || phase.Name == "rename" || phase.Name == "unlink" || phase.Name == "reused-original-name" {
				e.Close()
				state.Close()
				state, err = store.Open(stateDir, 10000)
				if err != nil {
					t.Fatal(err)
				}
				e = &Engine{Store: state}
				snap, err = state.Snapshot(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
		}) {
			return
		}
	}
}
