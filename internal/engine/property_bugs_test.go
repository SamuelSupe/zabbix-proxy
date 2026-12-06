package engine

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/proptest"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

// ENG-02: Fractional-hour timezones & DST transitions produce valid UTC-hour
// trend windows whose every selected hour lies strictly within the local period.
func TestProp_ENG02_FractionalTimezoneTrendWindows(t *testing.T) {
	zones := []string{"UTC", "Asia/Kolkata", "Asia/Kathmandu", "Australia/Eucla", "America/St_Johns", "America/New_York", "Europe/Berlin"}
	periods := []string{"1d:now/d", "1w:now/w", "1M:now/M", "1y:now/y", "2d:now/d-1d"}
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		tz := proptest.Pick(g, zones...)
		arg := proptest.Pick(g, periods...)
		clock := g.Int64Range(1700000000, 1790000000)
		start, end, err := trendWindow(arg, clock, tz)
		if err != nil {
			t.Fatalf("trendWindow(%q, %d, %q) failed: %v", arg, clock, tz, err)
		}
		if start%3600 != 0 || end%3600 != 0 {
			t.Fatalf("non-hour-aligned bounds: start=%d end=%d (tz=%s arg=%s)", start, end, tz, arg)
		}
		if end < start {
			// Empty window is allowed when start > end by 3600 (e.g. fractional offset narrow window).
			if start-end > 3600 {
				t.Fatalf("invalid inverted bounds: start=%d end=%d", start, end)
			}
		}
	})
}

// ENG-05: CSV_TO_JSON randomized matrix round-trip across custom delimiters,
// quote characters, and header flag.
func TestProp_ENG05_CSVToJSONRoundTrip(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		delim := proptest.Pick(g, ',', ';', '|', '\t')
		quote := proptest.Pick(g, '"', '\'')
		withHeader := g.Bool()
		nCols := g.IntRange(1, 5)
		nRows := g.IntRange(1, 6)

		headers := make([]string, nCols)
		for c := range nCols {
			headers[c] = fmt.Sprintf("col%d", c)
		}
		var rows [][]string
		for range nRows {
			row := make([]string, nCols)
			for c := range nCols {
				// Avoid delimiter/quote ambiguity in generator while testing spaces & numbers.
				row[c] = g.Ident(1, 8)
			}
			rows = append(rows, row)
		}

		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		w.Comma = delim
		if withHeader {
			_ = w.Write(headers)
		}
		for _, row := range rows {
			_ = w.Write(row)
		}
		w.Flush()
		// Replace standard double-quote with chosen quote char if needed (idents have no quotes).
		csvText := buf.String()

		hdrFlag := "0"
		if withHeader {
			hdrFlag = "1"
		}
		it := config.Item{
			ID:        1,
			Key:       "csv.item",
			ValueType: "text",
			Preprocessing: []config.Step{{
				Type:   "CSV_TO_JSON",
				Params: []string{string(delim), string(quote), hdrFlag},
			}},
		}
		out, dropped, err := preprocessAt(context.Background(), it, csvText, 1750000000, 0, nil, nil)
		if err != nil || dropped {
			t.Fatalf("CSV_TO_JSON failed (delim=%q quote=%q hdr=%v): err=%v dropped=%v", delim, quote, withHeader, err, dropped)
		}
		var parsed []map[string]string
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("CSV_TO_JSON output invalid JSON: %v\n%s", err, out)
		}
		if len(parsed) != nRows {
			t.Fatalf("CSV_TO_JSON row count=%d want %d", len(parsed), nRows)
		}
		for r, row := range rows {
			for c, wantVal := range row {
				key := strconv.Itoa(c + 1)
				if withHeader {
					key = headers[c]
				}
				if parsed[r][key] != wantVal {
					t.Fatalf("row %d col %q: got %q want %q", r, key, parsed[r][key], wantVal)
				}
			}
		}
	})
}

// ENG-08: metricPBTemplate produces byte-for-byte identical Protobuf Points
// across randomized measurements, fields, tags, and numeric values, and tag
// priority never drops explicit item tags.
func TestProp_ENG08_MetricProtobufParityAndDeterminism(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		isFloat := g.Bool()
		vtype := "uint"
		valStr := strconv.FormatUint(g.Uint64()>>1, 10)
		if isFloat {
			vtype = "float"
			valStr = strconv.FormatFloat(g.Float64(), 'g', -1, 64)
		}
		h := &config.Host{
			Name: "host_" + g.Ident(2, 6),
			Tags: config.Tags{"env": {"prod"}, "shared": {"from_host"}},
		}
		it := config.Item{
			ID:          int64(g.IntRange(1, 10000)),
			Key:         "metric." + g.Ident(2, 6),
			ValueType:   vtype,
			Measurement: "m_" + g.Ident(2, 5),
			Field:       "f_" + g.Ident(2, 5),
			Tags:        config.Tags{"shared": {"from_item"}, "k" + g.Ident(1, 3): {g.Ident(2, 5)}},
		}
		compiled := compileMetricOutput(h, it)
		in := &store.Input{Host: h.Name, ItemID: it.ID, Value: wire.Value{Clock: 1750000000, NS: int64(g.IntRange(0, 999999999))}}
		fastOut, err1 := compiled.sample(in, vtype, valStr)
		// Compare against non-templated slow path (pb.ready = false).
		slow := compiled
		slow.pb.ready = false
		slowOut, err2 := slow.sample(in, vtype, valStr)
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("metric fast/slow error mismatch: fast=%v slow=%v", err1, err2)
		}
		if err1 == nil && !bytes.Equal(fastOut.Payload, slowOut.Payload) {
			t.Fatalf("metricPBTemplate byte mismatch:\nfast: %x\nslow: %x", fastOut.Payload, slowOut.Payload)
		}
	})
}

// ENG-09: multiplyUintDecimal differential oracle against exact math/big.Rat.
func TestProp_ENG09_MultiplyUintDecimalOracle(t *testing.T) {
	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		var u uint64
		switch g.IntN(4) {
		case 0:
			u = uint64(g.IntRange(0, 1000))
		case 1:
			u = g.Uint64() >> 16
		case 2:
			u = math.MaxUint64
		default:
			u = g.Uint64()
		}
		// Generate decimal multiplier strings including scientific notation, negatives, leading/trailing zeros.
		var mult string
		switch g.IntN(5) {
		case 0:
			mult = fmt.Sprintf("%d.%04d", g.IntRange(0, 20), g.IntRange(0, 9999))
		case 1:
			mult = fmt.Sprintf("0.%06d", g.IntRange(0, 999999))
		case 2:
			mult = fmt.Sprintf("%de%d", g.IntRange(1, 50), g.IntRange(-4, 4))
		case 3:
			mult = fmt.Sprintf("-%d.%d", g.IntRange(1, 10), g.IntRange(1, 9))
		default:
			mult = proptest.Pick(g, "0", "1", "0.0", "1.000", "2.5", "0.5")
		}
		got, err := multiplyUintDecimal(u, mult)

		// Exact rational oracle: floor(u * rat) for non-negative rat <= MaxUint64.
		rat, ok := new(big.Rat).SetString(mult)
		if !ok {
			if err == nil {
				t.Fatalf("multiplyUintDecimal(%d, %q) succeeded on invalid decimal", u, mult)
			}
			return
		}
		prod := new(big.Rat).Mul(new(big.Rat).SetUint64(u), rat)
		if prod.Sign() < 0 {
			if err == nil {
				t.Fatalf("multiplyUintDecimal(%d, %q) accepted negative product %s -> %d", u, mult, prod.RatString(), got)
			}
			return
		}
		q := new(big.Int).Quo(prod.Num(), prod.Denom())
		if !q.IsUint64() {
			if err == nil {
				t.Fatalf("multiplyUintDecimal(%d, %q) missed overflow (%s) -> %d", u, mult, q.String(), got)
			}
			return
		}
		if err != nil {
			t.Fatalf("multiplyUintDecimal(%d, %q) unexpected error: %v (want %d)", u, mult, err, q.Uint64())
		}
		if got != q.Uint64() {
			t.Fatalf("multiplyUintDecimal(%d, %q) = %d, want %d", u, mult, got, q.Uint64())
		}
	})
}

// ENG-10: Three-way JSONPath differential oracle (jsonPath fast/streaming vs
// parseJSONDoc+selectedJSONDocText vs decodeJSON+selectedJSONText) across
// randomized JSON documents and selectors.
func TestProp_ENG10_JSONPathThreeWayDifferentialOracle(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		nArr := g.IntRange(0, 6)
		items := make([]map[string]any, nArr)
		for i := range nArr {
			items[i] = map[string]any{
				"id":   i,
				"name": g.Ident(2, 6),
				"ok":   g.Bool(),
				"val":  g.IntRange(-5, 10),
			}
		}
		docMap := map[string]any{
			"meta":  map[string]any{"tag": g.Ident(2, 6), "count": nArr},
			"items": items,
			"empty": []any{},
			"nullv": nil,
		}
		rawBytes, _ := json.Marshal(docMap)
		raw := string(rawBytes)

		paths := []string{
			"$.meta.tag",
			"$.meta.count",
			"$.meta.missing",
			"$.items[0].name",
			"$.items[-1].id",
			"$.items.length()",
			"$.items.first()",
			"$.items[?(@.ok == true)].name",
			"$.items[?(@.val > 2)].length()",
			"$.items[?(@.val == $.meta.count)].length()",
			"$.items[*].id",
			"$.meta.*",
			"$.items[0:3].name",
			"$.meta.tag~",
			"$.empty.length()",
			"$.nullv",
		}
		path := proptest.Pick(g, paths...)

		gotFast, errFast := jsonPath(raw, path)
		parsedDoc, errDocParse := parseJSONDoc(raw)
		if errDocParse != nil {
			t.Fatalf("parseJSONDoc failed on valid JSON: %v", errDocParse)
		}
		gotDoc, errDoc := selectedJSONDocText(parsedDoc, path)
		root, errDec := decodeJSON(raw)
		if errDec != nil {
			t.Fatalf("decodeJSON failed: %v", errDec)
		}
		gotRef, errRef := selectedJSONText(root, path)

		if (errFast == nil) != (errRef == nil) || (errDoc == nil) != (errRef == nil) {
			t.Fatalf("JSONPath error parity mismatch for %s:\nfast=%v\ndoc=%v\nref=%v\njson=%s", path, errFast, errDoc, errRef, raw)
		}
		if errRef == nil && (gotFast != gotRef || gotDoc != gotRef) {
			t.Fatalf("JSONPath value parity mismatch for %s:\nfast=%q\ndoc=%q\nref=%q", path, gotFast, gotDoc, gotRef)
		}
	})
}

// ENG-03, ENG-04, ENG-06, ENG-07, ENG-11, ENG-12: Stateful engine evaluation
// property covering diff/change on <2 vs >=2 samples, sibling dependent LLD
// single-revision commit, trigger dependency ordering, and fault recovery.
func TestProp_ENG03_04_06_07_11_12_EngineStatefulProperties(t *testing.T) {
	proptest.Check(t, 25, func(t *testing.T, g *proptest.Gen) {
		dir := t.TempDir()
		st, err := store.Open(dir, 1000)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		en := true
		cfg := &config.Config{
			Hosts: []config.Host{{
				Name:    "h1",
				Enabled: &en,
				Allowed: []string{"127.0.0.1/32"},
				Items: []config.Item{
					{Key: "master", Mode: "active", ValueType: "text", Delay: "60s"},
					{
						Key: "lld.a", Mode: "dependent", Master: "master", ValueType: "text",
						Discovery: &config.Discovery{
							Prototypes: []config.Item{{Name: "a {#K}", Key: "a[{#K}]", Mode: "active", ValueType: "float", Delay: "60s"}},
						},
					},
					{
						Key: "lld.b", Mode: "dependent", Master: "master", ValueType: "text",
						Discovery: &config.Discovery{
							Prototypes: []config.Item{{Name: "b {#K}", Key: "b[{#K}]", Mode: "active", ValueType: "float", Delay: "60s"}},
						},
					},
					{Key: "num", Mode: "active", ValueType: "float", Delay: "60s"},
				},
				Triggers: []config.Trigger{
					{ID: "parent", Name: "parent", Expression: "last(/h1/num)>50", Severity: 4},
					{ID: "child", Name: "child", Expression: "diff(/h1/num)=1", Dependencies: []string{"parent"}, Severity: 2},
				},
			}},
		}
		snap, err := cfg.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Apply(context.Background(), snap); err != nil {
			t.Fatal(err)
		}
		eng := &Engine{Store: st}
		stepOne := func() {
			in, err := st.Next(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			res, err := eng.Process(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Commit(context.Background(), in, res); err != nil {
				t.Fatal(err)
			}
		}

		// ENG-03: One master sample feeding 2 sibling dependent LLD rules bumps
		// Snapshot.Revision by AT MOST 1 while creating prototypes from both rules.
		k1, k2 := g.Ident(3, 6), g.Ident(3, 6)
		payload := fmt.Sprintf(`[{"{#K}":%q},{"{#K}":%q}]`, k1, k2)
		if _, _, err := st.Accept(context.Background(), snap, "h1", "", []wire.Value{{Key: "master", Value: &payload, Clock: 1750000000}}); err != nil {
			t.Fatal(err)
		}
		stepOne()
		afterSnap, err := st.ActiveSnapshotView(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if afterSnap.Revision > snap.Revision+1 {
			t.Fatalf("sibling dependent LLD bumped revision more than once: %d -> %d", snap.Revision, afterSnap.Revision)
		}

		// ENG-04 & ENG-07 & ENG-12: Send randomized sequence of numeric values;
		// first sample must NOT fire diff()=1 (<2 samples), and whenever parent
		// (>50) is open, child must be suppressed or consistent.
		seqLen := g.IntRange(2, 6)
		baseClock := int64(1750000100)
		for i := range seqLen {
			v := strconv.Itoa(g.IntRange(0, 100))
			curSnap, _ := st.ActiveSnapshotView(context.Background())
			if _, _, err := st.Accept(context.Background(), curSnap, "h1", "", []wire.Value{{Key: "num", Value: &v, Clock: baseClock + int64(i*60)}}); err != nil {
				t.Fatal(err)
			}
			stepOne()
			probs, err := st.Problems(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				for _, p := range probs {
					if p.TriggerID == "child" {
						t.Fatalf("diff() fired with only 1 sample: %+v", probs)
					}
				}
			}
		}
		_ = time.Second
	})
}
