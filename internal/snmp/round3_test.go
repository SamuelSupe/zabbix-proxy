package snmp

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

func TestSecurityDefaultsEmptyLevelAndRejectsUnknownProtocols(t *testing.T) {
	u, flags, err := Security(config.SNMPInterface{Version: "3", SecurityName: "readonly"})
	if err != nil || flags != gosnmp.NoAuthNoPriv || u.UserName != "readonly" {
		t.Fatalf("empty SecurityLevel should default to NoAuthNoPriv: u=%+v flags=%v err=%v", u, flags, err)
	}
	if _, _, err := Security(config.SNMPInterface{
		Version:        "3",
		SecurityName:   "u",
		SecurityLevel:  "authNoPriv",
		AuthProtocol:   "BOGUS",
		AuthPassphrase: "longpassword",
	}); err == nil {
		t.Fatal("expected error for unknown SNMPv3 auth protocol")
	}
	if _, _, err := Security(config.SNMPInterface{
		Version:        "3",
		SecurityName:   "u",
		SecurityLevel:  "authPriv",
		AuthProtocol:   "SHA256",
		AuthPassphrase: "longpassword",
		PrivProtocol:   "BOGUS",
		PrivPassphrase: "longpassword",
	}); err == nil {
		t.Fatal("expected error for unknown SNMPv3 priv protocol")
	}
}

func TestSNMPReportPDURejectedAsTransportFailureAndWalkRespectsCombinedFalse(t *testing.T) {
	// 1. Mock server responding with SNMP Report PDU (as SNMPv3 USM auth/time-window errors do).
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var sawGetBulk atomic.Bool
	var mode atomic.Int32 // 0 = Report PDU, 1 = normal GetNext walk

	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var parser gosnmp.GoSNMP
			req, err := parser.SnmpDecodePacket(buf[:n])
			if err != nil {
				continue
			}
			if req.PDUType == gosnmp.GetBulkRequest {
				sawGetBulk.Store(true)
			}
			resp := *req
			if mode.Load() == 0 {
				resp.PDUType = gosnmp.Report
				resp.Error = gosnmp.NoError
				resp.Variables = []gosnmp.SnmpPDU{{Name: ".1.3.6.1.6.3.15.1.1.2.0", Type: gosnmp.Counter32, Value: uint32(1)}}
			} else {
				resp.PDUType = gosnmp.GetResponse
				resp.Error = gosnmp.NoError
				if len(req.Variables) > 0 && req.Variables[0].Name == ".1.3.6.1.2.1.1" {
					resp.Variables = []gosnmp.SnmpPDU{{Name: ".1.3.6.1.2.1.1.1", Type: gosnmp.OctetString, Value: []byte("ok")}}
				} else {
					resp.Variables = []gosnmp.SnmpPDU{{Name: ".1.3.6.1.2.1.2.1", Type: gosnmp.EndOfMibView}}
				}
			}
			wireBytes, err := resp.MarshalMsg()
			if err != nil {
				continue
			}
			_, _ = conn.WriteTo(wireBytes, addr)
		}
	}()

	combinedFalse := false
	retries := 0
	iface := config.SNMPInterface{
		ID:        "s1",
		Address:   conn.LocalAddr().String(),
		Version:   "2c",
		Community: "public",
		Combined:  &combinedFalse,
		Retries:   &retries,
	}

	host := config.Host{
		Name:           "h",
		SNMPInterfaces: []config.SNMPInterface{iface},
	}

	// Report PDU on walk must be treated as transport failure (Reachable=false, err != nil).
	walkItem := []config.Item{{Key: "walk[.1.3.6.1.2.1.1]", Mode: "snmp", SNMPOID: "walk[.1.3.6.1.2.1.1]", SNMPInterface: "s1", Timeout: "2s"}}
	results := Collect(context.Background(), host, walkItem, 1<<20)
	if len(results) != 1 || results[0].Err == nil || results[0].Reachable {
		t.Fatalf("expected Report PDU walk to fail as transport error, got %+v", results)
	}
	// Report PDU on scalar get must also fail as transport error.
	scalarItem := []config.Item{{Key: "sys", Mode: "snmp", SNMPOID: ".1.3.6.1.2.1.1.1", SNMPInterface: "s1", Timeout: "2s"}}
	results = Collect(context.Background(), host, scalarItem, 1<<20)
	if len(results) != 1 || results[0].Err == nil || results[0].Reachable {
		t.Fatalf("expected Report PDU get to fail as transport error, got %+v", results)
	}

	// Now switch to normal walk response and verify walk[...] with combined_requests=false never sends GetBulk.
	mode.Store(1)
	sawGetBulk.Store(false)
	results = Collect(context.Background(), host, walkItem, 1<<20)
	if len(results) != 1 || results[0].Err != nil || !results[0].Reachable {
		t.Fatalf("expected walk with combined=false to succeed, got %+v", results)
	}
	if sawGetBulk.Load() {
		t.Fatal("walk[...] sent GetBulk despite combined_requests: false")
	}
}
