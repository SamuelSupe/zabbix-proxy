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
