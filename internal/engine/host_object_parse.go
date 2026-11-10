package engine

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var agentMAC = regexp.MustCompile(`\[([^\]]+)\]\s+([0-9a-fA-F:.-]+)`)

func (o *hostObservation) parse(value string) error {
	text := strings.TrimSpace(value)
	number := func() (uint64, error) { return strconv.ParseUint(text, 10, 64) }
	switch o.Key {
	case "agent.version":
		o.AgentVersion = text
	case "system.uname":
		parts := strings.Fields(text)
		if len(parts) == 0 {
			return fmt.Errorf("empty uname")
		}
		os := strings.ToLower(parts[0])
		if os == "linux" || os == "windows" || os == "darwin" || os == "freebsd" {
			o.Meta = map[string]string{"os": os}
			if len(parts) > 2 {
				o.Meta["kernel_release"] = parts[2]
			}
		}
	case "system.sw.arch":
		if text != "" {
			o.Meta = map[string]string{"arch": text}
		}
	case "system.cpu.num":
		n, err := number()
		if err != nil || n == 0 || n > math.MaxInt64 {
			return fmt.Errorf("invalid CPU count")
		}
		o.field("num_cpu", int64(n))
	case "system.boottime":
		n, err := number()
		if err != nil || n > math.MaxUint64/1000 {
			return fmt.Errorf("invalid boot time")
		}
		o.field("start_time", n*1000)
	case "system.cpu.util[,idle]":
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || n < 0 || n > 100 || math.IsNaN(n) {
			return fmt.Errorf("invalid CPU percentage")
		}
		o.field("cpu_usage", 100-n)
	case "system.cpu.load[all,avg5]":
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			return fmt.Errorf("invalid load")
		}
		o.field("load", n)
	case "vm.memory.size[total]", "system.swap.size[,total]":
		n, err := number()
		if err != nil {
			return err
		}
		name := "memory_total"
		if strings.HasPrefix(o.Key, "system.swap") {
			name = "swap_total"
		}
		o.Mem = map[string]uint64{name: n}
	case "vm.memory.size[available]":
		n, err := number()
		if err != nil {
			return err
		}
		o.Available = &n
	case "vfs.file.contents[/proc/meminfo]":
		o.Mem = map[string]uint64{}
		parts := map[string]uint64{}
		for _, line := range strings.Split(text, "\n") {
			p := strings.Fields(line)
			if len(p) < 3 || p[2] != "kB" {
				continue
			}
			n, err := strconv.ParseUint(p[1], 10, 64)
			if err != nil || n > math.MaxUint64/1024 {
				return fmt.Errorf("invalid memory bytes")
			}
			n *= 1024
			parts[p[0]] = n
			switch p[0] {
			case "MemTotal:":
				o.Mem["memory_total"] = n
			case "SwapTotal:":
				o.Mem["swap_total"] = n
			case "MemAvailable:":
				v := n
				o.Available = &v
			}
		}
		if len(o.Mem) == 0 {
			return fmt.Errorf("missing memory counters")
		}
		// Match DataKit's pinned gopsutil definition, which differs from MemAvailable.
		total := parts["MemTotal:"]
		free, haveFree := parts["MemFree:"]
		buffers, haveBuffers := parts["Buffers:"]
		cached, haveCached := parts["Cached:"]
		reclaim := parts["SReclaimable:"]
		if total > 0 && haveFree && haveBuffers && haveCached && free <= total && buffers <= total-free && cached <= total-free-buffers && reclaim <= total-free-buffers-cached {
			used := total - free - buffers - cached - reclaim
			o.field("mem_used_percent", 100*float64(used)/float64(total))
		}
	case "vfs.file.contents[/etc/os-release]":
		o.Meta = map[string]string{}
		for _, line := range strings.Split(text, "\n") {
			p := strings.SplitN(line, "=", 2)
			if len(p) != 2 {
				continue
			}
			v := strings.Trim(p[1], "\"'")
			switch p[0] {
			case "ID":
				o.Meta["platform"] = v
			case "ID_LIKE":
				if words := strings.Fields(v); len(words) > 0 {
					o.Meta["platform_family"] = words[0]
				}
			case "VERSION_ID":
				o.Meta["platform_version"] = v
			}
		}
	case "vfs.file.contents[/proc/sys/kernel/osrelease]":
		o.Meta = map[string]string{"kernel_release": text}
	case "vfs.file.contents[/proc/cpuinfo]":
		o.CPU = []hostCPU{}
		for _, block := range strings.Split(text, "\n\n") {
			cpu := hostCPU{}
			for _, line := range strings.Split(block, "\n") {
				p := strings.SplitN(line, ":", 2)
				if len(p) != 2 {
					continue
				}
				v := strings.TrimSpace(p[1])
				switch strings.TrimSpace(p[0]) {
				case "vendor_id":
					cpu.Vendor = v
				case "model name", "Processor":
					cpu.Model = v
				case "cpu cores":
					cpu.Cores, _ = strconv.ParseInt(v, 10, 64)
				case "cpu MHz":
					cpu.Mhz, _ = strconv.ParseFloat(v, 64)
				case "cache size":
					fields := strings.Fields(v)
					if len(fields) > 0 {
						cpu.Cache, _ = strconv.ParseInt(fields[0], 10, 64)
					}
				}
			}
			if cpu.Vendor != "" || cpu.Model != "" {
				if math.IsNaN(cpu.Mhz) || math.IsInf(cpu.Mhz, 0) || cpu.Mhz < 0 {
					return fmt.Errorf("invalid CPU frequency")
				}
				o.CPU = append(o.CPU, cpu)
			}
		}
	case "vfs.fs.get":
		return o.parseFilesystems(text)
	case "system.hw.macaddr[all,full]":
		o.Net = []hostNet{}
		for _, match := range agentMAC.FindAllStringSubmatch(text, -1) {
			if match[1] == "lo" {
				continue
			}
			mac, err := net.ParseMAC(match[2])
			if err != nil {
				return err
			}
			o.Net = append(o.Net, hostNet{Name: match[1], MAC: mac.String()})
		}
	case "net.if.discovery":
		var rows []map[string]any
		if strings.HasPrefix(text, "{") {
			var wrapper struct {
				Data []map[string]any `json:"data"`
			}
			if err := json.Unmarshal([]byte(text), &wrapper); err != nil {
				return err
			}
			rows = wrapper.Data
		} else if err := json.Unmarshal([]byte(text), &rows); err != nil {
			return err
		}
		if rows == nil {
			return fmt.Errorf("missing interface discovery array")
		}
		o.Net = []hostNet{}
		for _, row := range rows {
			if name, ok := row["{#IFNAME}"].(string); ok && name != "" && name != "lo" {
				n := hostNet{Name: name}
				if mac, ok := row["{#MACADDRESS}"].(string); ok {
					n.MAC = mac
				}
				o.Net = append(o.Net, n)
			}
		}
	case "vfs.file.contents[/proc/net/if_inet6]":
		o.Net = []hostNet{}
		for _, line := range strings.Split(text, "\n") {
			p := strings.Fields(line)
			if len(p) < 6 || p[5] == "lo" {
				continue
			}
			b, err := hex.DecodeString(p[0])
			if err != nil || len(b) != 16 {
				return fmt.Errorf("invalid IPv6")
			}
			ip := net.IP(b)
			if !ip.IsGlobalUnicast() {
				continue
			}
			o.Net = append(o.Net, hostNet{Name: p[5], IP6: ip.String(), IP6All: []string{ip.String()}})
		}
	case "vfs.file.contents[/proc/net/fib_trie]":
		candidate := ""
		for _, line := range strings.Split(text, "\n") {
			cols := strings.Fields(line)
			if len(cols) == 0 {
				continue
			}
			if strings.Contains(line, "host LOCAL") && candidate != "" {
				o.IP = candidate
				break
			}
			candidate = ""
			if ip := net.ParseIP(cols[len(cols)-1]); ip != nil && ip.To4() != nil && ip.IsGlobalUnicast() {
				candidate = ip.String()
			}
		}
	case "vfs.file.contents[/proc/mounts]":
		o.Mounts = map[string]string{}
		unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
		for _, line := range strings.Split(text, "\n") {
			p := strings.Fields(line)
			if len(p) >= 3 {
				o.Mounts[unescape.Replace(p[1])] = unescape.Replace(p[0])
			}
		}
	case "vfs.file.contents[/proc/net/dev]":
		o.Counters = map[string]uint64{"net_recv_bytes": 0, "net_send_bytes": 0}
		o.Devices = map[string][2]uint64{}
		rows := 0
		for _, line := range strings.Split(text, "\n") {
			p := strings.SplitN(line, ":", 2)
			if len(p) != 2 {
				continue
			}
			cols := strings.Fields(p[1])
			if len(cols) < 16 {
				return fmt.Errorf("invalid interface counters")
			}
			rows++
			if strings.TrimSpace(p[0]) == "lo" {
				continue
			}
			var device [2]uint64
			for i, key := range []string{"net_recv_bytes", "net_send_bytes"} {
				n, err := strconv.ParseUint(cols[i*8], 10, 64)
				if err != nil || o.Counters[key] > math.MaxUint64-n {
					return fmt.Errorf("invalid network counter")
				}
				o.Counters[key] += n
				device[i] = n
			}
			o.Devices[strings.TrimSpace(p[0])] = device
		}
		if rows == 0 {
			return fmt.Errorf("missing interface counters")
		}
	case "vfs.file.contents[/proc/diskstats]":
		o.Counters = map[string]uint64{"diskio_read_bytes": 0, "diskio_write_bytes": 0}
		o.Devices = map[string][2]uint64{}
		for _, line := range strings.Split(text, "\n") {
			p := strings.Fields(line)
			if len(p) < 14 {
				continue
			}
			var device [2]uint64
			for i, key := range []string{"diskio_read_bytes", "diskio_write_bytes"} {
				n, err := strconv.ParseUint(p[5+i*4], 10, 64)
				if err != nil || n > math.MaxUint64/512 || o.Counters[key] > math.MaxUint64-n*512 {
					return fmt.Errorf("invalid disk counter")
				}
				o.Counters[key] += n * 512
				device[i] = n * 512
			}
			o.Devices[p[2]] = device
		}
		if len(o.Devices) == 0 {
			return fmt.Errorf("missing disk counters")
		}
	}
	return nil
}
func (o *hostObservation) parseFilesystems(text string) error {
	type stats struct {
		Total, Used, Free *uint64
		PUsed             *float64
	}
	var rows []struct {
		FSName string `json:"fsname"`
		FSType string `json:"fstype"`
		Bytes  *stats `json:"bytes"`
		Inodes *stats `json:"inodes"`
	}
	if err := json.Unmarshal([]byte(text), &rows); err != nil {
		return err
	}
	if rows == nil {
		return fmt.Errorf("missing filesystem array")
	}
	o.Disk = []hostDisk{}
	for _, row := range rows {
		switch row.FSType {
		case "tmpfs", "autofs", "binfmt_misc", "devpts", "fuse.lxcfs", "overlay", "proc", "squashfs", "sysfs":
			continue
		}
		d := hostDisk{Mount: row.FSName, FSType: row.FSType}
		if row.Bytes != nil {
			d.Total, d.Used, d.Free, d.UsedPercent = row.Bytes.Total, row.Bytes.Used, row.Bytes.Free, row.Bytes.PUsed
		}
		if row.Inodes != nil {
			d.InodesTotal, d.InodesUsed, d.InodesFree, d.InodesUsedPercent = row.Inodes.Total, row.Inodes.Used, row.Inodes.Free, row.Inodes.PUsed
		}
		if d.Mount == "" {
			return fmt.Errorf("missing mount point")
		}
		if strings.Contains(d.Mount, ":") {
			d.Device = d.Mount
		}
		if d.UsedPercent != nil && (*d.UsedPercent < 0 || *d.UsedPercent > 100) {
			return fmt.Errorf("invalid disk percentage")
		}
		o.Disk = append(o.Disk, d)
	}
	return nil
}
func sortedHostNetworks(values map[string]hostNet) []hostNet {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]hostNet, 0, len(names))
	for _, name := range names {
		out = append(out, values[name])
	}
	return out
}
