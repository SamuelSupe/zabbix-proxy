package dataway

import (
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestZabbixDoesNotReplayMappedLegacyValuesAsRaw(t *testing.T) {
	enc := point.GetEncoder(point.WithEncEncoding(point.Protobuf))
	defer point.PutEncoder(enc)
	values := point.NewTags(map[string]string{"host": "h", "item_key": "original.key"}).Add("mapped_field", float64(100))
	payloads, err := enc.Encode([]*point.Point{point.NewPoint("mapped", values)})
	if err != nil {
		t.Fatal(err)
	}
	sender := New(nil, config.Dataway{})
	status, _, err := sender.sendMetrics(t.Context(), config.Dataway{}, "zabbix_server", payloads[0])
	if status != 422 || err == nil {
		t.Fatal("legacy payload should be isolated instead of sent", status, err)
	}
}

func TestUnresolvedZabbixItemCanBeReplayedAfterSourceSync(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conf := config.Config{Dataway: config.Dataway{Disabled: true, ZabbixServer: config.ZabbixTarget{Enabled: true}}}
	snap, err := conf.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	s := New(db, conf.Dataway)
	payload := []byte(`{"host":"h","source_itemid":42,"value":"3.000","clock":1700000000,"ns":57}`)
	status, _, err := s.sendMetrics(ctx, conf.Dataway, "zabbix_server", payload)
	if status != 422 || !errors.Is(err, store.ErrMissingStreamKey) {
		t.Fatal("should isolate unresolved identity", status, err)
	}
	conf.Hosts = []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "cpu.load", SourceID: "api:upstream:item:42", ValueType: "float"}}}}
	snap, err = conf.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conf.Dataway.ZabbixServer.Address = ln.Addr().String()
	received := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		b, err := wire.Read(conn, 1<<20)
		if err != nil {
			return
		}
		received <- b
		_ = wire.JSON(conn, map[string]string{"response": "success", "info": "processed: 1; failed: 0; total: 1"})
	}()
	status, _, err = s.sendMetrics(ctx, conf.Dataway, "zabbix_server", payload)
	if status != 200 || err != nil {
		t.Fatal(status, err)
	}
	var request struct{ Data []wire.SenderValue }
	if err = json.Unmarshal(<-received, &request); err != nil || len(request.Data) != 1 {
		t.Fatal(request, err)
	}
	want := wire.SenderValue{Host: "h", Key: "cpu.load", Value: "3.000", Clock: 1700000000, NS: 57}
	if request.Data[0] != want {
		t.Fatalf("got %+v, want %+v", request.Data[0], want)
	}
}
