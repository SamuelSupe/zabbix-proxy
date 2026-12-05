package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"

	"zabbix-proxy/internal/config"
)

type CalculatedCheck struct {
	Host        string
	Item        config.Item
	Interval    *config.Interval
	Timezone    string
	Location    *time.Location
	Fingerprint string
}

type calcScheduleEntry struct {
	next        int64
	fingerprint string
	invalid     bool
}

func CalculatedFingerprint(formula, delay, timezone string) string {
	sum := sha256.Sum256([]byte(formula + "\x00" + delay + "\x00" + timezone))
	return hex.EncodeToString(sum[:])
}

const maxScheduledInputs = 512
const maxScheduleBytes = 4 << 20

// Scheduling and its queued marker share the receive commit. A restart cannot
// duplicate a pending calculation or lose a committed scheduling decision.
func (s *Store) QueueCalculated(ctx context.Context, snap *config.Snapshot, checks []CalculatedCheck, clock int64) error {
	if len(checks) == 0 {
		s.mu.Lock()
		defer s.mu.Unlock()
		if e := s.ready(ctx); e != nil {
			return e
		}
		if snap.Revision == 0 {
			return ErrEmpty
		}
		_, err := s.admission(snap.Revision)
		return err
	}
	// Resolve fingerprints, intervals, and cached locations outside s.mu only
	// when the caller did not already precompute them on the check slice.
	type preparedCheck struct {
		fingerprint string
		interval    *config.Interval
		zone        *time.Location
	}
	var prepared []preparedCheck
	for i := range checks {
		check := &checks[i]
		if check.Fingerprint == "" || check.Interval == nil || check.Location == nil {
			prepared = make([]preparedCheck, len(checks))
			break
		}
	}
	if prepared != nil {
		for i := range checks {
			check := &checks[i]
			it := &check.Item
			fp := check.Fingerprint
			if fp == "" {
				fp = CalculatedFingerprint(it.Formula, it.Delay, check.Timezone)
			}
			interval := check.Interval
			if interval == nil {
				var err error
				interval, err = config.ParseInterval(it.Delay)
				if err != nil {
					return err
				}
			}
			zone := check.Location
			if zone == nil {
				zone, _ = config.LoadLocation(check.Timezone)
				if zone == nil {
					zone = time.UTC
				}
			}
			prepared[i] = preparedCheck{fingerprint: fp, interval: interval, zone: zone}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	if snap.Revision == 0 {
		return ErrEmpty
	}
	view, err := s.admission(snap.Revision)
	if err != nil {
		return err
	}
	cursor := s.calculatedCursor
	bytes := 0
	t := transaction{State: map[string]*string{}}
	for step := range checks {
		i := (s.calculatedCursor + step) % len(checks)
		check := &checks[i]
		it := &check.Item
		estimate := 1024 + 6*len(check.Host)
		if len(t.State) >= 2*maxScheduledInputs || len(t.Inputs) >= maxScheduledInputs || bytes != 0 && bytes+estimate > maxScheduleBytes {
			cursor = i
			break
		}
		if _, queued := s.calcQueued[it.ID]; queued {
			continue
		}
		var prev struct {
			Next        int64
			Fingerprint string
		}
		if cached, ok := s.calcSchedules[it.ID]; ok {
			if cached.invalid {
				raw := s.data.State["calculated:schedule:"+strconv.FormatInt(it.ID, 10)]
				if e := json.Unmarshal([]byte(raw), &prev); e != nil {
					return e
				}
			}
			prev.Next = cached.next
			prev.Fingerprint = cached.fingerprint
		}
		fingerprint := check.Fingerprint
		interval := check.Interval
		zone := check.Location
		if prepared != nil {
			prep := &prepared[i]
			fingerprint, interval, zone = prep.fingerprint, prep.interval, prep.zone
		}
		if prev.Fingerprint == fingerprint && clock < prev.Next {
			continue
		}
		queuedKey := "calculated:queued:" + strconv.FormatInt(it.ID, 10)
		key := "calculated:schedule:" + strconv.FormatInt(it.ID, 10)
		if prev.Fingerprint != fingerprint && interval.Custom() {
			next := interval.Next(time.Unix(clock, 0).In(zone), uint64(it.ID))
			prev.Next = next.Unix()
			if next.IsZero() {
				prev.Next = 1 << 62
			}
			prev.Fingerprint = fingerprint
			encoded, _ := json.Marshal(prev)
			v := string(encoded)
			t.State[key] = &v
			bytes += 256
			if clock < prev.Next {
				continue
			}
		}
		if len(s.data.Inbox)+len(s.data.Outbox)+len(t.Inputs) >= s.MaxPending {
			cursor = i
			if len(t.Inputs) == 0 && len(t.State) == 0 {
				s.calculatedCursor = i
				return ErrFull
			}
			break
		}
		next := interval.Next(time.Unix(clock, 0).In(zone), uint64(it.ID))
		prev.Next = next.Unix()
		if next.IsZero() {
			prev.Next = 1 << 62
		}
		prev.Fingerprint = fingerprint
		encoded, _ := json.Marshal(prev)
		v := string(encoded)
		t.State[key] = &v
		bytes += estimate
		marker := "queued"
		t.State[queuedKey] = &marker
		t.Inputs = append(t.Inputs, Input{ID: s.data.NextInput + int64(len(t.Inputs)) + 1, Revision: snap.Revision, Host: check.Host, ItemID: it.ID, Kind: "calculated"})
		t.Inputs[len(t.Inputs)-1].Value.Clock = clock
		if it.Mode == "internal" {
			h := view.hosts[check.Host]
			identity := check.Host
			if h != nil {
				identity = config.HostIdentity(h.agent)
			} else {
				h = &admissionHost{}
			}
			value := strconv.FormatInt(activeAvailability(s.data.Hosts[identity], clock), 10)
			switch it.Key {
			case "zabbix[host,agent,available]":
				value = "2"
				a, _ := config.AgentForItem(h.agent, config.Item{})
				if epoch, ok := h.agentEpoch[a.ID]; ok {
					state, err := s.passiveState(h.agent, a, epoch)
					if err != nil {
						return err
					}
					value = strconv.Itoa(state.Available)
				}
			case "zabbix[host,snmp,available]":
				value = "2"
				a, _ := config.SNMPForItem(h.agent, config.Item{})
				if epoch, ok := h.snmpEpoch[a.ID]; ok {
					state, err := s.snmpState(h.agent, a, epoch)
					if err != nil {
						return err
					}
					value = strconv.Itoa(state.Available)
				}
			}
			t.Inputs[len(t.Inputs)-1].Kind = "internal"
			t.Inputs[len(t.Inputs)-1].Value.Value = &value
		}
	}
	if len(t.Inputs) == 0 && len(t.State) == 0 {
		return nil
	}
	if err := s.append(ctx, t); err != nil {
		return err
	}
	s.calculatedCursor = cursor
	return nil
}

func activeAvailability(stats map[string]int64, clock int64) int64 {
	if stats["heartbeat_freq"] == 0 || stats["last_heartbeat"] == 0 {
		return 0
	}
	if clock-stats["last_heartbeat"] > 2*stats["heartbeat_freq"] {
		return 2
	}
	return 1
}
