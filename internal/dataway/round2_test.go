package dataway

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
)

func TestPooledBodyReaderConcurrentCancelAnd413(t *testing.T) {
	payload := make([]byte, 8192)
	for i := range payload {
		payload[i] = byte('a' + (i % 26))
	}

	var okCount atomic.Int64
	var corrupt atomic.Int64
	var reqNum atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("token")
		if token == "tok-cancel" {
			// Stall briefly so caller context cancellation aborts mid-flight.
			select {
			case <-time.After(150 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		n := reqNum.Add(1)
		if n%2 == 0 {
			// Return 413 immediately without draining request body so the client
			// may still be writing/closing pooledBodyReader concurrently.
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		var body []byte
		var err error
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, gzErr := gzip.NewReader(r.Body)
			if gzErr != nil {
				corrupt.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			body, err = io.ReadAll(gz)
			_ = gz.Close()
		} else {
			body, err = io.ReadAll(r.Body)
		}
		if err != nil || string(body) != string(payload) {
			corrupt.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		okCount.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sender := New(nil, config.Dataway{URL: server.URL, Batch: 1})
	target := config.Dataway{URL: server.URL, Batch: 1}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				ctx := t.Context()
				tok := "tok-ok"
				var cancel context.CancelFunc
				if (worker+i)%3 == 1 {
					tok = "tok-cancel"
					ctx, cancel = context.WithTimeout(ctx, 5*time.Millisecond)
				}
				_, _, _ = sender.send(ctx, target, tok, "metric", payload)
				if cancel != nil {
					cancel()
				}
			}
		}(g)
	}
	wg.Wait()
	if corrupt.Load() != 0 {
		t.Fatalf("detected %d corrupted compressed request bodies under concurrent 413/cancel", corrupt.Load())
	}
	if okCount.Load() == 0 {
		t.Fatal("expected at least one successful gzip request")
	}
}
