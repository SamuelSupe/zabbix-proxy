package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type ConfigurationStatus struct {
	Zabbix          *config.API           `json:"zabbix_api,omitempty"`
	ZabbixForward   *config.ZabbixForward `json:"zabbix_forward,omitempty"`
	LastValidated   string                `json:"last_validated,omitempty"`
	Dataway         config.Dataway        `json:"dataway"`
	Mode            string                `json:"mode"`
	Pending         bool                  `json:"pending"`
	PendingRevision int64                 `json:"pending_revision,omitempty"`
	PendingStale    bool                  `json:"pending_stale"`
	PendingPlanHash string                `json:"pending_plan_hash,omitempty"`
	Path            string                `json:"path"`
	ActiveHash      string                `json:"active_hash"`
	ActiveRevision  int64                 `json:"active_revision"`
	CandidateHash   string                `json:"applied_candidate_hash,omitempty"`
	LastAttempt     string                `json:"last_attempt,omitempty"`
	LastSuccess     string                `json:"last_success,omitempty"`
	UsingLastValid  bool                  `json:"using_last_valid"`
	LastError       string                `json:"last_error,omitempty"`
	Diagnostics     []config.Diagnostic   `json:"diagnostics,omitempty"`
	RestartRequired []string              `json:"restart_required,omitempty"`
	Sources         []config.Source       `json:"sources,omitempty"`
}

func (g *Gateway) ConfigurationStatus(ctx context.Context) ConfigurationStatus {
	g.statusMu.RLock()
	status := g.configStatus
	g.statusMu.RUnlock()
	if source := g.source.Load(); source != nil {
		status.Zabbix = source.API
	}
	if g.sender != nil {
		status.Dataway = g.sender.Configuration()
	} else {
		status.Dataway = g.Config.Dataway
	}
	if g.forwarder != nil {
		status.ZabbixForward = g.forwarder.Configuration()
	} else {
		status.ZabbixForward = config.CloneZabbixForward(g.Config.ZabbixForward)
	}
	if snap, err := g.Store.ActiveSnapshotView(ctx); err == nil {
		status.ActiveHash = snap.Hash
		status.ActiveRevision = snap.Revision
		status.Sources = slices.Clone(snap.Sources)
		if status.Pending && status.PendingRevision != snap.Revision {
			status.PendingStale = true
			status.PendingPlanHash = ""
		}
	}
	return status
}
func (g *Gateway) prepare(ctx context.Context, path string, current *config.Snapshot) *assessment.Candidate {
	if path == "" {
		return assessment.PrepareConfig(ctx, g.source.Load(), current)
	}
	return assessment.Prepare(ctx, path, current)
}
func (g *Gateway) baseline(ctx context.Context) (*config.Snapshot, error) {
	s, err := g.Store.Snapshot(ctx, 0)
	if err == store.ErrEmpty {
		return nil, nil
	}
	return s, err
}
func (g *Gateway) Preview(ctx context.Context, path string) (assessment.Preview, error) {
	current, err := g.baseline(ctx)
	if err != nil {
		return assessment.Preview{}, err
	}
	candidate := g.prepare(ctx, path, current)
	preview := assessment.BuildPreview(candidate, current, g.Config, "active WAL snapshot")
	return preview, preview.ValidationError()
}
func (g *Gateway) Reload(ctx context.Context, path, expected string) (assessment.Preview, error) {
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
	return g.reloadLocked(ctx, path, expected)
}
func (g *Gateway) reloadLocked(ctx context.Context, path, expected string) (assessment.Preview, error) {
	if g.Config.Path != "" {
		abs, e := filepath.Abs(path)
		if e != nil || abs != g.Config.Path {
			return assessment.Preview{}, fmt.Errorf("reload path differs from the service configuration path")
		}
	}
	current, err := g.baseline(ctx)
	if err != nil {
		return assessment.Preview{}, err
	}
	candidate := g.prepare(ctx, path, current)
	g.storeWatched(candidate)
	preview := assessment.BuildPreview(candidate, current, g.Config, "active WAL snapshot")
	if expected != "" && expected != preview.PlanHash {
		return preview, fmt.Errorf("preview is stale; regenerate preview-config before reloading")
	}
	err = preview.ValidationError()
	if err == nil && len(preview.RestartRequired) > 0 {
		err = fmt.Errorf("bootstrap fields changed; restart required")
	}
	if err == nil {
		err = candidate.Merged.Unchanged()
	}
	if err == nil {
		revision := int64(0)
		if current != nil {
			revision = current.Revision
		}
		err = g.Store.ApplyExpected(ctx, candidate.Snapshot, revision)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	g.statusMu.Lock()
	g.configStatus.Path = g.Config.Path
	g.configStatus.Mode = g.Config.ReloadMode
	g.configStatus.LastAttempt = now
	g.configStatus.RestartRequired = preview.RestartRequired
	if err != nil {
		g.syncError.Store(true)
		g.configStatus.LastError = err.Error()
		g.configStatus.UsingLastValid = true
		g.configStatus.Diagnostics = preview.Report.Diagnostics
	} else {
		g.advanceCurrent(candidate.Snapshot)
		g.sender.Configure(*candidate.Snapshot.Dataway)
		if g.forwarder != nil {
			g.forwarder.Configure(candidate.Snapshot.ZabbixForward)
		}
		g.source.Store(candidate.Local)
		g.replicaSourceMismatch.Store(false)
		g.syncError.Store(false)
		g.configStatus.Pending = false
		g.configStatus.PendingRevision = 0
		g.configStatus.PendingStale = false
		g.configStatus.PendingPlanHash = ""
		g.configStatus.LastValidated = now
		g.configStatus.LastSuccess = now
		g.configStatus.LastError = ""
		g.configStatus.UsingLastValid = false
		g.configStatus.Diagnostics = nil
		g.configStatus.CandidateHash = candidate.Report.CandidateHash
	}
	g.statusMu.Unlock()
	return preview, err
}

type watchedFile struct {
	info    os.FileInfo
	digest  string
	checked time.Time
}

func (g *Gateway) storeWatched(candidate *assessment.Candidate) {
	if candidate == nil || candidate.Local == nil {
		return
	}
	watched := *candidate.Local
	if candidate.Merged != nil && len(candidate.Merged.Files) > 0 {
		merged := maps.Clone(watched.Files)
		if merged == nil {
			merged = make(map[string]string, len(candidate.Merged.Files))
		}
		maps.Copy(merged, candidate.Merged.Files)
		watched.Files = merged
	}
	g.watched.Store(&watched)
	if len(watched.Files) > 0 {
		fp := assessment.Hash(watched.Files)
		g.syncedFingerprint.Store(&fp)
	}
}

func (g *Gateway) fingerprint(cache map[string]watchedFile, now time.Time) string {
	c := g.watched.Load()
	if c == nil || c.Path == "" {
		return ""
	}
	paths := []string{c.Path}
	for p := range c.Files {
		if p != c.Path {
			paths = append(paths, p)
		}
	}
	files := map[string]string{}
	for _, p := range paths {
		info, statErr := os.Stat(p)
		old := cache[p]
		if statErr == nil && old.info != nil && sameCredentialFile(old.info, info) &&
			old.checked.Sub(info.ModTime()) >= credentialMtimeWindow && now.Sub(old.checked) < time.Minute {
			files[p] = old.digest
			continue
		}
		b, e := config.ReadSourceFile(p)
		if e != nil {
			files[p] = "unreadable"
			delete(cache, p)
			continue
		}
		h := sha256.Sum256(b)
		files[p] = hex.EncodeToString(h[:])
		if after, afterErr := os.Stat(p); statErr == nil && afterErr == nil && sameCredentialFile(info, after) {
			cache[p] = watchedFile{after, files[p], now}
		} else {
			delete(cache, p)
		}
	}
	for p := range cache {
		if _, current := files[p]; !current {
			delete(cache, p)
		}
	}
	return assessment.Hash(files)
}
func (g *Gateway) refresh(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	observed := assessment.Hash(g.source.Load().Files)
	files := make(map[string]watchedFile)
	interval := func() time.Duration {
		c := g.source.Load()
		if c == nil || c.API == nil {
			return 0
		}
		d, _ := config.Duration(c.API.Interval)
		if d < time.Second {
			d = time.Second
		}
		return d
	}
	period := interval()
	nextAPI := time.Now().Add(period)
	nextRetry := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if g.replicaSourceMismatch.Load() {
				continue
			}
			if synced := g.syncedFingerprint.Swap(nil); synced != nil && *synced != "" {
				observed = *synced
			}
			if configured := interval(); configured != period {
				period = configured
				nextAPI = now.Add(period)
			}
			fingerprint := g.fingerprint(files, now)
			localChanged := fingerprint != "" && fingerprint != observed
			retryFailed := g.syncError.Load() && !now.Before(nextRetry)
			if !localChanged && !retryFailed && (period == 0 || now.Before(nextAPI)) {
				continue
			}
			observed = fingerprint
			var err error
			if g.Config.ReloadMode == "manual" {
				_, err = g.Stage(ctx, g.Config.Path)
			} else {
				_, err = g.Reload(ctx, g.Config.Path, "")
			}
			if err != nil {
				slog.Warn("configuration refresh rejected; retaining last valid snapshot", "error", err)
			}
			period = interval()
			nextAPI = time.Now().Add(period)
			nextRetry = time.Now().Add(15 * time.Second)
		}
	}
}

// Stage validates changed sources for manual rollout without touching the WAL.
func (g *Gateway) Stage(ctx context.Context, path string) (assessment.Preview, error) {
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
	current, err := g.baseline(ctx)
	if err != nil {
		return assessment.Preview{}, err
	}
	candidate := g.prepare(ctx, path, current)
	g.storeWatched(candidate)
	preview := assessment.BuildPreview(candidate, current, g.Config, "active WAL snapshot")
	err = preview.ValidationError()
	if err == nil && len(preview.RestartRequired) > 0 {
		err = fmt.Errorf("bootstrap fields changed; restart required")
	}
	return g.recordStage(preview, err)
}
func (g *Gateway) recordStage(preview assessment.Preview, err error) (assessment.Preview, error) {
	g.statusMu.Lock()
	defer g.statusMu.Unlock()
	g.configStatus.Pending = !preview.NoChanges && (err != nil || (g.configStatus.CandidateHash != "" && preview.Report.CandidateHash != "" && preview.Report.CandidateHash != g.configStatus.CandidateHash) || preview.SourcesChanged || len(preview.Changes) > 0 || len(preview.RestartRequired) > 0)
	g.configStatus.PendingRevision = 0
	g.configStatus.PendingPlanHash = ""
	g.configStatus.PendingStale = false
	if g.configStatus.Pending {
		g.configStatus.PendingPlanHash = preview.PlanHash
		g.configStatus.PendingRevision = preview.Revision
	}
	g.configStatus.LastAttempt = time.Now().UTC().Format(time.RFC3339)
	g.configStatus.Diagnostics = preview.Report.Diagnostics
	g.configStatus.RestartRequired = preview.RestartRequired
	if err != nil {
		g.configStatus.LastError = err.Error()
		g.configStatus.UsingLastValid = true
		g.syncError.Store(true)
	} else {
		g.configStatus.LastValidated = time.Now().UTC().Format(time.RFC3339)
		g.configStatus.LastError = ""
		g.configStatus.UsingLastValid = false
		g.syncError.Store(false)
	}
	return preview, err
}
