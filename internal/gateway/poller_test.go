package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestPassiveNoValueAndUnsupportedResponsesRecoverInterfaceWithoutRetryFlood(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mode atomic.Int32
	var requests atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(time.Second))
				if _, err := wire.Read(conn, 4096); err != nil {
					return
				}
				requests.Add(1)
				switch mode.Load() {
				case 0:
					wire.JSON(conn, map[string]any{"version": "7.4.16", "data": []any{map[string]any{}}})
				case 2:
					wire.JSON(conn, map[string]any{"version": "7.4.16", "data": []any{map[string]any{"error": "Unsupported item key."}}})
				}
			}()
		}
	}()
	c := &config.Config{Workers: 4, MaxFrame: 4096, MaxPending: 1000, AgentAvailability: config.AgentAvailability{UnreachablePeriod: "2s", UnreachableDelay: "1s", UnavailableDelay: "2s"}, Hosts: []config.Host{{Name: "h", Address: ln.Addr().String(), Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "a", Mode: "passive", ValueType: "uint", Delay: "1s"}, {Key: "b", Mode: "passive", ValueType: "uint", Delay: "1s"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: c, Store: db}
	done := make(chan struct{})
	go func() { g.poll(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	state := func() store.PassiveAvailability {
		s, err := db.PassiveState(ctx, snap, snap.Hosts[0])
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	waitConfiguration(t, func() bool { return state().Available == 1 && requests.Load() >= 2 })
	status, err := db.Status(ctx)
	if err != nil || status["inbox"] != 0 {
		t.Fatal("no-value responses generated samples", status, err)
	}
	mode.Store(1)
	waitConfiguration(t, func() bool { return state().ErrorsFrom != 0 })
	if state().Available != 1 {
		t.Fatal("first error immediately marked unavailable", state())
	}
	waitConfiguration(t, func() bool { return state().Available == 0 })
	count := requests.Load()
	time.Sleep(450 * time.Millisecond)
	if requests.Load()-count > 1 {
		t.Fatal("failed interface was polled by all due items", count, requests.Load())
	}
	mode.Store(2)
	waitConfiguration(t, func() bool { return state().Available == 1 })
	if state().ErrorsFrom != 0 || state().DisableUntil != 0 {
		t.Fatal(state())
	}
}

func TestLegacyPassiveResponsePreservesJSONValues(t *testing.T) {
	for _, tc := range []struct {
		value       string
		unsupported bool
	}{
		{`{"data":[{"value":"nested text"}],"application":"custom"}`, false},
		{`{"data":[{"error":"application error"}]}`, false},
		{"1", false},
		{"ZBX_NOTSUPPORTED\x00Unsupported item key.", true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			ln, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer ln.Close()
			done := make(chan error, 1)
			go func() {
				// Pre-7.0 Agents reject the JSON probe before the key retry.
				probe, e := ln.Accept()
				if e != nil {
					done <- e
					return
				}
				probe.SetDeadline(time.Now().Add(2 * time.Second))
				if _, e = wire.Read(probe, 1024); e == nil {
					e = wire.Write(probe, []byte("ZBX_NOTSUPPORTED\x00Unsupported item key."), false)
				}
				probe.Close()
				if e != nil {
					done <- e
					return
				}
				conn, e := ln.Accept()
				if e != nil {
					done <- e
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				key, e := wire.Read(conn, 1024)
				if e != nil {
					done <- e
					return
				}
				if string(key) != "custom.json" {
					done <- fmt.Errorf("wrong passive request: %q", key)
					return
				}
				done <- wire.Write(conn, []byte(tc.value), false)
			}()
			g := &Gateway{Config: &config.Config{MaxFrame: 1024}}
			got, e := g.query(context.Background(), config.Host{Address: ln.Addr().String(), Transport: "unencrypted"}, config.Item{Key: "custom.json", Timeout: "1s"})
			if !agentReachable(e) {
				t.Fatal("valid legacy Agent response did not establish reachability", e)
			}
			if tc.unsupported {
				if e == nil {
					t.Fatal("unsupported response accepted")
				}
			} else if e != nil || got != tc.value {
				t.Fatal(got, e)
			}
			if e := <-done; e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestJSONPassiveTimeoutValuesAndEmptyResults(t *testing.T) {
	for _, tc := range []struct {
		body  string
		want  string
		err   bool
		empty bool
	}{
		{body: `{"version":"7.4.16","variant":2,"data":[{"value":"{\"data\":[{\"error\":\"application\"}]}"}]}`, want: `{"data":[{"error":"application"}]}`},
		{body: `{"version":"7.0.32","variant":1,"data":[{"value":""}]}`},
		{body: `{"version":"7.4.16","variant":2,"data":[{"error":"Unsupported item key."}]}`, err: true},
		{body: `{"version":"7.4.16","variant":2,"data":[{}]}`, err: true, empty: true},
		{body: `{"version":"7.4.16","data":[]}`, err: true},
	} {
		t.Run(tc.body, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			done := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				b, err := wire.Read(conn, 1024)
				if err != nil {
					done <- err
					return
				}
				var req struct {
					Request string
					Data    []struct {
						Key     string
						Timeout int
					}
				}
				if err = json.Unmarshal(b, &req); err != nil {
					done <- err
					return
				}
				if req.Request != "passive checks" || len(req.Data) != 1 || req.Data[0].Key != "custom.json" || req.Data[0].Timeout != 4 {
					done <- fmt.Errorf("wrong JSON passive request: %s", b)
					return
				}
				done <- wire.Write(conn, []byte(tc.body), false)
			}()
			g := &Gateway{Config: &config.Config{MaxFrame: 1024}}
			got, err := g.query(context.Background(), config.Host{Address: ln.Addr().String(), Transport: "unencrypted"}, config.Item{Key: "custom.json", Timeout: "4s"})
			if (err != nil) != tc.err || got != tc.want || errors.Is(err, errAgentNoValue) != tc.empty {
				t.Fatal(got, err)
			}
			if agentReachable(err) != (tc.body != `{"version":"7.4.16","data":[]}`) {
				t.Fatal("wrong reachability classification", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPassiveSchedulingDoesNotStarveUnpolledItems(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	snap := &config.Snapshot{Hash: "fair", Hosts: []config.Host{{Name: "h", Address: ln.Addr().String(), Transport: "unencrypted", Items: []config.Item{{Key: "slow", Mode: "passive", Delay: "1s", Timeout: "3s"}, {Key: "other", Mode: "passive", Delay: "1s", Timeout: "3s"}}}}}
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 8)
	release := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		first := true
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(4 * time.Second))
			payload, err := wire.Read(conn, 4096)
			var request struct{ Data []struct{ Key string } }
			if err != nil || json.Unmarshal(payload, &request) != nil || len(request.Data) != 1 {
				conn.Close()
				return
			}
			select {
			case seen <- request.Data[0].Key:
			case <-ctx.Done():
				conn.Close()
				return
			}
			if first {
				first = false
				select {
				case <-release:
				case <-ctx.Done():
					conn.Close()
					return
				}
			}
			wire.JSON(conn, map[string]any{"version": "7.4.16", "data": []any{map[string]any{"value": "1"}}})
			conn.Close()
		}
	}()
	g := &Gateway{Config: &config.Config{Workers: 1, MaxPending: 100, MaxFrame: 4096}, Store: db}
	done := make(chan struct{})
	go func() { defer close(done); g.poll(ctx) }()
	defer func() { cancel(); ln.Close(); <-done; <-serverDone }()
	select {
	case key := <-seen:
		if key != "slow" {
			t.Fatal(key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first poll did not start")
	}
	// Make the first item overdue while it occupies the sole worker.
	time.Sleep(1100 * time.Millisecond)
	close(release)
	select {
	case key := <-seen:
		if key != "other" {
			t.Fatalf("overdue item repeatedly jumped ahead of an unpolled item: %s", key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unpolled item starved")
	}
}

func TestPassiveInterfacesPollAndRecoverIndependently(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var failed [2]atomic.Bool
	var counts [2]atomic.Int64
	var wrong atomic.Bool
	var endpoints []config.AgentInterface
	for i := 0; i < 2; i++ {
		i := i
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		main := i == 0
		endpoints = append(endpoints, config.AgentInterface{ID: fmt.Sprint(i), Main: &main, Address: ln.Addr().String()})
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(time.Second))
					b, e := wire.Read(conn, 4096)
					if e != nil {
						return
					}
					var req struct {
						Data []struct {
							Key string `json:"key"`
						} `json:"data"`
					}
					if json.Unmarshal(b, &req) != nil || len(req.Data) != 1 || req.Data[0].Key != fmt.Sprint(i) {
						wrong.Store(true)
						return
					}
					counts[i].Add(1)
					if failed[i].Load() {
						return
					}
					wire.JSON(conn, map[string]any{"version": "7.4.16", "data": []any{map[string]any{"value": fmt.Sprint(i + 1)}}})
				}()
			}
		}()
	}
	c := &config.Config{Workers: 4, MaxFrame: 4096, MaxPending: 1000, AgentAvailability: config.AgentAvailability{UnreachablePeriod: "2s", UnreachableDelay: "1s", UnavailableDelay: "2s"}, Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, AgentInterfaces: endpoints, Items: []config.Item{{Key: "0", Mode: "passive", AgentInterface: "0", Delay: "1s"}, {Key: "1", Mode: "passive", AgentInterface: "1", Delay: "1s"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: c, Store: db}
	done := make(chan struct{})
	go func() { g.poll(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	state := func(i int) store.PassiveAvailability {
		v, e := db.PassiveInterfaceState(ctx, snap, snap.Hosts[0], endpoints[i])
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	waitConfiguration(t, func() bool { return state(0).Available == 1 && state(1).Available == 1 })
	failed[1].Store(true)
	waitConfiguration(t, func() bool { return state(1).Available == 0 })
	before := counts[0].Load()
	waitConfiguration(t, func() bool { return counts[0].Load() > before })
	main, e := db.PassiveState(ctx, snap, snap.Hosts[0])
	if e != nil || main.Available != 1 {
		t.Fatal(main, e)
	}
	failed[0].Store(true)
	failed[1].Store(false)
	waitConfiguration(t, func() bool { return state(0).Available == 0 && state(1).Available == 1 })
	failed[0].Store(false)
	waitConfiguration(t, func() bool { return state(0).Available == 1 })
	if wrong.Load() {
		t.Fatal("item routed to wrong Agent interface")
	}
}

func TestAgentIncomingPolicyIsIndependentFromOutgoing(t *testing.T) {
	h := config.Host{TLSConnect: "psk", TLSAccept: []string{"cert", "unencrypted"}, PSKIdentity: "agent", Subject: "CN=agent", Allowed: []string{"127.0.0.1"}}
	if config.AgentConnect(h) != "psk" || !authorized(&h, nil, "127.0.0.1") || !authorized(&h, &native.Conn{Subject: "CN=agent"}, "") {
		t.Fatal("allowed incoming modes were rejected")
	}
	if authorized(&h, &native.Conn{Identity: "agent"}, "") || authorized(&h, nil, "192.0.2.1") || authorized(&h, &native.Conn{Subject: "CN=other"}, "") {
		t.Fatal("incoming policy accepted an unauthorized peer")
	}
	if !authorizedMode(&h, &native.Conn{Identity: "agent"}, "", "psk") || authorizedMode(&h, &native.Conn{Subject: "CN=agent"}, "", "psk") {
		t.Fatal("outgoing authentication did not follow tls_connect")
	}
}

func TestICMPPartialLossAndLocalProbeFailures(t *testing.T) {
	for _, tc := range []struct {
		summary  string
		received int
		seconds  float64
	}{
		{"3 packets transmitted, 2 received, 33.3333% packet loss\nrtt min/avg/max/mdev = 1.400/3.500/5.600/2.100 ms", 2, .0035},
		{"3 packets transmitted, 3 received, 0% packet loss\nrtt min/avg/max/mdev = 0.010/0.050/0.090/0.030 ms", 3, .0001},
		{"3 packets transmitted, 2 packets received, 33% packet loss\nround-trip min/avg/max = 1.400/3.500/5.600 ms", 2, .0035},
		{"3 packets transmitted, 0 received, +3 errors, 100% packet loss", 0, 0},
		{"ping: Operation not permitted", -1, 0},
		{"3 packets transmitted, 1 received, 66.6667% packet loss", -1, 0},
	} {
		got, err := parsePingSummary(tc.summary)
		if tc.received < 0 && err == nil || tc.received >= 0 && (err != nil || got.received != tc.received || got.seconds != tc.seconds) {
			t.Errorf("summary %q = %+v, %v", tc.summary, got, err)
		}
	}
}

func passivePlanFixture(n int) *config.Snapshot {
	h := config.Host{Name: "device", Address: "127.0.0.1:10050"}
	for i := range n {
		h.Items = append(h.Items, config.Item{ID: int64(i + 1), Key: fmt.Sprint(i), Mode: "passive", Delay: "60s"})
	}
	return &config.Snapshot{Revision: 1, Hosts: []config.Host{h}}
}

func TestPollPlanProbesAndInflightRevisionChange(t *testing.T) {
	snap := passivePlanFixture(3)
	g := &Gateway{}
	busy := &pollBusy{ids: map[int64]bool{}, slots: map[string]int{}}
	now := time.Unix(1700000000, 0)
	p := newPollPlan(g, snap, nil, busy, now)
	slot := p.byID[1].group.slot
	states := map[string]store.PassiveAvailability{slot: {ErrorsFrom: 1, ProbeItem: 3, DisableUntil: now.Unix() + 1}}
	p.refresh(states)
	if p.next(now, 4, 8) != nil {
		t.Fatal("probe started before recovery deadline")
	}
	now = now.Add(time.Second)
	first := p.take(p.next(now, 4, 8), now, 128)
	if len(first.items) != 1 || first.items[0].ID != 3 || p.next(now, 4, 8) != nil {
		t.Fatal("failed interface ran multiple probes")
	}
	oldKey := legacyKey(snap.Hosts[0], snap.Hosts[0].Address)
	g.rememberLegacy(oldKey)
	next := passivePlanFixture(3)
	next.Revision++
	next.Hosts[0].Address = "127.0.0.2:10050"
	p = newPollPlan(g, next, p, busy, now)
	g.rememberLegacy(oldKey) // A late legacy probe from the old endpoint.
	if _, ok := g.passiveLegacy.Load(oldKey); ok {
		t.Fatal("removed endpoint survived reload")
	}
	p.refresh(map[string]store.PassiveAvailability{slot: {Available: 1}})
	for i := int64(1); i <= 2; i++ {
		group := p.next(now, 4, 8)
		if group == nil {
			t.Fatal("new revision lost ready work")
		}
		j := p.take(group, now, 128)
		if len(j.items) != 1 || j.items[0].ID != i {
			t.Fatal("poll fairness changed across reload", j.items)
		}
	}
	if q := p.next(now.Add(time.Hour), 4, 8); q != nil {
		t.Fatal("in-flight item was dispatched again")
	}
	p.complete(first)
	if q := p.next(now.Add(time.Hour), 4, 8); q != p.byID[3].group {
		t.Fatal("old revision completion did not release busy item")
	}
}

func TestPollCommitReturnsOnPermanentStorageFailure(t *testing.T) {
	db, err := store.Open(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// This revision was never installed in the WAL.
	snap := passivePlanFixture(1)
	g := Gateway{Store: db}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start := time.Now()
	g.commitPoll(ctx, &pollJob{snap: snap, host: &snap.Hosts[0], items: snap.Hosts[0].Items}, nil, true, 1)
	if time.Since(start) >= time.Second {
		t.Fatal("permanent storage error entered retry delay")
	}
}

func BenchmarkPollPlanCompletion(b *testing.B) {
	for _, n := range []int{100, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			now := time.Unix(1700000000, 0)
			p := newPollPlan(&Gateway{}, passivePlanFixture(n), nil, &pollBusy{ids: map[int64]bool{}, slots: map[string]int{}}, now)
			p.refresh(map[string]store.PassiveAvailability{p.byID[1].group.slot: {Available: 1}})
			b.ReportAllocs()
			for b.Loop() {
				now = now.Add(time.Minute)
				j := p.take(p.next(now, 16, 16), now, 128)
				p.complete(j)
			}
		})
	}
}
