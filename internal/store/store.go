package store

import (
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

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

var (
	ErrFull   = errors.New("durable queue capacity reached")
	ErrEmpty  = errors.New("durable queue is empty")
	ErrLocked = errors.New("state directory is already in use")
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
	IDs      []int64
	Payload  []byte
	Attempts int
}

type Store struct {
	online                             bool
	checkpointDone                     chan struct{}
	checkpointHistory                  map[int64][]historyRef
	calculatedCursor, hostObjectCursor int
	journalWriter
	replica                   *ReplicaOptions
	pendingReplica            *replicaRecord
	channels                  map[string]*journalWriter
	MaxPending                int
	mu                        sync.Mutex
	lock                      *os.File
	checkpointMissing         bool
	fault                     error
	closed                    bool
	data                      diskState
	inboxOrder                []int64
	inboxHead                 int
	inboxRevisions            map[int64]int64
	snapshotPins              map[int64]int
	outboxOrder               map[string]*outputIndex
	failedCount, historyCount int64
	inputRecord               recordRef
	inputCache                []Input
	admissions                [2]admissionVersion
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
	Maintenance   bool                        `json:",omitempty"`
	Replica       *replicaHead                `json:",omitempty"`
	HistoryCopy   bool                        `json:",omitempty"`
	Relocations   map[int64]valueRef          `json:",omitempty"`
	DropSnapshots []int64                     `json:",omitempty"`
	Retention     map[int64]*itemRetention    `json:",omitempty"`
	Snapshot      *config.Snapshot            `json:",omitempty"`
	Identity      map[string]int64            `json:",omitempty"`
	Inputs        []Input                     `json:",omitempty"`
	Dedup         []string                    `json:",omitempty"` // v24 and earlier
	Receipt       *agentReceipt               `json:",omitempty"`
	Cursors       map[int64]LogCursor         `json:",omitempty"`
	Consume       inputIDs                    `json:",omitempty"`
	History       []Sample                    `json:",omitempty"`
	Outputs       []queuedOutput              `json:",omitempty"`
	State         map[string]*string          `json:",omitempty"`
	Seen          map[int64]int64             `json:",omitempty"`
	Hosts         map[string]map[string]int64 `json:",omitempty"`
	Updates       []deliveryUpdate            `json:",omitempty"`
	Prune         map[int64]int64             `json:",omitempty"`
}

func emptyState() diskState {
	return diskState{Version: checkpointVersion, Snapshots: map[int64]json.RawMessage{}, Identity: map[string]int64{}, Inbox: map[int64]valueRef{}, Outbox: map[int64]delivery{}, History: map[int64][]historyRef{}, AgentReceipts: map[string]receiptIDs{}, Cursors: map[int64]LogCursor{}, State: map[string]string{}, Seen: map[int64]int64{}, Hosts: map[string]map[string]int64{}}
}

func Open(path string, max int) (*Store, error) {
	return open(path, max, nil)
}

func open(path string, max int, replica *ReplicaOptions) (*Store, error) {
	if max <= 0 {
		return nil, fmt.Errorf("max pending must be positive")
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
	s := &Store{MaxPending: max, journalWriter: journalWriter{dir: path}, lock: f, data: emptyState(), replica: replica, outboxOrder: map[string]*outputIndex{},
		inboxRevisions: map[int64]int64{}, snapshotPins: map[int64]int{}}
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
	s.rebuildIndexes()
	// Publish the reader barrier before accepting data under new durable semantics.
	// Older binaries must not ignore channel references or versioned computation state.
	if s.data.Version < checkpointVersion || s.checkpointMissing {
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
	for s.checkpointDone != nil {
		done := s.checkpointDone
		s.mu.Unlock()
		<-done
		s.mu.Lock()
	}
	if s.closed {
		return
	}
	s.closed = true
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed {
		return os.ErrClosed
	}
	if s.fault != nil {
		return s.fault
	}
	if s.pendingReplica != nil {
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
	if err := s.ready(ctx); err != nil {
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
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	return s.activeView()
}

// AcquireSnapshot pins a shared, read-only revision while a request may enqueue
// work under it. Release the pin after enqueueing or abandoning the work.
func (s *Store) AcquireSnapshot(ctx context.Context) (*config.Snapshot, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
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
		} else {
			s.snapshotPins[rev]--
		}
	}
}
func identityKey(host, key string) string {
	b, _ := json.Marshal([2]string{host, key})
	return string(b)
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
			key := it.OriginalKey
			if key == "" {
				key = it.Key
			}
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
	if t.Snapshot != nil || len(t.DropSnapshots)+len(t.History)+len(t.Prune)+len(t.Consume)+len(t.Outputs) != 0 {
		s.computationGeneration++
	} else {
		// Poller reachability is read when scheduling an internal item. Its
		// value is captured in the input before the computation worker sees it.
		for key := range t.State {
			if !strings.HasPrefix(key, "agent:availability:") && !strings.HasPrefix(key, "snmp:reachability:") {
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
		d.Revision = t.Snapshot.Revision
	}
	for _, revision := range t.DropSnapshots {
		delete(d.Snapshots, revision)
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
		d.Identity[k] = id
		if id > d.NextItem {
			d.NextItem = id
		}
	}
	for i, v := range t.Inputs {
		d.Inbox[v.ID] = valueRef{ref, i}
		s.inboxRevisions[v.ID] = v.Revision
		s.inboxOrder = append(s.inboxOrder, v.ID)
		if v.ID > d.NextInput {
			d.NextInput = v.ID
		}
	}
	if len(t.Dedup) > 0 {
		if d.Dedup == nil {
			d.Dedup = map[string]bool{}
		}
		for _, key := range t.Dedup {
			d.Dedup[key] = true
		}
	}
	if t.Receipt != nil {
		ids := d.AgentReceipts[t.Receipt.Session]
		for _, id := range t.Receipt.IDs {
			ids = ids.add(id)
		}
		d.AgentReceipts[t.Receipt.Session] = ids
	}
	for id, v := range t.Cursors {
		d.Cursors[id] = v
	}
	if len(t.Consume) > 0 {
		for _, id := range t.Consume {
			delete(d.Inbox, id)
			delete(s.inboxRevisions, id)
		}
		if len(d.Inbox) == 0 {
			s.inputCache = nil
			s.inputRecord = recordRef{}
		}
	}
	if !t.HistoryCopy {
		s.historyCount += int64(len(t.History))
		for i, v := range t.History {
			s.addHistory(v.ItemID, historyRef{Ref: valueRef{ref, i}, Clock: v.Clock, NS: v.NS})
		}
	}
	for i, v := range t.Outputs {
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
	for k, v := range t.State {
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
		if d.Hosts[host] == nil {
			d.Hosts[host] = map[string]int64{}
		}
		for k, v := range status {
			d.Hosts[host][k] = v
		}
	}
	for _, u := range t.Updates {
		v, ok := d.Outbox[u.ID]
		if !ok {
			continue
		}
		q := s.outboxOrder[v.Category]
		switch u.Action {
		case "delivered":
			if v.Failed {
				s.failedCount--
				q.failed--
			} else {
				q.pending--
			}
			s.outboxOrder[v.Category].stale++
			delete(d.Outbox, u.ID)
			continue
		case "retry":
			v.Attempts++
			v.Next = u.Next
			v.Error = u.Error
		case "failed":
			if !v.Failed {
				s.failedCount++
				q.failed++
				q.pending--
			}
			v.Failed = true
			v.Error = u.Error
		case "replay":
			if v.Failed {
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
	for id, cutoff := range t.Prune {
		rows := d.History[id]
		first := sort.Search(len(rows), func(i int) bool { return rows[i].Clock >= cutoff })
		s.historyCount -= int64(first)
		if first == len(rows) {
			delete(d.History, id)
		} else if first > len(rows)/2 {
			d.History[id] = slices.Clone(rows[first:])
		} else {
			s.detachHistory(id)
			rows = d.History[id]
			d.History[id] = rows[:copy(rows, rows[first:])]
		}
	}
	if ref.Channel == "" {
		d.Sequence = ref.Sequence
		s.sequence = ref.Sequence
	}
}
