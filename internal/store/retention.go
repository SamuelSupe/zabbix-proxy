package store

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
)

func (s *Store) pruneState(now time.Time) (transaction, error) {
	t := transaction{Prune: map[int64]int64{}, State: map[string]*string{}, Retention: map[int64]*itemRetention{}}
	pinned := map[int64]bool{s.data.Revision: true}
	for revision := range s.snapshotPins {
		pinned[revision] = true
	}
	for _, revision := range s.inboxRevisions {
		pinned[revision] = true
	}
	policies := map[int64]itemRetention{}
	maps.Copy(policies, s.data.RetiredRetention)
	active := map[int64]bool{}
	activeRules := map[int64]bool{}
	retained := map[int64]bool{}
	for revision := range s.data.Snapshots {
		snap, err := s.snapshot(revision)
		if err != nil {
			return t, err
		}
		for _, host := range snap.Hosts {
			for _, item := range host.Items {
				if revision == s.data.Revision {
					active[item.ID] = true
					if item.Discovery != nil {
						activeRules[item.ID] = true
					}
				} else if pinned[revision] {
					// Old work may create history or trends before releasing its pin.
					retained[item.ID] = true
				}
				if policies[item.ID].Revision < revision {
					policies[item.ID] = itemRetention{revision, item.History, item.Trends}
				}
			}
		}
		if !pinned[revision] {
			t.DropSnapshots = append(t.DropSnapshots, revision)
		}
	}
	// Keep the last configured policy of retired items that still own history
	// or trends. A pending sample can create either before its pin is released.
	for id, rows := range s.data.History {
		duration := policies[id].History
		if duration == "" {
			duration = "7d"
		}
		d, err := config.Duration(duration)
		if err != nil {
			return t, err
		}
		cutoff := now.Add(-d).Unix()
		if len(rows) > 0 && rows[0].Clock < cutoff {
			t.Prune[id] = cutoff
		}
		if len(rows) > 0 && rows[len(rows)-1].Clock >= cutoff {
			retained[id] = true
		}
	}
	objectCutoff := now.Add(-24 * time.Hour).UnixNano()
	for key, raw := range s.data.State {
		if strings.HasPrefix(key, snmpObjectReceiptPrefix) {
			if stamp, err := strconv.ParseInt(raw, 10, 64); err == nil && stamp < objectCutoff {
				t.State[key] = nil
			}
			continue
		}
		if id, ok := strings.CutPrefix(key, discoveryLastCheckPrefix); ok {
			rule, err := strconv.ParseInt(id, 10, 64)
			if err == nil && !activeRules[rule] {
				t.State[key] = nil
			}
			continue
		}
		if !strings.HasPrefix(key, "trend:") {
			continue
		}
		parts := strings.Split(key, ":")
		if len(parts) != 4 {
			return t, fmt.Errorf("invalid trend state key")
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return t, err
		}
		hour, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil {
			return t, err
		}
		duration := policies[id].Trends
		if duration == "" {
			duration = "365d"
		}
		d, err := config.Duration(duration)
		if err != nil {
			return t, err
		}
		if hour+3600 < now.Add(-d).Unix() {
			t.State[key] = nil
		} else {
			retained[id] = true
		}
	}
	for id := range retained {
		if policy := policies[id]; !active[id] && policy.Revision != 0 && s.data.RetiredRetention[id] != policy {
			t.Retention[id] = &policy
		}
	}
	for id := range s.data.RetiredRetention {
		if active[id] || !retained[id] {
			t.Retention[id] = nil
		}
	}
	for id := range s.data.Seen {
		if !active[id] {
			if t.Seen == nil {
				t.Seen = map[int64]int64{}
			}
			t.Seen[id] = 0
		}
	}
	return t, nil
}
