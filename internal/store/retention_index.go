package store

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type trendKey struct {
	hour int64
	key  string
}

func compareTrend(a, b trendKey) int {
	if c := cmp.Compare(a.hour, b.hour); c != 0 {
		return c
	}
	return strings.Compare(a.key, b.key)
}

func parseTrend(key string) (int64, trendKey, bool) {
	rest, ok := strings.CutPrefix(key, "trend:")
	if !ok {
		return 0, trendKey{}, false
	}
	item, rest, ok := strings.Cut(rest, ":")
	_, stamp, found := strings.Cut(rest, ":")
	id, e1 := strconv.ParseInt(item, 10, 64)
	hour, e2 := strconv.ParseInt(stamp, 10, 64)
	return id, trendKey{hour, key}, ok && found && e1 == nil && e2 == nil
}

func availabilityKey(key string) bool {
	return strings.HasPrefix(key, "agent:availability:") || strings.HasPrefix(key, "snmp:reachability:") || strings.HasPrefix(key, "snmp:availability:")
}

func availabilityScheduleChanged(old, next string) bool {
	if old == next {
		return false
	}
	if old == "" || next == "" || old[0] != '{' || next[0] != '{' {
		return true
	}
	var a, b PassiveAvailability
	if json.Unmarshal([]byte(old), &a) != nil || json.Unmarshal([]byte(next), &b) != nil {
		return true
	}
	return a.Available != b.Available || a.ErrorsFrom != b.ErrorsFrom || a.DisableUntil != b.DisableUntil || a.ProbeItem != b.ProbeItem
}

// Only key membership matters for trend retention. Updating an hourly
// accumulator leaves its position in the expiry index unchanged.
func (s *Store) indexState(key string, old string, value *string, rebuilding bool) {
	if value != nil && *value == old && old != "" {
		return
	}
	if availabilityKey(key) {
		next := ""
		if value != nil {
			next = *value
		}
		if rebuilding || availabilityScheduleChanged(old, next) {
			s.availabilityVersion++
		}
	}
	if host, ok := strings.CutPrefix(key, "hostobject:schedule:"); ok {
		if value == nil || *value == "" {
			delete(s.hostObjectSchedules, host)
		} else {
			if s.hostObjectSchedules == nil {
				s.hostObjectSchedules = make(map[string]hostObjectScheduleEntry)
			}
			var parsed struct{ Next, Revision int64 }
			if json.Unmarshal([]byte(*value), &parsed) != nil {
				s.hostObjectSchedules[host] = hostObjectScheduleEntry{invalid: true}
			} else {
				s.hostObjectSchedules[host] = hostObjectScheduleEntry{next: parsed.Next, revision: parsed.Revision}
			}
		}
	} else if host, ok := strings.CutPrefix(key, "hostobject:queued:"); ok {
		if value == nil || *value == "" {
			delete(s.hostObjectQueued, host)
		} else {
			if s.hostObjectQueued == nil {
				s.hostObjectQueued = make(map[string]struct{})
			}
			s.hostObjectQueued[host] = struct{}{}
		}
	} else if strings.HasPrefix(key, "trigger:") && !strings.HasPrefix(key, "trigger:retired:") {
		if value == nil || *value == "" {
			delete(s.triggerKeys, key)
			delete(s.openTriggerKeys, key)
		} else {
			if s.triggerKeys == nil {
				s.triggerKeys = make(map[string]struct{})
			}
			s.triggerKeys[key] = struct{}{}
			if triggerStateClosed(*value) {
				delete(s.openTriggerKeys, key)
			} else {
				if s.openTriggerKeys == nil {
					s.openTriggerKeys = make(map[string]struct{})
				}
				s.openTriggerKeys[key] = struct{}{}
			}
		}
	}
	if strings.HasPrefix(key, "snmp:receipt:") {
		if value == nil {
			delete(s.snmpReceipts, key)
		} else {
			if s.snmpReceipts == nil {
				s.snmpReceipts = make(map[string]int64)
			}
			s.snmpReceipts[key], _ = strconv.ParseInt(*value, 10, 64)
		}
	}
	if strings.HasPrefix(key, "trend:") {
		if value != nil && old != "" && *value != "" {
			return
		}
		if id, entry, ok := parseTrend(key); ok {
			rows := s.trendKeys[id]
			if rebuilding && value != nil && *value != "" {
				s.trendKeys[id] = append(rows, entry)
				return
			}
			i, found := slices.BinarySearchFunc(rows, entry, compareTrend)
			if value != nil && *value != "" {
				if s.trendKeys == nil {
					s.trendKeys = make(map[int64][]trendKey)
				}
				if !found {
					s.trendKeys[id] = slices.Insert(rows, i, entry)
				}
				delete(s.nonTrendState, key)
				return
			}
			if found {
				if i == 0 {
					rows[0] = trendKey{}
					rows = rows[1:]
				} else {
					rows = slices.Delete(rows, i, i+1)
				}
				if len(rows) == 0 {
					delete(s.trendKeys, id)
				} else {
					s.trendKeys[id] = rows
				}
			}
		}
	}
	if value == nil {
		delete(s.nonTrendState, key)
	} else {
		if s.nonTrendState == nil {
			s.nonTrendState = make(map[string]struct{})
		}
		s.nonTrendState[key] = struct{}{}
	}
}

// Remove each contiguous prefix in one pass. The caller may still be walking
// the original slice to build the following maintenance transaction.
func (s *Store) trimTrendPrefixes(state map[string]*string) {
	for key, v := range state {
		if v != nil {
			continue
		}
		id, _, ok := parseTrend(key)
		if !ok {
			continue
		}
		rows := s.trendKeys[id]
		n := 0
		for n < len(rows) {
			if v, deleted := state[rows[n].key]; !deleted || v != nil {
				break
			}
			n++
		}
		if n == 0 {
			continue
		}
		clear(rows[:n])
		if n == len(rows) {
			delete(s.trendKeys, id)
		} else {
			live := rows[n:]
			if n >= max(64, len(live)/4) || cap(live) > 2*len(live) && cap(live)-len(live) > 256 {
				live = slices.Clone(live)
			}
			s.trendKeys[id] = live
		}
	}
}

func triggerStateClosed(raw string) bool {
	if raw == "" {
		return true
	}
	var st struct {
		Problem bool
		Fault   string
		Faults  []string
	}
	if json.Unmarshal([]byte(raw), &st) != nil {
		// Conservative: malformed trigger JSON stays in openTriggerKeys so
		// Problems()/correlate surface decode errors identically to full scans.
		return false
	}
	return !st.Problem && len(st.Faults) == 0
}

// OpenTriggerStates returns committed state JSON only for triggers that are
// currently open (or have unparseable state), in O(OpenProblems) time.
func (s *Store) OpenTriggerStates(ctx context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	if len(s.openTriggerKeys) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(s.openTriggerKeys))
	for key := range s.openTriggerKeys {
		if raw := s.data.State[key]; raw != "" {
			out[key] = raw
		}
	}
	return out, nil
}

// TrendValue represents one hourly trend bucket in ascending hour order.
type TrendValue struct {
	Hour  int64
	Value string
}

// TrendValuesInRange returns committed trend buckets for itemID and kind
// within [startHour, endHour) in O(log H + K) using the sorted trend index.
func (s *Store) TrendValuesInRange(ctx context.Context, itemID int64, kind string, startHour, endHour int64) ([]TrendValue, error) {
	if startHour >= endHour {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	rows := s.trendKeys[itemID]
	if len(rows) == 0 {
		return nil, nil
	}
	pos := sort.Search(len(rows), func(i int) bool { return rows[i].hour >= startHour })
	if pos >= len(rows) || rows[pos].hour >= endHour {
		return nil, nil
	}
	prefix := "trend:" + strconv.FormatInt(itemID, 10) + ":" + kind + ":"
	var out []TrendValue
	for i := pos; i < len(rows) && rows[i].hour < endHour; i++ {
		if strings.HasPrefix(rows[i].key, prefix) {
			if raw := s.data.State[rows[i].key]; raw != "" {
				out = append(out, TrendValue{Hour: rows[i].hour, Value: raw})
			}
		}
	}
	return out, nil
}
