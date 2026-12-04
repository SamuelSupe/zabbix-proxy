package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestTagRecoveryPreservesUnmatchedFaultsUnderOutputBudget(t *testing.T) {
	const clock = 1700000000
	tags := config.Tags{"service": {"{ITEM.VALUE}"}}
	for i := range 95 {
		tags.Add(fmt.Sprintf("context%d", i), strings.Repeat("x", 255))
	}
	host := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k", ValueType: "text"}},
		Triggers: []config.Trigger{
			{ID: "go", Expression: `last(//k)="` + strings.Repeat("other", 4096) + `"`, EventMode: "MULTIPLE", CorrelationMode: "TAG_VALUE", CorrelationTag: "service", Tags: tags},
			{ID: "simultaneous", Expression: `last(//k)="matching"`},
		},
	}
	c := config.Config{Hosts: []config.Host{host}, Correlations: []config.Correlation{{
		Name: "Unrelated rule", Filter: config.CorrelationFilter{EvalType: "AND", Conditions: []config.CorrelationCondition{{Type: "NEW_EVENT_TAG", Tag: "absent"}}},
		Operations: []config.CorrelationOperation{{Type: "CLOSE_NEW"}},
	}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	stateStore, err := store.Open(t.TempDir(), 10000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stateStore.Close)
	if err := stateStore.Apply(t.Context(), snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: stateStore}
	prev := triggerState{Problem: true, FaultTags: map[string]config.Tags{}}
	for i := range maxOpenFaults {
		fault := fmt.Sprintf("%032x", i+1)
		prev.Faults = append(prev.Faults, fault)
		prev.FaultTags[fault] = config.Tags{"service": {"unrelated"}}
	}
	first := prev.Faults[0]
	prev.FaultTags[first] = config.Tags{"service": {"matching"}}
	prev.Fault = prev.Faults[len(prev.Faults)-1]
	raw, _ := json.Marshal(prev)
	acceptWave4Value(t, e, snap, "k", "unused", clock)
	in, err := e.Store.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const key = "trigger:h:go"
	if err := e.Store.Commit(t.Context(), in, store.Result{State: map[string]string{key: string(raw)}}); err != nil {
		t.Fatal(err)
	}
	results := feedSemantic(t, e, snap, "k", "matching", clock+1, 0)
	points := eventPoints(t, results)
	foundRecovery := false
	for _, p := range points {
		foundRecovery = foundRecovery || p.GetTag("event_kind") == "trigger_recovery" && p.GetTag("df_fault_id") == first
	}
	if len(points) != 2 || !foundRecovery {
		t.Fatal("expected the matching fault to recover alongside the new problem")
	}
	var state triggerState
	if err := json.Unmarshal([]byte(results[0].State[key]), &state); err != nil || !state.ExpressionOK || !state.Problem ||
		!slices.Equal(state.Faults, prev.Faults[1:]) || state.Fault != prev.Fault || len(state.FaultTags) != maxOpenFaults-1 {
		t.Fatalf("recovery changed unrelated open faults: %d remain, %v", len(state.Faults), err)
	}
}

func TestManualClosureUpdatesLatestFaultAndClearsClosedExpressionState(t *testing.T) {
	const clock = 1700000000
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint"}},
		Triggers: []config.Trigger{{ID: "go", Expression: "last(//k)>0", ManualClose: true}},
	})
	prev := triggerState{Problem: true, ExpressionOK: true, Fault: "new", Faults: []string{"old", "new"}}
	raw, _ := json.Marshal(prev)
	acceptWave4Value(t, e, snap, "k", "1", clock)
	in, err := e.Store.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const key = "trigger:h:go"
	if err := e.Store.Commit(t.Context(), in, store.Result{State: map[string]string{key: string(raw)}}); err != nil {
		t.Fatal(err)
	}
	close := func(fault string) string {
		t.Helper()
		if _, err := e.Store.QueueProblemClose(t.Context(), "h", store.ProblemClose{TriggerID: "go", Fault: fault}); err != nil {
			t.Fatal(err)
		}
		return drainSemantic(t, e)[0].State[key]
	}
	var state triggerState
	if err := json.Unmarshal([]byte(close("new")), &state); err != nil || !state.ExpressionOK || !state.Problem ||
		state.Fault != "old" || !slices.Equal(state.Faults, []string{"old"}) {
		t.Fatalf("invalid state after partial close: %+v, %v", state, err)
	}
	if raw := close("old"); !closedTriggerState(raw) {
		t.Fatalf("closed state misses the fast path: %s", raw)
	}
}

func TestFaultSizeIncludesEscaping(t *testing.T) {
	text := strings.Repeat("<>&\n", 1024)
	body, _ := json.Marshal(text)
	if size := faultSize(text, config.Tags{"tag": {text}}); size < len(body)*2 {
		t.Fatalf("fault size %d omits escaped bytes", size)
	}
}
