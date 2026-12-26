package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func snmpEndpoint(a config.SNMPInterface) string {
	a.Meta, a.Main, a.Combined, a.Retries = nil, nil, nil, nil
	a.MaxRepetitions, a.TrapSources = 0, nil
	b, _ := json.Marshal(a)
	sum := sha256.Sum256(b)
	return identityKey(a.ID, hex.EncodeToString(sum[:]))
}
func snmpEpoch(snap *config.Snapshot, h config.Host, a config.SNMPInterface) int64 {
	return snap.SNMPInterfaceEpochs[h.Name][a.ID]
}
func snmpStateKey(h config.Host, a config.SNMPInterface, epoch int64) string {
	return fmt.Sprintf("snmp:reachability:%s:%d", identityKey(config.HostIdentity(h), snmpEndpoint(a)), epoch)
}

// Keep the first explicit match and the first main (or empty-ID) interface,
// matching SNMPForItem even for legacy definitions with ambiguous defaults.
func usedSNMPInterfaces(h config.Host) map[string]config.SNMPInterface {
	if !config.Active(h.Enabled) || len(h.SNMPInterfaces) == 0 {
		return nil
	}
	byID := make(map[string]config.SNMPInterface, len(h.SNMPInterfaces))
	defaultInterface := h.SNMPInterfaces[0]
	foundDefault := false
	for _, a := range h.SNMPInterfaces {
		if _, found := byID[a.ID]; !found {
			byID[a.ID] = a
		}
		if !foundDefault && (a.ID == "" || a.Main != nil && *a.Main) {
			defaultInterface, foundDefault = a, true
		}
	}
	used := make(map[string]config.SNMPInterface)
	for _, it := range h.Items {
		if it.Mode != "snmp" || !config.Active(it.Enabled) {
			continue
		}
		if it.SNMPInterface == "" {
			used[defaultInterface.ID] = byID[defaultInterface.ID]
		} else if a, found := byID[it.SNMPInterface]; found {
			used[a.ID] = a
		}
	}
	return used
}
func (s *Store) snmpState(h config.Host, a config.SNMPInterface, epoch int64) (PassiveAvailability, error) {
	v := PassiveAvailability{Available: 2}
	if raw := s.data.State[snmpStateKey(h, a, epoch)]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return v, fmt.Errorf("invalid SNMP interface state: %w", err)
		}
	} else if epoch == 0 {
		// Only unchanged pre-v18 interfaces retain their old 0/1 observation.
		if raw := s.data.State[SNMPAvailabilityKey(config.HostIdentity(h), a.ID)]; raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 0 || value > 2 {
				return v, fmt.Errorf("invalid legacy SNMP state")
			}
			v.Available = value
		}
	}
	return v, nil
}
func (s *Store) SNMPInterfaceState(ctx context.Context, snap *config.Snapshot, h config.Host, a config.SNMPInterface) (PassiveAvailability, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return PassiveAvailability{}, err
	}
	return s.snmpState(h, a, snmpEpoch(snap, h, a))
}
func (s *Store) AcceptSNMP(ctx context.Context, snap *config.Snapshot, host string, item int64, values []wire.Value, reachable bool, clock int64) (int, int, error) {
	return s.accept(ctx, snap, host, "", values, nil, "", &passiveObservation{item: item, reachable: reachable, clock: clock, snmp: true}, false)
}

func (s *Store) observeSNMPKey(t *transaction, h config.Host, a config.SNMPInterface, epoch int64, key string, policy config.AgentAvailability, o passiveObservation) error {
	if key == "" {
		key = snmpStateKey(h, a, epoch)
	}
	raw := s.data.State[key]
	prev, err := s.snmpState(h, a, epoch)
	if err != nil {
		return err
	}
	next, err := availabilityAfter(prev, policy, o)
	if err != nil {
		return err
	}
	if raw != "" && next == prev {
		return nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	v := string(b)
	if t.State == nil {
		t.State = make(map[string]*string, 1)
	}
	t.State[key] = &v
	return nil
}
func snmpEpochs(next, old *config.Snapshot) {
	previous := map[string]config.Host{}
	if old != nil {
		for _, h := range old.Hosts {
			previous[config.HostIdentity(h)] = h
		}
	}
	next.SNMPInterfaceEpochs = map[string]map[string]int64{}
	for _, h := range next.Hosts {
		epochs := map[string]int64{}
		before := previous[config.HostIdentity(h)]
		prior, current := usedSNMPInterfaces(before), usedSNMPInterfaces(h)
		for _, a := range h.SNMPInterfaces {
			epoch := next.Revision
			if beforeInterface, used := prior[a.ID]; used {
				if _, found := current[a.ID]; found && snmpEndpoint(beforeInterface) == snmpEndpoint(a) {
					epoch = snmpEpoch(old, before, beforeInterface)
				}
			}
			epochs[a.ID] = epoch
		}
		next.SNMPInterfaceEpochs[h.Name] = epochs
	}
}
