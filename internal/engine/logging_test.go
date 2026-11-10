package engine

import (
	"context"
	"testing"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestLogOutputKeepsMetadataAndTriggerEventsSeparate(t *testing.T) {
	ctx := context.Background()
	key := "eventlog[Application]"
	e, snap, _ := semanticEngine(t, config.Host{Macros: map[string]string{"{$SOURCE}": "windows_security", "{$SERVICE}": "auth-api"}, Tags: config.Tags{"source": {"host-source"}, "service": {"host-a", "host-b"}, "message": {"wrong message"}, "zabbix_logeventid": {"wrong event"}}, Items: []config.Item{{Key: key, ValueType: "log", Source: "{$SOURCE}", Service: "{$SERVICE}", Preprocessing: []config.Step{{Type: "STR_REPLACE", Params: []string{"raw", "processed"}}}}}, Triggers: []config.Trigger{{ID: "log", Expression: `length(last(//eventlog[Application]))>0`}}})
	text := "raw message"
	offset := uint64(1024)
	mtime := int64(1700000000)
	if _, failed, err := e.Store.Accept(ctx, snap, "h", "logs", []wire.Value{{ID: 1, Key: key, Value: &text, Clock: 1700000001, NS: 123, Source: "Microsoft-Windows-Security-Auditing", EventID: 4625, Severity: 4, Timestamp: 1699999999, LastLogSize: &offset, Mtime: &mtime}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	results := drainSemantic(t, e)
	logs := 0
	for _, r := range results {
		for _, out := range r.Outputs {
			if out.Category != "logging" {
				continue
			}
			logs++
			decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
			pts, err := decoder.Decode(out.Payload)
			point.PutDecoder(decoder)
			if err != nil || len(pts) != 1 {
				t.Fatal(pts, err)
			}
			p := pts[0]
			if p.Name() != "windows_security" || p.GetTag("service") != "auth-api" || p.GetTag("host") != "h" || p.Get("message") != "processed message" {
				t.Fatal(p.LineProto())
			}
			if p.Get("zabbix_log_source") != "Microsoft-Windows-Security-Auditing" || p.Get("zabbix_logeventid") != int64(4625) || p.Get("zabbix_log_timestamp") != int64(1699999999) || p.Time().UnixNano() != 1700000001000000123 {
				t.Fatal(p.LineProto())
			}
			if p.GetTag("event_kind") != "" || p.Get("df_message") != nil || p.GetTag("source") != "" {
				t.Fatal("log record used event fields or conflicting source tag", p.LineProto())
			}
		}
	}
	kinds := eventKinds(t, results)
	if logs != 1 || len(kinds) != 1 || kinds[0] != "trigger_problem" {
		t.Fatal(logs, kinds)
	}
}

func TestLogRoutingMappingAndDurableConfigurationBinding(t *testing.T) {
	ctx := context.Background()
	e, old, dir := semanticEngine(t, config.Host{Items: []config.Item{{Key: "k", ValueType: "log", Source: "nginx", Service: "web"}}})
	value := "first"
	if _, failed, err := e.Store.Accept(ctx, old, "h", "", []wire.Value{{Key: "k", Value: &value, Clock: 1700000000}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	c := &config.Config{Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}, Items: []config.Item{{Key: "k", ValueType: "log", Source: "redis", Service: "cache"}}}}}
	next, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	value = "second"
	if _, failed, err := e.Store.Accept(ctx, next, "h", "", []wire.Value{{Key: "k", Value: &value, Clock: 1700000001}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	drainSemantic(t, e)
	e.Store.Close()
	reopened, err := store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	batch, err := reopened.Batch(ctx, "logging", 10)
	if err != nil || len(batch.IDs) != 2 {
		t.Fatal(batch, err)
	}
	decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	pts, err := decoder.Decode(batch.Payload)
	point.PutDecoder(decoder)
	if err != nil || len(pts) != 2 || pts[0].Name() != "nginx" || pts[0].GetTag("service") != "web" || pts[1].Name() != "redis" || pts[1].GetTag("service") != "cache" {
		t.Fatal(pts, err)
	}
}

func TestDiscoveredLogUsesExpandedOutputMapping(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Macros: map[string]string{"{$PREFIX}": "app"}, Items: []config.Item{{Key: "discover", ValueType: "text", Discovery: &config.Discovery{Lifetime: "1d", Prototypes: []config.Item{{Key: "log[{#NAME}]", ValueType: "log", Source: "{$PREFIX}_{#NAME}", Service: "svc-{#NAME}"}}}}}})
	feedSemantic(t, e, snap, "discover", `[{"{#NAME}":"nginx"}]`, 1700000000, 0)
	next, err := e.Store.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, next, "log[nginx]", "hello", 1700000001, 0)
	batch, err := e.Store.Batch(context.Background(), "logging", 10)
	if err != nil || len(batch.IDs) != 1 {
		t.Fatal(batch, err)
	}
	decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	pts, err := decoder.Decode(batch.Payload)
	point.PutDecoder(decoder)
	if err != nil || len(pts) != 1 || pts[0].Name() != "app_nginx" || pts[0].GetTag("service") != "svc-nginx" {
		t.Fatal(pts, err)
	}
}

func TestLogDestinationDefaultsAndReservedTagPrecedence(t *testing.T) {
	for _, tc := range []struct {
		host            config.Host
		item            config.Item
		source, service string
		bad             bool
	}{
		{item: config.Item{}, source: "zabbix_agent", service: "zabbix_agent"},
		{item: config.Item{Measurement: "legacy-log"}, source: "legacy-log", service: "legacy-log"},
		{host: config.Host{Tags: config.Tags{"source": {"host-log"}, "service": {"host-svc"}}}, item: config.Item{Tags: config.Tags{"source": {"item-log"}, "service": {"item-svc"}}}, source: "item-log", service: "item-svc"},
		{host: config.Host{Tags: config.Tags{"service": {"a", "b"}}}, bad: true},
		{host: config.Host{Tags: config.Tags{"service": {"a", "b"}}}, item: config.Item{Source: "app", Service: "one"}, source: "app", service: "one"},
		{item: config.Item{Source: "bad\nsource"}, bad: true},
	} {
		source, service, err := logDestination(&tc.host, tc.item)
		if (err != nil) != tc.bad || !tc.bad && (source != tc.source || service != tc.service) {
			t.Fatal(source, service, err, tc)
		}
	}
}
