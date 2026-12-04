package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"zabbix-proxy/internal/config"
)

func TestPrometheusJSONRepeatedHelpIsBounded(t *testing.T) {
	help := strings.Repeat("&", (1<<20)-1)
	scrape := "# HELP m " + help + "\n" + strings.Repeat("m 1\n", 1000)
	out, err := prometheusPreprocess(scrape, "m", "", "", true, nil)
	if out != "" || err == nil || !strings.Contains(err.Error(), "exceeds 32 MiB") {
		t.Fatalf("output bytes=%d, error=%v", len(out), err)
	}

	row := prometheusRow{Name: "m", LineRaw: "m 1", Value: "1", Help: "<>&\n\u2028", Type: "counter", Labels: map[string]string{"a": "é", "b": "\xff"}}
	body, err := json.Marshal(row)
	if err != nil || prometheusRowSize(row, len(body)) != len(body) {
		t.Fatalf("row size differs from encoder: size=%d, body=%s, error=%v", prometheusRowSize(row, len(body)), body, err)
	}
}

func TestDiscardUnchangedLargeLegacyBaseline(t *testing.T) {
	const clock = 1700000000
	large := strings.Repeat("<&", 40<<10)
	for _, kind := range []string{"DISCARD_UNCHANGED", "DISCARD_UNCHANGED_HEARTBEAT"} {
		t.Run(kind, func(t *testing.T) {
			it := config.Item{ValueType: "text", Preprocessing: []config.Step{{Type: kind, Params: []string{"10s"}}}}
			key := preprocessingPrefix(it) + "0"
			legacy, err := json.Marshal(previous{Value: large, Time: clock})
			if err != nil {
				t.Fatal(err)
			}
			state := map[string]string{key: string(legacy)}
			check := func(value string, at int64, discard bool) previous {
				t.Helper()
				got, dropped, err := preprocessAt(t.Context(), it, value, at, 0, func(k string) (string, error) { return state[k], nil }, state)
				if err != nil || got != value || dropped != discard {
					t.Fatalf("value bytes=%d, discarded=%v, error=%v", len(got), dropped, err)
				}
				var baseline previous
				if err := json.Unmarshal([]byte(state[key]), &baseline); err != nil || len(state[key]) > 256 {
					t.Fatalf("baseline bytes=%d error=%v", len(state[key]), err)
				}
				return baseline
			}
			migrated := check(large, clock+1, true)
			if migrated.Value != "" || len(migrated.Digest) != 64 || migrated.Length != len(large) || migrated.Time != clock {
				t.Fatalf("invalid migrated baseline: %+v", migrated)
			}
			check(large, clock+9, true)
			if kind == "DISCARD_UNCHANGED_HEARTBEAT" {
				if next := check(large, clock+10, false); next.Clock != clock+10 {
					t.Fatalf("heartbeat did not advance clock: %+v", next)
				}
			}
			different := large[:len(large)-1] + ">"
			if next := check(different, clock+11, false); next.Digest == migrated.Digest || next.Length != migrated.Length {
				t.Fatalf("same-length change did not update baseline: %+v", next)
			}
			if next := check("small", clock+12, false); next.Digest != "" || next.Value != "small" {
				t.Fatalf("small value did not preserve the plain format: %+v", next)
			}
			check("small", clock+13, true)
		})
	}
}

func TestUnsupportedRegexExpandsCapturedBackslashOnce(t *testing.T) {
	for _, profile := range []string{"6.0", "7.0", "7.4"} {
		t.Run(profile, func(t *testing.T) {
			step := config.Step{Type: "CHECK_NOT_SUPPORTED", Params: []string{"0", `^prefix (.+)$`}, OnFail: "value", ErrorValue: `[\1]`}
			item := config.Item{SemanticsVersion: profile, Preprocessing: []config.Step{step}}
			value, discard, problem, err := unsupportedValue(item, `prefix literal \0`)
			want := `[literal \0]`
			if profile == "6.0" {
				want = step.ErrorValue
			}
			if err != nil || discard || problem != "" || value != want {
				t.Fatalf("value=%q want=%q discard=%v problem=%q error=%v", value, want, discard, problem, err)
			}
		})
	}
	item := config.Item{SemanticsVersion: "7.4", Preprocessing: []config.Step{{Type: "CHECK_NOT_SUPPORTED", OnFail: "value", ErrorValue: strings.Repeat(`\0`, 34)}}}
	if value, _, _, err := unsupportedValue(item, strings.Repeat("a", 1<<20)); value != "" || err == nil || !strings.Contains(err.Error(), "regex output exceeds") {
		t.Fatalf("value bytes=%d error=%v", len(value), err)
	}
}

func TestDiscoveryCollisionDiagnosticsAreBounded(t *testing.T) {
	for _, length := range []int{1, 500} {
		t.Run(fmt.Sprint(length), func(t *testing.T) {
			key := strings.Repeat("<", length)
			row := fmt.Sprintf(`{"{#ID}":%q}`, key)
			payload := "[" + strings.Repeat(row+",", 9999) + row + "]"
			rule := config.Item{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Prototypes: []config.Item{
				{Key: "item[{#ID}{#ID}{#ID}]", Name: "collision"},
			}}}
			host := config.Host{Items: []config.Item{rule, {Key: "item[" + strings.Repeat(key, 3) + "]", ValueType: "text"}}}
			e, snap, _ := semanticEngine(t, host)
			results := feedSemantic(t, e, snap, "discover", payload, 1700000000, 0)
			if len(results) != 1 || len(results[0].Discoveries) != 1 {
				t.Fatal("LLD processing did not return the discovery diagnostics")
			}
			result := results[0].Discoveries[0]
			total := 10000*len(rule.Discovery.Prototypes) - len(result.Items)
			kept := len(result.Errors) - 1
			want := fmt.Sprintf("... and %d more errors", total-kept)
			if kept < 1 || len(result.Errors) > maxDiscoveryErrors || len(strings.Join(result.Errors, "; ")) > maxProblemBytes {
				t.Fatalf("invalid bounded diagnostics: kept=%d total=%d", kept, total)
			}
			if result.Errors[kept] != want || (length == 500 && len(result.Errors) == maxDiscoveryErrors) {
				t.Fatalf("kept=%d total=%d want summary=%q, got %q", kept, total, want, result.Errors[kept])
			}
			raw, err := e.Store.State(t.Context(), fmt.Sprintf("item:%d", result.Rule.ID))
			var status itemStatus
			if err != nil || json.Unmarshal([]byte(raw), &status) != nil || status.Error != strings.Join(result.Errors, "; ") {
				t.Fatalf("LLD status did not persist the bounded error: %v", err)
			}
			if kinds := eventKinds(t, results); len(kinds) != 1 || kinds[0] != "unsupported" {
				t.Fatalf("LLD error was not emitted: %v", kinds)
			}
		})
	}

	value := boundedProblem(strings.Repeat("🙂", maxProblemBytes/4+1))
	if len(value) > maxProblemBytes || !utf8.ValidString(value) || !strings.HasSuffix(value, "...") {
		t.Fatalf("invalid truncated problem (%d bytes)", len(value))
	}
}

func TestJSONPathFilterByteWorkAndRootMemoization(t *testing.T) {
	bulk := strings.Repeat("x", 1<<20)
	object := map[string]any{"text": bulk}
	candidates := make([]any, 10000)
	root := map[string]any{"big": object, "items": candidates}
	for i := range candidates {
		candidates[i] = map[string]any{"use": i % 2, "big": object, "text": bulk}
	}
	path := `$.items[?(@.use == 1 && $.big != "x")].length()`
	got, err := selectedJSONText(root, path)
	if err != nil || got != "5000" {
		t.Fatalf("root constant was not reused: got=%q, error=%v", got, err)
	}
	root["big"] = "x"
	if got, err := selectedJSONText(root, path); err != nil || got != "0" {
		t.Fatalf("another invocation reused stale roots: %q %v", got, err)
	}
	for _, path := range []string{`$.items[?(@.big == "x")]`, `$.items[?(@.text =~ "^z")]`} {
		if _, err := selectedJSONText(root, path); !errors.Is(err, errJSONPathWork) {
			t.Fatalf("%s did not reach the byte work limit: %v", path, err)
		}
	}
	root["big"] = bulk
	if _, err := selectedJSONText(root, `$.items[?($.big =~ "^z")]`); !errors.Is(err, errJSONPathNoMatch) {
		t.Fatalf("root-only regex was not memoized: %v", err)
	}
}
