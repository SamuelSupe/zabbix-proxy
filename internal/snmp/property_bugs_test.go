package snmp

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/proptest"
)

// SNMP-01 & SNMP-03: FormatPDU parity between fast=true and fast=false modes,
// and ParseWalk round-trip over arbitrary strings (quotes, backslashes, `=`, newlines).
func TestProp_SNMP01_03_FormatPDUParityAndWalkRoundTrip(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		oid := fmt.Sprintf(".1.3.6.1.4.1.%d.%d.0", g.IntRange(1, 50000), g.IntRange(1, 100))
		var pdu gosnmp.SnmpPDU
		switch g.IntN(6) {
		case 0:
			pdu = gosnmp.SnmpPDU{Name: oid, Type: gosnmp.Integer, Value: g.IntRange(-100000, 100000)}
		case 1:
			pdu = gosnmp.SnmpPDU{Name: oid, Type: gosnmp.Gauge32, Value: uint(g.IntRange(0, 100000))}
		case 2:
			pdu = gosnmp.SnmpPDU{Name: oid, Type: gosnmp.Counter64, Value: g.Uint64()}
		case 3:
			// Printable ASCII including quotes, backslashes, equals, and newlines.
			var sb strings.Builder
			for range g.IntRange(1, 20) {
				sb.WriteString(proptest.Pick(g, "a", "1", " ", "=", `"`, `\`, "\n", "key=val"))
			}
			pdu = gosnmp.SnmpPDU{Name: oid, Type: gosnmp.OctetString, Value: []byte(sb.String())}
		case 4:
			// Binary bytes triggering Hex-STRING formatting.
			b := g.Bytes(2, 16)
			b[0] = 0x01 // non-printable
			pdu = gosnmp.SnmpPDU{Name: oid, Type: gosnmp.OctetString, Value: b}
		default:
			pdu = gosnmp.SnmpPDU{Name: oid, Type: gosnmp.IPAddress, Value: fmt.Sprintf("10.%d.%d.%d", g.IntRange(0, 255), g.IntRange(0, 255), g.IntRange(1, 254))}
		}

		whole := g.Bool()
		a, errA := formatPDU(pdu, whole, true)
		b, errB := formatPDU(pdu, whole, false)
		if (errA == nil) != (errB == nil) || a != b {
			t.Fatalf("formatPDU parity failed: fast=(%q,%v) slow=(%q,%v)", a, errA, b, errB)
		}

		// When whole==true, ParseWalk must parse the formatted line cleanly back to 1 WalkValue.
		if whole && errA == nil {
			rows, err := ParseWalk(a)
			if err != nil {
				t.Fatalf("ParseWalk failed on formatted PDU %q: %v", a, err)
			}
			if len(rows) != 1 || rows[0].OID != oid {
				t.Fatalf("ParseWalk(%q) = %+v, want 1 row with OID %s", a, rows, oid)
			}
		}
	})
}

// SNMP-02: LogTimestamp handles post-Y2038 64-bit timestamps without 32-bit truncation,
// and ResolveOID/numericOID rejects NUL bytes and oversized OIDs cleanly.
func TestProp_SNMP02_Y2038LogTimestampAndOIDBounds(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		year := g.IntRange(1971, 2099)
		month := g.IntRange(1, 12)
		day := g.IntRange(1, 28)
		hour := g.IntRange(0, 23)
		min := g.IntRange(0, 59)
		sec := g.IntRange(0, 59)
		msg := fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d trap event", year, month, day, hour, min, sec)
		got := LogTimestamp(msg, "yyyy-MM-dd hh:mm:ss")
		want := time.Date(year, time.Month(month), day, hour, min, sec, 0, time.Local).Unix()
		if got != want {
			t.Fatalf("LogTimestamp(%q) = %d, want %d", msg, got, want)
		}

		// NUL-containing or >128-arc OIDs must be rejected.
		if _, err := ResolveOID(".1.3.6\x00.1"); err == nil {
			t.Fatalf("ResolveOID accepted embedded NUL")
		}
		if _, ok := numericOID(strings.Repeat(".1", 129)); ok {
			t.Fatalf("numericOID accepted >128 arcs")
		}
	})
}

// SNMP-04: compareOIDs satisfies strict total-order axioms (irreflexivity,
// antisymmetry, transitivity) matching slice-of-uint64 lexicographical oracle.
func TestProp_SNMP04_CompareOIDsTotalOrderOracle(t *testing.T) {
	refCompare := func(a, b string) int {
		pa := strings.Split(strings.TrimPrefix(a, "."), ".")
		pb := strings.Split(strings.TrimPrefix(b, "."), ".")
		for i := 0; i < len(pa) && i < len(pb); i++ {
			va, _ := strconv.ParseUint(pa[i], 10, 64)
			vb, _ := strconv.ParseUint(pb[i], 10, 64)
			if va < vb {
				return -1
			}
			if va > vb {
				return 1
			}
		}
		if len(pa) < len(pb) {
			return -1
		}
		if len(pa) > len(pb) {
			return 1
		}
		return 0
	}
	genOID := func(g *proptest.Gen) string {
		n := g.IntRange(1, 10)
		parts := make([]string, n)
		for i := range n {
			parts[i] = strconv.FormatUint(uint64(g.IntRange(0, 100000)), 10)
		}
		prefix := "."
		if g.Bool() {
			prefix = ""
		}
		return prefix + strings.Join(parts, ".")
	}
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		a, b, c := genOID(g), genOID(g), genOID(g)
		if compareOIDs(a, a) != 0 {
			t.Fatalf("compareOIDs(%q, %q) != 0", a, a)
		}
		ab := compareOIDs(a, b)
		if ab != refCompare(a, b) {
			t.Fatalf("compareOIDs(%q, %q) = %d, want %d", a, b, ab, refCompare(a, b))
		}
		if compareOIDs(b, a) != -ab {
			t.Fatalf("antisymmetry violated for %q vs %q", a, b)
		}
		bc := compareOIDs(b, c)
		ac := compareOIDs(a, c)
		if ab < 0 && bc < 0 && ac >= 0 {
			t.Fatalf("transitivity violated: %q < %q < %q", a, b, c)
		}
	})
}
