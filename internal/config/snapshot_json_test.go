package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func pooledSnapshot(hosts int) Snapshot {
	regex := map[string][]RegularExpression{"pattern": {{Expression: strings.Repeat("pattern", 20)}}}
	t := Template{Name: "template", Items: make([]Item, 32)}
	for i := range t.Items {
		t.Items[i] = Item{Key: fmt.Sprintf("template.item[%d]", i), History: "7d", Delay: "10s"}
	}
	catalog := []Template{t, {Name: "additional", Items: []Item{{Key: "extra"}}}}
	s := Snapshot{Revision: 9, Hosts: make([]Host, hosts)}
	for i := range s.Hosts {
		link := []Template{t}
		if i%2 != 0 {
			link = catalog
		}
		s.Hosts[i] = Host{Name: fmt.Sprintf("host-%d", i), RegularExpressions: regex, DiscoveryDefinition: &Host{Name: "definition", RegularExpressions: regex},
			Items: []Item{{Key: "rule", Discovery: &Discovery{Hosts: []HostPrototype{{ID: "p", Host: Host{Name: "prototype", RegularExpressions: regex}, Templates: link}}}}}}
	}
	return s
}

func TestSnapshotDefinitionPoolsRoundTripLegacyHashAndConcurrentReads(t *testing.T) {
	s := pooledSnapshot(64)
	if err := s.computeHash(); err != nil {
		t.Fatal(err)
	}
	inputs, err := json.Marshal([]any{s.Hosts, s.HostObjects, s.AgentAvailability, s.SNMPAvailability, s.Correlations})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(inputs)
	if s.Hash != hex.EncodeToString(hash[:]) {
		t.Fatal("historical hash changed")
	}
	legacy, err := json.Marshal(snapshotJSON(s))
	if err != nil {
		t.Fatal(err)
	}
	var compatible Snapshot
	if err := json.Unmarshal(legacy, &compatible); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			packed, err := json.Marshal(s)
			if err != nil || len(packed)*2 >= len(legacy) {
				t.Errorf("compact %d bytes, legacy %d bytes: %v", len(packed), len(legacy), err)
				return
			}
			var restored Snapshot
			if err := json.Unmarshal(packed, &restored); err != nil {
				t.Error(err)
				return
			}
			if !reflect.DeepEqual(restored, compatible) {
				t.Error("pooled and legacy snapshots hydrate different definitions")
				return
			}
			a := restored.Hosts[0].Items[0].Discovery.Hosts[0]
			b := restored.Hosts[1].Items[0].Discovery.Hosts[0]
			c := restored.Hosts[2].Items[0].Discovery.Hosts[0]
			if reflect.ValueOf(a.Host.RegularExpressions).UnsafePointer() != reflect.ValueOf(b.Host.RegularExpressions).UnsafePointer() ||
				&a.Templates[0] != &c.Templates[0] || &a.Templates[0].Items[0] != &b.Templates[0].Items[0] {
				t.Error("restored definitions do not share read-only pool entries")
			}
			if err := restored.computeHash(); err != nil || restored.Hash != s.Hash {
				t.Error("restored snapshot hash changed", err)
			}
		})
	}
	wg.Wait()
}

func BenchmarkSnapshotCatalogJSON(b *testing.B) {
	s := pooledSnapshot(400)
	for _, tc := range []struct {
		name  string
		value any
	}{{"pooled", s}, {"legacy", snapshotJSON(s)}} {
		b.Run(tc.name, func(b *testing.B) {
			body, err := json.Marshal(tc.value)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(len(body)), "wire-B")
			b.ReportAllocs()
			for range b.N {
				if _, err := json.Marshal(tc.value); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
