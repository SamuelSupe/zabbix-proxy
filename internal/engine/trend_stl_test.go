package engine

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"

	"gopkg.in/yaml.v3"
)

func TestNativeSTLDecompositionReference(t *testing.T) {
	dir := os.Getenv("ZBX_STL_REFERENCE")
	if dir == "" {
		t.Skip("set ZBX_STL_REFERENCE to official STL fixtures")
	}
	file, err := os.Open(filepath.Join(dir, "zbx_STL.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	for {
		var tc struct {
			Name string `yaml:"test case"`
			In   struct {
				History []struct {
					Data []struct {
						Value float64
						TS    string `yaml:"ts"`
					}
				}
				Time    string
				Seconds int
				Season  int
				Span    int `yaml:"s_window"`
			}
			Out struct {
				Return                     string
				Trend, Seasonal, Remainder []struct{ Value float64 }
			}
		}
		if err = decoder.Decode(&tc); err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Run(tc.Name, func(t *testing.T) {
			values := []float64{}
			evaluation, err := time.Parse("2006-01-02 15:04:05.999999999 -07:00", tc.In.Time)
			if err != nil {
				t.Fatal(err)
			}
			for _, sample := range tc.In.History[0].Data {
				stamp, err := time.Parse("2006-01-02 15:04:05.999999999 -07:00", sample.TS)
				if err != nil {
					t.Fatal(err)
				}
				if !stamp.After(evaluation.Add(-time.Duration(tc.In.Seconds)*time.Second)) || stamp.After(evaluation) {
					continue
				}
				values = append(values, sample.Value)
			}
			trend, seasonal, remainder, err := decomposeSTL(context.Background(), values, tc.In.Season, tc.In.Span)
			if tc.Out.Return != "SUCCEED" {
				if err == nil {
					t.Fatal("expected failed decomposition")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// The official C fixture explicitly selects Python-compatible 1e-4 precision.
			for j, got := range [][]float64{trend, seasonal, remainder} {
				expected := [][]struct{ Value float64 }{tc.Out.Trend, tc.Out.Seasonal, tc.Out.Remainder}[j]
				if len(got) != len(expected) {
					t.Fatal(j, len(got), len(expected))
				}
				for i, value := range got {
					if math.Abs(value-expected[i].Value) > 1e-4 {
						t.Fatalf("component %d sample %d native %.12g gateway %.12g", j, i, expected[i].Value, value)
					}
				}
			}
		})
	}
}

func TestNativeSTLComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --stl-only")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "stl.json"))
	if os.IsNotExist(err) {
		t.Skip("older capture")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version, Timezone string
		Seeds             []struct {
			Key, Type string
			Samples   []struct {
				Clock int64
				Value string
				Count uint64
			}
		}
		Vectors []struct {
			Name, Formula, Value string
			Clock                int64
			Known                bool
		}
	}
	if err = json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	items := []config.Item{}
	for _, seed := range fixture.Seeds {
		items = append(items, config.Item{Key: seed.Key, ValueType: seed.Type, Trends: "3650d"})
	}
	e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: fixture.Version, Timezone: fixture.Timezone, Items: items})
	ctx := context.Background()
	state := map[string]string{}
	for _, seed := range fixture.Seeds {
		id := int64(0)
		for _, item := range snap.Hosts[0].Items {
			if item.Key == seed.Key {
				id = item.ID
			}
		}
		if id == 0 {
			t.Fatal(seed.Key)
		}
		for _, sample := range seed.Samples {
			sum := ""
			if seed.Type == "uint" {
				n, ok := new(big.Int).SetString(sample.Value, 10)
				if !ok {
					t.Fatal(sample.Value)
				}
				sum = n.Mul(n, new(big.Int).SetUint64(sample.Count)).String()
			} else {
				n, _, err := big.ParseFloat(sample.Value, 10, 128, big.ToNearestEven)
				if err != nil {
					t.Fatal(err)
				}
				sum = n.Mul(n, new(big.Float).SetPrec(128).SetUint64(sample.Count)).Text('g', 40)
			}
			trend := hourlyTrend{Count: sample.Count, Type: seed.Type, Sum: sum, Min: sample.Value, Max: sample.Value}
			data, err := json.Marshal(trend)
			if err != nil {
				t.Fatal(err)
			}
			state[trendKey(id, sample.Clock, seed.Type)] = string(data)
		}
	}
	if _, _, err = e.Store.AcceptCollected(ctx, snap, "h", nil, state, ""); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Vectors {
		t.Run(tc.Name, func(t *testing.T) {
			tree, err := parseExpression(tc.Formula)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = expressionRefs(tree, "h", snap, true); err != nil {
				t.Fatal(err)
			}
			got := tree.eval(func(fn string, args []string) val {
				return e.function(ctx, snap, &snap.Hosts[0], &store.Input{Value: wire.Value{Clock: tc.Clock}}, &store.Result{State: map[string]string{}}, fn, args)
			})
			if got.known != tc.Known {
				t.Fatalf("known native %v gateway %v value %g", tc.Known, got.known, got.n)
			}
			if tc.Known {
				want, err := strconv.ParseFloat(tc.Value, 64)
				if err != nil || math.Abs(got.n-want) > 1e-12 {
					t.Fatalf("native %s gateway %.17g error %v", tc.Value, got.n, err)
				}
			}
		})
	}
}

func TestSTLTrendOnlyTriggerAndUnknownAfterRestart(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Unix() / 3600 * 3600
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "load", ValueType: "float", History: "0", Trends: "30d"}}, Triggers: []config.Trigger{{ID: "stl", Expression: `trendstl(//load,100h:now/h,10h,2h,3,"stddevpop")>0.1`, EventMode: "MULTIPLE"}}})
	for i := 0; i < 100; i++ {
		value := 100 + (i%24)*2 + (i/24)*3
		if i >= 94 {
			value += 40
		}
		if points := eventPoints(t, feedSemantic(t, e, snap, "load", strconv.Itoa(value), hour-int64(100-i)*3600, 0)); len(points) != 0 {
			t.Fatal("trend-only trigger ran on receipt", points)
		}
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	history, err := s.History(ctx, snap.Hosts[0].Items[0].ID, 0, 10)
	if err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
	evaluate := func(clock int64) store.Result {
		t.Helper()
		if err = s.QueueTimer(ctx, snap); err != nil {
			t.Fatal(err)
		}
		in, err := s.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		in.Value.Clock = clock
		r, err := e.Process(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Commit(ctx, in, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	result := evaluate(hour + 1)
	if kinds := eventKinds(t, []store.Result{result}); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
	result = evaluate(hour + 31)
	if len(result.Outputs) != 0 || len(result.State) != 0 {
		t.Fatal("STL repeated within a calendar boundary", result.State)
	}
	state := map[string]string{}
	for i := 0; i < 100; i++ {
		state[trendKey(snap.Hosts[0].Items[0].ID, hour-int64(100-i)*3600, "float")] = ""
	}
	if _, _, err = s.AcceptCollected(ctx, snap, "h", nil, state, ""); err != nil {
		t.Fatal(err)
	}
	result = evaluate(hour + 3601)
	if points := eventPoints(t, []store.Result{result}); len(points) != 0 {
		t.Fatal("Unknown recovered a problem", points)
	}
	problems, err := s.Problems(ctx)
	if err != nil || len(problems) != 1 {
		t.Fatal(problems, err)
	}
}
func TestSTLParameterDefaultsAndLimits(t *testing.T) {
	for _, args := range [][]string{{"//load", "100h:now/h", "10h", "2h"}, {"//load", "100h:now/h", `"90m"`, `"150m"`, `"2.1000"`, `"stddevsamp"`, `"10"`}, {"//load", "100h:now/h", "10h", "2h", "", "", ""}} {
		if _, err := stlParameters(args); err != nil {
			t.Fatal(args, err)
		}
	}
	for _, args := range [][]string{{"//load", "100h:now/h", "10h", "2h", "", `""`}, {"//load", "100h:now/h", "59m", "2h"}, {"//load", "100h:now/h", "10h", "119m"}, {"//load", "100h:now/h", "10h", "2h", ".5"}, {"//load", "100h:now/h", "10h", "2h", "1.00001"}, {"//load", "100h:now/h", "10h", "2h", "3", `"median"`}, {"//load", "100h:now/h", "10h", "2h", "3", `"mad"`, "6"}, {"//load", "2y:now/y", "10h", "2h"}} {
		if _, err := stlParameters(args); err == nil {
			t.Fatal("invalid STL parameters accepted", args)
		}
	}
	values := make([]float64, 100)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := decomposeSTL(ctx, values, 2, 0); err == nil {
		t.Fatal("cancelled STL ran")
	}
	options, _ := stlParameters([]string{"//x", "100h:now/h", "10h", "2h"})
	if got := stlAnomalyRate([]float64{1, 1, 1}, []int64{0, 1, 2}, 3, 4, options); !got.known || got.n != 0 {
		t.Fatal(got)
	}
}

func TestNativeSTLRemainderReference(t *testing.T) {
	dir := os.Getenv("ZBX_STL_REFERENCE")
	if dir == "" {
		t.Skip("set ZBX_STL_REFERENCE to official fixtures")
	}
	file, err := os.Open(filepath.Join(dir, "zbx_get_percentage_of_deviations_in_stl_remainder.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	for {
		var tc struct {
			Name string `yaml:"test case"`
			In   struct {
				History []struct {
					Data []struct {
						Value float64
						TS    string `yaml:"ts"`
					}
				}
				Time, Params string
				Deviations   float64 `yaml:"deviations_count"`
				Algorithm    string  `yaml:"dev_alg"`
			}
			Out struct{ Value float64 }
		}
		if err = decoder.Decode(&tc); err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Run(tc.Name, func(t *testing.T) {
			parse := func(raw string) time.Time {
				t.Helper()
				value, err := time.Parse("2006-01-02 15:04:05.999999999 -07:00", raw)
				if err != nil {
					t.Fatal(err)
				}
				return value
			}
			periods := strings.Split(tc.In.Params, ",")
			start, end, err := trendWindow(periods[0], parse(tc.In.Time).Unix(), "UTC")
			if err != nil {
				t.Fatal(err)
			}
			end -= 3600
			detection, err := stlSeconds(periods[1])
			if err != nil {
				t.Fatal(err)
			}
			values := []float64{}
			clocks := []int64{}
			for _, sample := range tc.In.History[0].Data {
				stamp := parse(sample.TS)
				if !stamp.After(time.Unix(start, 0)) || stamp.After(time.Unix(end, 0)) {
					continue
				}
				values = append(values, sample.Value)
				clocks = append(clocks, stamp.Unix())
			}
			got := stlAnomalyRate(values, clocks, end-detection, end+1, stlOptions{deviations: tc.In.Deviations, algorithm: tc.In.Algorithm})
			if !got.known || math.Abs(got.n-tc.Out.Value) > 1e-12 {
				t.Fatal(got, tc.Out.Value)
			}
		})
	}
}

func TestSTLRejectsShiftBeyondNativeLimitWithAvailableData(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "load", ValueType: "float"}}})
	clock := time.Now().Unix()
	args := []string{"//load", "100h:now/h-27y", "10h", "2h"}
	start, end, err := trendWindow(args[1], clock, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]string{}
	for hour := start; hour < end; hour += 3600 {
		state[trendKey(snap.Hosts[0].Items[0].ID, hour, "float")] = `{"Count":1,"Type":"float","Sum":"0","Min":"0","Max":"0"}`
	}
	got := e.function(context.Background(), snap, &snap.Hosts[0], &store.Input{Value: wire.Value{Clock: clock}}, &store.Result{State: state}, "trendstl", args)
	if got.known {
		t.Fatal("out-of-range shift produced a value", got)
	}
}
