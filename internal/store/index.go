package store

import (
	"context"
	"slices"
	"sort"
	"zabbix-proxy/internal/config"
)

type admissionHost struct {
	numericKeys map[int64]string
	streamKeys  map[uint64]string
	agent       config.Host
	agentEpoch  map[string]int64
	agentKeys   map[string]string
	snmp        map[int64]config.SNMPInterface
	snmpEpoch   map[string]int64
	snmpKeys    map[string]string
	passive     map[int64]config.AgentInterface
	items       map[int64]string
	keys        map[string]int64
}
type admissionVersion struct {
	snmpAvailability config.AgentAvailability
	availability     config.AgentAvailability
	revision         int64
	hosts            map[string]*admissionHost
	pollVersion      uint64
	pollResult       map[string]PassiveAvailability
	pollKeys         map[string]pollAvailabilityKey
}

type pollAvailabilityKey struct {
	current, legacy, raw string
	state                PassiveAvailability
}

func (s *Store) admission(revision int64) (*admissionVersion, error) {
	return s.admissionWithMode(context.Background(), revision, true)
}

func (s *Store) admissionReadOnly(ctx context.Context, revision int64) (*admissionVersion, error) {
	return s.admissionWithMode(ctx, revision, false)
}

func (s *Store) admissionWithMode(ctx context.Context, revision int64, holdWriteGate bool) (*admissionVersion, error) {
	if revision == 0 {
		revision = s.data.Revision
	}
	if _, ok := s.data.Snapshots[revision]; !ok {
		return nil, ErrEmpty
	}
	if view := s.admissions[revision]; view != nil {
		return view, nil
	}
	var snap *config.Snapshot
	var err error
	if revision == s.data.Revision {
		snap, err = s.activeView()
	} else {
		raw := s.data.Snapshots[revision]
		if holdWriteGate {
			err = s.outsideWriteLock(func() error {
				snap, err = decodeSnapshot(raw)
				return err
			})
		} else {
			s.mu.Unlock()
			snap, err = decodeSnapshot(raw)
			s.mu.Lock()
			if readErr := s.readyRead(ctx); readErr != nil {
				return nil, readErr
			}
		}
		if _, exists := s.data.Snapshots[revision]; !exists {
			return nil, ErrEmpty
		}
		if err == nil {
			if view := s.admissions[revision]; view != nil {
				return view, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	v := admissionVersion{snmpAvailability: snap.SNMPAvailability, availability: snap.AgentAvailability, revision: revision, hosts: map[string]*admissionHost{}, pollKeys: map[string]pollAvailabilityKey{}}
	for _, h := range snap.Hosts {
		if !config.Active(h.Enabled) {
			v.hosts[h.Name] = &admissionHost{agent: h}
			continue
		}
		host := admissionHost{snmp: map[int64]config.SNMPInterface{}, snmpEpoch: map[string]int64{}, snmpKeys: map[string]string{}, agent: h, agentEpoch: map[string]int64{}, agentKeys: map[string]string{}, passive: map[int64]config.AgentInterface{}, items: map[int64]string{}, keys: map[string]int64{}}
		host.numericKeys = make(map[int64]string)
		for _, it := range h.Items {
			key := it.OriginalKey
			if key == "" {
				key = it.Key
			}
			if id := config.StreamItemID(it); id != 0 {
				if host.streamKeys == nil {
					host.streamKeys = make(map[uint64]string)
				}
				host.streamKeys[id] = key
			}
			if !config.Active(it.Enabled) {
				continue
			}
			if (it.ValueType == "uint" || it.ValueType == "float") && it.Discovery == nil && !it.HostObjectItem {
				host.numericKeys[it.ID] = key
			}
			host.items[it.ID] = it.Mode
			if it.Mode == "passive" {
				a, err := config.AgentForItem(h, it)
				if err != nil {
					return nil, err
				}
				host.passive[it.ID] = a
				epoch := passiveEpoch(snap, h, a)
				host.agentEpoch[a.ID] = epoch
				slot := "agent\x00" + h.Name + "\x00" + a.ID
				if existing, exists := v.pollKeys[slot]; !exists {
					key := passiveKey(h, a, epoch)
					host.agentKeys[a.ID] = key
					v.pollKeys[slot] = pollAvailabilityKey{current: key, state: PassiveAvailability{Available: 2}}
				} else {
					host.agentKeys[a.ID] = existing.current
				}
			}
			if it.Mode == "snmp" {
				a, err := config.SNMPForItem(h, it)
				if err != nil {
					return nil, err
				}
				host.snmp[it.ID] = a
				epoch := snmpEpoch(snap, h, a)
				host.snmpEpoch[a.ID] = epoch
				slot := "snmp\x00" + h.Name + "\x00" + a.ID
				if existing, exists := v.pollKeys[slot]; !exists {
					stateKey := snmpStateKey(h, a, epoch)
					host.snmpKeys[a.ID] = stateKey
					key := pollAvailabilityKey{current: stateKey, state: PassiveAvailability{Available: 2}}
					if epoch == 0 {
						key.legacy = SNMPAvailabilityKey(config.HostIdentity(h), a.ID)
					}
					v.pollKeys[slot] = key
				} else {
					host.snmpKeys[a.ID] = existing.current
				}
			}

			host.keys[it.Key] = it.ID
			if it.OriginalKey != "" {
				host.keys[it.OriginalKey] = it.ID
			}
		}
		v.hosts[h.Name] = &host
	}
	if s.admissions == nil {
		s.admissions = make(map[int64]*admissionVersion)
	}
	if revision == s.data.Revision || s.queuedRevisions[revision] > 0 || s.snapshotPins[revision] > 0 {
		s.admissions[revision] = &v
	}
	return &v, nil
}

func (s *Store) evictAdmission(rev int64) {
	if rev != s.data.Revision && s.queuedRevisions[rev] == 0 && s.snapshotPins[rev] == 0 {
		delete(s.admissions, rev)
	}
}

// These indexes are rebuilt from committed state, never a second persistence path.
type outputIndex struct {
	pending, failed int64
	ids             []int64
	head, stale     int
	failedStreams   map[string][]int64
	blocked         map[string]map[int64]struct{}
}

func (q *outputIndex) addFailed(stream string, id int64) {
	if stream == "" {
		return
	}
	if q.failedStreams == nil {
		q.failedStreams = make(map[string][]int64)
	}
	ids := q.failedStreams[stream]
	i, _ := slices.BinarySearch(ids, id)
	q.failedStreams[stream] = slices.Insert(ids, i, id)
}

func (q *outputIndex) removeFailed(stream string, id int64) {
	ids := q.failedStreams[stream]
	i, ok := slices.BinarySearch(ids, id)
	if !ok {
		return
	}
	if i == 0 {
		ids = ids[1:]
	} else {
		ids = slices.Delete(ids, i, i+1)
	}
	if len(ids) == 0 {
		delete(q.failedStreams, stream)
	} else {
		q.failedStreams[stream] = ids
	}
}

func (q *outputIndex) barrier(stream string) int64 {
	if ids := q.failedStreams[stream]; len(ids) != 0 {
		return ids[0]
	}
	return 0
}

func (q *outputIndex) block(stream string, id int64) bool {
	barrier := q.barrier(stream)
	if barrier == 0 || id <= barrier {
		return false
	}
	if q.blocked == nil {
		q.blocked = make(map[string]map[int64]struct{})
	}
	if q.blocked[stream] == nil {
		q.blocked[stream] = make(map[int64]struct{})
	}
	q.blocked[stream][id] = struct{}{}
	return true
}

func (q *outputIndex) removeBlocked(stream string, id int64) bool {
	ids := q.blocked[stream]
	if _, ok := ids[id]; !ok {
		return false
	}
	delete(ids, id)
	if len(ids) == 0 {
		delete(q.blocked, stream)
	}
	return true
}

type outputMembership struct {
	barriers map[string]int64
	replayed []int64
	refresh  bool
}

// Reclassify only streams whose first failure changed. Healthy deliveries use
// the normal stale-prefix path and never touch a quarantined stream's backlog.
func (s *Store) updateOutputIndex(q *outputIndex, change *outputMembership) {
	restored := change.replayed[:0]
	for _, id := range change.replayed {
		if v, ok := s.data.Outbox[id]; ok && !v.Failed && !q.block(v.Stream, id) {
			restored = append(restored, id)
		}
	}
	for stream, before := range change.barriers {
		after := q.barrier(stream)
		switch {
		case after != 0 && (before == 0 || after < before):
			change.refresh = true
		case before != 0 && (after == 0 || after > before):
			for id := range q.blocked[stream] {
				if after == 0 || id <= after {
					restored = append(restored, id)
					q.removeBlocked(stream, id)
				}
			}
		}
	}
	if !change.refresh && len(restored) == 0 {
		return
	}
	active := slices.DeleteFunc(q.ids[q.head:], func(id int64) bool {
		v, ok := s.data.Outbox[id]
		return !ok || v.Failed || q.block(v.Stream, id)
	})
	if len(restored) != 0 {
		active = append(active, restored...)
		slices.Sort(active)
		active = slices.Compact(active)
	}
	q.ids, q.head, q.stale = active, 0, 0
}

func (s *Store) rebuildIndexes() {
	s.rebuildAgentSessions()
	s.snmpReceipts = nil
	s.nonTrendState = nil
	s.hostObjectSchedules = nil
	s.hostObjectQueued = nil
	s.triggerKeys = nil
	s.openTriggerKeys = nil
	s.trendKeys = make(map[int64][]trendKey)
	for k, v := range s.data.State {
		s.indexState(k, "", &v, true)
	}
	for _, rows := range s.trendKeys {
		slices.SortFunc(rows, compareTrend)
	}
	s.inboxOrder = nil
	s.inboxHead = 0
	for id := range s.data.Inbox {
		s.inboxOrder = append(s.inboxOrder, id)
	}
	sort.Slice(s.inboxOrder, func(i, j int) bool { return s.inboxOrder[i] < s.inboxOrder[j] })
	s.outboxOrder = map[string]*outputIndex{}
	s.failedCount = 0
	s.historyCount = 0
	s.historySegmentItems = make(map[uint64]map[int64]int)
	s.historyPrefix = nil
	s.historySegments = make(map[uint64]historySegmentUsage)
	for id, v := range s.data.Outbox {
		q := s.outboxOrder[v.Category]
		if q == nil {
			q = &outputIndex{}
			s.outboxOrder[v.Category] = q
		}
		if v.Failed {
			q.addFailed(v.Stream, id)
			s.failedCount++
			q.failed++
		} else {
			q.pending++
		}
	}
	for id, v := range s.data.Outbox {
		if q := s.outboxOrder[v.Category]; !v.Failed && !q.block(v.Stream, id) {
			q.ids = append(q.ids, id)
		}
	}
	for _, q := range s.outboxOrder {
		sort.Slice(q.ids, func(i, j int) bool { return q.ids[i] < q.ids[j] })
	}
	for item, rows := range s.data.History {
		s.historyCount += int64(len(rows))
		for _, row := range rows {
			s.trackHistorySegment(item, row, 1)
		}
		less := func(i, j int) bool { return historyNewer(rows[j], rows[i]) }
		if !sort.SliceIsSorted(rows, less) {
			sort.Slice(rows, less)
		}
	}
}

func (s *Store) addHistory(item int64, ref historyRef) {
	s.trackHistorySegment(item, ref, 1)
	rows := s.data.History[item]
	if len(rows) == cap(rows) {
		delete(s.historyPrefix, item)
	}
	if len(rows) == 0 || !historyNewer(rows[len(rows)-1], ref) {
		s.data.History[item] = append(rows, ref)
		return
	}
	// Most samples append in time order. Late samples pay an O(N) insertion,
	// keeping every subsequent shifted/count lookup bounded by its result size.
	s.detachHistory(item)
	rows = s.data.History[item]
	pos := sort.Search(len(rows), func(i int) bool { return historyNewer(rows[i], ref) })
	rows = append(rows, historyRef{})
	copy(rows[pos+1:], rows[pos:])
	rows[pos] = ref
	s.data.History[item] = rows
}

func (s *Store) compactOutputIndex(q *outputIndex) {
	if q == nil {
		return
	}
	if q.pending == 0 && len(q.blocked) == 0 {
		q.ids = nil
		q.head = 0
		q.stale = 0
		return
	}
	for q.head < len(q.ids) {
		if _, ok := s.data.Outbox[q.ids[q.head]]; ok {
			break
		}
		q.head++
		q.stale--
	}
	if q.head == len(q.ids) {
		q.ids = nil
		q.head = 0
		q.stale = 0
		return
	}
	// Reserved or backed-off records can remain pending while later streams deliver.
	// Compact those holes as well as the normal consumed prefix, keeping index memory
	// proportional to remaining records instead of the lifetime delivery count.
	if q.stale >= 4096 && q.stale*2 >= len(q.ids)-q.head {
		kept := make([]int64, 0, len(q.ids)-q.head-q.stale)
		for _, id := range q.ids[q.head:] {
			if _, ok := s.data.Outbox[id]; ok {
				kept = append(kept, id)
			}
		}
		q.ids = kept
		q.head = 0
		q.stale = 0
	} else if q.head >= 4096 && q.head*2 >= len(q.ids) {
		q.ids = append([]int64(nil), q.ids[q.head:]...)
		q.head = 0
	}
}

func (s *Store) outputIDs(category string) []int64 {
	q := s.outboxOrder[category]
	if q == nil {
		return nil
	}
	s.compactOutputIndex(q)
	if q.head >= len(q.ids) {
		return nil
	}
	return q.ids[q.head:]
}
