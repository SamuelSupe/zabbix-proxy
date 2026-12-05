package snmp

import (
	"testing"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

func TestParametersPreserveQuotedWhitespaceAndRejectTrailingJunk(t *testing.T) {
	name, args, err := Parameters(`ifInOctets["index","ifDescr","eth0 "]`)
	if err != nil || name != "ifInOctets" || len(args) != 3 || args[2] != "eth0 " {
		t.Fatalf("quoted whitespace stripped: name=%q args=%#v err=%v", name, args, err)
	}
	if _, _, err := Parameters(`walk["1.3.6.1"junk]`); err == nil {
		t.Fatal("trailing characters after closing quote were accepted")
	}
}

func TestFormatValueMACHandlesMultipleSpaces(t *testing.T) {
	got, err := formatValue("AA BB  CC  DD EE FF", "Hex-STRING", "2")
	if err != nil || got != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("MAC formatting failed on multiple spaces: got=%q err=%v", got, err)
	}
	if _, err := formatValue("   ", "Hex-STRING", "2"); err == nil {
		t.Fatal("empty MAC value was accepted")
	}
}

func TestClientValidatesPortAndMaxRepetitions(t *testing.T) {
	if _, err := Client(t.Context(), config.SNMPInterface{Address: "127.0.0.1:notaport", Version: "2c", Community: "public"}, "3s"); err == nil {
		t.Fatal("invalid port accepted")
	}
	if _, err := Client(t.Context(), config.SNMPInterface{Address: "127.0.0.1:0", Version: "2c", Community: "public"}, "3s"); err == nil {
		t.Fatal("port 0 accepted")
	}
	if _, err := Client(t.Context(), config.SNMPInterface{Address: "127.0.0.1:161", Version: "2c", Community: "public", MaxRepetitions: -1}, "3s"); err == nil {
		t.Fatal("negative max_repetitions accepted")
	}
}

func TestPlainValueAndQuoteWalkStringConsistency(t *testing.T) {
	// 0x7f (DEL) must format as Hex-STRING consistently with formatNumericPDU.
	got, err := PlainValue(gosnmp.SnmpPDU{Name: ".1.3.6.1.4.1.9999.1", Type: gosnmp.OctetString, Value: []byte{0x41, 0x7f}})
	if err != nil || got != "41 7F" {
		t.Fatalf("0x7f plain value mismatch: got=%q err=%v", got, err)
	}
	// \v must not produce doubly quoted STRING wrapper.
	got, err = PlainValue(gosnmp.SnmpPDU{Name: ".1.3.6.1.4.1.9999.1", Type: gosnmp.OctetString, Value: []byte("a\"b\vc")})
	if err != nil || got != "a\"b\vc" {
		t.Fatalf("vertical tab plain value corrupted: got=%q err=%v", got, err)
	}
	// quoteWalkString must round-trip multiline strings and leading quotes through ParseWalk.
	line := ".1.3.6.1.2.1.1.1.0 = STRING: " + quoteWalkString("\"rack 1\"\nline2\\end")
	rows, err := ParseWalk(line)
	if err != nil || len(rows) != 1 || rows[0].Value != "\"rack 1\"\nline2\\end" {
		t.Fatalf("quoteWalkString failed ParseWalk round-trip: rows=%#v err=%v", rows, err)
	}
	// Invalid IPAddress length must fail cleanly.
	if _, err := formatPDU(gosnmp.SnmpPDU{Name: ".1.3.6.1.2.1.4.20.1.1", Type: gosnmp.IPAddress, Value: "1.2.3"}, false, false); err == nil {
		t.Fatal("3-octet IPAddress was accepted")
	}
}
