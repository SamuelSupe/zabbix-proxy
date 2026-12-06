package store

import (
	"context"
	"fmt"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func BenchmarkProblemsSparseOpen(b *testing.B) {
	ctx := context.Background()
	s, err := Open(b.TempDir(), 10000)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	hosts := make([]config.Host, 100)
	itemID := int64(1)
	state := map[string]string{}
	for hi := range hosts {
		hName := fmt.Sprintf("h-%d", hi)
		triggers := make([]config.Trigger, 50)
		for ti := range 50 {
			tid := fmt.Sprintf("t%d", ti)
			triggers[ti] = config.Trigger{ID: tid, Name: fmt.Sprintf("trig-%d", ti)}
			if hi == 0 && ti < 5 {
				state["trigger:"+hName+":"+tid] = `{"Problem":true,"Fault":"f1","Faults":["f1"],"FaultNames":{"f1":"alert"}}`
			} else if ti < 10 {
				state["trigger:"+hName+":"+tid] = `{"Problem":false}`
			}
		}
		hosts[hi] = config.Host{
			Name:     hName,
			Items:    []config.Item{{ID: itemID, Key: "k", Mode: "active", ValueType: "uint"}},
			Triggers: triggers,
		}
		itemID++
	}
	snap := &config.Snapshot{Hash: "prob-bench", Hosts: hosts}
	if err := s.Apply(ctx, snap); err != nil {
		b.Fatal(err)
	}
	v := "1"
	if _, _, err := s.Accept(ctx, snap, "h-0", "", []wire.Value{{ItemID: 1, Value: &v}}); err != nil {
		b.Fatal(err)
	}
	in, err := s.Next(ctx)
	if err != nil {
		b.Fatal(err)
	}
	if err := s.Commit(ctx, in, Result{State: state}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		probs, err := s.Problems(ctx)
		if err != nil || len(probs) != 5 {
			b.Fatalf("problems=%d err=%v", len(probs), err)
		}
	}
}
