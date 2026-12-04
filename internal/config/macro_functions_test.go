package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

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
		m, e := newConfigPass(context.Background(), c).inheritedMacros(h)
		if e != nil || m["{$X}"] != "low" {
			t.Fatal(m, e)
		}
	}
	h.Templates = []string{"missing", "high", "low"}
	if _, e := newConfigPass(context.Background(), c).inheritedMacros(h); e == nil {
		t.Fatal("unknown source ID was silently overridden")
	}
	h.Macros = map[string]string{"{$X}": "host"}
	if _, e := newConfigPass(context.Background(), c).inheritedMacros(h); e != nil {
		t.Fatal(e)
	}
}

func TestQuotedFormulaReferenceBoundaries(t *testing.T) {
	for _, formula := range []string{`last(/host/key["\`, `last(/host/key["unfinished`, `sum(//key["x\"`} {
		it := Item{Formula: formula}
		if err := ExpandItem(&it, nil, "host"); err == nil || !strings.Contains(err.Error(), "unclosed quoted") {
			t.Fatalf("formula %q: %v", formula, err)
		}
	}
	formula := `last(/host/key["a\\","b\"c",{$X}])+{$X}`
	it := Item{Formula: formula}
	if err := ExpandItem(&it, map[string]string{"{$X}": "2"}, "host"); err != nil || it.Formula != `last(/host/key["a\\","b\"c",{$X}])+2` {
		t.Fatal(it.Formula, err)
	}
}

func TestRegexAndTransliterationLimits(t *testing.T) {
	chunk := strings.Repeat("v", 1<<20)
	if got, err := RegexOutputChecked(strings.Repeat(`\0`, 32), []string{chunk}); err != nil || len(got) != 32<<20 {
		t.Fatal(len(got), err)
	}
	if got, err := RegexOutputChecked(strings.Repeat(`\0`, 33), []string{chunk}); err == nil || got != "" {
		t.Fatal(len(got), err)
	}
	if got := RegexOutput(`\0\1\\\9`, []string{"match", "capture"}); got != "matchcapture\\" {
		t.Fatal(got)
	}
	for _, name := range []string{"regsub", "regrepl"} {
		if _, err := applyMacroFunction(name, chunk, []string{".+", strings.Repeat(`\0`, 5)}); !errors.Is(err, errMacroLimit) {
			t.Fatal(name, err)
		}
	}
	if _, err := applyMacroFunction("regrepl", strings.Repeat("a", 65_537), []string{"a", ""}); !errors.Is(err, errMacroLimit) {
		t.Fatal(err)
	}
	if v, err := applyMacroFunction("regrepl", "é", []string{"", "-"}); err != nil || v != "-é-" {
		t.Fatal(v, err)
	}
	if v, err := applyMacroFunction("tr", "abc日", []string{"aba日", "123"}); err != nil || v != "12c3" {
		t.Fatal(v, err)
	}
	if _, err := transliterationSet(strings.Repeat("a-z", 2521)); !errors.Is(err, errMacroLimit) {
		t.Fatal(err)
	}
	if _, err := transliterationSet(strings.Repeat("z", 65_537)); !errors.Is(err, errMacroLimit) {
		t.Fatal(err)
	}
}

func TestLocationCacheAndEmptyMacroContext(t *testing.T) {
	for zone, want := range map[string]*time.Location{"": time.UTC, "UTC": time.UTC, "Local": time.Local} {
		if got, err := LoadLocation(zone); err != nil || got != want {
			t.Fatal(zone, got, err)
		}
	}
	var wg sync.WaitGroup
	var locations [16]*time.Location
	for i := range locations {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			locations[i], err = LoadLocation("Asia/Singapore")
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, loc := range locations {
		if loc != locations[0] {
			t.Fatal("zone was not shared")
		}
	}
	if _, err := LoadLocation("Missing/Timezone"); err == nil {
		t.Fatal("accepted invalid zone")
	}
	values := map[string]string{"{$X}": "base", `{$X:""}`: "empty", `{$X:regex:"^$"}`: "near"}
	priorities := map[string]int{`{$X:""}`: 1}
	if got, err := ExpandProfile("{$X:} {$X}", values, "", "", priorities); err != nil || got != "near base" {
		t.Fatal(got, err)
	}
	if got, err := Expand("{$X:}", values, ""); err != nil || got != "empty" {
		t.Fatal(got, err)
	}
}

func TestCalculatedFormulaSkipsQuotedAndMacroFunctionArguments(t *testing.T) {
	macros := map[string]string{"{$M}": "/foo", "{$N}": "2"}
	for input, want := range map[string]string{
		`find(/h/k,,"regexp","(/var/log|/tmp)") + {$N}`:         `find(/h/k,,"regexp","(/var/log|/tmp)") + 2`,
		`count(/h/k,10m,"regexp","x\"(/error|/warn)\\") + {$N}`: `count(/h/k,10m,"regexp","x\"(/error|/warn)\\") + 2`,
		`{{$M}.regsub("(/foo)","\\1")} + last(/h/k)`:            `/foo + last(/h/k)`,
		`last(/h/k],{$N})`: `last(/h/k],2)`,
	} {
		got, err := expandFormula(input, macros, "h", "7.4")
		if err != nil || got != want {
			t.Errorf("%s got %q, want %q: %v", input, got, want, err)
		}
	}
}

func TestWindowsLLDContextAndExpansionNesting(t *testing.T) {
	for _, key := range []string{`{$VFS.FS.PUSED.MAX.CRIT:C:\}`, `{$VFS.FS.PUSED.MAX.CRIT:"C:\\"}`} {
		userMacros, err := normalizeMacros(map[string]string{key: "85"})
		if err != nil {
			t.Fatal(err)
		}
		token, err := ExpandLLD(`{$VFS.FS.PUSED.MAX.CRIT:"{#FSNAME}"}`, map[string]string{"{#FSNAME}": `C:\`}, false)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Expand(token, userMacros, "windows")
		if err != nil || got != "85" {
			t.Fatal(token, got, err)
		}
	}
	deep := strings.Repeat("{$A:", 25) + "{#FSNAME}" + strings.Repeat("}", 25)
	if _, err := ExpandLLD(deep, map[string]string{"{#FSNAME}": `C:\`}, false); err == nil || !strings.Contains(err.Error(), "context nesting") {
		t.Fatal(err)
	}
}

func TestLocationRejectsNonCanonicalNames(t *testing.T) {
	for _, name := range []string{"America///New_York", "./UTC", "America/./New_York", "America/New_York/", "/UTC", " UTC", "UTC ", "UTC\x00"} {
		if _, err := LoadLocation(name); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if loc, err := LoadLocation("America/New_York"); err != nil || loc.String() != "America/New_York" {
				t.Errorf("canonical lookup: %v, %v", loc, err)
			}
		})
	}
	wg.Wait()
}

func TestLocationCacheStopsGrowingAtCapacity(t *testing.T) {
	locations.Lock()
	before := locations.zones
	locations.zones = make(map[string]*time.Location, 1024)
	for i := range 1024 {
		locations.zones[fmt.Sprintf("cached/%d", i)] = time.UTC
	}
	locations.Unlock()
	defer func() {
		locations.Lock()
		locations.zones = before
		locations.Unlock()
	}()
	if loc, err := LoadLocation("Pacific/Chatham"); err != nil || loc.String() != "Pacific/Chatham" {
		t.Fatal(loc, err)
	}
	locations.RLock()
	size := len(locations.zones)
	locations.RUnlock()
	if size != 1024 {
		t.Fatalf("cache grew beyond capacity to %d entries", size)
	}
}
