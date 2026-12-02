package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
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

// Keep crash-recoverable retention decisions ahead of the snapshot drops
// that discard their source policies. Every prefix of commits can be retried.
type pruneBatch struct {
	s           *Store
	ctx         context.Context
	tx          transaction
	count, size int
	maintenance bool
	committed   bool
}

func (b *pruneBatch) flush() error {
	if b.count == 0 {
		return nil
	}
	if err := b.s.append(b.ctx, b.tx); err != nil {
		return err
	}
	b.committed = true
	b.count, b.size = 0, 0
	return nil
}

func (b *pruneBatch) reserve(stringBytes int) error {
	// JSON escaping expands a byte at most sixfold. Leave room for replica
	// metadata and the fixed fields of each mutation.
	size := 256 + 6*stringBytes
	if b.count >= 4096 || b.count != 0 && b.size+size > 4<<20 {
		if err := b.flush(); err != nil {
			return err
		}
	}
	if b.count == 0 {
		b.tx = transaction{Maintenance: b.maintenance, Prune: map[int64]int64{}, State: map[string]*string{},
			Retention: map[int64]*itemRetention{}, Identity: map[string]int64{}, Hosts: map[string]map[string]int64{}, Seen: map[int64]int64{}}
	}
	b.count++
	b.size += size
	return nil
}

func (s *Store) pruneState(b *pruneBatch, now time.Time) (dropped bool, err error) {
	t := &b.tx
	var drops []int64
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
			return false, err
		}
		for _, host := range snap.Hosts {
			if pinned[revision] {
				identity := config.HostIdentity(host)
				protectedHosts[identity] = true
				if host.DiscoveryParent != 0 {
					protectedState[lostHost(identity)] = true
				}
				interfaces := host.AgentInterfaces
				if len(interfaces) == 0 {
					interfaces = []config.AgentInterface{{Address: host.Address}}
				}
				for _, a := range interfaces {
					protectedState[passiveKey(host, a, passiveEpoch(snap, host, a))] = true
				}
				for _, a := range host.SNMPInterfaces {
					epoch := snmpEpoch(snap, host, a)
					protectedState[snmpStateKey(host, a, epoch)] = true
					if epoch == 0 {
						protectedState[SNMPAvailabilityKey(identity, a.ID)] = true
					}
				}
				protectedState["hostobject:schedule:"+host.Name] = true
				protectedState["hostobject:queued:"+host.Name] = true
				for field, epoch := range snap.InventoryEpochs[host.Name] {
					protectedState[InventoryStateKey(identity, field, epoch)] = true
				}
				for _, trigger := range host.Triggers {
					if trigger.DiscoveryParent != 0 {
						protectedState[lostTrigger(identity, trigger.ID)] = true
					}
					protectedState[TrendEvaluationKey(identity, trigger, host.Timezone)] = true
				}
			}
			for _, item := range host.Items {
				if pinned[revision] {
					protectedItems[item.ID] = true
					if item.DiscoveryParent != 0 {
						protectedState[lostItem(item.ID)] = true
					}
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
			drops = append(drops, revision)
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
			return false, err
		}
		cutoff := now.Add(-d).Unix()
		if len(rows) > 0 && rows[0].Clock < cutoff {
			if err := b.reserve(0); err != nil {
				return false, err
			}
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
			if err := b.reserve(len(key)); err != nil {
				return false, err
			}
			t.State[key] = &observed
		} else if stamp < receiptCutoff {
			if err := b.reserve(len(session)); err != nil {
				return false, err
			}
			t.DropReceipts = append(t.DropReceipts, session)
		}
	}
	obsolete := func(key, raw string) bool {
		switch {
		case raw == "":
			return true
		case strings.HasPrefix(key, "preprocess:"):
			id, tail, _ := strings.Cut(strings.TrimPrefix(key, "preprocess:"), ":")
			epoch, _, _ := strings.Cut(tail, ":")
			return !preprocessEpochs[id+":"+epoch]
		case availabilityKey(key), strings.HasPrefix(key, "lld:lost:"), strings.HasPrefix(key, "inventory:"), strings.HasPrefix(key, "trendeval:"), strings.HasPrefix(key, "hostobject:schedule:"), strings.HasPrefix(key, "hostobject:queued:"):
			return !protectedState[key]
		case strings.HasPrefix(key, "manual:queued:"):
			id, err := strconv.ParseInt(raw, 10, 64)
			_, pending := s.data.Inbox[id]
			return err == nil && !pending
		case strings.HasPrefix(key, "trigger:retired:"):
			watermark, revision, _ := strings.Cut(raw, "/")
			id, err := strconv.ParseInt(watermark, 10, 64)
			retiredAt, _ := strconv.ParseInt(revision, 10, 64)
			return err == nil && id < oldestInput && retiredAt <= oldestRevision
		case strings.HasPrefix(key, "snmp:usm-clock:"):
			var clock struct{ Host string }
			return json.Unmarshal([]byte(raw), &clock) == nil && clock.Host != "" && !protectedHosts[clock.Host]
		case strings.HasPrefix(key, snmpObjectReceiptPrefix):
			stamp, err := strconv.ParseInt(raw, 10, 64)
			return err == nil && stamp < objectCutoff
		case strings.HasPrefix(key, discoveryLastCheckPrefix):
			rule, err := strconv.ParseInt(strings.TrimPrefix(key, discoveryLastCheckPrefix), 10, 64)
			return err == nil && !activeRules[rule]
		}
		for _, prefix := range []string{"item:", "hostobject:sample:", "calculated:queued:", "calculated:schedule:"} {
			if rawID, ok := strings.CutPrefix(key, prefix); ok {
				id, err := strconv.ParseInt(rawID, 10, 64)
				return err == nil && !protectedItems[id]
			}
		}
		return false
	}
	for key := range s.nonTrendState {
		raw := s.data.State[key]
		if obsolete(key, raw) {
			if err := b.reserve(len(key)); err != nil {
				return false, err
			}
			t.State[key] = nil
		} else if strings.HasPrefix(key, "trend:") {
			return false, fmt.Errorf("invalid trend state key")
		}
	}
	for id, rows := range s.trendKeys {
		duration := policies[id].Trends
		if duration == "" {
			duration = "365d"
		}
		d, err := config.Duration(duration)
		if err != nil {
			return false, err
		}
		cutoff := now.Add(-d).Unix() - 3600
		end := sort.Search(len(rows), func(i int) bool { return rows[i].hour >= cutoff })
		if end < len(rows) {
			retained[id] = true
		}
		// Maintenance apply removes whole prefixes without shifting the remaining keys.
		for i := 0; i < end; i++ {
			key := rows[i].key
			if err := b.reserve(len(key)); err != nil {
				return false, err
			}
			t.State[key] = nil
		}
	}
	for id := range retained {
		if policy := policies[id]; !active[id] && policy.Revision != 0 && s.data.RetiredRetention[id] != policy {
			if err := b.reserve(len(policy.History) + len(policy.Trends)); err != nil {
				return false, err
			}
			t.Retention[id] = &policy
		}
	}
	for id := range s.data.RetiredRetention {
		if active[id] || !retained[id] {
			if err := b.reserve(0); err != nil {
				return false, err
			}
			t.Retention[id] = nil
		}
	}
	for id := range s.data.Seen {
		if !protectedItems[id] {
			if err := b.reserve(0); err != nil {
				return false, err
			}
			t.Seen[id] = 0
		}
	}
	for key, id := range s.data.Identity {
		if !protectedItems[id] && !retained[id] {
			if err := b.reserve(len(key)); err != nil {
				return false, err
			}
			t.Identity[key] = 0
		}
	}
	for id := range s.data.Cursors {
		if !protectedItems[id] {
			if err := b.reserve(0); err != nil {
				return false, err
			}
			t.DropCursors = append(t.DropCursors, id)
		}
	}
	for host := range s.data.Hosts {
		if !protectedHosts[host] {
			if err := b.reserve(len(host)); err != nil {
				return false, err
			}
			t.Hosts[host] = nil
		}
	}
	for _, rev := range drops {
		if err := b.reserve(0); err != nil {
			return false, err
		}
		t.DropSnapshots = append(t.DropSnapshots, rev)
	}
	return len(drops) > 0, b.flush()
}
