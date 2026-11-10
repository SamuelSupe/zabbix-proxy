package config

import "testing"

func TestHostObjectSupplementationPreservesUserChecksAndReconfiguresManagedChecks(t *testing.T) {
	disabled := false
	snap := &Snapshot{HostObjects: &HostObjects{Interval: "60s"}, Hosts: []Host{{Name: "agent", Items: []Item{{Key: "system.cpu.num", Mode: "passive", Enabled: &disabled, Delay: "1h", Preprocessing: []Step{{Type: "MULTIPLIER", Params: []string{"2"}}}}, {Key: "agent.ping", Mode: "passive"}}}, {Name: "device", SNMPInterfaces: []SNMPInterface{{ID: "snmp", Address: "192.0.2.1", Version: "2c", Community: "test"}}}}}
	PrepareHostObjects(snap)
	if len(snap.Hosts[1].Items) != 0 {
		t.Fatal("SNMP-only device acquired Agent checks")
	}
	var managed int
	for i, it := range snap.Hosts[0].Items {
		if it.Key == "system.cpu.num" && (it.HostObjectItem || Active(it.Enabled) || it.Delay != "1h" || len(it.Preprocessing) != 1) {
			t.Fatal("user check overwritten", it)
		}
		if it.HostObjectItem {
			managed++
			if it.Mode != "passive" {
				t.Fatal("passive host acquired active checks", it)
			}
			snap.Hosts[0].Items[i].ID = int64(i + 100)
		}
	}
	if managed == 0 {
		t.Fatal("missing supplemental checks")
	}
	ids := map[string]int64{}
	for _, it := range snap.Hosts[0].Items {
		ids[it.Key] = it.ID
	}
	snap.HostObjects.Interval = "10s"
	PrepareHostObjects(snap)
	for _, it := range snap.Hosts[0].Items {
		if it.HostObjectItem && (it.ID != ids[it.Key] || it.Delay != "10s") {
			t.Fatal("managed check identity or interval lost", it)
		}
	}
	snap.HostObjects.Enabled = &disabled
	PrepareHostObjects(snap)
	if len(snap.Hosts[0].Items) != 2 || snap.Hosts[0].Items[0].Key != "system.cpu.num" {
		t.Fatal("disable did not preserve user definitions", snap.Hosts[0].Items)
	}
}
