package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/GuanceCloud/cliutils/point"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestInventoryPersistsWithoutHistoryAndPinsChangedFields(t *testing.T) {
	ctx := context.Background()
	h := config.Host{InventoryMode: "AUTOMATIC", Inventory: map[string]string{"name": "seed", "os": "initial"}, Items: []config.Item{
		{Key: "name", ValueType: "text", InventoryLink: "NAME", History: "0", Preprocessing: []config.Step{{Type: "JAVASCRIPT", Params: []string{`return "processed:" + value;`}}}},
		{Key: "os", ValueType: "string", InventoryLink: "OS"},
		{Key: "drop", ValueType: "text", InventoryLink: "CONTACT", Preprocessing: []config.Step{{Type: "JAVASCRIPT", Params: []string{`return null;`}}}},
		{Key: "pattern", ValueType: "string", InventoryLink: "MODEL", ValueMap: &config.ValueMap{Mappings: []config.ValueMapping{{Type: "REGEXP", Value: `(*LIMIT_MATCH=1)(a+)+$`, NewValue: "Match"}, {Type: "DEFAULT", NewValue: "Other"}}}},
	}}
	e, old, dir := semanticEngine(t, h)
	feedSemantic(t, e, old, "name", "one", 1700000000, 0)
	feedSemantic(t, e, old, "os", "Linux", 1700000001, 0)
	feedSemantic(t, e, old, "drop", "ignored", 1700000002, 0)
	feedSemantic(t, e, old, "pattern", "aaaaaaaaaaaaaaaaab", 1700000002, 0)
	if v, err := e.hostInventory(ctx, old, &old.Hosts[0], &store.Result{}); err != nil || v["model"] != "Other (aaaaaaaaaaaaaaaaab)" {
		t.Fatal(v, err)
	}
	check := func(s *config.Snapshot, name, os string) {
		t.Helper()
		v, err := e.hostInventory(ctx, s, &s.Hosts[0], &store.Result{})
		if err != nil || v["name"] != name || v["os"] != os || v["contact"] != "" {
			t.Fatal(v, err, name, os)
		}
	}
	check(old, "processed:one", "Linux")
	if history, err := e.Store.History(ctx, old.Hosts[0].Items[0].ID, 0, 10); err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
	e.Store.Close()
	db, err := store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e = &Engine{Store: db}
	check(old, "processed:one", "Linux")
	h.Name = "h"
	h.Allowed = []string{"127.0.0.1"}
	h.Inventory = map[string]string{"name": "replacement", "os": "initial"}
	next, err := (&config.Config{Hosts: []config.Host{h}}).Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	check(next, "replacement", "Linux")
	// Old queued input changes its pinned inventory generation, not the edited field.
	feedSemantic(t, e, old, "name", "late", 1700000003, 0)
	check(old, "processed:late", "Linux")
	check(next, "replacement", "Linux")
	h.Inventory = map[string]string{"name": "seed", "os": "initial"}
	reverted, err := (&config.Config{Hosts: []config.Host{h}}).Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Apply(ctx, reverted); err != nil {
		t.Fatal(err)
	}
	check(reverted, "seed", "Linux")
	feedSemantic(t, e, reverted, "name", "unsupported", 1700000004, 1)
	check(reverted, "seed", "Linux")
	feedSemantic(t, e, reverted, "os", "", 1700000005, 0)
	check(reverted, "seed", "")
	for _, mode := range []string{"MANUAL", "DISABLED", "MANUAL", "AUTOMATIC"} {
		h.InventoryMode = mode
		s, err := (&config.Config{Hosts: []config.Host{h}}).Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Apply(ctx, s); err != nil {
			t.Fatal(err)
		}
		feedSemantic(t, e, s, "name", "mode", 1700000006+s.Revision, 0)
		want := "seed"
		if mode == "DISABLED" {
			want = ""
		}
		if mode == "AUTOMATIC" {
			want = "processed:mode"
		}
		v, err := e.hostInventory(ctx, s, &s.Hosts[0], &store.Result{})
		if err != nil || v["name"] != want {
			t.Fatal(mode, v, err)
		}
	}
}

func TestNativeInventoryComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --inventory-only")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "inventory.json"))
	if os.IsNotExist(err) {
		t.Skip("oracle has no inventory capture")
	}
	if err != nil {
		t.Fatal(err)
	}
	var oracle struct {
		Version string
		Cases   []struct {
			Mode   int
			Host   string
			Export map[string]any
			Steps  []struct {
				Key, Value string
				Clock, NS  int64
				Inventory  map[string]string
			}
			Events []struct {
				Value, Name string
				Tags        []config.Tag
			}
			DirectEvents []struct {
				Value, Name string
				Tags        []config.Tag
			} `json:"direct_events"`
		}
		Formats *struct {
			Mappings []struct {
				Type            any
				Value, NewValue string
			}
			Inventory map[string]string
			Vectors   []struct {
				Link                     int
				ValueType                int `json:"value_type"`
				Value, Units, ValueMapID string
			}
		}
	}
	if err = json.Unmarshal(body, &oracle); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range oracle.Cases {
		t.Run(strconv.Itoa(tc.Mode), func(t *testing.T) {
			host := tc.Export["zabbix_export"].(map[string]any)["hosts"].([]any)[0].(map[string]any)
			host["inventory"] = map[string]string{}
			if tc.Mode != -1 {
				host["inventory"] = map[string]string{"name": "configured", "os": "initial"}
			}
			for _, it := range host["items"].([]any) {
				it.(map[string]any)["type"] = "ZABBIX_ACTIVE"
				// Trapper is oracle input only; replay through the supported Agent path.
				it.(map[string]any)["delay"] = "60s"
			}
			body, _ := json.Marshal(tc.Export)
			c := &config.Config{}
			if err := c.ImportBytes(body); err != nil {
				t.Fatal(err)
			}
			c.Hosts[0].Allowed = []string{"127.0.0.1"}
			snap, err := c.Compile()
			if err != nil {
				t.Fatal(err)
			}
			if err = Validate(snap); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.TempDir()+"/state", 10000)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err = db.Apply(ctx, snap); err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: db}
			var events []*point.Point
			var direct []*point.Point
			for _, step := range tc.Steps {
				if _, failed, err := db.Accept(ctx, snap, tc.Host, "", []wire.Value{{Key: step.Key, Value: &step.Value, Clock: step.Clock, NS: step.NS}}); err != nil || failed != 0 {
					t.Fatal(failed, err)
				}
				for _, p := range eventPoints(t, drainSemantic(t, e)) {
					if p.Get("df_title") == "direct-inventory" {
						direct = append(direct, p)
					} else {
						events = append(events, p)
					}
				}
				got, err := e.hostInventory(ctx, snap, &snap.Hosts[0], &store.Result{})
				if err != nil {
					t.Fatal(err)
				}
				for key, want := range step.Inventory {
					if got[key] != want {
						t.Fatalf("after %s inventory.%s got %q native %q", step.Key, key, got[key], want)
					}
				}
			}
			if len(events) != len(tc.Events) {
				t.Fatal(len(events), tc.Events)
			}
			for i, want := range tc.Events {
				if events[i].Get("df_title") != want.Name {
					t.Errorf("event %d got %v native %q", i, events[i].Get("df_title"), want.Name)
				}
				tags := config.Tags{}
				for _, tag := range want.Tags {
					tags.Add(tag.Tag, tag.Value)
				}
				for key, value := range tags.PointTags() {
					if events[i].GetTag(key) != value {
						t.Errorf("event %d tag %s got %q native %q", i, key, events[i].GetTag(key), value)
					}
				}
			}
			if len(direct) != len(tc.DirectEvents) {
				t.Fatal("direct event count", len(direct), tc.DirectEvents)
			}
			for i, want := range tc.DirectEvents {
				for _, tag := range want.Tags {
					if got := direct[i].GetTag(tag.Tag); got != tag.Value {
						t.Errorf("direct %d inventory tag got %q native %q", i, got, tag.Value)
					}
				}
			}
		})
	}
	if oracle.Formats == nil {
		return
	}
	t.Run("display_formats", func(t *testing.T) {
		h := config.Host{InventoryMode: "AUTOMATIC", SemanticsVersion: oracle.Version[:3]}
		var mappings []config.ValueMapping
		for _, m := range oracle.Formats.Mappings {
			kind := ""
			if m.Type != nil {
				kind = fmt.Sprint(m.Type)
			}
			mappings = append(mappings, config.ValueMapping{Type: kind, Value: m.Value, NewValue: m.NewValue})
		}
		for i, v := range oracle.Formats.Vectors {
			it := config.Item{Key: strconv.Itoa(i), ValueType: map[int]string{0: "float", 1: "string", 3: "uint"}[v.ValueType], InventoryLink: strconv.Itoa(v.Link), Units: v.Units}
			if v.ValueMapID != "" {
				it.ValueMap = &config.ValueMap{Name: "native", Mappings: mappings}
			}
			h.Items = append(h.Items, it)
		}
		e, snap, _ := semanticEngine(t, h)
		for i, v := range oracle.Formats.Vectors {
			feedSemantic(t, e, snap, strconv.Itoa(i), v.Value, 1700000000+int64(i), 0)
		}
		got, err := e.hostInventory(ctx, snap, &snap.Hosts[0], &store.Result{})
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range oracle.Formats.Vectors {
			key := config.InventoryFields[v.Link-1].Key
			if !reflect.DeepEqual(got[key], oracle.Formats.Inventory[key]) {
				t.Errorf("%s type=%d unit=%s value=%s got %q native %q", key, v.ValueType, v.Units, v.Value, got[key], oracle.Formats.Inventory[key])
			}
		}
	})
}
