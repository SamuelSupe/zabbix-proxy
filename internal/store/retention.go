package store

import (
	"context"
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
	h := sha256.New()
	var zero [1]byte
	h.Write([]byte(host))
	h.Write(zero[:])
	h.Write([]byte(field))
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	var buf [64]byte
	out := append(buf[:0], "inventory:"...)
	var hexBuf [32]byte
	hex.Encode(hexBuf[:], sum[:16])
	out = append(out, hexBuf[:]...)
	out = append(out, ':')
	out = strconv.AppendInt(out, epoch, 10)
	return string(out)
}

func TrendEvaluationKey(host string, trigger config.Trigger, zone string) string {
	h := sha256.New()
	var zero [1]byte
	h.Write([]byte(trigger.Expression))
	h.Write(zero[:])
	h.Write([]byte(trigger.Recovery))
	h.Write(zero[:])
	h.Write([]byte(zone))
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	var hexBuf [32]byte
	hex.Encode(hexBuf[:], sum[:16])
	return "trendeval:" + host + ":" + trigger.ID + ":" + string(hexBuf[:])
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

type retentionSummary struct {
	policies                                         map[int64]itemRetention
	active, activeRules, retained, protectedItems    map[int64]bool
	protectedHosts, protectedState, preprocessEpochs map[string]bool
	drops                                            []int64
}

type cachedRetention struct {
	revision int64
	summary  retentionSummary
}

func summarizeRetention(revisions map[int64]json.RawMessage, current *config.Snapshot, activeRevision int64, pinned map[int64]bool) (retentionSummary, error) {
	summary := retentionSummary{
		policies: map[int64]itemRetention{}, active: map[int64]bool{}, activeRules: map[int64]bool{},
		retained: map[int64]bool{}, protectedItems: map[int64]bool{}, protectedHosts: map[string]bool{},
		protectedState: map[string]bool{}, preprocessEpochs: map[string]bool{},
	}
	for revision, raw := range revisions {
		snap := current
		if revision != activeRevision || snap == nil {
			var err error
			snap, err = decodeSnapshot(raw)
			if err != nil {
				return retentionSummary{}, err
			}
		}
		for _, host := range snap.Hosts {
			if pinned[revision] {
				identity := config.HostIdentity(host)
				summary.protectedHosts[identity] = true
				if host.DiscoveryParent != 0 {
					summary.protectedState[lostHost(identity)] = true
				}
				interfaces := host.AgentInterfaces
				if len(interfaces) == 0 {
					interfaces = []config.AgentInterface{{Address: host.Address}}
				}
				for _, a := range interfaces {
					summary.protectedState[passiveKey(host, a, passiveEpoch(snap, host, a))] = true
				}
				for _, a := range host.SNMPInterfaces {
					epoch := snmpEpoch(snap, host, a)
					summary.protectedState[snmpStateKey(host, a, epoch)] = true
					if epoch == 0 {
						summary.protectedState[SNMPAvailabilityKey(identity, a.ID)] = true
					}
				}
				summary.protectedState["hostobject:schedule:"+host.Name] = true
				summary.protectedState["hostobject:queued:"+host.Name] = true
				for field, epoch := range snap.InventoryEpochs[host.Name] {
					summary.protectedState[InventoryStateKey(identity, field, epoch)] = true
				}
				for _, trigger := range host.Triggers {
					if trigger.DiscoveryParent != 0 {
						summary.protectedState[lostTrigger(identity, trigger.ID)] = true
					}
					summary.protectedState[TrendEvaluationKey(identity, trigger, host.Timezone)] = true
				}
			}
			for _, item := range host.Items {
				if pinned[revision] {
					summary.protectedItems[item.ID] = true
					if item.DiscoveryParent != 0 {
						summary.protectedState[lostItem(item.ID)] = true
					}
					summary.preprocessEpochs[fmt.Sprintf("%d:%d", item.ID, snap.PreprocessingEpochs[item.ID])] = true
					if item.InventoryLink != "" {
						summary.protectedState[InventoryStateKey(config.HostIdentity(host), item.InventoryLink, snap.InventoryEpochs[host.Name][item.InventoryLink])] = true
					}
				}
				if revision == activeRevision {
					summary.active[item.ID] = true
					if item.Discovery != nil {
						summary.activeRules[item.ID] = true
					}
				} else if pinned[revision] {
					// Old work may create history or trends before releasing its pin.
					summary.retained[item.ID] = true
				}
				if summary.policies[item.ID].Revision < revision {
					summary.policies[item.ID] = itemRetention{revision, item.History, item.Trends}
				}
			}
		}
		if !pinned[revision] {
			summary.drops = append(summary.drops, revision)
		}
	}
	return summary, nil
}

func (s *Store) retentionView(ctx context.Context) (retentionSummary, int64, error) {
	for {
		revision := s.data.Revision
		singleActive := len(s.data.Snapshots) == 1
		if singleActive {
			if _, ok := s.data.Snapshots[revision]; !ok {
				singleActive = false
			}
		}
		if singleActive {
			for rev := range s.snapshotPins {
				if rev != revision {
					singleActive = false
					break
				}
			}
		}
		if singleActive {
			for rev := range s.queuedRevisions {
				if rev != revision {
					singleActive = false
					break
				}
			}
		}
		if singleActive && s.retentionCache != nil && s.retentionCache.revision == revision {
			return s.retentionCache.summary, revision, nil
		}
		pinned := map[int64]bool{revision: true}
		for rev := range s.snapshotPins {
			pinned[rev] = true
		}
		for rev := range s.queuedRevisions {
			pinned[rev] = true
		}
		current, _ := s.activeView()
		revisions := maps.Clone(s.data.Snapshots)
		s.mu.Unlock()
		summary, err := summarizeRetention(revisions, current, revision, pinned)
		s.mu.Lock()
		if readyErr := s.ready(ctx); readyErr != nil {
			return retentionSummary{}, 0, readyErr
		}
		if revision != s.data.Revision || len(revisions) != len(s.data.Snapshots) {
			continue
		}
		// A pin acquired during decoding must protect its policies and state.
		// A released pin can safely retain its data until the next pass.
		newPin := false
		for rev := range s.snapshotPins {
			newPin = newPin || !pinned[rev]
		}
		for rev := range s.queuedRevisions {
			newPin = newPin || !pinned[rev]
		}
		if newPin {
			continue
		}
		if err == nil && singleActive && len(summary.drops) == 0 {
			s.retentionCache = &cachedRetention{revision: revision, summary: summary}
		}
		oldest := revision
		for rev := range pinned {
			oldest = min(oldest, rev)
		}
		return summary, oldest, err
	}
}

func (s *Store) pruneState(b *pruneBatch, now time.Time) (bool, error) {
	summary, oldestRevision, err := s.retentionView(b.ctx)
	if err != nil {
		return false, err
	}
	t := &b.tx
	policyOf := func(id int64) itemRetention {
		p := summary.policies[id]
		if retired, ok := s.data.RetiredRetention[id]; ok && p.Revision < retired.Revision {
			return retired
		}
		return p
	}
	var retained map[int64]bool
	if len(summary.retained) > 0 {
		retained = maps.Clone(summary.retained)
	}
	markRetained := func(id int64) {
		if summary.active[id] {
			return
		}
		if retained == nil {
			hint := len(s.trendKeys) - len(summary.active)
			if hint < 8 {
				hint = 8
			}
			retained = make(map[int64]bool, hint)
		}
		retained[id] = true
	}
	for s.inboxHead < len(s.inboxOrder) {
		if _, ok := s.data.Inbox[s.inboxOrder[s.inboxHead]]; ok {
			break
		}
		s.inboxHead++
	}
	oldestInput := s.data.NextInput + 1
	if s.inboxHead < len(s.inboxOrder) {
		oldestInput = s.inboxOrder[s.inboxHead]
	}
	var durations map[string]time.Duration
	parseDuration := func(raw string) (time.Duration, error) {
		switch raw {
		case "7d":
			return 7 * 24 * time.Hour, nil
		case "365d":
			return 365 * 24 * time.Hour, nil
		}
		if d, ok := durations[raw]; ok {
			return d, nil
		}
		d, err := config.Duration(raw)
		if err != nil {
			return 0, err
		}
		if durations == nil {
			durations = make(map[string]time.Duration)
		}
		durations[raw] = d
		return d, nil
	}
	// Keep the last configured policy of retired items that still own history
	// or trends. A pending sample can create either before its pin is released.
	for id, rows := range s.data.History {
		duration := policyOf(id).History
		if duration == "" {
			duration = "7d"
		}
		d, err := parseDuration(duration)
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
			markRetained(id)
		}
	}
	objectCutoff := now.Add(-24 * time.Hour).UnixNano()
	receiptCutoff := now.Add(-7 * 24 * time.Hour).Unix()
	usmClockCutoff := now.Add(-30 * 24 * time.Hour).Unix()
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
			return !summary.preprocessEpochs[id+":"+epoch]
		case availabilityKey(key), strings.HasPrefix(key, "lld:lost:"), strings.HasPrefix(key, "inventory:"), strings.HasPrefix(key, "trendeval:"), strings.HasPrefix(key, "hostobject:schedule:"), strings.HasPrefix(key, "hostobject:queued:"):
			return !summary.protectedState[key]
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
			var clock struct {
				Host     string
				Observed int64
			}
			if json.Unmarshal([]byte(raw), &clock) != nil {
				return false
			}
			if clock.Host != "" && !summary.protectedHosts[clock.Host] {
				return true
			}
			return clock.Observed > 0 && clock.Observed < usmClockCutoff
		case strings.HasPrefix(key, snmpObjectReceiptPrefix):
			stamp, err := strconv.ParseInt(raw, 10, 64)
			return err == nil && stamp < objectCutoff
		case strings.HasPrefix(key, discoveryLastCheckPrefix):
			rule, err := strconv.ParseInt(strings.TrimPrefix(key, discoveryLastCheckPrefix), 10, 64)
			return err == nil && !summary.activeRules[rule]
		}
		for _, prefix := range []string{"item:", "hostobject:sample:", "calculated:queued:", "calculated:schedule:"} {
			if rawID, ok := strings.CutPrefix(key, prefix); ok {
				id, err := strconv.ParseInt(rawID, 10, 64)
				return err == nil && !summary.protectedItems[id]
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
		duration := policyOf(id).Trends
		if duration == "" {
			duration = "365d"
		}
		d, err := parseDuration(duration)
		if err != nil {
			return false, err
		}
		cutoff := now.Add(-d).Unix() - 3600
		end := 0
		if len(rows) > 0 && rows[0].hour < cutoff {
			end = trendCutoffIndex(rows, cutoff)
		}
		if end < len(rows) {
			markRetained(id)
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
		if policy := policyOf(id); !summary.active[id] && policy.Revision != 0 && s.data.RetiredRetention[id] != policy {
			if err := b.reserve(len(policy.History) + len(policy.Trends)); err != nil {
				return false, err
			}
			t.Retention[id] = &policy
		}
	}
	for id := range s.data.RetiredRetention {
		if summary.active[id] || !retained[id] {
			if err := b.reserve(0); err != nil {
				return false, err
			}
			t.Retention[id] = nil
		}
	}
	for id := range s.data.Seen {
		if !summary.protectedItems[id] {
			if err := b.reserve(0); err != nil {
				return false, err
			}
			t.Seen[id] = 0
		}
	}
	for key, id := range s.data.Identity {
		if !summary.protectedItems[id] && !retained[id] {
			if err := b.reserve(len(key)); err != nil {
				return false, err
			}
			t.Identity[key] = 0
		}
	}
	for id := range s.data.Cursors {
		if !summary.protectedItems[id] {
			if err := b.reserve(0); err != nil {
				return false, err
			}
			t.DropCursors = append(t.DropCursors, id)
		}
	}
	for host := range s.data.Hosts {
		if !summary.protectedHosts[host] {
			if err := b.reserve(len(host)); err != nil {
				return false, err
			}
			t.Hosts[host] = nil
		}
	}
	for _, rev := range summary.drops {
		if err := b.reserve(0); err != nil {
			return false, err
		}
		t.DropSnapshots = append(t.DropSnapshots, rev)
	}
	return len(summary.drops) > 0, b.flush()
}

func trendCutoffIndex(rows []trendKey, cutoff int64) int {
	lo, hi := 0, len(rows)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if rows[mid].hour < cutoff {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}
