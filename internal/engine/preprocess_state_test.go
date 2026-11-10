package engine

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestNativeStatefulPreprocessingComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("provide official stateful preprocessing capture")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "stateful-preprocessing.json"))
	if os.IsNotExist(err) {
		t.Skip("capture predates stateful sequences")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version string
		Cases   []struct {
			Name, Type string
			Steps      []config.Step
			Samples    []struct {
				Value     string
				Clock, NS int64
				Steps     []config.Step
				Changes   [][]config.Step
				Restart   bool
				State     int
			}
			History []struct {
				Clock, NS int64
				Value     string
			}
		}
	}
	if err = json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("empty native capture")
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			host := config.Host{SemanticsVersion: fixture.Version, Items: []config.Item{{Key: "k", ValueType: tc.Type, Preprocessing: tc.Steps}}}
			e, snap, dir := semanticEngine(t, host)
			var history []store.Sample
			publish := func(steps []config.Step) {
				c := &config.Config{SemanticsVersion: fixture.Version, Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k", ValueType: tc.Type, Preprocessing: steps}}}}}
				snap, err = c.Compile()
				if err != nil {
					t.Fatal(err)
				}
				if err = e.Store.Apply(context.Background(), snap); err != nil {
					t.Fatal(err)
				}
			}
			for _, sample := range tc.Samples {
				for _, steps := range sample.Changes {
					publish(steps)
				}
				if sample.Steps != nil {
					publish(sample.Steps)
				}
				if sample.Restart {
					e.Store.Close()
					reopened, openErr := store.Open(dir, 10000)
					if openErr != nil {
						t.Fatal(openErr)
					}
					t.Cleanup(reopened.Close)
					if err = reopened.ResetRuntimeCaches(context.Background()); err != nil {
						t.Fatal(err)
					}
					e = &Engine{Store: reopened}
				}
				_, failed, acceptErr := e.Store.Accept(context.Background(), snap, "h", "", []wire.Value{{Key: "k", Value: &sample.Value, Clock: sample.Clock, NS: sample.NS, State: sample.State}})
				if acceptErr != nil || failed != 0 {
					t.Fatal(failed, acceptErr)
				}
				for _, r := range drainSemantic(t, e) {
					history = append(history, r.History...)
				}
			}
			if len(history) != len(tc.History) {
				t.Fatalf("native=%+v gateway=%+v", tc.History, history)
			}
			for i, want := range tc.History {
				got := history[i]
				same := got.Value == want.Value
				if !same && tc.Type == "float" {
					a, ae := strconv.ParseFloat(got.Value, 64)
					b, be := strconv.ParseFloat(want.Value, 64)
					same = ae == nil && be == nil && math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(b))
				}
				if !same || got.Clock != want.Clock || got.NS != want.NS {
					t.Fatalf("native=%+v gateway=%+v", tc.History, history)
				}
			}
		})
	}
}

func TestPreprocessingGenerationPinsBacklogAndUnrelatedChanges(t *testing.T) {
	ctx := context.Background()
	steps := []config.Step{{Type: "SIMPLE_CHANGE"}}
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint", Preprocessing: steps}}})
	feedSemantic(t, e, snap, "k", "100", 1700000000, 0)
	result := feedSemantic(t, e, snap, "k", "110", 1700000001, 0)
	if len(result[0].History) != 1 || result[0].History[0].Value != "10" {
		t.Fatal(result)
	}
	// An accepted old value remains bound to its generation across publication.
	value := "120"
	if _, failed, err := e.Store.Accept(ctx, snap, "h", "", []wire.Value{{Key: "k", Value: &value, Clock: 1700000002}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	publish := func(newSteps []config.Step, name string) {
		c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k", Name: name, ValueType: "uint", Preprocessing: newSteps}}}}}
		next, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = e.Store.Apply(ctx, next); err != nil {
			t.Fatal(err)
		}
		snap = next
	}
	publish(nil, "")
	publish(steps, "")
	old := drainSemantic(t, e)
	if len(old) != 1 || len(old[0].History) != 1 || old[0].History[0].Value != "10" {
		t.Fatal(old)
	}
	first := feedSemantic(t, e, snap, "k", "130", 1700000003, 0)
	if len(first[0].History) != 0 {
		t.Fatal("old cache revived after A -> empty -> A", first)
	}
	publish(steps, "unrelated label")
	next := feedSemantic(t, e, snap, "k", "140", 1700000004, 0)
	if len(next[0].History) != 1 || next[0].History[0].Value != "10" {
		t.Fatal("unrelated publication reset the cache", next)
	}
}

func TestTrialSharesWholePipelineErrorAndDiscardState(t *testing.T) {
	it := config.Item{ID: 42, Key: "k", ValueType: "uint", Preprocessing: []config.Step{{Type: "DISCARD_UNCHANGED"}, {Type: "SIMPLE_CHANGE"}}}
	results, err := TestItem(context.Background(), config.Host{Name: "h"}, it, []TestSample{{Value: "100", Clock: 10}, {Value: "110", Clock: 11}, {Value: "110", Clock: 12}, {Value: "120", Clock: 13}, {Value: "130", Clock: 14}})
	if err != nil || len(results) != 5 {
		t.Fatal(results, err)
	}
	for i, r := range results {
		wantDiscard := i != 1 && i != 4
		if r.Discarded != wantDiscard || r.Error != "" || !r.Discarded && r.Value != "10" {
			t.Fatal(i, r)
		}
	}
	it.Preprocessing = []config.Step{{Type: "SIMPLE_CHANGE", OnFail: "value", ErrorValue: "7"}}
	results, err = TestItem(context.Background(), config.Host{Name: "h"}, it, []TestSample{{Value: "bad", Clock: 10}, {Value: "100", Clock: 11}, {Value: "110", Clock: 12}})
	if err != nil || results[0].Discarded || results[0].Value != "7" || !results[1].Discarded || results[2].Value != "10" {
		t.Fatal(results, err)
	}
}
