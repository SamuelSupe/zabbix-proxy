package gateway

import (
	"context"
	"fmt"
	"github.com/GuanceCloud/cliutils/point"
	"log/slog"
	"os"
	"sync"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/store"
)

// Keep a bounded process-local window. Only operational attributes are exported.
type logEntry struct {
	clock          int64
	level, message string
}
type recentLogs struct {
	sync.Mutex
	entries     [256]logEntry
	next, count int
	sequence    uint64
}

var proxyLogs recentLogs

type captureHandler struct{ slog.Handler }

func (h captureHandler) Handle(ctx context.Context, r slog.Record) error {
	msg := r.Message
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "category", "status", "duration", "host", "item", "revision", "attempt", "count", "delay", "bytes", "offset":
			msg += fmt.Sprintf(" %s=%v", a.Key, a.Value)
		}
		return true
	})
	if len(msg) > 2048 {
		msg = msg[:2048]
	}
	proxyLogs.Lock()
	proxyLogs.entries[proxyLogs.next] = logEntry{r.Time.UnixNano(), r.Level.String(), msg}
	proxyLogs.next = (proxyLogs.next + 1) % len(proxyLogs.entries)
	proxyLogs.sequence++
	proxyLogs.count = min(proxyLogs.count+1, len(proxyLogs.entries))
	proxyLogs.Unlock()
	return h.Handler.Handle(ctx, r)
}
func CaptureProcessLogs() {
	slog.SetDefault(slog.New(captureHandler{slog.NewTextHandler(os.Stderr, nil)}))
	slog.Info("Zabbix proxy starting")
}
func (g *Gateway) uploadLogs(ctx context.Context) (int, error) {
	if g.sender.Configuration().Disabled {
		return 0, fmt.Errorf("请先启用 Dataway 日志转发目标")
	}
	n, _, err := g.queueRecentLogs(ctx, 0)
	return n, err
}

// A cursor advances only after the log batch has been committed.
func (g *Gateway) queueRecentLogs(ctx context.Context, cursor uint64) (int, uint64, error) {
	proxyLogs.Lock()
	end := proxyLogs.sequence
	count := int(min(end-min(cursor, end), uint64(proxyLogs.count)))
	entries := make([]logEntry, count)
	for i := range entries {
		entries[i] = proxyLogs.entries[(proxyLogs.next-count+i+len(proxyLogs.entries))%len(proxyLogs.entries)]
	}
	proxyLogs.Unlock()
	rows := make([]store.Output, 0, len(entries))
	for _, entry := range entries {
		var tags point.KVs = selfTags()
		tags = tags.AddTag("status", entry.level).Add("message", entry.message)
		row, err := engine.EncodeOutput("logging", "zabbix_proxy", tags, entry.clock)
		if err != nil {
			return 0, cursor, err
		}
		rows = append(rows, row)
	}
	if err := g.Store.QueueOutputs(ctx, rows); err != nil {
		return 0, cursor, err
	}
	return len(rows), end, nil
}
