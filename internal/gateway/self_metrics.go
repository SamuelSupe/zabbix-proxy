package gateway

import (
	"context"
	"github.com/GuanceCloud/cliutils/point"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/store"
)

func (g *Gateway) collectMetrics(ctx context.Context) (map[string]int64, error) {
	m, err := g.Store.Status(ctx)
	if err != nil {
		m = map[string]int64{"storage_available": 0}
	} else {
		m["storage_available"] = 1
		for _, prefix := range []string{"outbox_", "failed_"} {
			m[prefix+"dataway"] = m[prefix+"metric"] + m[prefix+"logging"] + m[prefix+"keyevent"] + m[prefix+"object"]
		}
	}
	m["config_sync_error"] = 0
	if g.syncError.Load() {
		m["config_sync_error"] = 1
	}
	fwd := g.ForwardStatus()
	m["forward_enabled"] = 0
	if fwd.Enabled {
		m["forward_enabled"] = 1
	}
	m["forward_queued"] = fwd.Queued
	m["forward_sent_total"] = fwd.Sent
	m["forward_rejected_total"] = fwd.Rejected
	m["forward_dropped_total"] = fwd.Dropped
	m["forward_failed_total"] = fwd.Failed
	m["forward_errors_total"] = fwd.Errors
	m["forward_heartbeats_sent_total"] = fwd.HeartbeatsSent
	for name, t := range map[string]*traffic{"agent_connections": &g.ops.agent, "stream_requests": &g.ops.stream, "admin_requests": &g.ops.admin} {
		m[name+"_total"] = t.total.Load()
		m[name+"_active"] = t.active.Load()
		m[name+"_rejected_total"] = t.rejected.Load()
	}
	for prefix, t := range map[string]*traffic{"admin": &g.ops.admin, "stream": &g.ops.stream} {
		m[prefix+"_open_connections"] = t.connections.Load()
		m[prefix+"_socket_rejections_total"] = t.socketRejects.Load()
		m[prefix+"_request_duration_microseconds_total"] = t.micros.Load()
	}
	m["stream_queue_full_total"] = g.ops.queueFull.Load()
	m["stream_invalid_total"] = g.ops.invalid.Load()
	m["stream_unauthorized_total"] = g.ops.unauthorized.Load()
	m["stream_values_accepted_total"] = g.ops.accepted.Load()
	m["queue_write_errors_total"] = g.ops.queueErrors.Load()
	g.sender.AddTargetMetrics(m)
	targets := g.sender.Configuration()
	for name, enabled := range map[string]bool{"dataway": !targets.Disabled, "prometheus": targets.Prometheus.Enabled, "zabbix_server": targets.ZabbixServer.Enabled} {
		key := name + "_delivery_enabled"
		m[key] = 0
		if enabled {
			m[key] = 1
		}
	}
	m["forwarded_points_total"] = g.sender.Forwarded.Load()
	m["delivery_requests_total"] = g.sender.DeliveryRequests.Load()
	m["delivery_duration_microseconds_total"] = g.sender.DeliveryMicros.Load()
	m["last_delivery_timestamp_seconds"] = g.sender.LastDelivery.Load()
	m["delivery_errors_total"] = g.sender.DeliveryErrors.Load()
	m["delivery_auth_errors_total"] = g.sender.AuthErrors.Load()
	m["delivery_throttled_total"] = g.sender.Throttled.Load()
	m["delivery_server_errors_total"] = g.sender.ServerErrors.Load()
	m["log_report_errors_total"] = g.ops.logErrors.Load()
	m["self_report_errors_total"] = g.ops.selfErrors.Load()
	m["queue_capacity"] = int64(g.Config.MaxPending)
	m["http_concurrency_limit"] = int64(g.ops.active.HTTPWorkers)
	m["agent_concurrency_limit"] = int64(g.ops.active.AgentWorkers)
	m["process_goroutines"] = int64(runtime.NumGoroutine())
	m["host_cpu_count"] = int64(runtime.NumCPU())
	var fs syscall.Statfs_t
	if syscall.Statfs(g.Config.StateDir, &fs) == nil {
		m["state_disk_available_bytes"] = int64(fs.Bavail) * int64(fs.Bsize)
		m["state_disk_total_bytes"] = int64(fs.Blocks) * int64(fs.Bsize)
	}
	if b, e := os.ReadFile("/proc/meminfo"); e == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) != 3 {
				continue
			}
			for key, name := range map[string]string{"MemTotal:": "host_memory_total_bytes", "MemAvailable:": "host_memory_available_bytes"} {
				if f[0] == key {
					if n, e := strconv.ParseInt(f[1], 10, 64); e == nil {
						m[name] = n * 1024
					}
				}
			}
		}
	}
	if b, e := os.ReadFile("/proc/stat"); e == nil {
		f := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
		if len(f) >= 9 && f[0] == "cpu" {
			for i, name := range []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"} {
				if n, e := strconv.ParseInt(f[i+1], 10, 64); e == nil {
					m["host_cpu_"+name+"_ticks_total"] = n
				}
			}
		}
	}
	if b, e := os.ReadFile("/proc/self/statm"); e == nil {
		f := strings.Fields(string(b))
		if len(f) >= 2 {
			if n, e := strconv.ParseInt(f[1], 10, 64); e == nil {
				m["process_resident_bytes"] = n * int64(os.Getpagesize())
			}
		}
	}
	return m, nil
}
func selfTags() point.KVs {
	host, _ := os.Hostname()
	return point.NewTags(map[string]string{"host": host, "zabbix_proxy": "true", "service": "zabbix_proxy"})
}
func (g *Gateway) queueSelfMetrics(ctx context.Context) error {
	m, err := g.collectMetrics(ctx)
	if err != nil {
		return err
	}
	kv := selfTags()
	for k, v := range m {
		kv = kv.Add(k, v)
	}
	out, err := engine.EncodeOutput("metric", "zabbix_proxy", kv, time.Now().UnixNano())
	if err != nil {
		return err
	}
	return g.Store.QueueOutputs(ctx, []store.Output{out})
}
