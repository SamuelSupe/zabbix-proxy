package engine

import (
	"context"
	"testing"
	"zabbix-proxy/internal/config"
)

func TestSampleTrialPreservesPrivateRateStateAndConversion(t *testing.T) {
	h := config.Host{Name: "h"}
	item := config.Item{Key: "k", ValueType: "uint", Preprocessing: []config.Step{{Type: "CHANGE_PER_SECOND"}, {Type: "MULTIPLIER", Params: []string{"2"}}}}
	results, err := TestItem(context.Background(), h, item, []TestSample{{Value: "100", Clock: 10}, {Value: "130", Clock: 20}})
	if err != nil || len(results) != 2 || !results[0].Discarded || results[1].Value != "6" {
		t.Fatal(results, err)
	}
	fresh, err := TestItem(context.Background(), h, item, []TestSample{{Value: "130", Clock: 30}})
	if err != nil || !fresh[0].Discarded {
		t.Fatal("trial leaked state between requests", fresh, err)
	}
}

func TestSampleTrialKeepsUnsignedHintsAndIntermediateStrings(t *testing.T) {
	ctx := context.Background()
	for _, profile := range []string{"6.0", "7.0", "7.4"} {
		h := config.Host{Name: "h", SemanticsVersion: profile}
		item := config.Item{Key: "k", ValueType: "uint", Preprocessing: []config.Step{{Type: "SIMPLE_CHANGE"}}}
		results, err := TestItem(ctx, h, item, []TestSample{{Value: "18446744073709551614", Clock: 10}, {Value: "18446744073709551615", Clock: 11}})
		if err != nil || len(results) != 2 || !results[0].Discarded || results[1].Error != "" || results[1].Value != "1" {
			t.Fatal(profile, results, err)
		}
		item.Preprocessing = []config.Step{{Type: "JSONPATH", Params: []string{"$.value"}}, {Type: "MULTIPLIER", Params: []string{"2"}}}
		results, err = TestItem(ctx, h, item, []TestSample{{Value: `{"value":"17.9"}`, Clock: 10}})
		if err != nil || len(results) != 1 || results[0].Error != "" || results[0].Trace[0].Value != "17.9" || results[0].Value != "34" {
			t.Fatal(profile, results, err)
		}
	}
}
