package engine

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestLLDTriggerIdentityWithStaticItemReference(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{
		Items: []config.Item{
			{Key: "agent.ping", ValueType: "uint"},
			{
				Key: "lld.rule", ValueType: "text",
				Discovery: &config.Discovery{
					LifetimeType: "DELETE_IMMEDIATELY",
					Prototypes: []config.Item{
						{Key: "disk.busy[{#DEV}]", ValueType: "uint"},
					},
					Triggers: []config.Trigger{
						{
							ID:         "proto-busy",
							Name:       "Disk {#DEV} busy",
							Expression: "last(//disk.busy[{#DEV}])>80 and last(//agent.ping)=1",
						},
					},
				},
			},
		},
	})

	feedSemantic(t, e, snap, "lld.rule", `[{"{#DEV}":"sda"}]`, 1700000000, 0)
	s1, err := e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1.Hosts[0].Triggers) != 1 {
		t.Fatalf("expected 1 trigger after first discovery, got %d", len(s1.Hosts[0].Triggers))
	}
	firstID := s1.Hosts[0].Triggers[0].ID

	// Second LLD cycle must reuse the exact same trigger ID even though the
	// trigger prototype also references static item agent.ping.
	feedSemantic(t, e, s1, "lld.rule", `[{"{#DEV}":"sda"}]`, 1700000060, 0)
	s2, err := e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Hosts[0].Triggers) != 1 {
		t.Fatalf("expected 1 trigger after second discovery, got %d", len(s2.Hosts[0].Triggers))
	}
	if s2.Hosts[0].Triggers[0].ID != firstID {
		t.Fatalf("trigger identity drifted across LLD runs: %q -> %q", firstID, s2.Hosts[0].Triggers[0].ID)
	}
}

func TestLLDSuppressedTriggerPrototypeDependencyDropped(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{
		Items: []config.Item{
			{
				Key: "lld.dep", ValueType: "text",
				Discovery: &config.Discovery{
					LifetimeType: "DELETE_IMMEDIATELY",
					Prototypes: []config.Item{
						{Key: "svc.up[{#SVC}]", ValueType: "uint"},
					},
					Triggers: []config.Trigger{
						{
							ID:         "parent-proto",
							Name:       "Parent {#SVC}",
							Expression: "last(//svc.up[{#SVC}])=0",
						},
						{
							ID:           "child-proto",
							Name:         "Child {#SVC}",
							Expression:   "last(//svc.up[{#SVC}])=2",
							Dependencies: []string{"parent-proto"},
						},
						{
							ID:           "child-ref-proto",
							Name:         "ChildRef {#SVC}",
							Expression:   "last(//svc.up[{#SVC}])=3",
							Dependencies: []string{"\x00Parent {#SVC}\x00last(//svc.up[{#SVC}])=0\x00"},
						},
					},
					Overrides: []config.DiscoveryOverride{
						{
							Name: "suppress-parent",
							Step: "1",
							Filter: &config.DiscoveryFilter{
								EvalType: "0",
								Conditions: []config.FilterCondition{
									{Macro: "{#SVC}", Value: "^web$", Operator: "8"},
								},
							},
							Operations: []config.OverrideOperation{
								{
									Object:   "TRIGGER_PROTOTYPE",
									Operator: "MATCHES_REGEX",
									Value:    "^Parent ",
									Discover: &struct {
										Value string `yaml:"discover" json:"discover"`
									}{Value: "NO_DISCOVER"},
								},
							},
						},
					},
				},
			},
		},
	})

	feedSemantic(t, e, snap, "lld.dep", `[{"{#SVC}":"web"}]`, 1700000000, 0)
	s1, err := e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1.Hosts[0].Triggers) != 2 {
		t.Fatalf("expected 2 child triggers to survive suppressed parent dependency, got %d: %+v", len(s1.Hosts[0].Triggers), s1.Hosts[0].Triggers)
	}
	for _, tr := range s1.Hosts[0].Triggers {
		if len(tr.Dependencies) != 0 {
			t.Fatalf("expected dangling dependency to be dropped on %s, got %v", tr.Name, tr.Dependencies)
		}
	}
}

func TestCalculatedItemStringExpressions(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{
		Items: []config.Item{
			{Key: "doc", ValueType: "text"},
			{Key: "calc.text", Mode: "calculated", ValueType: "text", Delay: "1s", Formula: `concat("v=",jsonpath(last(//doc),"$.name"))`},
			{Key: "calc.num", Mode: "calculated", ValueType: "float", Delay: "1s", Formula: `jsonpath(last(//doc),"$.score")`},
			{Key: "calc.badnum", Mode: "calculated", ValueType: "float", Delay: "1s", Formula: `concat("not-a-number","!")`},
		},
	})
	const clock int64 = 1700000000
	feedSemantic(t, e, snap, "doc", `{"name":"alpha","score":"42.5"}`, clock, 0)
	if err := e.Schedule(ctx, snap, clock+1); err != nil {
		t.Fatal(err)
	}
	drainSemantic(t, e)

	byKey := map[string]config.Item{}
	for _, it := range snap.Hosts[0].Items {
		byKey[it.Key] = it
	}
	hsText, err := e.Store.History(ctx, byKey["calc.text"].ID, 0, 1)
	if err != nil || len(hsText) != 1 || hsText[0].Value != "v=alpha" {
		t.Fatalf("calc.text history=%+v err=%v", hsText, err)
	}
	hsNum, err := e.Store.History(ctx, byKey["calc.num"].ID, 0, 1)
	if err != nil || len(hsNum) != 1 || hsNum[0].Value != "42.5" {
		t.Fatalf("calc.num history=%+v err=%v", hsNum, err)
	}
	hsBad, err := e.Store.History(ctx, byKey["calc.badnum"].ID, 0, 1)
	if err != nil || len(hsBad) != 0 {
		t.Fatalf("calc.badnum should not store non-numeric float: %+v err=%v", hsBad, err)
	}
}

func TestTrendTriggerBlockedByDependencyRecoversInSameWindow(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{
		Items: []config.Item{
			{Key: "parent.flag", ValueType: "uint"},
			{Key: "metric", ValueType: "uint", Trends: "7d"},
		},
		Triggers: []config.Trigger{
			{ID: "parent", Name: "Parent problem", Expression: "last(//parent.flag)=1"},
			{ID: "trend", Name: "Trend alert", Expression: "trendavg(//metric,1h:now/h)>50", Dependencies: []string{"parent"}},
		},
	})
	// Populate the completed hour [1700002800, 1700006400) so at 1700006410
	// trendavg(//metric,1h:now/h) evaluates to 100.
	baseHour := int64(1700002800)
	feedSemantic(t, e, snap, "metric", "100", baseHour+60, 0)
	// Put parent in PROBLEM state before the first tick of the new hour.
	feedSemantic(t, e, snap, "parent.flag", "1", baseHour+3600+5, 0)

	// First timer tick in the new hour: trend trigger is blocked by parent.
	runTimer := func(at int64) {
		t.Helper()
		if err := e.Store.QueueTimer(ctx, snap); err != nil {
			t.Fatal(err)
		}
		in, err := e.Store.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		in.Value.Clock = at
		res, err := e.Process(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Store.Commit(ctx, in, res); err != nil {
			t.Fatal(err)
		}
	}
	runTimer(baseHour + 3600 + 10)
	stateKey := "trigger:" + config.HostIdentity(snap.Hosts[0]) + ":trend"
	raw, err := e.Store.State(ctx, stateKey)
	if err != nil {
		t.Fatal(err)
	}
	if raw != "" {
		t.Fatalf("trend trigger should remain unevaluated while blocked, got %s", raw)
	}

	// Recover parent within the same calendar hour, then fire another timer tick.
	feedSemantic(t, e, snap, "parent.flag", "0", baseHour+3600+20, 0)
	runTimer(baseHour + 3600 + 30)

	raw, err = e.Store.State(ctx, stateKey)
	if err != nil {
		t.Fatal(err)
	}
	var st triggerState
	if err := json.Unmarshal([]byte(raw), &st); err != nil || !st.Problem {
		t.Fatalf("trend trigger should have fired after parent recovered in same window, state=%s err=%v", raw, err)
	}
}

func TestMapMetricKeySpacesMultilineAndMacroFunctions(t *testing.T) {
	m, f, tags := mapMetricKey(`vfs.fs.size["/mnt/my disk",used]`, `vfs.fs.size["{#FSNAME}",used]`)
	if m != "vfs" || f != "vfs.fs.size.used" || tags["fsname"] != "/mnt/my disk" {
		t.Fatalf("spaces in captured param corrupted: %q %q %#v", m, f, tags)
	}
	m, f, tags = mapMetricKey(`custom.metric["line1\nline2",extra space]`, `custom.metric["{#DESC}",extra space]`)
	if m != "custom" || f != "custom.metric.extra.space" || tags["desc"] != `line1\nline2` {
		t.Fatalf("static space sanitization failed: %q %q %#v", m, f, tags)
	}
	m, f, tags = mapMetricKey("multi.line[a\nb]", "multi.line[{#BODY}]")
	if m != "multi" || f != "multi.line" || tags["body"] != "a\nb" {
		t.Fatalf("multiline LLD capture failed: %q %q %#v", m, f, tags)
	}
	m, f, tags = mapMetricKey(`net.if.in[eth,bytes]`, `net.if.in[{{#IFNAME}.regsub("^([a-z]+)", "\1")},bytes]`)
	if m != "net" || f != "net.if.in.bytes" || tags["ifname"] != "eth" {
		t.Fatalf("LLD macro function capture failed: %q %q %#v", m, f, tags)
	}

	out := compileMetricOutput(&config.Host{Name: "h"}, config.Item{Key: "x", ValueType: "float"})
	if _, err := out.sample(&store.Input{}, "float", "NaN"); err == nil {
		t.Fatal("expected NaN float metric to be rejected")
	}
	if _, err := out.sample(&store.Input{}, "float", "+Inf"); err == nil {
		t.Fatal("expected +Inf float metric to be rejected")
	}
}

func TestForeachHostTagsSubgroupsAndNaNPercentile(t *testing.T) {
	h := config.Host{
		Name:   "h",
		Groups: []string{"Linux/Web/Prod"},
		Tags:   config.Tags{"env": {"prod"}},
		Items: []config.Item{
			{Key: "cpu[0]", ValueType: "uint", Tags: config.Tags{"role": {"cpu"}}},
		},
	}
	f, err := parseItemFilter(`//cpu[*]?[group="Linux/Web" and tag="env:prod" and tag="role:cpu"]`, "h")
	if err != nil {
		t.Fatal(err)
	}
	if !f.matches(h, h.Items[0]) {
		t.Fatal("expected foreach filter to match subgroup and inherited host tag")
	}
	fNeg, err := parseItemFilter(`//cpu[*]?[tag<>"env:prod"]`, "h")
	if err != nil {
		t.Fatal(err)
	}
	if fNeg.matches(h, h.Items[0]) {
		t.Fatal("expected negative host tag filter to exclude item")
	}
	if _, err := validateForeach("bucket_percentile", []string{"//b[*]", "5m", "NaN"}, "h", "7.4"); err == nil {
		t.Fatal("expected NaN percentile to be rejected")
	}
}

func TestJSONPathFilterShortCircuit(t *testing.T) {
	doc := `[{"active":false,"text":"abc"},{"active":true,"text":"ok"}]`
	// If && did not short-circuit, evaluating @.text =~ "[" on item 0 would fail with invalid regex.
	got, err := jsonPath(doc, `$[?(@.active == true && @.text == "ok")].text`)
	if err != nil || got != `["ok"]` {
		t.Fatalf("got=%q err=%v", got, err)
	}
	// If && did not short-circuit, evaluating @.text =~ "[" on item 0 would fail with a regex compile error
	// instead of simply finding no matching element.
	got, err = jsonPath(`[{"active":false,"text":"abc"}]`, `$[?(@.active == true && @.text =~ "[")].text`)
	if err == nil || !strings.Contains(err.Error(), "no matching") {
		t.Fatalf("&& failed to short-circuit invalid right operand: got=%q err=%v", got, err)
	}
	// If || did not short-circuit, evaluating @.text =~ "[" would fail with a regex compile error.
	got, err = jsonPath(`[{"active":true,"text":"abc"}]`, `$[?(@.active == true || @.text =~ "[")].text`)
	if err != nil || got != `["abc"]` {
		t.Fatalf("|| failed to short-circuit invalid right operand: got=%q err=%v", got, err)
	}
}

func TestPrometheusIndexedSharedMasterAndEdgeCases(t *testing.T) {
	data := "# HELP\tm\tdescribed with tabs\n# TYPE\tm\tgauge\nm{slot=\"a\"} 2\nm{slot=\"b\"} 4\ninf_metric +Inf\nnan_metric NaN\nother 7\n"
	cache := &parsedPayload{raw: data}
	// First call populates index; subsequent calls hit linesByName.
	if got, err := prometheusPreprocess(data, "other", "value", "", false, cache); err != nil || got != "7" {
		t.Fatalf("first call got=%q err=%v", got, err)
	}
	if !cache.promIndexed || len(cache.linesByName["m"]) != 2 {
		t.Fatalf("expected prometheus index populated, indexed=%v byName=%v", cache.promIndexed, cache.linesByName)
	}
	if got, err := prometheusPreprocess(data, "m", "function", "sum", false, cache); err != nil || got != "6" {
		t.Fatalf("indexed sum got=%q err=%v", got, err)
	}
	raw, err := prometheusPreprocess(data, "m", "", "", true, cache)
	var rows []prometheusRow
	if err != nil || json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 2 || rows[0].Type != "gauge" || rows[0].Help != "described with tabs" {
		t.Fatalf("indexed JSON with tab comments failed: raw=%q err=%v", raw, err)
	}
	if got, err := prometheusPreprocess(data, "inf_metric == +Inf", "value", "", false, cache); err != nil || got != "+Inf" {
		t.Fatalf("+Inf equality failed: got=%q err=%v", got, err)
	}
	if _, err := prometheusPreprocess(data, "nan_metric", "function", "sum", false, cache); err == nil {
		t.Fatal("expected NaN sum to fail")
	}
	if _, err := prometheusPreprocess(data, "inf_metric", "function", "max", false, cache); err == nil {
		t.Fatal("expected +Inf max to fail")
	}
}

func TestExpressionHistoryHostObjectAndFormatEdgeCases(t *testing.T) {
	// Exact uint64 ordering comparisons.
	for formula, want := range map[string]string{
		`18446744073709551615>18446744073709551614`:  "1",
		`18446744073709551614<18446744073709551615`:  "1",
		`18446744073709551615<=18446744073709551614`: "0",
		`18446744073709551614>=18446744073709551615`: "0",
	} {
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatal(formula, err)
		}
		if got := tree.eval(nil); !got.known || valueString(got) != want {
			t.Fatalf("%s: got %+v want %s", formula, got, want)
		}
	}
	if _, err := parseExpression("1e308T"); err == nil {
		t.Fatal("expected suffixed numeric overflow to fail")
	}

	// monoinc/monodec with 1 float sample must return unknown, not 1.
	v, ok := extendedHistory("monoinc", []string{"//x", "#1"}, []store.Sample{{Value: "1.5", Type: "float"}}, historyWindow{}, 1700000000)
	if !ok || v.known {
		t.Fatalf("monoinc on single float sample should be unknown, got %+v", v)
	}
	if _, err := parseHistoryWindow("fuzzytime", []string{"//x", "10s:now-1h"}, 1700000000, 0); err == nil {
		t.Fatal("expected fuzzytime with time shift to fail")
	}

	// timeleft on flat exponential curve (coeff[1] == 0) must return MaxFloat64, not NaN.
	m := predictionModel{fit: "exponential", coeff: []float64{math.Log(10), 0}, scale: 1, center: 0}
	if got := m.timeleft(5, 20); got != math.MaxFloat64 {
		t.Fatalf("expected MaxFloat64 for flat exponential fit, got %v", got)
	}

	// formatSeconds and uptime must not overflow for very large floats.
	if s := formatSeconds(1e306); strings.Contains(s, "Inf") || strings.Contains(s, "NaN") {
		t.Fatalf("formatSeconds overflowed: %q", s)
	}
	if s, err := formatItemValue(config.Item{ValueType: "float", Units: "uptime"}, "1e20", "UTC"); err != nil || strings.Contains(s, "-") {
		t.Fatalf("uptime large float failed: %q err=%v", s, err)
	}

	// Multiple IPv6 addresses on the same interface must merge into IP6All.
	ctx := context.Background()
	on := true
	cfg := &config.Config{
		HostObjects: &config.HostObjects{Enabled: &on, Interval: "60s"},
		Hosts: []config.Host{{
			Name: "h", Allowed: []string{"127.0.0.1"},
			Items: []config.Item{{Key: "vfs.file.contents[/proc/net/if_inet6]", Mode: "active", ValueType: "text", HostObjectItem: true}},
		}},
	}
	snap, err := cfg.Compile()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir()+"/state", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	defer e.Close()
	ipv6 := "20010db8000000000000000000000001 02 40 00 80 eth0\n20010db8000000000000000000000002 02 40 00 80 eth0\n"
	clock := int64(1700000000)
	if _, failed, err := st.Accept(ctx, snap, "h", "", []wire.Value{{Key: "vfs.file.contents[/proc/net/if_inet6]", Value: &ipv6, Clock: clock}}); err != nil || failed != 0 {
		t.Fatalf("Accept failed=%d err=%v", failed, err)
	}
	drainSemantic(t, e)
	res, err := e.hostObject(ctx, snap, &store.Input{Host: "h", Value: wire.Value{Clock: clock + 1}}, &snap.Hosts[0])
	if err != nil || len(res.Outputs) != 1 {
		t.Fatalf("hostObject outputs=%d err=%v", len(res.Outputs), err)
	}
	if !strings.Contains(string(res.Outputs[0].Payload), "2001:db8::1") || !strings.Contains(string(res.Outputs[0].Payload), "2001:db8::2") {
		t.Fatalf("expected both IPv6 addresses preserved in host object payload")
	}
}
