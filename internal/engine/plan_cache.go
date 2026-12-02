package engine

import (
	"context"
	"fmt"
	"slices"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
)

type compiledVersion struct {
	revision int64
	hash     string
	plan     *executionPlan
	snapshot *config.Snapshot
	jsKeys   []string
}

// The front of the small fixed cache is the most recently used revision.
func (e *Engine) cached(revision int64, hash string, private bool) (compiledVersion, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, v := range e.versions {
		if v.plan != nil && v.revision == revision && ((!private && v.hash == hash) || (private && v.snapshot != nil)) {
			copy(e.versions[1:i+1], e.versions[:i])
			e.versions[0] = v
			return v, true
		}
	}
	return compiledVersion{}, false
}
func (e *Engine) compiled(s *config.Snapshot) (*executionPlan, error) {
	if v, ok := e.cached(s.Revision, s.Hash, false); ok {
		return v.plan, nil
	}
	v, err := e.buildVersion(s, false)
	return v.plan, err
}
func (e *Engine) buildVersion(s *config.Snapshot, private bool) (compiledVersion, error) {
	p, err := buildPlan(s)
	if err != nil {
		return compiledVersion{}, err
	}
	v := compiledVersion{revision: s.Revision, hash: s.Hash, plan: p}
	if private {
		v.snapshot = s
	}
	for _, h := range s.Hosts {
		for _, it := range h.Items {
			for index, step := range it.Preprocessing {
				if step.Type == "JAVASCRIPT" {
					v.jsKeys = append(v.jsKeys, fmt.Sprintf("%d:%d", it.ID, index))
				}
			}
		}
	}
	// Publish and prune in insertion order even when independent builds overlap.
	e.publishMu.Lock()
	defer e.publishMu.Unlock()
	if prior, ok := e.cached(s.Revision, s.Hash, private); ok {
		return prior, nil
	}
	e.mu.Lock()
	last := len(e.versions) - 1
	for i, old := range e.versions {
		if old.revision == v.revision && old.hash == v.hash {
			last = i
			break
		}
	}
	copy(e.versions[1:last+1], e.versions[:last])
	e.versions[0] = v
	versions, workers := e.versions, e.javascript
	e.mu.Unlock()
	if workers != [4]*native.JavaScriptRuntime{} {
		var keys []string
		for _, cached := range versions {
			keys = append(keys, cached.jsKeys...)
		}
		slices.Sort(keys)
		keys = slices.Compact(keys)
		for _, worker := range workers {
			if worker != nil {
				worker.Prune(keys)
			}
		}
	}
	return v, nil
}
func (e *Engine) processingPlan(ctx context.Context, revision int64) (*config.Snapshot, *executionPlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if v, ok := e.cached(revision, "", true); ok {
		return v.snapshot, v.plan, nil
	}
	s, err := e.Store.Snapshot(ctx, revision)
	if err != nil {
		return nil, nil, err
	}
	v, err := e.buildVersion(s, true)
	return v.snapshot, v.plan, err
}
