package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/wire"
)

func (g *Gateway) receiveSNMPTraps(ctx context.Context, peers *trapPeerCache) error {
	address, err := net.ResolveUDPAddr("udp", g.Config.SNMPTraps.Listen)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	id, boots, err := g.Store.SNMPEngine(ctx, g.Config.SNMPTraps.EngineID)
	if err != nil {
		return err
	}
	started := time.Now()
	_ = conn.SetReadBuffer(4 << 20)
	packets := make(chan trapDatagram, 1024)
	readerDone := make(chan struct{})
	readCtx, stopReader := context.WithCancel(ctx)
	go func() { defer close(readerDone); defer close(packets); readTrapPackets(readCtx, conn, packets) }()
	defer func() { stopReader(); conn.Close(); <-readerDone }()
	var table trapReceiverConfig
	refresh := time.NewTicker(250 * time.Millisecond)
	defer refresh.Stop()
	refreshTable := func() {
		view, err := g.Store.ActiveSnapshotView(ctx)
		if err != nil {
			table = trapReceiverConfig{}
			return
		}
		table.refresh(g, view, time.Now())
	}
	refreshTable()
	var salt uint64
	var lastStorageError time.Time
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	for ctx.Err() == nil {
		if release != nil {
			release()
			release = nil
		}
		var datagram trapDatagram
		select {
		case <-ctx.Done():
			return nil
		case <-refresh.C:
			refreshTable()
			continue
		case d, ok := <-packets:
			if !ok {
				return nil
			}
			datagram = d
		}
		peer := datagram.peer
		type source struct {
			host   *config.Host
			routes []*trapRoute
		}
		var packet *gosnmp.SnmpPacket
		var matchedSources []source
		var active *config.Snapshot
		for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
			if table.snapshot == nil {
				refreshTable()
			}
			var routes []int
			packet, routes = table.decode(datagram, peers)
			if packet == nil {
				if attempt == 0 {
					if view, err := g.Store.ActiveSnapshotView(ctx); err == nil && (table.snapshot == nil || view.Revision != table.snapshot.Revision) {
						table.refresh(g, view, time.Now())
						continue
					}
				}
				break
			}
			if packet.PDUType == gosnmp.GetRequest {
				u, ok := packet.SecurityParameters.(*gosnmp.UsmSecurityParameters)
				if packet.Version == gosnmp.Version3 && ok && u.UserName == "" && u.AuthoritativeEngineID == "" && packet.MsgFlags&gosnmp.Reportable != 0 && packet.MsgFlags&gosnmp.AuthPriv == gosnmp.NoAuthNoPriv && len(packet.Variables) == 0 {
					packet.PDUType = gosnmp.Report
					packet.MsgFlags = gosnmp.NoAuthNoPriv
					packet.ContextEngineID = id
					packet.MsgMaxSize = 65535
					packet.SecurityParameters = &gosnmp.UsmSecurityParameters{AuthoritativeEngineID: id, AuthoritativeEngineBoots: boots, AuthoritativeEngineTime: uint32(time.Since(started) / time.Second)}
					packet.Variables = []gosnmp.SnmpPDU{{Name: ".1.3.6.1.6.3.15.1.1.4.0", Type: gosnmp.Counter32, Value: uint32(1)}}
					if encoded, e := packet.MarshalMsg(); e == nil {
						conn.WriteToUDP(encoded, peer)
					}
				}
				break
			}
			if packet.PDUType != gosnmp.SNMPv2Trap && packet.PDUType != gosnmp.Trap && packet.PDUType != gosnmp.InformRequest {
				break
			}
			matchedSources = matchedSources[:0]
			for _, index := range routes {
				route := &table.index.routes[index]
				credentials, err := trapInterface(*route.iface, g.readTrapCredential)
				if err != nil || !trapCredentials(credentials, packet) {
					continue
				}
				if len(matchedSources) == 0 || matchedSources[len(matchedSources)-1].host != route.host {
					matchedSources = append(matchedSources, source{host: route.host})
				}
				last := &matchedSources[len(matchedSources)-1]
				last.routes = append(last.routes, route)
			}
			if len(matchedSources) == 0 {
				if attempt == 0 {
					if view, err := g.Store.ActiveSnapshotView(ctx); err == nil && (table.snapshot == nil || view.Revision != table.snapshot.Revision) {
						table.refresh(g, view, time.Now())
						continue
					}
				}
				break
			}
			snap, unpin, err := g.Store.AcquireSnapshot(ctx)
			if err != nil {
				break
			}
			if snap.Revision != table.snapshot.Revision {
				unpin()
				table.refresh(g, snap, time.Now())
				continue
			}
			active = snap
			release = unpin
			break
		}
		if active == nil || len(matchedSources) == 0 {
			continue
		}
		if packet.Version == gosnmp.Version3 && packet.PDUType == gosnmp.InformRequest {
			sec, ok := packet.SecurityParameters.(*gosnmp.UsmSecurityParameters)
			if !ok {
				continue
			}
			if sec.AuthoritativeEngineID != id || sec.AuthoritativeEngineBoots != boots || abs64(int64(sec.AuthoritativeEngineTime)-int64(time.Since(started)/time.Second)) > 150 {
				packet.PDUType = gosnmp.Report
				packet.MsgFlags &= gosnmp.AuthNoPriv
				sec.AuthoritativeEngineID = id
				sec.AuthoritativeEngineBoots = boots
				sec.AuthoritativeEngineTime = uint32(time.Since(started) / time.Second)
				packet.Variables = []gosnmp.SnmpPDU{{Name: ".1.3.6.1.6.3.15.1.1.2.0", Type: gosnmp.Counter32, Value: uint32(1)}}
				if encoded, e := packet.MarshalMsg(); e == nil {
					conn.WriteToUDP(encoded, peer)
				}
				continue
			}
		}
		message, err := trapText(packet, peer.IP.String())
		if err != nil {
			continue
		}
		receipt := ""
		if packet.PDUType == gosnmp.InformRequest {
			identity := fmt.Sprintf("%s\x00%d\x00%s\x00%s\x00%s", peer.IP, packet.RequestID, packet.Community, packet.ContextName, message)
			if u, ok := packet.SecurityParameters.(*gosnmp.UsmSecurityParameters); ok {
				identity += u.UserName + u.AuthoritativeEngineID
			}
			receipt = fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
		}
		valid := false
		committed := true
		now := time.Now()
		for _, source := range matchedSources {
			host := *source.host
			var values []wire.Value
			updates := map[string]string{}
			for _, route := range source.routes {
				if sec, ok := packet.SecurityParameters.(*gosnmp.UsmSecurityParameters); ok && packet.PDUType != gosnmp.InformRequest && packet.MsgFlags&gosnmp.AuthPriv >= gosnmp.AuthNoPriv {
					identity := config.HostIdentity(host)
					key := trapClockKey(identity, sec)
					raw, e := g.Store.State(ctx, key)
					legacy := ""
					if e == nil && raw == "" && identity != host.Name {
						legacy = trapClockKey(host.Name, sec)
						raw, e = g.Store.State(ctx, legacy)
					}
					if e != nil {
						committed = false
						break
					}
					var prev struct {
						Boots, Clock uint32
						Observed     int64
						Host         string
					}
					engineClock := sec.AuthoritativeEngineTime
					if raw != "" {
						if json.Unmarshal([]byte(raw), &prev) != nil {
							committed = false
							break
						}
						if legacy != "" && prev.Host != "" && prev.Host != identity {
							prev.Boots, prev.Clock, prev.Observed = 0, 0, 0
							legacy = ""
							raw = ""
						}
					}
					if raw != "" {
						expected := min(int64(prev.Clock)+max(0, now.Unix()-prev.Observed), int64(^uint32(0)))
						if sec.AuthoritativeEngineBoots < prev.Boots || sec.AuthoritativeEngineBoots == prev.Boots && abs64(int64(sec.AuthoritativeEngineTime)-expected) > 150 {
							continue
						}
						// An accepted older packet must not move the USM clock window
						// backwards and keep replayed notifications valid indefinitely.
						if sec.AuthoritativeEngineBoots == prev.Boots && int64(sec.AuthoritativeEngineTime) < expected {
							engineClock = uint32(expected)
						}
					}
					prev.Boots = sec.AuthoritativeEngineBoots
					prev.Host = identity
					prev.Clock = engineClock
					prev.Observed = max(prev.Observed, now.Unix())
					b, _ := json.Marshal(prev)
					updates[key] = string(b)
					if legacy != "" && raw != "" {
						updates[legacy] = ""
					}
				}
				valid = true
				matched := route.matchItems(message)
				for _, item := range matched {
					v := message
					timestamp := int64(0)
					if item.ValueType == "log" {
						timestamp = snmp.LogTimestamp(message, item.LogTimeFormat)
					}
					values = append(values, wire.Value{ItemID: item.ID, Value: &v, Clock: now.Unix(), NS: int64(now.Nanosecond()), Timestamp: timestamp})
				}
			}
			if len(values) > 0 || len(updates) > 0 {
				if _, failed, e := g.Store.AcceptCollected(ctx, active, host.Name, values, updates, receipt); e != nil || failed > 0 {
					if time.Since(lastStorageError) >= time.Second {
						slog.Warn("SNMP notification not committed; Inform will not be acknowledged", "host", host.Name, "inform", packet.PDUType == gosnmp.InformRequest)
						lastStorageError = time.Now()
					}
					committed = false
					break
				}
			}
		}
		if !valid || !committed || packet.PDUType != gosnmp.InformRequest {
			continue
		}
		packet.PDUType = gosnmp.GetResponse
		packet.Error = gosnmp.NoError
		packet.ErrorIndex = 0
		packet.MsgFlags &= gosnmp.AuthPriv
		if sec, ok := packet.SecurityParameters.(*gosnmp.UsmSecurityParameters); ok {
			sec.AuthoritativeEngineBoots = boots
			sec.AuthoritativeEngineTime = uint32(time.Since(started) / time.Second)
			if packet.MsgFlags&gosnmp.AuthPriv == gosnmp.AuthPriv {
				salt++
				if salt == 0 {
					return fmt.Errorf("SNMP privacy salt exhausted")
				}
				sec.PrivacyParameters = make([]byte, 8)
				if sec.PrivacyProtocol == gosnmp.DES {
					if salt > 1<<32-1 {
						return fmt.Errorf("SNMP DES privacy salt exhausted")
					}
					binary.BigEndian.PutUint32(sec.PrivacyParameters, boots)
					binary.BigEndian.PutUint32(sec.PrivacyParameters[4:], uint32(salt))
				} else {
					binary.BigEndian.PutUint64(sec.PrivacyParameters, salt)
				}
			}
		}
		if encoded, e := packet.MarshalMsg(); e == nil {
			conn.WriteToUDP(encoded, peer)
		}
	}
	return nil
}

type trapDatagram struct {
	data []byte
	peer *net.UDPAddr
}

func readTrapPackets(ctx context.Context, conn *net.UDPConn, packets chan<- trapDatagram) {
	buffer := make([]byte, 65535)
	var delay time.Duration
	for ctx.Err() == nil {
		n, peer, err := conn.ReadFromUDP(buffer)
		if err != nil {
			if retryNetwork(ctx, err, &delay) {
				continue
			}
			return
		}
		delay = 0
		select {
		case packets <- trapDatagram{append([]byte(nil), buffer[:n]...), peer}:
		case <-ctx.Done():
			return
		}
	}
}

// The external BER decoder can panic on a truncated v3 security header.
func decodeTrap(codec *gosnmp.GoSNMP, data []byte) (packet *gosnmp.SnmpPacket, err error) {
	defer func() {
		if recover() != nil {
			packet = nil
			err = fmt.Errorf("invalid SNMP notification")
		}
	}()
	return codec.UnmarshalTrap(data, true)
}

func trapCodec(snapshot *config.Snapshot, read func(string) string) *gosnmp.GoSNMP {
	table := gosnmp.NewSnmpV3SecurityParametersTable(gosnmp.Logger{})
	// Engine discovery uses an empty USM user. Route it through the same
	// decoder so malformed notifications never cause a second decode.
	table.Add("", &gosnmp.UsmSecurityParameters{})
	type usmKey struct {
		user, authPass, privPass string
		auth                     gosnmp.SnmpV3AuthProtocol
		priv                     gosnmp.SnmpV3PrivProtocol
	}
	seen := map[usmKey]bool{{}: true}
	for _, host := range snapshot.Hosts {
		if !config.Active(host.Enabled) {
			continue
		}
		for _, iface := range host.SNMPInterfaces {
			if iface.Version != "3" {
				continue
			}
			s, err := trapInterface(iface, read)
			if err != nil {
				continue
			}
			sec, _, err := snmp.Security(s)
			if err != nil {
				continue
			}
			key := usmKey{sec.UserName, sec.AuthenticationPassphrase, sec.PrivacyPassphrase, sec.AuthenticationProtocol, sec.PrivacyProtocol}
			if !seen[key] {
				seen[key] = true
				table.Add(sec.UserName, sec)
			}
		}
	}
	codec := &gosnmp.GoSNMP{Version: gosnmp.Version3, SecurityModel: gosnmp.UserSecurityModel}
	codec.SetTrapSecurityParametersTable(table)
	return codec
}

func (g *Gateway) readTrapCredential(path string) string {
	data, err := g.files.read(path, 65536)
	if err != nil {
		return ""
	}
	value := strings.TrimRight(data, "\r\n")
	if strings.ContainsRune(value, 0) {
		return ""
	}
	return value
}

func trapInterface(s config.SNMPInterface, read func(string) string) (config.SNMPInterface, error) {
	for _, f := range []struct{ path, value *string }{
		{&s.CommunityFile, &s.Community}, {&s.AuthPassphraseFile, &s.AuthPassphrase}, {&s.PrivPassphraseFile, &s.PrivPassphrase},
	} {
		if *f.path == "" {
			continue
		}
		value := read(*f.path)
		if value == "" {
			return s, fmt.Errorf("invalid SNMP credential file")
		}
		*f.path, *f.value = "", value
	}
	return s, nil
}

func trapClockKey(identity string, security *gosnmp.UsmSecurityParameters) string {
	return fmt.Sprintf("snmp:usm-clock:%x", sha256.Sum256([]byte(identity+"\x00"+security.UserName+"\x00"+security.AuthoritativeEngineID)))
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func trapSources(s config.SNMPInterface) []string {
	if len(s.TrapSources) == 0 {
		host, _, e := net.SplitHostPort(s.Address)
		if e != nil {
			return nil
		}
		return []string{host}
	}
	return s.TrapSources
}

type trapPeerCache struct {
	addresses sync.Map
	revision  atomic.Int64
	byIP      atomic.Pointer[map[netip.Addr][]string]
}

func (g *Gateway) resolveTrapPeers(ctx context.Context, peers *trapPeerCache) {
	addresses := &peers.addresses
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var revision int64 = -1
	var refreshed time.Time
	for ctx.Err() == nil {
		snapshot, err := g.Store.ActiveSnapshotView(ctx)
		if err == nil && (snapshot.Revision != revision || time.Since(refreshed) >= 30*time.Second) {
			wanted := make(map[string]bool)
			for _, host := range snapshot.Hosts {
				if !config.Active(host.Enabled) {
					continue
				}
				trapIfaces := make(map[string]bool)
				for _, item := range host.Items {
					if item.Mode != "snmptrap" || !config.Active(item.Enabled) {
						continue
					}
					if selected, err := config.SNMPForItem(host, item); err == nil {
						trapIfaces[selected.ID] = true
					}
				}
				if len(trapIfaces) == 0 {
					continue
				}
				for _, iface := range host.SNMPInterfaces {
					if !trapIfaces[iface.ID] {
						continue
					}
					for _, source := range trapSources(iface) {
						if _, err := netip.ParseAddr(source); err != nil {
							if _, err := netip.ParsePrefix(source); err != nil {
								wanted[source] = true
							}
						}
					}
				}
			}
			addresses.Range(func(key, _ any) bool {
				if !wanted[key.(string)] {
					addresses.Delete(key)
				}
				return true
			})
			var work sync.WaitGroup
			slots := make(chan struct{}, 8)
			for source := range wanted {
				if ctx.Err() != nil {
					break
				}
				slots <- struct{}{}
				work.Go(func() {
					defer func() { <-slots }()
					lookup, cancel := context.WithTimeout(ctx, time.Second)
					defer cancel()
					refreshTrapAddress(lookup, addresses, source, net.DefaultResolver.LookupIP)
				})
			}
			work.Wait()
			byIP := make(map[netip.Addr][]string)
			addresses.Range(func(key, value any) bool {
				for _, ip := range value.([]net.IP) {
					if addr, ok := netip.AddrFromSlice(ip); ok {
						addr = addr.Unmap()
						byIP[addr] = append(byIP[addr], key.(string))
					}
				}
				return true
			})
			peers.byIP.Store(&byIP)
			revision, refreshed = snapshot.Revision, time.Now()
			peers.revision.Store(revision)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func refreshTrapAddress(ctx context.Context, addresses *sync.Map, source string, lookup func(context.Context, string, string) ([]net.IP, error)) {
	if ips, err := lookup(ctx, "ip", source); err == nil {
		addresses.Store(source, ips)
	}
}

func trapPeer(s config.SNMPInterface, ip net.IP, resolved *sync.Map) bool {
	for _, source := range trapSources(s) {
		if prefix, err := netip.ParsePrefix(source); err == nil {
			addr, ok := netip.AddrFromSlice(ip)
			if ok && prefix.Contains(addr.Unmap()) {
				return true
			}
			continue
		}
		if parsed := net.ParseIP(source); parsed != nil {
			if parsed.Equal(ip) {
				return true
			}
			continue
		}
		value, ok := resolved.Load(source)
		if !ok {
			continue
		}
		addresses := value.([]net.IP)
		for _, addr := range addresses {
			if addr.Equal(ip) {
				return true
			}
		}
	}
	return false
}

func trapCredentials(s config.SNMPInterface, p *gosnmp.SnmpPacket) bool {
	community, auth, priv, e := s.Credentials()
	if e != nil {
		return false
	}
	if p.Version != gosnmp.Version3 {
		return (s.Version == "1" && p.Version == gosnmp.Version1 || s.Version == "2c" && p.Version == gosnmp.Version2c) && subtle.ConstantTimeCompare([]byte(community), []byte(p.Community)) == 1
	}
	u, ok := p.SecurityParameters.(*gosnmp.UsmSecurityParameters)
	if !ok || s.Version != "3" || u.UserName != s.SecurityName || p.ContextName != s.ContextName {
		return false
	}
	expected, flags, e := snmp.Security(s)
	if e != nil || p.MsgFlags&gosnmp.AuthPriv != flags {
		return false
	}
	if flags == gosnmp.NoAuthNoPriv {
		return true
	}
	if u.AuthenticationProtocol != expected.AuthenticationProtocol || subtle.ConstantTimeCompare([]byte(auth), []byte(u.AuthenticationPassphrase)) != 1 {
		return false
	}
	return flags != gosnmp.AuthPriv || u.PrivacyProtocol == expected.PrivacyProtocol && subtle.ConstantTimeCompare([]byte(priv), []byte(u.PrivacyPassphrase)) == 1
}

var (
	v1GenericTrapNames = [6]string{"coldStart", "warmStart", "linkDown", "linkUp", "authenticationFailure", "egpNeighborLoss"}
	knownTrapOIDs      = map[string]string{
		".1.3.6.1.6.3.1.1.5.1": "coldStart",
		".1.3.6.1.6.3.1.1.5.2": "warmStart",
		".1.3.6.1.6.3.1.1.5.3": "linkDown",
		".1.3.6.1.6.3.1.1.5.4": "linkUp",
		".1.3.6.1.6.3.1.1.5.5": "authenticationFailure",
	}
)

func trapText(p *gosnmp.SnmpPacket, source string) (string, error) {
	var text strings.Builder
	fmt.Fprintf(&text, "SNMP trap from %s\n", source)
	if p.Version == gosnmp.Version1 {
		fmt.Fprintf(&text, "enterprise=%s generic=%d specific=%d agent=%s uptime=%d\n", p.Enterprise, p.GenericTrap, p.SpecificTrap, p.AgentAddress, p.Timestamp)
		if p.GenericTrap >= 0 && p.GenericTrap < len(v1GenericTrapNames) {
			text.WriteString(v1GenericTrapNames[p.GenericTrap])
			text.WriteByte('\n')
		}
	}
	for _, v := range p.Variables {
		line, e := snmp.FormatPDU(v, true)
		if e != nil {
			return "", e
		}
		text.WriteString(line)
		text.WriteByte('\n')
		if v.Type == gosnmp.ObjectIdentifier {
			if label := knownTrapOIDs["."+strings.TrimPrefix(fmt.Sprint(v.Value), ".")]; label != "" {
				text.WriteString(label)
				text.WriteByte('\n')
			}
		}
	}
	return text.String(), nil
}
