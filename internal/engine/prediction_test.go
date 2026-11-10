package engine

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestPredictionHistoryAndThresholdSemantics(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "float"}, {Key: "empty", ValueType: "float"}}})
	for i := 0; i < 8; i++ {
		feedSemantic(t, e, snap, "x", strconv.Itoa(10+i*20), 1700000000+int64(i*10), 0)
	}
	for _, tc := range []struct {
		formula string
		want    float64
	}{
		{`forecast(//x,#8,10)`, 170}, {`forecast(//x,#8,-10)`, 130}, {`forecast(//x,#8,10,"linear","avg")`, 160}, {`forecast(//x,#8,10,"linear","delta")`, 20},
		{`forecast(//x,#8,0,"linear","delta")`, 0}, {`forecast(//x,#2,10,"polynomial6")`, -1}, {`forecast(//empty,#1,10)`, -1}, {`timeleft(//x,#8,190)`, 20}, {`timeleft(//x,#8,10)`, math.MaxFloat64},
	} {
		t.Run(tc.formula, func(t *testing.T) {
			tree, err := parseExpression(tc.formula)
			if err != nil {
				t.Fatal(err)
			}
			in := &store.Input{Value: wire.Value{Clock: 1700000070}}
			r := &store.Result{State: map[string]string{}}
			v := tree.eval(func(fn string, args []string) val {
				return e.function(context.Background(), snap, &snap.Hosts[0], in, r, fn, args)
			})
			if !v.known || math.Abs(v.n-tc.want) > math.Max(1e-6, math.Abs(tc.want)*1e-10) {
				t.Fatal(v, tc.want)
			}
		})
	}
}
func TestNativePredictionComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "prediction.json"))
	if os.IsNotExist(err) {
		t.Skip("older capture")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version string
		Keys    []string
		Samples []struct {
			Key, Value string
			Clock, NS  int64
		}
		Vectors []struct {
			Name, Formula, Value string
			Clock                int64
		}
	}
	if err = json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	items := []config.Item{}
	for _, key := range fixture.Keys {
		items = append(items, config.Item{Key: key, ValueType: "float"})
	}
	e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: fixture.Version, Items: items})
	for _, sample := range fixture.Samples {
		value := sample.Value
		if _, failed, err := e.Store.Accept(context.Background(), snap, "h", "", []wire.Value{{Key: sample.Key, Value: &value, Clock: sample.Clock, NS: sample.NS}}); err != nil || failed != 0 {
			t.Fatal(failed, err)
		}
		drainSemantic(t, e)
	}
	for _, vector := range fixture.Vectors {
		t.Run(vector.Name, func(t *testing.T) {
			tree, err := parseExpression(vector.Formula)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = expressionRefs(tree, "h", snap, true); err != nil {
				t.Fatal(err)
			}
			r := &store.Result{State: map[string]string{}}
			in := &store.Input{Value: wire.Value{Clock: vector.Clock}}
			got := tree.eval(func(fn string, args []string) val {
				return e.function(context.Background(), snap, &snap.Hosts[0], in, r, fn, args)
			})
			want, err := strconv.ParseFloat(vector.Value, 64)
			if err != nil {
				t.Fatal(err)
			}
			if !got.known || math.Abs(got.n-want) > math.Max(1e-5, math.Abs(want)*1e-6) {
				t.Fatalf("native %.17g gateway %.17g known %v", want, got.n, got.known)
			}
		})
	}
}

func TestPolynomialExtremaAndFirstFutureRoot(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "curve", ValueType: "float"}}})
	for i := 0; i < 8; i++ {
		x := float64(i*10 - 100)
		feedSemantic(t, e, snap, "curve", strconv.FormatFloat(x*x+1, 'g', -1, 64), 1700000000+int64(i*10), 0)
	}
	for _, tc := range []struct {
		formula string
		want    float64
	}{{`forecast(//curve,#8,60,"polynomial2","min")`, 1}, {`forecast(//curve,#8,60,"polynomial2","max")`, 901}, {`forecast(//curve,#8,60,"polynomial2","delta")`, 900}, {`forecast(//curve,#8,60,"polynomial2","avg")`, 301}, {`timeleft(//curve,#8,1,"polynomial2")`, 30}, {`timeleft(//curve,#8,2,"polynomial2")`, 29}} {
		t.Run(tc.formula, func(t *testing.T) {
			tree, err := parseExpression(tc.formula)
			if err != nil {
				t.Fatal(err)
			}
			r := &store.Result{State: map[string]string{}}
			got := tree.eval(func(fn string, args []string) val {
				return e.function(context.Background(), snap, &snap.Hosts[0], &store.Input{Value: wire.Value{Clock: 1700000070}}, r, fn, args)
			})
			if !got.known || math.Abs(got.n-tc.want) > 1e-5 {
				t.Fatal(got, tc.want)
			}
		})
	}
}

func TestPredictionVersionLimitAndSingleValue(t *testing.T) {
	for _, version := range []string{"6.0", "7.0", "7.4"} {
		t.Run(version, func(t *testing.T) {
			e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: version, Items: []config.Item{{Key: "x", ValueType: "float"}}})
			feedSemantic(t, e, snap, "x", "2000000000000", 1700000000, 0)
			limit := math.MaxFloat64
			if version == "6.0" {
				limit = 1e12 - 1e-4
			}
			for _, tc := range []struct {
				formula string
				want    float64
			}{
				{`timeleft(//x,#1,10)`, limit}, {`forecast(//x,#1,10)`, 2e12},
			} {
				tree, err := parseExpression(tc.formula)
				if err != nil {
					t.Fatal(err)
				}
				got := tree.eval(func(fn string, args []string) val {
					return e.function(context.Background(), snap, &snap.Hosts[0], &store.Input{Value: wire.Value{Clock: 1700000000}}, &store.Result{State: map[string]string{}}, fn, args)
				})
				if !got.known || got.n != tc.want {
					t.Fatal(tc.formula, got, tc.want)
				}
			}
		})
	}
}
