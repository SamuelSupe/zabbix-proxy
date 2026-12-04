package engine

import (
	"context"
	"errors"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type computationKey struct{}

func (e *Engine) processOne(ctx context.Context, in *store.Input) error {
	result, err := e.Process(ctx, in)
	if err != nil {
		return err
	}
	return e.commitResult(ctx, in, result)
}

func (e *Engine) processBatch(ctx context.Context) error {
	batch, err := e.Store.BeginComputation(ctx)
	if err != nil {
		return err
	}
	if len(batch.Inputs) == 1 {
		return e.processOne(ctx, &batch.Inputs[0])
	}
	if done, err := e.processIndependent(ctx, batch.Inputs); done || err != nil {
		return err
	}
	// Only this evaluation sees staged data. Pollers, config and senders
	// continue to use the committed store while the batch is computed.
	view := context.WithValue(ctx, computationKey{}, batch)
	var processErr error
	var snap *config.Snapshot
	var plan *executionPlan
	for i := range batch.Inputs {
		in := &batch.Inputs[i]
		if snap == nil || snap.Revision != in.Revision {
			snap, plan, err = e.processingPlan(view, in.Revision)
		}
		if err != nil {
			processErr = err
			break
		}
		if in.Kind != "" || in.Value.Key == "__proxy_timer__" || plan.singleCommit[in.ItemID] {
			if i == 0 {
				return e.processOne(ctx, in)
			}
			break
		}
		result, err := e.process(view, in, snap, plan)
		if err != nil {
			processErr = err
			break
		}
		staged, err := batch.Stage(view, in, result)
		if err != nil || !staged {
			processErr = err
			break
		}
	}
	// Preserve the prefix that would already have committed in the serial
	// path even if computing a later input failed.
	if err := batch.Commit(ctx); err != nil {
		if errors.Is(err, store.ErrRecordTooLarge) {
			return e.processOne(ctx, &batch.Inputs[0])
		}
		return err
	}
	return processErr
}

// A contiguous group can run concurrently only if each input owns all state it
// can read or change. LLD, inventory, dependencies and triggers stay ordered.
func (e *Engine) processIndependent(ctx context.Context, inputs []store.Input) (bool, error) {
	snap, plan, err := e.processingPlan(ctx, inputs[0].Revision)
	if err != nil {
		return false, err
	}
	if len(plan.always) != 0 {
		return false, nil
	}
	var occupied [4]bool
	count, scripts := 0, false
	seen := make(map[int64]bool, len(e.javascript))
	for i := range inputs[:min(len(inputs), len(e.javascript))] {
		in := &inputs[i]
		if in.Revision != snap.Revision || in.Kind != "" || in.Value.Key == "__proxy_timer__" || seen[in.ItemID] ||
			len(plan.byItem[in.ItemID]) != 0 || len(plan.dependents[in.ItemID]) != 0 {
			break
		}
		selection, ok := plan.targets[in.ItemID]
		if !ok {
			break
		}
		item := &snap.Hosts[selection.host].Items[selection.item]
		if item.Discovery != nil || item.InventoryLink != "" || item.HostObjectItem {
			break
		}
		seen[in.ItemID] = true
		if plan.singleCommit[in.ItemID] {
			slot := uint64(in.ItemID) % uint64(len(e.javascript))
			if occupied[slot] {
				break
			}
			occupied[slot] = true
			scripts = true
		}
		count++
	}
	if count < 2 || !scripts {
		return false, nil
	}
	type computed struct {
		in     *store.Input
		result store.Result
		err    error
	}
	completed := make(chan computed, count)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for i := range inputs[:count] {
		in := &inputs[i]
		go func() {
			result, err := e.process(ctx, in, snap, plan)
			completed <- computed{in: in, result: result, err: err}
		}()
	}
	for range count {
		result := <-completed
		if err != nil {
			continue
		}
		if err = result.err; err == nil {
			err = e.commitResult(ctx, result.in, result.result)
		}
		if err != nil {
			cancel()
		}
	}
	return true, err
}

type evaluationReadErrorKey struct{}

func recordReadError(ctx context.Context, err error) {
	if err != nil {
		if first, _ := ctx.Value(evaluationReadErrorKey{}).(*error); first != nil && *first == nil {
			*first = err
		}
	}
}

func (e *Engine) readState(ctx context.Context, key string) (string, error) {
	read := e.Store.State
	if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
		read = batch.State
	}
	value, err := read(ctx, key)
	recordReadError(ctx, err)
	return value, err
}

func (e *Engine) readHistory(ctx context.Context, item, since, until, ns int64, limit int) ([]store.Sample, error) {
	read := e.Store.HistoryAt
	if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
		read = batch.HistoryAt
	}
	samples, err := read(ctx, item, since, until, ns, limit)
	recordReadError(ctx, err)
	return samples, err
}

func (e *Engine) stateValues(ctx context.Context, keys []string, pending map[string]string) (_ []string, err error) {
	defer func() { recordReadError(ctx, err) }()
	values := make([]string, len(keys))
	read := e.Store.StateValues
	if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
		read = batch.StateValues
	}
	if len(pending) == 0 {
		return values, read(ctx, keys, values)
	}
	first := 0
	for first < len(keys) {
		if _, ok := pending[keys[first]]; ok {
			break
		}
		first++
	}
	if first == len(keys) {
		return values, read(ctx, keys, values)
	}
	missing := make([]string, first, len(keys))
	copy(missing, keys[:first])
	for _, key := range keys[first:] {
		if _, ok := pending[key]; !ok {
			missing = append(missing, key)
		}
	}
	stored := make([]string, len(missing))
	if len(missing) > 0 {
		if err := read(ctx, missing, stored); err != nil {
			return nil, err
		}
	} else if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, key := range keys {
		if v, ok := pending[key]; ok {
			values[i] = v
		} else {
			values[i] = stored[0]
			stored = stored[1:]
		}
	}
	return values, nil
}
