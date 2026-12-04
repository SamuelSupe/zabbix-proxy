package engine

import (
	"context"
	"reflect"
	"testing"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
)

func TestMapMetricKey(t *testing.T) {
	tests := []struct {
		key, prototype, measurement, field string
		tags                               map[string]string
	}{
		{"system.cpu.load[all,avg1]", "", "system", "system.cpu.load.all.avg1", map[string]string{}},
		{"vm.memory.size[available]", "", "vm", "vm.memory.size.available", map[string]string{}},
		{"system.uptime", "", "system", "system.uptime", map[string]string{}},
		{"agent", "", "agent", "agent", map[string]string{}},
		{"net.if.in[eth0,bytes]", "net.if.in[{#IFNAME},bytes]", "net", "net.if.in.bytes", map[string]string{"ifname": "eth0"}},
		{`vfs.fs.size["/a,b",used]`, `vfs.fs.size["{#FSNAME}",used]`, "vfs", "vfs.fs.size.used", map[string]string{"fsname": "/a,b"}},
		{"system.cpu.util[,idle,avg1]", "", "system", "system.cpu.util.idle.avg1", map[string]string{}},
		{"net.if.status[ifOperStatus.7]", "net.if.status[ifOperStatus.{#SNMPINDEX}]", "net", "net.if.status", map[string]string{"snmpindex": "7"}},
	}
	for _, tt := range tests {
		m, f, tags := mapMetricKey(tt.key, tt.prototype)
		if m != tt.measurement || f != tt.field || !reflect.DeepEqual(tags, tt.tags) {
			t.Errorf("%s: got %q %q %#v", tt.key, m, f, tags)
		}
	}
}

func TestDiscoveryMetricMappingEndToEnd(t *testing.T) {
	var imported config.Config
	err := imported.ImportBytes([]byte(`zabbix_export:
  version: '7.0'
  templates:
  - template: Example
    discovery_rules:
    - key: net.if.discovery
      type: ZABBIX_ACTIVE
      delay: 60s
      lifetime: 1d
      item_prototypes:
      - key: 'net.if.in[{#IFNAME},bytes]'
        type: ZABBIX_ACTIVE
        value_type: UNSIGNED
`))
	if err != nil {
		t.Fatal(err)
	}
	e, snap, _ := semanticEngine(t, config.Host{Tags: config.Tags{"zabbix_proxy": {"true"}}, Items: imported.Templates[0].Items})
	feedSemantic(t, e, snap, "net.if.discovery", `[{"{#IFNAME}":"eth0"}]`, 1700000000, 0)
	current, err := e.Store.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	feedSemantic(t, e, current, "net.if.in[eth0,bytes]", "123", 1700000001, 0)
	batch, err := e.Store.Batch(context.Background(), "metric", 10)
	if err != nil {
		t.Fatal(err)
	}
	decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(decoder)
	points, err := decoder.Decode(batch.Payload)
	if err != nil || len(points) != 1 {
		t.Fatal(points, err)
	}
	p := points[0]
	if p.Name() != "net" || p.Get("net.if.in.bytes") != uint64(123) || p.GetTag("ifname") != "eth0" || p.GetTag("item_key") != "net.if.in[eth0,bytes]" || p.GetTag("zabbix_proxy") != "true" {
		t.Fatal(p.LineProto())
	}
}
