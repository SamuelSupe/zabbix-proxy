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
