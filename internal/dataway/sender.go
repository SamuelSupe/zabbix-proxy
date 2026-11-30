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
	"math"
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
	changed chan struct{}
}

var gzipWriters = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func New(s *store.Store, c config.Dataway) *Sender {
	sender := &Sender{Store: s, Client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	sender.Configure(c)
	return sender
}

// Configure affects the next batch, including unacknowledged backlog. An in-flight
// request retains its original destination and may still be acknowledged there.
func (s *Sender) Configure(c config.Dataway) {
	if previous := s.target.Load(); previous != nil && previous.Dataway == c {
		return
	}
	if previous := s.target.Swap(&destination{c, make(chan struct{})}); previous != nil {
		close(previous.changed)
	}
}

func (s *Sender) Configuration() config.Dataway { return s.target.Load().Dataway }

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
func (s *Sender) Run(ctx context.Context, category string) (runErr error) {
	defer func() {
		// Cancellation can arrive inside a WAL operation as well as between
		// batches. An interrupted commit leaves its data queued for restart.
		if ctx.Err() != nil && errors.Is(runErr, ctx.Err()) {
			runErr = nil
		}
	}()
	current := s.target.Load()
	limit := current.Batch
	for {
		if ctx.Err() != nil {
			return nil
		}
		if next := s.target.Load(); next != current {
			current = next
			limit = current.Batch
		}
		batch, err := s.Store.Batch(ctx, category, limit)
		if err != nil {
			return err
		}
		if len(batch.IDs) == 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-current.changed:
				continue
			case <-time.After(time.Second):
				continue
			}
		}
		token, err := ReadToken(current.TokenFile)
		code, retry := 0, time.Duration(0)
		if err == nil {
			code, retry, err = s.send(ctx, current.Dataway, token, category, batch.Payload)
		}
		if err == nil {
			if err = s.Store.Delivered(ctx, batch.IDs); err != nil {
				return err
			}
			limit = current.Batch
			continue
		}
		reason := err.Error()
		slog.Warn("DataWay delivery deferred", "category", category, "status", code, "error", reason)
		// Isolate a rejected point before quarantining it; a batch error does not
		// establish that every other point in the request is invalid.
		if (code == 400 || code == 413 || code == 422) && len(batch.IDs) > 1 {
			limit = (len(batch.IDs) + 1) / 2
			continue
		}
		if code >= 400 && code < 500 && code != 401 && code != 403 && code != 408 && code != 429 {
			if err = s.Store.Fail(ctx, batch.IDs, reason); err != nil {
				return err
			}
			continue
		}
		if retry <= 0 {
			n := batch.Attempts
			if n > 8 {
				n = 8
			}
			retry = time.Duration(1<<n)*time.Second + time.Duration(rand.IntN(1000))*time.Millisecond
		}
		if code == 401 || code == 403 {
			retry = time.Minute
		}
		if err = s.Store.Retry(ctx, batch.IDs, retry, reason); err != nil {
			return err
		}
		// A destination/authentication failure pauses this category, including
		// unrelated streams; otherwise a backlog would hammer the same endpoint.
		select {
		case <-ctx.Done():
			return nil
		case <-current.changed:
			if err = s.Store.Retry(ctx, batch.IDs, 0, "DataWay configuration changed"); err != nil {
				return err
			}
		case <-time.After(retry):
		}

	}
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
	body := new(bytes.Buffer)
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
		if n > uint64(math.MaxInt64/int64(time.Second)) {
			return time.Duration(math.MaxInt64)
		}
		return time.Duration(n) * time.Second
	}
	if deadline, err := http.ParseTime(header); err == nil && deadline.After(now) {
		return deadline.Sub(now)
	}
	return 0
}
