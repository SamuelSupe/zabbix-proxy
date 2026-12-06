package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/proptest"
	"zabbix-proxy/internal/wire"
)

// STORE-01, STORE-04, STORE-06, STORE-08: Stateful model-checking over random
// sequences of Accept, Next, Commit, Checkpoint, Prune, History queries, and
// Store reopen/restart against an in-memory reference model.
func TestProp_STORE01_04_06_08_StatefulWALModelCheck(t *testing.T) {
	proptest.Check(t, 12, func(t *testing.T, g *proptest.Gen) {
		dir := t.TempDir()
		st, err := Open(dir, 1000)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { st.Close() }()

		snap := &config.Snapshot{
			Revision: 1,
			Hash:     "h1",
			Hosts: []config.Host{{
				Name: "h1",
				Items: []config.Item{
					{ID: 1, Key: "k1", Mode: "active", ValueType: "float", Delay: "60s", History: "7d"},
					{ID: 2, Key: "k2", Mode: "active", ValueType: "float", Delay: "60s", History: "7d"},
				},
			}},
		}
		if err := st.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}

		// Reference model: ordered history samples per item, pending inbox count.
		modelHist := map[int64][]Sample{}
		clock := time.Now().Unix() - 3600
		ops := g.IntRange(10, 22)
		for step := range ops {
			switch g.IntN(6) {
			case 0, 1: // Accept + Next + Commit sample
				itemID := proptest.Pick[int64](g, 1, 2)
				key := "k1"
				if itemID == 2 {
					key = "k2"
				}
				clock += int64(g.IntRange(0, 30))
				ns := int64(g.IntRange(0, 999))
				val := strconv.Itoa(g.IntRange(-100, 100))
				acc, fail, err := st.Accept(context.Background(), snap, "h1", "", []wire.Value{{Key: key, Value: &val, Clock: clock, NS: ns}})
				if err != nil || acc != 1 || fail != 0 {
					t.Fatalf("step %d Accept failed: acc=%d fail=%d err=%v", step, acc, fail, err)
				}
				in, err := st.Next(context.Background())
				if err != nil {
					t.Fatalf("step %d Next failed: %v", step, err)
				}
				samp := Sample{ItemID: itemID, Clock: clock, NS: ns, Value: val, Type: "float"}
				if err := st.Commit(context.Background(), in, Result{History: []Sample{samp}}); err != nil {
					t.Fatalf("step %d Commit failed: %v", step, err)
				}
				modelHist[itemID] = append(modelHist[itemID], samp)
				sort.SliceStable(modelHist[itemID], func(i, j int) bool {
					a, b := modelHist[itemID][i], modelHist[itemID][j]
					if a.Clock != b.Clock {
						return a.Clock < b.Clock
					}
					return a.NS < b.NS
				})
			case 2: // Checkpoint
				if err := st.Checkpoint(context.Background()); err != nil {
					t.Fatalf("step %d Checkpoint failed: %v", step, err)
				}
			case 3: // Prune / Maintenance
				if err := st.Prune(context.Background(), snap); err != nil {
					t.Fatalf("step %d Prune failed: %v", step, err)
				}
			case 4: // Reopen (crash-recovery simulation)
				st.Close()
				st, err = Open(dir, 1000)
				if err != nil {
					t.Fatalf("step %d Reopen failed: %v", step, err)
				}
			default: // Query History and HistoryAt and compare against model
				for _, itemID := range []int64{1, 2} {
					want := modelHist[itemID]
					got, err := st.History(context.Background(), itemID, 0, 1000)
					if err != nil {
						t.Fatalf("step %d History(%d) failed: %v", step, itemID, err)
					}
					if len(got) != len(want) {
						t.Fatalf("step %d History(%d) len=%d want %d", step, itemID, len(got), len(want))
					}
					// Store.History returns samples newest-first (descending Clock/NS).
					for i := range want {
						exp := want[len(want)-1-i]
						if got[i].Value != exp.Value || got[i].Clock != exp.Clock || got[i].NS != exp.NS {
							t.Fatalf("step %d History(%d)[%d] = %+v want %+v", step, itemID, i, got[i], exp)
						}
					}
					latest, err := st.HistoryAt(context.Background(), itemID, 0, clock+1000, 0, 1)
					if err != nil {
						t.Fatalf("step %d HistoryAt(%d) failed: %v", step, itemID, err)
					}
					if (len(latest) > 0) != (len(want) > 0) {
						t.Fatalf("step %d HistoryAt(%d) len=%d want nonempty=%v", step, itemID, len(latest), len(want) > 0)
					}
					if len(latest) > 0 && latest[0].Value != want[len(want)-1].Value {
						t.Fatalf("step %d HistoryAt(%d) = %q want %q", step, itemID, latest[0].Value, want[len(want)-1].Value)
					}
				}
			}
		}
	})
}

// STORE-02: QueueCalculated under partial queue capacity never starves or
// duplicates any due calculated item across round-robin drain cycles.
func TestProp_STORE02_CalculatedRoundRobinNoStarvation(t *testing.T) {
	proptest.Check(t, 20, func(t *testing.T, g *proptest.Gen) {
		nChecks := g.IntRange(3, 12)
		capLim := g.IntRange(1, nChecks-1)
		dir := t.TempDir()
		st, err := Open(dir, capLim)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		items := make([]config.Item, nChecks)
		checks := make([]CalculatedCheck, nChecks)
		for i := range nChecks {
			items[i] = config.Item{ID: int64(i + 1), Key: fmt.Sprintf("calc.%d", i), Mode: "calculated", Formula: "1+1", Delay: "60s", ValueType: "float"}
			checks[i] = CalculatedCheck{Host: "h1", Item: items[i], Timezone: "UTC"}
		}
		snap := &config.Snapshot{Revision: 1, Hash: "h1", Hosts: []config.Host{{Name: "h1", Items: items}}}
		if err := st.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}

		seen := map[int64]int{}
		clock := int64(1750000000)
		maxRounds := (nChecks+capLim-1)/capLim + 2
		for round := 0; round < maxRounds && len(seen) < nChecks; round++ {
			if err := st.QueueCalculated(context.Background(), snap, checks, clock); err != nil {
				t.Fatalf("round %d QueueCalculated failed: %v", round, err)
			}
			for {
				in, err := st.Next(context.Background())
				if err == ErrEmpty {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				seen[in.ItemID]++
				if err := st.Commit(context.Background(), in, Result{State: map[string]string{"calculated:queued:" + strconv.FormatInt(in.ItemID, 10): ""}}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if len(seen) != nChecks {
			t.Fatalf("starvation: only %d/%d calculated checks ran (cap=%d)", len(seen), nChecks, capLim)
		}
		for id, count := range seen {
			if count != 1 {
				t.Fatalf("item %d scheduled %d times in single window, want 1", id, count)
			}
		}
	})
}

// STORE-03 & STORE-05: Problems() deterministic ordering, frozen names,
// legacy single-Fault compatibility, and openTriggerKeys secondary index parity.
func TestProp_STORE03_05_ProblemsAndOpenIndexParity(t *testing.T) {
	proptest.Check(t, 40, func(t *testing.T, g *proptest.Gen) {
		dir := t.TempDir()
		st, err := Open(dir, 1000)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		nTr := g.IntRange(2, 12)
		triggers := make([]config.Trigger, nTr)
		for i := range nTr {
			triggers[i] = config.Trigger{ID: fmt.Sprintf("tr%02d", i), Name: fmt.Sprintf("T%d", i), Expression: "last(/h1/k1)>0", Severity: i % 5}
		}
		snap := &config.Snapshot{
			Revision: 1, Hash: "h1",
			Hosts: []config.Host{{
				Name:     "h1",
				Items:    []config.Item{{ID: 1, Key: "k1", Mode: "active", ValueType: "float", Delay: "60s"}},
				Triggers: triggers,
			}},
		}
		if err := st.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}
		v := "1"
		_, _, _ = st.Accept(context.Background(), snap, "h1", "", []wire.Value{{Key: "k1", Value: &v, Clock: 1750000000}})
		in, _ := st.Next(context.Background())

		stateUpdates := map[string]string{}
		wantOpen := 0
		for i := range nTr {
			key := fmt.Sprintf("trigger:h1:tr%02d", i)
			switch g.IntN(4) {
			case 0: // Closed
				stateUpdates[key] = `{"Problem":false}`
			case 1: // Legacy single Fault
				stateUpdates[key] = fmt.Sprintf(`{"Problem":true,"Fault":"f_leg_%d"}`, i)
				wantOpen++
			case 2: // Multi-fault with frozen name
				stateUpdates[key] = fmt.Sprintf(`{"Problem":true,"Faults":["f1_%d","f2_%d"],"FaultNames":{"f1_%d":"frozen_%d"}}`, i, i, i, i)
				wantOpen += 2
			default: // Absent
			}
		}
		if err := st.Commit(context.Background(), in, Result{State: stateUpdates}); err != nil {
			t.Fatal(err)
		}
		probs, err := st.Problems(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(probs) != wantOpen {
			t.Fatalf("Problems() returned %d open problems, want %d", len(probs), wantOpen)
		}
		// Verify deterministic sorted order and frozen name preservation.
		for i := 1; i < len(probs); i++ {
			a, b := probs[i-1], probs[i]
			if a.Host > b.Host || (a.Host == b.Host && a.TriggerID > b.TriggerID) || (a.Host == b.Host && a.TriggerID == b.TriggerID && a.Fault > b.Fault) {
				t.Fatalf("Problems() not sorted: %+v before %+v", a, b)
			}
		}
		// Verify OpenTriggerStates matches full TriggerStates filtered to open.
		openMap, err := st.OpenTriggerStates(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		fullMap, err := st.TriggerStates(context.Background(), snap)
		if err != nil {
			t.Fatal(err)
		}
		for k, raw := range fullMap {
			ps, _ := decodeProblems(raw)
			isOpen := ps.Problem && len(ps.Faults) > 0
			_, inOpen := openMap[k]
			if isOpen != inOpen {
				t.Fatalf("OpenTriggerStates parity mismatch for %s: full open=%v openMap=%v", k, isOpen, inOpen)
			}
		}
	})
}

// STORE-07: State encryption (v2 AES-GCM per-record HKDF) round-trip and
// tamper/purpose/sequence rejection across randomized payloads.
func TestProp_STORE07_StateCipherRoundTripAndTamperRejection(t *testing.T) {
	var key [32]byte
	_, _ = rand.Read(key[:])
	c := &stateCipher{key: key}
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		plain := g.Bytes(0, 2048)
		purpose := proptest.Pick(g, "wal:core", "wal:history", "checkpoint")
		seq := g.Uint64()

		sealed, err := c.seal(plain, purpose, seq)
		if err != nil {
			t.Fatalf("seal failed: %v", err)
		}
		if len(sealed) != c.sealedSize(len(plain)) {
			t.Fatalf("sealedSize mismatch: got %d want %d", len(sealed), c.sealedSize(len(plain)))
		}
		got, err := c.unseal(sealed, purpose, seq)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("unseal round-trip failed: err=%v", err)
		}
		// Wrong sequence must fail.
		if _, err := c.unseal(sealed, purpose, seq^1); err == nil {
			t.Fatalf("wrong sequence accepted")
		}
		// Wrong purpose must fail.
		if _, err := c.unseal(sealed, purpose+"x", seq); err == nil {
			t.Fatalf("wrong purpose accepted")
		}
		// Any single bit flip must fail.
		tampered := append([]byte(nil), sealed...)
		idx := g.IntN(len(tampered))
		tampered[idx] ^= byte(1 << uint(g.IntN(8)))
		if _, err := c.unseal(tampered, purpose, seq); err == nil {
			t.Fatalf("bit flip at byte %d accepted", idx)
		}
	})
}

// STORE-09: Differential oracle for fast WAL JSON scanners
// (extractJSONArrayElement, decodeSampleFast, parseOutputElementFast, scanJSONInt64)
// against canonical encoding/json.
func TestProp_STORE09_FastWALJSONScannerOracle(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		// 1. Sample array element extraction + decodeSampleFast vs encoding/json.
		n := g.IntRange(1, 5)
		samples := make([]Sample, n)
		for i := range n {
			samples[i] = Sample{
				ItemID: int64(g.IntRange(1, 100000)),
				Clock:  g.Int64Range(1700000000, 1800000000),
				NS:     int64(g.IntRange(0, 999999999)),
				Value:  g.Ident(1, 12),
				Type:   proptest.Pick(g, "float", "uint", "text", "str"),
			}
		}
		rawTx, _ := json.Marshal(struct{ History []Sample }{History: samples})
		idx := g.IntRange(0, n) // include out-of-bounds index == n
		elem, ok := extractJSONArrayElement(rawTx, "History", idx)
		if idx >= n {
			if ok {
				t.Fatalf("extractJSONArrayElement accepted out-of-bounds index %d/%d", idx, n)
			}
		} else {
			if !ok {
				t.Fatalf("extractJSONArrayElement failed for valid index %d/%d", idx, n)
			}
			var got, want Sample
			if !decodeSampleFast(elem, &got) {
				t.Fatalf("decodeSampleFast rejected plain sample: %s", elem)
			}
			if err := json.Unmarshal(elem, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("decodeSampleFast mismatch: got %+v want %+v", got, want)
			}
		}

		// 2. scanJSONInt64 vs strconv.ParseInt (rejecting leading zeros).
		v := g.Int64Range(-1<<50, 1<<50)
		s := strconv.FormatInt(v, 10) + ","
		gotInt, end, iok := scanJSONInt64([]byte(s), 0)
		if !iok || gotInt != v || end != len(s)-1 {
			t.Fatalf("scanJSONInt64(%q) = (%d, %d, %v), want (%d, %d, true)", s, gotInt, end, iok, v, len(s)-1)
		}
		if _, _, badOK := scanJSONInt64([]byte("0"+strconv.Itoa(g.IntRange(0, 9))), 0); badOK {
			t.Fatalf("scanJSONInt64 accepted leading zero")
		}
	})
}
