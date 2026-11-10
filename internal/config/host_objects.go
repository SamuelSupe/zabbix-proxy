package config

import (
	"fmt"
	"time"
)

type HostObjects struct {
	Enabled  *bool  `yaml:"enabled" json:"enabled,omitempty"`
	Interval string `yaml:"interval" json:"interval"`
}

func (p *HostObjects) Validate() error {
	if p == nil {
		return nil
	}
	if p.Interval == "" {
		p.Interval = "60s"
	}
	d, err := Duration(p.Interval)
	if err != nil || d < 10*time.Second || d > 24*time.Hour || d%time.Second != 0 {
		return fmt.Errorf("host_objects.interval must be whole seconds between 10s and 24h")
	}
	return nil
}

// Supplemental checks use only standard Agent keys, never remote commands. User
// definitions win by full key, including disabled definitions and preprocessing.
func PrepareHostObjects(s *Snapshot) {
	previous := map[string]map[string]Item{}
	for hi := range s.Hosts {
		h := &s.Hosts[hi]
		kept := make([]Item, 0, len(h.Items))
		previous[h.Name] = map[string]Item{}
		for _, it := range h.Items {
			if it.HostObjectItem {
				previous[h.Name][it.Key] = it
			} else {
				kept = append(kept, it)
			}
		}
		h.Items = kept
	}
	if s.HostObjects == nil || !Active(s.HostObjects.Enabled) {
		return
	}
	for hi := range s.Hosts {
		h := &s.Hosts[hi]
		if !Active(h.Enabled) || len(h.SNMPInterfaces) > 0 && !HasAgentItems(*h) {
			continue
		}
		mode := "active"
		hasAgent := false
		keys := map[string]bool{}
		for _, it := range h.Items {
			keys[it.Key] = true
			if !it.HostObjectItem && (it.Mode == "active" || it.Mode == "passive") {
				if !hasAgent {
					mode = it.Mode
				}
				hasAgent = true
				if Active(it.Enabled) {
					mode = it.Mode
					if it.Mode == "active" {
						break
					}
				}
			}
		}
		// Build the complete set even when an active item was found early.
		for _, it := range h.Items {
			keys[it.Key] = true
		}
		for _, spec := range HostObjectChecks {
			if keys[spec.Key] {
				continue
			}
			it := spec
			it.ID = previous[h.Name][spec.Key].ID
			it.Mode = mode
			it.Delay = s.HostObjects.Interval
			it.Timeout = "3s"
			it.History = "0"
			it.Trends = "0"
			it.OriginalKey = it.Key
			it.SemanticsVersion = h.SemanticsVersion
			it.HostObjectItem = true
			h.Items = append(h.Items, it)
		}
	}
}

var HostObjectChecks = []Item{
	{Key: "agent.version", ValueType: "text"},
	{Key: "system.uname", ValueType: "text"},
	{Key: "system.sw.arch", ValueType: "text"},
	{Key: "system.cpu.num", ValueType: "uint"},
	{Key: "system.boottime", ValueType: "uint"},
	{Key: "system.cpu.util[,idle]", ValueType: "float"},
	{Key: "system.cpu.load[all,avg5]", ValueType: "float"},
	{Key: "vm.memory.size[total]", ValueType: "uint"},
	{Key: "vm.memory.size[available]", ValueType: "uint"},
	{Key: "system.swap.size[,total]", ValueType: "uint"},
	{Key: "vfs.fs.get", ValueType: "text"},
	{Key: "net.if.discovery", ValueType: "text"},
	{Key: "system.hw.macaddr[all,full]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/cpuinfo]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/meminfo]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/net/dev]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/net/fib_trie]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/diskstats]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/mounts]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/net/if_inet6]", ValueType: "text"},
	{Key: "vfs.file.contents[/etc/os-release]", ValueType: "text"},
	{Key: "vfs.file.contents[/proc/sys/kernel/osrelease]", ValueType: "text"},
}
