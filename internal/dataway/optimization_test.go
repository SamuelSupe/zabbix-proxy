package dataway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
)

func TestProbeAbortsImmediatelyOnContextCancelAndRedactsToken(t *testing.T) {
	var calls atomic.Int32
	unblock := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(unblock)
		server.Close()
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	sender := New(nil, config.Dataway{URL: server.URL, Batch: 1})
	_, err := sender.Probe(ctx, config.Dataway{URL: server.URL, Batch: 1}, "secret-probe-token")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("canceled probe continued sending remaining categories: calls=%d", calls.Load())
	}

	// Non-canceled transport failure must include diagnostic cause without leaking token.
	closedServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closedServer.URL
	closedServer.Close()
	_, _, sendErr := sender.send(t.Context(), config.Dataway{URL: closedURL}, "super-secret-token-xyz", "metric", []byte("p"))
	if sendErr == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(sendErr.Error(), "super-secret-token-xyz") {
		t.Fatalf("transport error leaked token: %v", sendErr)
	}
	if sendErr.Error() == "DataWay transport failure" {
		t.Fatalf("transport error omitted underlying cause: %v", sendErr)
	}
}
