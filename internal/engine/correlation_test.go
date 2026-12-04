package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestGlobalCorrelationClosesCrossHostFaultAtomicallyAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/state"
	rule := config.Correlation{Name: "same port", Filter: config.CorrelationFilter{EvalType: "AND", Conditions: []config.CorrelationCondition{{Type: "NEW_EVENT_TAG", Tag: "new"}, {Type: "EVENT_TAG_PAIR", OldTag: "port", NewTag: "port"}}}, Operations: []config.CorrelationOperation{{Type: "CLOSE_OLD"}}}
	c := &config.Config{Correlations: []config.Correlation{rule}}
	for _, name := range []string{"old", "new"} {
		tags := config.Tags{"port": {"443"}, name: {""}}
		c.Hosts = append(c.Hosts, config.Host{Name: name, Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "x", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "t", Name: name, Expression: "last(/" + name + "/x)>0", RecoveryMode: "NONE", Tags: tags}}})
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer func() { e.Close() }()
	send := func(host string) {
		t.Helper()
		v := "1"
		if _, bad, err := s.Accept(ctx, snap, host, "", []wire.Value{{Key: "x", Value: &v, Clock: time.Now().Unix()}}); err != nil || bad != 0 {
			t.Fatal(err, bad)
		}
	}
	send("old")
	drainSemantic(t, e)
	open, err := s.Problems(ctx)
	if err != nil || len(open) != 1 {
		t.Fatal(open, err)
	}
	fault := open[0].Fault
	const oldKey = "trigger:old:t"
	raw, err := s.State(ctx, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	var state triggerState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	state.ExpressionOK = true
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AcceptCollected(ctx, snap, "old", nil, map[string]string{oldKey: string(encoded)}, ""); err != nil {
		t.Fatal(err)
	}
	s.Close()
	e.Close()
	s, err = store.Open(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: s}
	send("new")
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	points := eventPoints(t, []store.Result{result})
	if len(points) != 2 || points[1].GetTag("df_fault_id") != fault || points[1].GetTag("df_status") != "ok" || points[1].GetTag("zabbix_correlation_event_id") != points[0].GetTag("df_event_id") {
		t.Fatal(points)
	}
	before, err := s.Problems(ctx)
	if err != nil || len(before) != 1 || before[0].Fault != fault {
		t.Fatal("computation changed durable problems before commit", before, err)
	}
	s.Close()
	e.Close()
	s, err = store.Open(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: s}
	replay, err := s.Next(ctx)
	if err != nil || replay.ID != in.ID {
		t.Fatal(replay, err)
	}
	again, err := e.Process(ctx, replay)
	if err != nil {
		t.Fatal(err)
	}
	if raw := again.State[oldKey]; !closedTriggerState(raw) {
		t.Fatalf("closed correlation state misses the fast path: %s", raw)
	}
	if len(again.Outputs) != len(result.Outputs) {
		t.Fatal(again)
	}
	expected, got := eventPoints(t, []store.Result{result}), eventPoints(t, []store.Result{again})
	for i := range expected {
		for _, field := range []string{"df_event_id", "df_fault_id", "df_status"} {
			if expected[i].GetTag(field) != got[i].GetTag(field) {
				t.Fatal("retry changed event identity", field)
			}
		}
	}

	if err := s.Commit(ctx, replay, again); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, replay, again); err == nil {
		t.Fatal("input committed twice")
	}
	open, err = s.Problems(ctx)
	if err != nil || len(open) != 1 || open[0].Host != "new" {
		t.Fatal(open, err)
	}
}

func TestGlobalCorrelationNewOnlyPriorityAndBatchClaim(t *testing.T) {
	ctx := context.Background()
	h := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "x", ValueType: "uint"}}}
	for _, name := range []string{"old", "new", "new2"} {
		threshold := "1"
		tag := "new"
		if name == "old" {
			threshold = "0"
			tag = "old"
		}
		h.Triggers = append(h.Triggers, config.Trigger{ID: name, Name: name, Expression: "last(/h/x)>" + threshold, EventMode: "MULTIPLE", RecoveryMode: "NONE", Tags: config.Tags{tag: {""}}})
	}
	oldnew := config.CorrelationFilter{EvalType: "AND", Conditions: []config.CorrelationCondition{{Type: "OLD_EVENT_TAG", Tag: "old"}, {Type: "NEW_EVENT_TAG", Tag: "new"}}}
	c := &config.Config{Hosts: []config.Host{h}, Correlations: []config.Correlation{
		{Name: "dependent", SourceID: "1", Filter: oldnew, Operations: []config.CorrelationOperation{{Type: "CLOSE_NEW"}}},
		{Name: "direct-or", SourceID: "2", Filter: config.CorrelationFilter{EvalType: "FORMULA", Formula: "A or B", Conditions: []config.CorrelationCondition{{ID: "A", Type: "NEW_EVENT_TAG", Tag: "new"}, {ID: "B", Type: "OLD_EVENT_TAG", Tag: "absent"}}}, Operations: []config.CorrelationOperation{{Type: "CLOSE_NEW"}}},
		{Name: "claim", SourceID: "3", Filter: oldnew, Operations: []config.CorrelationOperation{{Type: "CLOSE_OLD"}}},
	}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir()+"/state", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	defer e.Close()
	feedSemantic(t, e, snap, "x", "1", 1700000000, 0)
	points := eventPoints(t, feedSemantic(t, e, snap, "x", "2", 1700000001, 0))
	newClosed := 0
	for _, p := range points {
		if p.GetTag("event_kind") == "trigger_recovery" && p.GetTag("trigger_id") != "old" {
			newClosed++
			if p.Get("zabbix_correlation_name") != "direct-or" {
				t.Fatal("old-scoped rule preempted new-only rule", p)
			}
		}
	}
	if newClosed != 2 || points[len(points)-1].GetTag("trigger_id") != "old" {
		t.Fatal("closures were not phased/queued", points)
	}
	open, err := s.Problems(ctx)
	if err != nil || len(open) != 1 || open[0].TriggerID != "old" {
		t.Fatal("fresh old event was incorrectly treated as persisted", open, err)
	}
}
