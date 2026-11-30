package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sort"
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
	type job struct {
		snap      *config.Snapshot
		host      config.Host
		items     []config.Item
		due       time.Time
		agent     string
		release   func()
		device    snmpObjectTarget
		namespace string
		interval  time.Duration
	}
	jobs := make(chan job)
	icmpJobs := make(chan job)
	icmpWorkers := max(1, g.Config.Workers/4)
	type completed struct {
		ids    []int64
		agent  string
		object bool
		next   time.Time
	}
	done := make(chan completed, g.Config.Workers+icmpWorkers)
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
				if j.device.host != nil {
					next := g.collectSNMPObject(ctx, j.snap, j.device, j.namespace, j.interval)
					j.release()
					select {
					case done <- completed{agent: j.agent, object: true, next: next}:
					case <-ctx.Done():
					}
					continue
				}
				var values []wire.Value
				var ids []int64
				var e error
				var reachable bool
				var observed int64
				if j.items[0].Mode == "icmp" {
					values = collectICMP(ctx, j.host, j.items)
				} else if j.items[0].Mode == "snmp" {
					results := snmpCollector.Collect(ctx, j.host, j.items, g.Config.MaxFrame)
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
					value, e = g.query(ctx, j.host, j.items[0])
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
				for _, it := range j.items {
					ids = append(ids, it.ID)
				}
				for ctx.Err() == nil {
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
					slog.Warn("collected sample waiting for durable storage", "host", j.host.Name, "key", j.items[0].Key)
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
				}
				j.release()
				select {
				case done <- completed{ids: ids, agent: j.agent}:
				case <-ctx.Done():
				}
			}
		}()
	}
	defer func() { close(jobs); close(icmpJobs); wg.Wait() }()
	next := map[int64]time.Time{}
	objectNext := map[string]time.Time{}
	var objectTargets map[string]snmpObjectTarget
	var objectInterval time.Duration
	var objectNamespace string
	type schedule struct {
		signature string
		interval  *config.Interval
		zone      *time.Location
	}
	schedules := map[int64]schedule{}
	var scheduleRevision int64
	busy := map[int64]bool{}
	busyAgents := map[string]int{}
	busyObjects := 0
	objectWorkers := max(1, g.Config.Workers/4)
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case result := <-done:
			if result.object {
				busyObjects--
				// A config refresh may already have reset this device's schedule.
				if _, ok := objectNext[result.agent]; ok {
					objectNext[result.agent] = result.next
				}
			}
			if result.agent != "" {
				if busyAgents[result.agent] <= 1 {
					delete(busyAgents, result.agent)
				} else {
					busyAgents[result.agent]--
				}
			}
			for _, id := range result.ids {
				delete(busy, id)
			}
		case <-tick.C:
		}
		now := time.Now()
		status, e := g.Store.Status(ctx)
		if e != nil || status["inbox"]+status["outbox"]+status["failed"] >= int64(g.Config.MaxPending) {
			continue
		}
		snap, err := g.Store.ActiveSnapshotView(ctx)
		if err != nil {
			continue
		}
		g.current.Store(snap)
		if scheduleRevision != snap.Revision {
			enabled, interval, namespace, err := snap.SNMPObjects.Settings()
			var targets map[string]snmpObjectTarget
			if err == nil && enabled {
				targets = snmpObjectTargets(snap)
			}
			for key := range objectNext {
				fresh, exists := targets[key]
				before := objectTargets[key]
				if !exists || interval != objectInterval || namespace != objectNamespace || !config.SameSNMPObjectSource(before.host, before.iface, fresh.host, fresh.iface) {
					delete(objectNext, key)
				}
			}
			objectTargets, objectInterval, objectNamespace = targets, interval, namespace
			present := map[int64]bool{}
			for _, h := range snap.Hosts {
				for _, it := range h.Items {
					if it.Mode != "passive" && it.Mode != "snmp" && it.Mode != "icmp" {
						continue
					}
					present[it.ID] = true
					signature := it.Delay + "\x00" + h.Timezone
					if old, ok := schedules[it.ID]; ok && old.signature == signature {
						continue
					}
					interval, err := config.ParseInterval(it.Delay)
					if err != nil {
						continue
					}
					zone, err := time.LoadLocation(h.Timezone)
					if err != nil {
						zone = time.UTC
					}
					schedules[it.ID] = schedule{signature, interval, zone}
					delete(next, it.ID)
					if interval.Custom() {
						next[it.ID] = interval.Next(now.In(zone), uint64(it.ID))
					}
				}
			}
			for id := range schedules {
				if !present[id] {
					delete(schedules, id)
					delete(next, id)
				}
			}
			scheduleRevision = snap.Revision
		}
		var due []job
		for key, target := range objectTargets {
			when := objectNext[key]
			if busyAgents[key] == 0 && !now.Before(when) {
				due = append(due, job{snap: snap, due: when, agent: key, device: target, namespace: objectNamespace, interval: objectInterval})
			}
		}
		agentStates, err := g.Store.PollAvailability(ctx, snap.Revision)
		if err != nil {
			continue
		}
		for _, h := range snap.Hosts {
			if !config.Active(h.Enabled) {
				continue
			}
			probes := map[string]int64{}
			for _, it := range h.Items {
				if it.Mode != "passive" && it.Mode != "snmp" || !config.Active(it.Enabled) {
					continue
				}
				slot, err := interfaceSlot(h, it)
				if err != nil {
					continue
				}
				state, loaded := agentStates[slot]
				if !loaded {
					continue
				}
				if state.ErrorsFrom != 0 && (probes[slot] == 0 || it.ID == state.ProbeItem) {
					probes[slot] = it.ID
				}
			}
			groups := map[string][]config.Item{}
			var order []string
			for _, it := range h.Items {
				slot := ""
				agentState := store.PassiveAvailability{}
				if it.Mode == "passive" || it.Mode == "snmp" {
					var err error
					slot, err = interfaceSlot(h, it)
					if err != nil {
						continue
					}
					var loaded bool
					agentState, loaded = agentStates[slot]
					if !loaded {
						continue
					}
				}
				retry := slot != "" && agentState.ErrorsFrom != 0
				if !config.Active(it.Enabled) || it.Mode != "passive" && it.Mode != "snmp" && it.Mode != "icmp" || busy[it.ID] || !retry && now.Before(next[it.ID]) {
					continue
				}
				if slot != "" && (now.Unix() < agentState.DisableUntil || retry && (busyAgents[slot] > 0 || it.ID != probes[slot])) {
					continue
				}
				if sc, ok := schedules[it.ID]; !ok || !retry && sc.interval.Custom() && next[it.ID].IsZero() {
					continue
				}
				key := fmt.Sprint(it.ID)
				if it.Mode == "icmp" {
					endpoint, _ := config.ICMPEndpoint(h, it)
					key = "icmp:" + endpoint.Address
				}
				if it.Mode == "snmp" {
					iface, _ := config.SNMPForItem(h, it)
					spec, err := snmp.ParseSpec(it.SNMPOID)
					if err == nil && spec.Kind == "scalar" && !retry && config.Active(iface.Combined) {
						key = "snmp:" + iface.ID + ":" + it.Timeout
					}
				}
				if groups[key] == nil {
					order = append(order, key)
				}
				groups[key] = append(groups[key], it)
			}
			for _, key := range order {
				group := groups[key]
				for len(group) > 0 {
					n := min(len(group), 128, g.Config.MaxPending)
					batch := group[:n]
					group = group[n:]
					when := next[batch[0].ID]
					for _, it := range batch[1:] {
						if next[it.ID].Before(when) {
							when = next[it.ID]
						}
					}
					slot, _ := interfaceSlot(h, batch[0])
					due = append(due, job{snap: snap, host: h, items: batch, due: when, agent: slot})
				}
			}
		}
		// Oldest due work wins, including items that have never obtained a worker.
		// Configuration order must not let one slow, frequently due item monopolize it.
		sort.SliceStable(due, func(i, j int) bool { return due[i].due.Before(due[j].due) })
		full := map[chan job]bool{}
	dispatch:
		for _, j := range due {
			if j.device.host != nil && busyObjects >= objectWorkers {
				continue
			}
			if j.agent != "" && agentStates[j.agent].ErrorsFrom != 0 && busyAgents[j.agent] > 0 {
				continue
			}
			queue := jobs
			if len(j.items) != 0 && j.items[0].Mode == "icmp" {
				queue = icmpJobs
			}
			if full[queue] {
				continue
			}
			release, err := g.Store.PinRevision(ctx, j.snap.Revision)
			if err != nil {
				break dispatch
			}
			j.release = release
			select {
			case queue <- j:
				if j.agent != "" {
					busyAgents[j.agent]++
				}
				if j.device.host != nil {
					busyObjects++
					objectNext[j.agent] = j.due
				}
				for _, it := range j.items {
					busy[it.ID] = true
					sc := schedules[it.ID]
					next[it.ID] = sc.interval.Next(now.In(sc.zone), uint64(it.ID))
				}
			default:
				release()
				full[queue] = true
			}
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
	key := strings.Join([]string{h.Name, h.Address, config.AgentConnect(h), h.PSKIdentity, h.PSKFile, h.Issuer, h.Subject}, "\x00")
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
		g.passiveLegacy.Store(key, time.Now().Add(time.Hour))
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
			b, e := config.ReadRegularFile(h.PSKFile, maxPSKFileBytes)
			if e != nil {
				tcp.Close()
				return nil, fmt.Errorf("cannot read PSK")
			}
			tc.ClientIdentity = h.PSKIdentity
			tc.Keys = []native.PSK{{Identity: h.PSKIdentity, Hex: strings.TrimSpace(string(b))}}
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

func interfaceSlot(h config.Host, it config.Item) (string, error) {
	if it.Mode == "passive" {
		a, e := config.AgentForItem(h, it)
		return "agent\x00" + h.Name + "\x00" + a.ID, e
	}
	if it.Mode == "snmp" {
		a, e := config.SNMPForItem(h, it)
		return "snmp\x00" + h.Name + "\x00" + a.ID, e
	}
	return "", nil
}
