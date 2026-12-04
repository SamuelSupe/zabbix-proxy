package gateway

import (
	"net/netip"
	"slices"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

type trapRoute struct {
	host  *config.Host
	iface *config.SNMPInterface
}

type trapPrefix struct {
	prefix netip.Prefix
	routes []int
}

type trapPeerIndex struct {
	routes   []trapRoute
	exact    map[netip.Addr][]int
	prefixes []trapPrefix
	names    map[string][]int
}

func indexTrapPeers(snapshot *config.Snapshot) trapPeerIndex {
	index := trapPeerIndex{exact: make(map[netip.Addr][]int), names: make(map[string][]int)}
	prefixes := make(map[netip.Prefix][]int)
	for i := range snapshot.Hosts {
		host := &snapshot.Hosts[i]
		if !config.Active(host.Enabled) {
			continue
		}
		for j := range host.SNMPInterfaces {
			iface := &host.SNMPInterfaces[j]
			sources := trapSources(*iface)
			if len(sources) == 0 {
				continue
			}
			route := len(index.routes)
			index.routes = append(index.routes, trapRoute{host, iface})
			for _, source := range sources {
				if addr, err := netip.ParseAddr(source); err == nil && addr.Zone() == "" {
					addr = addr.Unmap()
					index.exact[addr] = addTrapRoute(index.exact[addr], route)
				} else if prefix, err := netip.ParsePrefix(source); err == nil {
					prefix = prefix.Masked()
					prefixes[prefix] = addTrapRoute(prefixes[prefix], route)
				} else {
					index.names[source] = addTrapRoute(index.names[source], route)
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
			add(i.names[name])
		}
	}
	if combined {
		// Overlapping sources still route once per interface in snapshot order.
		slices.Sort(routes)
		routes = slices.Compact(routes)
	}
	return routes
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
