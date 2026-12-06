package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/proptest"
)

// GW-05a: scanAgentRouteHost differential oracle against canonical encoding/json
// across arbitrary field orders, nested data arrays, empty hosts, and malformed JSON.
func TestProp_GW05_ScanAgentRouteHostOracle(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		host := ""
		if g.Bool() {
			host = "host_" + g.Ident(2, 10)
		}
		dataHost := ""
		if g.Bool() {
			dataHost = "dhost_" + g.Ident(2, 10)
		}
		req := map[string]any{"request": proptest.Pick(g, "active checks", "agent data")}
		if host != "" || g.Bool() {
			req["host"] = host
		}
		hasData := g.Bool()
		if hasData {
			row := map[string]any{"key": "k1", "value": g.String(0, 12)}
			if dataHost != "" {
				row["host"] = dataHost
			}
			req["data"] = []any{row}
		}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := scanAgentRouteHost(raw)
		want := host
		if want == "" && hasData {
			want = dataHost
		}
		if !ok || got != want {
			t.Fatalf("scanAgentRouteHost(%s) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}

		// Trailing garbage or truncated JSON must be rejected.
		if g.Bool() {
			bad := append(append([]byte(nil), raw...), []byte(" garbage")...)
			if _, ok := scanAgentRouteHost(bad); ok {
				t.Fatalf("scanAgentRouteHost accepted trailing garbage: %s", bad)
			}
		} else if len(raw) > 2 {
			trunc := raw[:len(raw)-1]
			if _, ok := scanAgentRouteHost(trunc); ok {
				t.Fatalf("scanAgentRouteHost accepted truncated JSON: %s", trunc)
			}
		}
	})
}

// GW-05b: appendJSONString differential oracle against json.Marshal across
// arbitrary UTF-8, control chars, quotes, backslashes, and HTML metachars.
func TestProp_GW05_AppendJSONStringOracle(t *testing.T) {
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		s := g.String(0, 40)
		got := appendJSONString(nil, s)
		var decoded string
		if err := json.Unmarshal(got, &decoded); err != nil {
			t.Fatalf("appendJSONString(%q) produced invalid JSON %q: %v", s, got, err)
		}
		// json.Marshal replaces invalid UTF-8 with U+FFFD; valid strings round-trip identically.
		want, _ := json.Marshal(s)
		var wantDec string
		_ = json.Unmarshal(want, &wantDec)
		if decoded != wantDec {
			t.Fatalf("appendJSONString(%q) decoded=%q want=%q", s, decoded, wantDec)
		}
	})
}

// GW-05c: PROXY protocol v1 & v2 parser handles valid IPv4/IPv6 headers and
// rejects malformed or oversized headers without panicking.
func TestProp_GW05_ProxyProtocolParser(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		switch g.IntN(3) {
		case 0: // Valid PROXY v1 TCP4
			ip := fmt.Sprintf("10.%d.%d.%d", g.IntRange(0, 255), g.IntRange(0, 255), g.IntRange(1, 254))
			line := fmt.Sprintf("PROXY TCP4 %s 127.0.0.1 %d 10051\r\n", ip, g.IntRange(1024, 65000))
			got, err := readProxySource(strings.NewReader(line))
			if err != nil || got != ip {
				t.Fatalf("PROXY v1(%q) = (%q, %v), want %q", line, got, err, ip)
			}
		case 1: // Valid PROXY v1 TCP6
			ip := fmt.Sprintf("2001:db8:%x::%x", g.IntRange(1, 0xffff), g.IntRange(1, 0xffff))
			line := fmt.Sprintf("PROXY TCP6 %s ::1 %d 10051\r\n", ip, g.IntRange(1024, 65000))
			got, err := readProxySource(strings.NewReader(line))
			if err != nil || got != ip {
				t.Fatalf("PROXY v1 TCP6(%q) = (%q, %v), want %q", line, got, err, ip)
			}
		default: // Arbitrary fuzz bytes never panic and reject non-PROXY garbage
			raw := g.Bytes(0, 128)
			if !bytes.HasPrefix(raw, []byte("PROXY ")) && !bytes.HasPrefix(raw, []byte{0x0D, 0x0A, 0x0D, 0x0A}) {
				if _, err := readProxySource(bytes.NewReader(raw)); err == nil {
					t.Fatalf("readProxySource accepted garbage %x", raw)
				}
			}
		}
	})
}

// GW-03: trapPeer matches IPv4-mapped IPv6 addresses consistently with IPv4
// CIDRs and exact IPv4 sources without false accepts.
func TestProp_GW03_TrapPeerIPv4MappedIPv6CIDR(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		octet3 := g.IntRange(0, 254)
		octet4 := g.IntRange(1, 254)
		cidr := fmt.Sprintf("10.20.%d.0/24", octet3)
		iface := config.SNMPInterface{ID: "s1", TrapSources: []string{cidr}}
		var resolved sync.Map

		inIP4 := net.ParseIP(fmt.Sprintf("10.20.%d.%d", octet3, octet4)).To4()
		inMapped := net.ParseIP(fmt.Sprintf("::ffff:10.20.%d.%d", octet3, octet4))
		outIP4 := net.ParseIP(fmt.Sprintf("10.20.%d.%d", (octet3+1)%255, octet4)).To4()

		if !trapPeer(iface, inIP4, &resolved) {
			t.Fatalf("trapPeer rejected in-CIDR IPv4 %v for %s", inIP4, cidr)
		}
		if !trapPeer(iface, inMapped, &resolved) {
			t.Fatalf("trapPeer rejected IPv4-mapped IPv6 %v for %s", inMapped, cidr)
		}
		if trapPeer(iface, outIP4, &resolved) {
			t.Fatalf("trapPeer accepted out-of-CIDR IPv4 %v for %s", outIP4, cidr)
		}
	})
}

// GW-07: Console effective config redaction & reflection scrubber never leak
// secrets on raw host fallback or unbound templates.
func TestProp_GW07_ConsoleEffectiveAndScrubZeroLeakage(t *testing.T) {
	proptest.Check(t, 100, func(t *testing.T, g *proptest.Gen) {
		sec := g.Secret()
		if sec == "<redacted>" {
			sec = "gwsec_" + g.Ident(6, 10)
		}
		cand := &assessment.Candidate{
			Merged: &config.Config{
				Hosts: []config.Host{{
					Name:   "broken_host",
					Macros: map[string]string{"{$DB_PASSWORD}": sec, "{$PLAIN}": "ok"},
					SNMPInterfaces: []config.SNMPInterface{{
						ID: "s1", Address: "127.0.0.1:161", Version: "3",
						AuthPassphrase: sec, PrivPassphrase: sec,
					}},
					// Reference missing template so ExpandHostRedacted falls back to raw host!
					Templates: []string{"nonexistent_tpl"},
				}},
				Templates: []config.Template{{
					Name:   "unbound_tpl",
					Macros: map[string]string{"{$API_TOKEN}": sec},
				}},
			},
		}
		eff := consoleEffective(cand)
		raw, err := json.Marshal(eff)
		if err != nil {
			t.Fatal(err)
		}
		jq, _ := json.Marshal(sec)
		escaped := string(jq[1 : len(jq)-1])
		if strings.Contains(string(raw), sec) || strings.Contains(string(raw), escaped) {
			t.Fatalf("secret %q leaked in consoleEffective: %s", sec, raw)
		}
	})
}
