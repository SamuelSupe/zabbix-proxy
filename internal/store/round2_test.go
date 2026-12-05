package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestStoreCloseRacesWithCanceledAndLiveAcceptAgent(t *testing.T) {
	for range 8 {
		s, snap := seedQueue(t, t.TempDir())
		val := "42"
		itemID := snap.Hosts[0].Items[0].ID

		var wg sync.WaitGroup
		for w := range 4 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := uint64(1); i <= 40; i++ {
					ctx := context.Background()
					if (worker+int(i))%2 == 0 {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}
					_, _, _ = s.AcceptAgent(ctx, snap, "h", fmt.Sprintf("s-%d", worker), []wire.Value{
						{ItemID: itemID, ID: i, Value: &val},
					})
				}
			}(w)
		}
		s.Close()
		wg.Wait()
	}
}

func TestSNMPEngineHexNormalizationAndReceiptIDZero(t *testing.T) {
	ctx := t.Context()
	s, err := Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	id1, boots1, err := s.SNMPEngine(ctx, "0x8000AABBCCDD")
	if err != nil || id1 != "\x80\x00\xaa\xbb\xcc\xdd" || boots1 != 1 {
		t.Fatalf("first SNMPEngine failed: id=%q boots=%d err=%v", id1, boots1, err)
	}
	// Same engine ID in lowercase without 0x prefix must increment boots instead of resetting.
	id2, boots2, err := s.SNMPEngine(ctx, "8000aabbccdd")
	if err != nil || id2 != id1 || boots2 != 2 {
		t.Fatalf("case/prefix-normalized SNMPEngine failed: id=%q boots=%d err=%v", id2, boots2, err)
	}

	// receiptIDs.add(0) must be ignored without underflowing uint64 (0-1).
	var r receiptIDs
	r = r.add(0)
	if len(r) != 0 || r.contains(0) {
		t.Fatalf("receiptIDs.add(0) corrupted ranges: %#v", r)
	}
	r = r.add(1)
	r = r.add(0)
	if len(r) != 1 || r[0] != [2]uint64{1, 1} || !r.contains(1) {
		t.Fatalf("receiptIDs.add(0) after 1 corrupted ranges: %#v", r)
	}
}

func TestFastJSONSampleAndOutputDecodingParity(t *testing.T) {
	ctx := t.Context()
	s, snap := seedQueue(t, t.TempDir())
	defer s.Close()
	itemID := snap.Hosts[0].Items[0].ID

	// Exercise escaped strings, Unicode escapes, log metadata, and multi-sample commits.
	tx := transaction{
		History: []Sample{
			{ItemID: itemID, Clock: 100, NS: 123456, Value: "line1\n\"quoted\"\t\\slash\\ \u2603", Type: "log", Log: &LogMetadata{Source: "syslog", Severity: 4, EventID: 99, Timestamp: 98}},
			{ItemID: itemID, Clock: 101, NS: 789, Value: "42.5", Type: "float"},
			{ItemID: itemID, Clock: 102, NS: 0, Value: "", Type: "text"},
		},
	}
	if err := appendFixture(s, ctx, tx); err != nil {
		t.Fatal(err)
	}
	got, err := s.HistoryAt(ctx, itemID, 0, 200, 0, 10)
	if err != nil || len(got) != 3 {
		t.Fatalf("HistoryAt got=%+v err=%v", got, err)
	}
	// HistoryAt returns samples in descending timestamp order (newest first).
	if got[2].Value != tx.History[0].Value || got[2].NS != 123456 || got[2].Log == nil || got[2].Log.Source != "syslog" || got[2].Log.Severity != 4 || got[2].Log.EventID != 99 || got[2].Log.Timestamp != 98 || got[2].Type != "log" {
		t.Fatalf("escaped log sample mismatch: got=%+v want=%+v", got[2], tx.History[0])
	}
	if got[1].Value != "42.5" || got[1].NS != 789 || got[1].Type != "float" {
		t.Fatalf("second sample mismatch: %+v", got[1])
	}
	if got[0].Value != "" || got[0].Type != "text" {
		t.Fatalf("third sample mismatch: %+v", got[0])
	}

	// Exercise multi-output batch decoding via fast path.
	acceptOne(t, s, snap)
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p1 := []byte("alpha-payload-1\n")
	p2 := []byte("beta-payload-2\x00\xff")
	if err := s.Commit(ctx, in, Result{Outputs: []Output{
		{Category: "metric", Stream: "s1", Payload: p1},
		{Category: "metric", Stream: "s2", Payload: p2},
	}}); err != nil {
		t.Fatal(err)
	}
	batch, err := s.Batch(ctx, "metric", 10)
	if err != nil || len(batch.IDs) != 2 || string(batch.Payload) != string(p1)+string(p2) {
		t.Fatalf("fast output batch decode mismatch: batch=%+v err=%v", batch, err)
	}

	// Sanity check fast array scanner rejects out-of-bounds index cleanly.
	if _, ok := extractJSONArrayElement([]byte(`{"History":[{"Value":"a"}]}`), "History", 1); ok {
		t.Fatal("extractJSONArrayElement returned ok for out-of-bounds index")
	}
	// Sanity check unused import guard.
	_ = strings.TrimSpace
	_ = config.Snapshot{}
}
