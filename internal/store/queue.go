package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

// Accept stores admitted values atomically. Sessions longer than 256 bytes
// reject the batch. Each host retains at most 64 sessions, with exact gaps
// in the most recent receipt ranges and a watermark for older ranges.
func (s *Store) Accept(ctx context.Context, snap *config.Snapshot, host, session string, values []wire.Value) (int, int, error) {
	return s.accept(ctx, snap, host, session, values, nil, "", nil, false)
}

// AcceptAgent rejects checks outside active collection using the committed
// admission index and the session bounds of Accept. The gateway must
// authenticate the host before calling it.
func (s *Store) AcceptAgent(ctx context.Context, snap *config.Snapshot, host, session string, values []wire.Value) (int, int, error) {
	request := &agentAdmission{ctx: ctx, snap: snap, host: host, session: session, values: values}
	return s.enqueueAgentAdmission(request)
}

// AcceptAgentAdmitted behaves like AcceptAgent and also returns the newly
// admitted, non-duplicate active values committed to the WAL.
func (s *Store) AcceptAgentAdmitted(ctx context.Context, snap *config.Snapshot, host, session string, values []wire.Value) (int, int, []wire.Value, error) {
	request := &agentAdmission{ctx: ctx, snap: snap, host: host, session: session, values: values, collectAdmitted: true}
	accepted, failed, err := s.enqueueAgentAdmission(request)
	if err != nil {
		return 0, 0, nil, err
	}
	return accepted, failed, request.admitted, nil
}

// AcceptCollected commits observations, interface state and an optional Inform
// receipt together. A repeated Inform is acknowledged only after this commit.
func (s *Store) AcceptCollected(ctx context.Context, snap *config.Snapshot, host string, values []wire.Value, state map[string]string, receipt string) (int, int, error) {
	return s.accept(ctx, snap, host, "", values, state, receipt, nil, false)
}

func (s *Store) accept(ctx context.Context, snap *config.Snapshot, host, session string, values []wire.Value, updates map[string]string, receipt string, observation *passiveObservation, activeOnly bool) (int, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return 0, 0, e
	}
	return s.acceptLocked(ctx, snap, host, session, values, updates, receipt, observation, activeOnly, nil, nil)
}

func (s *Store) acceptLocked(ctx context.Context, snap *config.Snapshot, host, session string, values []wire.Value, updates map[string]string, receipt string, observation *passiveObservation, activeOnly bool, group *agentAdmissionGroup, admittedOut *[]wire.Value) (int, int, error) {
	if len(session) > maxSessionBytes {
		return 0, len(values), nil
	}
	var receiptKey string
	if receipt != "" {
		receiptKey = "snmp:receipt:" + identityKey(host, receipt)
		until, _ := strconv.ParseInt(s.data.State[receiptKey], 10, 64)
		if until > time.Now().Unix() {
			return len(values), 0, nil
		}
	}
	admitted, e := s.admission(snap.Revision)
	if e != nil {
		return 0, 0, e
	}
	h := admitted.hosts[host]
	if h == nil {
		h = &admissionHost{}
	}
	items, keys := h.items, h.keys
	var t transaction
	if observation != nil {
		if observation.snmp {
			a, ok := h.snmp[observation.item]
			if !ok {
				return 0, 0, ErrEmpty
			}
			if err := s.observeSNMPKey(&t, h.agent, a, h.snmpEpoch[a.ID], h.snmpKeys[a.ID], admitted.snmpAvailability, *observation); err != nil {
				return 0, 0, err
			}
		} else {
			a, ok := h.passive[observation.item]
			if !ok {
				return 0, 0, ErrEmpty
			}
			if err := s.observePassiveKey(&t, h.agent, a, h.agentEpoch[a.ID], h.agentKeys[a.ID], admitted.availability, *observation); err != nil {
				return 0, 0, err
			}
		}
	}
	if len(updates) > 0 {
		if t.State == nil {
			t.State = make(map[string]*string, len(updates))
		}
		for key, value := range updates {
			if value == "" {
				t.State[key] = nil
				continue
			}
			v := value
			t.State[key] = &v
		}
	}
	accepted, failed := 0, 0
	pending := len(s.data.Inbox) + len(s.data.Outbox)
	nextInput := s.data.NextInput
	if group != nil {
		pending += len(group.tx.Inputs) + len(group.tx.Outputs)
		nextInput += int64(len(group.tx.Inputs))
	}
	var received receiptIDs
	var seen map[uint64]bool
	var groupSeen map[uint64]bool
	if session != "" {
		key := identityKey(config.HostIdentity(h.agent), session)
		received = s.data.AgentReceipts[key]
		if group != nil {
			groupSeen = group.seen[key]
		}
		seen = make(map[uint64]bool, len(values))
		t.Receipt = &agentReceipt{Session: key, Observed: time.Now().Unix()}
	}
	for _, v := range values {
		if v.Host != "" && v.Host != host {
			failed++
			continue
		}
		if v.ItemID == 0 {
			v.ItemID = keys[v.Key]
		}
		mode, enabled := items[v.ItemID]
		if !enabled || activeOnly && mode != "active" {
			failed++
			continue
		}
		if v.Clock == 0 {
			v.Clock = time.Now().Unix()
		}
		if v.NS < 0 || v.NS >= 1e9 || v.Clock < 0 || v.Clock > 9223372035 {
			failed++
			continue
		}
		deduplicate := t.Receipt != nil && v.ID > 0
		if deduplicate {
			if received.contains(v.ID) || seen[v.ID] || groupSeen[v.ID] {
				accepted++
				continue
			}
		}
		rawKey := h.numericKeys[v.ItemID]
		forwardRaw := s.activeSnapshot != nil && s.activeSnapshot.Dataway != nil && s.activeSnapshot.Dataway.ZabbixServer.Enabled &&
			rawKey != "" && v.Value != nil && v.State == 0
		copies := 1
		if forwardRaw {
			copies++
		}
		if copies > s.MaxPending-pending {
			return 0, 0, ErrFull
		}
		if deduplicate {
			t.Receipt.IDs = append(t.Receipt.IDs, v.ID)
			seen[v.ID] = true
		}
		if forwardRaw {
			if v.Key != "" && h.keys[v.Key] == v.ItemID {
				rawKey = v.Key
			}
			out, err := rawSenderRow(wire.SenderValue{Host: host, Key: rawKey, Value: *v.Value, Clock: v.Clock, NS: v.NS})
			if err != nil {
				return 0, 0, err
			}
			t.Outputs = append(t.Outputs, out)
		}
		t.Inputs = append(t.Inputs, Input{ID: nextInput + int64(len(t.Inputs)) + 1, Revision: admitted.revision, Host: host, ItemID: v.ItemID, Value: v})
		if admittedOut != nil {
			*admittedOut = append(*admittedOut, v)
		}
		if v.LastLogSize != nil || v.Mtime != nil {
			c, ok := t.Cursors[v.ItemID]
			if !ok && group != nil {
				c, ok = group.tx.Cursors[v.ItemID]
			}
			if !ok {
				c = s.data.Cursors[v.ItemID]
			}
			if v.LastLogSize != nil {
				c.Size = *v.LastLogSize
			}
			if v.Mtime != nil {
				c.Mtime = *v.Mtime
			}
			if t.Cursors == nil {
				t.Cursors = make(map[int64]LogCursor)
			}
			t.Cursors[v.ItemID] = c
		}
		accepted++
		pending += copies
	}
	if receipt != "" && failed != 0 {
		return 0, len(values), nil
	}
	if len(t.Inputs) > 0 {
		identity := config.HostIdentity(h.agent)
		t.Hosts = map[string]map[string]int64{identity: {"last_data": time.Now().Unix()}}
	}
	if receipt != "" {
		until := strconv.FormatInt(time.Now().Unix()+300, 10)
		if t.State == nil {
			t.State = make(map[string]*string, 1)
		}
		t.State[receiptKey] = &until
	}
	if len(t.Inputs) == 0 && len(t.State) == 0 {
		return accepted, failed, nil
	}
	if t.Receipt != nil && len(t.Receipt.IDs) == 0 {
		t.Receipt = nil
	}
	if group != nil {
		group.add(t)
		return accepted, failed, nil
	}
	if e = s.append(ctx, t); e != nil {
		return 0, 0, e
	}
	return accepted, failed, nil
}
func (s *Store) Next(ctx context.Context) (*Input, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return nil, e
	}
	inputs, err := s.nextInputs(ctx, 1)
	if err != nil {
		return nil, err
	}
	return &inputs[0], nil
}

func (s *Store) nextInputs(ctx context.Context, limit int) ([]Input, error) {
	for {
		for s.inboxHead < len(s.inboxOrder) {
			if _, ok := s.data.Inbox[s.inboxOrder[s.inboxHead]]; ok {
				break
			}
			s.inboxHead++
		}
		if s.inboxHead > 4096 && s.inboxHead*2 > len(s.inboxOrder) {
			s.inboxOrder = append([]int64(nil), s.inboxOrder[s.inboxHead:]...)
			s.inboxHead = 0
		}
		if s.inboxHead == len(s.inboxOrder) {
			return nil, ErrEmpty
		}
		type candidate struct {
			id  int64
			ref valueRef
		}
		selected := make([]candidate, 0, min(limit, len(s.inboxOrder)-s.inboxHead))
		inputs, record := s.inputCache, s.inputRecord
		last := record
		bytes := 0
		for _, id := range s.inboxOrder[s.inboxHead:] {
			ref, ok := s.data.Inbox[id]
			if !ok {
				continue
			}
			if ref.Record != last {
				if len(selected) > 0 && bytes+int(ref.Record.Size) > maxComputationBytes {
					break
				}
				bytes += int(ref.Record.Size)
				last = ref.Record
			}
			selected = append(selected, candidate{id, ref})
			if len(selected) == limit {
				break
			}
		}

		allCached := inputs != nil
		for _, c := range selected {
			if c.ref.Record != record {
				allCached = false
				break
			}
		}
		if allCached {
			result := make([]Input, 0, len(selected))
			for _, c := range selected {
				if c.ref.Index < 0 || c.ref.Index >= len(inputs) || inputs[c.ref.Index].ID != c.id {
					return nil, s.readFailure(fmt.Errorf("invalid inbox reference"))
				}
				result = append(result, copyInput(inputs[c.ref.Index]))
			}
			return result, nil
		}

		epoch := s.pinReader()
		s.mu.Unlock()
		result := make([]Input, 0, len(selected))
		var readErr error
		for _, c := range selected {
			if ctx.Err() != nil {
				break
			}
			if record != c.ref.Record || inputs == nil {
				var partial struct{ Inputs []Input }
				readErr = s.readPinnedInto(c.ref.Record, &partial)
				if readErr != nil {
					break
				}
				inputs, record = partial.Inputs, c.ref.Record
			}
			if c.ref.Index < 0 || c.ref.Index >= len(inputs) || inputs[c.ref.Index].ID != c.id {
				readErr = fmt.Errorf("invalid inbox reference")
				break
			}
			result = append(result, copyInput(inputs[c.ref.Index]))
		}
		s.unpinReader(epoch)
		s.mu.Lock()
		if readErr != nil {
			return nil, s.readFailure(readErr)
		}
		if err := s.ready(ctx); err != nil {
			return nil, err
		}
		pending := result[:0]
		for i, c := range selected {
			if ref, ok := s.data.Inbox[c.id]; ok && ref == c.ref {
				pending = append(pending, result[i])
			}
		}
		if len(pending) > 0 {
			if record.Size <= maxComputationBytes {
				s.inputCache, s.inputRecord = inputs, record
			}
			return pending, nil
		}
	}
}

func copyInput(in Input) Input {
	if in.Close != nil {
		close := *in.Close
		in.Close = &close
	}
	// Callers own the returned value. Do not expose mutable pointers into the cache.
	if in.Value.Value != nil {
		v := *in.Value.Value
		in.Value.Value = &v
	}
	if in.Value.LastLogSize != nil {
		v := *in.Value.LastLogSize
		in.Value.LastLogSize = &v
	}
	if in.Value.Mtime != nil {
		v := *in.Value.Mtime
		in.Value.Mtime = &v
	}
	return in
}

func (s *Store) Commit(ctx context.Context, in *Input, r Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	var t transaction
	if err := s.stageComputation(&t, in, r); err != nil {
		return err
	}
	s.assignOutputIDs(t.Outputs)
	for _, discovery := range r.Discoveries {
		if t.State == nil {
			t.State = map[string]*string{}
		}
		if err := s.discover(&t, discovery); err != nil {
			return err
		}
	}
	if t.Snapshot != nil {
		for i := range t.Inputs {
			t.Inputs[i].Revision = t.Snapshot.Revision
		}
	}
	return s.append(ctx, t)
}

func (s *Store) stageComputation(t *transaction, in *Input, r Result) error {
	if _, ok := s.data.Inbox[in.ID]; !ok {
		return fmt.Errorf("input already processed")
	}
	t.Consume = append(t.Consume, in.ID)
	t.History = append(t.History, r.History...)
	for k, v := range r.State {
		if strings.HasPrefix(k, "trigger:") {
			retired, err := s.retiredInput(in, strings.TrimPrefix(k, "trigger:"))
			if err != nil {
				return err
			}
			if retired {
				continue
			}
		}
		if t.State == nil {
			t.State = make(map[string]*string, len(r.State))
		}
		if v == "" {
			t.State[k] = nil
		} else {
			t.State[k] = &v
		}
	}
	if queued := s.data.State["timer:queued"]; queued != "" && queued == strconv.FormatInt(in.ID, 10) {
		if t.State == nil {
			t.State = map[string]*string{}
		}
		t.State["timer:queued"] = nil
	}
	for _, v := range r.Outputs {
		if v.TriggerID != "" {
			retired, err := s.retiredInput(in, v.TriggerHost+":"+v.TriggerID)
			if err != nil {
				return err
			}
			if retired {
				continue
			}
		}
		t.Outputs = append(t.Outputs, queuedOutput{Output: v})
	}
	return nil
}
func (s *Store) State(ctx context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.readyRead(ctx); e != nil {
		return "", e
	}
	return s.data.State[key], nil
}

func (s *Store) StateValues(ctx context.Context, keys, values []string) error {
	if len(values) != len(keys) {
		return fmt.Errorf("state value destination has incorrect length")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return err
	}
	for i, key := range keys {
		values[i] = s.data.State[key]
	}
	return nil
}
func (s *Store) History(ctx context.Context, item, since int64, limit int) ([]Sample, error) {
	return s.history(ctx, item, since, 1<<63-1, 999999999, limit)
}

// InPeriod applies the open lower and closed upper sample-time boundaries.
func (v Sample) InPeriod(since, end, ns int64) bool {
	return (v.Clock > since || v.Clock == since && v.NS > ns) && (v.Clock < end || v.Clock == end && v.NS <= ns)
}
func (s *Store) HasHistoryInPeriod(ctx context.Context, item, since, end, ns int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return false, err
	}
	rows := s.data.History[item]
	i := sort.Search(len(rows), func(i int) bool { return rows[i].Clock > end || rows[i].Clock == end && rows[i].NS > ns })
	return i > 0 && (rows[i-1].Clock > since || rows[i-1].Clock == since && rows[i-1].NS > ns), nil
}

// HistoryAt bounds references before applying the count limit, so future or
// later-arriving samples cannot hide the requested shifted history window.
func (s *Store) HistoryAt(ctx context.Context, item, since, until, ns int64, limit int) ([]Sample, error) {
	return s.history(ctx, item, since, until, ns, limit)
}
func (s *Store) history(ctx context.Context, item, since, until, ns int64, limit int) (_ []Sample, err error) {
	s.mu.Lock()
	if err := s.readyRead(ctx); err != nil || limit == 0 {
		s.mu.Unlock()
		return nil, err
	}
	indexed := s.data.History[item]
	end := sort.Search(len(indexed), func(i int) bool { return indexed[i].Clock > until || indexed[i].Clock == until && indexed[i].NS > ns })
	if end == 0 {
		s.mu.Unlock()
		return nil, nil
	}
	var start int
	if limit == 1 {
		if indexed[end-1].Clock < since {
			s.mu.Unlock()
			return nil, nil
		}
		start = end - 1
	} else {
		lo := 0
		if limit > 0 && end > limit {
			lo = end - limit
		}
		start = lo + sort.Search(end-lo, func(i int) bool { return indexed[lo+i].Clock >= since })
		if end <= start {
			s.mu.Unlock()
			return nil, nil
		}
	}
	var stackRef [1]historyRef
	var refs []historyRef
	if end-start == 1 {
		stackRef[0] = indexed[start]
		refs = stackRef[:1]
	} else {
		refs = slices.Clone(indexed[start:end])
	}
	epoch := s.pinReader()
	s.mu.Unlock()
	defer func() {
		s.unpinReader(epoch)
		if err != nil && ctx.Err() == nil {
			s.mu.Lock()
			err = s.readFailure(err)
			s.mu.Unlock()
		}
	}()
	var record recordRef
	var cached struct{ History []Sample }
	result := make([]Sample, 0, min(len(refs), 256))
	for i := len(refs) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := refs[i]
		var sample Sample
		fastDecoded := false
		if record != row.Ref.Record {
			sameNext := i > 0 && refs[i-1].Ref.Record == row.Ref.Record
			if !sameNext {
				raw, rb, rn, readErr := s.readPinnedFrame(row.Ref.Record)
				if readErr != nil {
					return nil, readErr
				}
				if elem, ok := extractJSONArrayElement(raw, "History", row.Ref.Index); ok {
					if decodeSampleFast(elem, &sample) {
						fastDecoded = true
					} else if uErr := json.Unmarshal(elem, &sample); uErr == nil {
						fastDecoded = true
					}
				}
				if !fastDecoded {
					cached.History = nil
					if uErr := json.Unmarshal(raw, &cached); uErr != nil {
						rb.release(s.cipher != nil, rn)
						return nil, uErr
					}
					record = row.Ref.Record
				}
				rb.release(s.cipher != nil, rn)
			} else {
				cached.History = nil
				err = s.readPinnedInto(row.Ref.Record, &cached)
				if err != nil {
					return nil, err
				}
				record = row.Ref.Record
			}
		}
		if !fastDecoded {
			if row.Ref.Index < 0 || row.Ref.Index >= len(cached.History) {
				return nil, fmt.Errorf("invalid history reference")
			}
			sample = cached.History[row.Ref.Index]
		}
		if sample.ItemID != item || sample.Clock != row.Clock || sample.NS != row.NS {
			return nil, fmt.Errorf("history WAL sample does not match its index")
		}
		result = append(result, sample)
	}
	return result, nil
}

func historyNewer(a, b historyRef) bool {
	if a.Clock != b.Clock {
		return a.Clock > b.Clock
	}
	if a.NS != b.NS {
		return a.NS > b.NS
	}
	as, ai := a.order()
	bs, bi := b.order()
	if as != bs {
		return as > bs
	}
	return ai > bi
}

func (h historyRef) order() (uint64, int) {
	if h.OrderSeq != 0 {
		return h.OrderSeq, h.OrderIdx
	}
	return h.Ref.Record.Sequence, h.Ref.Index
}

// A larger single point is sent alone; splitting its bytes would corrupt Protobuf.
const maxBatchBytes = 8 << 20

const MaxDeliveryBackoff = 15 * time.Minute

// Observe before reading the queue so a commit between the read and wait
// cannot leave the caller asleep with available work.
func (s *Store) InboxChanged() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inboxChanged == nil {
		s.inboxChanged = make(chan struct{})
	}
	return s.inboxChanged
}

func (s *Store) DeliveryChanged(category string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deliveryChanged == nil {
		s.deliveryChanged = make(map[string]chan struct{})
	}
	if s.deliveryChanged[category] == nil {
		s.deliveryChanged[category] = make(chan struct{})
	}
	return s.deliveryChanged[category]
}

func (s *Store) signalDelivery(category string) {
	if ch := s.deliveryChanged[category]; ch != nil {
		close(ch)
		delete(s.deliveryChanged, category)
	}
}

func (s *Store) Batch(ctx context.Context, category string, limit int) (batch Batch, err error) {
	return s.BatchExcept(ctx, category, limit, nil)
}

// BatchExcept keeps reserved IDs and their streams behind the in-flight batch.
func (s *Store) BatchExcept(ctx context.Context, category string, limit int, reserved []int64) (batch Batch, err error) {
	if limit < 1 {
		return batch, fmt.Errorf("batch limit must be positive")
	}
	s.mu.Lock()
	if err = s.readyRead(ctx); err != nil {
		s.mu.Unlock()
		return batch, err
	}
	type selection struct {
		id int64
		delivery
	}
	if len(reserved) > 1 && !slices.IsSorted(reserved) {
		reserved = slices.Clone(reserved)
		slices.Sort(reserved)
	}
	ids := s.outputIDs(category)
	var stackSel [16]selection
	selected := stackSel[:0]
	if want := min(limit, 1000, len(ids)); want > len(stackSel) {
		selected = make([]selection, 0, want)
	}
	var blocked map[string]bool
	now := time.Now().Unix()
	estimated := 0
	for _, id := range ids {
		if len(selected) >= limit {
			break
		}
		v, ok := s.data.Outbox[id]
		if !ok {
			continue
		}
		if _, busy := slices.BinarySearch(reserved, id); busy {
			if v.Stream != "" {
				if blocked == nil {
					blocked = map[string]bool{}
				}
				blocked[v.Stream] = true
			}
			continue
		}
		if v.Stream != "" && blocked[v.Stream] {
			continue
		}
		// Older versions could persist a Retry-After hundreds of years away.
		if v.Next > now && v.Next-now <= int64(MaxDeliveryBackoff/time.Second) {
			next := time.Unix(v.Next, 0)
			if batch.NextAttempt.IsZero() || next.Before(batch.NextAttempt) {
				batch.NextAttempt = next
			}
			// Remote Write receivers can reject older samples once a newer
			// batch has arrived. Preserve the retry barrier across restarts.
			if category == "prometheus" {
				break
			}
			if v.Stream != "" {
				if blocked == nil {
					blocked = map[string]bool{}
				}
				blocked[v.Stream] = true
			}
			continue
		}
		if len(selected) != 0 && v.PayloadBytes > maxBatchBytes-estimated {
			break
		}
		selected = append(selected, selection{id, v})
		estimated += v.PayloadBytes
	}
	if len(selected) == 0 {
		s.mu.Unlock()
		return batch, nil
	}
	epoch := s.pinReader()
	s.mu.Unlock()
	defer func() {
		s.unpinReader(epoch)
		if err != nil && ctx.Err() == nil {
			s.mu.Lock()
			err = s.readFailure(err)
			s.mu.Unlock()
		}
	}()
	batch.Payload = make([]byte, 0, min(max(0, estimated), maxBatchBytes))
	var cachedRef recordRef
	type outputPayload struct {
		ID      int64
		Payload []byte
	}
	var cached struct{ Outputs []outputPayload }
	for i, v := range selected {
		if err := ctx.Err(); err != nil {
			return batch, err
		}
		fastDone, stopBatch := false, false
		if v.Ref.Record != cachedRef {
			sameNext := i+1 < len(selected) && selected[i+1].Ref.Record == v.Ref.Record
			if !sameNext {
				raw, rb, rn, readErr := s.readPinnedFrame(v.Ref.Record)
				if readErr != nil {
					return batch, readErr
				}
				if elem, ok := extractJSONArrayElement(raw, "Outputs", v.Ref.Index); ok {
					if id, b64, nullPayload, pok := parseOutputElementFast(elem); pok {
						if id != v.id {
							rb.release(s.cipher != nil, rn)
							return batch, fmt.Errorf("invalid outbox reference")
						}
						if nullPayload {
							batch.IDs = append(batch.IDs, v.id)
							batch.Attempts = max(batch.Attempts, v.Attempts)
							fastDone = true
						} else if decodedLen, lok := base64ExactLen(b64); lok {
							if len(batch.IDs) != 0 && decodedLen > maxBatchBytes-len(batch.Payload) {
								stopBatch = true
								fastDone = true
							} else if next, aok := appendBase64Decoded(batch.Payload, b64); aok {
								batch.Payload = next
								batch.IDs = append(batch.IDs, v.id)
								batch.Attempts = max(batch.Attempts, v.Attempts)
								fastDone = true
							}
						}
					}
				}
				if !fastDone {
					cached.Outputs = nil
					if uErr := json.Unmarshal(raw, &cached); uErr != nil {
						rb.release(s.cipher != nil, rn)
						return batch, uErr
					}
					cachedRef = v.Ref.Record
				}
				rb.release(s.cipher != nil, rn)
				if stopBatch {
					break
				}
				if fastDone {
					continue
				}
			} else {
				cached.Outputs = nil
				err = s.readPinnedInto(v.Ref.Record, &cached)
				if err != nil {
					return batch, err
				}
				cachedRef = v.Ref.Record
			}
		}
		if v.Ref.Index < 0 || v.Ref.Index >= len(cached.Outputs) || cached.Outputs[v.Ref.Index].ID != v.id {
			return batch, fmt.Errorf("invalid outbox reference")
		}
		payload := cached.Outputs[v.Ref.Index].Payload
		if len(batch.IDs) != 0 && len(payload) > maxBatchBytes-len(batch.Payload) {
			break
		}
		batch.IDs = append(batch.IDs, v.id)
		batch.Payload = append(batch.Payload, payload...)
		batch.Attempts = max(batch.Attempts, v.Attempts)
	}
	return batch, nil
}

func (s *Store) updateBatch(ctx context.Context, ids []int64, action string, next int64, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	if len(ids) == 0 {
		return nil
	}
	t := transaction{}
	for _, id := range ids {
		if _, ok := s.data.Outbox[id]; !ok {
			return fmt.Errorf("outbox record %d no longer exists", id)
		}
		t.Updates = append(t.Updates, deliveryUpdate{id, action, next, reason})
	}
	return s.appendDelivery(ctx, t.Updates)
}
func (s *Store) Delivered(ctx context.Context, ids []int64) error {
	return s.updateBatch(ctx, ids, "delivered", 0, "")
}
func (s *Store) Retry(ctx context.Context, ids []int64, delay time.Duration, reason string) error {
	return s.updateBatch(ctx, ids, "retry", time.Now().Add(min(delay, MaxDeliveryBackoff)).Unix(), reason)
}
func (s *Store) Fail(ctx context.Context, ids []int64, reason string) error {
	return s.updateBatch(ctx, ids, "failed", 0, reason)
}

func (s *Store) ResetDeliveryBackoff(ctx context.Context, category string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	const batchSize = 1024
	var updates []deliveryUpdate
	reset := func(id int64) error {
		v, ok := s.data.Outbox[id]
		if !ok || v.Failed || v.Next == 0 && v.Attempts == 0 {
			return nil
		}
		updates = append(updates, deliveryUpdate{ID: id, Action: "replay"})
		if len(updates) == batchSize {
			if err := s.appendDelivery(ctx, updates); err != nil {
				return err
			}
			updates = updates[:0]
		}
		return nil
	}
	for _, id := range s.outputIDs(category) {
		if err := reset(id); err != nil {
			return err
		}
	}
	if q := s.outboxOrder[category]; q != nil {
		for _, ids := range q.blocked {
			for id := range ids {
				if err := reset(id); err != nil {
					return err
				}
			}
		}
	}
	if len(updates) == 0 {
		return nil
	}
	return s.appendDelivery(ctx, updates)
}
func (s *Store) Replay(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	if s.failedCount == 0 {
		return nil
	}
	var updates []deliveryUpdate
	for id, v := range s.data.Outbox {
		if v.Failed {
			updates = append(updates, deliveryUpdate{ID: id, Action: "replay"})
			if len(updates) == 1024 {
				if err := s.appendDelivery(ctx, updates); err != nil {
					return err
				}
				updates = updates[:0]
			}
		}
	}
	if len(updates) == 0 {
		return nil
	}
	return s.appendDelivery(ctx, updates)
}
func (s *Store) Cursor(ctx context.Context, id int64) (uint64, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.readyRead(ctx); e != nil {
		return 0, 0, e
	}
	v := s.data.Cursors[id]
	return v.Size, v.Mtime, nil
}

// Cursors returns one committed view of the log positions for a config reply.
// Absent items have the zero cursor.
func (s *Store) Cursors(ctx context.Context, ids []int64) (map[int64]LogCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	if len(s.data.Cursors) == 0 {
		return nil, nil
	}
	var result map[int64]LogCursor
	for _, id := range ids {
		if cursor, ok := s.data.Cursors[id]; ok {
			if result == nil {
				result = make(map[int64]LogCursor)
			}
			result[id] = cursor
		}
	}
	return result, nil
}
func (s *Store) Touch(ctx context.Context, host, what string) error {
	if what != "last_config" && what != "last_heartbeat" {
		return fmt.Errorf("invalid host status field")
	}
	request := &agentAdmission{ctx: ctx, host: host, statusField: what}
	_, _, err := s.enqueueAgentAdmission(request)
	return err
}

func (s *Store) Heartbeat(ctx context.Context, host string, frequency int) error {
	if frequency < 1 || frequency > 3600 {
		return fmt.Errorf("invalid heartbeat frequency")
	}
	request := &agentAdmission{ctx: ctx, host: host, statusField: "last_heartbeat", frequency: int64(frequency)}
	_, _, err := s.enqueueAgentAdmission(request)
	return err
}

var outputCategoryStatusKeys = [len(outputCategories)]struct {
	category, outbox, failed, walSeq string
}{
	{"metric", "outbox_metric", "failed_metric", "wal_metric_sequence"},
	{"logging", "outbox_logging", "failed_logging", "wal_logging_sequence"},
	{"keyevent", "outbox_keyevent", "failed_keyevent", "wal_keyevent_sequence"},
	{"object", "outbox_object", "failed_object", "wal_object_sequence"},
	{"prometheus", "outbox_prometheus", "failed_prometheus", "wal_prometheus_sequence"},
	{"zabbix_server", "outbox_zabbix_server", "failed_zabbix_server", "wal_zabbix_server_sequence"},
}

func (s *Store) Status(ctx context.Context) (map[string]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.readyRead(ctx); e != nil {
		return nil, e
	}
	status := make(map[string]int64, 7+3*len(outputCategoryStatusKeys))
	status["inbox"] = int64(len(s.data.Inbox))
	status["outbox"] = int64(len(s.data.Outbox)) - s.failedCount
	status["failed"] = s.failedCount
	status["history"] = s.historyCount
	status["revision"] = s.data.Revision
	status["wal_sequence"] = int64(s.data.Sequence)
	status["wal_checkpoint_sequence"] = int64(s.checkpointSequence)
	for _, k := range outputCategoryStatusKeys {
		var pending, failed int64
		if q := s.outboxOrder[k.category]; q != nil {
			pending, failed = q.pending, q.failed
		}
		status[k.outbox] = pending
		status[k.failed] = failed
		status[k.walSeq] = int64(s.channels[k.category].committed)
	}
	return status, nil
}
func (s *Store) QueueTimer(ctx context.Context, snap *config.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	if raw := s.data.State["timer:queued"]; raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid queued timer identity")
		}
		if _, pending := s.data.Inbox[id]; pending {
			return nil
		}
	}
	if len(s.data.Inbox)+len(s.data.Outbox) >= s.MaxPending {
		return ErrFull
	}
	if _, ok := s.data.Snapshots[snap.Revision]; !ok {
		return ErrEmpty
	}
	for _, h := range snap.Hosts {
		if config.Active(h.Enabled) && len(h.Triggers) > 0 && len(h.Items) > 0 {
			id := s.data.NextInput + 1
			marker := strconv.FormatInt(id, 10)
			return s.append(ctx, transaction{Inputs: []Input{{ID: id, Revision: snap.Revision, Host: h.Name, ItemID: h.Items[0].ID, Kind: "timer", Value: wire.Value{ItemID: h.Items[0].ID, Key: "__proxy_timer__", Clock: time.Now().Unix()}}}, State: map[string]*string{"timer:queued": &marker}})
		}
	}
	return nil
}
func (s *Store) ResetRuntimeCaches(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	b := pruneBatch{s: s, ctx: ctx}
	started := strconv.FormatInt(time.Now().Unix(), 10)
	if err := b.reserve(len("runtime:started") + len(started)); err != nil {
		return err
	}
	b.tx.State["runtime:started"] = &started
	for host, stats := range s.data.Hosts {
		if stats["heartbeat_freq"] != 0 {
			if err := b.reserve(len(host)); err != nil {
				return err
			}
			b.tx.Hosts[host] = map[string]int64{"heartbeat_freq": 0}
		}
	}
	var preprocessKeys []string
	for key := range s.nonTrendState {
		if strings.HasPrefix(key, "preprocess:") {
			preprocessKeys = append(preprocessKeys, key)
		}
	}
	for _, key := range preprocessKeys {
		if err := b.reserve(len(key)); err != nil {
			return err
		}
		b.tx.State[key] = nil
	}
	return b.flush()
}
func (s *Store) Prune(ctx context.Context, snap *config.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(ctx); e != nil {
		return e
	}
	b := pruneBatch{s: s, ctx: ctx, maintenance: true}
	dropped, err := s.pruneState(&b, time.Now())
	if err != nil {
		return err
	}
	moved, err := s.compactHistory(ctx)
	if err != nil {
		if s.fault != nil || errors.Is(err, ErrRecordTooLarge) || ctx.Err() != nil || errors.Is(err, os.ErrClosed) || errors.Is(err, ErrReplicaUnavailable) {
			return err
		}
		return s.readFailure(err)
	}
	if moved && !b.committed && s.replica != nil {
		if err := s.append(ctx, transaction{Maintenance: true}); err != nil {
			return err
		}
	}
	if moved || dropped {
		return s.checkpointLocked(ctx)
	}
	return s.maybeCheckpoint()
}

func (s *Store) retiredInput(in *Input, key string) (bool, error) {
	raw := s.data.State["trigger:retired:"+key]
	if raw == "" {
		return false, nil
	}
	watermark, revision, versioned := strings.Cut(raw, "/")
	id, err := strconv.ParseInt(watermark, 10, 64)
	if err != nil {
		return false, fmt.Errorf("invalid trigger retirement watermark")
	}
	if in.ID <= id {
		return true, nil
	}
	if versioned {
		retiredAt, err := strconv.ParseInt(revision, 10, 64)
		if err != nil || retiredAt <= 0 {
			return false, fmt.Errorf("invalid trigger retirement revision")
		}
		return in.Revision < retiredAt, nil
	}
	return false, nil
}

// TriggerRetired also fences old collection jobs accepted after deletion. New
// generations may reuse the trigger ID, but never the retired configuration.
func (s *Store) TriggerRetired(ctx context.Context, in *Input, host, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return false, err
	}
	return s.retiredInput(in, host+":"+id)
}

func rawSenderRow(value wire.SenderValue) (queuedOutput, error) {
	data, err := json.Marshal(value)
	return queuedOutput{Output: Output{Category: "zabbix_server", Payload: data}}, err
}

var ErrMissingStreamKey = errors.New("original HTTP Stream item key unavailable")

// ResolveStreamKeys looks up unbound Stream records again during delivery or replay.
func (s *Store) ResolveStreamKeys(ctx context.Context, values []wire.SenderValue) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readyRead(ctx); err != nil {
		return err
	}
	view, err := s.admissionReadOnly(ctx, 0)
	if err != nil {
		return err
	}
	for i := range values {
		v := &values[i]
		if v.Key != "" {
			continue
		}
		if h := view.hosts[v.Host]; h != nil {
			v.Key = h.streamKeys[v.SourceItemID]
		}
		if v.Key == "" {
			return fmt.Errorf("%w for host %q itemid %d; sync source items and replay", ErrMissingStreamKey, v.Host, v.SourceItemID)
		}
		v.SourceItemID = 0
	}
	return nil
}

// QueueOutputs acknowledges an external batch only after the entire batch is durable.
func (s *Store) QueueOutputs(ctx context.Context, outputs []Output) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return err
	}
	if len(outputs) == 0 {
		return nil
	}
	copies := len(outputs)
	if snap := s.activeSnapshot; snap != nil && snap.Dataway != nil {
		targets := snap.Dataway
		if targets.Disabled {
			copies = 0
		}
		for _, out := range outputs {
			if out.Category == "metric" {
				if out.Raw != nil && targets.Disabled && !targets.Prometheus.Enabled && !targets.ZabbixServer.Enabled {
					return fmt.Errorf("no enabled destination for HTTP Stream")
				}
				if targets.Prometheus.Enabled {
					copies++
				}
				if targets.ZabbixServer.Enabled && out.Raw != nil {
					copies++
				}
			}
		}
	}
	if copies > s.MaxPending-len(s.data.Inbox)-len(s.data.Outbox) {
		return ErrFull
	}
	rows := make([]queuedOutput, 0, len(outputs))
	var lookup *admissionVersion
	var targets *config.Dataway
	if s.activeSnapshot != nil {
		targets = s.activeSnapshot.Dataway
	}
	for _, out := range outputs {
		raw := out.Raw
		out.Raw = nil
		if raw != nil && len(out.Payload) == 0 && (targets == nil || !targets.Disabled || targets.Prometheus.Enabled) {
			return fmt.Errorf("mapped destination enabled during HTTP Stream request; retry batch")
		}
		rows = append(rows, queuedOutput{Output: out})
		if raw == nil || targets == nil || !targets.ZabbixServer.Enabled {
			continue
		}
		v := *raw
		if v.Key == "" {
			if lookup == nil {
				var err error
				lookup, err = s.admission(0)
				if err != nil {
					return err
				}
			}
			if h := lookup.hosts[v.Host]; h != nil {
				v.Key = h.streamKeys[v.SourceItemID]
			}
		}
		if v.Key != "" {
			v.SourceItemID = 0
		}
		original, err := rawSenderRow(v)
		if err != nil {
			return err
		}
		rows = append(rows, original)
	}
	s.assignOutputIDs(rows)
	return s.append(ctx, transaction{Outputs: rows})
}
