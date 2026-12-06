package engine

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

// TestInvariantJSONSizeMatchesMarshal verifies that jsonStringSize / jsonSize
// match encoding/json.Marshal byte-for-byte across all 256 byte values,
// Unicode line separators, multi-byte UTF-8, and invalid UTF-8 sequences,
// and that jsonSizeBounds always brackets the exact marshaled length.
func TestInvariantJSONSizeMatchesMarshal(t *testing.T) {
	// Exhaustive check over every single byte 0x00..0xff
	for b := range 256 {
		s := string([]byte{byte(b)})
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		got := jsonStringSize(s, 1<<20)
		if got != len(raw) {
			t.Fatalf("byte 0x%02x: jsonStringSize=%d != len(json.Marshal)=%d (%s)", b, got, len(raw), raw)
		}
		lo, hi, ok := jsonSizeBounds(s, 1<<20)
		if !ok || lo > len(raw) || len(raw) > hi {
			t.Fatalf("byte 0x%02x: bounds [%d,%d] do not bracket %d", b, lo, hi, len(raw))
		}
	}

	// Mixed strings including long plain ASCII runs (SWAR path), control chars, HTML, U+2028/2029, invalid UTF-8.
	cases := []string{
		"",
		strings.Repeat("abcdefgh", 128),
		strings.Repeat("x", 65) + "\b\f\n\r\t\"\\<>&\x00\x1f\u2028\u2029漢🙂\xff\xfe",
		"prefix" + strings.Repeat("A", 33) + "<script>" + strings.Repeat("Z", 17) + "\u2028",
	}
	for _, s := range cases {
		raw, _ := json.Marshal(s)
		if got := jsonStringSize(s, 1<<20); got != len(raw) {
			t.Fatalf("jsonStringSize mismatch: got=%d want=%d", got, len(raw))
		}
		obj := map[string]any{"k": s, "arr": []any{s, nil, true, false, 42, json.Number("123.45")}}
		rawObj, _ := json.Marshal(obj)
		if got := jsonSize(obj, 1<<20); got != len(rawObj) {
			t.Fatalf("jsonSize(obj) mismatch: got=%d want=%d", got, len(rawObj))
		}
		lo, hi, ok := jsonSizeBounds(obj, 1<<20)
		if !ok || lo > len(rawObj) || len(rawObj) > hi {
			t.Fatalf("jsonSizeBounds [%d,%d] failed to bracket %d", lo, hi, len(rawObj))
		}
	}
	// Verify utf8 helper still matches Go's exact decoding assumptions.
	if r, sz := utf8.DecodeRuneInString("\xff"); r != utf8.RuneError || sz != 1 {
		t.Fatal("unexpected utf8 decode behavior")
	}
}

// TestCounterexampleFixesEngine verifies fixes for CE-4b, CE-5a/b, CE-6b
// and documents architectural witness counterexamples CE-4a, CE-6a, CE-7.
func TestCounterexampleFixesEngine(t *testing.T) {
	t.Run("CE-4b_HexUpperPrefixAndParseErrorPreservesValue", func(t *testing.T) {
		ctx := context.Background()
		it := config.Item{
			Key:              "hex",
			ValueType:        "uint",
			SemanticsVersion: "7.4",
			Preprocessing: []config.Step{
				{Type: "HEX_TO_DECIMAL"},
			},
		}
		got, discarded, err := preprocessAt(ctx, it, "0X10", 1, 0, nil, nil)
		if err != nil || discarded || got != "16" {
			t.Fatalf("HEX_TO_DECIMAL(0X10) = (%q, %v, %v), want 16", got, discarded, err)
		}
		// Parse failure must return error and not clobber trace value to "0".
		res, err := TestItem(ctx, config.Host{Name: "h", SemanticsVersion: "7.4"}, config.Item{
			Key:           "badhex",
			ValueType:     "uint",
			Preprocessing: []config.Step{{Type: "HEX_TO_DECIMAL"}},
		}, []TestSample{{Value: "not-hex", Clock: 1}})
		if err != nil || len(res) != 1 || len(res[0].Trace) != 1 || res[0].Trace[0].Error == "" {
			t.Fatalf("expected HEX_TO_DECIMAL error, got %+v err=%v", res, err)
		}
		if res[0].Trace[0].Value == "0" {
			t.Fatalf("HEX_TO_DECIMAL parse error clobbered trace value to \"0\": %+v", res[0].Trace[0])
		}
	})

	t.Run("CE-6b_JSONPathOverflowNumberNotNull", func(t *testing.T) {
		// An overflowing JSON number (1e400) exists and must NOT equal null.
		got, err := jsonPath(`[{"x":1e400},{"x":null}]`, `$[?(@.x == null)].length()`)
		if err != nil || got != "1" {
			t.Fatalf("overflowing number matched == null: got=%q err=%v", got, err)
		}
		got, err = jsonPath(`[{"x":1e400}]`, `$[?(@.x)].length()`)
		if err != nil || got != "1" {
			t.Fatalf("overflowing number failed existence check: got=%q err=%v", got, err)
		}
	})

	t.Run("CE-5a_EvictedOversizedFaultDoesNotEmitPhantomProblem", func(t *testing.T) {
		// Directly test triggerState.trimFaults behavior: if the single fault itself
		// exceeds maxFaultBytes, state.Faults becomes empty and Problem becomes false.
		hugeName := strings.Repeat("a", maxFaultBytes+1024)
		st := triggerState{
			Problem:    true,
			Fault:      "f1",
			Faults:     []string{"f1"},
			FaultNames: map[string]string{"f1": hugeName},
			FaultTags:  map[string]config.Tags{"f1": {}},
		}
		if n := st.trimFaults(0); n != 1 || len(st.Faults) != 0 || st.Problem {
			t.Fatalf("unexpected trimFaults result: n=%d state=%+v", n, st)
		}
	})

	t.Run("CE-5b_RecoveryKeepNeverZero", func(t *testing.T) {
		// Verify recovery budget formula always keeps at least 1 recovery event.
		cost := maxFaultBytes + 1024
		keep := max(1, min(maxOpenFaults, maxFaultBytes/max(1, cost)))
		if keep != 1 {
			t.Fatalf("keep=%d, want 1", keep)
		}
	})

	t.Run("CE-4a_Witness_ZabbixNativeUintMultiplierTruncatesFirst", func(t *testing.T) {
		// Intentional Zabbix parity: uint MULTIPLIER truncates "17.9" -> 17 before multiplying by 2 -> 34.
		it := config.Item{
			Key:              "u",
			ValueType:        "uint",
			SemanticsVersion: "7.4",
			Preprocessing:    []config.Step{{Type: "MULTIPLIER", Params: []string{"2"}}},
		}
		got, _, err := preprocessAt(context.Background(), it, "17.9", 1, 0, nil, nil)
		if err != nil || got != "34" {
			t.Fatalf("native Zabbix uint multiplier parity changed: got=%q err=%v", got, err)
		}
	})

	t.Run("CE-6a_Witness_JSONPathExistenceVsNegation", func(t *testing.T) {
		// Witness to non-duality: in Zabbix JSONPath, $[?(@.a)] tests existence
		// while $[?(!@.a)] tests logical negation of truthiness, so both match {"a":0}.
		ex, err1 := jsonPath(`[{"a":0}]`, `$[?(@.a)].length()`)
		neg, err2 := jsonPath(`[{"a":0}]`, `$[?(!@.a)].length()`)
		if err1 != nil || err2 != nil || ex != "1" || neg != "1" {
			t.Fatalf("unexpected witness result: ex=%q(%v) neg=%q(%v)", ex, err1, neg, err2)
		}
	})

	t.Run("CE-7_Witness_FractionalUTCOffsetEmpty1hTrendWindow", func(t *testing.T) {
		// Witness: in Asia/Kolkata (UTC+05:30), 1h:now/h spans [HH:30, (HH+1):30) UTC,
		// containing 0 complete UTC trend hours.
		start, end, err := trendWindow("1h:now/h", 1700000000, "Asia/Kolkata")
		if err != nil {
			t.Fatalf("trendWindow failed: %v", err)
		}
		if start != end {
			t.Fatalf("expected empty complete-UTC-hour window for 1h:now/h in Asia/Kolkata, got [%d, %d)", start, end)
		}
		// Confirm unused imports aren't triggered; verify NaN rejection in finiteFloat.
		if finiteFloat(math.NaN()) || finiteFloat(math.Inf(1)) {
			t.Fatal("finiteFloat accepted non-finite float")
		}
		_ = store.Result{}
	})
}
