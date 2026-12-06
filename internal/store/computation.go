package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	"zabbix-proxy/internal/config"
)

const (
	maxComputationInputs = 32
	maxComputationBytes  = 4 << 20
)

var ErrComputationChanged = errors.New("computation base changed")

// Keep singleton records readable in their original format. An older replica
// must reject an array instead of silently accepting outputs without consuming inputs.
type inputIDs []int64

func (ids inputIDs) MarshalJSON() ([]byte, error) {
	if len(ids) == 1 {
		return strconv.AppendInt(nil, ids[0], 10), nil
	}
	return json.Marshal([]int64(ids))
}

func (ids *inputIDs) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '[' {
		var batch []int64
		if err := json.Unmarshal(raw, &batch); err != nil {
			return err
		}
		if len(batch) < 2 || len(batch) > maxComputationInputs {
			return fmt.Errorf("invalid computation batch size")
		}
		var previous int64
		for _, id := range batch {
			if id <= previous {
				return fmt.Errorf("computation inputs are not in queue order")
			}
			previous = id
		}
		*ids = batch
		return nil
	}
	var id int64
	if err := json.Unmarshal(raw, &id); err != nil {
		return err
	}
	if id == 0 {
		*ids = nil
	} else {
		*ids = inputIDs{id}
	}
	return nil
}

// ComputationBatch belongs to the domain's single computation worker. It
// stages a queue prefix, with no writes visible until the full commit succeeds.
type ComputationBatch struct {
	Inputs       []Input
	store        *Store
	generation   uint64
	tx           transaction
	stagedByItem map[int64][]int
	bytes        int
}

func (s *Store) BeginComputation(ctx context.Context) (*ComputationBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	inputs, err := s.nextInputs(ctx, maxComputationInputs)
	if err != nil {
		return nil, err
	}
	return &ComputationBatch{Inputs: inputs, store: s, generation: s.computationGeneration,
		tx: transaction{State: map[string]*string{}}}, nil
}

func (b *ComputationBatch) ready(ctx context.Context) error {
	if err := b.store.ready(ctx); err != nil {
		return err
	}
	if b.store.computationGeneration != b.generation {
		return ErrComputationChanged
	}
	return nil
}

func (b *ComputationBatch) Stage(ctx context.Context, in *Input, result Result) (bool, error) {
	next := len(b.tx.Consume)
	if len(result.Discoveries) != 0 || next >= len(b.Inputs) || in.ID != b.Inputs[next].ID {
		return false, fmt.Errorf("result does not belong to the computation batch prefix")
	}
	bytes := computationBytes(result)
	if next != 0 && b.bytes+bytes > maxComputationBytes {
		return false, nil
	}
	s := b.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := b.ready(ctx); err != nil {
		return false, err
	}
	t := transaction{State: map[string]*string{}}
	if err := s.stageComputation(&t, in, result); err != nil {
		return false, err
	}
	b.tx.Consume = append(b.tx.Consume, t.Consume...)
	if len(t.History) > 0 {
		baseIdx := len(b.tx.History)
		b.tx.History = append(b.tx.History, t.History...)
		if b.stagedByItem == nil {
			b.stagedByItem = make(map[int64][]int)
		}
		for i, sample := range t.History {
			b.stagedByItem[sample.ItemID] = append(b.stagedByItem[sample.ItemID], baseIdx+i)
		}
	}
	b.tx.Outputs = append(b.tx.Outputs, t.Outputs...)
	maps.Copy(b.tx.State, t.State)
	b.bytes += bytes
	return true, nil
}

func (s *Store) assignOutputIDs(outputs []queuedOutput) {
	for i := range outputs {
		outputs[i].ID = s.data.NextOutput + int64(i) + 1
	}
}

func computationBytes(result Result) int {
	bytes := 256
	for _, sample := range result.History {
		bytes += 128 + len(sample.Value)*6
		if sample.Log != nil {
			bytes += 128 + len(sample.Log.Source)*6
		}
	}
	for _, output := range result.Outputs {
		bytes += 256 + len(output.Payload)*2 + (len(output.TriggerHost)+len(output.TriggerID)+len(output.Stream))*6
	}
	for key, value := range result.State {
		bytes += 16 + (len(key)+len(value))*6
	}
	return bytes
}

func (b *ComputationBatch) Commit(ctx context.Context) error {
	s := b.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := b.ready(ctx); err != nil {
		return err
	}
	if len(b.tx.Consume) == 0 {
		return nil
	}
	s.assignOutputIDs(b.tx.Outputs)
	return s.append(ctx, b.tx)
}

func (b *ComputationBatch) State(ctx context.Context, key string) (string, error) {
	if value, ok := b.tx.State[key]; ok {
		if value == nil {
			return "", nil
		}
		return *value, nil
	}
	return b.store.State(ctx, key)
}

func (b *ComputationBatch) StateValues(ctx context.Context, keys, values []string) error {
	if err := b.store.StateValues(ctx, keys, values); err != nil {
		return err
	}
	for i, key := range keys {
		if value, ok := b.tx.State[key]; ok {
			if value == nil {
				values[i] = ""
			} else {
				values[i] = *value
			}
		}
	}
	return nil
}

func (b *ComputationBatch) HasHistoryInPeriod(ctx context.Context, item, since, end, ns int64) (bool, error) {
	for _, idx := range b.stagedByItem[item] {
		if b.tx.History[idx].InPeriod(since, end, ns) {
			return true, nil
		}
	}
	return b.store.HasHistoryInPeriod(ctx, item, since, end, ns)
}
func (b *ComputationBatch) HistoryAt(ctx context.Context, item, since, until, ns int64, limit int) ([]Sample, error) {
	if limit == 0 {
		return b.store.HistoryAt(ctx, item, since, until, ns, 0)
	}
	indices := b.stagedByItem[item]
	if len(indices) == 0 {
		return b.store.HistoryAt(ctx, item, since, until, ns, limit)
	}
	pending := make([]Sample, 0, len(indices))
	for i := len(indices) - 1; i >= 0; i-- {
		v := b.tx.History[indices[i]]
		if v.Clock >= since && (v.Clock < until || v.Clock == until && v.NS <= ns) {
			pending = append(pending, v)
		}
	}
	if len(pending) == 0 {
		return b.store.HistoryAt(ctx, item, since, until, ns, limit)
	}
	if limit > 0 && len(pending) >= limit {
		sort.SliceStable(pending, func(i, j int) bool {
			if pending[i].Clock == pending[j].Clock {
				return pending[i].NS > pending[j].NS
			}
			return pending[i].Clock > pending[j].Clock
		})
		cutoff := pending[limit-1]
		s := b.store
		s.mu.Lock()
		err := s.readyRead(ctx)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		indexed := s.data.History[item]
		end := sort.Search(len(indexed), func(i int) bool { return indexed[i].Clock > until || indexed[i].Clock == until && indexed[i].NS > ns })
		satisfied := end == 0
		if !satisfied {
			newest := indexed[end-1]
			satisfied = newest.Clock < since || newest.Clock < cutoff.Clock || newest.Clock == cutoff.Clock && newest.NS <= cutoff.NS
		}
		s.mu.Unlock()
		if satisfied {
			return pending[:limit], nil
		}
	}
	base, err := b.store.HistoryAt(ctx, item, since, until, ns, limit)
	if err != nil {
		return base, err
	}
	// Stable sorting preserves later arrival first for equal timestamps.
	rows := append(pending, base...)
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Clock == rows[j].Clock {
			return rows[i].NS > rows[j].NS
		}
		return rows[i].Clock > rows[j].Clock
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

func (b *ComputationBatch) TriggerStates(ctx context.Context, snap *config.Snapshot) (map[string]string, error) {
	states, err := b.store.TriggerStates(ctx, snap)
	if err != nil {
		return nil, err
	}
	for key, value := range b.tx.State {
		if strings.HasPrefix(key, "trigger:") && !strings.HasPrefix(key, "trigger:retired:") {
			if value == nil {
				delete(states, key)
			} else {
				states[key] = *value
			}
		}
	}
	return states, nil
}

// OpenTriggerStates returns all committed and staged open trigger states.
func (b *ComputationBatch) OpenTriggerStates(ctx context.Context) (map[string]string, error) {
	states, err := b.store.OpenTriggerStates(ctx)
	if err != nil {
		return nil, err
	}
	for key, value := range b.tx.State {
		if strings.HasPrefix(key, "trigger:") && !strings.HasPrefix(key, "trigger:retired:") {
			if value == nil || triggerStateClosed(*value) {
				delete(states, key)
			} else {
				states[key] = *value
			}
		}
	}
	return states, nil
}

// TrendValuesInRange returns committed + staged trend entries for itemID and kind
// in [startHour, endHour), ordered by hour.
func (b *ComputationBatch) TrendValuesInRange(ctx context.Context, itemID int64, kind string, startHour, endHour int64) ([]TrendValue, error) {
	rows, err := b.store.TrendValuesInRange(ctx, itemID, kind, startHour, endHour)
	if err != nil {
		return nil, err
	}
	prefix := "trend:" + strconv.FormatInt(itemID, 10) + ":" + kind + ":"
	var staged []TrendValue
	var deleted map[int64]bool
	for key, value := range b.tx.State {
		stamp, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		hour, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil || hour < startHour || hour >= endHour {
			continue
		}
		if value == nil || *value == "" {
			if deleted == nil {
				deleted = map[int64]bool{}
			}
			deleted[hour] = true
		} else {
			staged = append(staged, TrendValue{Hour: hour, Value: *value})
		}
	}
	if len(staged) == 0 && len(deleted) == 0 {
		return rows, nil
	}
	byHour := make(map[int64]string, len(rows)+len(staged))
	for _, r := range rows {
		if !deleted[r.Hour] {
			byHour[r.Hour] = r.Value
		}
	}
	for _, r := range staged {
		byHour[r.Hour] = r.Value
	}
	out := make([]TrendValue, 0, len(byHour))
	for h, v := range byHour {
		out = append(out, TrendValue{Hour: h, Value: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hour < out[j].Hour })
	return out, nil
}
