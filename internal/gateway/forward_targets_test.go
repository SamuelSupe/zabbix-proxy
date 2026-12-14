package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"
	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

// Decode each Remote Write message independently, including nested labels and sample.
func messageFields(t *testing.T, b []byte) map[protowire.Number][][]byte {
	t.Helper()
	fields := map[protowire.Number][][]byte{}
	for len(b) > 0 {
		field, typ, n := protowire.ConsumeTag(b)
		if n < 0 || typ != protowire.BytesType {
			t.Fatalf("invalid protobuf field %d", field)
		}
		v, m := protowire.ConsumeBytes(b[n:])
		if m < 0 {
			t.Fatal("invalid length")
		}
		fields[field] = append(fields[field], v)
		b = b[n+m:]
	}
	return fields
}
func TestIndependentTargetsApplyAndForward(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	dw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "dw-secret" {
			t.Error("unexpected Dataway token")
		}
		w.WriteHeader(503)
	}))
	defer dw.Close()
	body := strings.Replace(configBody("manual", 1, ""), "url: 'http://127.0.0.1:9'", "url: '"+dw.URL+"', token_file: dataway.token", 1)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dataway.token"), []byte("dw-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	promPayload := make(chan []byte, 2)
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/write" || r.Header.Get("Content-Encoding") != "snappy" || r.Header.Get("X-Prometheus-Remote-Write-Version") != "0.1.0" || r.Header.Get("Authorization") != "Bearer prom-secret" {
			t.Error("incorrect remote write request")
		}
		b, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
		}
		promPayload <- b
		w.WriteHeader(204)
	}))
	defer prom.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	zbxReply := make(chan error, 1)
	go func() {
		conn, e := listener.Accept()
		if e != nil {
			zbxReply <- e
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		b, e := wire.Read(conn, 1<<20)
		var request struct {
			Request string
			Data    []struct {
				Key, Host, Value string
				Clock, NS        int64
			}
		}
		if e == nil {
			e = json.Unmarshal(b, &request)
		}
		if e == nil && (request.Request != "sender data" || len(request.Data) != 1) {
			e = fmt.Errorf("unexpected sender request")
		}
		if e == nil {
			v := request.Data[0]
			if v.Key != "vfs.fs.size[/,free]" || v.Host != "db01" || v.Clock != 1673454303 || v.NS != 800155804 || v.Value != "18446744073709551615" {
				e = fmt.Errorf("unexpected sender value: %+v", v)
			}
		}
		if e == nil {
			e = wire.JSON(conn, map[string]string{"response": "success", "info": "processed: 1; failed: 0; total: 1; seconds spent: 0.0001"})
		}
		zbxReply <- e
	}()
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	draft.Document["timezone"] = "Asia/Tokyo"
	if err = g.saveConsoleDraft(draft); err != nil {
		t.Fatal(err)
	}
	draft, _ = g.consoleDraft()
	target := c.Dataway
	target.Prometheus = config.PrometheusTarget{Enabled: true, URL: prom.URL + "/write"}
	target.ZabbixServer = config.ZabbixTarget{Enabled: true, Address: listener.Addr().String()}
	if err = g.applyTargets(ctx, draft, target, "", "prom-secret", true); err != nil {
		t.Fatal(err)
	}
	after, err := config.Read(path)
	if err != nil || after.Timezone == "Asia/Tokyo" || !after.Dataway.Prometheus.Enabled {
		t.Fatalf("unexpected persisted config: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("prom-secret")) {
		t.Fatal("secret written in YAML")
	}
	pending, err := g.consoleDraft()
	if err != nil || pending.Conflict || pending.Document["timezone"] != "Asia/Tokyo" {
		t.Fatalf("unrelated draft lost or invalid: %v", err)
	}
	row, err := streamPoint([]byte(strings.Replace(numericRow, `"itemid":`, `"key_":"vfs.fs.size[/,free]","itemid":`, 1)), true)
	if err != nil {
		t.Fatal(err)
	}
	object, err := ruleObject(assessment.MonitorRule{Ref: "id", Host: "db01", Fields: map[string]any{"expression": "last()>2"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.QueueOutputs(ctx, []store.Output{row, object}); err != nil {
		t.Fatal(err)
	}
	status, _ := s.Status(ctx)
	for _, cat := range []string{"metric", "object", "prometheus", "zabbix_server"} {
		if status["outbox_"+cat] != 1 {
			t.Fatalf("fan-out: %v", status)
		}
	}
	run, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	for _, cat := range []string{"metric", "prometheus", "zabbix_server"} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if e := g.sender.Run(run, cat); e != nil {
				t.Error(e)
			}
		}()
	}
	defer func() { cancel(); workers.Wait() }()
	select {
	case b := <-promPayload:
		plain, e := snappy.Decode(nil, b)
		if e != nil {
			t.Fatal(e)
		}
		ts := messageFields(t, plain)[1]
		if len(ts) != 1 {
			t.Fatal("unexpected series count")
		}
		fields := messageFields(t, ts[0])
		labels := map[string]string{}
		for _, b := range fields[1] {
			l := messageFields(t, b)
			labels[string(l[1][0])] = string(l[2][0])
		}
		if labels["host"] != "db01" || labels["__name__"] != "zabbix_stream_value_uint" || labels["item_tag_component"] != "storage" {
			t.Fatal(labels)
		}
		sample := fields[2][0]
		bits, n := protowire.ConsumeFixed64(sample[1:])
		tsms, _ := protowire.ConsumeVarint(sample[n+2:])
		if math.Float64frombits(bits) != float64(math.MaxUint64) || tsms != 1673454303800 {
			t.Fatal("incorrect remote sample")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no Remote Write request")
	}
	select {
	case e := <-zbxReply:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no Zabbix sender request")
	}
	waitConfiguration(t, func() bool {
		m, _ := s.Status(ctx)
		return m["outbox_prometheus"] == 0 && m["outbox_zabbix_server"] == 0 && m["outbox_metric"] == 1
	})
	waitConfiguration(t, func() bool {
		metrics, err := g.collectMetrics(ctx)
		return err == nil && metrics["dataway_delivery_errors_total"] > 0 && metrics["dataway_forwarded_points_total"] == 0 &&
			metrics["outbox_dataway"] == 2 && metrics["prometheus_forwarded_points_total"] == 1 &&
			metrics["zabbix_server_forwarded_points_total"] == 1 && metrics["prometheus_delivery_errors_total"] == 0 &&
			metrics["zabbix_server_delivery_errors_total"] == 0
	})
	target = g.sender.Configuration()
	target.Disabled = true
	target.Prometheus.Enabled = false
	target.ZabbixServer.Enabled = false
	if err = g.applyTargets(ctx, pending, target, "", "", false); err != nil {
		t.Fatal(err)
	}
	// A Connector needs to retry while there is no destination for its data.
	handler := g.streamHandler(listenerSettings{HTTPWorkers: 1, Token: "stream-test"})
	request := httptest.NewRequest("POST", "/v1/history", strings.NewReader(numericRow))
	request.Header.Set("Authorization", "Bearer stream-test")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 503 || response.Header().Get("Retry-After") == "" || g.ops.accepted.Load() != 0 {
		t.Fatalf("stream acknowledged an unroutable batch: HTTP %d", response.Code)
	}
	status, _ = s.Status(ctx)
	if status["outbox"] != 2 {
		t.Fatal("paused targets received new rows", status)
	}
}

func TestMonitorRuleObjectMasksSensitiveExpressions(t *testing.T) {
	snap := &config.Snapshot{
		Hosts:   []config.Host{{Name: "db", Triggers: []config.Trigger{{ID: "disk-low", Name: "Low disk", Severity: 4, Expression: "sensitive-expanded-expression", Recovery: "last()>10"}}}},
		Origins: []config.ObjectOrigin{{Kind: "trigger", Host: "db", Key: "disk-low", RedactedFields: []string{"expression"}}},
	}
	rules := assessment.MonitorRules(snap)
	if len(rules) != 1 {
		t.Fatal("missing rule")
	}
	row, err := ruleObject(rules[0], time.Unix(10, 0))
	if err != nil || row.Category != "object" || bytes.Contains(row.Payload, []byte("sensitive-expanded-expression")) || !bytes.Contains(row.Payload, []byte("last()")) {
		t.Fatal("rule did not preserve public fields and mask sensitive fields", err)
	}
}

func TestStreamOriginalKeyLookupIsScopedToSourceHost(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir(), 30)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Config{Dataway: config.Dataway{Disabled: true, ZabbixServer: config.ZabbixTarget{Enabled: true}}, Hosts: []config.Host{
		{Name: "db01", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "system.cpu.load[all,avg1]", SourceID: "api:upstream:item:44457", ValueType: "float"}}},
		{Name: "db02", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "another.key", ValueType: "float"}}},
	}}
	snap, err := cfg.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	line := strings.Replace(strings.Replace(numericRow, `"type":3`, `"type":0`, 1), "18446744073709551615", `"1.2500e+01"`, 1)
	out, err := streamPoint([]byte(line), false)
	if err != nil || len(out.Payload) != 0 {
		t.Fatal("raw-only stream required a mapped point", err)
	}
	if err = db.QueueOutputs(ctx, []store.Output{out}); err != nil {
		t.Fatal(err)
	}
	b, err := db.Batch(ctx, "zabbix_server", 10)
	if err != nil || len(b.IDs) != 1 {
		t.Fatal(b.IDs, err)
	}
	var got wire.SenderValue
	if err = json.Unmarshal(b.Payload, &got); err != nil || got.Key != "system.cpu.load[all,avg1]" || got.Value != "1.2500e+01" || got.SourceItemID != 0 || got.Clock != 1673454303 || got.NS != 800155804 {
		t.Fatal(got, err)
	}
	for _, id := range []uint64{44457, uint64(snap.Hosts[1].Items[0].ID)} {
		rows := []wire.SenderValue{{Host: "db02", SourceItemID: id}}
		if !errors.Is(db.ResolveStreamKeys(ctx, rows), store.ErrMissingStreamKey) || rows[0].Key != "" {
			t.Fatal("inferred a key using another host or a local ID", rows)
		}
	}
}
