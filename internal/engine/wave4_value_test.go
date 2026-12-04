package engine

import (
	"strings"
	"testing"
)

func TestRuneWindowsPreserveUTF8AndBoundOutputs(t *testing.T) {
	input := val{s: "a世🌍\xff\xffz", str: true, known: true}
	const max = maxStringFunctionBytes
	large := val{s: strings.Repeat("界", max/3+2), str: true, known: true}
	for _, test := range []struct {
		name  string
		args  []val
		want  string
		known bool
	}{
		{"left", []val{input, num(3)}, "a世🌍", true},
		{"right", []val{input, num(3)}, "��z", true},
		{"mid", []val{input, num(3), num(100)}, "🌍��z", true},
		{"mid", []val{input, num(6), num(0)}, "", true},
		{"mid", []val{input, num(7), num(0)}, "", false},
		{"insert", []val{input, num(2), num(4), textValue("✦")}, "a✦z", true},
		{"insert", []val{input, num(2), num(6), textValue("✦")}, "", false},
		{"left", []val{large, num(max)}, "", false},
		{"right", []val{large, num(max)}, "", false},
		{"mid", []val{large, num(1), num(max)}, "", false},
		{"insert", []val{large, num(1), num(0), textValue("a")}, "", false},
		{"insert", []val{large, num(1), num(max/3 + 2), textValue("a")}, "a", true},
	} {
		got := evaluateValueFunction(test.name, test.args)
		if got.known != test.known || got.known && got.s != test.want {
			t.Errorf("%s returned known=%v bytes=%d, want known=%v value=%q", test.name, got.known, len(got.s), test.known, test.want)
		}
	}
}

func BenchmarkWave4RuneWindows(b *testing.B) {
	value := val{s: strings.Repeat("界", (32<<20)/3), str: true, known: true}
	for _, test := range []struct {
		name string
		args []val
	}{
		{"left", []val{value, num(12)}},
		{"right", []val{value, num(12)}},
		{"mid", []val{value, num(12), num(12)}},
		{"insert", []val{value, num(12), num(12), textValue("a")}},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				evaluateValueFunction(test.name, test.args)
			}
		})
	}
}

func BenchmarkWave4JSONPathRootFilter(b *testing.B) {
	candidates := make([]any, 10000)
	root := map[string]any{
		"big":   map[string]any{"text": strings.Repeat("x", 1<<20)},
		"items": candidates,
	}
	for i := range candidates {
		candidates[i] = i % 2
	}
	b.ReportAllocs()
	for b.Loop() {
		value, err := selectedJSONText(root, `$.items[?(@ == 1 && $.big != "x")].length()`)
		if err != nil || value != "5000" {
			b.Fatal(value, err)
		}
	}
}
