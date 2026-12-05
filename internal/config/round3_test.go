package config

import (
	"reflect"
	"strings"
	"testing"
)

func mutateFieldForEqualityTest(v reflect.Value) bool {
	if !v.CanSet() {
		return false
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(v.String() + "_mut")
		return true
	case reflect.Bool:
		v.SetBool(!v.Bool())
		return true
	case reflect.Int, reflect.Int64:
		v.SetInt(v.Int() + 1)
		return true
	case reflect.Pointer:
		elem := v.Type().Elem()
		switch elem.Kind() {
		case reflect.Bool:
			b := true
			if !v.IsNil() {
				b = !v.Elem().Bool()
			}
			v.Set(reflect.ValueOf(&b))
			return true
		case reflect.Int:
			n := 7
			if !v.IsNil() {
				n = int(v.Elem().Int()) + 1
			}
			v.Set(reflect.ValueOf(&n))
			return true
		case reflect.Struct:
			nv := reflect.New(elem)
			if elem == reflect.TypeFor[ValueMap]() {
				nv.Elem().FieldByName("Name").SetString("vm_mut")
			} else if elem == reflect.TypeFor[Discovery]() {
				nv.Elem().FieldByName("Lifetime").SetString("7d")
			} else if elem == reflect.TypeFor[Host]() {
				nv.Elem().FieldByName("Name").SetString("def_mut")
			} else if elem == reflect.TypeFor[Metadata]() {
				nv.Elem().FieldByName("Fields").Set(reflect.ValueOf(map[string][]Location{"x": {{Line: 1}}}))
			}
			v.Set(nv)
			return true
		}
	case reflect.Slice:
		elem := v.Type().Elem()
		switch elem.Kind() {
		case reflect.String:
			v.Set(reflect.ValueOf([]string{"mut"}))
			return true
		case reflect.Struct:
			nv := reflect.MakeSlice(v.Type(), 1, 1)
			if elem == reflect.TypeFor[Step]() {
				nv.Index(0).FieldByName("Type").SetString("TRIM")
			} else if elem == reflect.TypeFor[AgentInterface]() {
				nv.Index(0).FieldByName("ID").SetString("a1")
			} else if elem == reflect.TypeFor[SNMPInterface]() {
				nv.Index(0).FieldByName("ID").SetString("s1")
			}
			v.Set(nv)
			return true
		}
	case reflect.Map:
		if v.Type() == reflect.TypeFor[Tags]() {
			v.Set(reflect.ValueOf(Tags{"k": {"v"}}))
			return true
		}
		if v.Type() == reflect.TypeFor[map[string]string]() {
			v.Set(reflect.ValueOf(map[string]string{"k": "v"}))
			return true
		}
		if v.Type() == reflect.TypeFor[map[string]int]() {
			v.Set(reflect.ValueOf(map[string]int{"k": 1}))
			return true
		}
		if v.Type() == reflect.TypeFor[map[string][]RegularExpression]() {
			v.Set(reflect.ValueOf(map[string][]RegularExpression{"g": {{Expression: "a"}}}))
			return true
		}
	}
	return false
}

// Reflection-driven completeness test ensuring fast-path exact comparators
// never silently omit a field (such as SNMPInterface.Transport).
func TestExactComparatorsCoverAllStructFields(t *testing.T) {
	// 1. SNMPInterface
	t.Run("SNMPInterface", func(t *testing.T) {
		typ := reflect.TypeFor[SNMPInterface]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			base := SNMPInterface{ID: "s1"}
			mut := base
			if !mutateFieldForEqualityTest(reflect.ValueOf(&mut).Elem().Field(i)) {
				t.Fatalf("unhandled SNMPInterface field %s (%s)", f.Name, f.Type)
			}
			if equalSNMPInterfacesExact([]SNMPInterface{base}, []SNMPInterface{mut}) {
				t.Fatalf("equalSNMPInterfacesExact missed mutation of field %s", f.Name)
			}
		}
	})

	// 2. AgentInterface
	t.Run("AgentInterface", func(t *testing.T) {
		typ := reflect.TypeFor[AgentInterface]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			base := AgentInterface{ID: "a1"}
			mut := base
			if !mutateFieldForEqualityTest(reflect.ValueOf(&mut).Elem().Field(i)) {
				t.Fatalf("unhandled AgentInterface field %s (%s)", f.Name, f.Type)
			}
			if equalAgentInterfacesExact([]AgentInterface{base}, []AgentInterface{mut}) {
				t.Fatalf("equalAgentInterfacesExact missed mutation of field %s", f.Name)
			}
		}
	})

	// 3. Host metadata (all fields except Items and Triggers)
	t.Run("HostMetadata", func(t *testing.T) {
		typ := reflect.TypeFor[Host]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() || f.Name == "Items" || f.Name == "Triggers" {
				continue
			}
			base := Host{Name: "h"}
			mut := base
			if !mutateFieldForEqualityTest(reflect.ValueOf(&mut).Elem().Field(i)) {
				t.Fatalf("unhandled Host field %s (%s)", f.Name, f.Type)
			}
			if equalHostMetadataExact(&base, &mut, 0) {
				t.Fatalf("equalHostMetadataExact missed mutation of field %s", f.Name)
			}
		}
	})

	// 4. Item (all exported fields except ID)
	t.Run("Item", func(t *testing.T) {
		typ := reflect.TypeFor[Item]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() || f.Name == "ID" {
				continue
			}
			base := Item{Key: "k"}
			mut := base
			if !mutateFieldForEqualityTest(reflect.ValueOf(&mut).Elem().Field(i)) {
				t.Fatalf("unhandled Item field %s (%s)", f.Name, f.Type)
			}
			if equalItemExactIgnoreID(&base, &mut) {
				t.Fatalf("equalItemExactIgnoreID missed mutation of field %s", f.Name)
			}
		}
	})

	// 5. Trigger (all exported fields)
	t.Run("Trigger", func(t *testing.T) {
		typ := reflect.TypeFor[Trigger]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			base := Trigger{ID: "t1"}
			mut := base
			if !mutateFieldForEqualityTest(reflect.ValueOf(&mut).Elem().Field(i)) {
				t.Fatalf("unhandled Trigger field %s (%s)", f.Name, f.Type)
			}
			if equalTriggerExact(&base, &mut) {
				t.Fatalf("equalTriggerExact missed mutation of field %s", f.Name)
			}
		}
	})
}

func TestProjectedDiscoveryRulePreviousKeyMatchesAcrossSourceIDChange(t *testing.T) {
	owner := &Host{
		Name: "owner",
		Items: []Item{{
			Key:         "lld.new",
			PreviousKey: "lld.old",
			SourceID:    "src-new",
			Discovery:   &Discovery{Lifetime: "1d"},
		}},
	}
	prev := Item{
		ID:        99,
		Key:       "lld.old",
		SourceID:  "src-old",
		Discovery: &Discovery{Lifetime: "1d"},
	}
	oldRules := map[int64]*Item{99: &prev}
	cache := map[int64]*Item{}
	visiting := map[int64]bool{}
	matched, err := projectedDiscoveryRule(oldRules, owner, prev, cache, visiting)
	if err != nil {
		t.Fatal(err)
	}
	if matched == nil || matched.Key != "lld.new" || matched.ID != 99 {
		t.Fatalf("expected previous_key match despite distinct source_id, got %+v", matched)
	}
}

func TestDecodeJSONExportAcceptsPHPEmptyArraysAndMultilineFlatOverrideLine(t *testing.T) {
	raw := `{
		"zabbix_export": {
			"version": "7.0",
			"hosts": [{
				"host": "h1",
				"inventory": [],
				"interfaces": [{
					"type": "SNMP",
					"ip": "127.0.0.1",
					"port": "161",
					"interface_ref": "if1",
					"details": []
				}]
			}]
		}
	}`
	exp, err := decodeJSONExport([]byte(raw))
	if err != nil {
		t.Fatalf("decodeJSONExport failed on PHP empty arrays: %v", err)
	}
	if len(exp.Hosts) != 1 || exp.Hosts[0].Host != "h1" {
		t.Fatalf("unexpected decoded export: %+v", exp)
	}

	// Multiline flat override action with unknown nested field must report value line, not key line.
	multiline := "{\n\"zabbix_export\": {\n\"version\": \"7.4\",\n\"templates\": [{\n\"template\": \"T\",\n\"discovery_rules\": [{\n\"key\": \"d\",\n\"overrides\": [{\n\"name\": \"o\",\n\"step\": \"1\",\n\"operations\": [{\n\"operationobject\": \"ITEM_PROTOTYPE\",\n\"tags\":\n\n[\n{\"tag\": \"a\", \"unknown_field\": \"x\"}\n]\n}]\n}]\n}]\n}]\n}\n}"
	_, err = decodeJSONExport([]byte(multiline))
	auditErr, ok := err.(*importAuditError)
	if !ok || len(auditErr.Issues) != 1 {
		t.Fatalf("expected single importAuditError, got %v", err)
	}
	if auditErr.Issues[0].Location == nil || auditErr.Issues[0].Location.Line != 16 {
		t.Fatalf("expected error on line 16, got %+v", auditErr.Issues[0].Location)
	}
}

func TestMergeMacroMapsPreservesIntraLayerConflicts(t *testing.T) {
	base := map[string]string{`{$A:"x"}`: "base"}
	over := map[string]string{
		`{$A:x}`:   "one",
		`{$A:"x"}`: "two",
	}
	for range 20 {
		merged := mergeMacroMaps(base, over)
		if _, err := normalizeMacros(merged); err == nil {
			t.Fatalf("expected normalizeMacros to reject intra-layer conflict in over, merged=%v", merged)
		}
	}
}

func TestFreezeDiscoveryContextDoesNotDoubleExpandSharedCatalog(t *testing.T) {
	shared := []Template{{
		Name: "T",
		Items: []Item{{
			Key:  "k[{#OUTER}]",
			Name: "Item {#OUTER}",
		}},
	}}
	d := &Discovery{
		Hosts: []HostPrototype{
			{ID: "p1", Host: Host{Name: "h1-{#OUTER}"}, Templates: shared},
			{ID: "p2", Host: Host{Name: "h2-{#OUTER}"}, Templates: shared},
		},
	}
	// Value contains another macro reference; double expansion would expand it twice.
	macros := map[string]string{
		"{#OUTER}": "{#INNER}",
		"{#INNER}": "EXPANDED_TWICE",
	}
	if err := FreezeDiscoveryContext(d, macros, "7.4"); err != nil {
		t.Fatal(err)
	}
	got := d.Hosts[0].Templates[0].Items[0].Key
	if strings.Contains(got, "EXPANDED_TWICE") || got != "k[{#INNER}]" {
		t.Fatalf("shared prototype catalog was double-expanded: got %q, want %q", got, "k[{#INNER}]")
	}
}
