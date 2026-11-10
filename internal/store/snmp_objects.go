package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"zabbix-proxy/internal/config"
)

const snmpObjectReceiptPrefix = "snmpobject:last:"

// PublishSNMPObject commits the object and its refresh time together. Multiple
// configured endpoints may reach the same DataKit device identity.
func (s *Store) PublishSNMPObject(ctx context.Context, snap *config.Snapshot, host *config.Host, iface *config.SNMPInterface, out Output, observed time.Time) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return time.Time{}, err
	}
	enabled, interval, namespace, err := snap.SNMPObjects.Settings()
	if err != nil {
		return time.Time{}, err
	}
	if !enabled {
		return time.Time{}, nil
	}
	if s.data.Revision != snap.Revision {
		current, err := s.activeView()
		if err != nil {
			return time.Time{}, err
		}
		enabled, currentInterval, currentNamespace, err := current.SNMPObjects.Settings()
		if err != nil {
			return time.Time{}, err
		}
		if !enabled || namespace != currentNamespace || interval != currentInterval || !containsSNMPObjectEndpoint(current, host, iface) {
			return time.Time{}, nil
		}
	}
	key := snmpObjectReceiptPrefix + out.Stream
	if raw := s.data.State[key]; raw != "" {
		stamp, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid SNMP object refresh time: %w", err)
		}
		last := time.Unix(0, stamp)
		next := last.Add(interval)
		if observed.Before(next) && !observed.Before(last.Add(-interval)) {
			return next, nil
		}
	}
	if len(s.data.Inbox)+len(s.data.Outbox) >= s.MaxPending {
		return time.Time{}, ErrFull
	}
	stamp := strconv.FormatInt(observed.UnixNano(), 10)
	err = s.append(ctx, transaction{State: map[string]*string{key: &stamp}, Outputs: []queuedOutput{{ID: s.data.NextOutput + 1, Output: out}}})
	return observed.Add(interval), err
}

func containsSNMPObjectEndpoint(snap *config.Snapshot, host *config.Host, iface *config.SNMPInterface) bool {
	for i := range snap.Hosts {
		h := &snap.Hosts[i]
		if h.Name != host.Name || !config.Active(h.Enabled) {
			continue
		}
		for j := range h.SNMPInterfaces {
			candidate := &h.SNMPInterfaces[j]
			if candidate.ID == iface.ID && config.SameSNMPObjectSource(host, iface, h, candidate) {
				return true
			}
		}
	}
	return false
}
