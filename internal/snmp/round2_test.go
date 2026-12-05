package snmp

import (
	"testing"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

func TestPlainValueEmptyOctetStringWithDisplayHint(t *testing.T) {
	// ifPhysAddress (.1.3.6.1.2.1.2.2.1.6.1) has a MIB display hint ("1x:");
	// an empty OctetString must return "" cleanly instead of failing or returning quotes.
	got, err := PlainValue(gosnmp.SnmpPDU{
		Name:  ".1.3.6.1.2.1.2.2.1.6.1",
		Type:  gosnmp.OctetString,
		Value: []byte{},
	})
	if err != nil || got != "" {
		t.Fatalf("empty OctetString on display-hint OID failed: got=%q err=%v", got, err)
	}
}

func TestCollectRejectsInvalidSpecBeforeConnect(t *testing.T) {
	h := config.Host{
		Name: "r1",
		SNMPInterfaces: []config.SNMPInterface{{
			ID:        "snmp1",
			Address:   "not-a-valid-host:999999",
			Version:   "2c",
			Community: "public",
		}},
	}
	// Invalid OID spec must fail BEFORE Client()/Connect() validates/dials the interface.
	res := Collect(t.Context(), h, []config.Item{{
		Key:     "bad",
		Mode:    "snmp",
		SNMPOID: "walk[not-an-oid]",
	}}, 1<<20)
	if len(res) != 1 || res[0].Err == nil {
		t.Fatalf("expected ParseSpec error before client setup, got %+v", res)
	}
	if res[0].Err.Error() == "SNMP connection failed" {
		t.Fatalf("Collect dialed socket before validating OID spec: %v", res[0].Err)
	}
}
