package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"zabbix-proxy/internal/config"
)

type listenerSettings struct {
	Agent        string `json:"agent"`
	Admin        string `json:"admin"`
	Stream       string `json:"stream"`
	AgentWorkers int    `json:"agent_workers"`
	HTTPWorkers  int    `json:"http_workers"`
	Token        string `json:"stream_token,omitempty"`
	ReportLogs   bool   `json:"report_logs"`
	Report       bool   `json:"report"`
}
type traffic struct{ total, active, rejected, connections, socketRejects, micros atomic.Int64 }

// Limit idle and slow-header sockets before a request reaches the handler.
func (t *traffic) connectionLimit(workers int) func(net.Conn, http.ConnState) {
	limit := int64(max(64, workers*4))
	return func(conn net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			if t.connections.Add(1) > limit {
				t.socketRejects.Add(1)
				conn.Close()
			}
		case http.StateHijacked, http.StateClosed:
			t.connections.Add(-1)
		}
	}
}

type operations struct {
	active                                                              listenerSettings
	standalone                                                          bool
	report, reportLogs                                                  atomic.Bool
	logCursor                                                           atomic.Uint64
	logErrors                                                           atomic.Int64
	logMu                                                               sync.Mutex
	admin, stream, agent                                                traffic
	invalid, unauthorized, accepted, queueFull, queueErrors, selfErrors atomic.Int64
}

func (g *Gateway) loadOperations() (listenerSettings, error) {
	opts := listenerSettings{Agent: g.Config.Listen, Admin: g.Config.Admin, AgentWorkers: g.Config.Workers, HTTPWorkers: 32}
	b, err := config.ReadRegularFile(filepath.Join(g.consoleDir(), "listeners.json"), 8192)
	if errors.Is(err, os.ErrNotExist) {
		return opts, nil
	}
	if err != nil {
		return opts, err
	}
	if err = json.Unmarshal(b, &opts); err != nil {
		return opts, err
	}
	return opts, opts.validate()
}
func (o listenerSettings) validate() error {
	if o.AgentWorkers < 1 || o.AgentWorkers > 1024 || o.HTTPWorkers < 1 || o.HTTPWorkers > 256 {
		return fmt.Errorf("Agent 并发范围 1–1024，HTTP 并发范围 1–256")
	}
	used := map[int][]net.IP{}
	for i, address := range []string{o.Agent, o.Admin, o.Stream} {
		if i == 2 && address == "" {
			continue
		}
		host, port, err := net.SplitHostPort(address)
		n, e := strconv.Atoi(port)
		if err != nil || e != nil || n < 1 || n > 65535 || host != "" && net.ParseIP(host) == nil {
			return fmt.Errorf("请输入 IP:端口，端口范围 1–65535")
		}
		ip := net.ParseIP(host)
		for _, other := range used[n] {
			if ip == nil || ip.IsUnspecified() || other == nil || other.IsUnspecified() || ip.Equal(other) {
				return fmt.Errorf("监听地址重复")
			}
		}
		used[n] = append(used[n], ip)
	}
	return nil
}
func (g *Gateway) serveBounded(t *traffic, slots chan struct{}, next http.Handler, w http.ResponseWriter, r *http.Request) {
	t.total.Add(1)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		t.rejected.Add(1)
		w.Header().Set("Retry-After", "1")
		http.Error(w, "busy", 503)
		return
	}
	t.active.Add(1)
	defer t.active.Add(-1)
	started := time.Now()
	defer func() { t.micros.Add(time.Since(started).Microseconds()) }()
	next.ServeHTTP(w, r)
}
func (g *Gateway) operationsAPI(w http.ResponseWriter, r *http.Request) {
	g.consoleMu.Lock()
	defer g.consoleMu.Unlock()
	saved, err := g.loadOperations()
	if err != nil {
		consoleError(w, 500, err)
		return
	}
	if r.Method == "PUT" {
		var next listenerSettings
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&next); err != nil {
			consoleError(w, 400, err)
			return
		}
		if err = checkListenerChange(g.ops.active, next); err != nil {
			consoleError(w, 400, err)
			return
		}
		if !g.ops.standalone && (next.Agent != saved.Agent || next.AgentWorkers != saved.AgentWorkers) {
			consoleError(w, 400, fmt.Errorf("集群 Agent 监听由节点配置管理"))
			return
		}
		if next.ReportLogs && !g.ops.standalone {
			consoleError(w, 400, fmt.Errorf("持续日志上报仅适用于独立 Proxy"))
			return
		}
		next.Token = saved.Token
		if next.Stream != "" && next.Token == "" {
			next.Token = rand.Text()
		}
		b, _ := json.Marshal(next)
		if err = consoleAtomic(filepath.Join(g.consoleDir(), "listeners.json"), b, 0600); err != nil {
			consoleError(w, 500, err)
			return
		}
		g.ops.logMu.Lock()
		if !saved.ReportLogs && next.ReportLogs {
			proxyLogs.Lock()
			g.ops.logCursor.Store(proxyLogs.sequence)
			proxyLogs.Unlock()
		}
		g.ops.reportLogs.Store(next.ReportLogs)
		g.ops.logMu.Unlock()
		g.ops.report.Store(next.Report)
		saved = next
	} else if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	active := g.ops.active
	active.Report = g.ops.report.Load()
	active.ReportLogs = g.ops.reportLogs.Load()
	consoleJSON(w, 200, map[string]any{"settings": saved, "restart_required": saved != active, "standalone": g.ops.standalone})
}
func (g *Gateway) reportMetrics(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.ops.logMu.Lock()
			if g.ops.reportLogs.Load() && !g.sender.Configuration().Disabled {
				_, end, err := g.queueRecentLogs(ctx, g.ops.logCursor.Load())
				if err != nil {
					g.ops.logErrors.Add(1)
				} else {
					g.ops.logCursor.Store(end)
				}
			}
			g.ops.logMu.Unlock()
			if g.ops.report.Load() {
				if err := g.queueSelfMetrics(ctx); err != nil {
					g.ops.selfErrors.Add(1)
				}
			}
		}
	}
}

// Probe changed addresses before persisting them and again before shutdown.
// A wildcard may overlap our own socket. In that case only the interface
// can be probed while the current listener is still running.
func checkListenerChange(active, next listenerSettings) error {
	if err := next.validate(); err != nil {
		return err
	}
addresses:
	for _, a := range []string{next.Agent, next.Admin, next.Stream} {
		if a == "" {
			continue
		}
		host, port, _ := net.SplitHostPort(a)
		probe := a
		for _, old := range []string{active.Agent, active.Admin, active.Stream} {
			before, p, _ := net.SplitHostPort(old)
			if p != port {
				continue
			}
			if host == before || net.ParseIP(host).Equal(net.ParseIP(before)) {
				continue addresses
			}
			if host == "" || before == "" || net.ParseIP(host).IsUnspecified() || net.ParseIP(before).IsUnspecified() {
				probe = net.JoinHostPort(host, "0")
			}
		}
		ln, err := net.Listen("tcp", probe)
		if err != nil {
			return err
		}
		ln.Close()
	}
	return nil
}
