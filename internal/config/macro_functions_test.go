package config

import "testing"

func TestMacroFunctionsPreserveReplacementTextAndPCRE(t *testing.T) {
	macros := map[string]string{"{$TEXT}": `cpu=42 CPU=7 中文`, "{$LITERAL}": `{$TEXT}`}
	for input, want := range map[string]string{
		`{{$TEXT}.regsub("(?<=cpu=)([0-9]+)","\\1/\\9")}`: `42/`,
		`{{$TEXT}.iregsub("cpu=([0-9]+)","\\1")}`:         `42`,
		`{{$TEXT}.regrepl("[0-9]+","X")}`:                 `cpu=X CPU=X 中文`,
		`{{$TEXT}.regrepl("(?<=cpu=)[0-9]+","X")}`:        `cpu=X CPU=7 中文`,
		`{{$TEXT}.uppercase()}`:                           `CPU=42 CPU=7 中文`,
		`{{$LITERAL}.lowercase()}`:                        `{$text}`,
		`{{$TEXT}.regsub("absent","\\1")}`:                ``,
		`{{$TEXT}.regsub("[","\\1")}`:                     `*UNKNOWN*`,
	} {
		got, err := Expand(input, macros, "h")
		if err != nil || got != want {
			t.Fatalf("%s => %q want %q: %v", input, got, want, err)
		}
	}
}
func TestLLDFunctionsAndJSONPathEscaping(t *testing.T) {
	macros := map[string]string{"{#NAME}": `C:\folder"name`, "{#LITERAL}": "{#NAME}"}
	for input, want := range map[string]string{
		`{{$THRESHOLD:"{#NAME}"}.fmtnum(2)}`: `{{$THRESHOLD:"C:\folder\"name"}.fmtnum(2)}`,
		`{{#NAME}.lowercase()}`:              `c:\folder"name`,
		`{#LITERAL}`:                         `{#NAME}`,
	} {
		got, err := ExpandLLD(input, macros, false)
		if err != nil || got != want {
			t.Fatal(input, got, want, err)
		}
	}
	got, err := ExpandLLD(`$[?(@.name=="{{#NAME}.lowercase()}")].v`, macros, true)
	if err != nil || got != `$[?(@.name=="c:\\folder\"name")].v` {
		t.Fatal(got, err)
	}
}
func TestMacroNumberTimeAndTransliteration(t *testing.T) {
	macros := map[string]string{"{$NUM}": "24.3483523", "{$TIME}": "2024-03-31T10:20:30Z", "{$TEXT}": "abc012Z"}
	for input, want := range map[string]string{
		`{{$NUM}.fmtnum(2)}`:                "24.35",
		`{{$TIME}.fmttime("%Y-%m-%d",-1M)}`: "2024-02-29",
		`{{$TEXT}.tr(a-z0-9,*)}`:            "******Z",
	} {
		got, err := Expand(input, macros, "h")
		if err != nil || got != want {
			t.Fatal(input, got, want, err)
		}
	}
}

func TestMacroInheritanceUsesNearestTemplate(t *testing.T) {
	c := &Config{Templates: []Template{{Name: "Parent", Macros: map[string]string{"{$LIMIT}": "10"}}, {Name: "Near", Macros: map[string]string{"{$LIMIT}": "20"}}, {Name: "Other", Templates: []string{"Parent"}}}}
	host := Host{Name: "h", Templates: []string{"Near", "Other"}, Allowed: []string{"127.0.0.1"}, Items: []Item{{Key: "counter[{$LIMIT}]"}}}
	c.Hosts = []Host{host}
	snap, err := c.Compile()
	if err != nil || snap.Hosts[0].Items[0].Key != "counter[20]" {
		t.Fatal(snap, err)
	}
	c.Templates[2].Macros = map[string]string{"{$LIMIT}": "30"}
	if _, err = c.Compile(); err == nil {
		t.Fatal("ambiguous sibling values silently selected")
	}
	c.Hosts[0].Macros = map[string]string{"{$LIMIT}": "40"}
	snap, err = c.Compile()
	if err != nil || snap.Hosts[0].Items[0].Key != "counter[40]" {
		t.Fatal(snap, err)
	}
}

func TestVersionSpecificMacroFunctions(t *testing.T) {
	if _, err := ExpandProfile(`{{$TEXT}.lowercase()}`, map[string]string{"{$TEXT}": "Hello"}, "h", "6.0"); err == nil {
		t.Fatal("6.0 accepted a 7.x macro function")
	}
	got, err := ExpandLLD(`{{#NAME}.regsub("(.*)","\\1")}`, map[string]string{"{#NAME}": "cpu"}, false, "6.0")
	if err != nil || got != "cpu" {
		t.Fatal(got, err)
	}
}

func TestMacroInheritanceUsesNumericSourceIDsRegardlessOfLinkOrder(t *testing.T) {
	c := &Config{Templates: []Template{{Name: "high", SourceID: "100", Macros: map[string]string{"{$X}": "high"}}, {Name: "low", SourceID: "9", Macros: map[string]string{"{$X}": "low"}}, {Name: "missing", Macros: map[string]string{"{$X}": "other"}}}}
	h := Host{Name: "h", Templates: []string{"high", "low"}}
	for _, order := range [][]string{{"high", "low"}, {"low", "high"}} {
		h.Templates = order
		m, e := c.inheritedMacros(h)
		if e != nil || m["{$X}"] != "low" {
			t.Fatal(m, e)
		}
	}
	h.Templates = []string{"missing", "high", "low"}
	if _, e := c.inheritedMacros(h); e == nil {
		t.Fatal("unknown source ID was silently overridden")
	}
	h.Macros = map[string]string{"{$X}": "host"}
	if _, e := c.inheritedMacros(h); e != nil {
		t.Fatal(e)
	}
}
