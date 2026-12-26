package gateway

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/wire"
)

const (
	maxForwardAttempts   = 4
	maxForwardBackoff    = 30 * time.Second
	maxForwardQueueBytes = 32 << 20
	maxForwardBatchBytes = 4 << 20
	forwardHostIdleTTL   = 10 * time.Minute
)

type ForwardStatus struct {
	Enabled              bool   `json:"enabled"`
	Address              string `json:"address,omitempty"`
	TLSMode              string `json:"tls_mode,omitempty"`
	ForwardHeartbeat     bool   `json:"forward_heartbeat"`
	Queued               int64  `json:"queued"`
	Sent                 int64  `json:"sent"`
	Rejected             int64  `json:"rejected"`
	Dropped              int64  `json:"dropped"`
	Failed               int64  `json:"failed"`
	Errors               int64  `json:"errors"`
	HeartbeatsSent       int64  `json:"heartbeats_sent"`
	HeartbeatUnsupported bool   `json:"heartbeat_unsupported,omitempty"`
	LastSuccess          string `json:"last_success,omitempty"`
	LastError            string `json:"last_error,omitempty"`
}

type ForwardProbeResult struct {
	Reachable bool   `json:"reachable"`
	Address   string `json:"address"`
	TLSMode   string `json:"tls_mode"`
	Host      string `json:"host,omitempty"`
	Response  string `json:"response,omitempty"`
	Info      string `json:"info,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
}

// forwardAgentValue intentionally omits itemid so Zabbix 6.0, 7.0 and 7.4 Server
// all resolve the item by (host, key) using the host's unexpanded OriginalKey.
type forwardAgentValue struct {
	ID          uint64  `json:"id"`
	Host        string  `json:"host"`
	Key         string  `json:"key"`
	Value       *string `json:"value,omitempty"`
	Clock       int64   `json:"clock"`
	NS          int64   `json:"ns"`
	State       int     `json:"state,omitempty"`
	LastLogSize *uint64 `json:"lastlogsize,omitempty"`
	Mtime       *int64  `json:"mtime,omitempty"`
	Timestamp   int64   `json:"timestamp,omitempty"`
	Source      string  `json:"source,omitempty"`
	Severity    int     `json:"severity,omitempty"`
	EventID     int64   `json:"eventid,omitempty"`

	estBytes int
}

func forwardValueBytes(v forwardAgentValue) int {
	n := 160 + len(v.Host) + len(v.Key) + len(v.Source)
	if v.Value != nil {
		n += len(*v.Value)
	}
	return n
}

func forwardBatchBytes(batch []forwardAgentValue) int {
	total := 0
	for i := range batch {
		b := batch[i].estBytes
		if b <= 0 {
			b = forwardValueBytes(batch[i])
		}
		total += b
	}
	return total
}

type forwardAgentDataRequest struct {
	Request string              `json:"request"`
	Host    string              `json:"host"`
	Session string              `json:"session"`
	Data    []forwardAgentValue `json:"data"`
	Clock   int64               `json:"clock"`
	NS      int64               `json:"ns"`
}

type forwardHeartbeatRequest struct {
	Request   string `json:"request"`
	Host      string `json:"host"`
	Heartbeat int    `json:"heartbeat_freq,omitempty"`
}

type forwardServerResponse struct {
	Response string `json:"response"`
	Info     string `json:"info"`
}

type forwardHostQueue struct {
	session       string
	nextID        uint64
	items         []forwardAgentValue
	retryBatch    []forwardAgentValue
	retryAttempts int
	nextAttempt   time.Time
	lastActivity  time.Time
}

type forwardWork struct {
	generation uint64
	cfg        config.ZabbixForward
	host       string
	session    string
	batch      []forwardAgentValue
	attempts   int
	heartbeat  bool
	freq       int
}

type zabbixForwarder struct {
	g             *Gateway
	enabled       atomic.Bool
	notify        chan struct{}
	maxQueueBytes int
	maxBatchBytes int
	idleTTL       time.Duration

	mu                   sync.Mutex
	cfg                  *config.ZabbixForward
	allowedHosts         map[string]struct{}
	generation           uint64
	queues               map[string]*forwardHostQueue
	order                []string
	inOrder              map[string]bool
	queuedItems          int
	queuedBytes          int
	lastPrune            time.Time
	heartbeats           map[string]int
	inFlight             map[string]bool
	activeWorkers        int
	heartbeatUnsupported bool
	heartbeatLogged      bool

	sent           int64
	rejected       int64
	dropped        int64
	failed         int64
	errors         int64
	heartbeatsSent int64
	lastSuccess    time.Time
	lastError      string
	lastWarn       time.Time
}

func newZabbixForwarder(g *Gateway, initial *config.ZabbixForward) *zabbixForwarder {
	f := &zabbixForwarder{
		g:          g,
		notify:     make(chan struct{}, 1),
		queues:     map[string]*forwardHostQueue{},
		inOrder:    map[string]bool{},
		heartbeats: map[string]int{},
		inFlight:   map[string]bool{},
	}
	f.Configure(initial)
	return f
}

func (f *zabbixForwarder) queueByteLimit() int {
	if f != nil && f.maxQueueBytes > 0 {
		return f.maxQueueBytes
	}
	return maxForwardQueueBytes
}

func (f *zabbixForwarder) batchByteLimit() int {
	limit := maxForwardBatchBytes
	if f != nil && f.maxBatchBytes > 0 {
		limit = f.maxBatchBytes
	}
	if f != nil && f.g != nil && f.g.Config != nil && f.g.Config.MaxFrame > 0 {
		half := f.g.Config.MaxFrame / 2
		if half >= 4096 && half < limit {
			limit = half
		}
	}
	return limit
}

func (f *zabbixForwarder) hostIdleTTL() time.Duration {
	if f != nil && f.idleTTL > 0 {
		return f.idleTTL
	}
	return forwardHostIdleTTL
}

func (f *zabbixForwarder) hostAllowedLocked(host string) bool {
	if len(f.allowedHosts) == 0 {
		return true
	}
	_, ok := f.allowedHosts[host]
	return ok
}

func (f *zabbixForwarder) signal() {
	select {
	case f.notify <- struct{}{}:
	default:
	}
}

func (f *zabbixForwarder) Enabled() bool {
	return f != nil && f.enabled.Load()
}

func (f *zabbixForwarder) Configuration() *config.ZabbixForward {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return config.CloneZabbixForward(f.cfg)
}

func (f *zabbixForwarder) Configure(next *config.ZabbixForward) {
	if f == nil {
		return
	}
	var cloned *config.ZabbixForward
	if next != nil {
		cloned = config.CloneZabbixForward(next)
		cloned.Normalize()
	}
	f.mu.Lock()
	prev := f.cfg
	sameTarget := prev != nil && cloned != nil &&
		prev.Enabled == cloned.Enabled &&
		prev.Address == cloned.Address &&
		prev.TLSMode == cloned.TLSMode &&
		prev.PSKIdentity == cloned.PSKIdentity &&
		prev.PSKFile == cloned.PSKFile
	f.cfg = cloned
	if cloned != nil && len(cloned.Hosts) > 0 {
		f.allowedHosts = make(map[string]struct{}, len(cloned.Hosts))
		for _, host := range cloned.Hosts {
			f.allowedHosts[host] = struct{}{}
		}
	} else {
		f.allowedHosts = nil
	}
	active := cloned != nil && cloned.Enabled
	f.enabled.Store(active)
	if !active {
		f.generation++
		clear(f.queues)
		f.order = nil
		clear(f.inOrder)
		clear(f.heartbeats)
		f.queuedItems = 0
		f.queuedBytes = 0
		f.heartbeatUnsupported = false
		f.heartbeatLogged = false
	} else {
		if !config.Active(cloned.ForwardHeartbeat) {
			clear(f.heartbeats)
		}
		if len(f.allowedHosts) > 0 {
			for host, hq := range f.queues {
				if f.hostAllowedLocked(host) {
					continue
				}
				f.dropHostQueueLocked(host, hq)
			}
			for host := range f.heartbeats {
				if !f.hostAllowedLocked(host) {
					delete(f.heartbeats, host)
				}
			}
			f.compactOrderLocked()
		}
		if !sameTarget {
			f.generation++
			f.heartbeatUnsupported = false
			f.heartbeatLogged = false
			for _, hq := range f.queues {
				hq.nextAttempt = time.Time{}
				hq.retryAttempts = 0
			}
		}
		needItems := 0
		if cloned.MaxQueue > 0 && f.queuedItems > cloned.MaxQueue {
			needItems = f.queuedItems - cloned.MaxQueue
		}
		needBytes := 0
		if limit := f.queueByteLimit(); f.queuedBytes > limit {
			needBytes = f.queuedBytes - limit
		}
		if needItems > 0 || needBytes > 0 {
			f.evictOldestLocked(needItems, needBytes)
		}
	}
	f.mu.Unlock()
	f.signal()
}

func (f *zabbixForwarder) dropHostQueueLocked(host string, hq *forwardHostQueue) {
	if hq != nil {
		if len(hq.retryBatch) > 0 {
			f.queuedItems -= len(hq.retryBatch)
			f.queuedBytes -= forwardBatchBytes(hq.retryBatch)
			f.dropped += int64(len(hq.retryBatch))
			hq.retryBatch = nil
		}
		if len(hq.items) > 0 {
			f.queuedItems -= len(hq.items)
			f.queuedBytes -= forwardBatchBytes(hq.items)
			f.dropped += int64(len(hq.items))
			hq.items = nil
		}
	}
	delete(f.queues, host)
	delete(f.inOrder, host)
}

func (f *zabbixForwarder) EnabledForHost(host string) bool {
	if !f.Enabled() || host == "" {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfg == nil || !f.cfg.Enabled {
		return false
	}
	return f.hostAllowedLocked(host)
}

func (f *zabbixForwarder) EnqueueData(host string, entry *agentHost, values []wire.Value) {
	if !f.Enabled() || len(values) == 0 || entry == nil {
		return
	}
	items := entry.forwardItemIndex()
	converted := make([]forwardAgentValue, 0, len(values))
	for _, v := range values {
		meta, ok := items[v.ItemID]
		if !ok || meta.skip || meta.key == "" {
			continue
		}
		var valCopy *string
		if v.Value != nil {
			s := *v.Value
			valCopy = &s
		}
		var logSize *uint64
		if v.LastLogSize != nil {
			n := *v.LastLogSize
			logSize = &n
		}
		var mtime *int64
		if v.Mtime != nil {
			n := *v.Mtime
			mtime = &n
		}
		fv := forwardAgentValue{
			Host:        host,
			Key:         meta.key,
			Value:       valCopy,
			Clock:       v.Clock,
			NS:          v.NS,
			State:       v.State,
			LastLogSize: logSize,
			Mtime:       mtime,
			Timestamp:   v.Timestamp,
			Source:      v.Source,
			Severity:    v.Severity,
			EventID:     v.EventID,
		}
		fv.estBytes = forwardValueBytes(fv)
		converted = append(converted, fv)
	}
	if len(converted) == 0 {
		return
	}
	f.mu.Lock()
	if f.cfg == nil || !f.cfg.Enabled {
		f.mu.Unlock()
		return
	}
	if !f.hostAllowedLocked(host) {
		f.mu.Unlock()
		return
	}
	maxQueue := f.cfg.MaxQueue
	if maxQueue <= 0 {
		maxQueue = 10000
	}
	byteLimit := f.queueByteLimit()
	if len(converted) > maxQueue {
		excess := len(converted) - maxQueue
		converted = converted[excess:]
		f.dropped += int64(excess)
	}
	// Filter any individual item larger than the entire byte budget, then trim
	// oldest items if the incoming slice alone exceeds byteLimit.
	kept := converted[:0]
	addedBytes := 0
	for i := range converted {
		if converted[i].estBytes > byteLimit {
			f.dropped++
			continue
		}
		kept = append(kept, converted[i])
		addedBytes += converted[i].estBytes
	}
	converted = kept
	for len(converted) > 0 && addedBytes > byteLimit {
		addedBytes -= converted[0].estBytes
		converted = converted[1:]
		f.dropped++
	}
	if len(converted) == 0 {
		f.mu.Unlock()
		return
	}
	needItems := max(0, f.queuedItems+len(converted)-maxQueue)
	needBytes := max(0, f.queuedBytes+addedBytes-byteLimit)
	if needItems > 0 || needBytes > 0 {
		f.evictOldestLocked(needItems, needBytes)
	}
	now := time.Now()
	hq := f.queues[host]
	if hq == nil {
		hq = &forwardHostQueue{session: newForwardSession()}
		f.queues[host] = hq
	}
	hq.lastActivity = now
	for i := range converted {
		hq.nextID++
		converted[i].ID = hq.nextID
	}
	hq.items = append(hq.items, converted...)
	f.queuedItems += len(converted)
	f.queuedBytes += addedBytes
	f.enqueueHostOrderLocked(host)
	f.mu.Unlock()
	f.signal()
}

func (f *zabbixForwarder) EnqueueHeartbeat(host string, freq int) {
	if !f.Enabled() || host == "" {
		return
	}
	f.mu.Lock()
	if f.cfg == nil || !f.cfg.Enabled || !config.Active(f.cfg.ForwardHeartbeat) || f.heartbeatUnsupported {
		f.mu.Unlock()
		return
	}
	if !f.hostAllowedLocked(host) {
		f.mu.Unlock()
		return
	}
	f.heartbeats[host] = freq
	f.mu.Unlock()
	f.signal()
}

func (f *zabbixForwarder) enqueueHostOrderLocked(host string) {
	if !f.inOrder[host] {
		f.order = append(f.order, host)
		f.inOrder[host] = true
	}
}

func (f *zabbixForwarder) evictOldestLocked(needItems, needBytes int) {
	for (needItems > 0 || needBytes > 0) && len(f.order) > 0 {
		evictedAny := false
		for i := 0; i < len(f.order) && (needItems > 0 || needBytes > 0); i++ {
			host := f.order[i]
			hq := f.queues[host]
			if hq == nil {
				continue
			}
			if len(hq.retryBatch) > 0 {
				drop, bytes := evictPrefixCount(hq.retryBatch, needItems, needBytes)
				if drop > 0 {
					clear(hq.retryBatch[:drop])
					hq.retryBatch = hq.retryBatch[drop:]
					if len(hq.retryBatch) == 0 {
						hq.retryBatch = nil
						hq.retryAttempts = 0
						hq.nextAttempt = time.Time{}
					}
					f.queuedItems -= drop
					f.queuedBytes -= bytes
					f.dropped += int64(drop)
					needItems = max(0, needItems-drop)
					needBytes = max(0, needBytes-bytes)
					evictedAny = true
				}
			}
			if (needItems > 0 || needBytes > 0) && len(hq.items) > 0 {
				drop, bytes := evictPrefixCount(hq.items, needItems, needBytes)
				if drop > 0 {
					clear(hq.items[:drop])
					hq.items = hq.items[drop:]
					if len(hq.items) == 0 {
						hq.items = nil
					}
					f.queuedItems -= drop
					f.queuedBytes -= bytes
					f.dropped += int64(drop)
					needItems = max(0, needItems-drop)
					needBytes = max(0, needBytes-bytes)
					evictedAny = true
				}
			}
		}
		if !evictedAny {
			break
		}
		f.compactOrderLocked()
	}
	if f.queuedItems <= 0 {
		f.queuedItems = 0
		f.queuedBytes = 0
	} else if f.queuedBytes < 0 {
		f.queuedBytes = 0
	}
}

func evictPrefixCount(items []forwardAgentValue, needItems, needBytes int) (drop, bytes int) {
	for drop < len(items) && (drop < needItems || bytes < needBytes) {
		b := items[drop].estBytes
		if b <= 0 {
			b = forwardValueBytes(items[drop])
		}
		bytes += b
		drop++
	}
	return drop, bytes
}

func (f *zabbixForwarder) compactOrderLocked() {
	kept := f.order[:0]
	for _, host := range f.order {
		hq := f.queues[host]
		if hq != nil && (len(hq.items) > 0 || len(hq.retryBatch) > 0) {
			kept = append(kept, host)
		} else {
			delete(f.inOrder, host)
		}
	}
	f.order = kept
}

func (f *zabbixForwarder) pruneIdleQueuesLocked(now time.Time) {
	ttl := f.hostIdleTTL()
	if now.Sub(f.lastPrune) < min(30*time.Second, ttl) && len(f.queues) <= len(f.order)+64 {
		return
	}
	f.lastPrune = now
	for host, hq := range f.queues {
		if f.inFlight[host] || len(hq.items) > 0 || len(hq.retryBatch) > 0 {
			continue
		}
		if !hq.lastActivity.IsZero() && now.Sub(hq.lastActivity) >= ttl {
			delete(f.queues, host)
			delete(f.inOrder, host)
		}
	}
}

func (f *zabbixForwarder) Status() ForwardStatus {
	if f == nil {
		return ForwardStatus{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st := ForwardStatus{
		Queued:               int64(f.queuedItems),
		Sent:                 f.sent,
		Rejected:             f.rejected,
		Dropped:              f.dropped,
		Failed:               f.failed,
		Errors:               f.errors,
		HeartbeatsSent:       f.heartbeatsSent,
		HeartbeatUnsupported: f.heartbeatUnsupported,
		LastError:            f.lastError,
	}
	if f.cfg != nil {
		st.Enabled = f.cfg.Enabled
		st.Address = f.cfg.Address
		st.TLSMode = f.cfg.TLSMode
		st.ForwardHeartbeat = config.Active(f.cfg.ForwardHeartbeat)
	}
	if !f.lastSuccess.IsZero() {
		st.LastSuccess = f.lastSuccess.UTC().Format(time.RFC3339)
	}
	return st
}

func (f *zabbixForwarder) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		if ctx.Err() != nil {
			return nil
		}
		work, nextWake := f.claimWork(time.Now())
		if work != nil {
			wg.Add(1)
			go func(w forwardWork) {
				defer wg.Done()
				f.execute(ctx, w)
			}(*work)
			continue
		}
		var timer *time.Timer
		var due <-chan time.Time
		if !nextWake.IsZero() {
			wait := time.Until(nextWake)
			if wait < time.Millisecond {
				wait = time.Millisecond
			}
			timer = time.NewTimer(wait)
			due = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil
		case <-f.notify:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (f *zabbixForwarder) claimWork(now time.Time) (*forwardWork, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfg == nil || !f.cfg.Enabled {
		return nil, time.Time{}
	}
	f.pruneIdleQueuesLocked(now)
	workers := f.cfg.Workers
	if workers < 1 {
		workers = 1
	}
	if f.activeWorkers >= workers {
		return nil, time.Time{}
	}
	var earliest time.Time
	for i := 0; i < len(f.order); i++ {
		host := f.order[i]
		if !f.hostAllowedLocked(host) {
			f.dropHostQueueLocked(host, f.queues[host])
			continue
		}
		if f.inFlight[host] {
			continue
		}
		hq := f.queues[host]
		if hq == nil || (len(hq.retryBatch) == 0 && len(hq.items) == 0) {
			continue
		}
		if len(hq.retryBatch) > 0 {
			if now.Before(hq.nextAttempt) {
				if earliest.IsZero() || hq.nextAttempt.Before(earliest) {
					earliest = hq.nextAttempt
				}
				continue
			}
			batch := hq.retryBatch
			attempts := hq.retryAttempts
			hq.retryBatch = nil
			hq.retryAttempts = 0
			hq.nextAttempt = time.Time{}
			hq.lastActivity = now
			f.queuedItems -= len(batch)
			f.queuedBytes -= forwardBatchBytes(batch)
			if f.queuedBytes < 0 {
				f.queuedBytes = 0
			}
			f.inFlight[host] = true
			f.activeWorkers++
			f.rotateHostLocked(i)
			return &forwardWork{
				generation: f.generation,
				cfg:        *f.cfg,
				host:       host,
				session:    hq.session,
				batch:      batch,
				attempts:   attempts,
			}, time.Time{}
		}
		batchLimit := f.cfg.Batch
		if batchLimit < 1 {
			batchLimit = 250
		}
		maxBytes := f.batchByteLimit()
		n := 0
		takenBytes := 0
		for n < len(hq.items) && n < batchLimit {
			b := hq.items[n].estBytes
			if b <= 0 {
				b = forwardValueBytes(hq.items[n])
			}
			if n > 0 && takenBytes+b > maxBytes {
				break
			}
			takenBytes += b
			n++
		}
		batch := make([]forwardAgentValue, n)
		copy(batch, hq.items[:n])
		clear(hq.items[:n])
		if n == len(hq.items) {
			hq.items = nil
		} else {
			hq.items = hq.items[n:]
		}
		hq.lastActivity = now
		f.queuedItems -= n
		f.queuedBytes -= takenBytes
		if f.queuedBytes < 0 {
			f.queuedBytes = 0
		}
		f.inFlight[host] = true
		f.activeWorkers++
		f.rotateHostLocked(i)
		return &forwardWork{
			generation: f.generation,
			cfg:        *f.cfg,
			host:       host,
			session:    hq.session,
			batch:      batch,
			attempts:   0,
		}, time.Time{}
	}
	f.compactOrderLocked()
	if config.Active(f.cfg.ForwardHeartbeat) && !f.heartbeatUnsupported {
		for host, freq := range f.heartbeats {
			if !f.hostAllowedLocked(host) {
				delete(f.heartbeats, host)
				continue
			}
			if f.inFlight[host] {
				continue
			}
			delete(f.heartbeats, host)
			f.inFlight[host] = true
			f.activeWorkers++
			return &forwardWork{
				generation: f.generation,
				cfg:        *f.cfg,
				host:       host,
				heartbeat:  true,
				freq:       freq,
			}, time.Time{}
		}
	}
	return nil, earliest
}

func (f *zabbixForwarder) rotateHostLocked(index int) {
	host := f.order[index]
	hq := f.queues[host]
	f.order = append(f.order[:index], f.order[index+1:]...)
	if hq != nil && (len(hq.items) > 0 || len(hq.retryBatch) > 0) {
		f.order = append(f.order, host)
	} else {
		delete(f.inOrder, host)
	}
}

func (f *zabbixForwarder) execute(ctx context.Context, w forwardWork) {
	if w.heartbeat {
		resp, err := f.sendHeartbeat(ctx, w.cfg, w.host, w.freq)
		f.completeHeartbeat(w, resp, err)
		return
	}
	resp, err := f.sendAgentData(ctx, w.cfg, w.host, w.session, w.batch)
	f.completeData(w, resp, err)
}

func (f *zabbixForwarder) completeHeartbeat(w forwardWork, resp forwardServerResponse, err error) {
	f.mu.Lock()
	delete(f.inFlight, w.host)
	f.activeWorkers--
	if w.generation != f.generation || f.cfg == nil || !f.cfg.Enabled {
		if err == nil && resp.Response == "success" {
			f.heartbeatsSent++
		}
		f.mu.Unlock()
		f.signal()
		return
	}
	if err == nil && resp.Response == "success" {
		f.heartbeatsSent++
		f.lastSuccess = time.Now().UTC()
		f.lastError = ""
	} else if err == nil && resp.Response == "failed" && isUnsupportedHeartbeat(resp.Info) {
		f.heartbeatUnsupported = true
		if !f.heartbeatLogged {
			f.heartbeatLogged = true
			slog.Info("Zabbix Server does not support active check heartbeat; disabling heartbeat forwarding for current target", "address", w.cfg.Address)
		}
	} else {
		f.errors++
		if err != nil {
			f.lastError = sanitizeForwardError(err)
		} else {
			f.lastError = fmt.Sprintf("Zabbix Server rejected heartbeat: %s", truncateInfo(resp.Info))
		}
		f.warnThrottledLocked("Zabbix Server heartbeat forward failed", "address", w.cfg.Address, "host", w.host, "error", f.lastError)
	}
	f.mu.Unlock()
	f.signal()
}

func (f *zabbixForwarder) completeData(w forwardWork, resp forwardServerResponse, err error) {
	f.mu.Lock()
	delete(f.inFlight, w.host)
	f.activeWorkers--
	superseded := w.generation != f.generation || f.cfg == nil || !f.cfg.Enabled || !f.hostAllowedLocked(w.host)
	if err == nil && resp.Response == "success" {
		processed, rejected := parseZabbixAgentInfo(resp.Info, len(w.batch))
		f.sent += int64(processed)
		f.rejected += int64(rejected)
		if !superseded {
			f.lastSuccess = time.Now().UTC()
			f.lastError = ""
			if rejected > 0 {
				f.warnThrottledLocked("Zabbix Server rejected some forwarded active items", "address", w.cfg.Address, "host", w.host, "processed", processed, "failed", rejected)
			}
		}
		f.mu.Unlock()
		f.signal()
		return
	}
	if superseded {
		f.dropped += int64(len(w.batch))
		f.mu.Unlock()
		f.signal()
		return
	}
	f.errors++
	if err != nil {
		f.lastError = sanitizeForwardError(err)
	} else {
		f.lastError = fmt.Sprintf("Zabbix Server rejected agent data: %s", truncateInfo(resp.Info))
	}
	f.warnThrottledLocked("Zabbix Server agent data forward failed", "address", w.cfg.Address, "host", w.host, "attempt", w.attempts+1, "error", f.lastError)
	nextAttempt := w.attempts + 1
	if nextAttempt < maxForwardAttempts {
		now := time.Now()
		hq := f.queues[w.host]
		if hq == nil {
			hq = &forwardHostQueue{session: w.session}
			f.queues[w.host] = hq
		}
		hq.retryBatch = w.batch
		hq.retryAttempts = nextAttempt
		hq.nextAttempt = now.Add(forwardBackoff(nextAttempt))
		hq.lastActivity = now
		f.queuedItems += len(w.batch)
		f.queuedBytes += forwardBatchBytes(w.batch)
		f.enqueueHostOrderLocked(w.host)
		needItems := 0
		if maxQueue := f.cfg.MaxQueue; maxQueue > 0 && f.queuedItems > maxQueue {
			needItems = f.queuedItems - maxQueue
		}
		needBytes := 0
		if byteLimit := f.queueByteLimit(); f.queuedBytes > byteLimit {
			needBytes = f.queuedBytes - byteLimit
		}
		if needItems > 0 || needBytes > 0 {
			f.evictOldestLocked(needItems, needBytes)
		}
	} else {
		f.failed += int64(len(w.batch))
	}
	f.mu.Unlock()
	f.signal()
}

func (f *zabbixForwarder) warnThrottledLocked(msg string, args ...any) {
	now := time.Now()
	if now.Sub(f.lastWarn) >= 15*time.Second {
		f.lastWarn = now
		slog.Warn(msg, args...)
	}
}

func (f *zabbixForwarder) sendAgentData(ctx context.Context, cfg config.ZabbixForward, host, session string, batch []forwardAgentValue) (forwardServerResponse, error) {
	now := time.Now()
	req := forwardAgentDataRequest{
		Request: "agent data",
		Host:    host,
		Session: session,
		Data:    batch,
		Clock:   now.Unix(),
		NS:      int64(now.Nanosecond()),
	}
	return f.exchangeJSON(ctx, cfg, host, req)
}

func (f *zabbixForwarder) sendHeartbeat(ctx context.Context, cfg config.ZabbixForward, host string, freq int) (forwardServerResponse, error) {
	req := forwardHeartbeatRequest{
		Request:   "active check heartbeat",
		Host:      host,
		Heartbeat: freq,
	}
	return f.exchangeJSON(ctx, cfg, host, req)
}

func (f *zabbixForwarder) Probe(ctx context.Context, cfg config.ZabbixForward, probeHost string) (ForwardProbeResult, error) {
	cfg.Normalize()
	if err := cfg.Validate(f.g.Config.TLS); err != nil {
		return ForwardProbeResult{}, err
	}
	if probeHost == "" {
		if len(cfg.Hosts) > 0 {
			probeHost = cfg.Hosts[0]
		} else {
			probeHost = "__zabbix_proxy_probe__"
		}
	}
	started := time.Now()
	resp, err := f.exchangeJSON(ctx, cfg, probeHost, map[string]any{
		"request": "active checks",
		"host":    probeHost,
	})
	elapsed := time.Since(started).Milliseconds()
	if err != nil {
		return ForwardProbeResult{
			Reachable: false,
			Address:   cfg.Address,
			TLSMode:   cfg.TLSMode,
			Host:      probeHost,
			LatencyMS: elapsed,
		}, err
	}
	if resp.Response != "success" && resp.Response != "failed" {
		return ForwardProbeResult{
			Reachable: false,
			Address:   cfg.Address,
			TLSMode:   cfg.TLSMode,
			Host:      probeHost,
			LatencyMS: elapsed,
		}, fmt.Errorf("unexpected Zabbix Server protocol response")
	}
	return ForwardProbeResult{
		Reachable: true,
		Address:   cfg.Address,
		TLSMode:   cfg.TLSMode,
		Host:      probeHost,
		Response:  resp.Response,
		Info:      truncateInfo(resp.Info),
		LatencyMS: elapsed,
	}, nil
}

func (f *zabbixForwarder) exchangeJSON(ctx context.Context, cfg config.ZabbixForward, host string, request any) (forwardServerResponse, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return forwardServerResponse{}, err
	}
	mode, pskIdentity, pskFile, expectedSubject, expectedIssuer, err := f.resolveTLS(cfg, host)
	if err != nil {
		return forwardServerResponse{}, err
	}
	var pskKey string
	if mode == "psk" {
		key, readErr := f.g.files.read(pskFile, maxPSKFileBytes)
		if readErr != nil {
			return forwardServerResponse{}, fmt.Errorf("cannot read forward PSK file")
		}
		pskKey = strings.TrimSpace(key)
	}
	timeout := cfg.TimeoutDuration()
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := callCtx.Deadline()
	dialer := net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(callCtx, "tcp", cfg.Address)
	if err != nil {
		return forwardServerResponse{}, fmt.Errorf("Zabbix Server connection failed: %w", err)
	}
	tcp := rawConn.(*net.TCPConn)
	_ = tcp.SetDeadline(deadline)
	stop := context.AfterFunc(callCtx, func() { tcp.Close() })
	defer stop()

	var conn io.ReadWriteCloser = tcp
	if mode != "unencrypted" {
		tc := native.TLSConfig{
			CRL:      f.g.Config.TLS.CRL,
			CA:       f.g.Config.TLS.CA,
			Cert:     f.g.Config.TLS.Cert,
			Key:      f.g.Config.TLS.Key,
			Deadline: deadline,
			Context:  callCtx,
		}
		if mode == "psk" {
			tc.ClientIdentity = pskIdentity
			tc.Keys = []native.PSK{{Identity: pskIdentity, Hex: pskKey}}
		} else if mode == "cert" && expectedSubject == "" {
			if serverHost, _, splitErr := net.SplitHostPort(cfg.Address); splitErr == nil {
				tc.ServerName = strings.TrimSpace(serverHost)
			}
		}
		secure, tlsErr := native.TLS(tcp, tc, false)
		if tlsErr != nil {
			tcp.Close()
			return forwardServerResponse{}, fmt.Errorf("Zabbix Server TLS handshake failed: %w", tlsErr)
		}
		if mode == "cert" {
			if expectedSubject != "" && secure.Subject != expectedSubject || expectedIssuer != "" && secure.Issuer != expectedIssuer {
				secure.Close()
				return forwardServerResponse{}, fmt.Errorf("Zabbix Server TLS identity mismatch")
			}
		}
		conn = secure
	}
	defer conn.Close()
	if err := wire.Write(conn, payload, false); err != nil {
		return forwardServerResponse{}, fmt.Errorf("Zabbix Server write failed: %w", err)
	}
	maxFrame := f.g.Config.MaxFrame
	if maxFrame <= 0 {
		maxFrame = 16 << 20
	}
	reply, err := wire.Read(conn, maxFrame)
	if err != nil {
		return forwardServerResponse{}, fmt.Errorf("Zabbix Server read failed: %w", err)
	}
	var resp forwardServerResponse
	if err := json.Unmarshal(reply, &resp); err != nil {
		return forwardServerResponse{}, fmt.Errorf("invalid Zabbix Server response JSON")
	}
	return resp, nil
}

func (f *zabbixForwarder) resolveTLS(cfg config.ZabbixForward, host string) (mode, pskIdentity, pskFile, expectedSubject, expectedIssuer string, err error) {
	switch cfg.TLSMode {
	case "", "unencrypted":
		return "unencrypted", "", "", "", "", nil
	case "psk":
		if cfg.PSKIdentity == "" || cfg.PSKFile == "" {
			return "", "", "", "", "", fmt.Errorf("forward PSK identity and file are required")
		}
		return "psk", cfg.PSKIdentity, cfg.PSKFile, "", "", nil
	case "cert":
		if f.g.Config.TLS.CA == "" || f.g.Config.TLS.Cert == "" || f.g.Config.TLS.Key == "" {
			return "", "", "", "", "", fmt.Errorf("global TLS CA, cert and key are required")
		}
		return "cert", "", "", "", "", nil
	case "host":
		snap := f.g.current.Load()
		if snap == nil {
			return "", "", "", "", "", fmt.Errorf("host TLS forwarding requires an active configuration snapshot")
		}
		entry := f.g.hostsFor(snap).byName[host]
		if entry == nil || entry.host == nil {
			return "", "", "", "", "", fmt.Errorf("host TLS forwarding requires a configured host")
		}
		h := *entry.host
		if config.AgentAccepts(h, "cert") {
			if f.g.Config.TLS.CA == "" || f.g.Config.TLS.Cert == "" || f.g.Config.TLS.Key == "" {
				return "", "", "", "", "", fmt.Errorf("global TLS CA, cert and key are required for host cert forwarding")
			}
			return "cert", "", "", h.Subject, h.Issuer, nil
		}
		if config.AgentAccepts(h, "psk") {
			if h.PSKIdentity == "" || h.PSKFile == "" {
				return "", "", "", "", "", fmt.Errorf("host PSK identity and file are required for host PSK forwarding")
			}
			return "psk", h.PSKIdentity, h.PSKFile, "", "", nil
		}
		if config.AgentAccepts(h, "unencrypted") {
			return "unencrypted", "", "", "", "", nil
		}
		return "", "", "", "", "", fmt.Errorf("host has no usable forwarding transport")
	default:
		return "", "", "", "", "", fmt.Errorf("unsupported forward TLS mode %q", cfg.TLSMode)
	}
}

func newForwardSession() string {
	var b [16]byte
	_, _ = cryptorand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func forwardBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := time.Duration(1<<min(attempt-1, 5)) * time.Second
	if base > maxForwardBackoff {
		base = maxForwardBackoff
	}
	jitter := time.Duration(rand.IntN(500)) * time.Millisecond
	return min(maxForwardBackoff, base+jitter)
}

func parseZabbixAgentInfo(info string, fallback int) (processed, failed int) {
	found := false
	for _, part := range strings.Split(info, ";") {
		k, v, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "processed":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				processed = n
				found = true
			}
		case "failed":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				failed = n
				found = true
			}
		}
	}
	if !found {
		return fallback, 0
	}
	return processed, failed
}

func isUnsupportedHeartbeat(info string) bool {
	s := strings.ToLower(info)
	return strings.Contains(s, "unsupported") || strings.Contains(s, "unknown request") || strings.Contains(s, "invalid request")
}

func sanitizeForwardError(err error) string {
	if err == nil {
		return ""
	}
	return truncateInfo(err.Error())
}

func truncateInfo(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 256 {
		return s[:256]
	}
	return s
}
