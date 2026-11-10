package store

import (
	"context"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
)

func TestSNMPObjectRefreshSurvivesRestartAndFollowsDeviceConfiguration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := Open(dir, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	c := &config.Config{SNMPObjects: &config.SNMPObjects{Interval: "10s"}, Hosts: []config.Host{
		{Name: "device", SNMPInterfaces: []config.SNMPInterface{{ID: "a", Address: "192.0.2.20:161", Community: "test"}}},
		{Name: "same-device-dns", SNMPInterfaces: []config.SNMPInterface{{ID: "a", Address: "device.example:161", Community: "test"}}},
	}}
	apply := func() *config.Snapshot {
		t.Helper()
		snap, err := c.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		snap, err = db.ActiveSnapshotView(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	old := apply()
	// An unrelated edit changes the revision while this observation is in flight.
	c.Hosts[1].Tags = config.Tags{"site": {"test"}}
	current := apply()
	if old.Revision == current.Revision {
		t.Fatal("fixture did not publish a new revision")
	}
	out := Output{Category: "object", Stream: "snmp:default:192.0.2.20", Payload: []byte("device snapshot")}
	clock := time.Now().Truncate(time.Second)
	publish := func(snap *config.Snapshot, index int, observed time.Time) time.Time {
		t.Helper()
		host := &snap.Hosts[index]
		next, err := db.PublishSNMPObject(ctx, snap, host, &host.SNMPInterfaces[0], out, observed)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	if next := publish(old, 0, clock); !next.Equal(clock.Add(10 * time.Second)) {
		t.Fatal("unrelated configuration edit discarded a valid observation", next)
	}
	db.Close()
	db, err = Open(dir, 20)
	if err != nil {
		t.Fatal(err)
	}
	// A DNS alias resolved to the same SNMP peer. Reopening the WAL must not
	// turn it into another refresh or move the next refresh into the future.
	if next := publish(current, 1, clock.Add(3*time.Second)); !next.Equal(clock.Add(10 * time.Second)) {
		t.Fatal("duplicate moved refresh time", next)
	}
	assertOutbox := func(want int64) {
		t.Helper()
		status, err := db.Status(ctx)
		if err != nil || status["outbox_object"] != want {
			t.Fatal(status, err)
		}
	}
	assertOutbox(1)
	publish(current, 1, clock.Add(10*time.Second))
	assertOutbox(2)
	c.Hosts[0].SNMPInterfaces[0].Address = "192.0.2.21:161"
	apply()
	if next := publish(current, 0, clock.Add(20*time.Second)); !next.IsZero() {
		t.Fatal("replaced endpoint still published its old observation", next)
	}
	assertOutbox(2)
}
