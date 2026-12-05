package dataway

import (
	"compress/gzip"
	"context"
	"errors"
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
)

func TestHTTP2PooledBodyReaderConcurrentCancelAnd413(t *testing.T) {
	payload := make([]byte, 16384)
	for i := range payload {
		payload[i] = byte('a' + (i % 26))
	}

	var okCount atomic.Int64
	var corrupt atomic.Int64
	var reqNum atomic.Int64
	var sawH2 atomic.Bool

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 {
			sawH2.Store(true)
		}
		token := r.URL.Query().Get("token")
		if token == "tok-cancel" {
			select {
			case <-time.After(120 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		n := reqNum.Add(1)
		if n%3 == 0 {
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
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	sender := New(nil, config.Dataway{URL: server.URL, Batch: 1})
	sender.Client = server.Client()
	target := config.Dataway{URL: server.URL, Batch: 1}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 20 {
				ctx := t.Context()
				tok := "tok-ok"
				var cancel context.CancelFunc
				if (worker+i)%4 == 0 {
					tok = "tok-cancel"
					ctx, cancel = context.WithTimeout(ctx, time.Duration(1+(i%4))*time.Millisecond)
				}
				_, _, _ = sender.send(ctx, target, tok, "metric", payload)
				if cancel != nil {
					cancel()
				}
			}
		}(g)
	}
	wg.Wait()

	if !sawH2.Load() {
		t.Fatal("expected HTTP/2 requests to exercise concurrent Read/Close")
	}
	if corrupt.Load() != 0 {
		t.Fatalf("detected %d corrupted payloads under HTTP/2 concurrent Read/Close", corrupt.Load())
	}
	if okCount.Load() == 0 {
		t.Fatal("expected at least one successful HTTP/2 request")
	}
}

func TestResponseBodyCancelReturnsContextCanceled(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("partial-error"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	sender := New(nil, config.Dataway{URL: server.URL, Batch: 1})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	_, _, err := sender.send(ctx, config.Dataway{URL: server.URL, Batch: 1}, "tok", "metric", []byte("x"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when response body read is canceled, got %v", err)
	}
}

func TestConfigureInvalidatesCachedTokenFile(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("token-v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sender := New(nil, config.Dataway{URL: "http://127.0.0.1:1", TokenFile: tokenFile, Batch: 1})
	target := config.Dataway{URL: "http://127.0.0.1:1", TokenFile: tokenFile, Batch: 1}
	tok1, err := sender.target.Load().readToken()
	if err != nil || tok1 != "token-v1" {
		t.Fatalf("first readToken=%q err=%v", tok1, err)
	}
	if err := os.WriteFile(tokenFile, []byte("token-v2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Configure with the same TokenFile path must still invalidate the cached token.
	sender.Configure(target)
	tok2, err := sender.target.Load().readToken()
	if err != nil || tok2 != "token-v2" {
		t.Fatalf("expected rotated token-v2 after Configure, got %q err=%v", tok2, err)
	}
}
