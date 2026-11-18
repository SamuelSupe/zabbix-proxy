package gateway

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"zabbix-proxy/internal/assessment"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func configBody(mode string, multiplier int, extra string) string {
	return fmt.Sprintf(`reload_mode: %s
listen: 127.0.0.1:0
admin: 127.0.0.1:0
state_dir: state
dataway: {url: 'http://127.0.0.1:9'}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    items: [{key: k, value_type: uint, preprocessing: [{type: MULTIPLIER, parameters: ['%d']}]}]
%s
`, mode, multiplier, extra)
}
func TestAgentAvailabilityPolicyHasReviewableHotReload(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(configBody("manual", 1, "")), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(c.StateDir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, err := New(ctx, c, db)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(configBody("manual", 1, "agent_availability: {unreachable_period: 5s, unreachable_delay: 1s, unavailable_delay: 2s}")), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := g.Preview(ctx, path)
	if err != nil || !p.CanHotReload || len(p.RestartRequired) != 0 || len(p.Changes) != 1 || p.Changes[0].Object != "agent_availability" || len(p.Changes[0].Fields) != 3 {
		t.Fatal(p, err)
	}
	if _, err = g.Reload(ctx, path, p.PlanHash); err != nil {
		t.Fatal(err)
	}
	snap, err := db.Snapshot(ctx, 0)
	if err != nil || snap.AgentAvailability.UnreachablePeriod != "5s" {
		t.Fatal(snap, err)
	}
}

func waitConfiguration(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("configuration transition timed out")
}
func TestPreviewReloadPinsAcceptedDataAndRejectsStaleOrInvalidPlans(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(configBody("manual", 2, ""))
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := s.Snapshot(ctx, 0)
	value := "3"
	if _, _, err := s.Accept(ctx, old, "h", "", []wire.Value{{Key: "k", Value: &value, Clock: 1700000000}}); err != nil {
		t.Fatal(err)
	}
	write(configBody("manual", 4, ""))
	preview, err := g.Preview(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	unchanged, _ := s.Snapshot(ctx, 0)
	if unchanged.Revision != old.Revision {
		t.Fatal("preview mutated active configuration")
	}
	write(configBody("manual", 5, ""))
	if _, err := g.Reload(ctx, path, preview.PlanHash); err == nil {
		t.Fatal("stale plan applied")
	}
	preview, err = g.Preview(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Reload(ctx, path, preview.PlanHash); err != nil {
		t.Fatal(err)
	}
	next, _ := s.Snapshot(ctx, 0)
	if next.Revision == old.Revision || next.Hosts[0].Items[0].ID != old.Hosts[0].Items[0].ID {
		t.Fatal(old, next)
	}
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := &engine.Engine{Store: s}
	result, err := e.Process(ctx, in)
	if err != nil || len(result.History) != 1 || result.History[0].Value != "6" {
		t.Fatal(result, err)
	}
	if err := s.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	write(configBody("manual", 5, "unrecognized_setting: true"))
	if _, err := g.Reload(ctx, path, ""); err == nil {
		t.Fatal("invalid config applied")
	}
	state := g.ConfigurationStatus(ctx)
	if !state.UsingLastValid || state.ActiveHash != next.Hash || len(state.Diagnostics) == 0 {
		t.Fatal(state)
	}
	write(configBody("manual", 7, ""))
	staged, err := g.Stage(ctx, path)
	if err != nil || staged.PlanHash == "" {
		t.Fatal(staged, err)
	}
	state = g.ConfigurationStatus(ctx)
	if !state.Pending || state.ActiveHash != next.Hash {
		t.Fatal(state)
	}
	write(configBody("auto", 7, ""))
	preview, err = g.Preview(ctx, path)
	if err != nil || len(preview.RestartRequired) != 1 || preview.RestartRequired[0] != "reload_mode" {
		t.Fatal(preview, err)
	}
	if _, err := g.Reload(ctx, path, ""); err == nil {
		t.Fatal("bootstrap config hot-applied")
	}
}
func TestLocalWatcherRecoversWhenNewImportIsFixed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	os.WriteFile(path, []byte(configBody("auto", 2, "")), 0600)
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); g.refresh(ctx) }()
	defer func() { cancel(); <-done }()
	imported := filepath.Join(dir, "new.yaml")
	os.WriteFile(imported, []byte("invalid export"), 0600)
	os.WriteFile(path, []byte(configBody("auto", 4, "imports: [new.yaml]")), 0600)
	waitConfiguration(t, func() bool { return g.ConfigurationStatus(ctx).UsingLastValid })
	os.WriteFile(imported, []byte("zabbix_export:\n  version: '7.0'\n  templates: [{template: Unused}]\n"), 0600)
	waitConfiguration(t, func() bool {
		snap, _ := s.Snapshot(ctx, 0)
		return !g.ConfigurationStatus(ctx).UsingLastValid && snap.Hosts[0].Items[0].Preprocessing[0].Params[0] == "4"
	})
}

func discoveryConfig(factor int, extra string) string {
	return fmt.Sprintf(`reload_mode: manual
state_dir: state
dataway: {url: 'http://127.0.0.1:9'}
hosts:
  - host: h
    allowed_ips: [127.0.0.1]
    items:
      - {key: k, value_type: uint, preprocessing: [{type: MULTIPLIER, parameters: ['%d']}]}
      - key: discover
        value_type: text
        discovery:
          lifetime: 60s
          item_prototypes: [{key: 'row[{#N}]', value_type: uint}]
          trigger_prototypes: [{id: high, name: 'High {#N}', expression: 'last(//row[{#N}])>5', severity: 2}]
%s
`, factor, extra)
}
func feedConfiguration(t *testing.T, g *Gateway, key, value string, checkedAt ...int64) store.Result {
	t.Helper()
	ctx := context.Background()
	snap, err := g.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, failed, err := g.Store.Accept(ctx, snap, "h", "", []wire.Value{{Key: key, Value: &value, Clock: time.Now().Unix()}}); err != nil || failed != 0 {
		t.Fatal(failed, err)
	}
	in, err := g.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := &engine.Engine{Store: g.Store}
	result, err := e.Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(checkedAt) != 0 {
		for _, d := range result.Discoveries {
			d.CheckedAt = checkedAt[0]
		}
	}
	if err := g.Store.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	return result
}
func discoveryGateway(t *testing.T) (*Gateway, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(discoveryConfig(2, "")), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	g, err := New(context.Background(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	feedConfiguration(t, g, "discover", `[{"{#N}":"a"}]`)
	return g, path
}
func TestReloadPreservesDiscoveryIdentityProblemsHistoryAndLostTimer(t *testing.T) {
	ctx := context.Background()
	userItems := func(host config.Host) []config.Item {
		var items []config.Item
		for _, it := range host.Items {
			if !it.HostObjectItem {
				items = append(items, it)
			}
		}
		return items
	}
	g, path := discoveryGateway(t)
	feedConfiguration(t, g, "row[a]", "8")
	before, _ := g.Store.Snapshot(ctx, 0)
	derived := userItems(before.Hosts[0])[len(userItems(before.Hosts[0]))-1]
	tr := before.Hosts[0].Triggers[0]
	stateKey := "trigger:h:" + tr.ID
	problem, _ := g.Store.State(ctx, stateKey)
	if problem == "" {
		t.Fatal("problem was not opened")
	}
	os.WriteFile(path, []byte(discoveryConfig(3, "")), 0600)
	preview, err := g.Preview(ctx, path)
	if err != nil || preview.DynamicRetained != 2 || preview.DynamicReset != 0 {
		t.Fatal(preview, err)
	}
	for _, change := range preview.Changes {
		if change.Action != "update" || change.Object != "k" {
			t.Fatal("unrelated discovery change in preview", change)
		}
	}
	if _, err := g.Reload(ctx, path, preview.PlanHash); err != nil {
		t.Fatal(err)
	}
	after, _ := g.Store.Snapshot(ctx, 0)
	if len(userItems(after.Hosts[0])) != 3 || userItems(after.Hosts[0])[2].ID != derived.ID || after.Hosts[0].Triggers[0].ID != tr.ID {
		t.Fatal(after)
	}
	activeReport := assessment.ActiveReport(after)
	attributed := 0
	for _, o := range activeReport.Objects {
		if _, ok := o.Effective["discovery_parent"]; ok {
			attributed++
			if len(o.Fields) == 0 || o.Fields[0].Winner.Source.Kind != "discovery" {
				t.Fatal(o)
			}
		}
	}
	if attributed != 2 {
		t.Fatal("missing discovery attribution", activeReport.Objects)
	}
	retained, _ := g.Store.State(ctx, stateKey)
	if retained != problem {
		t.Fatal("problem state changed on unrelated reload")
	}
	history, err := g.Store.History(ctx, derived.ID, 0, 10)
	if err != nil || len(history) != 1 || history[0].Value != "8" {
		t.Fatal(history, err)
	}
	actualDiff := assessment.Diff(before, after)
	if assessment.Hash(actualDiff) != assessment.Hash(preview.Changes) {
		t.Fatal("preview does not match applied graph", preview.Changes, actualDiff)
	}
	feedConfiguration(t, g, "discover", "[]")
	lostKey := fmt.Sprintf("lld:lost:item:%d", derived.ID)
	lost, _ := g.Store.State(ctx, lostKey)
	if lost == "" {
		t.Fatal("lost timer missing")
	}
	os.WriteFile(path, []byte(discoveryConfig(4, "")), 0600)
	if _, err := g.Reload(ctx, path, ""); err != nil {
		t.Fatal(err)
	}
	retained, _ = g.Store.State(ctx, lostKey)
	if retained != lost {
		t.Fatal("lost timer reset by configuration refresh")
	}
	// Reopen the WAL before expiry: preservation must survive process restart.
	stateDir := g.Config.StateDir
	g.Store.Close()
	reopened, err := store.Open(stateDir, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	g.Store = reopened
	snap, _ := g.Store.Snapshot(ctx, 0)
	if len(userItems(snap.Hosts[0])) != 3 || userItems(snap.Hosts[0])[2].ID != derived.ID {
		t.Fatal("preserved graph lost after restart", snap)
	}
	feedConfiguration(t, g, "discover", "[]", time.Now().Unix()+120)
	snap, _ = g.Store.Snapshot(ctx, 0)
	if len(userItems(snap.Hosts[0])) != 2 || len(snap.Hosts[0].Triggers) != 0 {
		t.Fatal("lost resources failed to expire", snap)
	}
	retained, _ = g.Store.State(ctx, stateKey)
	if retained != "" {
		t.Fatal("expired problem state retained")
	}
}
func TestManualStageRestorationAndDiscoveryInvalidatePendingPlan(t *testing.T) {
	ctx := context.Background()
	g, path := discoveryGateway(t)
	original := discoveryConfig(2, "")
	os.WriteFile(path, []byte(discoveryConfig(3, "")), 0600)
	pending, err := g.Stage(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	status := g.ConfigurationStatus(ctx)
	if !status.Pending || status.PendingStale || status.PendingPlanHash != pending.PlanHash {
		t.Fatal(status)
	}
	feedConfiguration(t, g, "discover", `[{"{#N}":"a"},{"{#N}":"b"}]`)
	status = g.ConfigurationStatus(ctx)
	if !status.PendingStale || status.PendingPlanHash != "" {
		t.Fatal("published a stale pending hash", status)
	}
	if _, err := g.Reload(ctx, path, pending.PlanHash); err == nil {
		t.Fatal("stale discovery revision plan applied")
	}
	if _, err := g.Stage(ctx, path); err != nil {
		t.Fatal(err)
	}
	if g.ConfigurationStatus(ctx).PendingStale {
		t.Fatal("new stage still stale")
	}
	before, _ := g.Store.Status(ctx)
	os.WriteFile(path, []byte(original), 0600)
	if _, err := g.Stage(ctx, path); err != nil {
		t.Fatal(err)
	}
	status = g.ConfigurationStatus(ctx)
	if status.Pending || status.PendingStale || status.PendingPlanHash != "" {
		t.Fatal("restored configuration remained pending", status)
	}
	after, _ := g.Store.Status(ctx)
	if after["wal_sequence"] != before["wal_sequence"] {
		t.Fatal("staging wrote to WAL")
	}
}
func TestProjectedCollisionAndDanglingDependencyRejectTheWholeReload(t *testing.T) {
	ctx := context.Background()
	g, path := discoveryGateway(t)
	before, _ := g.Store.Snapshot(ctx, 0)
	body := strings.Replace(discoveryConfig(3, ""), "      - key: discover", "      - {key: 'row[a]', value_type: uint}\n      - key: discover", 1)
	os.WriteFile(path, []byte(body), 0600)
	preview, err := g.Preview(ctx, path)
	if err == nil || preview.Report.Status != "blocked" || preview.CanHotReload || preview.PlanHash != "" {
		t.Fatal(preview, err)
	}
	if _, err := g.Reload(ctx, path, ""); err == nil {
		t.Fatal("collision applied")
	}
	status := g.ConfigurationStatus(ctx)
	if len(status.Diagnostics) == 0 || status.Diagnostics[len(status.Diagnostics)-1].Code != "discovery_collision" {
		t.Fatal(status)
	}
	after, _ := g.Store.Snapshot(ctx, 0)
	if after.Revision != before.Revision {
		t.Fatal("rejected collision mutated configuration")
	}
	// The base graph can be valid while a retained dependent instance needs a
	// configured master removed by the candidate. Validate the projected graph.
	dependent := strings.Replace(discoveryConfig(2, ""), "key: 'row[{#N}]', value_type: uint", "key: 'row[{#N}]', mode: dependent, master: k, value_type: uint", 1)
	os.WriteFile(path, []byte(dependent), 0600)
	if _, err := g.Reload(ctx, path, ""); err != nil {
		t.Fatal(err)
	}
	feedConfiguration(t, g, "discover", `[{"{#N}":"a"}]`)
	removed := strings.Replace(dependent, "      - {key: k, value_type: uint, preprocessing: [{type: MULTIPLIER, parameters: ['2']}]}\n", "", 1)
	os.WriteFile(path, []byte(removed), 0600)
	preview, err = g.Preview(ctx, path)
	if err == nil || preview.Report.GraphValidation != "failed" {
		t.Fatal("dangling retained graph was not rejected", preview, err)
	}
	if _, err := g.Reload(ctx, path, ""); err == nil {
		t.Fatal("dangling graph applied")
	}
}
