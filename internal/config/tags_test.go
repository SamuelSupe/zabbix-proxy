package config

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"reflect"
	"testing"
)

func TestTagsRoundTripAndInheritance(t *testing.T) {
	for _, input := range []string{`{"role":["b","a","a"],"empty":""}`, `[{"tag":"role","value":"b"},{"tag":"role","value":"a"},{"tag":"empty","value":""}]`} {
		var tags Tags
		if err := json.Unmarshal([]byte(input), &tags); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(tags, Tags{"role": {"a", "b"}, "empty": {""}}) {
			t.Fatal(tags)
		}
		body, err := yaml.Marshal(tags)
		if err != nil {
			t.Fatal(err)
		}
		var restored Tags
		if err = yaml.Unmarshal(body, &restored); err != nil || !reflect.DeepEqual(tags, restored) {
			t.Fatal(restored, err)
		}
	}
	c := Config{Templates: []Template{{Name: "T", Tags: Tags{"role": {"template"}}}}, Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Templates: []string{"T"}, Tags: Tags{"role": {"host"}}, Items: []Item{{Key: "agent.ping"}}}}}
	snap, e := c.Compile()
	if e != nil || !reflect.DeepEqual(snap.Hosts[0].Tags["role"], []string{"host", "template"}) {
		t.Fatal(snap, e)
	}
}
func TestTriggerIdentityDoesNotFollowMacroValue(t *testing.T) {
	ids := []string{}
	for _, value := range []string{"old", "new"} {
		tr := Trigger{Name: "{$LABEL}", Expression: "1=1"}
		if e := ExpandTrigger(&tr, Host{Name: "h", Macros: map[string]string{"{$LABEL}": value}}); e != nil {
			t.Fatal(e)
		}
		ids = append(ids, tr.ID)
	}
	if ids[0] != ids[1] {
		t.Fatal(ids)
	}
}

func TestEmptyTagNamesCannotRemoveCompiledObjects(t *testing.T) {
	for _, area := range []string{"host", "item", "trigger"} {
		h := map[string]any{"host": "h"}
		tags := []Tag{{Value: "missing-name"}}
		switch area {
		case "host":
			h["tags"] = tags
		case "item":
			h["items"] = []any{map[string]any{"key": "k", "tags": tags}}
		case "trigger":
			h["triggers"] = []any{map[string]any{"name": "tr", "expression": "1=1", "tags": tags}}
		}
		data, err := json.Marshal(map[string]any{"zabbix_export": map[string]any{"version": "7.4", "hosts": []any{h}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := new(Config).ImportBytes(data); err == nil {
			t.Fatalf("accepted empty %s tag", area)
		}
	}
	tags := Tags{"{$EMPTY}": {"v"}, "keep": {""}}
	c := Config{Macros: map[string]string{"{$EMPTY}": ""}, Hosts: []Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []Item{{Key: "k", Tags: tags}}, Triggers: []Trigger{{ID: "t", Expression: "1=1", Tags: tags}}}}}
	s, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	h := s.Hosts[0]
	if len(h.Items) != 1 || len(h.Triggers) != 1 {
		t.Fatal("lost items or triggers", h)
	}
	for _, set := range []Tags{h.Items[0].Tags, h.Triggers[0].Tags} {
		if len(set) != 1 || !set.Has("keep", "") {
			t.Fatal(set)
		}
	}
	b, err := json.Marshal(s)
	var restored Snapshot
	if err != nil || json.Unmarshal(b, &restored) != nil || len(restored.Hosts[0].Triggers) != 1 {
		t.Fatal("invalid durable snapshot", err)
	}
}
