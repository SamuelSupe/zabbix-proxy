package dataway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type Sender struct {
	Store  *store.Store
	Client *http.Client
	target atomic.Pointer[destination]
}

type destination struct {
	config.Dataway
	changed      chan struct{}
	tokenMu      sync.Mutex
	token        string
	tokenChecked time.Time
}

var gzipWriters = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func New(s *store.Store, c config.Dataway) *Sender {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 8
	sender := &Sender{Store: s, Client: &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	sender.Configure(c)
	return sender
}

// Configure affects the next batch, including unacknowledged backlog. An in-flight
// request retains its original destination and may still be acknowledged there.
func (s *Sender) Configure(c config.Dataway) {
	if previous := s.target.Load(); previous != nil && previous.Dataway == c {
		return
	}
	if previous := s.target.Swap(&destination{Dataway: c, changed: make(chan struct{})}); previous != nil {
		close(previous.changed)
	}
}

func (s *Sender) Configuration() config.Dataway { return s.target.Load().Dataway }

func (d *destination) readToken() (string, error) {
	d.tokenMu.Lock()
	defer d.tokenMu.Unlock()
	if d.token != "" && time.Since(d.tokenChecked) < time.Second {
		return d.token, nil
	}
	value, err := ReadToken(d.TokenFile)
	d.token, d.tokenChecked = value, time.Now()
	return value, err
}

func (d *destination) invalidateToken() {
	d.tokenMu.Lock()
	d.token = ""
	d.tokenMu.Unlock()
}

func ReadToken(path string) (string, error) {
	b, err := config.ReadRegularFile(path, 4096)
	if err != nil {
		return "", fmt.Errorf("cannot read DataWay token file (regular file, maximum 4096 bytes)")
	}
	return ValidateToken(string(b))
}

func ValidateToken(value string) (string, error) {
	token := strings.TrimSpace(value)
	if token == "" || len(value) > 4096 || strings.ContainsAny(token, " \t\r\n") {
		return "", fmt.Errorf("DataWay token must contain 1–4096 bytes without embedded whitespace")
	}
	return token, nil
}

// CloseIdleConnections releases pooled HTTP connections after a sender or probe stops.
func (s *Sender) CloseIdleConnections() { s.Client.CloseIdleConnections() }

func (s *Sender) Run(ctx context.Context, category string) (runErr error) {
	defer s.CloseIdleConnections()
	var ackErr error
	defer func() {
		// Cancellation can arrive inside a WAL operation as well as between
		// batches. An interrupted commit leaves its data queued for restart.
		if ackErr == nil && ctx.Err() != nil && errors.Is(runErr, ctx.Err()) {
			runErr = nil
		}
	}()
	current := s.target.Load()
	maxBatch, limit := current.Batch, current.Batch
	successes, rejections := 0, 0
	for {
		if ctx.Err() != nil {
			return nil
		}
		if next := s.target.Load(); next != current {
			if err := s.Store.ResetDeliveryBackoff(ctx, category); err != nil {
				return err
			}
			current = next
			maxBatch, limit = current.Batch, current.Batch
			successes, rejections = 0, 0
		}
		ready := s.Store.DeliveryChanged(category)
		batch, err := s.Store.Batch(ctx, category, limit)
		if err != nil {
			if store.IsTransientReadError(err) {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(100 * time.Millisecond):
					continue
				}
			}
			return err
		}
		if len(batch.IDs) == 0 {
			var timer *time.Timer
			var due <-chan time.Time
			if !batch.NextAttempt.IsZero() {
				timer = time.NewTimer(time.Until(batch.NextAttempt))
				due = timer.C
			}
			select {
			case <-ctx.Done():
			case <-current.changed:
			case <-ready:
			case <-due:
			}
			if timer != nil {
				timer.Stop()
			}
			continue
		}
		batches := []store.Batch{batch}
		// Keyevents keep a single request in flight so problem/recovery streams
		// retain their delivery order. Bulk categories pipeline disjoint batches.
		if category != "keyevent" && len(batch.IDs) == limit && limit > 1 {
			next, err := s.Store.BatchExcept(ctx, category, limit, batch.IDs)
			if err != nil && !store.IsTransientReadError(err) {
				return err
			}
			if len(next.IDs) > 0 && err == nil {
				batches = append(batches, next)
			}
		}
		var pause time.Duration
		splitLimit := 0
		responses := s.deliverBatches(ctx, current, category, batches)
		delivered := 0
		// A canceled retry or quarantine must not skip a sibling's confirmed ACK.
		for _, response := range responses {
			if response.err == nil {
				ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				err := s.Store.Delivered(ackCtx, response.batch.IDs)
				cancel()
				if err != nil {
					ackErr = errors.Join(ackErr, err)
				}
				delivered++
			}
		}
		if ackErr != nil {
			return ackErr
		}
		rejected := false
		for _, response := range responses {
			if response.err == nil {
				continue
			}
			batch, code, retry, err := response.batch, response.status, response.retry, response.err
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				current.invalidateToken()
			}
			reason := err.Error()
			slog.Warn("DataWay delivery deferred", "category", category, "status", code, "error", reason)
			if code == 400 || code == 413 || code == 422 {
				rejected = rejected || code == 400 || code == 422
				if len(batch.IDs) > 1 {
					reduced := (len(batch.IDs) + 1) / 2
					if splitLimit == 0 || reduced < splitLimit {
						splitLimit = reduced
					}
					if code == 413 {
						maxBatch = min(maxBatch, reduced)
					}
				} else if err := s.Store.Fail(ctx, batch.IDs, reason); err != nil {
					return err
				}
				continue
			}
			if retry <= 0 {
				n := min(batch.Attempts, 8)
				retry = time.Duration(1<<n)*time.Second + time.Duration(rand.IntN(1000))*time.Millisecond
			}
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				retry = time.Minute
			}
			if err := s.Store.Retry(ctx, batch.IDs, retry, reason); err != nil {
				return err
			}
			pause = max(pause, retry)
		}
		if delivered == len(responses) {
			successes++
			if successes >= 2 {
				// Probe beyond a 413 ceiling after two clean rounds.
				maxBatch += min(current.Batch-maxBatch, max(1, current.Batch/16))
				successes = 0
			}
			limit += min(limit, maxBatch-limit)
		} else {
			successes = 0
			if splitLimit > 0 {
				limit = min(maxBatch, splitLimit)
			}
		}
		if delivered == 0 && rejected {
			rejections = min(6, rejections+1)
			if rejections > 1 {
				delay := (50 * time.Millisecond) << (rejections - 2)
				pause = max(pause, min(500*time.Millisecond, delay))
			}
		} else {
			rejections = 0
		}
		if pause != 0 {
			timer := time.NewTimer(pause)
			select {
			case <-ctx.Done():
			case <-current.changed:
			case <-timer.C:
			}
			timer.Stop()
		}
	}
}

type deliveryResponse struct {
	batch  store.Batch
	status int
	retry  time.Duration
	err    error
}

func (s *Sender) deliverBatches(ctx context.Context, target *destination, category string, batches []store.Batch) []deliveryResponse {
	token, tokenErr := target.readToken()
	send := func(batch store.Batch) deliveryResponse {
		response := deliveryResponse{batch: batch, err: tokenErr}
		if tokenErr == nil {
			response.status, response.retry, response.err = s.send(ctx, target.Dataway, token, category, batch.Payload)
		}
		return response
	}
	if len(batches) == 1 {
		return []deliveryResponse{send(batches[0])}
	}
	next := make(chan deliveryResponse, 1)
	go func() { next <- send(batches[1]) }()
	return []deliveryResponse{send(batches[0]), <-next}
}

func (s *Sender) Send(ctx context.Context, category string, payload []byte) (int, time.Duration, error) {
	c := s.Configuration()
	token, err := ReadToken(c.TokenFile)
	if err != nil {
		return 0, 0, err
	}
	return s.send(ctx, c, token, category, payload)
}

func gzipBody(payload []byte) (*bytes.Buffer, error) {
	body := bytes.NewBuffer(make([]byte, 0, min(len(payload), 64<<10)))
	writer := gzipWriters.Get().(*gzip.Writer)
	writer.Reset(body)
	defer func() {
		// The HTTP request owns body. The idle compressor must release it.
		writer.Reset(io.Discard)
		gzipWriters.Put(writer)
	}()
	if _, err := writer.Write(payload); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return body, nil
}

func (s *Sender) send(ctx context.Context, c config.Dataway, token, category string, payload []byte) (int, time.Duration, error) {
	if category != "metric" && category != "keyevent" && category != "logging" && category != "object" {
		return 0, 0, fmt.Errorf("invalid category")
	}
	body, e := gzipBody(payload)
	if e != nil {
		return 0, 0, e
	}
	u, e := url.Parse(strings.TrimRight(c.URL, "/") + "/v1/write/" + category)
	if e != nil {
		return 0, 0, fmt.Errorf("invalid DataWay URL")
	}
	q := u.Query()
	q.Set("token", token)
	u.RawQuery = q.Encode()
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), body)
	if e != nil {
		return 0, 0, fmt.Errorf("invalid DataWay request")
	}
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/protobuf; proto=com.guance.Point")
	req.Header.Set("User-Agent", "zabbix-proxy/0.1-dev")
	resp, e := s.Client.Do(req)
	if e != nil {
		return 0, 0, fmt.Errorf("DataWay transport failure")
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(b) > 65536 {
		return resp.StatusCode, 0, fmt.Errorf("incomplete or oversized DataWay response")
	}
	retry := time.Duration(0)
	retry = retryAfter(resp.Header.Get("Retry-After"), time.Now())
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, retry, fmt.Errorf("DataWay HTTP %d", resp.StatusCode)
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return resp.StatusCode, 0, nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(b, &object) == nil && object != nil {
		var code string
		if len(object) == 0 || json.Unmarshal(object["error_code"], &code) == nil && code == "dataway.cached" {
			return resp.StatusCode, 0, nil
		}
	}
	return resp.StatusCode, 0, fmt.Errorf("unexpected DataWay success body")
}

func retryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	n, err := strconv.ParseUint(header, 10, 64)
	if err == nil || errors.Is(err, strconv.ErrRange) {
		if n > uint64(store.MaxDeliveryBackoff/time.Second) {
			return store.MaxDeliveryBackoff
		}
		return time.Duration(n) * time.Second
	}
	if deadline, err := http.ParseTime(header); err == nil && deadline.After(now) {
		return min(deadline.Sub(now), store.MaxDeliveryBackoff)
	}
	return 0
}
