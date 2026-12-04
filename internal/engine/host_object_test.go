package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func hostObjectEngine(t *testing.T) (*Engine, *config.Snapshot, string) {
	t.Helper()
	c := &config.Config{HostObjects: &config.HostObjects{Interval: "10s"}, Hosts: []config.Host{{Name: "remote", Allowed: []string{"127.0.0.1"}, Tags: config.Tags{"name": {"wrong"}, "host": {"wrong"}, "message": {"wrong"}}, Items: []config.Item{{Key: "system.cpu.num", ValueType: "uint", Preprocessing: []config.Step{{Type: "MULTIPLIER", Params: []string{"100"}}}}}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if err = Validate(snap); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	db, err := store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err = db.Apply(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: db}, snap, dir
}
func hostObjectPush(t *testing.T, e *Engine, snap *config.Snapshot, key, value string, clock int64, state int) {
	t.Helper()
	ctx := context.Background()
	if _, failed, err := e.Store.Accept(ctx, snap, "remote", "", []wire.Value{{Key: key, Value: &value, Clock: clock, State: state}}); err != nil || failed != 0 {
		t.Fatal(failed, err, key)
	}
	drainSemantic(t, e)
}
func hostObjectPoints(t *testing.T, e *Engine, snap *config.Snapshot, clock int64) []*point.Point {
	t.Helper()
	ctx := context.Background()
	if err := e.Store.QueueHostObjects(ctx, snap, clock); err != nil {
		t.Fatal(err)
	}
	drainSemantic(t, e)
	batch, err := e.Store.Batch(ctx, "object", 10)
	if err != nil {
		t.Fatal(err)
	}
	dec := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(dec)
	pts, err := dec.Decode(batch.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return pts
}
func TestHostObjectContractUsesAgentFactsAndRawReusableSamples(t *testing.T) {
	e, snap, _ := hostObjectEngine(t)
	clock := int64(1700000000)
	values := map[string]string{
		"system.uname": "Linux remote 6.8.0 generic x86_64", "system.sw.arch": "x86_64", "agent.version": "7.4.16", "system.cpu.num": "4", "system.boottime": "1699999900", "system.cpu.util[,idle]": "80", "system.cpu.load[all,avg5]": "2.5",
		"vfs.file.contents[/proc/meminfo]":      "MemTotal: 1024 kB\nMemAvailable: 256 kB\nSwapTotal: 512 kB\nMemFree: 128 kB\nBuffers: 64 kB\nCached: 128 kB\nSReclaimable: 64 kB",
		"vfs.file.contents[/proc/cpuinfo]":      "processor : 0\nvendor_id : GenuineIntel\nmodel name : Fixture CPU\ncpu cores : 2\ncpu MHz : 1000\ncache size : 4096 KB",
		"vfs.fs.get":                            `[{"fsname":"/data","fstype":"ext4","bytes":{"total":1000,"used":250,"free":750,"pused":25},"inodes":{"total":100,"used":10,"free":90,"pused":10}}]`,
		"vfs.file.contents[/proc/mounts]":       "/dev/sda1 /data ext4 rw 0 0",
		"system.hw.macaddr[all,full]":           "[eth0] 00:11:22:33:44:55",
		"net.if.discovery":                      `[{"{#IFNAME}":"eth0"}]`,
		"vfs.file.contents[/proc/net/if_inet6]": "20010db8000000000000000000000010 02 40 00 80 eth0",
		"vfs.file.contents[/proc/net/dev]":      "eth0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0",
		"vfs.file.contents[/proc/diskstats]":    "8 0 sda 1 0 10 1 1 0 20 1 0 1 1",
		"vfs.file.contents[/etc/os-release]":    "ID=debian\nID_LIKE=\"\"\nVERSION_ID=12",
	}
	for key, value := range values {
		hostObjectPush(t, e, snap, key, value, clock, 0)
	}
	hostObjectPush(t, e, snap, "vfs.file.contents[/proc/net/dev]", "eth0: 2000 1 0 0 0 0 0 0 4000 1 0 0 0 0 0 0", clock+10, 0)
	hostObjectPush(t, e, snap, "vfs.file.contents[/proc/diskstats]", "8 0 sda 1 0 20 1 1 0 40 1 0 1 1", clock+10, 0)
	pts := hostObjectPoints(t, e, snap, clock+11)
	if len(pts) != 1 {
		t.Fatal(pts)
	}
	p := pts[0]
	if p.Name() != "HOST" || p.GetTag("host") != "remote" || p.GetTag("name") != "remote" || p.GetTag("os") != "linux" || p.GetTag("arch") != "x86_64" {
		t.Fatal(p.LineProto())
	}
	for field, want := range map[string]any{"num_cpu": int64(4), "start_time": uint64(1699999900000), "cpu_usage": float64(20), "mem_used_percent": float64(62.5), "load": float64(2.5), "disk_total": uint64(1000), "disk_used_percent": float64(25), "net_recv_bytes_per_sec": int64(100), "net_send_bytes_per_sec": int64(200), "diskio_read_bytes_per_sec": int64(512), "diskio_write_bytes_per_sec": int64(1024)} {
		if p.Get(field) != want {
			t.Fatal(field, p.Get(field), want, p.LineProto())
		}
	}
	if p.Get("datakit_ver") != nil || p.Get("is_docker") != nil || p.Get("logging_level") != nil {
		t.Fatal("proxy-local facts were attributed to Agent")
	}
	var message struct {
		Host struct {
			Meta map[string]any    `json:"meta"`
			CPU  []hostCPU         `json:"cpu"`
			Mem  map[string]uint64 `json:"mem"`
			Net  []hostNet         `json:"net"`
			Disk []hostDisk        `json:"disk"`
		}
		Collectors []struct{ Name, Version string }
	}
	if err := json.Unmarshal([]byte(p.Get("message").(string)), &message); err != nil {
		t.Fatal(err)
	}
	if message.Host.Meta["host_name"] != "remote" || message.Host.Meta["boot_time"] != float64(1699999900) || message.Host.Meta["platform"] != "debian" || len(message.Host.CPU) != 1 || message.Host.CPU[0].Model != "Fixture CPU" || message.Host.Mem["memory_total"] != 1048576 || len(message.Host.Disk) != 1 || message.Host.Disk[0].Device != "/dev/sda1" || len(message.Host.Net) != 1 || message.Host.Net[0].IP6 != "2001:db8::10" || message.Host.Net[0].MAC != "00:11:22:33:44:55" || message.Collectors[0].Version != "7.4.16" {
		t.Fatal(p.Get("message"))
	}
	metric, err := e.Store.Batch(context.Background(), "metric", 10)
	if err != nil {
		t.Fatal(err)
	}
	dec := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	metrics, err := dec.Decode(metric.Payload)
	point.PutDecoder(dec)
	if err != nil || len(metrics) != 1 || metrics[0].Get("system.cpu.num") != uint64(400) {
		t.Fatal(metrics, err)
	}
}

func TestHostObjectQueueAndObservationsSurviveRestartAndRejectLateValues(t *testing.T) {
	e, snap, dir := hostObjectEngine(t)
	ctx := context.Background()
	clock := int64(1700000000)
	hostObjectPush(t, e, snap, "system.cpu.num", "4", clock, 0)
	hostObjectPush(t, e, snap, "system.cpu.num", "99", clock-1, 0)
	if err := e.Store.QueueHostObjects(ctx, snap, clock+1); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.QueueHostObjects(ctx, snap, clock+1); err != nil {
		t.Fatal(err)
	}
	e.Store.Close()
	db, err := store.Open(dir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e = &Engine{Store: db}
	status, err := db.Status(ctx)
	if err != nil || status["inbox"] != 1 {
		t.Fatal(status, err)
	}
	pts := hostObjectPoints(t, e, snap, clock+2)
	if len(pts) != 1 || pts[0].Get("num_cpu") != int64(4) {
		t.Fatal(pts)
	}
	batch, _ := db.Batch(ctx, "object", 10)
	if err = db.Delivered(ctx, batch.IDs); err != nil {
		t.Fatal(err)
	}
	hostObjectPush(t, e, snap, "system.cpu.num", "not supported", clock+12, 1)
	pts = hostObjectPoints(t, e, snap, clock+13)
	if len(pts) != 1 || pts[0].Get("num_cpu") != nil {
		t.Fatal("unknown CPU count became stale or zero", pts)
	}
}

func TestHostObjectCountersResetPerDeviceAndDoNotEnterTemplateAggregates(t *testing.T) {
	e, snap, _ := hostObjectEngine(t)
	ctx := context.Background()
	clock := int64(1700000000)
	snap.Hosts[0].Items = append(snap.Hosts[0].Items, config.Item{Key: "user.count", Mode: "calculated", ValueType: "uint", Delay: "60s", History: "7d", Formula: "item_count(//*)"})
	snap.Hash = "host-object-aggregate-regression"
	if err := e.Store.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if err := e.Schedule(ctx, snap, clock); err != nil {
		t.Fatal(err)
	}
	results := drainSemantic(t, e)
	found := false
	for _, r := range results {
		for _, s := range r.History {
			if s.Value == "2" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("automatic checks changed user item_count", results)
	}
	source := "vfs.file.contents[/proc/net/dev]"
	hostObjectPush(t, e, snap, source, "eth0: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0\neth1: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0", clock, 0)
	hostObjectPush(t, e, snap, source, "eth0: 0 1 0 0 0 0 0 0 0 1 0 0 0 0 0 0\neth1: 1000 1 0 0 0 0 0 0 1000 1 0 0 0 0 0 0", clock+10, 0)
	pts := hostObjectPoints(t, e, snap, clock+11)
	if len(pts) != 1 || pts[0].Get("net_recv_bytes_per_sec") != nil {
		t.Fatal("one NIC reset created a rate spike", pts)
	}
	batch, _ := e.Store.Batch(ctx, "object", 10)
	if err := e.Store.Delivered(ctx, batch.IDs); err != nil {
		t.Fatal(err)
	}
	hostObjectPush(t, e, snap, source, "eth0: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0\neth1: 1100 1 0 0 0 0 0 0 1100 1 0 0 0 0 0 0", clock+20, 0)
	pts = hostObjectPoints(t, e, snap, clock+22)
	if len(pts) != 1 || pts[0].Get("net_recv_bytes_per_sec") != int64(20) {
		t.Fatal(pts)
	}
}
