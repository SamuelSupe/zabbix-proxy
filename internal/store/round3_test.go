package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestStandbyReplicaCompactsInboxAndOutboxOrder(t *testing.T) {
	replica, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()

	// Replay 120 receive -> consume + output -> deliver cycles through standby apply().
	replica.mu.Lock()
	for i := int64(1); i <= 120; i++ {
		val := fmt.Sprintf("%d", i)
		replica.apply(transaction{
			Inputs: []Input{{
				ID:       i,
				Host:     "h",
				ItemID:   1,
				Revision: 1,
				Value:    wire.Value{Key: "k", Value: &val, Clock: 1700000000 + i},
			}},
		}, recordRef{Segment: 1, Offset: i * 100, Size: 64})
		replica.apply(transaction{
			Consume: inputIDs{i},
			Outputs: []queuedOutput{{ID: i, Output: Output{Category: "metric", Payload: []byte("p")}}},
		}, recordRef{Segment: 1, Offset: i*100 + 64, Size: 64})
		replica.apply(transaction{
			Updates: []deliveryUpdate{{ID: i, Action: "delivered"}},
		}, recordRef{Segment: 1, Offset: i*100 + 128, Size: 32})
	}
	if len(replica.inboxOrder) != 0 {
		replica.mu.Unlock()
		t.Fatalf("standby inboxOrder leaked %d entries after consume", len(replica.inboxOrder))
	}
	for cat, idx := range replica.outboxOrder {
		if len(idx.ids) != 0 {
			replica.mu.Unlock()
			t.Fatalf("standby outboxOrder[%s] leaked %d entries after deliver", cat, len(idx.ids))
		}
	}
	replica.mu.Unlock()
}

func TestParseOutputElementFastStrictFallback(t *testing.T) {
	valid := []byte(`{"ID":42,"Category":"metric","Payload":"aGVsbG8="}`)
	id, payloadB64, payloadNull, ok := parseOutputElementFast(valid)
	if !ok || id != 42 || payloadNull || string(payloadB64) != "aGVsbG8=" {
		t.Fatalf("valid fast parse failed: ok=%v id=%d null=%v b64=%q", ok, id, payloadNull, payloadB64)
	}
	// Case-folded keys must fall back so encoding/json preserves compatibility.
	if _, _, _, ok := parseOutputElementFast([]byte(`{"id":42,"category":"metric","payload":"aGVsbG8="}`)); ok {
		t.Fatal("expected fast parser to fall back on lowercase keys")
	}
	// Unknown extra keys must fall back.
	if _, _, _, ok := parseOutputElementFast([]byte(`{"ID":42,"Category":"metric","Payload":"aGVsbG8=","Extra":1}`)); ok {
		t.Fatal("expected fast parser to fall back on unknown key")
	}
	// Missing ID must fall back.
	if _, _, _, ok := parseOutputElementFast([]byte(`{"Category":"metric","Payload":"aGVsbG8="}`)); ok {
		t.Fatal("expected fast parser to fall back when ID is absent")
	}
	// Leading zeros must be rejected by scanJSONInt64.
	if _, _, ok := scanJSONInt64([]byte(`01`), 0); ok {
		t.Fatal("scanJSONInt64 accepted leading zero")
	}
	if _, _, ok := scanJSONInt64([]byte(`-01`), 0); ok {
		t.Fatal("scanJSONInt64 accepted negative leading zero")
	}
	if v, end, ok := scanJSONInt64([]byte(`0,`), 0); !ok || v != 0 || end != 1 {
		t.Fatalf("scanJSONInt64 failed on 0: v=%d end=%d ok=%v", v, end, ok)
	}
	// Verify round-trip parity with json.Unmarshal.
	var slow queuedOutput
	if err := json.Unmarshal(valid, &slow); err != nil {
		t.Fatal(err)
	}
	if slow.ID != id || string(slow.Payload) != "hello" {
		t.Fatalf("fast/slow mismatch: id=%d slow=%+v", id, slow)
	}
}

func TestPollAvailabilityIfChangedRevisionZeroAndBump(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()

	// revision == 0 must resolve active snapshot revision instead of failing.
	avail, rev, changed, err := s.PollAvailabilityIfChanged(ctx, 0, 0)
	if err != nil || !changed || rev == 0 || avail == nil {
		t.Fatalf("PollAvailabilityIfChanged(0, 0) = avail=%v rev=%d changed=%v err=%v", avail, rev, changed, err)
	}
	// Second call with current version returns changed=false.
	_, rev2, changed2, err := s.PollAvailabilityIfChanged(ctx, 0, rev)
	if err != nil || changed2 || rev2 != rev {
		t.Fatalf("expected unchanged on same version: rev2=%d changed2=%v err=%v", rev2, changed2, err)
	}
	// Applying a new snapshot bumps availabilityVersion.
	next := *snap
	next.Hash = "next-hash"
	if err := s.Apply(ctx, &next); err != nil {
		t.Fatal(err)
	}
	_, rev3, changed3, err := s.PollAvailabilityIfChanged(ctx, 0, rev)
	if err != nil || !changed3 || rev3 <= rev {
		t.Fatalf("expected availabilityVersion bump after Apply: rev3=%d changed3=%v err=%v", rev3, changed3, err)
	}
}

func TestCommitAgentAdmissionsUnblocksOnCallerCancel(t *testing.T) {
	ctx := t.Context()
	entered := make(chan struct{}, 1)
	var blockSend bool
	placement := ReplicaAssignment{Domain: "d1", Epoch: 1, Primary: "n1", Standby: "n2"}
	s, err := OpenReplicated(t.TempDir(), 100, ReplicaOptions{
		ReplicaAssignment: placement,
		Node:              "n1",
		Send: func(rctx context.Context, body []byte) error {
			if !blockSend {
				return nil
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-rctx.Done()
			return rctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := &config.Config{Hosts: []config.Host{{
		Name:    "h",
		Allowed: []string{"127.0.0.1"},
		Items:   []config.Item{{Key: "k", Mode: "active", ValueType: "uint"}},
	}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	blockSend = true

	reqCtx, cancel := context.WithCancel(ctx)
	val := "1"
	itemID := snap.Hosts[0].Items[0].ID
	errCh := make(chan error, 1)
	go func() {
		_, _, err := s.AcceptAgent(reqCtx, snap, "h", "sess-1", []wire.Value{{ItemID: itemID, ID: 1, Value: &val}})
		errCh <- err
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("replica sender was not invoked")
	}
	cancel()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected error from canceled AcceptAgent")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("AcceptAgent remained blocked after caller context cancellation")
	}
}

func TestPrepareOutputsPrioritizesFatalIOOverOversized(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()

	val := "1"
	hostName := snap.Hosts[0].Name
	itemKey := snap.Hosts[0].Items[0].Key
	if _, failed, err := s.Accept(ctx, snap, hostName, "", []wire.Value{{Key: itemKey, Value: &val, Clock: 1700000000}}); err != nil || failed != 0 {
		t.Fatalf("Accept: failed=%d err=%v", failed, err)
	}
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Configure metric channel (index 0) to fail with ErrRecordTooLarge and object
	// channel (index 3) to fail with a fatal I/O error during parallel prepareOutputs.
	s.mu.Lock()
	s.channels["metric"].maxRecordBytes = 64
	s.channels["object"].dir = filepath.Join(s.dir, "missing", "object")
	s.mu.Unlock()
	err = s.Commit(ctx, in, Result{Outputs: []Output{
		{Category: "metric", Payload: make([]byte, 256)},
		{Category: "object", Payload: []byte("small")},
	}})
	if err == nil || errors.Is(err, ErrRecordTooLarge) {
		t.Fatalf("expected fatal I/O error to take precedence over ErrRecordTooLarge, got %v", err)
	}
	s.mu.Lock()
	fault := s.fault
	s.mu.Unlock()
	if fault == nil {
		t.Fatal("expected store to enter fault state on fatal I/O error from prepareOutputs")
	}
}
