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
	TriggerHost      string `json:",omitempty"`
	TriggerID        string `json:",omitempty"`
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
	channels                  map[string]*journalWriter
	MaxPending                int
	mu                        sync.Mutex
	readerLifetime            sync.RWMutex
	readerMu                  sync.Mutex
	readerOrder               list.List
	readerFiles               map[string]*list.Element
	lock                      *os.File
	checkpointMissing         bool
	fault                     error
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
	activeSnapshot            *config.Snapshot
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
	// Publish the reader barrier before accepting data under new durable semantics.
	// Older binaries must not ignore channel references or versioned computation state.
	if !migration && (s.data.Version < checkpointVersion || s.checkpointMissing) {
		s.data.Version = checkpointVersion
		if err = s.checkpoint(); err != nil {
			s.Close()
			return nil, fmt.Errorf("WAL upgrade: %w", err)
		}
	}
	if err = s.migrateOutputs(); err != nil {
		s.Close()
		return nil, fmt.Errorf("outbox migration: %w", err)
	}
	if replica != nil {
		if err = s.openReplica(); err != nil {
			s.Close()
			return nil, err
		}
	}
	s.online = true
	return s, nil
}
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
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
		return
	}
	s.closed = true
	s.readerLifetime.Lock()
	for entry := s.readerOrder.Front(); entry != nil; entry = entry.Next() {
		entry.Value.(*readerHandle).file.Close()
	}
	s.readerOrder.Init()
	s.readerFiles = nil
	s.readerLifetime.Unlock()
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
	if s.closed {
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
func (s *Store) snapshot(rev int64) (*config.Snapshot, error) {
	if rev == 0 {
		rev = s.data.Revision
	}
	b, ok := s.data.Snapshots[rev]
	if !ok {
		return nil, ErrEmpty
	}
	var snap config.Snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}
func (s *Store) Snapshot(ctx context.Context, rev int64) (*config.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	return s.snapshot(rev)
}

func (s *Store) activeView() (*config.Snapshot, error) {
	if s.activeSnapshot != nil && s.activeSnapshot.Revision == s.data.Revision {
		return s.activeSnapshot, nil
	}
	snap, err := s.snapshot(0)
	if err == nil {
		s.activeSnapshot = snap
	}
	return snap, err
}

// ActiveSnapshotView returns the shared, read-only active configuration.
// Use Snapshot when a detached copy is needed.
func (s *Store) ActiveSnapshotView(ctx context.Context) (*config.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	return s.activeView()
}

// AcquireSnapshot pins a shared, read-only revision while a request may enqueue
// work under it. Release the pin after enqueueing or abandoning the work.
func (s *Store) AcquireSnapshot(ctx context.Context) (*config.Snapshot, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return nil, nil, err
	}
	snap, err := s.activeView()
	if err != nil {
		return nil, nil, err
	}
	return snap, s.pinRevision(snap.Revision), nil
}

// PinRevision lets the poller dispatch a job only if its selected revision is
// still available. No network collection starts before it owns the pin.
func (s *Store) PinRevision(ctx context.Context, rev int64) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	if _, ok := s.data.Snapshots[rev]; !ok {
		return nil, ErrEmpty
	}
	return s.pinRevision(rev), nil
}

func (s *Store) pinRevision(rev int64) func() {
	s.snapshotPins[rev]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.snapshotPins[rev] == 1 {
			delete(s.snapshotPins, rev)
			s.evictAdmission(rev)
		} else {
			s.snapshotPins[rev]--
		}
	}
}
func identityKey(host, key string) string {
	b, _ := json.Marshal([2]string{host, key})
	return string(b)
}

func itemIdentityKey(item config.Item) string {
	if item.HostObjectItem {
		return "\x00host-object:" + item.Key
	}
	if item.OriginalKey != "" {
		return item.OriginalKey
	}
	return item.Key
}
func (s *Store) itemID(t *transaction, host, key string) int64 {
	k := identityKey(host, key)
	if id := s.data.Identity[k]; id != 0 {
		return id
	}
	if id := t.Identity[k]; id != 0 {
		return id
	}
	if t.Identity == nil {
		t.Identity = map[string]int64{}
	}
	id := s.data.NextItem + int64(len(t.Identity)) + 1
	t.Identity[k] = id
	return id
}
func (s *Store) Apply(ctx context.Context, snap *config.Snapshot) error {
	return s.applyConfiguration(ctx, snap, nil)
}

// ApplyExpected refuses a stale preview without changing IDs or the active graph.
func (s *Store) ApplyExpected(ctx context.Context, snap *config.Snapshot, revision int64) error {
	return s.applyConfiguration(ctx, snap, &revision)
}
func (s *Store) applyConfiguration(ctx context.Context, snap *config.Snapshot, expected *int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	if expected != nil && s.data.Revision != *expected {
		return fmt.Errorf("configuration changed since preview; regenerate the preview")
	}
	old, err := s.snapshot(0)
	if err != nil && err != ErrEmpty {
		return err
	}
	if old != nil && old.Hash == snap.Hash {
		a, _ := json.Marshal([]any{old.Sources, old.Origins, old.Dataway})
		b, _ := json.Marshal([]any{snap.Sources, snap.Origins, snap.Dataway})
		if string(a) == string(b) {
			*snap = *old
			return nil
		}
		next := *old
		next.Sources = snap.Sources
		next.Origins = snap.Origins
		next.Dataway = snap.Dataway
		next.Revision++
		if err := s.append(ctx, transaction{Snapshot: &next}); err != nil {
			return err
		}
		*snap = next
		return nil
	}
	// Projection is detached; failed writes cannot publish IDs or drop discovery.
	projected, _, err := config.ProjectConfiguration(old, snap)
	if err != nil {
		return err
	}
	next := *projected
	t := transaction{}
	priorItems := map[string]map[int64]string{}
	if old != nil {
		for _, host := range old.Hosts {
			items := map[int64]string{}
			for _, item := range host.Items {
				items[item.ID] = item.Key
			}
			priorItems[config.HostIdentity(host)] = items
		}
	}
	for hi := range next.Hosts {
		h := &next.Hosts[hi]
		for ii := range h.Items {
			it := &h.Items[ii]
			key := itemIdentityKey(*it)
			_, preserved := priorItems[config.HostIdentity(*h)][it.ID]
			preserved = preserved && it.ID != 0
			if preserved {
				if t.Identity == nil {
					t.Identity = map[string]int64{}
				}
				t.Identity[identityKey(config.HostIdentity(*h), key)] = it.ID
			} else if old != nil {
				if t.Identity == nil {
					t.Identity = map[string]int64{}
				}
				it.ID = s.data.NextItem + int64(len(t.Identity)) + 1
				t.Identity[identityKey(config.HostIdentity(*h), key)] = it.ID
			} else {
				it.ID = s.itemID(&t, config.HostIdentity(*h), key)
			}
		}
	}
	next.Revision = s.data.Revision + 1
	if old != nil {
		remaining := map[string]bool{}
		for _, h := range next.Hosts {
			for _, tr := range h.Triggers {
				remaining[config.HostIdentity(h)+":"+tr.ID] = true
			}
		}
		for _, h := range old.Hosts {
			for _, tr := range h.Triggers {
				key := config.HostIdentity(h) + ":" + tr.ID
				if remaining[key] {
					continue
				}
				if t.State == nil {
					t.State = map[string]*string{}
				}
				t.State["trigger:"+key] = nil
				retired := strconv.FormatInt(s.data.NextInput, 10) + "/" + strconv.FormatInt(next.Revision, 10)
				t.State["trigger:retired:"+key] = &retired
			}
		}
	}
	t.Snapshot = &next
	if err = s.append(ctx, t); err != nil {
		return err
	}
	*snap = next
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
		b, _ := json.Marshal(t.Snapshot)
		d.Snapshots[t.Snapshot.Revision] = b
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
			d.State[agentReceiptLastSeen+receipt.Session] = strconv.FormatInt(receipt.Observed, 10)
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
		}
	}
	if !t.HistoryCopy {
		s.historyCount += int64(len(t.History))
		for i, v := range t.History {
			s.addHistory(v.ItemID, historyRef{Ref: valueRef{ref, i}, Clock: v.Clock, NS: v.NS, Bytes: historySampleSize(v)})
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
		q.ids = append(q.ids, v.ID)
		q.pending++
		if v.ID > d.NextOutput {
			d.NextOutput = v.ID
		}
	}
	for id, ref := range t.Relocations {
		v := d.Outbox[id]
		v.Ref = ref
		d.Outbox[id] = v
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
	var membership map[string][]int64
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
				q.removeFailed(v.Stream, u.ID)
				s.failedCount--
				q.failed--
			} else {
				q.pending--
				q.stale++
			}
			delete(d.Outbox, u.ID)
			continue
		case "retry":
			v.Attempts++
			v.Next = u.Next
			v.Error = u.Error
		case "failed":
			if !v.Failed {
				q.addFailed(v.Stream, u.ID)
				s.failedCount++
				q.failed++
				q.pending--
			}
			v.Failed = true
			v.Error = u.Error
		case "replay":
			if v.Failed {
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
		if v.Failed != d.Outbox[u.ID].Failed {
			if membership == nil {
				membership = make(map[string][]int64)
			}
			membership[v.Category] = append(membership[v.Category], u.ID)
		}
		d.Outbox[u.ID] = v
	}
	for category, ids := range membership {
		s.updateOutputIndex(category, ids)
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
