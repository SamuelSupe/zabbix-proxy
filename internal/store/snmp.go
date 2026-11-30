package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

func SNMPAvailabilityKey(host, iface string) string {
	return "snmp:availability:" + identityKey(host, iface)
}

// A stable authoritative engine ID and monotonically increasing boots survive
// receiver restarts, as required by authenticated SNMPv3 Inform senders.
func (s *Store) SNMPEngine(ctx context.Context, configured string) (string, uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return "", 0, err
	}
	id := s.data.State["snmp:engine:id"]
	if configured != "" {
		id = strings.TrimPrefix(configured, "0x")
	}
	if id == "" {
		var random [12]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", 0, err
		}
		id = "8000000004" + hex.EncodeToString(random[:])
	}
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) < 5 || len(decoded) > 32 {
		return "", 0, fmt.Errorf("SNMP engine_id must be 5..32 hexadecimal bytes")
	}
	boots := uint64(0)
	if id == s.data.State["snmp:engine:id"] {
		boots, _ = strconv.ParseUint(s.data.State["snmp:engine:boots"], 10, 32)
	}
	boots++
	if boots >= 2147483647 {
		return "", 0, fmt.Errorf("SNMP engine boots exhausted")
	}
	b := strconv.FormatUint(boots, 10)
	t := transaction{State: map[string]*string{"snmp:engine:id": &id, "snmp:engine:boots": &b}}
	if err = s.append(ctx, t); err != nil {
		return "", 0, err
	}
	return string(decoded), uint32(boots), nil
}

func (s *Store) ExpireSNMPReceipts(ctx context.Context, clock int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	t := transaction{State: map[string]*string{}}
	for key, value := range s.data.State {
		if strings.HasPrefix(key, "snmp:receipt:") {
			until, _ := strconv.ParseInt(value, 10, 64)
			if until <= clock {
				t.State[key] = nil
			}
			if len(t.State) >= 4096 {
				if err := s.append(ctx, t); err != nil {
					return err
				}
				t.State = make(map[string]*string)
			}
		}
	}
	if len(t.State) == 0 {
		return nil
	}
	return s.append(ctx, t)
}
