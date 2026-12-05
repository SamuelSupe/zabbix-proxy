package gateway

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
)

type trapItemEntry struct {
	item    config.Item
	pattern string
}

type trapRoute struct {
	host      *config.Host
	iface     *config.SNMPInterface
	items     []trapItemEntry
	fallbacks []config.Item
}

func (r *trapRoute) hasItems() bool {
	return len(r.items) > 0 || len(r.fallbacks) > 0
}

func (r *trapRoute) matchItems(message string) []config.Item {
	var matched []config.Item
	for _, entry := range r.items {
		ok, err := config.MatchRegularExpression(r.host.RegularExpressions, entry.pattern, message, false)
		if err == nil && ok {
			matched = append(matched, entry.item)
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return r.fallbacks
}

type trapPrefix struct {
	prefix netip.Prefix
	routes []int
}

type trapPeerIndex struct {
	routes       []trapRoute
	exact        map[netip.Addr][]int
	prefixes     []trapPrefix
	names        map[string][]int
	hasHostnames bool
}

func indexTrapPeers(snapshot *config.Snapshot) trapPeerIndex {
	index := trapPeerIndex{exact: make(map[netip.Addr][]int), names: make(map[string][]int)}
	prefixes := make(map[netip.Prefix][]int)
	for i := range snapshot.Hosts {
		host := &snapshot.Hosts[i]
		if !config.Active(host.Enabled) {
			continue
		}
		var byIface map[string][]trapItemEntry
		var fallbacksByIface map[string][]config.Item
		for _, item := range host.Items {
			if item.Mode != "snmptrap" || !config.Active(item.Enabled) {
				continue
			}
			selected, err := config.SNMPForItem(*host, item)
			if err != nil {
				continue
			}
			name, args, err := snmp.Parameters(item.Key)
			if err != nil {
				continue
			}
			if name == "snmptrap.fallback" {
				if fallbacksByIface == nil {
					fallbacksByIface = make(map[string][]config.Item)
				}
				fallbacksByIface[selected.ID] = append(fallbacksByIface[selected.ID], item)
			} else if len(args) == 1 {
				if byIface == nil {
					byIface = make(map[string][]trapItemEntry)
				}
				byIface[selected.ID] = append(byIface[selected.ID], trapItemEntry{item: item, pattern: args[0]})
			}
		}
		for j := range host.SNMPInterfaces {
			iface := &host.SNMPInterfaces[j]
			sources := trapSources(*iface)
			if len(sources) == 0 {
				continue
			}
			route := len(index.routes)
			tr := trapRoute{
				host:      host,
				iface:     iface,
				items:     byIface[iface.ID],
				fallbacks: fallbacksByIface[iface.ID],
			}
			index.routes = append(index.routes, tr)
			for _, source := range sources {
				if addr, err := netip.ParseAddr(source); err == nil && addr.Zone() == "" {
					addr = addr.Unmap()
					index.exact[addr] = addTrapRoute(index.exact[addr], route)
				} else if prefix, err := netip.ParsePrefix(source); err == nil {
					if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
						prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
					}
					prefix = prefix.Masked()
					prefixes[prefix] = addTrapRoute(prefixes[prefix], route)
				} else {
					key := strings.ToLower(source)
					index.names[key] = addTrapRoute(index.names[key], route)
					if tr.hasItems() {
						index.hasHostnames = true
					}
				}
			}
		}
	}
	for prefix, routes := range prefixes {
		index.prefixes = append(index.prefixes, trapPrefix{prefix, routes})
	}
	return index
}

func addTrapRoute(routes []int, route int) []int {
	if len(routes) == 0 || routes[len(routes)-1] != route {
		return append(routes, route)
	}
	return routes
}

func (i *trapPeerIndex) match(addr netip.Addr, peers *trapPeerCache) []int {
	routes := i.exact[addr]
	combined := false
	add := func(matched []int) {
		if len(matched) == 0 {
			return
		}
		if len(routes) == 0 {
			routes = matched
			return
		}
		if !combined {
			routes = slices.Clone(routes)
			combined = true
		}
		routes = append(routes, matched...)
	}
	for _, p := range i.prefixes {
		if p.prefix.Contains(addr) {
			add(p.routes)
		}
	}
	if resolved := peers.byIP.Load(); resolved != nil {
		for _, name := range (*resolved)[addr] {
			add(i.names[strings.ToLower(name)])
		}
	}
	if combined {
		// Overlapping sources still route once per interface in snapshot order.
		slices.Sort(routes)
		routes = slices.Compact(routes)
	}
	return routes
}

func (i *trapPeerIndex) matchSource(source string, peers *trapPeerCache) []int {
	if ip := net.ParseIP(strings.Trim(source, "[]")); ip != nil {
		if addr, ok := netip.AddrFromSlice(ip); ok {
			return i.match(addr.Unmap(), peers)
		}
		return nil
	}
	return i.names[strings.ToLower(source)]
}

type trapReceiverConfig struct {
	snapshot *config.Snapshot
	index    trapPeerIndex
	codec    *gosnmp.GoSNMP
	files    map[string]string
	checked  time.Time
}

func (t *trapReceiverConfig) refresh(g *Gateway, snapshot *config.Snapshot, now time.Time) {
	changed := t.snapshot != snapshot
	if changed {
		t.snapshot = snapshot
		t.index = indexTrapPeers(snapshot)
		t.files = nil
		for _, host := range snapshot.Hosts {
			if !config.Active(host.Enabled) {
				continue
			}
			for _, iface := range host.SNMPInterfaces {
				if iface.Version != "3" {
					continue
				}
				for _, path := range []string{iface.CommunityFile, iface.AuthPassphraseFile, iface.PrivPassphraseFile} {
					if path != "" {
						if t.files == nil {
							t.files = make(map[string]string)
						}
						t.files[path] = ""
					}
				}
			}
		}
	} else if len(t.files) == 0 || now.Sub(t.checked) < 5*time.Second {
		return
	}
	t.checked = now
	for path, old := range t.files {
		if value := g.readTrapCredential(path); value != old {
			t.files[path] = value
			changed = true
		}
	}
	if changed {
		t.codec = trapCodec(snapshot, func(path string) string { return t.files[path] })
	}
}

func (t *trapReceiverConfig) decode(datagram trapDatagram, peers *trapPeerCache) (*gosnmp.SnmpPacket, []int) {
	if t.snapshot == nil {
		return nil, nil
	}
	addr, ok := netip.AddrFromSlice(datagram.peer.IP)
	if !ok {
		return nil, nil
	}
	routes := t.index.match(addr.Unmap(), peers)
	if len(routes) == 0 {
		return nil, nil
	}
	packet, err := decodeTrap(t.codec, datagram.data)
	if err != nil {
		return nil, nil
	}
	return packet, routes
}
