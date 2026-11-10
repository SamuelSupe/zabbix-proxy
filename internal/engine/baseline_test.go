package engine

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestBaselineMissingSeasonsAndCorruptStateAfterRestart(t *testing.T) {
	ctx := context.Background()
	hour := int64(1700000000 / 3600 * 3600)
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "float", History: "0", Trends: "365d"}}})
	for day, value := range map[int]string{0: "50", 1: "10", 3: "30", 4: "40"} {
		feedSemantic(t, e, snap, "x", value, hour-3600-int64(day)*86400, 0)
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	eval := func(formula string) val {
		t.Helper()
		tree, err := parseExpression(formula)
		if err != nil {
			t.Fatal(err)
		}
		return tree.eval(func(fn string, args []string) val {
			return e.function(ctx, snap, &snap.Hosts[0], &store.Input{Value: wire.Value{Clock: hour + 10}}, &store.Result{State: map[string]string{}}, fn, args)
		})
	}
	for _, tc := range []struct {
		formula string
		want    float64
	}{{`baselinewma(//x,1h:now/h,"d",4)`, 20}, {`baselinedev(//x,1h:now/h,"d",4)`, 17.5 / math.Sqrt(218.75)}} {
		got := eval(tc.formula)
		if !got.known || math.Abs(got.n-tc.want) > 1e-9 {
			t.Fatal(tc.formula, got, tc.want)
		}
	}
	key := trendKey(snap.Hosts[0].Items[0].ID, hour-3600-2*86400, "float")
	if _, _, err = s.AcceptCollected(ctx, snap, "h", nil, map[string]string{key: "malformed"}, ""); err != nil {
		t.Fatal(err)
	}
	if got := eval(`baselinewma(//x,1h:now/h,"d",4)`); got.known {
		t.Fatal("corrupt season was skipped", got)
	}
}
func TestBaselineCalendarRanges(t *testing.T) {
	for _, tc := range []struct {
		clock string
		args  []string
		zone  string
		want  []string
	}{
		{"2024-03-31T12:00:00Z", []string{"//x", "1d:now/d", `"M"`, "2"}, "UTC", []string{"2024-03-30T00:00:00Z", "2024-02-28T00:00:00Z", "2024-01-30T00:00:00Z"}},
		{"2021-01-04T12:00:00Z", []string{"//x", "1w:now/w", `"y"`, "2"}, "UTC", []string{"2020-12-28T00:00:00Z", "2019-12-23T00:00:00Z", "2018-12-24T00:00:00Z"}},
	} {
		clock, _ := time.Parse(time.RFC3339, tc.clock)
		options, err := baselineParameters(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		ranges, err := baselineRanges(tc.args, clock.Unix(), tc.zone, options)
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range tc.want {
			if got := time.Unix(ranges[i][0], 0).UTC().Format(time.RFC3339); got != want {
				t.Fatal(tc.clock, i, got, want)
			}
		}
	}
	for _, args := range [][]string{{"//x", "1h:now/h", `"s"`, "3"}, {"//x", "1h:now/h", `"d"`, "0"}, {"//x", "1w:now/w", `"M"`, "3"}, {"//x", "1d:now/d", `"h"`, "3"}} {
		if _, err := baselineParameters(args); err == nil {
			t.Fatal("invalid baseline accepted", args)
		}
	}
}

func TestNativeBaselineComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --baseline-only")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "baseline.json"))
	if os.IsNotExist(err) {
		t.Skip("older capture")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version, Timezone string
		Seeds             []struct {
			Key, Type, Shape string
			Start, End       int64
			Skip             []int64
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
		items = append(items, config.Item{Key: seed.Key, ValueType: seed.Type, History: "0", Trends: "3650d"})
	}
	e, snap, _ := semanticEngine(t, config.Host{SemanticsVersion: fixture.Version, Timezone: fixture.Timezone, Items: items})
	ctx := context.Background()
	state := map[string]string{}
	flush := func() {
		t.Helper()
		if len(state) == 0 {
			return
		}
		if _, _, err := e.Store.AcceptCollected(ctx, snap, "h", nil, state, ""); err != nil {
			t.Fatal(err)
		}
		state = map[string]string{}
	}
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
		skipped := map[int64]bool{}
		for _, hour := range seed.Skip {
			skipped[hour] = true
		}
		for hour := seed.Start; hour < seed.End; hour += 3600 {
			if skipped[hour] {
				continue
			}
			n := hour / 3600
			count := uint64(1 + n%3)
			average := float64(n%97 + 1)
			if seed.Type == "float" {
				average += .25
			}
			if seed.Shape == "flat" {
				average = 7
			}
			if seed.Shape == "tiny" {
				average = 7 + float64(n%2)*1e-7
			}
			text := func(n float64) string { return strconv.FormatFloat(n, 'g', -1, 64) }
			trend := hourlyTrend{Count: count, Type: seed.Type, Min: text(average), Max: text(average + 1), Sum: text(average * float64(count))}
			data, err := json.Marshal(trend)
			if err != nil {
				t.Fatal(err)
			}
			state[trendKey(id, hour, seed.Type)] = string(data)
			if len(state) >= 1000 {
				flush()
			}
		}
	}
	flush()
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
				if err != nil || math.Abs(got.n-want) > math.Max(1e-6, math.Abs(want)*1e-6) {
					t.Fatalf("native %s gateway %.17g error %v", tc.Value, got.n, err)
				}
			}
		})
	}
}

func TestNativeBaselineCalendarReference(t *testing.T) {
	path := os.Getenv("ZBX_BASELINE_REFERENCE")
	if path == "" {
		t.Skip("set ZBX_BASELINE_REFERENCE to the official zbx_baseline_get_data.yaml")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	for {
		var tc struct {
			Name string `yaml:"test case"`
			In   struct {
				Timezone, Time, Period, Season string
				Seasons                        int `yaml:"season_num"`
				Skip                           int
			}
			Out struct{ Data []struct{ Start, End string } }
		}
		if err = decoder.Decode(&tc); err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Run(tc.Name, func(t *testing.T) {
			parse := func(value string) int64 {
				t.Helper()
				parsed, err := time.Parse("2006-1-2 15:04:05 -07:00", value)
				if err != nil {
					t.Fatal(value, err)
				}
				return parsed.Unix()
			}
			args := []string{"//x", tc.In.Period, strconv.Quote(tc.In.Season), strconv.Itoa(tc.In.Seasons)}
			options, err := baselineParameters(args)
			if err != nil {
				t.Fatal(err)
			}
			ranges, err := baselineRanges(args, parse(tc.In.Time), strings.TrimPrefix(tc.In.Timezone, ":"), options)
			if err != nil {
				t.Fatal(err)
			}
			ranges = ranges[tc.In.Skip:]
			if len(ranges) != len(tc.Out.Data) {
				t.Fatal(len(ranges), len(tc.Out.Data))
			}
			for i, want := range tc.Out.Data {
				if ranges[i][0] != parse(want.Start) || ranges[i][1]-3600 != parse(want.End) {
					t.Fatal(i, ranges[i], want)
				}
			}
		})
	}
}

func TestBaselineTimerDoesNotReevaluateWithinBoundaryAfterRestart(t *testing.T) {
	ctx := context.Background()
	hour := time.Now().Unix() / 3600 * 3600
	e, snap, path := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "uint", Trends: "365d"}}, Triggers: []config.Trigger{{ID: "baseline", Expression: `baselinewma(//x,1h:now/h,"d",1)>10`, EventMode: "MULTIPLE"}}})
	if points := eventPoints(t, feedSemantic(t, e, snap, "x", "20", hour-25*3600, 0)); len(points) != 0 {
		t.Fatal(points)
	}
	if err := e.Store.QueueTimer(ctx, snap); err != nil {
		t.Fatal(err)
	}
	in, err := e.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.Value.Clock = hour + 1
	result, err := e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	if kinds := eventKinds(t, []store.Result{result}); len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(kinds)
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	if err = s.QueueTimer(ctx, snap); err != nil {
		t.Fatal(err)
	}
	in, err = s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.Value.Clock = hour + 31
	result, err = e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Outputs) != 0 || len(result.State) != 0 {
		t.Fatal("baseline repeated before the next boundary", result.State, len(result.Outputs))
	}
}

func TestBaselineValidationRejectsTextItem(t *testing.T) {
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "text", ValueType: "text"}, {Key: "derived", Mode: "calculated", ValueType: "float", Formula: `baselinewma(//text,1h:now/h,"d",3)`}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(snap); err == nil {
		t.Fatal("text baseline accepted")
	}
}
