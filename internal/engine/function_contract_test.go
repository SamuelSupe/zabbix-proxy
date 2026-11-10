package engine

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"zabbix-proxy/internal/config"
)

// Names come from pinned official validators, independently of our registries.
// This protects name coverage, not the separate per-function semantic gates.
func TestOfficialFunctionNames(t *testing.T) {
	raw, err := os.ReadFile("../../docs/contracts/zabbix-functions.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Versions map[string]struct {
			Math    map[string]json.RawMessage
			History []string
		}
	}
	if err = json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for version, contract := range catalog.Versions {
		for name := range contract.Math {
			if _, ok := valueFunctions[name]; !ok {
				t.Error(version, "missing value function", name)
			}
		}
		for _, name := range contract.History {
			if !functions[name] && !statisticalFunctions[name] {
				t.Error(version, "missing history function", name)
			}
		}
	}
}

func TestOfficialValueFunctionArity(t *testing.T) {
	raw, err := os.ReadFile("../../docs/contracts/zabbix-functions.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Versions map[string]struct{ Math map[string][]map[string]int }
	}
	if err = json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for version, contract := range catalog.Versions {
		for name, rules := range contract.Math {
			for _, count := range []int{0, 1, 2, 3, 4, 5, 6, 80} {
				allowed := false
				for _, r := range rules {
					if n, ok := r["count"]; ok {
						allowed = allowed || count == n
						continue
					}
					minimum := r["min"]
					maximum, ok := r["max"]
					if !ok {
						maximum = 4096
					}
					allowed = allowed || count >= minimum && count <= maximum && (r["step"] == 0 || (count-minimum)%r["step"] == 0)
				}
				args := []string{}
				for i := 0; i < count; i++ {
					args = append(args, "1")
				}
				tree, err := parseExpression(name + "(" + strings.Join(args, ",") + ")")
				if err == nil {
					_, _, err = expressionRefs(tree, "h", &config.Snapshot{Hosts: []config.Host{{Name: "h", SemanticsVersion: version}}}, true)
				}
				if (err == nil) != allowed {
					t.Errorf("%s %s/%d: native arity allowed=%v, gateway=%v", version, name, count, allowed, err)
				}
			}
		}
	}
}

func TestExpressionPathDefaultsAndRandomRange(t *testing.T) {
	for _, tc := range []struct {
		expression, want string
		known            bool
	}{
		{`jsonpath("{}","$.missing","fallback")`, "fallback", true},
		{`jsonpath("{broken","$.missing","fallback")`, "", false},
		{`jsonpath("{\"v\":null}","$.v","fallback")`, "null", true},
		{`xmlxpath("<r/>","/r/missing","fallback")`, "fallback", true},
		{`xmlxpath("<r/>","string(/r/missing)","fallback")`, "", true},
		{`xmlxpath("<r/>","[[[","fallback")`, "", false},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			tree, err := parseExpression(tc.expression)
			if err != nil {
				t.Fatal(err)
			}
			v := tree.eval(nil)
			if v.known != tc.known || tc.known && valueString(v) != tc.want {
				t.Fatal(v)
			}
		})
	}
	seen := map[string]bool{}
	tree, err := parseExpression("rand()")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 32; i++ {
		v := tree.eval(nil)
		if !v.known || v.n < 0 || v.n > 2147483647 {
			t.Fatal(v)
		}
		seen[valueString(v)] = true
	}
	if len(seen) < 2 {
		t.Fatalf("random source returned a constant: %v", seen)
	}
}
