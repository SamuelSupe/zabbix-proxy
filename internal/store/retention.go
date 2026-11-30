package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
)

func InventoryStateKey(host, field string, epoch int64) string {
	sum := sha256.Sum256([]byte(host + "\x00" + field))
	return fmt.Sprintf("inventory:%s:%d", hex.EncodeToString(sum[:16]), epoch)
}

func TrendEvaluationKey(host string, trigger config.Trigger, zone string) string {
	sum := sha256.Sum256([]byte(trigger.Expression + "\x00" + trigger.Recovery + "\x00" + zone))
	return "trendeval:" + host + ":" + trigger.ID + ":" + hex.EncodeToString(sum[:16])
}

func (s *Store) pruneState(now time.Time) (transaction, error) {
	t := transaction{Prune: map[int64]int64{}, State: map[string]*string{}, Retention: map[int64]*itemRetention{},
		Identity: map[string]int64{}, Hosts: map[string]map[string]int64{}}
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
	protectedItems := map[int64]bool{}
	protectedHosts := map[string]bool{}
	protectedState := map[string]bool{}
	preprocessEpochs := map[string]bool{}
	oldestRevision, oldestInput := s.data.Revision, s.data.NextInput+1
	for revision := range pinned {
		oldestRevision = min(oldestRevision, revision)
	}
	for input := range s.data.Inbox {
		oldestInput = min(oldestInput, input)
	}
	for revision := range s.data.Snapshots {
		var snap *config.Snapshot
		var err error
		if revision == s.data.Revision {
			snap, err = s.activeView()
		} else {
			snap, err = s.snapshot(revision)
		}
		if err != nil {
			return t, err
		}
		for _, host := range snap.Hosts {
			if pinned[revision] {
				identity := config.HostIdentity(host)
				protectedHosts[identity] = true
				protectedState["hostobject:schedule:"+host.Name] = true
				protectedState["hostobject:queued:"+host.Name] = true
				for field, epoch := range snap.InventoryEpochs[host.Name] {
					protectedState[InventoryStateKey(identity, field, epoch)] = true
				}
				for _, trigger := range host.Triggers {
					protectedState[TrendEvaluationKey(identity, trigger, host.Timezone)] = true
				}
			}
			for _, item := range host.Items {
				if pinned[revision] {
					protectedItems[item.ID] = true
					preprocessEpochs[fmt.Sprintf("%d:%d", item.ID, snap.PreprocessingEpochs[item.ID])] = true
					if item.InventoryLink != "" {
						protectedState[InventoryStateKey(config.HostIdentity(host), item.InventoryLink, snap.InventoryEpochs[host.Name][item.InventoryLink])] = true
					}
				}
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
	receiptCutoff := now.Add(-7 * 24 * time.Hour).Unix()
	for session := range s.data.AgentReceipts {
		key := agentReceiptLastSeen + session
		stamp, _ := strconv.ParseInt(s.data.State[key], 10, 64)
		if stamp == 0 {
			// Legacy receipts get a complete retention window after upgrade.
			observed := strconv.FormatInt(now.Unix(), 10)
			t.State[key] = &observed
		} else if stamp < receiptCutoff {
			t.DropReceipts = append(t.DropReceipts, session)
		}
	}
	for key, raw := range s.data.State {
		if raw == "" {
			t.State[key] = nil
			continue
		}
		if identity, ok := strings.CutPrefix(key, "preprocess:"); ok {
			id, tail, _ := strings.Cut(identity, ":")
			epoch, _, _ := strings.Cut(tail, ":")
			if !preprocessEpochs[id+":"+epoch] {
				t.State[key] = nil
			}
			continue
		}
		if strings.HasPrefix(key, "inventory:") || strings.HasPrefix(key, "trendeval:") || strings.HasPrefix(key, "hostobject:schedule:") || strings.HasPrefix(key, "hostobject:queued:") {
			if !protectedState[key] {
				t.State[key] = nil
			}
			continue
		}
		if strings.HasPrefix(key, "manual:queued:") {
			id, err := strconv.ParseInt(raw, 10, 64)
			if _, pending := s.data.Inbox[id]; err == nil && !pending {
				t.State[key] = nil
			}
			continue
		}
		if strings.HasPrefix(key, "trigger:retired:") {
			watermark, revision, _ := strings.Cut(raw, "/")
			id, err := strconv.ParseInt(watermark, 10, 64)
			retiredAt, _ := strconv.ParseInt(revision, 10, 64)
			if err == nil && id < oldestInput && retiredAt <= oldestRevision {
				t.State[key] = nil
			}
			continue
		}
		if strings.HasPrefix(key, "snmp:usm-clock:") {
			var clock struct{ Host string }
			if json.Unmarshal([]byte(raw), &clock) == nil && clock.Host != "" && !protectedHosts[clock.Host] {
				t.State[key] = nil
			}
			continue
		}
		pruned := false
		for _, prefix := range []string{"item:", "hostobject:sample:", "calculated:queued:", "calculated:schedule:"} {
			if rawID, ok := strings.CutPrefix(key, prefix); ok {
				id, err := strconv.ParseInt(rawID, 10, 64)
				if err == nil && !protectedItems[id] {
					t.State[key] = nil
				}
				pruned = true
				break
			}
		}
		if pruned {
			continue
		}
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
		if !protectedItems[id] {
			if t.Seen == nil {
				t.Seen = map[int64]int64{}
			}
			t.Seen[id] = 0
		}
	}
	for key, id := range s.data.Identity {
		if !protectedItems[id] && !retained[id] {
			t.Identity[key] = 0
		}
	}
	for id := range s.data.Cursors {
		if !protectedItems[id] {
			t.DropCursors = append(t.DropCursors, id)
		}
	}
	for host := range s.data.Hosts {
		if !protectedHosts[host] {
			t.Hosts[host] = nil
		}
	}
	return t, nil
}
