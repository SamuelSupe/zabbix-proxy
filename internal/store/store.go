package store

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

var (
	ErrFull           = errors.New("durable queue capacity reached")
	ErrEmpty          = errors.New("durable queue is empty")
	ErrLocked         = errors.New("state directory is already in use")
	ErrRecordTooLarge = errors.New("transaction exceeds WAL record limit")
)

type Input struct {
	Close        *ProblemClose `json:",omitempty"`
	Kind         string        `json:",omitempty"`
	ID, Revision int64
	Host         string
	ItemID       int64
	Value        wire.Value
}
type Output struct {
	// Raw is consumed when routing Stream data and never persisted with mapped points.
	Raw              *wire.SenderValue `json:"-"`
	TriggerHost      string            `json:",omitempty"`
	TriggerID        string            `json:",omitempty"`
	Stream, Category string
	Payload          []byte
}
type Sample struct {
	ItemID, Clock, NS int64
	Value, Type       string
	Log               *LogMetadata `json:"log,omitempty"`
}
type LogMetadata struct {
	Source             string
	Severity           int
	EventID, Timestamp int64
}
type NestedInput struct {
	Host, Key, Value string
	Clock, NS        int64
}
type DiscoveryResult struct {
	CheckedAt int64 `json:"-"`
	// These callbacks run under the WAL writer lock and must not access Store.
	References func(string) ([]string, error)                  `json:"-"`
	Recover    func(int64, []RetiredTrigger) ([]Output, error) `json:"-"`
	Errors     []string
	Nested     []NestedInput
	Hosts      []config.Host
	ConfigHash string
	Host       string
	Rule       config.Item
	Items      []config.Item
	Triggers   []config.Trigger
}
type ProblemEvent struct {
	Host    string
	Trigger config.Trigger
	Fault   string
	Groups  []string
}
type Result struct {
	ProblemEvents []ProblemEvent
	Discoveries   []*DiscoveryResult
	History       []Sample
	Outputs       []Output
	State         map[string]string
}
type Batch struct {
	NextAttempt time.Time
	IDs         []int64
	Payload     []byte
	Attempts    int
}

type Store struct {
	agentMu                            sync.Mutex
	agentQueue                         []*agentAdmission
	agentWriting                       bool
	agentClosed                        bool
	agentDone                          chan struct{}
	inboxChanged                       chan struct{}
	deliveryChanged                    map[string]chan struct{}
	online                             bool
	checkpointDone                     chan struct{}
	checkpointHistory                  map[int64][]historyRef
	compacting                         bool
	compactionChecked                  map[uint64]int
	historySegmentItems                map[uint64]map[int64]int
	historyPrefix                      map[int64]int
	historySegments                    map[uint64]historySegmentUsage
	calculatedCursor, hostObjectCursor int
	journalWriter
	replica                   *ReplicaOptions
	pendingReplica            *replicaRecord
	replicaSending            chan struct{}
	replicaMaintenance        chan struct{}
	replicaCheckpointWanted   bool
	replicaCompactWanted      bool
	channels                  map[string]*journalWriter
	MaxPending                int
	mu                        sync.Mutex
	readerPinMu               sync.Mutex
	readerCond                *sync.Cond
	readerEpoch               uint64
	activeReaders             map[uint64]int
	closeDone                 chan struct{}
	readerMu                  sync.Mutex
	readerOrder               list.List
	readerFiles               map[readerKey]*list.Element
	lock                      *os.File
	checkpointMissing         bool
	fault                     error
	closing                   bool
	closed                    bool
	data                      diskState
	inboxOrder                []int64
	inboxHead                 int
	inboxRevisions            map[int64]int64
	queuedRevisions           map[int64]int
	snapshotPins              map[int64]int
	outboxOrder               map[string]*outputIndex
	failedCount, historyCount int64
	inputRecord               recordRef
	inputCache                []Input
	admissions                map[int64]*admissionVersion
	availabilityVersion       uint64
	agentSessions             map[string]map[string]struct{}
	snmpReceipts              map[string]int64
	trendKeys                 map[int64][]trendKey
	nonTrendState             map[string]struct{}
	hostObjectSchedules       map[string]hostObjectScheduleEntry
	hostObjectQueued          map[string]struct{}
	triggerKeys               map[string]struct{}
	openTriggerKeys           map[string]struct{}
	activeTriggersSnap        *config.Snapshot
	activeTriggersByKey       map[string]Problem
	activeSnapshot            *config.Snapshot
	identityGeneration        uint64
	computationGeneration     uint64
}

// Queue and history payloads stay in WAL segments. Checkpoints contain references,
// so recovery does not require retaining an outage's worth of payloads in RAM.
type recordRef struct {
	Channel  string `json:",omitempty"`
	Segment  uint64
	Offset   int64
	Size     uint32
	Sequence uint64
}
type valueRef struct {
	Record recordRef
	Index  int
}
type queuedOutput struct {
	Ref          *valueRef `json:",omitempty"`
	PayloadBytes int       `json:",omitempty"`
	ID           int64
	Output
}
type delivery struct {
	Ref              valueRef
	Category, Stream string
	Attempts         int
	Next             int64
	Failed           bool
	Error            string
	PayloadBytes     int `json:",omitempty"`
}
type historyRef struct {
	Ref       valueRef
	Clock, NS int64
	Bytes     uint32 `json:",omitempty"`
	OrderSeq  uint64 `json:",omitempty"`
	OrderIdx  int    `json:",omitempty"`
}
type LogCursor struct {
	Size  uint64
	Mtime int64
}
type itemRetention struct {
	Revision        int64
	History, Trends string
}
type diskState struct {
	Replica                         *replicaHead      `json:",omitempty"`
	ChannelSequences                map[string]uint64 `json:",omitempty"`
	Version                         int
	Sequence                        uint64
	NextItem, NextInput, NextOutput int64
	Revision                        int64
	Snapshots                       map[int64]json.RawMessage
	RetiredRetention                map[int64]itemRetention `json:",omitempty"`
	Identity                        map[string]int64
	Inbox                           map[int64]valueRef
	Outbox                          map[int64]delivery
	History                         map[int64][]historyRef
	Dedup                           map[string]bool       `json:",omitempty"` // v24 and earlier
	AgentReceipts                   map[string]receiptIDs `json:",omitempty"`
	Cursors                         map[int64]LogCursor
	State                           map[string]string
	Seen                            map[int64]int64
	Hosts                           map[string]map[string]int64
}
type deliveryUpdate struct {
	ID     int64
	Action string
	Next   int64
	Error  string
}

// Each transaction is one checksummed WAL record and exactly one durability boundary.
type transaction struct {
	historySizes   []uint32
	snapshotRaw    json.RawMessage
	EncryptionCopy bool                        `json:",omitempty"`
	Maintenance    bool                        `json:",omitempty"`
	Replica        *replicaHead                `json:",omitempty"`
	HistoryCopy    bool                        `json:",omitempty"`
	Relocations    map[int64]valueRef          `json:",omitempty"`
	DropSnapshots  []int64                     `json:",omitempty"`
	Retention      map[int64]*itemRetention    `json:",omitempty"`
	Snapshot       *config.Snapshot            `json:",omitempty"`
	Identity       map[string]int64            `json:",omitempty"`
	Inputs         []Input                     `json:",omitempty"`
	Dedup          []string                    `json:",omitempty"` // v24 and earlier
	Receipt        *agentReceipt               `json:",omitempty"`
	Receipts       []agentReceipt              `json:",omitempty"`
	DropReceipts   []string                    `json:",omitempty"`
	Cursors        map[int64]LogCursor         `json:",omitempty"`
	DropCursors    []int64                     `json:",omitempty"`
	Consume        inputIDs                    `json:",omitempty"`
	History        []Sample                    `json:",omitempty"`
	Outputs        []queuedOutput              `json:",omitempty"`
	State          map[string]*string          `json:",omitempty"`
	Seen           map[int64]int64             `json:",omitempty"`
	Hosts          map[string]map[string]int64 `json:",omitempty"`
	Updates        []deliveryUpdate            `json:",omitempty"`
	Prune          map[int64]int64             `json:",omitempty"`
}

func emptyState() diskState {
	return diskState{Version: checkpointVersion, Snapshots: map[int64]json.RawMessage{}, Identity: map[string]int64{}, Inbox: map[int64]valueRef{}, Outbox: map[int64]delivery{}, History: map[int64][]historyRef{}, AgentReceipts: map[string]receiptIDs{}, Cursors: map[int64]LogCursor{}, State: map[string]string{}, Seen: map[int64]int64{}, Hosts: map[string]map[string]int64{}}
}

func Open(path string, max int) (*Store, error) {
	return open(path, max, nil)
}

func (s *Store) Encrypted() bool { return s.cipher != nil }

func open(path string, max int, replica *ReplicaOptions) (*Store, error) {
	return openState(path, max, replica, false)
}

func openState(path string, max int, replica *ReplicaOptions, migration bool) (*Store, error) {
	if max <= 0 {
		return nil, fmt.Errorf("max pending must be positive")
	}
	encoding, err := configuredStateCipher(migration)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(path, "writer.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrLocked
	}
	s := &Store{MaxPending: max, journalWriter: journalWriter{dir: path, cipher: encoding}, lock: f, data: emptyState(), replica: replica, outboxOrder: map[string]*outputIndex{},
		inboxRevisions: map[int64]int64{}, queuedRevisions: map[int64]int{}, snapshotPins: map[int64]int{}}
	if err = s.checkReplicaManifest(); err != nil {
		s.Close()
		return nil, err
	}
	if err = s.recover(); err != nil {
		s.Close()
		return nil, err
	}
	if err = s.migrateAgentReceipts(); err != nil {
		s.Close()
		return nil, err
	}
	if err = s.recoverChannels(); err != nil {
		s.Close()
		return nil, err
	}
	if err = s.validateLiveRecords(); err != nil {
		s.Close()
		return nil, err
	}
	clear(s.queuedRevisions)
	for _, rev := range s.inboxRevisions {
		s.queuedRevisions[rev]++
	}
	// Compute the cold-copy seed digest before startup upgrades rewrite local
	// checkpoint or channel WAL files with node-local nonces or chunk layouts.
	var initialSeed string
	if replica != nil && s.data.Replica == nil {
		if initialSeed, err = s.seedDigest(); err != nil {
			s.Close()
			return nil, fmt.Errorf("replica seed: %w", err)
		}
	}
	// Publish the reader barrier before accepting data under new durable semantics.
	// Older binaries must not ignore channel references or versioned computation state.
	if !migration && (s.data.Version < checkpointVersion || s.checkpointMissing) {
		s.data.Version = checkpointVersion
		if err = s.checkpoint(); err != nil {
			s.Close()
			return nil, fmt.Errorf("WAL upgrade: %w", err)
		}
	}
	if !migration {
		if err = s.migrateOutputs(); err != nil {
			s.Close()
			return nil, fmt.Errorf("outbox migration: %w", err)
		}
	}
	if replica != nil {
		if err = s.openReplica(initialSeed); err != nil {
			s.Close()
			return nil, err
		}
	}
	if s.activeSnapshot == nil && s.data.Snapshots[s.data.Revision] != nil {
		s.activeSnapshot, err = decodeSnapshot(s.data.Snapshots[s.data.Revision])
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("active snapshot: %w", err)
		}
	}
	s.online = true
	return s, nil
}
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		s.mu.Lock()
		return
	}
	// Reject new work immediately so continuous writers cannot starve shutdown.
	s.closing = true
	for s.checkpointDone != nil || s.replicaSending != nil || s.replicaMaintenance != nil {
		done := s.replicaSending
		if done == nil {
			done = s.replicaMaintenance
		}
		if done == nil {
			done = s.checkpointDone
		}
		s.mu.Unlock()
		<-done
		s.mu.Lock()
	}
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		s.mu.Lock()
		return
	}
	s.closed = true
	s.closeDone = make(chan struct{})
	defer close(s.closeDone)
	s.agentMu.Lock()
	s.agentClosed = true
	agentDone := s.agentDone
	s.agentMu.Unlock()
	epoch := s.advanceReaderEpoch()
	s.mu.Unlock()
	if agentDone != nil {
		<-agentDone
	}
	s.waitReaders(epoch)
	s.mu.Lock()
	for entry := s.readerOrder.Front(); entry != nil; entry = entry.Next() {
		entry.Value.(*readerHandle).file.Close()
	}
	s.readerOrder.Init()
	s.readerFiles = nil
	for _, channel := range s.channels {
		if channel.journal != nil {
			channel.journal.Close()
		}
	}
	if s.journal != nil {
		s.journal.Close()
	}
	if s.lock != nil {
		syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		s.lock.Close()
	}
}
func (s *Store) ready(ctx context.Context) error {
	for s.replicaSending != nil {
		done := s.replicaSending
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		s.mu.Lock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return s.readyRead(ctx)
}

func (s *Store) readyRead(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed || s.closing {
		return os.ErrClosed
	}
	if s.fault != nil {
		return s.fault
	}
	if s.pendingReplica != nil && s.replicaSending == nil {
		return ErrReplicaUnavailable
	}
	return nil
}
func (s *Store) apply(t transaction, ref recordRef) {
	d := &s.data
	if t.EncryptionCopy {
		if ref.Channel == "" {
			d.Sequence = ref.Sequence
		}
		return
	}
	if t.Snapshot != nil || len(t.DropSnapshots)+len(t.History)+len(t.Prune)+len(t.Consume) != 0 {
		s.computationGeneration++
	} else {
		// Poller reachability is read when scheduling an internal item. Its
		// value is captured in the input before the computation worker sees it.
		for key := range t.State {
			if !strings.HasPrefix(key, "agent:availability:") && !strings.HasPrefix(key, "snmp:reachability:") &&
				!strings.HasPrefix(key, "calculated:queued:") && !strings.HasPrefix(key, "calculated:schedule:") &&
				key != "timer:queued" && !strings.HasPrefix(key, "snmp:receipt:") && !strings.HasPrefix(key, "snmp:usm-clock:") && !strings.HasPrefix(key, "snmp:trap-file:") && !strings.HasPrefix(key, snmpObjectReceiptPrefix) &&
				!strings.HasPrefix(key, "hostobject:queued:") && !strings.HasPrefix(key, "hostobject:schedule:") {
				s.computationGeneration++
				break
			}
		}
	}
	if t.Replica != nil {
		d.Replica = t.Replica
	}
	if t.Snapshot != nil {
		d.Snapshots[t.Snapshot.Revision] = t.snapshotRaw
		s.activeSnapshot = t.Snapshot
		s.availabilityVersion++
		previous := d.Revision
		d.Revision = t.Snapshot.Revision
		s.evictAdmission(previous)
	}
	for _, revision := range t.DropSnapshots {
		delete(d.Snapshots, revision)
		delete(s.admissions, revision)
	}
	if len(t.Retention) > 0 && d.RetiredRetention == nil {
		d.RetiredRetention = map[int64]itemRetention{}
	}
	for id, policy := range t.Retention {
		if policy == nil {
			delete(d.RetiredRetention, id)
		} else {
			d.RetiredRetention[id] = *policy
		}
	}
	if len(t.Identity) != 0 {
		s.identityGeneration++
	}
	for k, id := range t.Identity {
		if id == 0 {
			delete(d.Identity, k)
			continue
		}
		d.Identity[k] = id
		if id > d.NextItem {
			d.NextItem = id
		}
	}
	for i, v := range t.Inputs {
		d.Inbox[v.ID] = valueRef{ref, i}
		s.inboxRevisions[v.ID] = v.Revision
		s.queuedRevisions[v.Revision]++
		s.inboxOrder = append(s.inboxOrder, v.ID)
		if v.ID > d.NextInput {
			d.NextInput = v.ID
		}
	}
	if len(t.Inputs) != 0 && s.inboxChanged != nil {
		close(s.inboxChanged)
		s.inboxChanged = nil
	}
	if len(t.Dedup) > 0 {
		if d.Dedup == nil {
			d.Dedup = map[string]bool{}
		}
		for _, key := range t.Dedup {
			d.Dedup[key] = true
		}
	}
	applyReceipt := func(receipt agentReceipt) {
		ids, exists := d.AgentReceipts[receipt.Session]
		for _, id := range receipt.IDs {
			ids = ids.add(id)
		}
		d.AgentReceipts[receipt.Session] = ids
		if receipt.Observed != 0 {
			key := agentReceiptLastSeen + receipt.Session
			val := strconv.FormatInt(receipt.Observed, 10)
			s.indexState(key, d.State[key], &val, false)
			d.State[key] = val
		}
		if !exists {
			s.trackAgentSession(receipt.Session, true)
		}
	}
	if t.Receipt != nil {
		applyReceipt(*t.Receipt)
	}
	for _, receipt := range t.Receipts {
		applyReceipt(receipt)
	}
	for _, session := range t.DropReceipts {
		s.dropAgentSession(session)
	}
	for _, id := range t.DropCursors {
		delete(d.Cursors, id)
	}
	for id, v := range t.Cursors {
		d.Cursors[id] = v
	}
	if len(t.Consume) > 0 {
		for _, id := range t.Consume {
			delete(d.Inbox, id)
			if rev, ok := s.inboxRevisions[id]; ok {
				if s.queuedRevisions[rev] <= 1 {
					delete(s.queuedRevisions, rev)
					s.evictAdmission(rev)
				} else {
					s.queuedRevisions[rev]--
				}
				delete(s.inboxRevisions, id)
			}
		}
		if len(d.Inbox) == 0 {
			s.inputCache = nil
			s.inputRecord = recordRef{}
			s.inboxOrder = nil
			s.inboxHead = 0
		} else {
			for s.inboxHead < len(s.inboxOrder) {
				if _, ok := d.Inbox[s.inboxOrder[s.inboxHead]]; ok {
					break
				}
				s.inboxHead++
			}
			if s.inboxHead >= 4096 && s.inboxHead*2 >= len(s.inboxOrder) {
				s.inboxOrder = append([]int64(nil), s.inboxOrder[s.inboxHead:]...)
				s.inboxHead = 0
			}
		}
	}
	if !t.HistoryCopy {
		s.historyCount += int64(len(t.History))
		for i, v := range t.History {
			var size uint32
			if t.historySizes != nil {
				size = t.historySizes[i]
			} else {
				size = historySampleSize(v)
			}
			s.addHistory(v.ItemID, historyRef{Ref: valueRef{ref, i}, Clock: v.Clock, NS: v.NS, Bytes: size})
		}
	}
	for i, v := range t.Outputs {
		s.signalDelivery(v.Category)
		d.Outbox[v.ID] = delivery{Ref: valueRef{ref, i}, Category: v.Category, Stream: v.Stream, PayloadBytes: len(v.Payload)}
		if v.Ref != nil {
			queued := d.Outbox[v.ID]
			queued.Ref, queued.PayloadBytes = *v.Ref, v.PayloadBytes
			d.Outbox[v.ID] = queued
		}
		q := s.outboxOrder[v.Category]
		if q == nil {
			q = &outputIndex{}
			s.outboxOrder[v.Category] = q
		}
		if !q.block(v.Stream, v.ID) {
			q.ids = append(q.ids, v.ID)
		}
		q.pending++
		if v.ID > d.NextOutput {
			d.NextOutput = v.ID
		}
	}
	for id, ref := range t.Relocations {
		if v, ok := d.Outbox[id]; ok {
			v.Ref = ref
			d.Outbox[id] = v
		}
	}
	if t.Maintenance {
		s.trimTrendPrefixes(t.State)
	}
	for k, v := range t.State {
		s.indexState(k, d.State[k], v, false)
		if v == nil {
			delete(d.State, k)
		} else {
			d.State[k] = *v
		}
	}
	for id, seen := range t.Seen {
		if seen == 0 {
			delete(d.Seen, id)
		} else {
			d.Seen[id] = seen
		}
	}
	for host, status := range t.Hosts {
		if status == nil {
			delete(d.Hosts, host)
			continue
		}
		if d.Hosts[host] == nil {
			d.Hosts[host] = map[string]int64{}
		}
		for k, v := range status {
			d.Hosts[host][k] = v
		}
	}
	var membership map[*outputIndex]*outputMembership
	barrierChange := func(q *outputIndex, stream string) *outputMembership {
		if membership == nil {
			membership = make(map[*outputIndex]*outputMembership)
		}
		change := membership[q]
		if change == nil {
			change = &outputMembership{barriers: make(map[string]int64)}
			membership[q] = change
		}
		if _, exists := change.barriers[stream]; !exists && stream != "" {
			change.barriers[stream] = q.barrier(stream)
		}
		return change
	}
	var deliveredMask uint8
	for _, u := range t.Updates {
		v, ok := d.Outbox[u.ID]
		if !ok {
			continue
		}
		q := s.outboxOrder[v.Category]
		s.signalDelivery(v.Category)
		switch u.Action {
		case "delivered":
			if v.Failed {
				barrierChange(q, v.Stream)
				q.removeFailed(v.Stream, u.ID)
				s.failedCount--
				q.failed--
			} else {
				q.pending--
				if !q.removeBlocked(v.Stream, u.ID) {
					q.stale++
				}
				if idx := categoryIndex(v.Category); idx >= 0 {
					deliveredMask |= 1 << uint(idx)
				}
			}
			delete(d.Outbox, u.ID)
			continue
		case "retry":
			v.Attempts++
			v.Next = u.Next
			v.Error = u.Error
		case "failed":
			if !v.Failed {
				change := barrierChange(q, v.Stream)
				if !q.removeBlocked(v.Stream, u.ID) {
					change.refresh = true
				}
				q.addFailed(v.Stream, u.ID)
				s.failedCount++
				q.failed++
				q.pending--
			}
			v.Failed = true
			v.Error = u.Error
		case "replay":
			if v.Failed {
				change := barrierChange(q, v.Stream)
				change.replayed = append(change.replayed, u.ID)
				change.refresh = true
				q.removeFailed(v.Stream, u.ID)
				s.failedCount--
				q.failed--
				q.pending++
			}
			v.Failed = false
			v.Attempts = 0
			v.Next = 0
			v.Error = ""
		}
		d.Outbox[u.ID] = v
	}
	for q, change := range membership {
		s.updateOutputIndex(q, change)
	}
	if deliveredMask != 0 {
		for idx, cat := range outputCategories {
			if deliveredMask&(1<<uint(idx)) != 0 {
				s.compactOutputIndex(s.outboxOrder[cat])
			}
		}
	}
	for id, cutoff := range t.Prune {
		rows := d.History[id]
		first := sort.Search(len(rows), func(i int) bool { return rows[i].Clock >= cutoff })
		s.historyCount -= int64(first)
		for _, row := range rows[:first] {
			s.trackHistorySegment(id, row, -1)
		}
		if first == len(rows) {
			delete(d.History, id)
			delete(s.historyPrefix, id)
		} else if first != 0 {
			if s.historyPrefix == nil {
				s.historyPrefix = make(map[int64]int)
			}
			live := rows[first:]
			s.historyPrefix[id] += first
			if s.historyPrefix[id] >= max(64, len(live)/4) || cap(live) > 2*len(live) && cap(live)-len(live) > 1024 {
				live = slices.Clone(live)
				delete(s.historyPrefix, id)
			}
			d.History[id] = live
		}
	}
	if ref.Channel == "" {
		d.Sequence = ref.Sequence
		s.sequence = ref.Sequence
	}
}
