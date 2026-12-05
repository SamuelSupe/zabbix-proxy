package gateway

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/snmp"
)

type snmpObjectTarget struct {
	host  *config.Host
	iface *config.SNMPInterface
}

func snmpObjectTargets(snap *config.Snapshot) map[string]snmpObjectTarget {
	targets := map[string]snmpObjectTarget{}
	for i := range snap.Hosts {
		h := &snap.Hosts[i]
		if !config.Active(h.Enabled) {
			continue
		}
		for j := range h.SNMPInterfaces {
			a := &h.SNMPInterfaces[j]
			address, port, err := net.SplitHostPort(a.Address)
			if err != nil {
				continue
			}
			if ip, err := netip.ParseAddr(address); err == nil {
				address = ip.Unmap().WithZone("").String()
			} else {
				address = strings.TrimSuffix(strings.ToLower(address), ".")
			}
			// Separate transport endpoints can have different access or health.
			// The WAL merges their successful observations by the responding IP.
			key := "snmp-object\x00" + a.Transport + "\x00" + net.JoinHostPort(address, port)
			if old, exists := targets[key]; !exists || old.host == h && (a.Main != nil && *a.Main) {
				targets[key] = snmpObjectTarget{h, a}
			}
		}
	}
	return targets
}

func (g *Gateway) collectSNMPObject(ctx context.Context, collector *snmp.Collector, snap *config.Snapshot, target snmpObjectTarget, namespace string, interval time.Duration) time.Time {
	var observation *snmp.DeviceObservation
	if collector != nil {
		observation = collector.CollectDevice(ctx, *target.iface, g.Config.MaxFrame)
	} else {
		observation = snmp.CollectDevice(ctx, *target.iface, g.Config.MaxFrame)
	}
	now := time.Now()
	if observation == nil || ctx.Err() != nil {
		return now.Add(interval)
	}
	out, err := engine.SNMPObject(*target.host, namespace, observation, now)
	if err == nil {
		var next time.Time
		next, err = g.Store.PublishSNMPObject(ctx, snap, target.host, target.iface, out, now)
		if err == nil {
			return next
		}
	}
	if ctx.Err() == nil {
		slog.Warn("SNMP device object could not be queued", "host", target.host.Name, "interface", target.iface.ID, "error", err)
	}
	return now.Add(interval)
}
