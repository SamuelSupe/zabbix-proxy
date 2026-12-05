package assessment

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
)

func mutateJSONDiffField(v reflect.Value) bool {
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
			n := 5
			if !v.IsNil() {
				n = int(v.Elem().Int()) + 1
			}
			v.Set(reflect.ValueOf(&n))
			return true
		case reflect.Struct:
			nv := reflect.New(elem)
			if elem == reflect.TypeFor[config.ValueMap]() {
				nv.Elem().FieldByName("Name").SetString("vm2")
			} else if elem == reflect.TypeFor[config.Discovery]() {
				nv.Elem().FieldByName("Lifetime").SetString("7d")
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
			if elem == reflect.TypeFor[config.Step]() {
				nv.Index(0).FieldByName("Type").SetString("TRIM")
			} else if elem == reflect.TypeFor[config.AgentInterface]() {
				nv.Index(0).FieldByName("ID").SetString("a1")
			} else if elem == reflect.TypeFor[config.SNMPInterface]() {
				nv.Index(0).FieldByName("ID").SetString("s1")
			}
			v.Set(nv)
			return true
		}
	case reflect.Map:
		if v.Type() == reflect.TypeFor[config.Tags]() {
			v.Set(reflect.ValueOf(config.Tags{"k": {"v"}}))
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
		if v.Type() == reflect.TypeFor[map[string][]config.RegularExpression]() {
			v.Set(reflect.ValueOf(map[string][]config.RegularExpression{"g": {{Expression: "a"}}}))
			return true
		}
	}
	return false
}

// Reflection-driven completeness test ensuring fast-path Diff equality
// covers EVERY JSON-serialized field of Host, SNMPInterface, AgentInterface,
// Item, and Trigger (catching omissions like SNMPInterface.Transport).
func TestDiffFastPathCoversAllJSONFields(t *testing.T) {
	skipped := map[string]bool{
		"id": true, "original_key": true, "discovery_seen": true, "discovery_parent": true,
		"discovery_key": true, "discovery_macros": true, "discovery_prototype": true,
		"auto_id": true, "manual_enabled": true, "declared_macro_keys": true,
		"discovery_definition": true, "discovery_identity": true, "state_identity": true,
		"api_selection_name": true,
	}

	t.Run("SNMPInterface", func(t *testing.T) {
		typ := reflect.TypeFor[config.SNMPInterface]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || tag == "-" {
				continue
			}
			a := &config.Snapshot{Hosts: []config.Host{{Name: "h", SNMPInterfaces: []config.SNMPInterface{{ID: "s1", Version: "2c"}}}}}
			b := &config.Snapshot{Hosts: []config.Host{{Name: "h", SNMPInterfaces: []config.SNMPInterface{{ID: "s1", Version: "2c"}}}}}
			if !mutateJSONDiffField(reflect.ValueOf(&b.Hosts[0].SNMPInterfaces[0]).Elem().Field(i)) {
				t.Fatalf("unhandled SNMPInterface field %s", f.Name)
			}
			if changes := Diff(a, b); len(changes) == 0 {
				t.Fatalf("Diff missed mutation of SNMPInterface.%s (json:%s)", f.Name, tag)
			}
		}
	})

	t.Run("Host", func(t *testing.T) {
		typ := reflect.TypeFor[config.Host]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || tag == "-" || skipped[tag] || tag == "api_source_id" || tag == "host" || f.Name == "Items" || f.Name == "Triggers" {
				continue
			}
			a := &config.Snapshot{Hosts: []config.Host{{Name: "h"}}}
			b := &config.Snapshot{Hosts: []config.Host{{Name: "h"}}}
			if !mutateJSONDiffField(reflect.ValueOf(&b.Hosts[0]).Elem().Field(i)) {
				t.Fatalf("unhandled Host field %s", f.Name)
			}
			if changes := Diff(a, b); len(changes) == 0 {
				t.Fatalf("Diff missed mutation of Host.%s (json:%s)", f.Name, tag)
			}
		}
	})

	t.Run("Item", func(t *testing.T) {
		typ := reflect.TypeFor[config.Item]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || tag == "-" || skipped[tag] || tag == "host_object_item" {
				continue
			}
			a := &config.Snapshot{Hosts: []config.Host{{Name: "h", Items: []config.Item{{ID: 1, Key: "k"}}}}}
			b := &config.Snapshot{Hosts: []config.Host{{Name: "h", Items: []config.Item{{ID: 1, Key: "k"}}}}}
			if !mutateJSONDiffField(reflect.ValueOf(&b.Hosts[0].Items[0]).Elem().Field(i)) {
				t.Fatalf("unhandled Item field %s", f.Name)
			}
			if changes := Diff(a, b); len(changes) == 0 {
				t.Fatalf("Diff missed mutation of Item.%s (json:%s)", f.Name, tag)
			}
		}
	})

	t.Run("Trigger", func(t *testing.T) {
		typ := reflect.TypeFor[config.Trigger]()
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || tag == "-" || skipped[tag] {
				continue
			}
			a := &config.Snapshot{Hosts: []config.Host{{Name: "h", Triggers: []config.Trigger{{ID: "t1"}}}}}
			b := &config.Snapshot{Hosts: []config.Host{{Name: "h", Triggers: []config.Trigger{{ID: "t1"}}}}}
			if !mutateJSONDiffField(reflect.ValueOf(&b.Hosts[0].Triggers[0]).Elem().Field(i)) {
				t.Fatalf("unhandled Trigger field %s", f.Name)
			}
			if changes := Diff(a, b); len(changes) == 0 {
				t.Fatalf("Diff missed mutation of Trigger.%s (json:%s)", f.Name, tag)
			}
		}
	})
}

func TestActiveReportRedactsTriggerPrototypeTransformedSecretAndSources(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret.txt")
	secretVal := "MyVerySecretToken123"
	if err := os.WriteFile(secretFile, []byte(secretVal+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{
		SemanticsVersion: "7.4",
		SecretMacros:     map[string]config.SecretReference{"{$SECRET}": {File: secretFile}},
		Sources:          []config.Source{{Kind: "local", Name: "/path/with/" + secretVal + "/proxy.yaml"}},
		Hosts: []config.Host{{
			Name:    "h1",
			Allowed: []string{"127.0.0.1"},
			Macros:  map[string]string{"{$SECRET}": ""},
			Items: []config.Item{{
				Key:       "disc",
				Mode:      "active",
				ValueType: "text",
				Discovery: &config.Discovery{
					Lifetime:   "1d",
					Prototypes: []config.Item{{Key: "p[{#N}]", Mode: "active", ValueType: "float"}},
					Triggers: []config.Trigger{{
						Name:       `Alert {#N} {{$SECRET}.regsub("(.*)", "\1-transformed")}`,
						Expression: "last(/h1/p[{#N}])>1",
					}},
				},
			}},
		}},
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	origSourceName := snap.Sources[0].Name
	report := ActiveReport(snap)
	// Snapshot must never be mutated by ActiveReport.
	if snap.Sources[0].Name != origSourceName {
		t.Fatal("ActiveReport mutated snap.Sources in place")
	}
	if strings.Contains(report.Sources[0].Name, secretVal) {
		t.Fatalf("ActiveReport leaked secret in Sources.Name: %q", report.Sources[0].Name)
	}
	foundTP := false
	for _, obj := range report.Objects {
		if obj.Kind == "trigger_prototype" {
			foundTP = true
			if strings.Contains(obj.Name, secretVal) || strings.Contains(obj.Name, "transformed") {
				t.Fatalf("ActiveReport leaked macro-function-transformed secret in trigger_prototype Name: %q", obj.Name)
			}
			if !strings.HasSuffix(obj.Name, "/<redacted>") {
				t.Fatalf("expected trigger_prototype Name to end with /<redacted>, got %q", obj.Name)
			}
		}
	}
	if !foundTP {
		t.Fatal("expected trigger_prototype object in ActiveReport")
	}
}
