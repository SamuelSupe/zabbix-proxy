package snmp

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

func TestNumericPDUFormattingMatchesNetSNMP(t *testing.T) {
	if mibsEnabled {
		t.Skip("numeric formatter is used with MIBs disabled")
	}
	for _, sample := range []struct {
		kind  gosnmp.Asn1BER
		value any
	}{
		{gosnmp.Integer, -2147483648},
		{gosnmp.Gauge32, uint32(0xffffffff)},
		{gosnmp.Counter32, uint32(0xffffffff)},
		{gosnmp.Counter64, ^uint64(0)},
		{gosnmp.TimeTicks, uint32(0xffffffff)},
		{gosnmp.Uinteger32, uint32(0xffffffff)},
		{gosnmp.OctetString, []byte(nil)},
		{gosnmp.OctetString, "ordinary"},
		{gosnmp.OctetString, []byte("quote\" backslash\\ spaces\r\n\t\f\v")},
		{gosnmp.OctetString, []byte("中文")},
		{gosnmp.OctetString, []byte(strings.Repeat("\x00\x7f\x80\xff", 25))},
		{gosnmp.OctetString, []byte(strings.Repeat("\"", 256))},
		{gosnmp.ObjectIdentifier, ".1.3.6.1.4.1.32473"},
		{gosnmp.ObjectIdentifier, "1.3.6.01.4.1"},
		{gosnmp.IPAddress, "192.0.2.1"},
		{gosnmp.IPAddress, "192.000.002.001"},
		{gosnmp.Opaque, []byte{0, 255}},
		{gosnmp.OpaqueFloat, float32(-0.125)},
		{gosnmp.OpaqueDouble, 12.3456789},
		{gosnmp.BitString, []byte{0x81, 0x40}},
		{gosnmp.Null, nil},
		{gosnmp.NoSuchObject, nil},
		{gosnmp.NoSuchInstance, nil},
		{gosnmp.EndOfMibView, nil},
	} {
		pdu := gosnmp.SnmpPDU{Name: ".1.3.6.1.4.1.32473.1", Type: sample.kind, Value: sample.value}
		for _, whole := range []bool{false, true} {
			got, err := FormatPDU(pdu, whole)
			want, nativeErr := formatPDU(pdu, whole, false)
			if got != want || fmt.Sprint(err) != fmt.Sprint(nativeErr) {
				t.Errorf("%s %v whole=%v: got %q (%v), want %q (%v)", pdu.Type, pdu.Value, whole, got, err, want, nativeErr)
			}
		}
	}
	// Net-SNMP masks positive values above uint32 and logs a diagnostic.
	pdu := gosnmp.SnmpPDU{Name: ".1.3.6.1", Type: gosnmp.Integer, Value: int64(1<<40 + 1<<31)}
	if got, err := FormatPDU(pdu, false); err != nil || got != "INTEGER: 2147483648" {
		t.Fatal(got, err)
	}
}

func BenchmarkNumericPDUFormatting(b *testing.B) {
	pdu := gosnmp.SnmpPDU{Name: ".1.3.6.1.4.1.32473.1", Type: gosnmp.OctetString, Value: []byte("interface-123")}
	for _, mode := range []struct {
		name string
		fast bool
	}{{"Go", true}, {"NetSNMP", false}} {
		b.Run(mode.name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if _, err := formatPDU(pdu, true, mode.fast); err != nil {
						b.Error(err)
					}
				}
			})
		})
	}
}

func TestCollectorExpiryLRUAndExclusiveBorrow(t *testing.T) {
	var collector Collector
	defer collector.Close()
	candidate := func(timeout time.Duration) *gosnmp.GoSNMP {
		return &gosnmp.GoSNMP{Version: gosnmp.Version3, Timeout: timeout, Context: t.Context(),
			SecurityParameters: &gosnmp.UsmSecurityParameters{UserName: "device"}}
	}
	open := func() *gosnmp.GoSNMP {
		client := candidate(time.Second)
		conn, peer := net.Pipe()
		t.Cleanup(func() { conn.Close(); peer.Close() })
		client.Conn = conn
		return client
	}
	original := open()
	id := sessionIdentity(original)
	next := candidate(3 * time.Second)
	if sessionIdentity(next) != id {
		t.Fatal("timeout changed session identity")
	}
	collector.release(original, id)
	got := collector.borrow(next, id)
	if got != original || got.Timeout != next.Timeout {
		t.Fatal("borrow failed to reuse the connection with the new timeout")
	}
	collector.release(got, id)
	var wg sync.WaitGroup
	var once sync.Once
	for range 24 {
		wg.Go(func() {
			client := candidate(time.Second)
			if collector.borrow(client, id) == original {
				first := false
				once.Do(func() { first = true })
				if !first {
					t.Error("session borrowed concurrently")
				}
			}
		})
	}
	wg.Wait()
	for i := range maxIdleSessions + 1 {
		key := [32]byte{1}
		binary.BigEndian.PutUint32(key[1:], uint32(i))
		collector.release(open(), key)
	}
	if len(collector.idle) != maxIdleSessions || collector.idle[[32]byte{1}] != nil {
		t.Fatal("idle capacity or LRU order violated")
	}
	tail := collector.order.Back()
	old := tail.Value.(idleSession)
	old.since = time.Now().Add(-idleSessionTTL)
	tail.Value = old
	collector.PruneIdle()
	if old.client.Conn != nil || len(collector.idle) != maxIdleSessions-1 {
		t.Fatal("expired session was not closed and evicted")
	}
	original.Close()
}

func TestInventoryStopsAfterBaseTableFailure(t *testing.T) {
	for _, mode := range []string{"budget", "transport", "protocol"} {
		t.Run(mode, func(t *testing.T) {
			socket, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer socket.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				buf := make([]byte, 4096)
				for {
					n, peer, err := socket.ReadFrom(buf)
					if err != nil {
						return
					}
					decoder := gosnmp.GoSNMP{}
					req, err := decoder.SnmpDecodePacket(buf[:n])
					if err != nil {
						t.Error(err)
						return
					}
					if req.PDUType == gosnmp.GetRequest {
						for i := range req.Variables {
							req.Variables[i].Type = gosnmp.OctetString
							req.Variables[i].Value = "device"
						}
					} else {
						oid := req.Variables[0].Name
						if oid != ifTable+".2" {
							t.Errorf("unexpected walk after base table failure: %s", oid)
							return
						}
						switch mode {
						case "transport":
							cancel()
							continue
						case "protocol":
							req.Error = gosnmp.GenErr
						case "budget":
							req.Variables = []gosnmp.SnmpPDU{{Name: ifTable + ".2.1", Type: gosnmp.OctetString, Value: strings.Repeat("x", 1024)}}
						}
					}
					req.PDUType = gosnmp.GetResponse
					body, err := req.MarshalMsg()
					if err != nil {
						t.Error(err)
						return
					}
					if _, err := socket.WriteTo(body, peer); err != nil {
						t.Error(err)
						return
					}
				}
			}()
			defer func() { socket.Close(); <-done }()
			combined := true
			observation := CollectDevice(ctx, config.SNMPInterface{Address: socket.LocalAddr().String(), Version: "2c", Community: "test", Combined: &combined, MaxRepetitions: 5}, 512)
			if observation == nil || observation.Name != "device" || len(observation.Interfaces) != 0 || len(observation.Addresses) != 0 {
				t.Fatalf("inventory after %s: %+v", mode, observation)
			}
		})
	}
}

func TestCompareOIDsScansNumericComponents(t *testing.T) {
	for _, pair := range [][2]string{{".1.2", ".1.10"}, {"1.2", ".1.2.0"}, {".1.2.5", "1.4"}, {"1.2.0003", "1.2.4"}} {
		if compareOIDs(pair[0], pair[1]) != -1 || compareOIDs(pair[1], pair[0]) != 1 {
			t.Fatal(pair)
		}
	}
	if compareOIDs(".1.02.3", "1.2.3") != 0 || testing.AllocsPerRun(100, func() { compareOIDs(".1.2.3.456", ".1.2.3.789") }) != 0 {
		t.Fatal("OID comparison changed ordering or allocated")
	}
}
