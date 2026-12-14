package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/store"
)

func ruleObject(rule assessment.MonitorRule, at time.Time) (store.Output, error) {
	payload, err := json.Marshal(rule.Fields)
	if err != nil {
		return store.Output{}, err
	}
	kv := point.NewTags(map[string]string{"name": rule.Ref, "host": rule.Host, "zabbix_proxy": "true"}).Add("message", string(payload))
	return engine.EncodeOutput("object", "zabbix_monitor_rule", kv, at.UnixNano())
}

// Object ingestion upserts on the stable name. Refresh periodically for object
// expiry, and keep our position when the outbox applies backpressure.
func (g *Gateway) reportRuleObjects(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	var previous *config.Snapshot
	var pending []assessment.MonitorRule
	var refresh time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-timer.C:
			snap, err := g.Store.ActiveSnapshotView(ctx)
			if err == nil && snap.Dataway != nil && !snap.Dataway.Disabled {
				if snap != previous || (len(pending) == 0 && !now.Before(refresh)) {
					pending = assessment.MonitorRules(snap)
					previous = snap
					refresh = now.Add(15 * time.Minute)
				}
				for len(pending) > 0 && ctx.Err() == nil {
					n := min(len(pending), 128, g.Config.MaxPending)
					if n <= 0 {
						break
					}
					batch := make([]store.Output, 0, n)
					for _, rule := range pending[:n] {
						row, e := ruleObject(rule, now)
						if e != nil {
							err = e
							break
						}
						batch = append(batch, row)
					}
					if err == nil {
						err = g.Store.QueueOutputs(ctx, batch)
					}
					if err != nil {
						if !errors.Is(err, store.ErrFull) && ctx.Err() == nil {
							slog.Warn("could not queue monitor rule definitions", "error", err)
						}
						break
					}
					pending = pending[n:]
				}
			} else {
				previous = nil
				pending = nil
			}
			timer.Reset(15 * time.Second)
		}
	}
}
