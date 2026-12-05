package assessment

import (
	"errors"
	"testing"

	"zabbix-proxy/internal/config"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestCyclicDiscoveryDoesNotOverflowStack(t *testing.T) {
	// Build a self-referential Discovery cycle in both Config and Snapshot.
	d := &config.Discovery{}
	d.Prototypes = []config.Item{{Key: "loop", Mode: "nested", Discovery: d}}
	c := &config.Config{
		Hosts: []config.Host{{
			Name:  "h",
			Items: []config.Item{{Key: "root", Discovery: d}},
		}},
	}
	if objs := inventory(c, false); len(objs) == 0 {
		t.Fatal("expected non-empty inventory for cyclic config")
	}
	_ = collectConfigSecrets(c, false)

	s := &config.Snapshot{
		Hosts: []config.Host{{
			Name:  "h",
			Items: []config.Item{{Key: "root", Discovery: d}},
		}},
	}
	_, _, _ = snapshotSecrets(s)
}

func TestDiffParityDatawayRuntimeRefsAndPrintErrorPropagation(t *testing.T) {
	oldSnap := &config.Snapshot{
		Revision: 1,
		Dataway:  &config.Dataway{URL: "http://dw-old.example", Batch: 100},
		Hosts: []config.Host{
			{
				Name: "h1",
				Items: []config.Item{
					{ID: 1, Key: "cpu", Delay: "10s"},
					{ID: 2, Key: "mem", Delay: "30s"},
				},
				Triggers: []config.Trigger{
					{ID: "t1", Name: "High CPU", Expression: "last(//cpu)>80"},
				},
			},
			{Name: "removed-host"},
		},
	}
	nextSnap := &config.Snapshot{
		Revision: 2,
		Dataway:  &config.Dataway{URL: "http://dw-new.example", Batch: 200},
		Hosts: []config.Host{
			{
				Name: "h1",
				Items: []config.Item{
					{ID: 1, Key: "cpu", Delay: "20s"},
					{ID: 3, Key: "disk", Delay: "60s"},
				},
				Triggers: []config.Trigger{
					{ID: "t1", Name: "High CPU", Expression: "last(//cpu)>90"},
				},
			},
			{Name: "added-host"},
		},
	}

	changes := diff(oldSnap, nextSnap, nil)
	found := map[string]Change{}
	for _, ch := range changes {
		found[ch.Kind+":"+ch.Action+":"+ch.Host+":"+ch.Object] = ch
	}
	for _, want := range []string{
		"item:update:h1:cpu",
		"item:remove:h1:mem",
		"item:add:h1:disk",
		"trigger:update:h1:t1",
		"host:remove:removed-host:removed-host",
		"host:add:added-host:added-host",
	} {
		ch, ok := found[want]
		if !ok {
			t.Fatalf("missing expected diff change %q in %+v", want, changes)
		}
		if ch.Ref == "" {
			t.Fatalf("change %q missing Ref: %+v", want, ch)
		}
	}

	// Plan must also populate Ref on dataway and runtime changes.
	boot := &config.Config{
		Listen:  ":10051",
		Dataway: config.Dataway{URL: "http://dw-old.example", Batch: 100},
		Hosts:   []config.Host{{Name: "h1", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "cpu", ValueType: "uint"}}}},
	}
	nextCfg := &config.Config{
		Listen:  ":10052",
		Dataway: config.Dataway{URL: "http://dw-new.example", Batch: 200},
		Hosts:   []config.Host{{Name: "h1", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "cpu", ValueType: "uint"}}}},
	}
	bootSnap, err := boot.Compile()
	if err != nil {
		t.Fatal(err)
	}
	candSnap, err := nextCfg.Compile()
	if err != nil {
		t.Fatal(err)
	}
	cand := &Candidate{
		Local:    nextCfg,
		Merged:   nextCfg,
		Snapshot: candSnap,
		Report:   Report{Status: "ready", CandidateHash: "h2"},
	}
	prev := BuildPreview(cand, bootSnap, boot, "")
	var sawDW, sawRT bool
	for _, ch := range prev.Changes {
		if ch.Object == "dataway" {
			sawDW = ch.Ref != ""
		}
		if ch.Object == "runtime" {
			sawRT = ch.Ref != ""
		}
	}
	if !sawDW || !sawRT {
		t.Fatalf("expected non-empty Ref on dataway (%v) and runtime (%v) changes: %+v", sawDW, sawRT, prev.Changes)
	}

	// Text-mode Print must return write errors instead of silently ignoring them.
	rep := Report{Status: "ready"}
	if err := Print(failingWriter{}, rep, "text"); err == nil {
		t.Fatal("Print(text) swallowed writer error")
	}
	if err := Print(failingWriter{}, Preview{Report: rep, PlanHash: "abc"}, "text"); err == nil {
		t.Fatal("Print(text, Preview) swallowed writer error")
	}
}
