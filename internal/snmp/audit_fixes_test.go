package snmp

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

func TestAuditEN14_ScalarGetChunksOverMaxOids(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var pduCount atomic.Int32
	var maxVarsInPDU atomic.Int32
	oidValues := map[string]int{}
	const totalItems = 135
	items := make([]config.Item, totalItems)
	for i := range totalItems {
		oid := fmt.Sprintf(".1.3.6.1.4.1.99999.1.%d", i+1)
		oidValues[oid] = i + 1
		items[i] = config.Item{
			Key:           fmt.Sprintf("item[%d]", i+1),
			Mode:          "snmp",
			SNMPOID:       oid,
			SNMPInterface: "s1",
			Timeout:       "2s",
		}
	}

	go func() {
		buf := make([]byte, 65535)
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
			pduCount.Add(1)
			vlen := int32(len(req.Variables))
			for {
				cur := maxVarsInPDU.Load()
				if vlen <= cur || maxVarsInPDU.CompareAndSwap(cur, vlen) {
					break
				}
			}
			resp := *req
			resp.PDUType = gosnmp.GetResponse
			resp.Error = gosnmp.NoError
			resp.Variables = make([]gosnmp.SnmpPDU, len(req.Variables))
			for i, v := range req.Variables {
				if val, ok := oidValues[v.Name]; ok {
					resp.Variables[i] = gosnmp.SnmpPDU{Name: v.Name, Type: gosnmp.Integer, Value: val}
				} else {
					resp.Variables[i] = gosnmp.SnmpPDU{Name: v.Name, Type: gosnmp.NoSuchObject}
				}
			}
			wireBytes, err := resp.MarshalMsg()
			if err != nil {
				continue
			}
			_, _ = conn.WriteTo(wireBytes, addr)
		}
	}()

	combinedTrue := true
	retries := 0
	host := config.Host{
		Name: "h",
		SNMPInterfaces: []config.SNMPInterface{{
			ID:        "s1",
			Address:   conn.LocalAddr().String(),
			Version:   "2c",
			Community: "public",
			Combined:  &combinedTrue,
			Retries:   &retries,
		}},
	}

	results := Collect(context.Background(), host, items, 1<<20)
	if len(results) != totalItems {
		t.Fatalf("got %d results, want %d", len(results), totalItems)
	}
	for i, res := range results {
		want := fmt.Sprint(i + 1)
		if res.Err != nil || !res.Reachable || res.Value != want {
			t.Fatalf("item %d: got val=%q reachable=%v err=%v, want %q", i, res.Value, res.Reachable, res.Err, want)
		}
	}
	if pduCount.Load() < 2 {
		t.Fatalf("expected >1 chunked GetRequest PDU for %d OIDs, saw %d", totalItems, pduCount.Load())
	}
	if maxVarsInPDU.Load() > 128 {
		t.Fatalf("GetRequest exceeded MaxOids=128: saw %d vars in one PDU", maxVarsInPDU.Load())
	}
}
