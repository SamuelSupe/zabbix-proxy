package config

import "testing"

func TestGlobalRegularExpressionANDAndCaseContract(t *testing.T) {
	insensitive := false
	groups := map[string][]RegularExpression{"Mixed": {
		{Expression: "hello", Type: 0, CaseSensitive: &insensitive},
		{Expression: "world,linux", Type: 1, Delimiter: ","},
		{Expression: "skip", Type: 2},
		{Expression: "[a-z]+$", Type: 3},
		{Expression: "FORBIDDEN", Type: 4, CaseSensitive: &insensitive},
	}}
	if err := ValidateRegularExpressions(groups); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		want bool
	}{{"Hello world", true}, {"hello linux", true}, {"hello other", false}, {"hello skip world", false}, {"hello forbidden world", false}} {
		got, err := MatchRegularExpression(groups, "@Mixed", tc.text, false)
		if err != nil || got != tc.want {
			t.Fatal(tc.text, got, err)
		}
	}
	if _, err := MatchRegularExpression(groups, "@Missing", "anything", false); err == nil {
		t.Fatal("missing group accepted")
	}
}
