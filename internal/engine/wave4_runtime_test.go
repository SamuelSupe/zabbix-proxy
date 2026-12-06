package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func acceptWave4Value(t *testing.T, e *Engine, snap *config.Snapshot, key, value string, clock int64) {
	t.Helper()
	n, rejected, err := e.Store.Accept(t.Context(), snap, "h", "", []wire.Value{{Key: key, Value: &value, Clock: clock}})
	if n != 1 || rejected != 0 || err != nil {
		t.Fatalf("admission for %q: %d accepted, %d rejected, %v", key, n, rejected, err)
	}
}

func runWave4UntilDrained(t *testing.T, e *Engine) {
	t.Helper()
	// The large-value fixture writes 144 MiB after JSON escaping. Keep the
	// watchdog tolerant of WAL I/O under the race detector.
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		status, err := e.Store.Status(ctx)
		if err != nil {
			cancel()
			t.Fatalf("queue status: %v (engine: %v)", err, <-done)
		}
		if status["inbox"] == 0 {
			cancel()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("engine returned with %d queued inputs: %v", status["inbox"], err)
		case <-poll.C:
		}
	}
}

func TestRunContinuesAfterMalformedRuntimeEventMacros(t *testing.T) {
	for _, profile := range []string{"6.0", "7.0", "7.4"} {
		t.Run(profile, func(t *testing.T) {
			tag := "{ITEM.VALUE" + strings.Repeat("é", 300)
			label := "{ITEM.VALUE"
			if profile == "6.0" {
				label = "{{ITEM.VALUE}.btoa()}"
			}
			label += strings.Repeat("界", 2100)
			e, snap, _ := semanticEngine(t, config.Host{
				SemanticsVersion: profile, Tags: config.Tags{"broken": {tag}}, Macros: map[string]string{"{$LABEL}": label},
				Items:    []config.Item{{Key: "k", ValueType: "uint"}},
				Triggers: []config.Trigger{{ID: "go", Name: "Event", EventName: "{$LABEL}", Expression: "last(//k)>0"}},
			})
			acceptWave4Value(t, e, snap, "k", "1", 1700000000)
			acceptWave4Value(t, e, snap, "k", "2", 1700000001)
			runWave4UntilDrained(t, e)
			raw, err := e.Store.State(t.Context(), "trigger:h:go")
			var state triggerState
			if err != nil || json.Unmarshal([]byte(raw), &state) != nil || !state.Problem || state.Unknown {
				t.Fatalf("failed to persist valid trigger state: %v", err)
			}
			if state.FaultNames[state.Fault] != runePrefix(label, 2048) || !state.FaultTags[state.Fault].Has("broken", runePrefix(tag, 255)) {
				t.Fatalf("event macro fallback did not preserve bounded literal text")
			}
		})
	}
}

func TestRunCommitsLargeDiscardUnchangedWithSmallWALBaseline(t *testing.T) {
	const clock = 1700000000
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "large", ValueType: "text",
		Preprocessing: []config.Step{{Type: "DISCARD_UNCHANGED"}},
	}}})
	value := strings.Repeat("<", 24<<20)
	acceptWave4Value(t, e, snap, "large", value, clock)
	runWave4UntilDrained(t, e)
	acceptWave4Value(t, e, snap, "large", value, clock+1)
	runWave4UntilDrained(t, e)
	item := snap.Hosts[0].Items[0]
	item.PreprocessingEpoch = snap.PreprocessingEpochs[item.ID]
	raw, err := e.Store.State(t.Context(), preprocessingPrefix(item)+"0")
	var baseline previous
	if err != nil || json.Unmarshal([]byte(raw), &baseline) != nil || baseline.Length != len(value) || baseline.Clock != clock || len(raw) > 256 {
		t.Fatalf("baseline=%+v bytes=%d error=%v", baseline, len(raw), err)
	}
	status, err := e.Store.Status(t.Context())
	if err != nil || status["history"] != 1 {
		t.Fatalf("expected one retained sample, got %v, %v", status, err)
	}
}

func TestDependentWALBudgetKeepsEarlierSamplesAndRejectsWholeItem(t *testing.T) {
	items := []config.Item{{Key: "master", ValueType: "text"}}
	for i := range 8 {
		items = append(items, config.Item{Key: fmt.Sprintf("child%d", i), Mode: "dependent", Master: "master", ValueType: "text",
			Preprocessing: []config.Step{{Type: "DISCARD_UNCHANGED"}},
		})
	}
	e, snap, _ := semanticEngine(t, config.Host{Items: items})
	acceptWave4Value(t, e, snap, "master", strings.Repeat("x", 16<<20), 1700000000)
	if err := e.processBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err := e.Store.Status(t.Context())
	// A 16 MiB value costs about 37.3 MiB with history and base64 output.
	if err != nil || status["inbox"] != 0 || status["history"] != 3 {
		t.Fatalf("WAL budget did not commit the expected prefix: %v, %v", status, err)
	}
	for _, item := range snap.Hosts[0].Items {
		accepted := item.Key == "master" || item.Key == "child0" || item.Key == "child1"
		raw, err := e.Store.State(t.Context(), fmt.Sprintf("item:%d", item.ID))
		if err != nil {
			t.Fatal(err)
		}
		if accepted && raw != "" || !accepted && !strings.Contains(raw, resultBudgetProblem) {
			t.Fatalf("unexpected item status for %s: %q", item.Key, raw)
		}
		if !accepted {
			item.PreprocessingEpoch = snap.PreprocessingEpochs[item.ID]
			raw, err := e.Store.State(t.Context(), preprocessingPrefix(item)+"0")
			if err != nil || raw != "" {
				t.Fatalf("rejected dependent retained a baseline: %q, %v", raw, err)
			}
		}
	}
}

func TestOversizedWALCommitConsumesInputAndReportsUnsupported(t *testing.T) {
	ctx := t.Context()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{
		{Key: "k", ValueType: "uint"}, {Key: "next", ValueType: "uint"},
	}})
	acceptWave4Value(t, e, snap, "k", "1", 1700000000)
	acceptWave4Value(t, e, snap, "next", "2", 1700000001)
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Share the payload allocation while forcing the real store record limit.
	payload := make([]byte, 3<<20)
	outputs := make([]store.Output, 65)
	for i := range outputs {
		outputs[i] = store.Output{Category: "keyevent", Payload: payload}
	}
	if err := e.commitResult(ctx, in, store.Result{Outputs: outputs, State: map[string]string{"should-not-commit": "bad"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := e.Store.State(ctx, fmt.Sprintf("item:%d", in.ItemID))
	if err != nil || !strings.Contains(raw, store.ErrRecordTooLarge.Error()) {
		t.Fatalf("missing persisted fallback status: %q, %v", raw, err)
	}
	raw, err = e.Store.State(ctx, "should-not-commit")
	if err != nil || raw != "" {
		t.Fatalf("oversized transaction partially committed: %q, %v", raw, err)
	}
	runWave4UntilDrained(t, e)
	status, err := e.Store.Status(ctx)
	if err != nil || status["history"] != 1 || status["outbox_keyevent"] != 1 {
		t.Fatalf("fallback or subsequent sample missing: %v, %v", status, err)
	}
	e.Store.Close()
	if err := e.commitResult(ctx, in, store.Result{}); err == nil || errors.Is(err, store.ErrRecordTooLarge) {
		t.Fatalf("storage fault was suppressed: %v", err)
	}
}

func TestScheduledPlanIsReusedByConcurrentProcessing(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{
		{Key: "k"},
		{Key: "child", Mode: "dependent", Master: "k", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"2"}}}},
	}})
	if err := e.Schedule(t.Context(), snap, 1700000000); err != nil {
		t.Fatal(err)
	}
	scheduled := e.versions[0].plan
	if scheduled == nil {
		t.Fatal("schedule did not cache its plan")
	}
	var masterID int64
	for i := range snap.Hosts[0].Items {
		item := &snap.Hosts[0].Items[i]
		if item.Key == "k" {
			masterID = item.ID
		} else {
			item.Preprocessing[0].Params[0] = "99"
		}
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 16 {
		wg.Go(func() {
			<-start
			detached, plan, err := e.processingPlan(t.Context(), snap.Revision)
			if err != nil || plan != scheduled || detached == snap ||
				plan.dependents[masterID][0].Preprocessing[0].Params[0] != "2" {
				t.Errorf("processing did not attach the detached revision to the compiled plan (error=%v)", err)
			}
		})
	}
	close(start)
	wg.Wait()
}
