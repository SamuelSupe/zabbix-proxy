package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestNativeFunctionContractsComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --function-contracts-only")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "function-contracts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version, Host string
		Cases         []struct {
			Name, Expression, State, Lastvalue string
			Accepted                           bool
		}
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	profile := strings.Join(strings.Split(fixture.Version, ".")[:2], ".")
	ctx := context.Background()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			c := &config.Config{SemanticsVersion: profile, Hosts: []config.Host{{Name: fixture.Host, Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "document", ValueType: "text"}, {Key: "result", Mode: "calculated", ValueType: "float", Delay: "1s", Formula: tc.Expression}}}}}
			snap, err := c.Compile()
			if err == nil {
				err = Validate(snap)
			}
			if (err == nil) != tc.Accepted {
				t.Fatalf("native accepted=%v; gateway=%v", tc.Accepted, err)
			}
			if !tc.Accepted {
				return
			}
			state, err := store.Open(t.TempDir()+"/state", 1000)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			if err = state.Apply(ctx, snap); err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: state}
			defer e.Close()
			if err = e.Schedule(ctx, snap, 1700000000); err != nil {
				t.Fatal(err)
			}
			drainSemantic(t, e)
			var id int64
			for _, it := range snap.Hosts[0].Items {
				if it.Key == "result" {
					id = it.ID
				}
			}
			raw, err := state.State(ctx, fmt.Sprintf("item:%d", id))
			if err != nil {
				t.Fatal(err)
			}
			var status struct{ Error string }
			if raw != "" {
				if err = json.Unmarshal([]byte(raw), &status); err != nil {
					t.Fatal(err)
				}
			}
			if (status.Error != "") != (tc.State == "1") {
				t.Fatal("support state", tc.State, status.Error)
			}
			if tc.State == "1" {
				return
			}
			hs, err := state.History(ctx, id, 0, 1)
			if err != nil || len(hs) != 1 {
				t.Fatal(hs, err)
			}
			got, e1 := strconv.ParseFloat(hs[0].Value, 64)
			want, e2 := strconv.ParseFloat(tc.Lastvalue, 64)
			if e1 != nil || e2 != nil || got != want {
				t.Fatal("function value", tc.Lastvalue, hs[0].Value)
			}
		})
	}
}
