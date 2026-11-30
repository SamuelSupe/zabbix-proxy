package engine

import (
	"context"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type computationKey struct{}

func (e *Engine) processOne(ctx context.Context, in *store.Input) error {
	result, err := e.Process(ctx, in)
	if err != nil {
		return err
	}
	return e.Store.Commit(ctx, in, result)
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
	for i := range batch.Inputs {
		in := &batch.Inputs[i]
		snap, plan, err := e.processingPlan(view, in.Revision)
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
	if len(plan.always) != 0 || snap.HostObjects != nil && config.Active(snap.HostObjects.Enabled) {
		return false, nil
	}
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
		scripts = scripts || plan.singleCommit[in.ItemID]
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
			err = e.Store.Commit(ctx, result.in, result.result)
		}
		if err != nil {
			cancel()
		}
	}
	return true, err
}

func (e *Engine) readState(ctx context.Context, key string) (string, error) {
	if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
		return batch.State(ctx, key)
	}
	return e.Store.State(ctx, key)
}

func (e *Engine) readHistory(ctx context.Context, item, since, until, ns int64, limit int) ([]store.Sample, error) {
	if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
		return batch.HistoryAt(ctx, item, since, until, ns, limit)
	}
	return e.Store.HistoryAt(ctx, item, since, until, ns, limit)
}

func (e *Engine) readTriggerStates(ctx context.Context, snap *config.Snapshot) (map[string]string, error) {
	if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
		return batch.TriggerStates(ctx, snap)
	}
	return e.Store.TriggerStates(ctx, snap)
}
