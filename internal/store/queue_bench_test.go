package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func benchmarkStore(b *testing.B) (*Store, *config.Snapshot) {
	b.Helper()
	s, err := Open(filepath.Join(b.TempDir(), "state"), 200000)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(s.Close)
	snap := &config.Snapshot{Hash: "bench", Hosts: []config.Host{{Name: "h", Items: []config.Item{{Key: "k"}}}}}
	if err = s.Apply(context.Background(), snap); err != nil {
		b.Fatal(err)
	}
	return s, snap
}
func benchmarkOutputs(b *testing.B, s *Store, snap *config.Snapshot, outputs []Output) {
	b.Helper()
	ctx := context.Background()
	v := "1"
	if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: snap.Hosts[0].Items[0].ID, Value: &v}}); err != nil {
		b.Fatal(err)
	}
	in, err := s.Next(ctx)
	if err != nil {
		b.Fatal(err)
	}
	if err = s.Commit(ctx, in, Result{Outputs: outputs}); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkQueueBacklog(b *testing.B) {
	for _, size := range []int{1000, 100000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, snap := benchmarkStore(b)
			benchmarkOutputs(b, s, snap, []Output{{Category: "metric", Payload: []byte("metric")}})
			events := make([]Output, size)
			for i := range events {
				events[i] = Output{Category: "keyevent", Payload: []byte("event")}
			}
			benchmarkOutputs(b, s, snap, events)
			ctx := context.Background()
			b.Run("MetricBatch", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					out, err := s.Batch(ctx, "metric", 100)
					if err != nil || len(out.IDs) != 1 {
						b.Fatal(out.IDs, err)
					}
				}
			})
			b.Run("Status", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					status, err := s.Status(ctx)
					if err != nil || status["outbox"] != int64(size+1) {
						b.Fatal(status, err)
					}
				}
			})
		})
	}
}

func BenchmarkConsumeReceivedBatch(b *testing.B) {
	s, snap := benchmarkStore(b)
	ctx := context.Background()
	v := strings.Repeat("x", 1024)
	values := make([]wire.Value, 64)
	for i := range values {
		values[i] = wire.Value{ItemID: snap.Hosts[0].Items[0].ID, Value: &v}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%len(values) == 0 {
			b.StopTimer()
			if _, _, err := s.Accept(ctx, snap, "h", "", values); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
		in, err := s.Next(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if err = s.Commit(ctx, in, Result{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLatestHistory(b *testing.B) {
	for _, size := range []int{1000, 100000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, snap := benchmarkStore(b)
			ctx := context.Background()
			id := snap.Hosts[0].Items[0].ID
			for offset := 0; offset < size; offset += 100 {
				samples := make([]Sample, 100)
				for i := range samples {
					samples[i] = Sample{ItemID: id, Clock: 1700000000 + int64(offset+i), Value: "42", Type: "uint"}
				}
				v := "1"
				if _, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: id, Value: &v}}); err != nil {
					b.Fatal(err)
				}
				in, err := s.Next(ctx)
				if err != nil {
					b.Fatal(err)
				}
				if err = s.Commit(ctx, in, Result{History: samples}); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				values, err := s.HistoryAt(ctx, id, 0, 1700000000+int64(size/2), 0, 1)
				if err != nil || len(values) != 1 || values[0].Clock != 1700000000+int64(size/2) {
					b.Fatal(values, err)
				}
			}
		})
	}
}

func BenchmarkAcceptanceConfiguration(b *testing.B) {
	for _, size := range []int{100, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, _ := benchmarkStore(b)
			snap := &config.Snapshot{Hash: "admission", Hosts: []config.Host{{Name: "h"}}}
			for i := 0; i < size; i++ {
				snap.Hosts[0].Items = append(snap.Hosts[0].Items, config.Item{Key: fmt.Sprintf("k[%d]", i)})
			}
			ctx := context.Background()
			if err := s.Apply(ctx, snap); err != nil {
				b.Fatal(err)
			}
			value := "1"
			batch := []wire.Value{{Key: "unknown", Value: &value}}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				n, failed, err := s.Accept(ctx, snap, "h", "", batch)
				if err != nil || n != 0 || failed != 1 {
					b.Fatal(n, failed, err)
				}
			}
		})
	}
}

func BenchmarkAgentSnapshotAcquire(b *testing.B) {
	for _, size := range []int{100, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, _ := benchmarkStore(b)
			snap := &config.Snapshot{Hash: "agent-view", Hosts: []config.Host{{Name: "h"}}}
			for i := 0; i < size; i++ {
				snap.Hosts[0].Items = append(snap.Hosts[0].Items, config.Item{
					Key: fmt.Sprintf("k[%d]", i), Mode: "active", Delay: "60s", ValueType: "uint",
				})
			}
			ctx := context.Background()
			if err := s.Apply(ctx, snap); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				view, release, err := s.AcquireSnapshot(ctx)
				if err != nil || len(view.Hosts[0].Items) != size {
					b.Fatal(err)
				}
				release()
			}
		})
	}
}

func BenchmarkMaintenanceWithLiveTrends(b *testing.B) {
	for _, n := range []int{1000, 100000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s, snap := benchmarkStore(b)
			ctx := b.Context()
			tx := transaction{State: make(map[string]*string, n)}
			val := "1"
			hour := time.Now().Unix() / 3600 * 3600
			for i := range n {
				key := fmt.Sprintf("trend:%d:uint:%d", i%100+1, hour-int64(i/100)*3600)
				tx.State[key] = &val
			}
			if err := appendFixture(s, ctx, tx); err != nil {
				b.Fatal(err)
			}
			b.Run("ExpireSNMPReceipts", func(b *testing.B) {
				for b.Loop() {
					if err := s.ExpireSNMPReceipts(ctx, hour); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("Prune", func(b *testing.B) {
				for b.Loop() {
					if err := s.Prune(ctx, snap); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func BenchmarkBatchBesideQuarantinedStream(b *testing.B) {
	for _, size := range []int{1, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, snap := benchmarkStore(b)
			ctx := context.Background()
			blocked := make([]Output, size+1)
			for i := range blocked {
				blocked[i] = Output{Category: "keyevent", Stream: "blocked", Payload: []byte("event")}
			}
			benchmarkOutputs(b, s, snap, blocked)
			if err := s.Fail(ctx, []int64{1}, "barrier"); err != nil {
				b.Fatal(err)
			}
			// Keep the healthy record in a separate WAL transaction so this
			// benchmark measures candidate selection with equivalent read work.
			benchmarkOutputs(b, s, snap, []Output{{Category: "keyevent", Stream: "healthy", Payload: []byte("event")}})
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				batch, err := s.Batch(ctx, "keyevent", 1)
				if err != nil || len(batch.IDs) != 1 || batch.IDs[0] != int64(size+2) {
					b.Fatal(batch.IDs, err)
				}
			}
		})
	}
}
