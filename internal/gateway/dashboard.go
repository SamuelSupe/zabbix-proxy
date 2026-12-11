package gateway

import (
	"context"
	"sync"
	"time"
)

type dashboardSample struct {
	Time   int64            `json:"time"`
	Values map[string]int64 `json:"values"`
}
type dashboardHistory struct {
	sync.RWMutex
	samples []dashboardSample
}

func (g *Gateway) sampleDashboard(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		values, err := g.collectMetrics(ctx)
		if err == nil {
			g.history.Lock()
			if len(g.history.samples) >= 180 {
				g.history.samples = g.history.samples[1:]
			}
			g.history.samples = append(g.history.samples, dashboardSample{time.Now().UnixMilli(), values})
			g.history.Unlock()
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
