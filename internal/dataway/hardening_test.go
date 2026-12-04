package dataway

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestBatchLimitProbesOneRequestAfterCleanRounds(t *testing.T) {
	const records = 1100
	var outputs []store.Output
	for range records {
		outputs = append(outputs, store.Output{Category: "metric", Payload: []byte("a")})
	}
	token, _, db := seedSender(t, outputs)
	var mu sync.Mutex
	var accepted int
	var rejectedSizes, acceptedBeforeRejection []int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer body.Close()
		n, err := io.Copy(io.Discard, body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if n > 8 {
			rejectedSizes = append(rejectedSizes, int(n))
			acceptedBeforeRejection = append(acceptedBeforeRejection, accepted)
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		accepted += int(n)
	}))
	defer upstream.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	sender := New(db, config.Dataway{URL: upstream.URL, TokenFile: token, Batch: 16})
	go func() { done <- sender.Run(ctx, "metric") }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for {
		changed := db.DeliveryChanged("metric")
		status, err := db.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status["outbox_metric"] == 0 {
			if status["failed"] != 0 {
				t.Fatal(status)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-changed:
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if accepted != records || len(rejectedSizes) != 4 {
		t.Fatalf("accepted %d, rejected batch sizes %v", accepted, rejectedSizes)
	}
	for i, want := range []int{16, 16, 9, 9} {
		if rejectedSizes[i] != want {
			t.Fatal(rejectedSizes)
		}
	}
	if acceptedBeforeRejection[2] != 512 || acceptedBeforeRejection[3] != 1024 {
		t.Fatalf("oversized probes before cooldown elapsed: %v", acceptedBeforeRejection)
	}
}

func TestPipelinedDeliveryCoalescesReplicaCommits(t *testing.T) {
	for _, mode := range []string{"ack", "retry", "distinct-retry"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			assignment := store.ReplicaAssignment{Domain: "dataway", Epoch: 1, Primary: "primary", Standby: "standby"}
			standby, err := store.OpenReplicated(filepath.Join(t.TempDir(), "standby"), 100, store.ReplicaOptions{ReplicaAssignment: assignment, Node: "standby"})
			if err != nil {
				t.Fatal(err)
			}
			defer standby.Close()
			var commits atomic.Int32
			primary, err := store.OpenReplicated(filepath.Join(t.TempDir(), "primary"), 100, store.ReplicaOptions{
				ReplicaAssignment: assignment, Node: "primary",
				Send: func(ctx context.Context, data []byte) error {
					commits.Add(1)
					return standby.ApplyReplica(ctx, "primary", data)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer primary.Close()
			var outputs []store.Output
			for range 4 {
				outputs = append(outputs, store.Output{Category: "metric", Payload: []byte("a")})
			}
			seedSenderStore(t, primary, outputs)
			commits.Store(0)
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if mode == "ack" {
					return
				}
				w.Header().Set("Retry-After", "60")
				if mode == "distinct-retry" && n == 1 {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer upstream.Close()
			done := make(chan error, 1)
			go func() {
				done <- New(primary, config.Dataway{URL: upstream.URL, TokenFile: token, Batch: 2}).Run(ctx, "metric")
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			for {
				changed := primary.DeliveryChanged("metric")
				batch, err := primary.Batch(ctx, "metric", 4)
				if err != nil {
					t.Fatal(err)
				}
				if len(batch.IDs) == 0 {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-changed:
				}
			}
			want := int32(1)
			if mode == "distinct-retry" {
				want = 2
			}
			if calls.Load() != 2 || commits.Load() != want {
				t.Fatalf("requests=%d replica commits=%d, want 2 and %d", calls.Load(), commits.Load(), want)
			}
			status, err := standby.Status(ctx)
			wantQueued := int64(4)
			if mode == "ack" {
				wantQueued = 0
			}
			if err != nil || status["outbox_metric"] != wantQueued {
				t.Fatal(status, err)
			}
		})
	}
}
