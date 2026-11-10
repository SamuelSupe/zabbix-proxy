package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestTriggerStateMacroSurvivesRestart(t *testing.T) {
	e, snap, path := semanticEngine(t, config.Host{SemanticsVersion: "7.0", Items: []config.Item{{Key: "counter", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "hysteresis", Name: "Hysteresis", Expression: "({TRIGGER.VALUE}=0 and last(//counter)>=20) or ({TRIGGER.VALUE}=1 and last(//counter)>10)"}}})
	clock := time.Now().Unix()
	if points := eventPoints(t, feedSemantic(t, e, snap, "counter", "20", clock, 0)); len(points) != 1 || points[0].GetTag("event_kind") != "trigger_problem" {
		t.Fatal(points)
	}
	e.Close()
	e.Store.Close()
	s, err := store.Open(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	restarted := &Engine{Store: s}
	defer restarted.Close()
	if points := eventPoints(t, feedSemantic(t, restarted, snap, "counter", "15", clock+1, 0)); len(points) != 0 {
		t.Fatal("hysteresis lost previous state", points)
	}
	if points := eventPoints(t, feedSemantic(t, restarted, snap, "counter", "10", clock+2, 0)); len(points) != 1 || points[0].GetTag("event_kind") != "trigger_recovery" {
		t.Fatal(points)
	}
}

func TestTriggerTagCorrelationAndManualClosureAfterRestart(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "message", ValueType: "log"}}, Triggers: []config.Trigger{{ID: "service", Name: "Service", Expression: `find(//message,,"like","Stopping")=1`, Recovery: `find(//message,,"like","Starting")=1`, EventMode: "MULTIPLE", CorrelationMode: "TAG_VALUE", CorrelationTag: "service", ManualClose: true, Tags: config.Tags{"service": {`{{ITEM.VALUE}.regsub("(Service [0-9]+)","\\1")}`}}}}})
	const clock int64 = 1700000000
	feedSemantic(t, e, snap, "message", "Service 1 Stopping", clock, 0)
	feedSemantic(t, e, snap, "message", "Service 2 Stopping", clock+1, 0)
	problems, err := e.Store.Problems(ctx)
	if err != nil || len(problems) != 2 {
		t.Fatal(problems, err)
	}
	first := problems[0].Fault
	recovered := feedSemantic(t, e, snap, "message", "Service 1 Starting", clock+2, 0)
	if kinds := eventKinds(t, recovered); len(kinds) != 1 || kinds[0] != "trigger_recovery" {
		t.Fatal(kinds)
	}
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	if problems[0].Fault == first { // Fault IDs are sorted, so identify by saved tags instead.
		raw, _ := e.Store.State(ctx, "trigger:h:service")
		var state triggerState
		json.Unmarshal([]byte(raw), &state)
		if !state.FaultTags[first].Has("service", "Service 2") {
			t.Fatal(state)
		}
	}
	// Another OK event can close a different tag while trigger value is already OK.
	feedSemantic(t, e, snap, "message", "Service 2 Starting", clock+3, 0)
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
	feedSemantic(t, e, snap, "message", "Service 3 Stopping", clock+4, 0)
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	close := store.ProblemClose{TriggerID: "service", Fault: problems[0].Fault}
	id, err := e.Store.QueueProblemClose(ctx, "h", close)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := e.Store.QueueProblemClose(ctx, "h", close)
	if err != nil || repeated != id {
		t.Fatal(repeated, id, err)
	}
	e.Store.Close()
	reopened, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e = &Engine{Store: reopened}
	results := drainSemantic(t, e)
	if kinds := eventKinds(t, results); len(kinds) != 1 || kinds[0] != "trigger_recovery" {
		t.Fatal(kinds)
	}
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
	// Closure does not acknowledge a permanently healthy condition: a new value
	// may immediately raise the same trigger again.
	feedSemantic(t, e, snap, "message", "Service 3 Stopping", clock+5, 0)
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 || problems[0].Fault == close.Fault {
		t.Fatal(problems, err)
	}
}

func TestDiscoveryDeletionRecoversTaggedProblemWhenTriggerAlreadyOK(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{
		LifetimeType: "DELETE_IMMEDIATELY", Prototypes: []config.Item{{Key: "message[{#N}]", ValueType: "log"}},
		Triggers: []config.Trigger{{ID: "service", Name: "Service", Expression: `find(//message[{#N}],,"like","Stopping")=1`, Recovery: `find(//message[{#N}],,"like","Starting")=1`, EventMode: "MULTIPLE", CorrelationMode: "TAG_VALUE", CorrelationTag: "service", Tags: config.Tags{"service": {`{{ITEM.VALUE}.regsub("(Service [0-9]+)","\1")}`}}}},
	}}}})
	clock := time.Now().Unix()
	feedSemantic(t, e, snap, "discover", `[{"{#N}":"one"}]`, clock, 0)
	snap, err := e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i, message := range []string{"Service 1 Stopping", "Service 2 Stopping", "Service 1 Starting"} {
		feedSemantic(t, e, snap, "message[one]", message, clock+int64(i), 0)
	}
	problems, err := e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	fault := problems[0].Fault
	feedSemantic(t, e, snap, "discover", `[]`, clock+3, 0)
	batch, err := e.Store.Batch(ctx, "keyevent", 100)
	if err != nil {
		t.Fatal(err)
	}
	d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	points, err := d.Decode(batch.Payload)
	point.PutDecoder(d)
	if err != nil {
		t.Fatal(err)
	}
	recoveries := 0
	for _, p := range points {
		if p.GetTag("event_kind") == "trigger_recovery" && p.GetTag("df_fault_id") == fault {
			recoveries++
			if p.GetTag("service") != "Service 2" || p.GetTag("df_status") != "ok" {
				t.Fatal(p)
			}
		}
	}
	if recoveries != 1 {
		t.Fatal("orphaned tagged problem after discovery deletion", recoveries)
	}
}

func TestRetiredDiscoveryFencesOldCollectionAfterDeletionAndRediscovery(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{
		LifetimeType: "DELETE_IMMEDIATELY", Prototypes: []config.Item{{Key: "sensor[{#N}]", ValueType: "uint"}},
		Triggers: []config.Trigger{{ID: "high", Expression: `last(//sensor[{#N}])>5`}},
	}}}})
	clock := time.Now().Unix()
	feedSemantic(t, e, snap, "discover", `[{"{#N}":"a"}]`, clock, 0)
	old, err := e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, old, "sensor[a]", "10", clock+1, 0)
	feedSemantic(t, e, old, "discover", `[]`, clock+2, 0)
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	late := func(at int64) {
		t.Helper()
		results := feedSemantic(t, e, old, "sensor[a]", "20", at, 0)
		if len(results) != 1 || len(results[0].History) != 1 || len(eventKinds(t, results)) != 0 {
			t.Fatal("old in-flight collection reopened deleted problem", results)
		}
	}
	late(clock + 4)
	current, err := s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := `[{"{#N}":"a"}]`
	if _, failed, err := s.Accept(ctx, current, "h", "", []wire.Value{
		{Key: "discover", Value: &found, Clock: clock + 5},
		{Key: "discover", Value: &found, Clock: clock + 5, NS: 1},
	}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	drainSemantic(t, e)
	current, err = s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts[0].Triggers) != 1 || current.Hosts[0].Triggers[0].ID == old.Hosts[0].Triggers[0].ID {
		t.Fatal(current, err)
	}
	late(clock + 6)
	kinds := eventKinds(t, feedSemantic(t, e, current, "sensor[a]", "30", clock+7, 0))
	if len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal("new discovery generation did not raise a problem", kinds)
	}
}

func TestMultiValueTagCorrelationMatchesAnyValueAfterRestart(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "message", ValueType: "log"}}, Triggers: []config.Trigger{{ID: "multi", Name: "Service", Expression: `find(//message,,"like","Stopping")=1`, Recovery: `find(//message,,"like","Starting")=1`, EventMode: "MULTIPLE", CorrelationMode: "TAG_VALUE", CorrelationTag: "service", Tags: config.Tags{"service": {`{{ITEM.VALUE}.regsub("^([^|]+).*","\1")}`, `{{ITEM.VALUE}.regsub("^[^|]+[|]([^ ]+).*","\1")}`}}}}})
	feedSemantic(t, e, snap, "message", "A|B Stopping", 1700000000, 0)
	feedSemantic(t, e, snap, "message", "C|D Stopping", 1700000001, 0)
	before, err := e.Store.Problems(ctx)
	if err != nil || len(before) != 2 {
		t.Fatal(before, err)
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	points := eventPoints(t, feedSemantic(t, e, snap, "message", "B|Z Starting", 1700000002, 0))
	if len(points) != 1 || points[0].GetTag("event_kind") != "trigger_recovery" {
		t.Fatal(points)
	}
	remaining, err := s.Problems(ctx)
	if err != nil || len(remaining) != 1 {
		t.Fatal(remaining, err)
	}
	feedSemantic(t, e, snap, "message", "D|Z Starting", 1700000003, 0)
	remaining, err = s.Problems(ctx)
	if err != nil || len(remaining) != 0 {
		t.Fatal(remaining, err)
	}
}
