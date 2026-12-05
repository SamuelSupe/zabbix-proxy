package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

// PassiveAvailability uses the internal item's codes: 0 unavailable, 1 available,
// 2 unknown. ErrorsFrom and DisableUntil govern one probe per failed interface.
type PassiveAvailability struct {
	Available    int
	ErrorsFrom   int64
	DisableUntil int64
	Last         int64
	ProbeItem    int64
}
type passiveObservation struct {
	item      int64
	reachable bool
	clock     int64
	snmp      bool
}

func passiveEndpoint(h config.Host) string {
	return identityKey(config.HostIdentity(h), strings.Join([]string{h.Address, config.AgentConnect(h), h.PSKIdentity, h.PSKFile, h.Issuer, h.Subject}, "\x00"))
}
func passiveKey(h config.Host, a config.AgentInterface, epoch int64) string {
	h.Address = a.Address
	endpoint := passiveEndpoint(h)
	if a.ID != "" {
		endpoint = identityKey(endpoint, a.ID)
	}
	return fmt.Sprintf("agent:availability:%s:%d", endpoint, epoch)
}
func passiveEpoch(snap *config.Snapshot, h config.Host, a config.AgentInterface) int64 {
	if epochs := snap.AgentInterfaceEpochs[h.Name]; epochs != nil {
		return epochs[a.ID]
	}
	if a.ID == "" {
		return snap.AgentAvailabilityEpochs[h.Name]
	}
	return 0
}
func (s *Store) passiveState(h config.Host, a config.AgentInterface, epoch int64) (PassiveAvailability, error) {
	v := PassiveAvailability{Available: 2}
	if raw := s.data.State[passiveKey(h, a, epoch)]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return v, fmt.Errorf("invalid passive Agent state: %w", err)
		}
	}
	return v, nil
}
func (s *Store) PassiveState(ctx context.Context, snap *config.Snapshot, h config.Host) (PassiveAvailability, error) {
	a, err := config.AgentForItem(h, config.Item{})
	if err != nil {
		return PassiveAvailability{}, err
	}
	return s.PassiveInterfaceState(ctx, snap, h, a)
}

func (s *Store) PassiveInterfaceState(ctx context.Context, snap *config.Snapshot, h config.Host, a config.AgentInterface) (PassiveAvailability, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return PassiveAvailability{}, err
	}
	return s.passiveState(h, a, passiveEpoch(snap, h, a))
}

// PollAvailability captures one scheduling view for all unique interfaces.
// Serialized states are decoded only when the committed observation changes.
func (s *Store) PollAvailability(ctx context.Context, revision int64) (map[string]PassiveAvailability, error) {
	s.mu.Lock()
	result, err := s.pollAvailability(ctx, revision)
	s.mu.Unlock()
	return maps.Clone(result), err
}

// PollAvailabilityIfChanged returns an updated scheduling view only when the
// revision or scheduling-relevant availability state has changed since version.
func (s *Store) PollAvailabilityIfChanged(ctx context.Context, revision int64, seenVersion uint64) (map[string]PassiveAvailability, uint64, bool, error) {
	s.mu.Lock()
	if err := s.readyRead(ctx); err != nil {
		s.mu.Unlock()
		return nil, seenVersion, false, err
	}
	if revision == 0 {
		revision = s.data.Revision
	}
	if seenVersion != 0 && seenVersion == s.availabilityVersion+1 {
		if _, ok := s.data.Snapshots[revision]; ok {
			s.mu.Unlock()
			return nil, seenVersion, false, nil
		}
	}
	result, err := s.pollAvailability(ctx, revision)
	version := s.availabilityVersion + 1
	s.mu.Unlock()
	if err != nil {
		return nil, seenVersion, false, err
	}
	return maps.Clone(result), version, true, nil
}

func (s *Store) pollAvailability(ctx context.Context, revision int64) (map[string]PassiveAvailability, error) {
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	view, err := s.admissionReadOnly(ctx, revision)
	if err != nil {
		return nil, err
	}
	if view.pollResult != nil && view.pollVersion == s.availabilityVersion {
		return view.pollResult, nil
	}
	result := make(map[string]PassiveAvailability, len(view.pollKeys))
	for slot, key := range view.pollKeys {
		raw := s.data.State[key.current]
		if raw == "" && key.legacy != "" {
			raw = s.data.State[key.legacy]
		}
		if raw != key.raw {
			state := PassiveAvailability{Available: 2}
			if raw != "" && raw[0] != '{' && key.legacy != "" {
				n, err := strconv.Atoi(raw)
				if err != nil || n < 0 || n > 2 {
					continue
				}
				state.Available = n
			} else if raw != "" && json.Unmarshal([]byte(raw), &state) != nil {
				continue
			}
			key.raw, key.state = raw, state
			view.pollKeys[slot] = key
		}
		result[slot] = key.state
	}
	view.pollResult, view.pollVersion = result, s.availabilityVersion
	return result, nil
}

// AcceptPassive atomically records an endpoint observation and its sample. An
// empty but valid Agent response still commits reachability without a sample.
func (s *Store) AcceptPassive(ctx context.Context, snap *config.Snapshot, host string, item int64, values []wire.Value, reachable bool, clock int64) (int, int, error) {
	return s.accept(ctx, snap, host, "", values, nil, "", &passiveObservation{item: item, reachable: reachable, clock: clock}, false)
}
func (s *Store) observePassive(t *transaction, h config.Host, a config.AgentInterface, epoch int64, policy config.AgentAvailability, o passiveObservation) error {
	return s.observePassiveKey(t, h, a, epoch, passiveKey(h, a, epoch), policy, o)
}

func (s *Store) observePassiveKey(t *transaction, h config.Host, a config.AgentInterface, epoch int64, key string, policy config.AgentAvailability, o passiveObservation) error {
	if key == "" {
		key = passiveKey(h, a, epoch)
	}
	prev := PassiveAvailability{Available: 2}
	raw := s.data.State[key]
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &prev); err != nil {
			return fmt.Errorf("invalid passive Agent state: %w", err)
		}
	}
	next, err := availabilityAfter(prev, policy, o)
	if err != nil {
		return err
	}
	if raw != "" && next == prev {
		return nil
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return err
	}
	v := string(encoded)
	if t.State == nil {
		t.State = make(map[string]*string, 1)
	}
	t.State[key] = &v
	return nil
}

func availabilityAfter(state PassiveAvailability, policy config.AgentAvailability, o passiveObservation) (PassiveAvailability, error) {
	if o.clock < state.Last {
		return state, nil
	}
	period, retry, unavailable, err := policy.Durations()
	if err != nil {
		return state, err
	}
	if o.reachable {
		state = PassiveAvailability{Available: 1, Last: o.clock}
	} else {
		state.Last = o.clock
		if state.ErrorsFrom == 0 {
			state.ErrorsFrom = o.clock
			state.DisableUntil = o.clock + retry
			state.ProbeItem = o.item
		} else if o.clock-state.ErrorsFrom >= retry {
			state.DisableUntil = o.clock + retry
			if o.clock-state.ErrorsFrom >= period {
				state.Available = 0
				state.DisableUntil = o.clock + unavailable
			}
			state.ProbeItem = o.item
		}
	}
	return state, nil
}
