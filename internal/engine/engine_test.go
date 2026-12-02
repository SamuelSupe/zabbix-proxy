package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "native-eval" {
		if e := native.EvalWorker(); e != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestIndependentMetricCommitsWhileScriptWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			fmt.Fprint(w, "12")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	c := &config.Config{HostObjects: &config.HostObjects{Interval: "60s"}, Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{
		{Key: "slow", ValueType: "uint", Preprocessing: []config.Step{{Type: "JAVASCRIPT", Params: []string{fmt.Sprintf(`return new HttpRequest().get(%q);`, upstream.URL)}}}},
		{Key: "fast", ValueType: "uint"},
	}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir(), 20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	raw := "3"
	now := time.Now().Unix()
	if got, _, err := s.AcceptAgent(ctx, snap, "h", "s", []wire.Value{{Key: "slow", Clock: now, Value: &raw}, {Key: "fast", Clock: now, Value: &raw}}); err != nil || got != 2 {
		t.Fatal(got, err)
	}
	e := &Engine{Store: s}
	finished := make(chan struct{})
	var runErr error
	go func() { defer close(finished); defer e.Close(); runErr = e.processBatch(ctx) }()
	defer func() { cancel(); <-finished }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("script did not reach fixture", ctx.Err())
	}
	for {
		ready := s.DeliveryChanged("metric")
		status, err := s.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status["inbox"] == 1 && status["outbox_metric"] == 1 {
			break
		}
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("second item waited for unrelated script", ctx.Err())
		}
	}
	close(release)
	select {
	case <-finished:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-ctx.Done():
		t.Fatal("script did not finish", ctx.Err())
	}
}

func BenchmarkProcessConfiguration(b *testing.B) {
	for _, size := range []int{100, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			items := make([]config.Item, size)
			for i := range items {
				items[i] = config.Item{Key: fmt.Sprintf("sensor[%d]", i), ValueType: "uint", Trends: "0"}
			}
			c := config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: items}}}
			snap, err := c.Compile()
			if err != nil {
				b.Fatal(err)
			}
			s, err := store.Open(filepath.Join(b.TempDir(), "state"), 100)
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			if err = s.Apply(ctx, snap); err != nil {
				b.Fatal(err)
			}
			e := Engine{Store: s}
			value := "42"
			in := &store.Input{ID: 1, Revision: snap.Revision, Host: "h", ItemID: snap.Hosts[0].Items[0].ID, Value: wire.Value{Value: &value, Clock: 1700000000}}
			if _, err = e.Process(ctx, in); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r, err := e.Process(ctx, in)
				if err != nil || len(r.Outputs) != 1 {
					b.Fatal(err)
				}
			}
		})
	}
}
func TestUnknownAndPreprocessingSemantics(t *testing.T) {
	for _, tc := range []struct {
		s     string
		known bool
		n     float64
	}{{"0 and last(/h/k)>2", true, 0}, {"1 or last(/h/k)>2", true, 1}, {"0 * last(/h/k)", false, 0}, {"last(/h/k)=0", false, 0}, {"(2+3)*4=20", true, 1}} {
		x, e := parseExpression(tc.s)
		if e != nil {
			t.Fatal(e)
		}
		got := x.eval(func(string, []string) val { return val{} })
		if got.known != tc.known || got.known && got.n != tc.n {
			t.Fatalf("%s: %#v", tc.s, got)
		}
	}
	updates := map[string]string{}
	get := func(k string) (string, error) { return updates[k], nil }
	it := config.Item{ID: 1, ValueType: "float", Preprocessing: []config.Step{{Type: "CHANGE_PER_SECOND"}}}
	ctx := context.Background()
	_, discard, e := preprocess(ctx, it, "100", 10, get, updates)
	if e != nil || !discard {
		t.Fatal(discard, e)
	}
	v, discard, e := preprocess(ctx, it, "150", 20, get, updates)
	if e != nil || discard || v != "5" {
		t.Fatal(v, discard, e)
	}
	_, discard, e = preprocess(ctx, it, "1", 30, get, updates)
	if e != nil || !discard {
		t.Fatal(discard, e)
	}
	v, discard, e = preprocess(ctx, it, "11", 40, get, updates)
	if e != nil || discard || v != "1" {
		t.Fatal(v, discard, e)
	}
}
func TestNativePreprocessing(t *testing.T) {
	ctx := context.Background()
	get := func(string) (string, error) { return "", nil }
	for _, tc := range []struct {
		step        config.Step
		input, want string
	}{{config.Step{Type: "REGEX", Params: []string{`(?<=cpu=)(\d+)`, `\1`}}, "cpu=42", "42"}, {config.Step{Type: "XMLPATH", Params: []string{"string(/root/value)"}}, "<root><value>17</value></root>", "17"}, {config.Step{Type: "JSONPATH", Params: []string{"$.a[0].value"}}, `{"a":[{"value":9}]}`, "9"}, {config.Step{Type: "JAVASCRIPT", Params: []string{"return Number(value)*2;"}}, "4", "8"}} {
		it := config.Item{ValueType: "text", Preprocessing: []config.Step{tc.step}}
		v, d, e := preprocess(ctx, it, tc.input, 1, get, map[string]string{})
		if e != nil || d || v != tc.want {
			t.Fatalf("%s got %s %v %v", tc.step.Type, v, d, e)
		}
	}
}
func TestProcessingAndTriggerRecoveryTransaction(t *testing.T) {
	ctx := context.Background()
	s, e := store.Open(filepath.Join(t.TempDir(), "state"), 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "config", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "load", ValueType: "float", Mode: "active"}}, Triggers: []config.Trigger{{ID: "t", Name: "High load", Expression: "last(/h/load)>10", Severity: 3}}}}}
	if e = s.Apply(ctx, snap); e != nil {
		t.Fatal(e)
	}
	eng := Engine{Store: s}
	for i, v := range []string{"20", "21", "1"} {
		_, _, e = s.Accept(ctx, snap, "h", "s", []wire.Value{{ID: uint64(i + 1), ItemID: snap.Hosts[0].Items[0].ID, Value: &v, Clock: 1700000000 + int64(i)}})
		if e != nil {
			t.Fatal(e)
		}
		in, _ := s.Next(ctx)
		r, e := eng.Process(ctx, in)
		if e != nil {
			t.Fatal(e)
		}
		want := 2
		if i == 1 {
			want = 1
		}
		if len(r.Outputs) != want {
			t.Fatalf("%d outputs: %d", i, len(r.Outputs))
		}
		if e = s.Commit(ctx, in, r); e != nil {
			t.Fatal(e)
		}
	}
	raw, e := s.State(ctx, "trigger:h:t")
	if e != nil {
		t.Fatal(e)
	}
	var state triggerState
	json.Unmarshal([]byte(raw), &state)
	if state.Problem || state.Fault == "" {
		t.Fatal(raw)
	}
}

func TestDiscoveryCreatesStableItemsWithoutExportingDiscoveryDocument(t *testing.T) {
	ctx := context.Background()
	s, e := store.Open(filepath.Join(t.TempDir(), "state"), 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "config", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "vfs.fs.discovery", ValueType: "text", Mode: "active", Delay: "10s", Timeout: "3s", History: "7d", Discovery: &config.Discovery{Lifetime: "1d", Prototypes: []config.Item{{Key: "vfs.fs.size[{#FSNAME},free]", ValueType: "uint"}}}}}}}}
	if e = s.Apply(ctx, snap); e != nil {
		t.Fatal(e)
	}
	eng := Engine{Store: s}
	payload := `[{"{#FSNAME}":"/"},{"{#FSNAME}":"/data"}]`
	var firstRev int64
	for i := 0; i < 2; i++ {
		_, _, e = s.Accept(ctx, snap, "h", "s", []wire.Value{{ID: uint64(i + 1), ItemID: snap.Hosts[0].Items[0].ID, Value: &payload, Clock: 1700000000}})
		if e != nil {
			t.Fatal(e)
		}
		in, _ := s.Next(ctx)
		r, e := eng.Process(ctx, in)
		if e != nil {
			t.Fatal(e)
		}
		if len(r.Outputs) != 0 || len(r.History) != 0 {
			t.Fatal("discovery JSON was exported")
		}
		if e = s.Commit(ctx, in, r); e != nil {
			t.Fatal(e)
		}
		next, e := s.Snapshot(ctx, 0)
		if e != nil {
			t.Fatal(e)
		}
		if len(next.Hosts[0].Items) != 3 {
			t.Fatal(next)
		}
		if i == 0 {
			firstRev = next.Revision
		} else if next.Revision != firstRev {
			t.Fatal("unchanged discovery caused config revision churn")
		}
	}
}
