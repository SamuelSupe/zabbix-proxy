package store

import (
	"context"
	"testing"

	"zabbix-proxy/internal/config"
)

// TestCounterexampleFixesStore verifies CE-8 (PollAvailabilityIfChanged revision tracking)
// and CE-10 (appendDelivery shutdown gate across categories).
func TestCounterexampleFixesStore(t *testing.T) {
	t.Run("CE-8_PollAvailabilityIfChangedDetectsRevisionChange", func(t *testing.T) {
		ctx := t.Context()
		s, snap1 := seedQueue(t, t.TempDir())
		defer s.Close()

		// Pin rev1 so both rev1 and rev2 remain in s.data.Snapshots simultaneously.
		unpin, err := s.PinRevision(ctx, snap1.Revision)
		if err != nil {
			t.Fatal(err)
		}
		defer unpin()

		snap2 := *snap1
		snap2.Hash = "rev2-hash"
		if err := s.Apply(ctx, &snap2); err != nil {
			t.Fatal(err)
		}

		// Query rev1 and capture seenVersion.
		_, ver1, changed1, err := s.PollAvailabilityIfChanged(ctx, snap1.Revision, 0)
		if err != nil || !changed1 || ver1 == 0 {
			t.Fatalf("rev1 query failed: ver=%d changed=%v err=%v", ver1, changed1, err)
		}
		// Now query rev2 with rev1's seenVersion (same s.availabilityVersion!):
		// MUST report changed=true because the requested revision changed.
		_, ver2, changed2, err := s.PollAvailabilityIfChanged(ctx, snap2.Revision, ver1)
		if err != nil || !changed2 || ver2 == ver1 {
			t.Fatalf("PollAvailabilityIfChanged missed revision change %d->%d: ver1=%d ver2=%d changed=%v err=%v",
				snap1.Revision, snap2.Revision, ver1, ver2, changed2, err)
		}
		// Querying rev2 again with ver2 returns changed=false.
		_, ver3, changed3, err := s.PollAvailabilityIfChanged(ctx, snap2.Revision, ver2)
		if err != nil || changed3 || ver3 != ver2 {
			t.Fatalf("expected unchanged for same revision+version: ver2=%d ver3=%d changed=%v err=%v", ver2, ver3, changed3, err)
		}
	})

	t.Run("CE-10_AppendDeliveryRespectsClosingGate", func(t *testing.T) {
		ctx := context.Background()
		s, snap := seedQueue(t, t.TempDir())
		if err := s.Apply(ctx, snap); err != nil {
			t.Fatal(err)
		}
		s.Close()
		s.mu.Lock()
		err := s.appendDelivery(ctx, nil)
		s.mu.Unlock()
		if err == nil {
			t.Fatal("appendDelivery succeeded on closed store")
		}
		_ = config.Snapshot{}
	})
}
