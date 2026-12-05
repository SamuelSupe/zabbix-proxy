package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

var errAgentNoValue = errors.New("agent returned no value")

type agentValueError struct{ error }

func agentReachable(err error) bool {
	var value *agentValueError
	return err == nil || errors.Is(err, errAgentNoValue) || errors.As(err, &value)
}

func (g *Gateway) poll(ctx context.Context) {
	icmpWorkers := min(64, max(8, g.Config.Workers))
	jobs := make(chan pollJob, g.Config.Workers)
	icmpJobs := make(chan pollJob, icmpWorkers)
	done := make(chan pollJob, g.Config.Workers+icmpWorkers)
	var snmpCollector snmp.Collector
	defer snmpCollector.Close()
	var wg sync.WaitGroup
	for i := 0; i < g.Config.Workers+icmpWorkers; i++ {
		queue := jobs
		if i >= g.Config.Workers {
			queue = icmpJobs
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				g.collectPoll(ctx, &snmpCollector, &j)
				j.release()
				select {
				case done <- j:
				case <-ctx.Done():
				}
			}
		}()
	}
	defer func() { close(jobs); close(icmpJobs); wg.Wait() }()
	var plan *pollPlan
	var seenAvailVersion uint64
	busy := pollBusy{ids: map[int64]bool{}, slots: map[string]int{}}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	ready := false
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-done:
			plan.complete(j)
		case <-tick.C:
			snap, err := g.Store.ActiveSnapshotView(ctx)
			if err != nil {
				ready = false
				continue
			}
			if plan == nil || plan.snap.Revision != snap.Revision {
				g.advanceCurrent(snap)
				plan = newPollPlan(g, snap, plan, &busy, time.Now())
				seenAvailVersion = 0
			}
			status, err := g.Store.Status(ctx)
			ready = err == nil && status["inbox"]+status["outbox"]+status["failed"] < int64(g.Config.MaxPending)
			if !ready {
				continue
			}
			states, version, changed, err := g.Store.PollAvailabilityIfChanged(ctx, snap.Revision, seenAvailVersion)
			if err != nil {
				ready = false
				continue
			}
			if changed {
				seenAvailVersion = version
				plan.refresh(states)
			} else if len(plan.held) > 0 {
				plan.releaseHeld()
			}
		}
	drain:
		for {
			select {
			case j := <-done:
				plan.complete(j)
			default:
				break drain
			}
		}
		now := time.Now()
		for ready && ctx.Err() == nil {
			group := plan.next(now, g.Config.Workers, icmpWorkers)
			if group == nil {
				break
			}
			release, err := g.Store.PinRevision(ctx, plan.snap.Revision)
			if err != nil {
				ready = false
				break
			}
			j := plan.take(group, now, min(128, g.Config.MaxPending))
			j.release = release
			if group.lane == icmpPoll {
				icmpJobs <- j
			} else {
				jobs <- j
			}
		}
	}
}
func (g *Gateway) collectPoll(ctx context.Context, snmpCollector *snmp.Collector, j *pollJob) {
	if j.device.host != nil {
		j.objectNext = g.collectSNMPObject(ctx, snmpCollector, j.snap, j.device, j.namespace, j.interval)
		return
	}
	var values []wire.Value
	var e error
	var reachable bool
	var observed int64
	if j.items[0].Mode == "icmp" {
		values = collectICMP(ctx, j.icmp, j.items)
	} else if j.items[0].Mode == "snmp" {
		results := snmpCollector.Collect(ctx, *j.host, j.items, g.Config.MaxFrame)
		now := time.Now()
		reachable = false
		for i, result := range results {
			value := result.Value
			state := 0
			if result.Err != nil {
				state = 1
				value = result.Err.Error()
			}
			reachable = reachable || result.Reachable
			values = append(values, wire.Value{ItemID: j.items[i].ID, Value: &value, State: state, Clock: now.Unix(), NS: int64(now.Nanosecond())})
		}
		observed = now.Unix()
	} else {
		var value string
		value, e = g.query(ctx, *j.host, j.items[0])
		now := time.Now()
		reachable, observed = agentReachable(e), now.Unix()
		state := 0
		if e != nil {
			state = 1
			value = e.Error()
		}
		values = []wire.Value{{ItemID: j.items[0].ID, Value: &value, Clock: now.Unix(), NS: int64(now.Nanosecond()), State: state}}
		if errors.Is(e, errAgentNoValue) {
			values = nil
		}
	}
	j.recheck = j.recheck || j.agent != "" && !reachable
	g.commitPoll(ctx, j, values, reachable, observed)
}

func (g *Gateway) commitPoll(ctx context.Context, j *pollJob, values []wire.Value, reachable bool, observed int64) {
	var e error
	for attempt := 1; ctx.Err() == nil; attempt++ {
		switch j.items[0].Mode {
		case "passive":
			_, _, e = g.Store.AcceptPassive(ctx, j.snap, j.host.Name, j.items[0].ID, values, reachable, observed)
		case "icmp":
			_, _, e = g.Store.Accept(ctx, j.snap, j.host.Name, "", values)
		case "snmp":
			_, _, e = g.Store.AcceptSNMP(ctx, j.snap, j.host.Name, j.items[0].ID, values, reachable, observed)
		}
		if e == nil {
			break
		}
		if ctx.Err() != nil {
			break
		}
		if attempt >= 3 || !errors.Is(e, store.ErrFull) && !store.IsTransientReadError(e) {
			slog.Error("collected sample could not be committed", "host", j.host.Name, "key", j.items[0].Key, "error", e)
			break
		}
		slog.Warn("retrying collected sample", "host", j.host.Name, "key", j.items[0].Key, "attempt", attempt, "error", e)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (g *Gateway) query(ctx context.Context, h config.Host, it config.Item) (string, error) {
	a, err := config.AgentForItem(h, it)
	if err != nil {
		return "", err
	}
	h.Address = a.Address
	timeout, _ := config.Duration(it.Timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Reprobe old interfaces hourly so an upgraded Agent can use item timeouts.
	key := legacyKey(h, h.Address)
	if until, ok := g.passiveLegacy.Load(key); ok && time.Now().Before(until.(time.Time)) {
		return g.queryLegacy(ctx, h, it)
	}
	request := map[string]any{"request": "passive checks", "data": []any{map[string]any{"key": it.Key, "timeout": int64((timeout + time.Second - 1) / time.Second)}}}
	payload, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	b, err := g.exchange(ctx, h, payload)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(string(b), "ZBX_NOTSUPPORTED") {
		g.rememberLegacy(key)
		return g.queryLegacy(ctx, h, it)
	}
	var response struct {
		Version string `json:"version"`
		Data    []struct {
			Value *string `json:"value"`
			Error *string `json:"error"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &response); err != nil || response.Version == "" || len(response.Data) != 1 {
		return "", fmt.Errorf("invalid passive Agent response")
	}
	value := response.Data[0]
	if value.Error != nil {
		return "", &agentValueError{fmt.Errorf("%s", *value.Error)}
	}
	if value.Value == nil {
		return "", errAgentNoValue
	}
	return *value.Value, nil
}

func (g *Gateway) queryLegacy(ctx context.Context, h config.Host, it config.Item) (string, error) {
	b, e := g.exchange(ctx, h, []byte(it.Key))
	if e != nil {
		return "", e
	}
	if strings.HasPrefix(string(b), "ZBX_NOTSUPPORTED") {
		return "", &agentValueError{fmt.Errorf("%s", strings.ReplaceAll(string(b), "\x00", ": "))}
	}
	return string(b), nil
}

func (g *Gateway) exchange(ctx context.Context, h config.Host, payload []byte) ([]byte, error) {
	deadline, _ := ctx.Deadline()
	timeout := time.Until(deadline)
	dial := net.Dialer{Timeout: timeout}
	c, e := dial.DialContext(ctx, "tcp", h.Address)
	if e != nil {
		return nil, fmt.Errorf("agent connection failed")
	}
	tcp := c.(*net.TCPConn)
	tcp.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { tcp.Close() })
	defer stop()
	var conn io.ReadWriteCloser = tcp
	mode := config.AgentConnect(h)
	if mode != "unencrypted" {
		tc := native.TLSConfig{CRL: g.Config.TLS.CRL, CA: g.Config.TLS.CA, Cert: g.Config.TLS.Cert, Key: g.Config.TLS.Key, Deadline: deadline, Context: ctx}
		if mode == "psk" {
			b, e := g.files.read(h.PSKFile, maxPSKFileBytes)
			if e != nil {
				tcp.Close()
				return nil, fmt.Errorf("cannot read PSK")
			}
			tc.ClientIdentity = h.PSKIdentity
			tc.Keys = []native.PSK{{Identity: h.PSKIdentity, Hex: strings.TrimSpace(b)}}
		}
		secure, e := native.TLS(tcp, tc, false)
		if e != nil {
			return nil, e
		}
		conn = secure
		if !authorizedMode(&h, secure, "", mode) {
			conn.Close()
			return nil, fmt.Errorf("agent TLS identity mismatch")
		}
	}
	defer conn.Close()
	if e = wire.Write(conn, payload, false); e != nil {
		return nil, e
	}
	return wire.Read(conn, g.Config.MaxFrame)
}

func legacyKey(h config.Host, address string) string {
	return strings.Join([]string{h.Name, address, config.AgentConnect(h), h.PSKIdentity, h.PSKFile, h.Issuer, h.Subject}, "\x00")
}
func (g *Gateway) pruneLegacy(current map[string]bool) {
	g.legacyMu.Lock()
	defer g.legacyMu.Unlock()
	g.legacyEndpoints = current
	g.passiveLegacy.Range(func(k, _ any) bool {
		if !current[k.(string)] {
			g.passiveLegacy.Delete(k)
		}
		return true
	})
}
func (g *Gateway) rememberLegacy(key string) {
	g.legacyMu.Lock()
	defer g.legacyMu.Unlock()
	if g.legacyEndpoints == nil || g.legacyEndpoints[key] {
		g.passiveLegacy.Store(key, time.Now().Add(time.Hour))
	}
}
