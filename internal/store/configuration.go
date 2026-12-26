package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"

	"zabbix-proxy/internal/config"
)

func decodeSnapshot(b json.RawMessage) (*config.Snapshot, error) {
	if len(b) == 0 {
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
	if err := s.readyRead(ctx); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if rev == 0 {
		rev = s.data.Revision
	}
	b := s.data.Snapshots[rev]
	s.mu.Unlock()
	return decodeSnapshot(b)
}

func (s *Store) activeView() (*config.Snapshot, error) {
	if s.activeSnapshot == nil {
		return nil, ErrEmpty
	}
	return s.activeSnapshot, nil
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
	released := false
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if released {
			return
		}
		released = true
		if s.snapshotPins[rev] <= 1 {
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
	if snap == nil {
		return fmt.Errorf("missing candidate snapshot")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if err := s.ready(ctx); err != nil {
			return err
		}
		baseRev := s.data.Revision
		if expected != nil && baseRev != *expected {
			return fmt.Errorf("configuration changed since preview; regenerate the preview")
		}
		old, _ := s.activeView()
		raw := s.data.Snapshots[baseRev]
		nextItem, identityGeneration := s.data.NextItem, s.identityGeneration
		identity := maps.Clone(s.data.Identity)
		candidate := *snap
		s.mu.Unlock()
		t, next, retired, err := prepareConfiguration(old, &candidate, raw, baseRev, nextItem, identity)
		s.mu.Lock()
		if readyErr := s.ready(ctx); readyErr != nil {
			return readyErr
		}
		if s.data.Revision != baseRev || s.identityGeneration != identityGeneration {
			continue
		}
		if err != nil {
			return err
		}
		if t.Snapshot != nil {
			if len(retired) != 0 {
				t.State = make(map[string]*string, 2*len(retired))
				fence := strconv.FormatInt(s.data.NextInput, 10) + "/" + strconv.FormatInt(next.Revision, 10)
				for _, key := range retired {
					t.State["trigger:"+key] = nil
					t.State["trigger:retired:"+key] = &fence
				}
			}
			if err := s.append(ctx, t); err != nil {
				return err
			}
		}
		*snap = *next
		return nil
	}
}

func prepareConfiguration(old, candidate *config.Snapshot, raw json.RawMessage, baseRev, nextItem int64, identity map[string]int64) (transaction, *config.Snapshot, []string, error) {
	var t transaction
	var next *config.Snapshot
	var retired []string
	if old != nil && old.Hash == candidate.Hash {
		a, _ := json.Marshal([]any{old.Sources, old.Origins, old.Dataway, normalizedZabbixForward(old.ZabbixForward)})
		b, _ := json.Marshal([]any{candidate.Sources, candidate.Origins, candidate.Dataway, normalizedZabbixForward(candidate.ZabbixForward)})
		var err error
		next, err = decodeSnapshot(raw)
		if err != nil || string(a) == string(b) {
			return t, next, nil, err
		}
		next.Sources, next.Origins, next.Dataway, next.ZabbixForward = candidate.Sources, candidate.Origins, candidate.Dataway, config.CloneZabbixForward(candidate.ZabbixForward)
		if next.ZabbixForward != nil {
			next.ZabbixForward.Normalize()
		}
	} else {
		projected, _, err := config.ProjectConfiguration(old, candidate)
		if err != nil {
			return t, nil, nil, err
		}
		next = projected
		priorItems := map[string]map[int64]struct{}{}
		remaining := map[string]bool{}
		if old != nil {
			for _, host := range old.Hosts {
				items := make(map[int64]struct{}, len(host.Items))
				for _, item := range host.Items {
					items[item.ID] = struct{}{}
				}
				priorItems[config.HostIdentity(host)] = items
			}
		}
		for i := range next.Hosts {
			h := &next.Hosts[i]
			host := config.HostIdentity(*h)
			for j := range h.Items {
				item := &h.Items[j]
				key := identityKey(host, itemIdentityKey(*item))
				if _, preserved := priorItems[host][item.ID]; !preserved || item.ID == 0 {
					if old == nil {
						item.ID = t.savedItemID(identity, key)
					} else {
						item.ID = 0
					}
					if item.ID == 0 {
						nextItem++
						item.ID = nextItem
					}
				}
				t.setIdentity(identity, key, item.ID)
			}
			for _, tr := range h.Triggers {
				remaining[host+":"+tr.ID] = true
			}
		}
		if old != nil {
			for _, h := range old.Hosts {
				for _, tr := range h.Triggers {
					key := config.HostIdentity(h) + ":" + tr.ID
					if !remaining[key] {
						retired = append(retired, key)
					}
				}
			}
		}
	}
	next.Revision = baseRev + 1
	config.PrepareHostObjects(next)
	for hi := range next.Hosts {
		h := &next.Hosts[hi]
		for ii := range h.Items {
			it := &h.Items[ii]
			if it.HostObjectItem && it.ID == 0 {
				key := identityKey(config.HostIdentity(*h), itemIdentityKey(*it))
				it.ID = t.savedItemID(identity, key)
				if it.ID == 0 {
					nextItem++
					it.ID = nextItem
					t.setIdentity(identity, key, it.ID)
				}
			}
		}
	}
	preprocessingEpochs(next, old)
	t.Snapshot = next
	err := t.prepareSnapshot()
	return t, next, retired, err
}

func normalizedZabbixForward(f *config.ZabbixForward) config.ZabbixForward {
	if f == nil {
		var def config.ZabbixForward
		def.Normalize()
		return def
	}
	c := config.CloneZabbixForward(f)
	c.Normalize()
	return *c
}

func (t *transaction) savedItemID(identity map[string]int64, key string) int64 {
	if id := identity[key]; id != 0 {
		return id
	}
	return t.Identity[key]
}

func (t *transaction) setIdentity(identity map[string]int64, key string, id int64) {
	if identity[key] == id {
		delete(t.Identity, key)
		return
	}
	if t.Identity == nil {
		t.Identity = map[string]int64{}
	}
	t.Identity[key] = id
}

// Prepare both representations before append. The cached view never shares
// mutable definitions with a caller-owned configuration or discovery result.
func (t *transaction) prepareSnapshot() error {
	if t.Snapshot == nil || t.snapshotRaw != nil {
		return nil
	}
	raw, err := json.Marshal(t.Snapshot)
	if err != nil {
		return err
	}
	t.Snapshot, err = decodeSnapshot(raw)
	t.snapshotRaw = raw
	return err
}

type transactionJSON transaction

type transactionWire struct {
	transactionJSON
	Snapshot json.RawMessage `json:",omitempty"`
}

func marshalTransaction(t transaction) ([]byte, error) {
	if t.snapshotRaw == nil {
		return json.Marshal(t)
	}
	return json.Marshal(transactionWire{transactionJSON(t), t.snapshotRaw})
}

func (w *transactionWire) transaction() (*transaction, error) {
	t := (*transaction)(&w.transactionJSON)
	if len(w.Snapshot) != 0 && string(w.Snapshot) != "null" {
		var err error
		t.Snapshot, err = decodeSnapshot(w.Snapshot)
		if err != nil {
			return nil, err
		}
		t.snapshotRaw = w.Snapshot
	}
	return t, nil
}
