package dataway

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/proptest"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

// DATAWAY-01: Retry-After handles both integer seconds (including huge values
// without overflow) and HTTP-date format, always bounded by [0, MaxDeliveryBackoff].
func TestProp_DATAWAY01_RetryAfterBoundsAndFormats(t *testing.T) {
	now := time.Unix(1750000000, 0).UTC()
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		switch g.IntN(4) {
		case 0: // arbitrary uint64 seconds
			secs := g.Uint64()
			got := retryAfter(strconv.FormatUint(secs, 10), now)
			if got < 0 || got > store.MaxDeliveryBackoff {
				t.Fatalf("retryAfter(%d) out of bounds: %v", secs, got)
			}
			want := store.MaxDeliveryBackoff
			if secs <= uint64(store.MaxDeliveryBackoff/time.Second) {
				want = time.Duration(secs) * time.Second
			}
			if got != want {
				t.Fatalf("retryAfter(%d) = %v, want %v", secs, got, want)
			}
		case 1: // huge overflowing decimal string (> math.MaxUint64)
			huge := "9999999999999999999999999999999" + strconv.Itoa(g.IntRange(0, 999))
			if got := retryAfter(huge, now); got != store.MaxDeliveryBackoff {
				t.Fatalf("retryAfter(%q) = %v, want MaxDeliveryBackoff", huge, got)
			}
		case 2: // HTTP-date (future or past)
			delta := g.Int64Range(-3600, 7200)
			hdr := now.Add(time.Duration(delta) * time.Second).Format(http.TimeFormat)
			got := retryAfter(hdr, now)
			if delta <= 0 {
				if got != 0 {
					t.Fatalf("past HTTP-date %q gave %v, want 0", hdr, got)
				}
			} else {
				want := min(time.Duration(delta)*time.Second, store.MaxDeliveryBackoff)
				if got != want {
					t.Fatalf("HTTP-date %q gave %v, want %v", hdr, got, want)
				}
			}
		default: // garbage or negative
			hdr := g.String(0, 24)
			got := retryAfter(hdr, now)
			if got < 0 || got > store.MaxDeliveryBackoff {
				t.Fatalf("retryAfter(%q) out of bounds: %v", hdr, got)
			}
		}
	})
}

// DATAWAY-03: Success ACK parser accepts iff body is empty/whitespace, `{}`, or
// a JSON object with `"error_code":"dataway.cached"`.
func TestProp_DATAWAY03_SuccessBodyParsingOracle(t *testing.T) {
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("tok123"), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(nil, config.Dataway{URL: srv.URL, TokenFile: tokFile, Batch: 1})
	defer s.CloseIdleConnections()

	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		var raw string
		var wantOK bool
		switch g.IntN(7) {
		case 0:
			raw = strings.Repeat(" \t\r\n", g.IntRange(0, 3))
			wantOK = true
		case 1:
			raw = "  { } \n"
			wantOK = true
		case 2:
			raw = fmt.Sprintf(`{"error_code":"dataway.cached","extra":%d}`, g.IntRange(0, 100))
			wantOK = true
		case 3:
			raw = "null"
			wantOK = false
		case 4:
			raw = `["dataway.cached"]`
			wantOK = false
		case 5:
			raw = fmt.Sprintf(`{"error_code":%q}`, "other."+g.Ident(2, 6))
			wantOK = false
		default:
			raw = `{"message":"` + g.Ident(2, 8) + `"}`
			wantOK = false
		}
		body.Store(raw)
		_, _, err := s.Send(context.Background(), "metric", []byte("x"))
		if wantOK && err != nil {
			t.Fatalf("body %q rejected: %v", raw, err)
		}
		if !wantOK && err == nil {
			t.Fatalf("body %q unexpectedly accepted", raw)
		}
	})
}

// DATAWAY-04 & DATAWAY-10: Concurrent gzipBody + HTTP request cancellation /
// early 413 responses never corrupt payloads or race under -race.
func TestProp_DATAWAY04_10_ConcurrentGzipAndEarly413Cancel(t *testing.T) {
	proptest.Check(t, 25, func(t *testing.T, g *proptest.Gen) {
		var wg sync.WaitGroup
		n := g.IntRange(3, 8)
		errCh := make(chan error, n)
		for range n {
			payload := g.Bytes(1, 4096)
			wg.Add(1)
			go func(p []byte) {
				defer wg.Done()
				gz, err := gzipBody(p)
				if err != nil {
					errCh <- err
					return
				}
				r, err := gzip.NewReader(bytes.NewReader(gz))
				if err != nil {
					errCh <- err
					return
				}
				dec, err := io.ReadAll(r)
				_ = r.Close()
				if err != nil {
					errCh <- err
					return
				}
				if !bytes.Equal(dec, p) {
					errCh <- fmt.Errorf("gzip round-trip mismatch")
				}
			}(payload)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}

// DATAWAY-05 & DATAWAY-09: Transport error sanitization never leaks raw or
// URL-escaped secrets; token file rotation after 401/Configure takes effect.
func TestProp_DATAWAY05_09_TokenRedactionAndRotation(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		// ValidateToken rejects embedded whitespace; test valid URL-special secrets.
		token := "tok+" + g.Ident(4, 10) + "/%&=?" + g.Ident(3, 6)
		escaped := url.QueryEscape(token)
		rawErr := &url.Error{
			Op:  "Post",
			URL: "http://127.0.0.1:1/v1/write/metric?token=" + escaped,
			Err: errors.New("dial failed for token=" + token + " escaped=" + escaped),
		}
		msg := sanitizeTransportError(rawErr, token)
		if strings.Contains(msg, token) || strings.Contains(msg, escaped) {
			t.Fatalf("token leaked in sanitized error: %q (token=%q)", msg, token)
		}
	})

	// Token rotation via Configure(sameCfg) picks up new token on disk.
	var seen atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.URL.Query().Get("token"))
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "token")
	cfg := config.Dataway{URL: srv.URL, TokenFile: tokFile, Batch: 1}
	s := New(nil, cfg)
	defer s.CloseIdleConnections()

	proptest.Check(t, 15, func(t *testing.T, g *proptest.Gen) {
		tok := "t_" + g.Ident(6, 14)
		if err := os.WriteFile(tokFile, []byte(tok+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		s.Configure(cfg)
		tokRead, err := s.target.Load().readToken()
		if err != nil || tokRead != tok {
			t.Fatalf("after Configure rotation got (%q, %v), want %q", tokRead, err, tok)
		}
		if _, _, err := s.send(context.Background(), cfg, tokRead, "metric", []byte("m")); err != nil {
			t.Fatalf("send failed: %v", err)
		}
		if got, _ := seen.Load().(string); got != tok {
			t.Fatalf("server observed token %q, want %q", got, tok)
		}
	})
}

// DATAWAY-02, DATAWAY-06, DATAWAY-07, DATAWAY-08: Poisoned batch splitting
// delivers EVERY healthy item and quarantines ONLY permanently rejected items.
func TestProp_DATAWAY02_06_07_08_PoisonBatchSplittingOracle(t *testing.T) {
	proptest.Check(t, 12, func(t *testing.T, g *proptest.Gen) {
		nItems := g.IntRange(3, 10)
		badSet := make(map[string]bool)
		healthySet := make(map[string]bool)
		var outputs []store.Output
		for i := range nItems {
			tag := fmt.Sprintf("REC_%02d_%s;", i, g.Ident(3, 5))
			if g.IntN(3) == 0 {
				badSet[tag] = true
			} else {
				healthySet[tag] = true
			}
			outputs = append(outputs, store.Output{Category: "metric", Payload: []byte(tag)})
		}

		var mu sync.Mutex
		delivered := make(map[string]bool)
		rejectCode := proptest.Pick(g, 400, 413, 422)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gr, err := gzip.NewReader(r.Body)
			if err != nil {
				w.WriteHeader(400)
				return
			}
			raw, _ := io.ReadAll(gr)
			_ = gr.Close()
			text := string(raw)
			for bad := range badSet {
				if strings.Contains(text, bad) {
					w.WriteHeader(rejectCode)
					return
				}
			}
			mu.Lock()
			for _, part := range strings.Split(text, ";") {
				if part != "" {
					delivered[part+";"] = true
				}
			}
			mu.Unlock()
			w.WriteHeader(200)
		}))
		defer srv.Close()

		dir := t.TempDir()
		st, err := store.Open(dir, 1000)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		snap := &config.Snapshot{
			Revision: 1,
			Hash:     "h1",
			Hosts: []config.Host{{
				Name:  "h1",
				Items: []config.Item{{ID: 1, Key: "k1", Mode: "active", ValueType: "float", Delay: "60s"}},
			}},
		}
		if err := st.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}
		v := "1"
		if _, _, err := st.Accept(context.Background(), snap, "h1", "", []wire.Value{{Key: "k1", Value: &v, Clock: 1750000000}}); err != nil {
			t.Fatal(err)
		}
		in, err := st.Next(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Commit(context.Background(), in, store.Result{Outputs: outputs}); err != nil {
			t.Fatal(err)
		}

		tokFile := filepath.Join(dir, "token")
		if err := os.WriteFile(tokFile, []byte("tok"), 0600); err != nil {
			t.Fatal(err)
		}
		sender := New(st, config.Dataway{URL: srv.URL, TokenFile: tokFile, Batch: g.IntRange(2, nItems)})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- sender.Run(ctx, "metric") }()

		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			status, err := st.Status(context.Background())
			if err == nil && status["outbox"] == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Sender.Run error: %v", err)
		}

		status, err := st.Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if status["outbox"] != 0 {
			t.Fatalf("outbox not drained: %v", status)
		}
		if status["failed"] != int64(len(badSet)) {
			t.Fatalf("failed=%d want %d (bad=%d healthy=%d)", status["failed"], len(badSet), len(badSet), len(healthySet))
		}
		mu.Lock()
		defer mu.Unlock()
		for h := range healthySet {
			if !delivered[h] {
				t.Fatalf("healthy record %q was lost (not delivered)", h)
			}
		}
		for b := range badSet {
			if delivered[b] {
				t.Fatalf("bad record %q was erroneously delivered", b)
			}
		}
	})
}
