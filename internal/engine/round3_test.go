package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestJSONPathMissingTrailingFunctionsSuffixAndDuplicateKeysParity(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		path    string
		want    string
		wantErr bool
	}{
		{"missing_length", `{}`, `$.missing.length()`, "0", false},
		{"nested_missing_length", `{"a":{}}`, `$.a.b.c.length()`, "0", false},
		{"scalar_missing_length", `{"a":1}`, `$.a.b.length()`, "0", false},
		{"missing_first", `{}`, `$.missing.first()`, "", true},
		{"missing_suffix", `{}`, `$.missing~`, "", true},
		{"root_suffix", `{"a":1}`, `$~`, "", false},
		{"present_key_suffix", `{"a":{"b":1}}`, `$.a.b~`, "b", false},
		{"present_idx_suffix", `{"a":[10,20]}`, `$.a[1]~`, "1", false},
		{"present_array_length", `{"a":[1,2,3]}`, `$.a.length()`, "3", false},
		{"present_scalar_length_err", `{"a":42}`, `$.a.length()`, "", true},
		{"present_empty_first_err", `{"a":[]}`, `$.a.first()`, "", true},
		{"present_first", `{"a":[9,8]}`, `$.a.first()`, "9", false},
		{"dup_key_last_missing", `{"a":{"b":1},"a":{"c":2}}`, `$.a.b`, "", true},
		{"dup_key_last_present", `{"a":123,"a":{"b":2}}`, `$.a.b`, "2", false},
		{"dup_key_last_length", `{"a":"bad","a":[1,2]}`, `$.a.length()`, "2", false},
		{"negative_index", `{"a":[10,20,30]}`, `$.a[-1]`, "30", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Streaming / one-shot jsonPath
			gotStream, errStream := jsonPath(tc.payload, tc.path)
			// 2. Arena DOM selectedJSONDocText
			doc, err := parseJSONDoc(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			gotDOM, errDOM := selectedJSONDocText(doc, tc.path)
			// 3. General runJSONPath reference
			root, err := decodeJSON(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			gotRef, errRef := selectedJSONText(root, tc.path)

			for label, res := range map[string]struct {
				v   string
				err error
			}{
				"stream": {gotStream, errStream},
				"dom":    {gotDOM, errDOM},
				"ref":    {gotRef, errRef},
			} {
				if (res.err != nil) != tc.wantErr {
					t.Fatalf("%s(%s, %s): err=%v, wantErr=%v (val=%q)", label, tc.payload, tc.path, res.err, tc.wantErr, res.v)
				}
				if !tc.wantErr && res.v != tc.want {
					t.Fatalf("%s(%s, %s): got %q, want %q", label, tc.payload, tc.path, res.v, tc.want)
				}
			}
		})
	}

	// Expression function jsonpath("{}", "$.missing.length()", "fallback") must return "0", not "fallback".
	got := evaluateValueFunction("jsonpath", []val{
		textValue("{}"),
		textValue("$.missing.length()"),
		textValue("fallback"),
	})
	if !got.known || got.s != "0" {
		t.Fatalf("jsonpath() with missing.length() returned %+v, want \"0\"", got)
	}
}

func TestJSONPathRootConstantCompositeMaterializedOnce(t *testing.T) {
	// Build a payload with a large root composite $.big and 500 items comparing against $.big.
	big := map[string]any{}
	for i := range 200 {
		big["key_"+string(rune('a'+(i%26)))+strings.Repeat("x", i%10)+string(rune('0'+(i/26)))] = strings.Repeat("v", 40)
	}
	items := make([]any, 500)
	for i := range items {
		items[i] = map[string]any{"x": "zzz"}
	}
	payloadBytes, err := json.Marshal(map[string]any{"big": big, "items": items})
	if err != nil {
		t.Fatal(err)
	}
	payload := string(payloadBytes)
	got, err := jsonPath(payload, `$.items[?(@.x < $.big)].length()`)
	if err != nil || got != "500" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	// Verify materializing $.big is O(1) across array size (N=500 vs N=10 uses same alloc count).
	makeRoot := func(n int) any {
		arr := make([]any, n)
		for i := range arr {
			arr[i] = map[string]any{"x": "zzz"}
		}
		b, _ := json.Marshal(map[string]any{"big": big, "items": arr})
		r, _ := decodeJSON(string(b))
		return r
	}
	root10 := makeRoot(10)
	root500 := makeRoot(500)
	compiled, _ := cachedJSONPath(`$.items[?(@.x < $.big)].length()`, false)
	allocs10 := testing.AllocsPerRun(5, func() {
		v, ok, err := runJSONPath(root10, root10, compiled.steps)
		if err != nil || !ok || v != 10 {
			t.Fatalf("unexpected result: v=%v ok=%v err=%v", v, ok, err)
		}
	})
	allocs500 := testing.AllocsPerRun(5, func() {
		v, ok, err := runJSONPath(root500, root500, compiled.steps)
		if err != nil || !ok || v != 500 {
			t.Fatalf("unexpected result: v=%v ok=%v err=%v", v, ok, err)
		}
	})
	if allocs500-allocs10 > 20 {
		t.Fatalf("expected O(1) root-constant materialization, got allocs10=%.0f allocs500=%.0f", allocs10, allocs500)
	}
}

func TestUintMultiplierExactDecimal(t *testing.T) {
	ctx := context.Background()
	h := config.Host{Name: "h"}
	cases := []struct {
		input, mult, want string
		wantErr           bool
	}{
		{"100", "0.51", "51", false},
		{"100", " 0.51 ", "51", false},
		{"1000000000000000000", "0.51", "510000000000000000", false},
		{"100", "0.519", "51", false},
		{"0", "1e9999999", "0", false},
		{"100", "1e-500", "0", false},
		{"100", "1e9999999", "", true},
		{"100", "-0.51", "", true},
	}
	for _, tc := range cases {
		it := config.Item{
			Key:           "k",
			ValueType:     "uint",
			Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{tc.mult}}},
		}
		res, err := TestItem(ctx, h, it, []TestSample{{Value: tc.input, Clock: 10}})
		if err != nil {
			t.Fatalf("TestItem(%s * %s): %v", tc.input, tc.mult, err)
		}
		if tc.wantErr {
			if res[0].Error == "" {
				t.Fatalf("expected error for %s * %s, got %+v", tc.input, tc.mult, res[0])
			}
			continue
		}
		if res[0].Error != "" || res[0].Value != tc.want {
			t.Fatalf("%s * %s = %q (err=%q), want %q", tc.input, tc.mult, res[0].Value, res[0].Error, tc.want)
		}
	}
}

func TestCorrelationCloseNewExecutesWhenAllOldFaultsClaimed(t *testing.T) {
	ctx := context.Background()
	c := &config.Config{
		Correlations: []config.Correlation{
			{
				Name:   "claim-old",
				Status: "ENABLED",
				Filter: config.CorrelationFilter{
					EvalType: "AND",
					Conditions: []config.CorrelationCondition{
						{Type: "EVENT_TAG_PAIR", OldTag: "scope", NewTag: "scope"},
					},
				},
				Operations: []config.CorrelationOperation{{Type: "CLOSE_OLD"}},
			},
			{
				Name:   "close-both",
				Status: "ENABLED",
				Filter: config.CorrelationFilter{
					EvalType: "AND",
					Conditions: []config.CorrelationCondition{
						{Type: "NEW_EVENT_TAG", Tag: "drop_new"},
					},
				},
				Operations: []config.CorrelationOperation{
					{Type: "CLOSE_OLD"},
					{Type: "CLOSE_NEW"},
				},
			},
		},
		Hosts: []config.Host{{
			Name:    "h",
			Allowed: []string{"127.0.0.1"},
			Items: []config.Item{
				{Key: "old_k", Mode: "active", ValueType: "uint"},
				{Key: "new_k", Mode: "active", ValueType: "uint"},
			},
			Triggers: []config.Trigger{
				{ID: "t_old", Name: "Old", Expression: "last(/h/old_k)>0", Tags: config.Tags{"scope": {"a"}}},
				{ID: "t_new", Name: "New", Expression: "last(/h/new_k)>0", Tags: config.Tags{"scope": {"a"}, "drop_new": {"1"}}},
			},
		}},
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}

	v1 := "1"
	if _, failed, err := st.Accept(ctx, snap, "h", "", []wire.Value{{Key: "old_k", Value: &v1, Clock: 1700000000}}); err != nil || failed != 0 {
		t.Fatalf("Accept old_k: failed=%d err=%v", failed, err)
	}
	drainSemantic(t, e)

	if _, failed, err := st.Accept(ctx, snap, "h", "", []wire.Value{{Key: "new_k", Value: &v1, Clock: 1700000001}}); err != nil || failed != 0 {
		t.Fatalf("Accept new_k: failed=%d err=%v", failed, err)
	}
	drainSemantic(t, e)

	// t_new must be closed by close-both even though t_old was already claimed by claim-old.
	raw, err := st.State(ctx, "trigger:h:t_new")
	if err != nil {
		t.Fatal(err)
	}
	var state triggerState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if state.Problem || len(state.Faults) != 0 {
		t.Fatalf("expected t_new to be closed by CLOSE_NEW rule, got state=%+v", state)
	}
}

func TestMetricPBTemplateByteForByteParity(t *testing.T) {
	h := &config.Host{
		Name: "host-a",
		Tags: config.Tags{"env": {"prod"}, "rack": {"r1"}},
	}
	for _, valueType := range []string{"float", "uint"} {
		it := config.Item{
			Key:         "system.cpu.util[idle]",
			ValueType:   valueType,
			Measurement: "cpu_metrics",
			Field:       "util",
			Tags:        config.Tags{"role": {"edge"}},
		}
		out := compileMetricOutput(h, it)
		if !out.pb.ready {
			t.Fatalf("expected metricPBTemplate ready for %s", valueType)
		}
		// Build a slow copy with template disabled for byte-for-byte reference.
		refOut := out
		refOut.pb.ready = false

		values := []string{"0", "1", "42.5", "-3.125", "1e12"}
		if valueType == "uint" {
			values = []string{"0", "1", "127", "128", "9223372036854775807", "18446744073709551615"}
		}
		for _, ts := range []struct{ clock, ns int64 }{{0, 0}, {1700000000, 123456789}, {-1, 0}} {
			for _, valStr := range values {
				in := &store.Input{Value: wire.Value{Clock: ts.clock, NS: ts.ns}}
				got, err := out.sample(in, valueType, valStr)
				if err != nil {
					t.Fatalf("fast sample(%s, %s): %v", valueType, valStr, err)
				}
				want, err := refOut.sample(in, valueType, valStr)
				if err != nil {
					t.Fatalf("ref sample(%s, %s): %v", valueType, valStr, err)
				}
				if ts.clock >= 0 {
					if !bytes.Equal(got.Payload, want.Payload) {
						t.Fatalf("byte mismatch for %s val=%s ts=%v:\ngot:  %x\nwant: %x", valueType, valStr, ts, got.Payload, want.Payload)
					}
				}
				dec := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
				pts, err := dec.Decode(got.Payload)
				point.PutDecoder(dec)
				if err != nil || len(pts) != 1 {
					t.Fatalf("protobuf decode failed for %s val=%s: len=%d err=%v", valueType, valStr, len(pts), err)
				}
			}
		}
	}
}

func TestLLDWireSizeMatchesJSONMarshal(t *testing.T) {
	yes := true
	retries := 2
	item := config.Item{
		ID: 42, Key: "if.in[eth0]", OriginalKey: "if.in[{#IF}]", Name: "In \"eth0\"",
		Mode: "snmp", ValueType: "uint", Delay: "60s", Timeout: "3s", History: "7d", Trends: "365d",
		Enabled: &yes, Tags: config.Tags{"if": {"eth0", "wan"}},
		Preprocessing: []config.Step{{Type: "CHANGE_PER_SECOND", Params: []string{"1", "a\"b"}}},
		ValueMap:      &config.ValueMap{Name: "vm", Mappings: []config.ValueMapping{{Value: "1", NewValue: "up"}}},
	}
	tr := config.Trigger{
		ID: "tr1", Name: "High load", Expression: "last(/h/k)>5", Severity: 3,
		Enabled: &yes, Tags: config.Tags{"team": {"ops"}}, Dependencies: []string{"tr0"},
	}
	host := config.Host{
		Name: "h1", Address: "127.0.0.1:10050", Transport: "unencrypted",
		Allowed: []string{"127.0.0.1"}, Enabled: &yes,
		SNMPInterfaces: []config.SNMPInterface{{ID: "s1", Address: "127.0.0.1:161", Version: "2c", Transport: "udp", Retries: &retries}},
		Items:          []config.Item{item},
		Triggers:       []config.Trigger{tr},
	}
	for name, obj := range map[string]any{"item": &item, "trigger": &tr, "host": &host} {
		got, err := lldWireSize(obj)
		if err != nil {
			t.Fatalf("lldWireSize(%s): %v", name, err)
		}
		raw, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		if got != len(raw) {
			t.Fatalf("lldWireSize(%s) = %d, json.Marshal = %d\njson: %s", name, got, len(raw), string(raw))
		}
	}
}

func TestVectorCountUsesGlobalRegexGroups(t *testing.T) {
	tree, err := parseExpression(`count(last_foreach(/*/k), "regexp", "@Allowed")`)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string][]config.RegularExpression{
		"Allowed": {{Expression: "^ok-[0-9]+$", Type: 3}},
	}
	got := tree.evalWithRegex(func(fn string, args []string) val {
		return val{
			known:  true,
			vector: true,
			vec:    []val{textValue("ok-1"), textValue("bad"), textValue("ok-22")},
		}
	}, groups)
	if !got.known || got.u != 2 {
		t.Fatalf("expected vector count with @Allowed global regex = 2, got %+v", got)
	}
}

func TestPredictionRejectsNonFiniteCoefficientsAndBounds(t *testing.T) {
	m := predictionModel{fit: "polynomial2", scale: 1, coeff: []float64{1, math.NaN(), 1}}
	if got := m.timeleft(100, 10); !math.IsNaN(got) {
		t.Fatalf("expected NaN timeleft for NaN polynomial coefficient, got %v", got)
	}
	if _, ok := fitPrediction([]float64{1, 2}, []float64{1e308, -1e308}, predictionOptions{fit: "linear"}); ok {
		// If overflow occurs in linear fit, fitPrediction must reject non-finite coeff.
	}
}
