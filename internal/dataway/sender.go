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

// TargetCounters counts acknowledged points and failed delivery attempts across
// all workers for one destination, including its retries.
type TargetCounters struct {
	Forwarded, Errors atomic.Int64
}

type Sender struct {
	datawayStats, prometheusStats, zabbixStats                     TargetCounters
	Forwarded, DeliveryErrors, AuthErrors, Throttled, ServerErrors atomic.Int64
	DeliveryRequests, DeliveryMicros, LastDelivery                 atomic.Int64

	Store  *store.Store
	Client *http.Client
	target atomic.Pointer[destination]
}

func (s *Sender) targetCounters(category string) *TargetCounters {
	switch category {
	case "prometheus":
		return &s.prometheusStats
	case "zabbix_server":
		return &s.zabbixStats
	default:
		return &s.datawayStats
	}
}

func (s *Sender) AddTargetMetrics(m map[string]int64) {
	for _, name := range []string{"dataway", "prometheus", "zabbix_server"} {
		c := s.targetCounters(name)
		m[name+"_forwarded_points_total"] = c.Forwarded.Load()
		m[name+"_delivery_errors_total"] = c.Errors.Load()
	}
}

type destination struct {
	config.Dataway
	changed      chan struct{}
	tokenMu      sync.Mutex
	token        string
	tokenChecked time.Time
}

const batchProbeRounds = 32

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
		if !previous.refreshTokenChanged() {
			return
		}
	}
	if previous := s.target.Swap(&destination{Dataway: c, changed: make(chan struct{})}); previous != nil {
		close(previous.changed)
	}
}

func (d *destination) refreshTokenChanged() bool {
	d.tokenMu.Lock()
	old := d.token
	d.token = ""
	d.tokenChecked = time.Time{}
	d.tokenMu.Unlock()
	if d.TokenFile == "" {
		return false
	}
	fresh, err := ReadToken(d.TokenFile)
	if err != nil {
		return false
	}
	return fresh != old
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
	counters := s.targetCounters(category)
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
		enabled := !current.Disabled
		switch category {
		case "prometheus":
			enabled = current.Prometheus.Enabled
		case "zabbix_server":
			enabled = current.ZabbixServer.Enabled
		}
		if !enabled {
			select {
			case <-ctx.Done():
				return nil
			case <-current.changed:
				continue
			}
		}
		ready := s.Store.DeliveryChanged(category)
		requested := limit
		probe := successes >= batchProbeRounds && limit == maxBatch && maxBatch < current.Batch
		if probe {
			requested += min(current.Batch-requested, max(1, maxBatch/8))
		}
		batch, err := s.Store.Batch(ctx, category, requested)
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
		full := len(batch.IDs) == requested
		batches := []store.Batch{batch}
		batch.Payload = nil
		// Keyevents keep a single request in flight so problem/recovery streams
		// retain their delivery order. Bulk categories pipeline disjoint batches.
		if category != "keyevent" && category != "prometheus" && category != "zabbix_server" && !probe && full && limit > 1 {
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
		var ackIDs []int64
		// A canceled retry or quarantine must not skip a sibling's confirmed ACK.
		for _, response := range responses {
			if response.err == nil {
				if ackIDs == nil {
					ackIDs = response.batch.IDs
				} else {
					ackIDs = append(ackIDs, response.batch.IDs...)
				}
				delivered++
			}
		}
		if len(ackIDs) > 0 {
			ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			ackErr = s.Store.Delivered(ackCtx, ackIDs)
			cancel()
			if ackErr == nil {
				s.Forwarded.Add(int64(len(ackIDs)))
				counters.Forwarded.Add(int64(len(ackIDs)))
				s.LastDelivery.Store(time.Now().Unix())
			}
			if ackErr != nil {
				return ackErr
			}
		}
		type retryGroup struct {
			delay  time.Duration
			reason string
			ids    []int64
		}
		var retries []retryGroup
		jitter := time.Duration(-1)
		rejected := false
		for _, response := range responses {
			if response.err == nil {
				continue
			}
			batch, code, retry, err := response.batch, response.status, response.retry, response.err
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				continue
			}
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				current.invalidateToken()
			}
			s.DeliveryErrors.Add(1)
			counters.Errors.Add(1)
			switch {
			case code == 401 || code == 403:
				s.AuthErrors.Add(1)
			case code == 429:
				s.Throttled.Add(1)
			case code >= 500:
				s.ServerErrors.Add(1)
			}
			reason := err.Error()
			slog.Warn("destination delivery deferred", "category", category, "status", code, "error", reason)
			if code == 400 || code == 413 || code == 422 {
				rejected = rejected || code == 400 || code == 422 || code == 413 && len(batch.IDs) == 1
				if len(batch.IDs) > 1 {
					if code == 413 && probe && len(batch.IDs) > maxBatch {
						// Retry at the ceiling that passed the clean rounds.
						continue
					}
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
				if jitter < 0 {
					jitter = time.Duration(rand.IntN(1000)) * time.Millisecond
				}
				retry = time.Duration(1<<n)*time.Second + jitter
			}
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				retry = time.Minute
			}
			// At most two responses share this round. Only matching retries can
			// use the same WAL update without changing their backoff or reason.
			if len(retries) > 0 && retries[0].delay == retry && retries[0].reason == reason {
				retries[0].ids = append(retries[0].ids, batch.IDs...)
			} else {
				retries = append(retries, retryGroup{retry, reason, batch.IDs})
			}
			pause = max(pause, retry)
		}
		for _, group := range retries {
			if err := s.Store.Retry(ctx, group.ids, group.delay, group.reason); err != nil {
				return err
			}
		}
		if delivered == len(responses) {
			switch {
			case probe:
				if full {
					maxBatch, limit = requested, requested
				}
				successes = 0
			case full && limit == maxBatch && maxBatch < current.Batch:
				successes++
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
	if category == "prometheus" || category == "zabbix_server" {
		batch := batches[0]
		started := time.Now()
		s.DeliveryRequests.Add(1)
		code, retry, err := s.sendMetrics(ctx, target.Dataway, category, batch.Payload)
		s.DeliveryMicros.Add(time.Since(started).Microseconds())
		batch.Payload = nil
		return []deliveryResponse{{batch: batch, status: code, retry: retry, err: err}}
	}
	token, tokenErr := target.readToken()
	send := func(batch *store.Batch) deliveryResponse {
		var body []byte
		err := tokenErr
		if err == nil {
			body, err = gzipBody(batch.Payload)
		}
		batch.Payload = nil
		response := deliveryResponse{batch: *batch, err: err}
		if err == nil {
			started := time.Now()
			s.DeliveryRequests.Add(1)
			response.status, response.retry, response.err = s.sendCompressed(ctx, target.Dataway, token, category, body)
			s.DeliveryMicros.Add(time.Since(started).Microseconds())
		}
		return response
	}
	if len(batches) == 1 {
		return []deliveryResponse{send(&batches[0])}
	}
	next := make(chan deliveryResponse, 1)
	go func() { next <- send(&batches[1]) }()
	return []deliveryResponse{send(&batches[0]), <-next}
}

func (s *Sender) Send(ctx context.Context, category string, payload []byte) (int, time.Duration, error) {
	c := s.Configuration()
	token, err := ReadToken(c.TokenFile)
	if err != nil {
		return 0, 0, err
	}
	return s.send(ctx, c, token, category, payload)
}

func gzipBody(payload []byte) ([]byte, error) {
	var body bytes.Buffer
	writer := gzipWriters.Get().(*gzip.Writer)
	writer.Reset(&body)
	defer func() {
		writer.Reset(io.Discard)
		gzipWriters.Put(writer)
	}()
	if _, err := writer.Write(payload); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

func sanitizeTransportError(err error, token string) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
		if escaped := url.QueryEscape(token); escaped != token {
			msg = strings.ReplaceAll(msg, escaped, "[redacted]")
		}
	}
	return msg
}

func (s *Sender) send(ctx context.Context, c config.Dataway, token, category string, payload []byte) (int, time.Duration, error) {
	body, err := gzipBody(payload)
	if err != nil {
		return 0, 0, err
	}
	return s.sendCompressed(ctx, c, token, category, body)
}

func (s *Sender) sendCompressed(ctx context.Context, c config.Dataway, token, category string, body []byte) (int, time.Duration, error) {
	if category != "metric" && category != "keyevent" && category != "logging" && category != "object" {
		return 0, 0, fmt.Errorf("invalid category")
	}
	u, e := url.Parse(strings.TrimRight(c.URL, "/") + "/v1/write/" + category)
	if e != nil {
		return 0, 0, fmt.Errorf("invalid DataWay URL")
	}
	q := u.Query()
	q.Set("token", token)
	u.RawQuery = q.Encode()
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), bytes.NewReader(body))
	if e != nil {
		return 0, 0, fmt.Errorf("invalid DataWay request")
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/protobuf; proto=com.guance.Point")
	req.Header.Set("User-Agent", "zabbix-proxy/1.0")
	resp, e := s.Client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		return 0, 0, fmt.Errorf("DataWay transport failure: %s", sanitizeTransportError(e, token))
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil && ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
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
