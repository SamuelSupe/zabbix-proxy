package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"zabbix-proxy/internal/config"
)

func TestNativePassiveAvailabilityComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --availability-only")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "availability.json"))
	if os.IsNotExist(err) {
		t.Skip("no availability oracle")
	}
	if err != nil {
		t.Fatal(err)
	}
	compareNativeAvailability(t, body, false)
}

func TestNativeExpansionComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py --expansion-only")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(path), "expansion.json"))
	if err != nil {
		t.Fatal(err)
	}
	var capture struct{ SNMP json.RawMessage }
	if err := json.Unmarshal(body, &capture); err != nil {
		t.Fatal(err)
	}
	compareNativeAvailability(t, capture.SNMP, true)
}

func compareNativeAvailability(t *testing.T, body []byte, isSNMP bool) {
	t.Helper()
	var oracle struct {
		Policy config.AgentAvailability
		Trace  []struct {
			Available int
			From      int64 `json:"errors_from"`
			Until     int64 `json:"disable_until"`
			Seen      int64
		}
	}
	if err := json.Unmarshal(body, &oracle); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := &config.Config{AgentAvailability: oracle.Policy, Hosts: []config.Host{{Name: "h", Address: "127.0.0.1:10050", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "agent.ping", Mode: "passive", ValueType: "uint"}, {Key: "zabbix[host,agent,available]", Mode: "internal", ValueType: "uint", Delay: "1s"}}}}}
	if isSNMP {
		c.SNMPAvailability, c.AgentAvailability = oracle.Policy, config.AgentAvailability{}
		c.Hosts[0].Address = ""
		c.Hosts[0].SNMPInterfaces = []config.SNMPInterface{{ID: "main", Address: "127.0.0.1:161", Community: "public"}}
		c.Hosts[0].Items[0] = config.Item{Key: "uptime", Mode: "snmp", SNMPOID: "1.3.6.1.2.1.1.3.0", ValueType: "uint"}
		c.Hosts[0].Items[1].Key = "zabbix[host,snmp,available]"
	}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	var probe, internal config.Item
	for _, it := range snap.Hosts[0].Items {
		if it.Mode == "passive" || it.Mode == "snmp" {
			probe = it
		} else {
			internal = it
		}
	}
	readState := func() (PassiveAvailability, error) {
		if isSNMP {
			return s.SNMPInterfaceState(ctx, snap, snap.Hosts[0], snap.Hosts[0].SNMPInterfaces[0])
		}
		return s.PassiveState(ctx, snap, snap.Hosts[0])
	}
	_, retry, unavailable, _ := oracle.Policy.Durations()
	for i, row := range oracle.Trace {
		state, err := readState()
		if err != nil {
			t.Fatal(err)
		}
		observe := func(reachable bool, clock int64) {
			t.Helper()
			var err error
			if isSNMP {
				_, _, err = s.AcceptSNMP(ctx, snap, "h", probe.ID, nil, reachable, clock)
			} else {
				_, _, err = s.AcceptPassive(ctx, snap, "h", probe.ID, nil, reachable, clock)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if row.From != 0 {
			if state.ErrorsFrom == 0 {
				observe(false, row.From)
			}
			delay := retry
			if row.Available == 0 {
				delay = unavailable
			}
			clock := row.Until - delay
			period, _, _, _ := oracle.Policy.Durations()
			if row.Available == 0 && clock < row.From+period {
				clock = row.From + period
			}
			observe(false, clock)
		} else if row.Available == 1 {
			observe(true, row.Seen)
		}
		state, err = readState()
		// Native asynchronous pollers may persist the available flag before (or
		// without) a matching disable_until update. Such a DB row is not a poll timestamp.
		period, _, _, _ := oracle.Policy.Durations()
		staleTimer := row.Available == 0 && row.Until < row.From+period+unavailable
		if err != nil || state.Available != row.Available || state.ErrorsFrom != row.From || !staleTimer && state.DisableUntil != row.Until {
			t.Fatalf("native row %d: got %+v native %+v err %v", i, state, row, err)
		}
		if err = s.QueueCalculated(ctx, snap, []CalculatedCheck{{Host: "h", Item: internal}}, row.Seen+int64(i)); err != nil {
			t.Fatal(err)
		}
		in, err := s.Next(ctx)
		if err != nil || in == nil || in.Value.Value == nil || *in.Value.Value != fmt.Sprint(row.Available) {
			t.Fatal(i, in, err)
		}
		if err = s.Commit(ctx, in, Result{State: map[string]string{fmt.Sprintf("calculated:queued:%d", internal.ID): ""}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPassiveAvailabilityTransitionsPersistAndPinScheduledValues(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Address: "127.0.0.1:10050", Items: []config.Item{{Key: "agent.ping", Mode: "passive", ValueType: "uint"}, {Key: "zabbix[host,agent,available]", Mode: "internal", ValueType: "uint", Delay: "1s"}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	var probe, internal config.Item
	for _, it := range snap.Hosts[0].Items {
		if it.Mode == "passive" {
			probe = it
		} else {
			internal = it
		}
	}
	check := func(clock int64, reachable bool, want int, from, until int64) {
		t.Helper()
		if _, _, err := s.AcceptPassive(ctx, snap, "h", probe.ID, nil, reachable, clock); err != nil {
			t.Fatal(err)
		}
		state, err := s.PassiveState(ctx, snap, snap.Hosts[0])
		if err != nil || state.Available != want || state.ErrorsFrom != from || state.DisableUntil != until {
			t.Fatal(state, err, want, from, until)
		}
	}
	state, err := s.PassiveState(ctx, snap, snap.Hosts[0])
	if err != nil || state.Available != 2 {
		t.Fatal(state, err)
	}
	check(100, false, 2, 100, 115)
	check(110, false, 2, 100, 115)
	check(115, false, 2, 100, 130)
	check(145, false, 0, 100, 205)
	s.Close()
	s, err = Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	check(205, true, 1, 0, 0)
	check(206, false, 1, 206, 221)
	if err = s.QueueCalculated(ctx, snap, []CalculatedCheck{{Host: "h", Item: internal}}, 207); err != nil {
		t.Fatal(err)
	}
	check(251, false, 0, 206, 311)
	in, err := s.Next(ctx)
	if err != nil || in == nil || in.Value.Value == nil || *in.Value.Value != "1" {
		t.Fatal(in, err)
	}
	if err = s.Commit(ctx, in, Result{State: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	check(252, true, 1, 0, 0)
	check(250, false, 1, 0, 0)
	// A->B->A and disabled/re-enabled items must not revive old endpoint state.
	old := snap
	for _, address := range []string{"127.0.0.1:10051", "127.0.0.1:10050"} {
		c.Hosts[0].Address = address
		snap, err = c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		state, err = s.PassiveState(ctx, snap, snap.Hosts[0])
		if err != nil || state.Available != 2 {
			t.Fatal(state, err)
		}
	}
	if _, _, err = s.AcceptPassive(ctx, old, "h", probe.ID, nil, true, 300); err != nil {
		t.Fatal(err)
	}
	state, err = s.PassiveState(ctx, snap, snap.Hosts[0])
	if err != nil || state.Available != 2 {
		t.Fatal(state, err)
	}
	for _, enabled := range []bool{false, true} {
		c.Hosts[0].Items[0].Enabled = &enabled
		snap, err = c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		state, err = s.PassiveState(ctx, snap, snap.Hosts[0])
		if err != nil || state.Available != 2 {
			t.Fatal(enabled, state, err)
		}
	}
}

func TestPassiveInterfacesIsolateStateAndConfigurationGenerations(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	yes, no := true, false
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, AgentInterfaces: []config.AgentInterface{{ID: "a", Main: &yes, Address: "127.0.0.1:10050"}, {ID: "b", Main: &no, Address: "127.0.0.1:10050"}}, Items: []config.Item{{Key: "a", Mode: "passive", AgentInterface: "a"}, {Key: "b", Mode: "passive", AgentInterface: "b"}, {Key: "zabbix[host,agent,available]", Mode: "internal", ValueType: "uint", Delay: "1s"}}}}}
	apply := func() *config.Snapshot {
		t.Helper()
		v, e := c.Compile()
		if e != nil {
			t.Fatal(e)
		}
		if e = s.Apply(ctx, v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	snap := apply()
	observe := func(v *config.Snapshot, key string, ok bool, clock int64) {
		t.Helper()
		for _, it := range v.Hosts[0].Items {
			if it.Key == key {
				if _, _, e := s.AcceptPassive(ctx, v, "h", it.ID, nil, ok, clock); e != nil {
					t.Fatal(e)
				}
				return
			}
		}
		t.Fatal(key)
	}
	state := func(id string, want int) {
		t.Helper()
		a, e := config.AgentForItem(snap.Hosts[0], config.Item{AgentInterface: id})
		if e != nil {
			t.Fatal(e)
		}
		v, e := s.PassiveInterfaceState(ctx, snap, snap.Hosts[0], a)
		if e != nil || v.Available != want {
			t.Fatal(id, v, want, e)
		}
	}
	observe(snap, "a", true, 100)
	observe(snap, "b", false, 100)
	observe(snap, "b", false, 145)
	state("a", 1)
	state("b", 0)
	var internal config.Item
	for _, it := range snap.Hosts[0].Items {
		if it.Mode == "internal" {
			internal = it
		}
	}
	if err = s.QueueCalculated(ctx, snap, []CalculatedCheck{{Host: "h", Item: internal}}, 146); err != nil {
		t.Fatal(err)
	}
	in, e := s.Next(ctx)
	if e != nil || in == nil || in.Value.Value == nil || *in.Value.Value != "1" {
		t.Fatal(in, e)
	}
	if e = s.Commit(ctx, in, Result{State: map[string]string{}}); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, err = Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	state("a", 1)
	state("b", 0)
	old := snap
	for _, addr := range []string{"127.0.0.1:10051", "127.0.0.1:10050"} {
		c.Hosts[0].AgentInterfaces[1].Address = addr
		snap = apply()
		state("a", 1)
		state("b", 2)
	}
	observe(old, "b", true, 200)
	state("b", 2)
	c.Hosts[0].AgentInterfaces[0].Main = &no
	c.Hosts[0].AgentInterfaces[1].Main = &yes
	snap = apply()
	state("a", 1)
	state("b", 2)
	v, e := s.PassiveState(ctx, snap, snap.Hosts[0])
	if e != nil || v.Available != 2 {
		t.Fatal(v, e)
	}
}

func TestSNMPAvailabilityTransitionsAndEndpointGeneration(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	c := &config.Config{SNMPAvailability: config.AgentAvailability{UnreachablePeriod: "4s", UnreachableDelay: "1s", UnavailableDelay: "2s"}, Hosts: []config.Host{{Name: "switch", SNMPInterfaces: []config.SNMPInterface{{ID: "main", Address: "127.0.0.1:161", Community: "public"}}, Items: []config.Item{{Key: "uptime", Mode: "snmp", SNMPOID: "1.3.6.1.2.1.1.3.0", ValueType: "uint"}, {Key: "zabbix[host,snmp,available]", Mode: "internal", ValueType: "uint"}}}}}
	apply := func() *config.Snapshot {
		t.Helper()
		snap, e := c.Compile()
		if e != nil {
			t.Fatal(e)
		}
		if e = s.Apply(ctx, snap); e != nil {
			t.Fatal(e)
		}
		return snap
	}
	snap := apply()
	item := snap.Hosts[0].Items[0]
	check := func(clock int64, reachable bool, want int, from, until int64) {
		t.Helper()
		if _, _, e := s.AcceptSNMP(ctx, snap, "switch", item.ID, nil, reachable, clock); e != nil {
			t.Fatal(e)
		}
		v, e := s.SNMPInterfaceState(ctx, snap, snap.Hosts[0], snap.Hosts[0].SNMPInterfaces[0])
		if e != nil || v.Available != want || v.ErrorsFrom != from || v.DisableUntil != until {
			t.Fatal(v, want, from, until, e)
		}
	}
	check(100, true, 1, 0, 0)
	check(101, false, 1, 101, 102)
	check(102, false, 1, 101, 103)
	check(105, false, 0, 101, 107)
	s.Close()
	s, err = Open(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	check(107, true, 1, 0, 0)
	old := snap
	for _, address := range []string{"127.0.0.1:162", "127.0.0.1:161"} {
		c.Hosts[0].SNMPInterfaces[0].Address = address
		snap = apply()
		v, e := s.SNMPInterfaceState(ctx, snap, snap.Hosts[0], snap.Hosts[0].SNMPInterfaces[0])
		if e != nil || v.Available != 2 {
			t.Fatal(v, e)
		}
	}
	if _, _, err = s.AcceptSNMP(ctx, old, "switch", item.ID, nil, true, 200); err != nil {
		t.Fatal(err)
	}
	v, err := s.SNMPInterfaceState(ctx, snap, snap.Hosts[0], snap.Hosts[0].SNMPInterfaces[0])
	if err != nil || v.Available != 2 {
		t.Fatal(v, err)
	}
}

func TestRenamedHostKeepsLegacySNMPObservation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir() + "/state"
	state, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	unavailable := "0"
	if err = appendFixture(state, ctx, transaction{State: map[string]*string{SNMPAvailabilityKey("old", "main"): &unavailable}}); err != nil {
		t.Fatal(err)
	}
	state.Close()
	state, err = Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	a := config.SNMPInterface{ID: "main", Address: "127.0.0.1:161", Version: "2c", Community: "public"}
	snap := &config.Snapshot{SNMPInterfaceEpochs: map[string]map[string]int64{"renamed": {"main": 0}}}
	h := config.Host{Name: "renamed", DiscoveryIdentity: "old", SNMPInterfaces: []config.SNMPInterface{a}}
	observed, err := state.SNMPInterfaceState(ctx, snap, h, a)
	if err != nil || observed.Available != 0 {
		t.Fatal("rename lost legacy observation", observed, err)
	}
	h.DiscoveryIdentity = "new-instance"
	observed, err = state.SNMPInterfaceState(ctx, snap, h, a)
	if err != nil || observed.Available != 2 {
		t.Fatal("new instance inherited old observation", observed, err)
	}
}
