package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
)

func TestNativeExpansionComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --expansion-only")
	}
	dir := filepath.Dir(path)
	body, err := os.ReadFile(filepath.Join(dir, "expansion.json"))
	if err != nil {
		t.Fatal(err)
	}
	var oracle struct {
		Version string
		Macro   struct {
			Templates []struct{ Name, ID, Value string }
			Value     string
		}
		JavaScript struct {
			Code  string
			Steps []struct {
				Input, Result string
				Error         bool
			}
		}
		Nested *struct {
			Samples         json.RawMessage
			Keys            []string
			DeletionCascade bool `json:"deletion_cascade"`
		}
	}
	if err := json.Unmarshal(body, &oracle); err != nil {
		t.Fatal(err)
	}
	t.Run("macro-priority", func(t *testing.T) {
		c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "choice", Mode: "calculated", ValueType: "uint", Formula: "{$CHOICE}"}}}}}
		for i := len(oracle.Macro.Templates) - 1; i >= 0; i-- {
			v := oracle.Macro.Templates[i]
			c.Templates = append(c.Templates, config.Template{Name: v.Name, SourceID: v.ID, Macros: map[string]string{"{$CHOICE}": v.Value}})
			c.Hosts[0].Templates = append(c.Hosts[0].Templates, v.Name)
		}
		snap, err := c.Compile()
		if err != nil || snap.Hosts[0].Items[0].Formula != oracle.Macro.Value {
			t.Fatal(snap, err)
		}
	})
	t.Run("javascript-state", func(t *testing.T) {
		e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: strings.Join(strings.Split(oracle.Version, ".")[:2], "."), Items: []config.Item{{Key: "counter", ValueType: "uint", Preprocessing: []config.Step{{Type: "JAVASCRIPT", Params: []string{oracle.JavaScript.Code}}}}}})
		defer e.Close()
		for i, step := range oracle.JavaScript.Steps {
			results := feedSemantic(t, e, snap, "counter", step.Input, time.Now().Unix()+int64(i), 0)
			if len(results) != 1 {
				t.Fatal(i, results)
			}
			history := results[0].History
			if step.Error {
				if len(history) != 0 {
					t.Fatal(i, history)
				}
				continue
			}
			if len(history) != 1 || history[0].Value != step.Result {
				t.Fatal(i, "native", step.Result, "gateway", history)
			}
		}
	})
	if oracle.Nested == nil {
		return
	}
	t.Run("native-nested-export", func(t *testing.T) {
		body, err := os.ReadFile(filepath.Join(dir, "nested-export.json"))
		if err != nil {
			t.Fatal(err)
		}
		c := &config.Config{}
		if err := c.ImportBytes(body); err != nil {
			t.Fatal(err)
		}
		e, snap, _ := semanticEngine(t, c.Hosts[0])
		defer e.Close()
		now := time.Now().Unix()
		feedSemantic(t, e, snap, "databases", string(oracle.Nested.Samples), now, 0)
		current, err := e.Store.Snapshot(context.Background(), 0)
		if err != nil {
			t.Fatal(err)
		}
		keys := map[string]bool{}
		for _, item := range current.Hosts[0].Items {
			keys[item.Key] = true
		}
		for _, key := range oracle.Nested.Keys {
			if !keys[key] {
				t.Fatal("native item missing", key, keys)
			}
		}
		feedSemantic(t, e, current, "databases", "[]", now+1, 0)
		current, err = e.Store.Snapshot(context.Background(), 0)
		if err != nil || !oracle.Nested.DeletionCascade || len(current.Hosts[0].Items) != 1 {
			t.Fatal("native cascade mismatch", current, err)
		}
	})
}
