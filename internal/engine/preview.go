package engine

import (
	"context"
	"fmt"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
)

type TestSample struct {
	Value string  `json:"value"`
	Clock float64 `json:"clock"`
}
type TestStep struct {
	Type      string `json:"type"`
	Value     string `json:"value"`
	Discarded bool   `json:"discarded"`
	Error     string `json:"error,omitempty"`
}
type TestResult struct {
	Trace     []TestStep             `json:"trace"`
	Value     string                 `json:"value"`
	Discarded bool                   `json:"discarded"`
	Error     string                 `json:"error,omitempty"`
	Discovery *store.DiscoveryResult `json:"discovery,omitempty"`
}

// TestItem evaluates a bounded sample sequence with private preprocessing state.
// It never reads production history, commits WAL records, or emits output.
func TestItem(ctx context.Context, h config.Host, it config.Item, samples []TestSample) ([]TestResult, error) {
	if len(samples) == 0 || len(samples) > 32 {
		return nil, fmt.Errorf("provide 1 to 32 samples")
	}
	if it.SemanticsVersion == "" {
		it.SemanticsVersion = h.SemanticsVersion
	}
	if err := config.ExpandItem(&it, h.Macros, h.Name, h.MacroPriority); err != nil {
		return nil, err
	}
	var js native.JavaScriptRuntime
	defer js.Close()
	state := map[string]string{}
	get := func(k string) (string, error) { return state[k], nil }
	var results []TestResult
	for _, input := range samples {
		if len(input.Value) > 1<<20 {
			return nil, fmt.Errorf("sample exceeds 1 MiB")
		}
		clock := input.Clock
		if clock == 0 {
			clock = float64(time.Now().Unix())
		}
		r := TestResult{Value: input.Value, Trace: []TestStep{}}
		trace := func(kind, value string, discard bool, err error) {
			entry := TestStep{Type: kind, Value: value, Discarded: discard}
			if err != nil {
				entry.Error = err.Error()
			}
			r.Trace = append(r.Trace, entry)
		}
		value, discard, err := preprocessSample(ctx, it, r.Value, clock, get, state, true, trace, &js)
		r.Value, r.Discarded = value, discard
		if err != nil {
			r.Error = err.Error()
		}
		if it.Discovery != nil && err == nil && !discard {
			discovered, discoveryErr := discover(&h, it, value, int64(clock), nil, 0)
			err = discoveryErr
			if err == nil {
				r.Discovery = discovered.DiscoveryResult
			}
			if err != nil {
				r.Error = err.Error()
			}
		}
		results = append(results, r)
	}
	return results, nil
}
