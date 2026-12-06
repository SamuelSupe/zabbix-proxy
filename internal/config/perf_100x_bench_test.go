package config

import (
	"fmt"
	"testing"
)

func BenchmarkProjectItemPrototypes(b *testing.B) {
	protos := make([]Item, 200)
	for pi := range protos {
		protos[pi] = Item{
			Key:       fmt.Sprintf("proto.%d[{#IDX}]", pi),
			SourceID:  fmt.Sprintf("psrc-%d", pi),
			Mode:      "active",
			ValueType: "float",
		}
	}
	rule := Item{
		ID:        1,
		Key:       "lld.rule",
		Mode:      "active",
		ValueType: "text",
		Discovery: &Discovery{Prototypes: protos},
	}
	currentItems := make([]Item, 0, 2001)
	currentItems = append(currentItems, rule)
	nextID := int64(2)
	for pi := range 200 {
		for inst := range 10 {
			currentItems = append(currentItems, Item{
				ID:              nextID,
				Key:             fmt.Sprintf("proto.%d[%d]", pi, inst),
				OriginalKey:     fmt.Sprintf("proto.%d[%d]", pi, inst),
				DiscoveryParent: 1,
				DiscoveryKey:    protos[pi].Key,
				SourceID:        protos[pi].SourceID,
				Mode:            "active",
				ValueType:       "float",
			})
			nextID++
		}
	}
	current := &Snapshot{
		Revision: 1,
		Hash:     "cur",
		Hosts:    []Host{{Name: "h", Items: currentItems}},
	}
	candidate := &Snapshot{
		Hash:  "cand",
		Hosts: []Host{{Name: "h", Items: []Item{rule}}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, impact, err := ProjectConfiguration(current, candidate)
		if err != nil || impact.Retained != 2000 || len(out.Hosts[0].Items) != 2001 {
			b.Fatalf("err=%v retained=%d items=%d", err, impact.Retained, len(out.Hosts[0].Items))
		}
	}
}
