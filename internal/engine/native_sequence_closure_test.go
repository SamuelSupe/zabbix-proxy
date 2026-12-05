package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestNativeSequenceClosureComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --sequence-closure-only")
	}
	dir := filepath.Dir(path)
	type nativeSample struct{ Clock, NS, Value string }
	type nativeItem struct {
		ID                                       string `json:"itemid"`
		Key                                      string `json:"key_"`
		Type, Lastvalue, Lastclock, State, Error string
		Status, Delay, History, Trends, Timeout  string
		Tags                                     config.Tags
	}
	type nativeTrigger struct {
		TriggerID, Value, State, Status, Description, Priority, Type string
		Tags                                                         config.Tags
		Dependencies                                                 []struct{ TriggerID string }
	}
	type nativeRule struct {
		Key                     string `json:"key_"`
		Status, Delay, Lifetime string
		LifetimeType            string `json:"lifetime_type"`
		EnabledLifetime         string `json:"enabled_lifetime"`
		EnabledLifetimeType     string `json:"enabled_lifetime_type"`
	}
	var fixture struct {
		Cases []struct {
			Name         string
			Correlations []config.Correlation
			Stages       []struct {
				Name, Config, Host, Source string
				Restart                    bool
				ExactItems                 bool `json:"exact_items"`
				ResetProblems              bool `json:"reset_problems"`
				Expire                     bool
				LLDCheckedAt               int64 `json:"lld_checked_at"`
				Prune                      bool
				Manual                     []nativeDiscoveryStatus
				Packets                    [][]wire.Value
				Items                      []nativeItem
				DiscoveryRules             []nativeItem `json:"discovery_rules"`
				DiscoveredHosts            []struct {
					Host, HostID, Status string
					ItemKeys             []string `json:"item_keys"`
				} `json:"discovered_hosts"`
				ExtraTriggers []nativeTrigger `json:"extra_triggers"`
				PolicySibling *struct {
					Host    string
					Item    nativeItem
					Trigger nativeTrigger
				} `json:"policy_sibling"`
				LLDPolicy *struct {
					Rule        nativeRule
					Rows        []map[string]string
					Matches     []bool
					SiblingHost string     `json:"sibling_host"`
					SiblingRule nativeRule `json:"sibling_rule"`
				} `json:"lld_policy"`
				History  map[string][]nativeSample
				Problems []struct{ EventID, Clock, NS, Name, R_EventID, R_Clock, R_NS, Correlation string }
				Trigger  *nativeTrigger
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sequence-closure.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("empty native sequence capture")
	}
	wantStages := map[string]int{
		"ordered-batches": 11, "configuration-changes": 11, "correlated-batches": 5,
		"trigger-hysteresis": 11, "nanosecond-rate": 3, "inherited-identity": 8, "host-overrides": 4, "lld-host-policy": 4, "lld-unlink": 7, "lld-nested-sync": 7, "lld-prototype-policy": 1, "lld-status-refresh": 7,
		"lld-deadline": 2, "lld-reclamation": 16,
	}
	for _, tc := range fixture.Cases {
		if want := wantStages[tc.Name]; want == 0 || len(tc.Stages) != want {
			t.Fatalf("incomplete native sequence %q: %d stages, want %d", tc.Name, len(tc.Stages), want)
		}
	}
	type problem struct {
		Clock, NS                 int64
		Name                      string
		Correlation               string
		Closed                    bool
		RecoveryClock, RecoveryNS int64
	}
	integer := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
	equalValue := func(a, b string) bool {
		x, e := strconv.ParseFloat(a, 64)
		y, f := strconv.ParseFloat(b, 64)
		return e == nil && f == nil && math.Abs(x-y) <= 1e-6*math.Max(1, math.Max(math.Abs(x), math.Abs(y)))
	}
	checkPolicy := func(t *testing.T, actual config.Item, expected nativeItem) {
		t.Helper()
		if expected.Status != "" && config.Active(actual.Enabled) != (expected.Status == "0") {
			t.Errorf("item enablement for %s: gateway %t, native status %s", expected.Key, config.Active(actual.Enabled), expected.Status)
		}
		if expected.Tags != nil && !reflect.DeepEqual(config.MergeTags(actual.Tags), expected.Tags) {
			t.Errorf("item tags for %s: got %v, want %v", expected.Key, actual.Tags, expected.Tags)
		}
		for _, field := range [][3]string{
			{"delay", actual.Delay, expected.Delay}, {"history", actual.History, expected.History},
			{"trends", actual.Trends, expected.Trends}, {"timeout", actual.Timeout, expected.Timeout},
		} {
			if field[2] != "" && field[1] != field[2] {
				t.Errorf("item %s %s: gateway %q, native %q", expected.Key, field[0], field[1], field[2])
			}
		}
	}
	checkRule := func(t *testing.T, h *config.Host, want nativeRule, rows []map[string]string, matches []bool) {
		t.Helper()
		if h == nil {
			t.Fatal("LLD host missing")
		}
		for _, item := range h.Items {
			if item.Key != want.Key || item.Discovery == nil {
				continue
			}
			checkPolicy(t, item, nativeItem{Key: want.Key, Status: want.Status, Delay: want.Delay})
			remove, disable, err := config.DiscoveryLifetimes(item)
			nativeRemove, nativeDisable, nativeErr := config.DiscoveryLifetimes(config.Item{SemanticsVersion: item.SemanticsVersion, Discovery: &config.Discovery{
				Lifetime: want.Lifetime, LifetimeType: want.LifetimeType, EnabledLifetime: want.EnabledLifetime, EnabledLifetimeType: want.EnabledLifetimeType,
			}})
			if err != nil || nativeErr != nil || remove != nativeRemove || disable != nativeDisable {
				t.Errorf("LLD lifetimes on %s: gateway %d/%d %v, native %d/%d %v", h.Name, remove, disable, err, nativeRemove, nativeDisable, nativeErr)
			}
			for i, row := range rows {
				match, err := discoveryFilter(h, item.Discovery.Filter, row)
				if err != nil || match != matches[i] {
					t.Errorf("LLD filter on %s row %v: got %t %v, want %t", h.Name, row, match, err, matches[i])
				}
			}
			return
		}
		t.Fatal("LLD rule missing", want.Key)
	}
	ctx := context.Background()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			stateDir := t.TempDir() + "/state"
			state, err := store.Open(stateDir, 100000)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: state}
			defer func() { e.Close(); state.Close() }()
			var snap *config.Snapshot
			previous := ""
			ids := map[string]int64{}
			itemSources := map[int64]string{}
			triggerIDs := map[string]string{}
			triggerSources := map[string]string{}
			discoveredHosts := map[string]string{}
			hostSources := map[string]string{}
			var actual []problem
			faults := map[string]int{}
			collect := func(results []store.Result) {
				for _, p := range eventPoints(t, results) {
					switch p.GetTag("event_kind") {
					case "trigger_problem":
						faults[p.GetTag("df_fault_id")] = len(actual)
						name, _ := p.Get("df_title").(string)
						actual = append(actual, problem{Clock: p.Time().Unix(), NS: int64(p.Time().Nanosecond()), Name: name})
					case "trigger_recovery":
						i, ok := faults[p.GetTag("df_fault_id")]
						if !ok {
							t.Fatal("orphan recovery", p)
						}
						actual[i].Closed = true
						actual[i].RecoveryClock = p.Time().Unix()
						actual[i].RecoveryNS = int64(p.Time().Nanosecond())
						actual[i].Correlation, _ = p.Get("zabbix_correlation_name").(string)
					}
				}
			}
			for _, stage := range tc.Stages {
				if !t.Run(stage.Name, func(t *testing.T) {
					if stage.Restart {
						e.Close()
						state.Close()
						state, err = store.Open(stateDir, 100000)
						if err != nil {
							t.Fatal(err)
						}
						e = &Engine{Store: state}
						if err = state.ResetRuntimeCaches(ctx); err != nil {
							t.Fatal(err)
						}
					}
					if previous != stage.Config {
						raw, err := os.ReadFile(filepath.Join(dir, stage.Config))
						if err != nil {
							t.Fatal(err)
						}
						var candidate config.Snapshot
						if strings.HasSuffix(stage.Config, "-export.json") {
							c := &config.Config{Correlations: tc.Correlations}
							if err = c.ImportBytes(raw); err != nil {
								t.Fatal(err)
							}
							for i := range c.Hosts {
								c.Hosts[i].Allowed = []string{"127.0.0.1"}
							}
							compiled, err := c.Compile()
							if err != nil {
								t.Fatal(err)
							}
							candidate = *compiled
						} else if err = json.Unmarshal(raw, &candidate); err != nil {
							t.Fatal(err)
						}
						if err = Validate(&candidate); err != nil {
							t.Fatal(err)
						}
						if err = state.Apply(ctx, &candidate); err != nil {
							t.Fatal(err)
						}
						previous = stage.Config
					}
					snap, err = state.Snapshot(ctx, 0)
					if err != nil {
						t.Fatal(err)
					}
					if len(stage.Manual) > 0 {
						setNativeDiscoveryStatus(t, state, snap, stage.Manual)
						snap, err = state.Snapshot(ctx, 0)
						if err != nil {
							t.Fatal(err)
						}
					}
					if stage.ResetProblems {
						actual = nil
						clear(faults)
					}
					checkedAt := stage.LLDCheckedAt
					if stage.Expire {
						// Older captures explicitly advanced the expiry clock after
						// this packet. Apply that time to the discovery itself.
						checkedAt = time.Now().Unix() + 2
					}
					if stage.Prune {
						if err := state.Prune(ctx, snap); err != nil {
							t.Fatal(err)
						}
					}
					for _, packet := range stage.Packets {
						if _, bad, err := state.Accept(ctx, snap, stage.Host, "0123456789abcdef0123456789abcdef", packet); err != nil || bad != 0 {
							t.Fatal(bad, err)
						}
						collect(drainSemantic(t, e, checkedAt))
						if len(stage.DiscoveryRules) != 0 {
							snap, err = state.Snapshot(ctx, 0)
							if err != nil {
								t.Fatal(err)
							}
						}
					}
					var clock int64
					for _, it := range stage.Items {
						if it.Type == "15" && integer(it.Lastclock) > clock {
							clock = integer(it.Lastclock)
						}
					}
					if err = e.Schedule(ctx, snap, clock); err != nil {
						t.Fatal(err)
					}
					collect(drainSemantic(t, e))
					if stage.LLDPolicy != nil {
						snap, err = state.Snapshot(ctx, 0)
						if err != nil {
							t.Fatal(err)
						}
					}
					h := hostByName(snap, stage.Host)
					if h == nil {
						t.Fatal("host missing", stage.Host)
					}
					if stage.PolicySibling != nil {
						want := stage.PolicySibling
						sibling := hostByName(snap, want.Host)
						if sibling == nil || len(sibling.Triggers) != 1 || config.Active(sibling.Triggers[0].Enabled) != (want.Trigger.Status == "0") {
							t.Fatal("host override leaked to a sibling trigger")
						}
						found := false
						for _, item := range sibling.Items {
							if item.Key == want.Item.Key {
								found = true
								checkPolicy(t, item, want.Item)
							}
						}
						if !found {
							t.Fatal("sibling item missing")
						}
					}
					wantTriggers := stage.ExtraTriggers
					if stage.Trigger != nil {
						wantTriggers = append(append([]nativeTrigger(nil), wantTriggers...), *stage.Trigger)
					}
					if stage.ExactItems {
						count := 0
						for _, it := range h.Items {
							if !it.HostObjectItem {
								count++
							}
						}
						expected := len(stage.Items) + len(stage.DiscoveryRules)
						if stage.LLDPolicy != nil {
							expected++
						}
						if count != expected {
							t.Fatal("exact item count", expected, count)
						}
						if len(h.Triggers) != len(wantTriggers) {
							t.Fatal("exact trigger count", len(h.Triggers))
						}
					}
					if policy := stage.LLDPolicy; policy != nil {
						checkRule(t, h, policy.Rule, policy.Rows, policy.Matches)
						checkRule(t, hostByName(snap, policy.SiblingHost), policy.SiblingRule, policy.Rows, []bool{true, false, false})
					}
					if stage.DiscoveredHosts != nil {
						if len(snap.Hosts) != 1+len(stage.DiscoveredHosts) {
							t.Fatal("discovered host count differs", len(snap.Hosts), stage.DiscoveredHosts)
						}
						for _, expected := range stage.DiscoveredHosts {
							child := hostByName(snap, expected.Host)
							if child == nil || child.DiscoveryOwner != h.Name {
								t.Fatal("discovered host missing", expected.Host)
							}
							if expected.Status != "" && config.Active(child.Enabled) != (expected.Status == "0") {
								t.Errorf("discovered host enablement differs from native for %s", expected.Host)
							}
							id := config.HostIdentity(*child)
							if prior := discoveredHosts[expected.HostID]; prior != "" && prior != id || hostSources[id] != "" && hostSources[id] != expected.HostID {
								t.Fatal("discovered host identity differs from native", expected.Host, id, expected.HostID)
							}
							discoveredHosts[expected.HostID], hostSources[id] = id, expected.HostID
							keys := expected.ItemKeys
							if expected.Host == "local-child-a" {
								keys = []string{"child.ping"}
							}
							for _, key := range keys {
								found := false
								for _, item := range child.Items {
									found = found || item.Key == key
								}
								if !found {
									t.Fatal("template linked only by host prototype was not expanded", child.Name, key)
								}
							}
						}
					}
					for _, expected := range stage.DiscoveryRules {
						var ruleID int64
						for _, item := range h.Items {
							if item.Discovery != nil && item.Key == expected.Key {
								ruleID = item.ID
							}
						}
						if ruleID == 0 || ids[expected.ID] != 0 && ids[expected.ID] != ruleID || itemSources[ruleID] != "" && itemSources[ruleID] != expected.ID {
							t.Fatal("discovery rule identity differs from native", expected.Key, ruleID, expected.ID)
						}
						ids[expected.ID], itemSources[ruleID] = ruleID, expected.ID
					}
					for _, expected := range stage.Items {
						var item *config.Item
						for i := range h.Items {
							if h.Items[i].Key == expected.Key {
								item = &h.Items[i]
								break
							}
						}
						if item == nil {
							t.Fatal("item missing", expected.Key)
						}
						checkPolicy(t, *item, expected)
						if old, ok := ids[expected.ID]; ok && old != item.ID {
							t.Fatal("native surviving identity recreated", expected.Key, old, item.ID)
						}
						ids[expected.ID] = item.ID
						if old := itemSources[item.ID]; old != "" && old != expected.ID {
							t.Fatal("new native item reused an old identity", expected.Key, old, expected.ID)
						}
						itemSources[item.ID] = expected.ID
						hs, err := state.History(ctx, item.ID, 0, 1000)
						if err != nil {
							t.Fatal(err)
						}
						if expected.Type == "15" {
							raw, err := state.State(ctx, fmt.Sprintf("item:%d", item.ID))
							if err != nil {
								t.Fatal(err)
							}
							var status struct{ Error string }
							if raw != "" {
								if err = json.Unmarshal([]byte(raw), &status); err != nil {
									t.Fatal(err)
								}
							}
							if tc.Name == "nanosecond-rate" && stage.Name == "1" && expected.Key == "counter_rate" &&
								expected.Error == "Value NAN is too small or too large." {
								// Five counter units across a nanosecond, with half an interval
								// extrapolated at each end of the 300-second window.
								if status.Error != "" || len(hs) == 0 || !equalValue("0.03333333333333333", hs[0].Value) {
									t.Fatal("nanosecond rate must remain finite", status.Error, hs)
								}
								continue
							}
							if (status.Error != "") != (expected.State == "1") {
								t.Fatal("calculated support state", expected.Key, expected.State, status.Error)
							}
							if expected.State == "0" && (len(hs) == 0 || !equalValue(expected.Lastvalue, hs[0].Value)) {
								t.Fatal("calculated", expected.Key, expected.Lastvalue, hs)
							}
							continue
						}
						sort.SliceStable(hs, func(i, j int) bool {
							if hs[i].Clock == hs[j].Clock {
								return hs[i].NS < hs[j].NS
							}
							return hs[i].Clock < hs[j].Clock
						})
						want := stage.History[expected.ID]
						if len(hs) != len(want) {
							t.Fatal("exact history count", expected.Key, len(want), len(hs), want, hs)
						}
						for i, s := range hs {
							if s.Clock != integer(want[i].Clock) || s.NS != integer(want[i].NS) || !equalValue(s.Value, want[i].Value) {
								t.Fatal("exact history value", expected.Key, i, want[i], s)
							}
						}
					}
					want := append(stage.Problems[:0:0], stage.Problems...)
					sort.Slice(want, func(i, j int) bool { return integer(want[i].EventID) < integer(want[j].EventID) })
					if len(actual) != len(want) {
						t.Fatal("problem sequence count", len(want), len(actual), want, actual)
					}
					for i, p := range want {
						expected := problem{Clock: integer(p.Clock), NS: integer(p.NS), Name: p.Name, Closed: p.R_EventID != "0", RecoveryClock: integer(p.R_Clock), RecoveryNS: integer(p.R_NS), Correlation: p.Correlation}
						if actual[i] != expected {
							t.Fatal("problem association", i, expected, actual[i])
						}
					}
					for _, expected := range wantTriggers {
						var actual *config.Trigger
						for i := range h.Triggers {
							if expected.Description == "" || h.Triggers[i].Name == expected.Description {
								actual = &h.Triggers[i]
								break
							}
						}
						if actual == nil {
							t.Fatal("trigger missing", expected.Description)
						}
						if expected.Status != "" && config.Active(actual.Enabled) != (expected.Status == "0") {
							t.Errorf("trigger enablement: gateway %t, native status %s", config.Active(actual.Enabled), expected.Status)
						}
						if expected.Priority != "" && actual.Severity != int(integer(expected.Priority)) {
							t.Errorf("trigger priority for %s: got %d, want %s", actual.Name, actual.Severity, expected.Priority)
						}
						if expected.Type != "" && (actual.EventMode == "MULTIPLE") != (expected.Type == "1") {
							t.Errorf("trigger event mode differs from native for %s", actual.Name)
						}
						if expected.Tags != nil && !reflect.DeepEqual(config.MergeTags(actual.Tags), expected.Tags) {
							t.Errorf("trigger tags for %s: got %v, want %v", actual.Name, actual.Tags, expected.Tags)
						}
						if expected.Dependencies != nil && len(expected.Dependencies) != len(actual.Dependencies) {
							t.Errorf("trigger dependency count differs from native for %s", actual.Name)
						}
						for _, dependency := range expected.Dependencies {
							var name string
							for _, target := range wantTriggers {
								if target.TriggerID == dependency.TriggerID {
									name = target.Description
									break
								}
							}
							found := false
							for _, target := range h.Triggers {
								if name == "" || target.Name != name {
									continue
								}
								for _, ref := range actual.Dependencies {
									found = found || ref == target.ID || config.TriggerDependencyMatches(ref, target)
								}
							}
							if !found {
								t.Errorf("trigger %s: native dependency on %s was not resolved", actual.Name, name)
							}
						}
						if stage.ExactItems {
							id, source := actual.ID, expected.TriggerID
							if old := triggerIDs[source]; old != "" && old != id {
								t.Fatal("native surviving trigger recreated", old, id)
							}
							if old := triggerSources[id]; old != "" && old != source {
								t.Fatal("new native trigger reused an old identity", old, source)
							}
							triggerIDs[source], triggerSources[id] = id, source
						}
						raw, err := state.State(ctx, "trigger:"+config.HostIdentity(*h)+":"+actual.ID)
						if err != nil {
							t.Fatal(err)
						}
						var tr triggerState
						if raw != "" {
							if err = json.Unmarshal([]byte(raw), &tr); err != nil {
								t.Fatal(err)
							}
						}
						if tr.Problem != (expected.Value == "1") || tr.Unknown != (expected.State == "1") {
							t.Fatal("trigger state", tr, expected)
						}
					}
				}) {
					return
				}
			}
		})
	}
}
