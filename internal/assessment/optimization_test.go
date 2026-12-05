package assessment

import (
	"encoding/json"
	"strings"
	"testing"

	"zabbix-proxy/internal/config"
)

func TestActiveReportNilSafeAndRedactsMultiHopAndHostNames(t *testing.T) {
	// Nil snapshot must not panic.
	empty := ActiveReport(nil)
	if empty.Status != "active" || len(empty.Objects) != 0 {
		t.Fatalf("unexpected ActiveReport(nil): %+v", empty)
	}

	// Secret-derived host name and multi-hop discovered hosts (depth >= 2) must be redacted.
	s := &config.Snapshot{
		Revision: 1,
		Hosts: []config.Host{
			{
				Name:   "host-secret-frag",
				Macros: map[string]string{"{$TOKEN}": "raw-secret-val"},
				Items:  []config.Item{{ID: 1, Key: "k", Delay: "10s"}},
			},
			{
				Name:            "child-1",
				DiscoveryParent: 1,
				DiscoveryOwner:  "host-secret-frag",
				Items:           []config.Item{{ID: 2, Key: "d", Delay: "10s"}},
			},
			{
				Name:            "grandchild-2",
				DiscoveryParent: 2,
				DiscoveryOwner:  "child-1",
				Items:           []config.Item{{ID: 3, Key: "leaf", Delay: "secret-transformed-delay", DiscoveryParent: 2}},
			},
		},
		Origins: []config.ObjectOrigin{
			{Kind: "host", Host: "host-secret-frag", Key: "host-secret-frag", RedactedFields: []string{"host"}},
		},
	}
	r := ActiveReport(s)
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "host-secret-frag") {
		t.Fatalf("redacted host name leaked in ActiveReport: %s", raw)
	}
	if strings.Contains(string(raw), "secret-transformed-delay") {
		t.Fatalf("depth-2 discovered host field leaked in ActiveReport: %s", raw)
	}

	// Preview diff must also redact host name on child item changes.
	p := &Preview{
		Report: r,
		Changes: []Change{{
			Kind:   "item",
			Host:   "host-secret-frag",
			Object: "k",
		}},
		DiscoveryChanges: []config.DiscoveryChange{{
			Host: "host-secret-frag",
			Rule: "lld",
		}},
	}
	redactor := newPreviewRedactor(s, s, nil)
	redactor.change(&p.Changes[0], objectKey{"item", "host-secret-frag", "k"}, objectKey{"item", "host-secret-frag", "k"})
	redactor.review(p)
	if p.Changes[0].Host != "<redacted>" || p.DiscoveryChanges[0].Host != "<redacted>" {
		t.Fatalf("redacted host leaked in preview: %+v %+v", p.Changes[0], p.DiscoveryChanges[0])
	}
}
