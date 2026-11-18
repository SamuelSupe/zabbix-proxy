package engine

import (
	"context"
	"encoding/json"
	"github.com/GuanceCloud/cliutils/point"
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
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestNativeSNMPComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py")
	}
	dir := filepath.Dir(path)
	body, err := os.ReadFile(filepath.Join(dir, "snmp-export.json"))
	if os.IsNotExist(err) {
		t.Skip("older oracle has no SNMP export")
	}
	if err != nil {
		t.Fatal(err)
	}
	c := &config.Config{}
	if err = c.ImportBytes(body); err != nil {
		t.Fatal(err)
	}
	compiled, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(compiled); err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	body, err = os.ReadFile(filepath.Join(dir, "snmp-values.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(body, &expected); err != nil {
		t.Fatal(err)
	}
	host := compiled.Hosts[0]
	host.Name = "h"
	e, snapshot, _ := semanticEngine(t, host)
	for _, item := range snapshot.Hosts[0].Items {
		if item.Mode != "snmp" {
			continue
		}
		got := snmp.Collect(context.Background(), snapshot.Hosts[0], []config.Item{item}, 1<<20)[0]
		if got.Err != nil {
			t.Fatal(item.Key, got.Err)
		}
		if item.Discovery == nil && got.Value != expected[item.Key] {
			t.Fatalf("%s native=%q gateway=%q", item.Key, expected[item.Key], got.Value)
		}
		feedSemantic(t, e, snapshot, item.Key, got.Value, time.Now().Unix(), 0)
	}
	snapshot, err = e.Store.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range snapshot.Hosts[0].Items {
		if item.Key == "native.snmp[0]" {
			found = true
			got := snmp.Collect(context.Background(), snapshot.Hosts[0], []config.Item{item}, 1<<20)[0]
			if got.Err != nil || got.Value != expected[item.Key] {
				t.Fatal("discovered SNMP item mismatch", got, expected[item.Key])
			}
		}
	}
	if !found {
		t.Fatal("native LLD instance missing")
	}
}

func TestNativeHistoryComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py to provide native results")
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(path), "extended-history.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Groups             []string                              `json:"groups"`
		ItemTags           map[string]config.Tags                `json:"item_tags"`
		RegularExpressions map[string][]config.RegularExpression `json:"regular_expressions"`
		Samples            []struct {
			Key, Type, Value, Source string
			Clock, Timestamp         int64
			Severity                 int
			EventID                  int64 `json:"eventid"`
		}
		Vectors []struct {
			Formula, Value string
			Clock          int64
		}
	}
	if err = json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	var items []config.Item
	seen := map[string]bool{}
	for _, sample := range fixture.Samples {
		if !seen[sample.Key] {
			seen[sample.Key] = true
			items = append(items, config.Item{Key: sample.Key, ValueType: sample.Type, Tags: fixture.ItemTags[sample.Key]})
		}
	}
	e, snap, _ := semanticEngine(t, config.Host{Groups: fixture.Groups, Items: items, RegularExpressions: fixture.RegularExpressions})
	for _, sample := range fixture.Samples {
		value := sample.Value
		if _, failed, err := e.Store.Accept(context.Background(), snap, "h", "", []wire.Value{{Key: sample.Key, Value: &value, Clock: sample.Clock, Source: sample.Source, Severity: sample.Severity, EventID: sample.EventID, Timestamp: sample.Timestamp}}); err != nil || failed != 0 {
			t.Fatal(failed, err)
		}
		drainSemantic(t, e)
	}
	for _, vector := range fixture.Vectors {
		t.Run(vector.Formula, func(t *testing.T) {
			tree, err := parseExpression(vector.Formula)
			if err != nil {
				t.Fatal(err)
			}
			in := &store.Input{Value: wire.Value{Clock: vector.Clock}}
			result := store.Result{State: map[string]string{}}
			got := tree.eval(func(fn string, args []string) val {
				return e.function(context.Background(), snap, &snap.Hosts[0], in, &result, fn, args)
			})
			want, err := strconv.ParseFloat(vector.Value, 64)
			if err != nil {
				t.Fatal(err)
			}
			if !got.known || got.str || math.Abs(got.n-want) > math.Max(1e-6, math.Abs(want)*1e-12) {
				t.Fatal("native", want, "gateway", got)
			}
		})
	}
	lifecycleData, err := os.ReadFile(filepath.Join(filepath.Dir(path), "lifecycles.json"))
	if os.IsNotExist(err) {
		return // Older oracle captures predate these lifecycle vectors.
	}
	if err != nil {
		t.Fatal(err)
	}
	var lifecycle struct {
		Multiple struct {
			Values []string
			Events []struct {
				Value    string
				Recovery string `json:"r_eventid"`
			}
		}
		Discovery *struct {
			States []struct {
				Item struct {
					ID     string `json:"itemid"`
					Status string
				}
				Trigger struct {
					ID     string `json:"triggerid"`
					Status string
				}
			}
		}
	}
	if err = json.Unmarshal(lifecycleData, &lifecycle); err != nil {
		t.Fatal(err)
	}
	t.Run("multiple_problem_associations", func(t *testing.T) {
		engine, snapshot, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "multiple.value", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "multi", EventMode: "MULTIPLE", Expression: "last(//multiple.value)>0"}}})
		var kinds []string
		for i, value := range lifecycle.Multiple.Values {
			kinds = append(kinds, eventKinds(t, feedSemantic(t, engine, snapshot, "multiple.value", value, int64(1700000000+i), 0))...)
		}
		problems, recovered := 0, 0
		for _, row := range lifecycle.Multiple.Events {
			if row.Value == "1" {
				problems++
				if row.Recovery != "" && row.Recovery != "0" {
					recovered++
				}
			}
		}
		gotProblems, gotRecovered := 0, 0
		for _, kind := range kinds {
			if kind == "trigger_problem" {
				gotProblems++
			}
			if kind == "trigger_recovery" {
				gotRecovered++
			}
		}
		if problems != 2 || recovered != 2 || gotProblems != problems || gotRecovered != recovered {
			t.Fatal("native", problems, recovered, "gateway", kinds)
		}
	})
	if lifecycle.Discovery != nil {
		t.Run("lld_disable_rediscover", func(t *testing.T) {
			engine, snapshot, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "discover.lifecycle", ValueType: "text", Discovery: &config.Discovery{LifetimeType: "NEVER", EnabledLifetimeType: "IMMEDIATELY", Prototypes: []config.Item{{Key: "life[{#N}]", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "life", Name: "life {#N}", Expression: "last(//life[{#N}])>5"}}}}}})
			var identity int64
			var triggerID string
			for i, payload := range []string{`[{"{#N}":"a"}]`, `[]`, `[{"{#N}":"a"}]`} {
				feedSemantic(t, engine, snapshot, "discover.lifecycle", payload, 1700000000+int64(i), 0)
				snapshot, err = engine.Store.Snapshot(context.Background(), 0)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range snapshot.Hosts[0].Items {
					if item.Key != "life[a]" {
						continue
					}
					if i == 0 {
						identity = item.ID
					}
					if item.ID != identity || config.Active(item.Enabled) != (lifecycle.Discovery.States[i].Item.Status == "0") {
						t.Fatal(i, item)
					}
				}
				if len(snapshot.Hosts[0].Items) != 2 || len(snapshot.Hosts[0].Triggers) != 1 {
					t.Fatal(snapshot)
				}
				tr := snapshot.Hosts[0].Triggers[0]
				if i == 0 {
					triggerID = tr.ID
				}
				if tr.ID != triggerID || config.Active(tr.Enabled) != (lifecycle.Discovery.States[i].Trigger.Status == "0") {
					t.Fatal(i, tr)
				}
			}
		})
	}
}

// The fixture is produced by the official server, never by this implementation.
func TestNativePreprocessingComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py to provide native results")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name, Value, Type string
		Unordered         bool
		JSON              bool
		State             int
		Step              *config.Step
		NativeResult      struct {
			Preprocessing struct {
				Result *string `json:"result"`
				Error  any     `json:"error"`
			} `json:"preprocessing"`
		} `json:"native_result"`
	}
	if err = json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			var steps []config.Step
			if v.Step != nil {
				steps = append(steps, *v.Step)
			}
			var nativeProfile struct{ Version string }
			profileData, err := os.ReadFile(filepath.Join(filepath.Dir(path), "native.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(profileData, &nativeProfile); err != nil {
				t.Fatal(err)
			}
			profile := strings.Join(strings.Split(nativeProfile.Version, ".")[:2], ".")
			e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: profile, Items: []config.Item{{Key: "k", ValueType: v.Type, Preprocessing: steps}}})
			r := feedSemantic(t, e, snap, "k", v.Value, 1700000000, v.State)
			expected := v.NativeResult.Preprocessing.Result
			if expected == nil {
				if v.NativeResult.Preprocessing.Error == nil {
					t.Fatalf("native fixture has no result or error: %#v", v.NativeResult)
				}
				if len(r) != 1 || len(r[0].History) != 0 {
					t.Fatalf("native rejected vector but gateway produced history: %s", v.Name)
				}
				kinds := eventKinds(t, r)
				if len(kinds) != 1 || kinds[0] != "unsupported" {
					t.Fatal(kinds)
				}
				return
			}
			matches := len(r) == 1 && len(r[0].History) == 1 && r[0].History[0].Value == *expected
			if !matches && v.JSON && len(r) == 1 && len(r[0].History) == 1 {
				var a, b any
				if json.Unmarshal([]byte(r[0].History[0].Value), &a) == nil && json.Unmarshal([]byte(*expected), &b) == nil {
					matches = reflect.DeepEqual(a, b)
				}
			}
			if !matches && v.Unordered && len(r) == 1 && len(r[0].History) == 1 {
				// Object property order is unspecified by Zabbix JSONPath. Compare only
				// this explicitly marked recursive vector as a set of scalar matches.
				var a, b []string
				if json.Unmarshal([]byte(r[0].History[0].Value), &a) == nil && json.Unmarshal([]byte(*expected), &b) == nil {
					sort.Strings(a)
					sort.Strings(b)
					matches = reflect.DeepEqual(a, b)
				}
			}
			if !matches {
				t.Fatalf("native=%s gateway=%#v", *expected, r)
			}
		})
	}
	var native struct {
		CalculatedValues map[string]string `json:"calculated_values"`
		EventSequence    [][]any           `json:"event_sequence"`
		DependencyStates [][]int           `json:"dependency_states"`
		Percent          float64           `json:"calculated_percent"`
		LLDKeys          []string          `json:"lld_keys"`
		LLDValues        map[string]string `json:"lld_values"`
	}
	data, err = os.ReadFile(filepath.Join(filepath.Dir(path), "native.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &native); err != nil {
		t.Fatal(err)
	}
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "used", ValueType: "uint"}, {Key: "total", ValueType: "uint"}, {Key: "percent", Mode: "calculated", Delay: "1s", Formula: "100*last(//used)/last(//total)"},
		{Key: "sample_count", Mode: "calculated", Delay: "1s", Formula: `count(//used,#20,"gt",50)`},
		{Key: "sample_avg", Mode: "calculated", Delay: "1s", Formula: `avg(//used,#20)`}}, Triggers: []config.Trigger{{ID: "root", Expression: "last(//used)>50"}, {ID: "child", Expression: "last(//total)>100", Dependencies: []string{"root"}}}})
	var gotEvents [][]any
	feed := func(key, value string, clock int64) {
		r := feedSemantic(t, e, snap, key, value, clock, 0)
		for _, result := range r {
			for _, o := range result.Outputs {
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
					kind := p.GetTag("event_kind")
					if kind == "trigger_problem" {
						gotEvents = append(gotEvents, []any{p.GetTag("trigger_id"), float64(1)})
					} else if kind == "trigger_recovery" {
						gotEvents = append(gotEvents, []any{p.GetTag("trigger_id"), float64(0)})
					}
				}
			}
		}
	}
	clock := int64(1700000000)
	ctx := context.Background()
	check := func(index int) {
		t.Helper()
		var got []int
		for _, id := range []string{"root", "child"} {
			raw, err := e.Store.State(ctx, "trigger:h:"+id)
			if err != nil {
				t.Fatal(err)
			}
			var state triggerState
			if raw != "" {
				json.Unmarshal([]byte(raw), &state)
			}
			n := 0
			if state.Problem {
				n = 1
			}
			got = append(got, n)
		}
		if !reflect.DeepEqual(got, native.DependencyStates[index]) {
			t.Fatal(got, native.DependencyStates[index])
		}
	}
	feed("used", "80", clock)
	feed("total", "200", clock+1)
	check(0)
	if err = e.Schedule(ctx, snap, clock+2); err != nil {
		t.Fatal(err)
	}
	calculated := drainSemantic(t, e)
	values := map[string]string{}
	for _, r := range calculated {
		for _, v := range r.History {
			for _, it := range snap.Hosts[0].Items {
				if it.ID == v.ItemID {
					values[it.Key] = v.Value
				}
			}
		}
	}
	if len(values) != len(native.CalculatedValues) {
		t.Fatal(values, native.CalculatedValues)
	}
	for key, want := range native.CalculatedValues {
		a, err := strconv.ParseFloat(values[key], 64)
		if err != nil {
			t.Fatal(err)
		}
		b, err := strconv.ParseFloat(want, 64)
		if err != nil || a != b {
			t.Fatal(key, a, want)
		}
	}
	feed("used", "20", clock+3)
	check(1)
	feed("total", "201", clock+4)
	check(2)
	feed("total", "100", clock+5)
	check(3)
	if !reflect.DeepEqual(gotEvents, native.EventSequence) {
		t.Fatal(gotEvents, native.EventSequence)
	}
	lld, snap, _ := semanticEngine(t, config.Host{Macros: map[string]string{"{$LIMIT}": "10", `{$LIMIT:"/data"}`: "20"}, Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1d", MacroPaths: map[string]string{"{#NAME}": "$.name", "{#TYPE}": "$.type"}, Filter: &config.DiscoveryFilter{Conditions: []config.FilterCondition{{Macro: "{#TYPE}", Value: "^ext4$"}, {Macro: "{#TYPE}", Value: "^xfs$"}, {Macro: "{#NAME}", Operator: "NOT_MATCHES_REGEX", Value: "^/tmp$"}}}, Prototypes: []config.Item{{Key: "size[{#NAME}]", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{`{$LIMIT:"{#NAME}"}`}}}}}}}}})
	feedSemantic(t, lld, snap, "discover", `[{"name":"/","type":"ext4"},{"name":"/data","type":"xfs"},{"name":"/tmp","type":"ext4"},{"name":"/dev","type":"tmpfs"}]`, clock, 0)
	snap, err = lld.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, it := range snap.Hosts[0].Items {
		if it.Discovery == nil {
			keys = append(keys, it.Key)
		}
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, native.LLDKeys) {
		t.Fatal(keys, native.LLDKeys)
	}
	for key, want := range native.LLDValues {
		r := feedSemantic(t, lld, snap, key, "1", clock+1, 0)
		if len(r) != 1 || len(r[0].History) != 1 || r[0].History[0].Value != want {
			t.Fatal(key, r, want)
		}
	}
	compareNativeDiscovery(t, path)
}

func compareNativeDiscovery(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	dir := filepath.Dir(path)
	data, err := os.ReadFile(filepath.Join(dir, "gateway-export.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := &config.Config{}
	if err = c.ImportBytes(data); err != nil {
		t.Fatal(err)
	}
	if len(c.Hosts) != 1 {
		t.Fatal("native export host missing")
	}
	e, snap, _ := semanticEngine(t, c.Hosts[0])
	var native struct {
		Items map[string]struct {
			Delay   string
			Enabled bool
		} `json:"advanced_items"`
		Triggers map[string]struct {
			Severity int
			Enabled  bool
		} `json:"advanced_triggers"`
		Events  [][]any `json:"advanced_events"`
		Payload string  `json:"advanced_payload"`
	}
	data, err = os.ReadFile(filepath.Join(dir, "native.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &native); err != nil {
		t.Fatal(err)
	}
	results := feedSemantic(t, e, snap, "discover.advanced", native.Payload, 1700000000, 0)
	if kinds := eventKinds(t, results); len(kinds) != 0 {
		t.Fatal("discovery failed", kinds, results)
	}
	snap, err = e.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	ids := map[string]string{}
	for _, it := range snap.Hosts[0].Items {
		if want, ok := native.Items[it.Key]; ok {
			count++
			if it.Delay != want.Delay || config.Active(it.Enabled) != want.Enabled {
				t.Fatal(it.Key, it.Delay, config.Active(it.Enabled), want)
			}
		}
	}
	if count != len(native.Items) {
		t.Fatal("item instance count", count, native.Items)
	}
	for _, tr := range snap.Hosts[0].Triggers {
		if want, ok := native.Triggers[tr.Name]; ok {
			ids[tr.ID] = tr.Name
			if tr.Severity != want.Severity || config.Active(tr.Enabled) != want.Enabled {
				t.Fatal(tr, want)
			}
		}
	}
	if len(ids) != len(native.Triggers) {
		t.Fatal("trigger instance count", ids, native.Triggers)
	}
	var events [][]any
	for i, input := range []struct{ key, value string }{{"sensor[/]", "30"}, {"sensor[/data]", "50"}, {"sensor[/]", "0"}, {"sensor[/data]", "0"}} {
		results = feedSemantic(t, e, snap, input.key, input.value, 1700000001+int64(i), 0)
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
					v := float64(0)
					if p.GetTag("event_kind") == "trigger_problem" {
						v = 1
					}
					events = append(events, []any{ids[p.GetTag("trigger_id")], v})
				}
			}
		}
	}
	if !reflect.DeepEqual(events, native.Events) {
		t.Fatal(events, native.Events)
	}
}

func TestNativeHostPrototypeComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py")
	}
	dir := filepath.Dir(path)
	data, err := os.ReadFile(filepath.Join(dir, "host-prototype-export.json"))
	if os.IsNotExist(err) {
		t.Skip("older capture without host prototypes")
	}
	if err != nil {
		t.Fatal(err)
	}
	c := &config.Config{}
	if err = c.ImportBytes(data); err != nil {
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
	data, err = os.ReadFile(filepath.Join(dir, "host-prototype.json"))
	if err != nil {
		t.Fatal(err)
	}
	var expected struct {
		Host struct {
			Name      string `json:"host"`
			Status    string
			Inventory string `json:"inventory_mode"`
			Tags      []config.Tag
			Groups    []struct{ Name string }
		}
		Items []struct {
			Key       string `json:"key_"`
			Type      string
			ValueType string `json:"value_type"`
		}
		Payload string
	}
	if err = json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"), 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	if _, failed, err := s.Accept(ctx, snap, c.Hosts[0].Name, "", []wire.Value{{Key: "discover.hosts", Value: &expected.Payload, Clock: time.Now().Unix()}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	drainSemantic(t, e)
	current, err := s.Snapshot(ctx, 0)
	if err != nil || len(current.Hosts) != 2 {
		t.Fatal(current, err)
	}
	var child config.Host
	for _, h := range current.Hosts {
		if h.DiscoveryParent != 0 {
			child = h
		}
	}
	if child.Name != expected.Host.Name || config.Active(child.Enabled) != (expected.Host.Status == "0") || len(child.Items) != len(expected.Items) {
		t.Fatal("native", expected, "gateway", child)
	}
	for _, native := range expected.Items {
		found := false
		for _, it := range child.Items {
			found = found || it.Key == native.Key && it.Mode == "active" && it.ValueType == "uint"
		}
		if !found {
			t.Fatal("missing native item", native, child)
		}
	}
	for _, tag := range expected.Host.Tags {
		if !child.Tags.Has(tag.Tag, tag.Value) {
			t.Fatal("missing native tag", tag, child.Tags)
		}
	}
	if expected.Host.Inventory != "" {
		want, err := inventoryMode(expected.Host.Inventory)
		if err != nil || child.InventoryMode != want {
			t.Fatal(child.InventoryMode, want, err)
		}
	}
	groups := map[string]bool{}
	for _, name := range child.Groups {
		groups[name] = true
	}
	for _, group := range expected.Host.Groups {
		if !groups[group.Name] {
			t.Fatal("missing generated group", group.Name, child.Groups)
		}
	}
}

func TestNativeTriggerLifecycleComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "trigger-lifecycles.json"))
	if os.IsNotExist(err) {
		t.Skip("older capture without trigger lifecycle vectors")
	}
	if err != nil {
		t.Fatal(err)
	}
	var native struct {
		Version     string
		Correlation struct {
			Messages []string
			Counts   []int
			Tag      string
		}
		Manual struct {
			AfterClose string `json:"after_close"`
		}
	}
	if err = json.Unmarshal(body, &native); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: native.Version, Items: []config.Item{{Key: "correlation.log", ValueType: "text"}}, Triggers: []config.Trigger{{ID: "service", Name: "service correlation", Expression: `find(//correlation.log,,"like","Stopping")=1`, Recovery: `find(//correlation.log,,"like","Starting")=1`, RecoveryMode: "RECOVERY_EXPRESSION", EventMode: "MULTIPLE", CorrelationMode: "TAG_VALUE", CorrelationTag: "service", Tags: config.Tags{"service": {native.Correlation.Tag}}}}})
	for i, message := range native.Correlation.Messages {
		feedSemantic(t, e, snap, "correlation.log", message, 1700000000+int64(i), 0)
		problems, err := e.Store.Problems(ctx)
		if err != nil || len(problems) != native.Correlation.Counts[i] {
			t.Fatal(message, len(problems), native.Correlation.Counts[i], err)
		}
	}
	e, snap, _ = semanticEngine(t, config.Host{SemanticsVersion: native.Version, Items: []config.Item{{Key: "manual.value", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "manual", Name: "manual closure", Expression: `last(//manual.value)>0`, ManualClose: true}}})
	feedSemantic(t, e, snap, "manual.value", "1", 1700000000, 0)
	problems, err := e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	if _, err = e.Store.QueueProblemClose(ctx, "h", store.ProblemClose{TriggerID: "manual", Fault: problems[0].Fault}); err != nil {
		t.Fatal(err)
	}
	drainSemantic(t, e)
	raw, err := e.Store.State(ctx, "trigger:h:manual")
	if err != nil {
		t.Fatal(err)
	}
	var state triggerState
	if err = json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if state.Problem != (native.Manual.AfterClose == "1") {
		t.Fatal("native manual-close trigger value", native.Manual.AfterClose, "gateway", state.Problem)
	}
	feedSemantic(t, e, snap, "manual.value", "1", 1700000001, 0)
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
	feedSemantic(t, e, snap, "manual.value", "0", 1700000002, 0)
	problems, err = e.Store.Problems(ctx)
	if err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
}

func TestNativeEventConfigurationComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py")
	}
	dir := filepath.Dir(path)
	body, err := os.ReadFile(filepath.Join(dir, "event-configuration.json"))
	if os.IsNotExist(err) {
		t.Skip("capture predates event configuration")
	}
	if err != nil {
		t.Fatal(err)
	}
	var expected struct {
		Values []string
		Events []struct {
			Value, Name string
			Tags        []config.Tag
		}
	}
	if err = json.Unmarshal(body, &expected); err != nil {
		t.Fatal(err)
	}
	body, err = os.ReadFile(filepath.Join(dir, "event-configuration-export.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := &config.Config{}
	if err = c.ImportBytes(body); err != nil {
		t.Fatal(err)
	}
	c.Hosts[0].Allowed = []string{"127.0.0.1"}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir()+"/state", 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	var points []*point.Point
	for i, value := range expected.Values {
		if _, failed, err := s.Accept(context.Background(), snap, c.Hosts[0].Name, "", []wire.Value{{Key: "x", Value: &value, Clock: 1700000000 + int64(i)}}); err != nil || failed != 0 {
			t.Fatal(failed, err)
		}
		points = append(points, eventPoints(t, drainSemantic(t, e))...)
	}
	if len(points) != len(expected.Events) {
		t.Fatal(len(points), expected.Events)
	}
	for i, event := range expected.Events {
		if points[i].Get("df_title") != event.Name {
			t.Errorf("event %d title %v native %s", i, points[i].Get("df_title"), event.Name)
		}
		tags := config.Tags{}
		for _, tag := range event.Tags {
			tags.Add(tag.Tag, tag.Value)
		}
		for name, value := range tags.PointTags() {
			if got := points[i].GetTag(name); got != value {
				t.Errorf("event %d tag %s=%s native %s", i, name, got, value)
			}
		}
		if event.Value == "1" && points[i].GetTag("event_kind") != "trigger_problem" || event.Value == "0" && points[i].GetTag("event_kind") != "trigger_recovery" {
			t.Fatal(points[i])
		}
	}
}

func TestNativeEventMacrosComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "event-macros.json"))
	if os.IsNotExist(err) {
		t.Skip("older capture")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version string
		Cases   []struct {
			Key, Type, Title, Name, Expression string
			Steps                              []wire.Value
			Events                             []struct{ Value, Name, Clock string }
		}
	}
	if err = json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Key, func(t *testing.T) {
			host := config.Host{Name: "macro.events", SemanticsVersion: fixture.Version, Allowed: []string{"127.0.0.1"}, Macros: map[string]string{"{$LIMIT}": "17"}, Items: []config.Item{{Key: tc.Key, ValueType: tc.Type}}, Triggers: []config.Trigger{{ID: "macro", Name: tc.Name, EventName: tc.Title, Expression: tc.Expression}}}
			c := &config.Config{Hosts: []config.Host{host}}
			snap, err := c.Compile()
			if err != nil {
				t.Fatal(err)
			}
			s, err := store.Open(t.TempDir()+"/state", 10000)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err = s.Apply(context.Background(), snap); err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: s}
			for i, sample := range tc.Steps {
				expected := tc.Events[i]
				generated, _ := strconv.ParseInt(expected.Clock, 10, 64)
				hasWallTimestamp := false
				if marker := strings.Index(expected.Name, ";ts="); marker >= 0 {
					raw := strings.SplitN(expected.Name[marker+4:], ";", 2)[0]
					if stamp, err := strconv.ParseInt(raw, 10, 64); err == nil {
						generated = stamp
						hasWallTimestamp = true
					}
				}
				// TIME is wall-clock generation time, not the event's sample clock.
				// Some native titles expose TIME alone, including older 7.4
				// captures. Recover the wall clock from that observation.
				if !hasWallTimestamp && tc.Type != "log" {
					wall := ""
					if _, rest, ok := strings.Cut(expected.Name, ";time="); ok {
						wall = strings.SplitN(rest, ";", 2)[0]
					} else if fields := strings.Fields(expected.Name); len(fields) == 5 && fields[0] == "Fallback" {
						wall = fields[3]
					}
					if parsed, err := time.Parse("15:04:05", wall); err == nil {
						base := time.Unix(generated, 0).UTC()
						stamp := time.Date(base.Year(), base.Month(), base.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), 0, time.UTC).Unix()
						if stamp-generated > 43200 {
							stamp -= 86400
						}
						if generated-stamp > 43200 {
							stamp += 86400
						}
						generated = stamp
					}
				}
				e.eventClock = func() time.Time { return time.Unix(generated, 0) }
				sample.Key = tc.Key
				if _, failed, err := s.Accept(context.Background(), snap, host.Name, "", []wire.Value{sample}); err != nil || failed != 0 {
					t.Fatal(failed, err)
				}
				points := eventPoints(t, drainSemantic(t, e))
				if len(points) != 1 || points[0].Get("df_title") != expected.Name {
					actual := []any{}
					for _, point := range points {
						actual = append(actual, point.Get("df_title"))
					}
					t.Fatalf("event %d native %q gateway %q", i, expected.Name, actual)
				}
			}
		})
	}
}
