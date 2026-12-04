package dataway

import (
	"bytes"
	"compress/gzip"
	"context"
	"github.com/GuanceCloud/cliutils/point"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestDatawayContractAndAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
		ok     bool
	}{{"", 200, true}, {`{"error_code":"dataway.cached"}`, 200, true}, {"{}", 200, true}, {"{\n  }", 200, true}, {"null", 200, false}, {`{"other":""}`, 200, false}, {"<html>login</html>", 200, false}, {`{"error_code":"rejected"}`, 200, false}, {"", 302, false}, {"", 401, false}, {"", 429, false}, {"", 503, false}} {
		t.Run(tc.body+http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			payload := "point:" + http.StatusText(tc.status) + tc.body
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/write/metric" || r.URL.Query().Get("token") != "test-token" {
					t.Error("wrong request target")
				}
				if r.Header.Get("Content-Type") != "application/protobuf; proto=com.guance.Point" {
					t.Error("wrong encoding")
				}
				z, e := gzip.NewReader(r.Body)
				if e != nil {
					t.Error(e)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b, e := io.ReadAll(z)
				z.Close()
				if e != nil || string(b) != payload {
					t.Errorf("invalid request body: %q (%v)", b, e)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()
			token := filepath.Join(t.TempDir(), "token")
			os.WriteFile(token, []byte("test-token\n"), 0600)
			s := New(nil, config.Dataway{URL: server.URL, TokenFile: token})
			_, _, e := s.Send(context.Background(), "metric", []byte(payload))
			if (e == nil) != tc.ok {
				t.Fatal(e)
			}
		})
	}
}

func TestDatawayTokenFIFORejectedWithoutWaitingForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadToken(path); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted as a token file")
		}
	case <-time.After(time.Second):
		// Release the blocked reader if this runs against an older build.
		if f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("token reader is blocked waiting for a FIFO writer")
	}
}

func TestRetryAfterDatesAndOverflowThroughResponseBoundary(t *testing.T) {
	for _, tc := range []struct {
		header   string
		min, max time.Duration
	}{
		{"2", 2 * time.Second, 2 * time.Second},
		{time.Now().Add(2 * time.Minute).UTC().Format(http.TimeFormat), 90 * time.Second, 2 * time.Minute},
		{"999999999999999999999999999999", store.MaxDeliveryBackoff, store.MaxDeliveryBackoff},
		{time.Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat), store.MaxDeliveryBackoff, store.MaxDeliveryBackoff},
		{"invalid", 0, 0},
	} {
		t.Run(tc.header, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", tc.header)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer server.Close()
			s := New(nil, config.Dataway{URL: server.URL})
			code, retry, err := s.send(context.Background(), s.Configuration(), "test-token", "metric", []byte("point"))
			if err == nil || code != 429 || retry < tc.min || retry > tc.max {
				t.Fatal(code, retry, err)
			}
		})
	}
}

func TestProbeWritesRealPointsWithoutChangingDestination(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "probe-token" {
			t.Error("wrong probe credential")
		}
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer z.Close()
		b, _ := io.ReadAll(z)
		decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
		defer point.PutDecoder(decoder)
		points, err := decoder.Decode(b)
		if err != nil || len(points) != 1 {
			t.Error("invalid test point", err)
			return
		}
		if points[0].Name() != "zabbix_proxy_connection_test" || points[0].GetTag("service") != "zabbix_proxy_console" || points[0].GetTag("test_id") == "" {
			t.Error("test point is not identified")
		}
		if r.URL.Path == "/v1/write/logging" && points[0].Get("message") != "Zabbix Proxy console connection test" {
			t.Error("missing log message")
		}
		calls.Add(1)
		if r.URL.Path == "/v1/write/keyevent" {
			w.WriteHeader(403)
		}
	}))
	closed := make(chan struct{}, 1)
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	server.Start()
	defer server.Close()
	original := config.Dataway{URL: "http://127.0.0.1:9", Batch: 500}
	sender := New(nil, original)
	results, err := sender.Probe(context.Background(), config.Dataway{URL: server.URL, Batch: 5}, "probe-token")
	if err != nil || len(results) != 4 || !results[3].Accepted || results[3].Category != "object" || !results[0].Accepted || !results[1].Accepted || results[1].Category != "logging" || results[2].Accepted || results[2].Status != 403 || calls.Load() != 4 {
		t.Fatal(results, err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("probe left its HTTP connection idle")
	}
	if sender.Configuration() != original {
		t.Fatal("probe changed the active destination")
	}
	for _, bad := range []string{server.URL + "?token=secret", server.URL + "?", server.URL + "/v1/write/metric", server.URL + "/v1/write/logging", server.URL + "/v1/write/object", "http://user:password@localhost"} {
		if _, err = sender.Probe(context.Background(), config.Dataway{URL: bad, Batch: 5}, "probe-token"); err == nil {
			t.Fatal("unsafe URL accepted")
		}
	}
	if calls.Load() != 4 {
		t.Fatal("invalid probes reached the destination")
	}
}

func TestDestinationFailurePausesBacklogWithoutDeletingIt(t *testing.T) {
	for _, code := range []int{401, 404, 405, 503} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ctx := context.Background()
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(code) }))
			defer server.Close()
			dir := t.TempDir()
			token := filepath.Join(dir, "token")
			if e := os.WriteFile(token, []byte("test"), 0600); e != nil {
				t.Fatal(e)
			}
			db, e := store.Open(filepath.Join(dir, "state"), 100)
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			snap := &config.Snapshot{Hash: "pause", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
			if e = db.Apply(ctx, snap); e != nil {
				t.Fatal(e)
			}
			value := "1"
			if _, _, e = db.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: snap.Hosts[0].Items[0].ID, Value: &value}}); e != nil {
				t.Fatal(e)
			}
			in, e := db.Next(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if e = db.Commit(ctx, in, store.Result{Outputs: []store.Output{{Category: "metric", Payload: []byte("one")}, {Category: "metric", Payload: []byte("two")}, {Category: "metric", Payload: []byte("three")}}}); e != nil {
				t.Fatal(e)
			}
			run, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			if e = New(db, config.Dataway{URL: server.URL, TokenFile: token, Batch: 1}).Run(run, "metric"); e != nil {
				t.Fatal(e)
			}
			if calls.Load() != 1 {
				t.Fatalf("destination failure did not pause the backlog: %d calls", calls.Load())
			}
			status, e := db.Status(ctx)
			if e != nil || status["outbox"] != 3 || status["failed"] != 0 {
				t.Fatal(status, e)
			}
		})
	}
}

func TestIndependentMetricBatchesCanBeInFlightTogether(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	both := make(chan struct{})
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(filepath.Join(dir, "state"), 20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "pipeline", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	raw := "1"
	if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{Key: "k", Value: &raw}}); err != nil {
		t.Fatal(err)
	}
	input, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var outputs []store.Output
	for i := range 4 {
		outputs = append(outputs, store.Output{Category: "metric", Payload: []byte{byte('a' + i)}})
	}
	if err = s.Commit(ctx, input, store.Result{Outputs: outputs}); err != nil {
		t.Fatal(err)
	}
	sender := New(s, config.Dataway{URL: upstream.URL, TokenFile: token, Batch: 2})
	result := make(chan error, 1)
	go func() { result <- sender.Run(ctx, "metric") }()
	defer func() {
		cancel()
		if err := <-result; err != nil {
			t.Error(err)
		}
	}()
	for {
		changed := s.DeliveryChanged("metric")
		status, err := s.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status["outbox_metric"] == 0 {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatal("two independent batches did not complete", ctx.Err())
		}
	}
	if calls.Load() != 2 {
		t.Fatal("expected two independent requests", calls.Load())
	}
}

func TestLoggingFailureDoesNotBlockOtherCategoriesAndSurvivesRestart(t *testing.T) {
	var recovered atomic.Bool
	var logCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/write/logging" {
			logCalls.Add(1)
			if !recovered.Load() {
				w.WriteHeader(503)
			}
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "state"), 100)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	snap := &config.Snapshot{Hash: "categories", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	v := "1"
	if _, _, err = db.Accept(ctx, snap, "h", "", []wire.Value{{Key: "k", Value: &v}}); err != nil {
		t.Fatal(err)
	}
	in, err := db.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Commit(ctx, in, store.Result{Outputs: []store.Output{{Category: "metric", Payload: []byte("metric")}, {Category: "logging", Payload: []byte("log")}, {Category: "keyevent", Payload: []byte("event")}}}); err != nil {
		t.Fatal(err)
	}
	sender := New(db, config.Dataway{URL: server.URL, TokenFile: token, Batch: 10})
	run, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	var workers sync.WaitGroup
	for _, category := range []string{"metric", "logging", "keyevent"} {
		workers.Go(func() {
			if err := sender.Run(run, category); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	cancel()
	state, err := db.Status(ctx)
	if err != nil || state["outbox"] != 1 || state["failed"] != 0 || logCalls.Load() != 1 {
		t.Fatal(state, err, logCalls.Load())
	}
	db.Close()
	db, err = store.Open(filepath.Join(dir, "state"), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	recovered.Store(true)
	run, cancel = context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err = New(db, sender.Configuration()).Run(run, "logging"); err != nil {
		t.Fatal(err)
	}
	state, err = db.Status(ctx)
	if err != nil || state["outbox"] != 0 || logCalls.Load() != 2 {
		t.Fatal(state, err, logCalls.Load())
	}
}

func TestPoisonedBatchIsolatesOnlyRejectedPoint(t *testing.T) {
	for _, code := range []int{400, 413, 422} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ctx := context.Background()
			token, _, db := seedSender(t, []store.Output{{Category: "metric", Payload: []byte("good1")}, {Category: "metric", Payload: []byte("bad")}, {Category: "metric", Payload: []byte("good2")}})
			var accepted atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				z, err := gzip.NewReader(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				defer z.Close()
				payload, err := io.ReadAll(z)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				if strings.Contains(string(payload), "bad") {
					w.WriteHeader(code)
					return
				}
				accepted.Add(int64(strings.Count(string(payload), "good")))
			}))
			defer server.Close()
			run, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- New(db, config.Dataway{URL: server.URL, TokenFile: token, Batch: 3}).Run(run, "metric")
			}()
			deadline := time.After(2 * time.Second)
			for {
				status, err := db.Status(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if status["outbox"] == 0 {
					if status["failed"] != 1 || accepted.Load() != 2 {
						t.Fatalf("healthy points quarantined: %v, accepted=%d", status, accepted.Load())
					}
					break
				}
				select {
				case err := <-done:
					t.Fatal("sender exited", err)
				case <-deadline:
					t.Fatal("delivery stalled")
				case <-time.After(5 * time.Millisecond):
				}
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func seedSender(t *testing.T, outputs []store.Output) (string, string, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state")
	db, err := store.Open(path, max(100, len(outputs)+1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	seedSenderStore(t, db, outputs)
	return token, path, db
}

func seedSenderStore(t *testing.T, db *store.Store, outputs []store.Output) {
	t.Helper()
	ctx := t.Context()
	snap := &config.Snapshot{Hash: "poison", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if err := db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	v := "1"
	if _, _, err := db.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: snap.Hosts[0].Items[0].ID, Value: &v}}); err != nil {
		t.Fatal(err)
	}
	in, err := db.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(ctx, in, store.Result{Outputs: outputs}); err != nil {
		t.Fatal(err)
	}
}

func TestKeyeventBatchRecovery(t *testing.T) {
	for _, code := range []int{400, 413, 422} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			const healthy = 300
			outputs := []store.Output{{Category: "keyevent", Payload: []byte("!")}}
			for range healthy {
				outputs = append(outputs, store.Output{Category: "keyevent", Payload: []byte("g")})
			}
			token, _, db := seedSender(t, outputs)
			var mu sync.Mutex
			var successes []int
			var rejections []time.Time
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				z, err := gzip.NewReader(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				defer z.Close()
				data, err := io.ReadAll(z)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if bytes.ContainsRune(data, '!') {
					rejections = append(rejections, time.Now())
					w.WriteHeader(code)
				} else {
					successes = append(successes, len(data))
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			done := make(chan error, 1)
			go func() {
				done <- New(db, config.Dataway{URL: server.URL, TokenFile: token, Batch: 16}).Run(ctx, "keyevent")
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			for {
				changed := db.DeliveryChanged("keyevent")
				state, err := db.Status(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if state["outbox"] == 0 {
					if state["failed"] != 1 {
						t.Fatal(state)
					}
					break
				}
				select {
				case <-changed:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			mu.Lock()
			defer mu.Unlock()
			recovered := slices.Contains(successes, 16)
			if code == 413 && len(successes) > 0 {
				recovered = slices.Max(successes) > 1
			}
			if len(rejections) != 5 || len(successes) < 2 || successes[0] != 1 || successes[1] > 2 || !recovered {
				t.Fatalf("rejections %d, successful batch sizes %v", len(rejections), successes)
			}
			count := 0
			for _, n := range successes {
				count += n
			}
			if count != healthy {
				t.Fatalf("delivered %d healthy records", count)
			}
			if code != 413 && rejections[2].Sub(rejections[1]) < 45*time.Millisecond {
				t.Fatal("consecutive invalid batches retried without backoff")
			}
		})
	}
}

type shutdownTransport struct {
	cancel context.CancelFunc
	closed atomic.Bool
}

func (tr *shutdownTransport) CloseIdleConnections() { tr.closed.Store(true) }

func (tr *shutdownTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	z, err := gzip.NewReader(req.Body)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	payload, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	code := http.StatusOK
	if string(payload) == "aa" {
		code = http.StatusServiceUnavailable
	} else {
		tr.cancel()
	}
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: http.NoBody}, nil
}

func TestShutdownCommitsConfirmedBatches(t *testing.T) {
	for _, category := range []string{"metric", "keyevent"} {
		t.Run(category, func(t *testing.T) {
			var outputs []store.Output
			if category == "metric" {
				for range 2 {
					outputs = append(outputs, store.Output{Category: category, Payload: []byte("a")})
				}
			}
			for range 2 {
				outputs = append(outputs, store.Output{Category: category, Payload: []byte("b")})
			}
			token, path, db := seedSender(t, outputs)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			tr := &shutdownTransport{cancel: cancel}
			sender := New(db, config.Dataway{URL: "http://fixture", TokenFile: token, Batch: 2})
			sender.Client.Transport = tr
			if err := sender.Run(ctx, category); err != nil {
				t.Fatal(err)
			}
			if !tr.closed.Load() || ctx.Err() != context.Canceled {
				t.Fatal("sender did not shut down after acceptance")
			}
			db.Close()
			reopened, err := store.Open(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			batch, err := reopened.Batch(t.Context(), category, 10)
			want := ""
			if category == "metric" {
				want = "aa"
			}
			if err != nil || string(batch.Payload) != want {
				t.Fatalf("after restart, queued %q, want %q (%v)", batch.Payload, want, err)
			}
		})
	}
}
