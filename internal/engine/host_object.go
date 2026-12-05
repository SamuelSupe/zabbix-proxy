package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type hostCPU struct {
	Vendor string  `json:"vendor_id,omitempty"`
	Model  string  `json:"module_name,omitempty"`
	Cores  int64   `json:"cores,omitempty"`
	Mhz    float64 `json:"mhz,omitempty"`
	Cache  int64   `json:"cache_size,omitempty"`
}
type hostDisk struct {
	Device            string   `json:"device,omitempty"`
	Mount             string   `json:"mountpoint"`
	FSType            string   `json:"fstype"`
	Total             *uint64  `json:"total,omitempty"`
	Used              *uint64  `json:"used,omitempty"`
	Free              *uint64  `json:"free,omitempty"`
	UsedPercent       *float64 `json:"used_percent,omitempty"`
	InodesTotal       *uint64  `json:"inodes_total,omitempty"`
	InodesUsed        *uint64  `json:"inodes_used,omitempty"`
	InodesFree        *uint64  `json:"inodes_free,omitempty"`
	InodesUsedPercent *float64 `json:"inodes_used_percent,omitempty"`
}
type hostNet struct {
	Name   string   `json:"name"`
	MTU    *int64   `json:"mtu,omitempty"`
	MAC    string   `json:"mac,omitempty"`
	Flags  []string `json:"flags,omitempty"`
	IP4    string   `json:"ip4,omitempty"`
	IP6    string   `json:"ip6,omitempty"`
	IP4All []string `json:"ip4_all,omitempty"`
	IP6All []string `json:"ip6_all,omitempty"`
}
type hostObservation struct {
	Key                 string
	Clock, NS           int64
	Fields              map[string]json.RawMessage `json:",omitempty"`
	Meta                map[string]string          `json:",omitempty"`
	Mem                 map[string]uint64          `json:",omitempty"`
	Available           *uint64                    `json:",omitempty"`
	CPU                 []hostCPU                  `json:",omitempty"`
	Disk                []hostDisk                 `json:",omitempty"`
	Net                 []hostNet                  `json:",omitempty"`
	Mounts              map[string]string          `json:",omitempty"`
	Devices             map[string][2]uint64       `json:",omitempty"`
	Counters            map[string]uint64          `json:",omitempty"`
	IP                  string                     `json:",omitempty"`
	AgentVersion, Error string                     `json:",omitempty"`
}

func hostObservationKey(id int64) string { return fmt.Sprintf("hostobject:sample:%d", id) }

var hostObjectKeys = func() map[string]bool {
	keys := make(map[string]bool, len(config.HostObjectChecks))
	for _, it := range config.HostObjectChecks {
		keys[it.Key] = true
	}
	return keys
}()

func hostObjectKey(key string) bool { return hostObjectKeys[key] }

func (o *hostObservation) field(name string, value any) {
	if o.Fields == nil {
		o.Fields = map[string]json.RawMessage{}
	}
	o.Fields[name], _ = json.Marshal(value)
}

func (e *Engine) observeHost(ctx context.Context, in *store.Input, it config.Item, r *store.Result) error {
	if !hostObjectKey(it.Key) || in.Value.Value == nil {
		return nil
	}
	if in.Value.Clock > time.Now().Unix()+300 {
		return nil
	}
	key := hostObservationKey(it.ID)
	raw, err := e.readState(ctx, key)
	if err != nil {
		return err
	}
	var old hostObservation
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), &old); err != nil {
			return err
		}
	}
	if old.Key == it.Key && (old.Clock > in.Value.Clock || old.Clock == in.Value.Clock && old.NS > in.Value.NS) {
		return nil
	}
	o := hostObservation{Key: it.Key, Clock: in.Value.Clock, NS: in.Value.NS}
	if in.Value.State != 0 {
		o.Error = "not supported"
	} else if err = o.parse(*in.Value.Value); err != nil {
		o = hostObservation{Key: it.Key, Clock: in.Value.Clock, NS: in.Value.NS, Error: "invalid Agent inventory value"}
	}
	if o.Error == "" && old.Key == o.Key && old.Error == "" && o.Clock > old.Clock {
		// Counters are never gauges. Resets, gaps and first observations establish a baseline.
		delta := o.Clock - old.Clock
		continuous := len(o.Devices) == len(old.Devices)
		for name, current := range o.Devices {
			previous, ok := old.Devices[name]
			continuous = continuous && ok && current[0] >= previous[0] && current[1] >= previous[1]
		}
		if delta <= 3600 && continuous {
			for name, current := range o.Counters {
				if previous, ok := old.Counters[name]; ok && current >= previous {
					rate := (current - previous) / uint64(delta)
					if rate <= math.MaxInt64 {
						o.field(name+"_per_sec", int64(rate))
					}
				}
			}
		}
	}
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	r.State[key] = string(b)
	return nil
}

func (e *Engine) hostObject(ctx context.Context, snap *config.Snapshot, in *store.Input, host *config.Host) (store.Result, error) {
	r := store.Result{State: map[string]string{"hostobject:queued:" + in.Host: ""}}
	if host == nil {
		return r, fmt.Errorf("host object references missing immutable configuration")
	}
	if snap.HostObjects == nil || !config.Active(snap.HostObjects.Enabled) || !config.Active(host.Enabled) {
		return r, nil
	}
	interval, err := config.Duration(snap.HostObjects.Interval)
	if err != nil {
		return r, err
	}
	fields := map[string]json.RawMessage{}
	meta := map[string]string{"host_name": host.Name}
	mem := map[string]uint64{}
	var available *uint64
	cpus := []hostCPU{}
	disks := []hostDisk{}
	interfaces := map[string]hostNet{}
	mounts := map[string]string{}
	agentVersion := ""
	observedIP := ""
	latest := int64(0)
	observations := 0
	var unavailable []string
	// Fixed source order makes fallback precedence independent of item IDs and import ordering.
	byKey := map[string]config.Item{}
	for _, it := range host.Items {
		if config.Active(it.Enabled) && (it.Mode == "active" || it.Mode == "passive") {
			byKey[it.Key] = it
		}
	}
	for _, spec := range config.HostObjectChecks {
		it, ok := byKey[spec.Key]
		if !ok {
			continue
		}
		raw, err := e.readState(ctx, hostObservationKey(it.ID))
		if err != nil {
			return r, err
		}
		if raw == "" {
			continue
		}
		var o hostObservation
		if err = json.Unmarshal([]byte(raw), &o); err != nil {
			return r, err
		}
		if o.Key != it.Key || o.Clock > in.Value.Clock || in.Value.Clock-o.Clock > int64(interval.Seconds())*3 {
			continue
		}
		if o.Error != "" {
			unavailable = append(unavailable, it.Key)
			continue
		}
		observations++
		if o.Clock > latest {
			latest = o.Clock
		}
		for k, v := range o.Fields {
			fields[k] = v
		}
		for k, v := range o.Meta {
			meta[k] = v
		}
		for k, v := range o.Mem {
			mem[k] = v
		}
		if o.Available != nil {
			available = o.Available
		}
		if o.CPU != nil {
			cpus = o.CPU
		}
		if o.Disk != nil {
			disks = o.Disk
		}
		for _, n := range o.Net {
			old := interfaces[n.Name]
			if old.Name == "" {
				old.Name = n.Name
			}
			if n.MAC != "" {
				old.MAC = n.MAC
			}
			if n.MTU != nil {
				old.MTU = n.MTU
			}
			if n.IP4 != "" || len(n.IP4All) > 0 {
				if old.IP4 == "" {
					if n.IP4 != "" {
						old.IP4 = n.IP4
					} else {
						old.IP4 = n.IP4All[0]
					}
				}
				old.IP4All = appendUniqueIPs(old.IP4All, n.IP4, n.IP4All)
			}
			if n.IP6 != "" || len(n.IP6All) > 0 {
				if old.IP6 == "" {
					if n.IP6 != "" {
						old.IP6 = n.IP6
					} else {
						old.IP6 = n.IP6All[0]
					}
				}
				old.IP6All = appendUniqueIPs(old.IP6All, n.IP6, n.IP6All)
			}
			interfaces[n.Name] = old
		}
		for k, v := range o.Mounts {
			mounts[k] = v
		}
		if o.IP != "" {
			observedIP = o.IP
		}
		if o.AgentVersion != "" {
			agentVersion = o.AgentVersion
		}
	}
	meta["host_name"] = host.Name
	if total, ok := mem["memory_total"]; ok && total > 0 && available != nil && *available <= total && fields["mem_used_percent"] == nil && meta["os"] != "linux" {
		fields["mem_used_percent"], _ = json.Marshal(100 * float64(total-*available) / float64(total))
	}
	var total, used uint64
	totalsKnown := len(disks) > 0
	for i := range disks {
		disk := &disks[i]
		if dev := mounts[disk.Mount]; dev != "" {
			disk.Device = dev
		}
		if disk.Total != nil && disk.Used != nil && total <= math.MaxUint64-*disk.Total && used <= math.MaxUint64-*disk.Used {
			total += *disk.Total
			used += *disk.Used
		} else {
			totalsKnown = false
		}
	}
	if totalsKnown {
		fields["disk_total"], _ = json.Marshal(total)
		if total > 0 && used <= total {
			fields["disk_used_percent"], _ = json.Marshal(100 * float64(used) / float64(total))
		}
	}
	nets := sortedHostNetworks(interfaces)
	tags := host.Tags.PointTags()
	// A HOST identity must correlate with metric/log host tags and must not be replaced by custom labels.
	tags["host"], tags["name"] = host.Name, host.Name
	for _, key := range []string{"os", "arch"} {
		if value := meta[key]; value != "" {
			tags[key] = value
		} else if len(host.Tags[key]) == 1 && tags[key] != "" {
			meta[key] = tags[key]
		} else {
			delete(tags, key)
		}
	}
	if tags["unicast_ip"] == "" {
		address, _, err := net.SplitHostPort(host.Address)
		if err == nil {
			if ip := net.ParseIP(address); ip != nil && ip.IsGlobalUnicast() {
				tags["unicast_ip"] = ip.String()
			}
		}
	}
	if tags["unicast_ip"] == "" && observedIP != "" {
		tags["unicast_ip"] = observedIP
	}
	if tags["unicast_ip"] == "" {
		for _, n := range nets {
			if ip := net.ParseIP(n.IP6); ip != nil && ip.IsGlobalUnicast() {
				tags["unicast_ip"] = n.IP6
				break
			}
		}
	}
	configMessage := map[string]any{}
	if ip := net.ParseIP(tags["unicast_ip"]); ip != nil && ip.IsGlobalUnicast() {
		configMessage["ip"] = ip.String()
	} else {
		delete(tags, "unicast_ip")
	}
	collector := map[string]any{"name": "zabbix_agent", "count": observations}
	if agentVersion != "" {
		collector["version"] = agentVersion
	}
	if latest != 0 {
		collector["last_time"] = latest
	}
	if len(unavailable) > 0 {
		collector["last_err"] = "Unsupported inventory keys: " + strings.Join(unavailable, ", ")
	}
	messageMeta := map[string]any{}
	for key, value := range meta {
		messageMeta[key] = value
	}
	if raw := fields["start_time"]; raw != nil {
		var milliseconds uint64
		if json.Unmarshal(raw, &milliseconds) == nil {
			messageMeta["boot_time"] = milliseconds / 1000
		}
	}
	message := map[string]any{"host": map[string]any{"meta": messageMeta, "cpu": cpus, "mem": mem, "net": nets, "disk": disks}, "collectors": []any{collector}, "config": configMessage}
	payload, err := json.Marshal(message)
	if err != nil {
		return r, err
	}
	// DataKit-owned fields cannot be shadowed by user tags or proxy-local facts.
	for _, key := range []string{"message", "start_time", "datakit_ver", "cpu_usage", "num_cpu", "mem_used_percent", "load", "disk_total", "disk_used_percent", "diskio_read_bytes_per_sec", "diskio_write_bytes_per_sec", "net_recv_bytes_per_sec", "net_send_bytes_per_sec", "logging_level", "is_docker"} {
		delete(tags, key)
	}
	kvs := point.NewTags(tags).Add("message", string(payload))
	for name, raw := range fields {
		var value any
		switch name {
		case "start_time", "disk_total":
			var n uint64
			if json.Unmarshal(raw, &n) != nil {
				continue
			}
			value = n
		case "num_cpu", "diskio_read_bytes_per_sec", "diskio_write_bytes_per_sec", "net_recv_bytes_per_sec", "net_send_bytes_per_sec":
			var n int64
			if json.Unmarshal(raw, &n) != nil {
				continue
			}
			value = n
		default:
			var n float64
			if json.Unmarshal(raw, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				continue
			}
			value = n
		}
		kvs = kvs.Set(name, value)
	}
	out, err := encode("object", "HOST", kvs, in.Value.Clock*1e9)
	if err != nil {
		return r, err
	}
	out.Stream = "host:" + host.Name
	r.Outputs = append(r.Outputs, out)
	return r, nil
}

func appendUniqueIPs(dst []string, primary string, all []string) []string {
	add := func(ip string) {
		if ip != "" && !slices.Contains(dst, ip) {
			dst = append(dst, ip)
		}
	}
	for _, ip := range all {
		add(ip)
	}
	add(primary)
	return dst
}
