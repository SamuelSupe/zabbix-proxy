package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func semanticEngine(t *testing.T, host config.Host) (*Engine, *config.Snapshot, string) {
	t.Helper()
	host.Name = "h"
	host.Allowed = []string{"127.0.0.1"}
	c := &config.Config{Hosts: []config.Host{host}, RegularExpressions: host.RegularExpressions, Timezone: host.Timezone}
	snap, e := c.Compile()
	if e != nil {
		t.Fatal(e)
	}
	if e = Validate(snap); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "state")
	s, e := store.Open(path, 10000)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(s.Close)
	if e = s.Apply(context.Background(), snap); e != nil {
		t.Fatal(e)
	}
	return &Engine{Store: s}, snap, path
}

func TestProcessingCachePinsPrivateSnapshotsAcrossPublicationAndEviction(t *testing.T) {
	ctx := context.Background()
	e, old, _ := semanticEngine(t, config.Host{Tags: config.Tags{"profile": {"k"}}, Items: []config.Item{
		{Key: "k", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"2"}}}},
		{Key: "child", Mode: "dependent", Master: "k", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"2"}}}},
	}})
	check := func(snap *config.Snapshot, want, child, measurement, field string, clock int64) {
		t.Helper()
		results := feedSemantic(t, e, snap, "k", "7", clock, 0)
		if len(results) != 1 || len(results[0].History) != 2 || results[0].History[0].Value != want || results[0].History[1].Value != child {
			t.Fatal(results, want, child)
		}
		if len(results[0].Outputs) != 2 || results[0].Outputs[0].Category != "metric" {
			t.Fatalf("revision %d: expected root and dependent metrics, got %v", snap.Revision, results[0].Outputs)
		}
		decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
		defer point.PutDecoder(decoder)
		points, err := decoder.Decode(results[0].Outputs[0].Payload)
		if err != nil || len(points) != 1 || points[0].Name() != measurement || points[0].Get(field) == nil ||
			points[0].GetTag("profile") != measurement {
			t.Fatalf("revision %d: want %s:%s and its profile tag, got %v (%v)", snap.Revision, measurement, field, points, err)
		}
	}
	check(old, "14", "28", "k", "value_uint", 1700000000)
	// Changing a caller-owned copy must neither alter WAL configuration nor the
	// cached execution of queued data under the published revision.
	old.Hosts[0].Items[0].Preprocessing[0].Params[0] = "99"
	old.Hosts[0].Items[0].Measurement = "caller_copy"
	old.Hosts[0].Tags["profile"] = []string{"caller_copy"}
	check(old, "14", "28", "k", "value_uint", 1700000001)
	for _, factor := range []string{"3", "4"} {
		measurement := "metrics_" + factor
		c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Tags: config.Tags{"profile": {measurement}}, Items: []config.Item{
			{Key: "k", ValueType: "uint", Measurement: measurement, Field: "count", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{factor}}}},
			{Key: "child", Mode: "dependent", Master: "k", ValueType: "uint"},
		}}}}
		next, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = e.Store.Apply(ctx, next); err != nil {
			t.Fatal(err)
		}
		if next.Hosts[0].Items[0].ID != old.Hosts[0].Items[0].ID {
			t.Fatal("metric mapping update changed item identity")
		}
		want := "21"
		if factor == "4" {
			want = "28"
		}
		check(next, want, want, measurement, "count", 1700000002)
	}
	check(old, "14", "28", "k", "value_uint", 1700000003)
}
func drainSemantic(t *testing.T, e *Engine, checkedAt ...int64) []store.Result {
	t.Helper()
	var results []store.Result
	ctx := context.Background()
	for {
		in, err := e.Store.Next(ctx)
		if err == store.ErrEmpty {
			return results
		}
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.Process(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if len(checkedAt) != 0 && checkedAt[0] != 0 {
			for _, d := range r.Discoveries {
				d.CheckedAt = checkedAt[0]
			}
		}
		if err = e.Store.Commit(ctx, in, r); err != nil {
			t.Fatal(err)
		}
		results = append(results, r)
	}
}
func feedSemantic(t *testing.T, e *Engine, snap *config.Snapshot, key, value string, clock int64, state int, checkedAt ...int64) []store.Result {
	t.Helper()
	_, failed, err := e.Store.Accept(context.Background(), snap, "h", "", []wire.Value{{Key: key, Value: &value, Clock: clock, State: state}})
	if err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	return drainSemantic(t, e, checkedAt...)
}
func eventKinds(t *testing.T, r []store.Result) []string {
	t.Helper()
	var kinds []string
	for _, result := range r {
		for _, o := range result.Outputs {
			if o.Category != "keyevent" {
				continue
			}
			d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
			points, e := d.Decode(o.Payload)
			point.PutDecoder(d)
			if e != nil {
				t.Fatal(e)
			}
			for _, p := range points {
				kinds = append(kinds, p.GetTag("event_kind"))
			}
		}
	}
	return kinds
}
func TestCalculatedScheduleGraphAndRestart(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "used", ValueType: "uint"}, {Key: "total", ValueType: "uint"}, {Key: "z.percent", Mode: "calculated", Delay: "10s", Formula: "100*last(//used)/last(//total)"}, {Key: "a.final", Mode: "calculated", Delay: "10s", Formula: "last(//z.percent)+1"}}})
	const clock int64 = 1700000000
	if err := e.Schedule(ctx, snap, clock); err != nil {
		t.Fatal(err)
	}
	initial := drainSemantic(t, e)
	if len(initial) != 2 || len(eventKinds(t, initial)) != 2 {
		t.Fatal(initial)
	}
	feedSemantic(t, e, snap, "used", "40", clock+1, 0)
	feedSemantic(t, e, snap, "total", "100", clock+2, 0)
	firstDue := int64(1 << 62)
	for _, it := range snap.Hosts[0].Items {
		if it.Mode == "calculated" {
			interval, _ := config.ParseInterval(it.Delay)
			due := interval.Next(time.Unix(clock, 0), uint64(it.ID)).Unix()
			if due < firstDue {
				firstDue = due
			}
		}
	}
	if err := e.Schedule(ctx, snap, firstDue-1); err != nil {
		t.Fatal(err)
	}
	if got := drainSemantic(t, e); len(got) != 0 {
		t.Fatal("calculated item ran before its interval")
	}
	if err := e.Schedule(ctx, snap, clock+10); err != nil {
		t.Fatal(err)
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	if err = e.Schedule(ctx, snap, clock+10); err != nil {
		t.Fatal(err)
	}
	results := drainSemantic(t, e)
	if len(results) != 2 {
		t.Fatal("duplicate scheduling after restart", len(results))
	}
	got := map[string]string{}
	for _, r := range results {
		for _, h := range r.History {
			for _, it := range snap.Hosts[0].Items {
				if it.ID == h.ItemID {
					got[it.Key] = h.Value
				}
			}
		}
	}
	if got["z.percent"] != "40" || got["a.final"] != "41" {
		t.Fatal(got)
	}
}
func TestUnsupportedRecoveryPreprocessingAndUnsignedTruncation(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint", Preprocessing: []config.Step{{Type: "CHECK_NOT_SUPPORTED", Params: []string{"0", "timeout ([0-9]+)"}, OnFail: "value", ErrorValue: `\1.9`}}}}})
	r := feedSemantic(t, e, snap, "k", "timeout 17", 1700000000, 1)
	if len(r[0].History) != 1 || r[0].History[0].Value != "17" {
		t.Fatal(r)
	}
	r = feedSemantic(t, e, snap, "k", "access denied", 1700000001, 1)
	if kinds := eventKinds(t, r); len(kinds) != 1 || kinds[0] != "unsupported" {
		t.Fatal(kinds)
	}
	r = feedSemantic(t, e, snap, "k", "18446744073709551615", 1700000002, 0)
	if r[0].History[0].Value != "18446744073709551615" || len(eventKinds(t, r)) != 1 {
		t.Fatal(r)
	}
	r = feedSemantic(t, e, snap, "k", "not a number", 1700000003, 0)
	if len(r[0].History) != 0 || eventKinds(t, r)[0] != "unsupported" {
		t.Fatal(r)
	}
}
func TestTriggerDependencyWaitsForFreshDependentSamples(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "root"}, {Key: "middle"}, {Key: "child"}}, Triggers: []config.Trigger{{ID: "root", Expression: "last(//root)>0"}, {ID: "middle", Expression: "last(//middle)>0", Dependencies: []string{"root"}}, {ID: "child", Expression: "last(//child)>0", Dependencies: []string{"middle"}}}})
	const clock int64 = 1700000000
	if len(eventKinds(t, feedSemantic(t, e, snap, "root", "1", clock, 0))) != 1 {
		t.Fatal("root problem missing")
	}
	for _, key := range []string{"middle", "child"} {
		if kinds := eventKinds(t, feedSemantic(t, e, snap, key, "1", clock+1, 0)); len(kinds) != 0 {
			t.Fatal("transitive dependency not suppressed", key, kinds)
		}
	}
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "root", "0", clock+2, 0)); len(kinds) != 1 || kinds[0] != "trigger_recovery" {
		t.Fatal(kinds)
	}
	raw, _ := e.Store.State(context.Background(), "trigger:h:child")
	if raw != "" {
		var v triggerState
		json.Unmarshal([]byte(raw), &v)
		if v.Problem {
			t.Fatal("child re-evaluated without fresh input")
		}
	}
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "child", "1", clock+3, 0)); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
}
func TestLLDPathsFiltersContextMacrosAndStableRediscovery(t *testing.T) {
	h := config.Host{
		Macros: map[string]string{"{$LIMIT}": "10", `{$LIMIT:"/data"}`: "20"},
		Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{
			Lifetime: "1d", MacroPaths: map[string]string{"{#NAME}": "$.name", "{#TYPE}": "$.type"},
			Filter: &config.DiscoveryFilter{EvalType: "AND_OR", Conditions: []config.FilterCondition{
				{Macro: "{#TYPE}", Value: "^ext4$"}, {Macro: "{#TYPE}", Value: "^xfs$"}, {Macro: "{#NAME}", Operator: "NOT_MATCHES_REGEX", Value: "^/tmp$"},
			}},
			Prototypes: []config.Item{{Key: "size[{#NAME}]", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{`{$LIMIT:"{#NAME}"}`}}}}},
		}}},
	}

	e, snap, _ := semanticEngine(t, h)
	payload := `[{"name":"/","type":"ext4"},{"name":"/data","type":"xfs"},{"name":"/tmp","type":"ext4"},{"name":"/dev","type":"tmpfs"}]`
	feedSemantic(t, e, snap, "discover", payload, 1700000000, 0)
	next, err := e.Store.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Hosts[0].Items) != 3 {
		t.Fatal(next.Hosts[0].Items)
	}
	for _, it := range next.Hosts[0].Items {
		if it.Discovery != nil {
			continue
		}
		want := "10"
		if it.Key == "size[/data]" {
			want = "20"
		}
		if it.Preprocessing[0].Params[0] != want {
			t.Fatal(it)
		}
	}
	revision := next.Revision
	feedSemantic(t, e, next, "discover", payload, 1700000010, 0)
	next, err = e.Store.Snapshot(context.Background(), 0)
	if err != nil || next.Revision != revision {
		t.Fatal(next, err)
	}
}
func TestLLDMissingMacroNegationKeepsValidRowsAndClearsDiagnostic(t *testing.T) {
	h := config.Host{Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{
		Lifetime: "1h", Filter: &config.DiscoveryFilter{EvalType: "FORMULA", Formula: "not A", Conditions: []config.FilterCondition{{ID: "A", Macro: "{#FLAG}", Value: "yes"}}},
		Prototypes: []config.Item{{Key: "value[{#ID}]", ValueType: "uint"}},
	}}}}
	e, snap, _ := semanticEngine(t, h)
	result := feedSemantic(t, e, snap, "discover", `[{"{#ID}":"missing"},{"{#ID}":"valid","{#FLAG}":"no"}]`, 1700000000, 0)
	if len(result[0].Discoveries) == 0 || len(result[0].Discoveries[0].Errors) == 0 {
		t.Fatal("missing filter diagnostic", result)
	}
	snap, err := e.Store.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Hosts[0].Items) != 2 || snap.Hosts[0].Items[1].Key != "value[valid]" {
		t.Fatal(snap.Hosts[0].Items)
	}
	id := snap.Hosts[0].Items[1].ID
	feedSemantic(t, e, snap, "value[valid]", "17", 1700000001, 0)
	result = feedSemantic(t, e, snap, "discover", `[{"{#ID}":"valid","{#FLAG}":"no"}]`, 1700000002, 0)
	if len(result[0].Discoveries) == 0 || len(result[0].Discoveries[0].Errors) != 0 {
		t.Fatal(result)
	}
	snap, _ = e.Store.Snapshot(context.Background(), 0)
	if snap.Hosts[0].Items[1].ID != id {
		t.Fatal("valid resource recreated")
	}
	raw, _ := e.Store.State(context.Background(), fmt.Sprintf("item:%d", snap.Hosts[0].Items[0].ID))
	var status struct{ Error string }
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), &status); err != nil || status.Error != "" {
			t.Fatal(raw, err)
		}
	}
}

func TestLLDCollisionsIsolateDependentChainsAndRetainHistory(t *testing.T) {
	h := config.Host{Items: []config.Item{{Key: "value[a]", ValueType: "uint"}, {Key: "discover", ValueType: "text", Discovery: &config.Discovery{
		Lifetime: "1h", Prototypes: []config.Item{
			{Key: "chained[{#ID}]", ValueType: "uint", Mode: "dependent", Master: "scaled[{#ID}]"},
			{Key: "scaled[{#ID}]", ValueType: "uint", Mode: "dependent", Master: "value[{#ID}]", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"2"}}}},
			{Key: "value[{#ID}]", ValueType: "uint"},
		}, Triggers: []config.Trigger{{ID: "alarm", Name: "Alarm {#ID}", Expression: "last(//chained[{#ID}])>1"}},
	}}}}
	e, snap, path := semanticEngine(t, h)
	ctx := context.Background()
	payload := `[{"{#ID}":"a"},{"{#ID}":"b"},{"{#ID}":"b"}]`
	result := feedSemantic(t, e, snap, "discover", payload, 1700000000, 0)
	if len(result[0].Discoveries) == 0 || len(result[0].Discoveries[0].Errors) == 0 {
		t.Fatal(result)
	}
	snap, err := e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Hosts[0].Items) != 5 || len(snap.Hosts[0].Triggers) != 1 {
		t.Fatal(snap.Hosts[0])
	}
	var id int64
	for _, it := range snap.Hosts[0].Items {
		if it.Key == "chained[b]" {
			id = it.ID
		}
	}
	feedSemantic(t, e, snap, "value[a]", "9", 1700000001, 0)
	problems, _ := e.Store.Problems(ctx)
	if len(problems) != 0 {
		t.Fatal("colliding master redirected into discovery", problems)
	}
	feedSemantic(t, e, snap, "value[b]", "3", 1700000002, 0)
	e.Close()
	e.Store.Close()
	state, err := store.Open(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	restarted := &Engine{Store: state}
	defer restarted.Close()
	snap, _ = state.Snapshot(ctx, 0)
	feedSemantic(t, restarted, snap, "discover", payload, 1700000003, 0)
	history, err := state.History(ctx, id, 0, 1)
	if err != nil || len(history) != 1 || history[0].Value != "6" {
		t.Fatal(history, err)
	}
	problems, err = state.Problems(ctx)
	if err != nil || len(problems) != 1 || problems[0].Name != "Alarm b" {
		t.Fatal(problems, err)
	}
}

func TestLLDCompositeMacroValuesFollowSourceVersion(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		for _, path := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/path=%v", version, path), func(t *testing.T) {
				d := &config.Discovery{Lifetime: "1h", Filter: &config.DiscoveryFilter{Conditions: []config.FilterCondition{{Macro: "{#VALUE}", Operator: "EXISTS"}}}, Prototypes: []config.Item{{Key: "value[{#ID}]", Name: "Value {#VALUE}", ValueType: "uint"}}}
				field := "{#VALUE}"
				if path {
					field = "value"
					d.MacroPaths = map[string]string{"{#VALUE}": "$.value"}
				}
				var rows []map[string]any
				for i, v := range []any{map[string]any{"x": 1}, []any{"x"}, nil, true, 17, "text"} {
					rows = append(rows, map[string]any{"{#ID}": strconv.Itoa(i), field: v})
				}
				payload, _ := json.Marshal(rows)
				e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: version, Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: d}}})
				result := feedSemantic(t, e, snap, "discover", string(payload), 1700000000, 0)
				if len(result[0].Discoveries) == 0 || len(result[0].Discoveries[0].Errors) != 0 {
					t.Fatal(result)
				}
				snap, err := e.Store.Snapshot(context.Background(), 0)
				if err != nil {
					t.Fatal(err)
				}
				want := 3
				if path || version == "7.4" {
					want = 6
				}
				if len(snap.Hosts[0].Items) != want+1 {
					t.Fatal(snap.Hosts[0].Items)
				}
				for _, it := range snap.Hosts[0].Items {
					if it.Key == "value[2]" && it.Name != "Value null" {
						t.Fatal(it.Name)
					}
				}
			})
		}
	}
}

func TestJSONPathSelectionsAndAggregates(t *testing.T) {
	input := `{"rows":[{"v":2},{"v":3}],"a.b":{"x":4}}`
	for _, tc := range []struct{ path, want string }{{"$.rows[*].v", "[2,3]"}, {"$.rows[*].v.sum()", "5"}, {"$.rows[*].v.avg()", "2.5"}, {"$.rows[-1].v", "3"}, {"$['a.b'].x", "4"}, {"$.rows.length()", "2"}, {"$.rows[0,1].v.first()", "2"}} {
		v, err := jsonPath(input, tc.path)
		if err != nil || v != tc.want {
			t.Fatal(tc.path, v, err)
		}
	}
	if _, err := jsonPath(input+`{}`, "$.rows"); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}
func TestPlanRejectsMissingReferencesAndCycles(t *testing.T) {
	for i, h := range []config.Host{
		{Items: []config.Item{{Key: "a"}}, Triggers: []config.Trigger{{ID: "missing", Expression: "last(//missing)>0"}}},
		{Items: []config.Item{{Key: "a", Mode: "calculated", Formula: "last(//b)"}, {Key: "b", Mode: "dependent", Master: "a"}}},
		{Items: []config.Item{{Key: "a", Mode: "calculated", Formula: "length(concat(last(//b),\"x\"))"}, {Key: "b", Mode: "dependent", Master: "a"}}},
		{Items: []config.Item{{Key: "a"}}, Triggers: []config.Trigger{{ID: "a", Expression: "last(//a)>0", Dependencies: []string{"b"}}, {ID: "b", Expression: "last(//a)>0", Dependencies: []string{"a"}}}},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			h.Name = "h"
			h.Allowed = []string{"127.0.0.1"}
			c := &config.Config{Hosts: []config.Host{h}}
			snap, err := c.Compile()
			if err == nil {
				err = Validate(snap)
			}
			if err == nil {
				t.Fatal("invalid graph accepted")
			}
		})
	}
}

func TestTriggerUnknownPreservesProblemAndReleasesDependencies(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "root"}, {Key: "child"}}, Triggers: []config.Trigger{{ID: "root", Expression: "last(//root)>0"}, {ID: "child", Expression: "last(//child)>0", Dependencies: []string{"root"}}}})
	feedSemantic(t, e, snap, "root", "1", 1700000000, 0)
	r := feedSemantic(t, e, snap, "root", "timeout", 1700000001, 1)
	kinds := eventKinds(t, r)
	if len(kinds) != 1 || kinds[0] != "unsupported" {
		t.Fatal(kinds)
	}
	raw, _ := e.Store.State(context.Background(), "trigger:h:root")
	var state triggerState
	json.Unmarshal([]byte(raw), &state)
	if !state.Problem || !state.Unknown {
		t.Fatal(state)
	}
	kinds = eventKinds(t, feedSemantic(t, e, snap, "child", "1", 1700000002, 0))
	if len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
}
func TestExpressionComplexityIsRejectedBeforeEvaluation(t *testing.T) {
	if _, err := parseExpression(strings.Repeat("(", 200) + "1" + strings.Repeat(")", 200)); err == nil {
		t.Fatal("excessive expression depth accepted")
	}
	if _, err := parseExpression(strings.Repeat("abs(", 200) + "1" + strings.Repeat(")", 200)); err == nil {
		t.Fatal("excessive nested function depth accepted")
	}
}

func TestExportedExecutionObjectsCompileForEachSourceVersion(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		t.Run(version, func(t *testing.T) {
			body := `{"zabbix_export":{"version":"` + version + `","templates":[{"template":"T","macros":[{"macro":"{$TH}","value":"5"}],"items":[{"key":"sample","type":"ZABBIX_ACTIVE","value_type":"FLOAT"},{"key":"calculated","type":"CALCULATED","params":"last(//sample)*2","value_type":"FLOAT"}],"triggers":[{"uuid":"parent","name":"parent","expression":"last(/T/sample)>{$TH}"},{"uuid":"child","name":"child","expression":"last(/T/sample)>10","dependencies":[{"expression":"last(/T/sample)>{$TH}"}]}],"discovery_rules":[{"key":"discover","type":"ZABBIX_ACTIVE","filter":{"evaltype":"AND_OR","conditions":[{"macro":"{#NAME}","value":"^/","operator":"MATCHES_REGEX"}]},"lld_macro_paths":[{"lld_macro":"{#NAME}","path":"$.name"}],"item_prototypes":[{"key":"fs[{#NAME}]","type":"ZABBIX_ACTIVE","value_type":"UNSIGNED"}]}]}],"hosts":[{"host":"h","templates":[{"name":"T"}]},{"host":"h2","templates":[{"name":"T"}]}]}}`
			c := &config.Config{}
			if err := c.ImportBytes([]byte(body)); err != nil {
				t.Fatal(err)
			}
			for i := range c.Hosts {
				c.Hosts[i].Allowed = []string{"127.0.0.1"}
			}
			for pass := 0; pass < 2; pass++ {
				snap, err := c.Compile()
				if err != nil {
					t.Fatal(err)
				}
				if err = Validate(snap); err != nil {
					t.Fatal(err)
				}
				for _, h := range snap.Hosts {
					for _, tr := range h.Triggers {
						if tr.ID == "child" && tr.Dependencies[0] != "last(/"+h.Name+"/sample)>5" {
							t.Fatal(h.Name, tr.Dependencies)
						}
					}
				}
			}
		})
	}
}

func TestRootTriggerAcrossLinkedTemplatesBindsEachHost(t *testing.T) {
	body := `{"zabbix_export":{"version":"7.4","templates":[{"template":"A","items":[{"key":"a","type":"ZABBIX_ACTIVE"}]},{"template":"B","items":[{"key":"b","type":"ZABBIX_ACTIVE","triggers":[{"uuid":"child","name":"child","expression":"length(last(/B/b))>0","dependencies":[{"expression":"last(/A/a)>0 and last(/B/b)>0"}]}]}]}],"triggers":[{"uuid":"parent","name":"parent","expression":"last(/A/a)>0 and last(/B/b)>0"}],"hosts":[{"host":"one","templates":[{"name":"A"},{"name":"B"}]},{"host":"two","templates":[{"name":"A"},{"name":"B"}]}]}}`
	c := &config.Config{}
	if err := c.ImportBytes([]byte(body)); err != nil {
		t.Fatal(err)
	}
	for i := range c.Hosts {
		c.Hosts[i].Allowed = []string{"127.0.0.1"}
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(snap); err != nil {
		t.Fatal(err)
	}
	for _, h := range snap.Hosts {
		if len(h.Triggers) != 2 {
			t.Fatal(h.Name, h.Triggers)
		}
		for _, tr := range h.Triggers {
			if strings.Contains(tr.Expression, "/A/") || strings.Contains(tr.Expression, "/B/") {
				t.Fatal("unbound template reference", tr)
			}
			if tr.ID == "child" && tr.Dependencies[0] != "last(/"+h.Name+"/a)>0 and last(/"+h.Name+"/b)>0" {
				t.Fatal(tr)
			}
		}
	}
}

func TestLLDAutomaticDisableRediscoveryAndNeverDeleteAfterReopen(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{SemanticsVersion: "7.4", Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{LifetimeType: "NEVER", EnabledLifetimeType: "AFTER", EnabledLifetime: "10s", Prototypes: []config.Item{{Key: "sensor[{#NAME}]"}}, Triggers: []config.Trigger{{ID: "high", Name: "high {#NAME}", Expression: "last(//sensor[{#NAME}])>5"}}}}}})
	clock := time.Now().Unix()
	feedSemantic(t, e, snap, "discover", `[{"{#NAME}":"a"}]`, clock, 0)
	snap, _ = e.Store.Snapshot(ctx, 0)
	feedSemantic(t, e, snap, "discover", `[]`, clock, 0)
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	feedSemantic(t, e, snap, "discover", `[]`, clock+5, 0, clock+5)
	current, _ := s.Snapshot(ctx, 0)
	if current.Revision != snap.Revision {
		t.Fatal("disabled before threshold", current.Revision, snap.Revision)
	}
	feedSemantic(t, e, current, "discover", `[]`, clock+100000, 0, clock+100000)
	current, _ = s.Snapshot(ctx, 0)
	if len(current.Hosts[0].Items) != 2 || len(current.Hosts[0].Triggers) != 1 {
		t.Fatal("NEVER policy deleted resources", current)
	}
	for _, it := range current.Hosts[0].Items {
		if it.DiscoveryParent != 0 && (config.Active(it.Enabled) || !it.DiscoveryDisabled) {
			t.Fatal("lost item was not automatically disabled", it)
		}
	}
	if tr := current.Hosts[0].Triggers[0]; config.Active(tr.Enabled) || !tr.DiscoveryDisabled {
		t.Fatal("lost trigger was not automatically disabled", tr)
	}
	feedSemantic(t, e, current, "discover", `[{"{#NAME}":"a"}]`, clock+100001, 0)
	current, _ = s.Snapshot(ctx, 0)
	for _, it := range current.Hosts[0].Items {
		if !config.Active(it.Enabled) || it.DiscoveryDisabled {
			t.Fatal("rediscovery did not restore item", it)
		}
	}
	if tr := current.Hosts[0].Triggers[0]; !config.Active(tr.Enabled) || tr.DiscoveryDisabled {
		t.Fatal("rediscovery did not restore trigger", tr)
	}
}

func TestLLDFromPreviousConfigurationCannotOverwriteCurrentGraph(t *testing.T) {
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1d", Prototypes: []config.Item{{Key: "k[{#NAME}]", ValueType: "uint"}}}}}})
	payload := `[{"{#NAME}":"old"}]`
	if _, _, err := e.Store.Accept(ctx, snap, "h", "", []wire.Value{{Key: "discover", Value: &payload, Clock: 1700000000}}); err != nil {
		t.Fatal(err)
	}
	next := *snap
	next.Hash = "changed"
	if err := e.Store.Apply(ctx, &next); err != nil {
		t.Fatal(err)
	}
	drainSemantic(t, e)
	current, err := e.Store.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts[0].Items) != 1 {
		t.Fatal(current, err)
	}
}

func TestSameTemplateTriggerOnTwoHostsGetsDistinctEventIdentity(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k"}}, Triggers: []config.Trigger{{ID: "shared", Expression: "last(/h/k)>0"}}}, {Name: "h2", Allowed: []string{"127.0.0.1"}, Triggers: []config.Trigger{{ID: "shared", Expression: "last(/h/k)>0"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "state"), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	results := feedSemantic(t, &Engine{Store: s}, snap, "k", "1", 1700000000, 0)
	ids := map[string]bool{}
	for _, r := range results {
		for _, o := range r.Outputs {
			if o.Category != "keyevent" {
				continue
			}
			d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
			points, err := d.Decode(o.Payload)
			point.PutDecoder(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range points {
				ids[p.GetTag("df_event_id")] = true
			}
		}
	}
	if len(ids) != 2 {
		t.Fatal("template event IDs collided", ids)
	}
}

func TestCollectionEventIDsSeparateHostsAndRemainStableOnRetry(t *testing.T) {
	ids := map[string]bool{}
	for _, host := range []string{"first-gateway-host", "second-gateway-host", "first-gateway-host"} {
		out, err := event(&store.Input{ID: 1, Value: wire.Value{Clock: 1700000000}}, &config.Host{Name: host}, config.Item{ID: 1, Key: "k"}, "unsupported", "error", "Agent error", "fault")
		if err != nil {
			t.Fatal(err)
		}
		decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
		points, err := decoder.Decode(out.Payload)
		point.PutDecoder(decoder)
		if err != nil || len(points) != 1 {
			t.Fatal(points, err)
		}
		ids[points[0].GetTag("df_event_id")] = true
	}
	if len(ids) != 2 {
		t.Fatal("collection event identities collided or changed on retry", ids)
	}
}

func TestTriggerDisabledAndNoRecoveryModes(t *testing.T) {
	off := false
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k"}}, Triggers: []config.Trigger{{ID: "disabled", Expression: "last(//k)>0", Enabled: &off}, {ID: "latched", Expression: "last(//k)>0", RecoveryMode: "NONE"}, {ID: "automatic", Expression: "last(//k)>0", Recovery: "0", RecoveryMode: "EXPRESSION"}}})
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "k", "1", 1700000000, 0)); len(kinds) != 2 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "k", "0", 1700000001, 0)); len(kinds) != 1 || kinds[0] != "trigger_recovery" {
		t.Fatal("no-recovery trigger recovered", kinds)
	}
}

func TestOversizedDiscoveryBecomesAnomalyWithoutPublishingGraph(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1d", Prototypes: []config.Item{{Key: "k[{#NAME}]"}}}}}})
	payload, _ := json.Marshal([]map[string]string{{"{#NAME}": strings.Repeat("x", 65537)}})
	results := feedSemantic(t, e, snap, "discover", string(payload), 1700000000, 0)
	kinds := eventKinds(t, results)
	if len(kinds) != 1 || kinds[0] != "unsupported" {
		t.Fatal(kinds)
	}
	current, err := e.Store.Snapshot(context.Background(), 0)
	if err != nil || current.Revision != snap.Revision || len(current.Hosts[0].Items) != 1 {
		t.Fatal(current, err)
	}
}

func TestJSONPathFiltersDetachedSlicesAndFunctions(t *testing.T) {
	input := `{"limit":50,"rows":[{"name":"cpu0","used":"80","total":100,"a.b":[60]},{"name":"disk","used":20,"total":100,"a.b":[40]},{"name":"cpu1","used":90,"total":100}],"nested":{"name":"nested"}}`
	for _, tc := range []struct{ path, want string }{
		{`$.rows[?(@.name =~ '^cpu[0-9]+$' && @.used / @.total * 100 >= $.limit)].name`, `["cpu0","cpu1"]`},
		{`$.rows[?(@['a.b'][0] > $.limit)].name.first()`, "cpu0"},
		{`$.rows[?(@.missing == 1 || @.name == 'disk')].name.first()`, "disk"},
		{`$.rows[?(!(@.name == 'disk'))].name`, `["cpu0","cpu1"]`},
		{`$.rows[-2:].name`, `["disk","cpu1"]`},
		{`$.rows[: -1].name`, `["cpu0","disk"]`},
		{`$..name`, `["nested","cpu0","disk","cpu1"]`},
		{`$.rows[?(@.name == 'disk')].name~`, `["name"]`},
		{`$.rows[?(@.name == 'cpu0')]['a.b'].first().length()`, "1"},
		{`$.rows[?(@.used > 1000)].length()`, "0"},
		{`$.rows[?(@.missing != 'x')].name`, `["cpu0","disk","cpu1"]`},
		{`$.rows[?(!@.missing)].name`, `["cpu0","disk","cpu1"]`},
		{`$.rows[?(@.name > 'a')].name`, `["cpu0","disk","cpu1"]`},
		{`$.rows[?(@.used / 0 > 1)].name`, `["cpu0","disk","cpu1"]`},
	} {
		got, err := jsonPath(input, tc.path)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got=%q want=%q error=%v", tc.path, got, tc.want, err)
		}
	}
	for _, path := range []string{`$.rows[?(@.used > )]`, `$.rows[?(@..name == 'cpu0')]`, `$.rows[?(@.name[*] == 'cpu0')]`, `$.rows[0:2:1]`, `$.rows.first().name`} {
		if _, err := jsonPath(input, path); err == nil {
			t.Fatalf("invalid path accepted: %s", path)
		}
	}
}

func TestLLDTriggerOverridesAndDurableLostLifecycle(t *testing.T) {
	ctx := context.Background()
	period := func(s string) *struct {
		Value string `yaml:"delay" json:"delay"`
	} {
		return &struct {
			Value string `yaml:"delay" json:"delay"`
		}{s}
	}
	status := func(s string) *struct {
		Value string `yaml:"status" json:"status"`
	} {
		return &struct {
			Value string `yaml:"status" json:"status"`
		}{s}
	}
	severity := func(s string) *struct {
		Value string `yaml:"severity" json:"severity"`
	} {
		return &struct {
			Value string `yaml:"severity" json:"severity"`
		}{s}
	}
	h := config.Host{Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Lifetime: "60s", Prototypes: []config.Item{{Name: "sensor {#NAME}", Key: "sensor[{#NAME}]"}}, Triggers: []config.Trigger{{ID: "high", Name: "high {#NAME}", Expression: "last(//sensor[{#NAME}])>{#LIMIT}", Severity: 2}}, Overrides: []config.DiscoveryOverride{
		{Name: "special", Step: "1", Stop: "YES", Filter: &config.DiscoveryFilter{Conditions: []config.FilterCondition{{Macro: "{#NAME}", Value: "^a$"}}}, Operations: []config.OverrideOperation{{Object: "ITEM_PROTOTYPE", Operator: "LIKE", Value: "sensor", Period: period("15s")}, {Object: "TRIGGER_PROTOTYPE", Operator: "LIKE", Value: "high", Severity: severity("HIGH")}}},
		{Name: "default disabled", Step: "2", Operations: []config.OverrideOperation{{Object: "ITEM_PROTOTYPE", Operator: "LIKE", Value: "sensor", Status: status("DISABLED")}, {Object: "TRIGGER_PROTOTYPE", Operator: "LIKE", Value: "high", Status: status("DISABLED")}}},
	}}}}}
	e, snap, path := semanticEngine(t, h)
	clock := time.Now().Unix()
	payload := `[{"{#NAME}":"a","{#LIMIT}":5},{"{#NAME}":"b","{#LIMIT}":10}]`
	r := feedSemantic(t, e, snap, "discover", payload, clock, 0)
	if len(eventKinds(t, r)) != 0 {
		t.Fatal(r)
	}
	snap, _ = e.Store.Snapshot(ctx, 0)
	if len(snap.Hosts[0].Triggers) != 2 {
		t.Fatal(snap.Hosts[0].Triggers)
	}
	var tr config.Trigger
	for _, v := range snap.Hosts[0].Triggers {
		if v.Name == "high a" {
			tr = v
			if v.Severity != 4 || !config.Active(v.Enabled) {
				t.Fatal(v)
			}
		} else if config.Active(v.Enabled) {
			t.Fatal("disabled trigger enabled")
		}
	}
	for _, it := range snap.Hosts[0].Items {
		if it.Key == "sensor[a]" && it.Delay != "15s" {
			t.Fatal(it)
		}
		if it.Key == "sensor[b]" && config.Active(it.Enabled) {
			t.Fatal(it)
		}
	}
	if kinds := eventKinds(t, feedSemantic(t, e, snap, "sensor[a]", "8", clock+1, 0)); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
	before, _ := e.Store.State(ctx, "trigger:h:"+tr.ID)
	// Neither collection outages nor an invalid null document start lost timers.
	feedSemantic(t, e, snap, "discover", "null", clock+2, 0, clock+86400)
	current, _ := e.Store.Snapshot(ctx, 0)
	if len(current.Hosts[0].Items) != 3 {
		t.Fatal("outage expired resources")
	}
	// A threshold/name update must retain the problem identity and fault linkage.
	feedSemantic(t, e, snap, "discover", strings.ReplaceAll(payload, `":5}`, `":6}`), clock+2, 0)
	snap, _ = e.Store.Snapshot(ctx, 0)
	found := false
	for _, v := range snap.Hosts[0].Triggers {
		if v.ID == tr.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("threshold changed trigger identity")
	}
	feedSemantic(t, e, snap, "discover", "[]", clock+3, 0)
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	// The trigger itself is protected from its own lifetime, but removal of
	// its referenced item must retire it with the open problem.
	if err := s.SetDiscoveredState(ctx, store.DiscoveredStateRequest{Host: "h", Trigger: tr.ID, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	current, _ = s.Snapshot(ctx, 0)
	missing := "[]"
	if _, failed, err := s.Accept(ctx, current, "h", "", []wire.Value{{Key: "discover", Value: &missing, Clock: clock + 120}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	// Pending old-revision data must not re-open the retired trigger after expiry.
	value := "9"
	if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{Key: "sensor[a]", Value: &value, Clock: clock + 4}, {Key: "sensor[a]", Value: &value, Clock: clock + 5}}); err != nil {
		t.Fatal(err)
	}
	results := drainSemantic(t, e, clock+120)
	current, _ = s.Snapshot(ctx, 0)
	items, triggers := current.Hosts[0].Items, current.Hosts[0].Triggers
	if len(items) != 2 || items[1].Key != "sensor[b]" || config.Active(items[1].Enabled) ||
		len(triggers) != 1 || triggers[0].Name != "high b" || config.Active(triggers[0].Enabled) {
		t.Fatal("expiry should delete the auto-disabled row and retain the row created disabled")
	}
	if kinds := eventKinds(t, results); len(kinds) != 0 {
		t.Fatal("retired problem re-opened", kinds)
	}
	batch, err := s.Batch(ctx, "keyevent", 100)
	if err != nil {
		t.Fatal(err)
	}
	d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	points, err := d.Decode(batch.Payload)
	point.PutDecoder(d)
	if err != nil {
		t.Fatal(err)
	}
	var prev triggerState
	json.Unmarshal([]byte(before), &prev)
	recoveries := 0
	for _, p := range points {
		if p.GetTag("event_kind") == "trigger_recovery" {
			recoveries++
			if p.GetTag("df_fault_id") != prev.Fault || p.GetTag("df_status") != "ok" {
				t.Fatal(p)
			}
		}
	}
	if recoveries != 1 {
		t.Fatal("expiry recovery count", recoveries)
	}
}

func TestCalculatedCalendarSchedulePersistsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "scheduled", ValueType: "uint", Mode: "calculated", Delay: "0;s/10", Formula: "7"}}})
	if err := e.Schedule(ctx, snap, 1700000001); err != nil {
		t.Fatal(err)
	}
	if got := drainSemantic(t, e); len(got) != 0 {
		t.Fatal("custom calendar ran immediately")
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	for _, clock := range []int64{1700000009, 1700000010, 1700000010} {
		if err = e.Schedule(ctx, snap, clock); err != nil {
			t.Fatal(err)
		}
	}
	if got := drainSemantic(t, e); len(got) != 1 || len(got[0].History) != 1 || got[0].History[0].Value != "7" {
		t.Fatal(got)
	}
	if err = e.Schedule(ctx, snap, 1700000019); err != nil {
		t.Fatal(err)
	}
	if got := drainSemantic(t, e); len(got) != 0 {
		t.Fatal("scheduled too early")
	}
	if err = e.Schedule(ctx, snap, 1700000020); err != nil {
		t.Fatal(err)
	}
	if got := drainSemantic(t, e); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestJSONPathBooleanNameSuffixAndDuplicateSelectors(t *testing.T) {
	input := `{"rows":[{"v":true,"name":"alpha"},{"v":false,"name":"beta"},{"v":1,"name":"gamma"},{"v":"true","name":"delta"}],"services":{"api":{"active":true},"db":{"active":false}}}`
	for _, tc := range []struct{ path, want string }{
		{`$.rows[?(@.v == 'true')].name`, `["alpha","delta"]`},
		{`$.rows[?(@.v == 1)].name`, `["gamma"]`},
		{`$.rows[?(@.v)].name`, `["alpha","beta","gamma","delta"]`},
		{`$.services[?(@.active == 'true')]~.first()`, `api`},
		{`$.rows[*]~.length()`, `4`},
		{`$.rows[0,0].name`, `alpha`},
	} {
		got, err := jsonPath(input, tc.path)
		if err != nil || got != tc.want {
			t.Fatal(tc.path, got, err)
		}
	}
	for _, path := range []string{`$.absent~.length()`, `$.rows[*]~[0]`, `$.rows[*]~.name`} {
		if _, err := jsonPath(input, path); err == nil {
			t.Fatal("invalid extraction returned a value", path)
		}
	}
}

func TestLLDPrototypeEditsKeepHistoryAndProblemsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Unix()
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "lld", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1h", Prototypes: []config.Item{
		{SourceID: "main", Key: "value[{#N}]", Mode: "active", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"2"}}}},
		{SourceID: "extra", Key: "extra[{#N}]", Mode: "active", ValueType: "uint"},
	}, Triggers: []config.Trigger{{ID: "problem", Name: "Problem {#N}", Expression: "last(/h/value[{#N}])>3"}}}}}}}}
	path := t.TempDir() + "/state"
	state, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: state}
	defer func() { e.Close(); state.Close() }()
	var snap *config.Snapshot
	publish := func() {
		t.Helper()
		next, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = Validate(next); err != nil {
			t.Fatal(err)
		}
		if err = state.Apply(ctx, next); err != nil {
			t.Fatal(err)
		}
		snap, err = state.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	send := func(key, value string) {
		t.Helper()
		now++
		if _, bad, err := state.Accept(ctx, snap, "h", "", []wire.Value{{Key: key, Value: &value, Clock: now}}); err != nil || bad != 0 {
			t.Fatal(key, bad, err)
		}
		drainSemantic(t, e)
		snap, err = state.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	item := func(key string) config.Item {
		t.Helper()
		for _, it := range snap.Hosts[0].Items {
			if it.Key == key {
				return it
			}
		}
		t.Fatal("missing item", key)
		return config.Item{}
	}
	publish()
	send("lld", `[{"{#N}":"a"}]`)
	send("value[a]", "2")
	send("extra[a]", "9")
	mainID, extraID := item("value[a]").ID, item("extra[a]").ID
	ps, err := state.Problems(ctx)
	if err != nil || len(ps) != 1 {
		t.Fatal(ps, err)
	}
	fault := ps[0].Fault
	rule := c.Hosts[0].Items[0].Discovery
	rule.Prototypes[0].Key = "renamed[{#N}]"
	rule.Prototypes[0].Preprocessing[0].Params = []string{"3"}
	rule.Triggers[0].Expression = "last(/h/renamed[{#N}])>5"
	publish()
	if item("value[a]").ID != mainID {
		t.Fatal("publication recreated existing instance")
	}
	e.Close()
	state.Close()
	state, err = store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: state}
	send("lld", `[{"{#N}":"a"}]`)
	if item("renamed[a]").ID != mainID {
		t.Fatal("key edit lost instance identity")
	}
	send("renamed[a]", "2")
	history, err := state.History(ctx, mainID, 0, 10)
	if err != nil || len(history) != 2 || history[0].Value != "6" || history[1].Value != "4" {
		t.Fatal(history, err)
	}
	ps, err = state.Problems(ctx)
	if err != nil || len(ps) != 1 || ps[0].Fault != fault {
		t.Fatal("problem reopened", ps, err)
	}
	rule.Prototypes = rule.Prototypes[:1]
	publish()
	if item("renamed[a]").ID != mainID {
		t.Fatal("sibling removal reset retained item")
	}
	rule.Prototypes = append(rule.Prototypes, config.Item{SourceID: "new-extra", Key: "extra[{#N}]", Mode: "active", ValueType: "uint"})
	publish()
	send("lld", `[{"{#N}":"a"}]`)
	newExtra := item("extra[a]").ID
	if newExtra == extraID {
		t.Fatal("recreated prototype revived removed history")
	}
	history, err = state.History(ctx, newExtra, 0, 10)
	if err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
	oldSnapshot := snap
	definition := rule.Triggers[0]
	rule.Triggers = nil
	publish()
	// Even a passive result accepted later still executes the old immutable
	// definition, but cannot reopen a trigger retired at publication.
	value := "2"
	if _, bad, err := state.Accept(ctx, oldSnapshot, "h", "", []wire.Value{{Key: "renamed[a]", Value: &value, Clock: now + 1}}); err != nil || bad != 0 {
		t.Fatal(bad, err)
	}
	if kinds := eventKinds(t, drainSemantic(t, e)); len(kinds) != 0 {
		t.Fatal("retired trigger reopened", kinds)
	}
	rule.Triggers = []config.Trigger{definition}
	publish()
	send("lld", `[{"{#N}":"a"}]`)
	send("renamed[a]", "2")
	ps, err = state.Problems(ctx)
	if err != nil || len(ps) != 1 || ps[0].Fault == fault {
		t.Fatal("recreated trigger retained deleted problem", ps, err)
	}
}

func TestSiblingDependentDiscovery(t *testing.T) {
	h := config.Host{Items: []config.Item{{Key: "master", ValueType: "text"}}}
	for _, key := range []string{"a", "b"} {
		h.Items = append(h.Items, config.Item{Key: key, Mode: "dependent", Master: "master", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1d", Prototypes: []config.Item{{Key: key + "[{#ID}]", ValueType: "uint", Mode: "active", Delay: "10s"}}}})
	}
	e, s, _ := semanticEngine(t, h)
	feedSemantic(t, e, s, "master", `[{"{#ID}":"x"}]`, 1700000000, 0)
	current, err := e.Store.Snapshot(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != s.Revision+1 {
		t.Fatalf("sibling discoveries published %d revisions", current.Revision-s.Revision)
	}
	var keys []string
	for _, item := range current.Hosts[0].Items {
		keys = append(keys, item.Key)
	}
	if !slices.Contains(keys, "a[x]") || !slices.Contains(keys, "b[x]") {
		t.Fatalf("missing sibling discovery from keys %v", keys)
	}
}

func TestFractionalTimezoneTimerRecovery(t *testing.T) {
	e, s, path := semanticEngine(t, config.Host{Timezone: "Asia/Kolkata", Items: []config.Item{{Key: "k", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "t", Name: "daily", Expression: "trendcount(//k,1d:now/d)>0"}}})
	if err := e.Store.QueueTimer(t.Context(), s); err != nil {
		t.Fatal(err)
	}

	e.Store.Close()
	reopened, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	recovered := Engine{Store: reopened}
	if err = recovered.processBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Next(t.Context()); err != store.ErrEmpty {
		t.Fatal("timer still pending", err)
	}
	start, end, err := trendWindow("1d:now/d", 1700000000, "Asia/Kolkata")
	if err != nil || start%3600 != 0 || end-start != 23*3600 {
		t.Fatal(start, end, err)
	}
}

func TestCalculatedCapacityMakesProgress(t *testing.T) {
	h := config.Host{Items: []config.Item{{Key: "k", ValueType: "uint"}}}
	for _, key := range []string{"a", "b", "c"} {
		h.Items = append(h.Items, config.Item{Key: key, Mode: "calculated", Formula: "1", Delay: "10s"})
	}
	e, s, _ := semanticEngine(t, h)
	e.Store.MaxPending = 2

	seen := map[int64]bool{}
	for i := range 3 {
		if err := e.Schedule(t.Context(), s, 1700000000+int64(i)); err != nil {
			t.Fatal(err)
		}
		for {
			in, err := e.Store.Next(t.Context())
			if err == store.ErrEmpty {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			seen[in.ItemID] = true
			if err = e.processOne(t.Context(), in); err != nil {
				t.Fatal(err)
			}
		}
		// Consume the generated metrics to free the same bounded queue for the next tick.
		b, err := e.Store.Batch(t.Context(), "metric", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(b.IDs) > 0 {
			if err = e.Store.Delivered(t.Context(), b.IDs); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(seen) != 3 {
		t.Fatalf("scheduled %d of 3 items", len(seen))
	}
}

func TestChangeWithInsufficientHistory(t *testing.T) {
	for _, fn := range []string{"change", "diff"} {
		e, s, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "t", Name: "delta", Expression: fn + "(//k,30s)>0"}}})
		results := feedSemantic(t, e, s, "k", "5", 1700000000, 0)
		if slices.Contains(eventKinds(t, results), "trigger_problem") {
			t.Fatal("one sample supplied a delta")
		}
		second := feedSemantic(t, e, s, "k", "7", 1700000001, 0)
		if !slices.Contains(eventKinds(t, second), "trigger_problem") {
			t.Fatalf("%s missed the delta after the second sample", fn)
		}
	}
}

func TestHeaderlessCSVWithCustomQuotes(t *testing.T) {
	e, s, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "inventory", ValueType: "text", Preprocessing: []config.Step{{Type: "CSV_TO_JSON", Params: []string{",", "'", "0"}}}}}})
	r := feedSemantic(t, e, s, "inventory", "'a,b',1\n'b''c',2\n", 1700000000, 0)
	v := r[0].History[0].Value
	if v != `[{"1":"a,b","2":"1"},{"1":"b'c","2":"2"}]` {
		t.Fatalf("unexpected CSV rows: %s", v)
	}
}
