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
func (e *Engine) cached(revision int64, hash string, private bool, attach *config.Snapshot) (compiledVersion, bool) {
	if hot := e.hotVersion.Load(); hot != nil && hot.plan != nil && hot.revision == revision &&
		((!private && hot.hash == hash) || (private && hot.snapshot != nil)) {
		if hot.snapshot != nil || attach == nil {
			return *hot, true
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, v := range e.versions {
		if v.plan != nil && v.revision == revision && ((!private && v.hash == hash) || (private && v.snapshot != nil)) {
			if v.snapshot == nil && attach != nil {
				v.snapshot = attach
			}
			copy(e.versions[1:i+1], e.versions[:i])
			e.versions[0] = v
			hotCopy := v
			e.hotVersion.Store(&hotCopy)
			return v, true
		}
	}
	return compiledVersion{}, false
}
func (e *Engine) compiled(s *config.Snapshot) (*executionPlan, error) {
	if v, ok := e.cached(s.Revision, s.Hash, false, nil); ok {
		return v.plan, nil
	}
	e.publishMu.Lock()
	defer e.publishMu.Unlock()
	v, err := e.buildVersion(s, nil)
	return v.plan, err
}

// The caller holds publishMu through the cache recheck, build and publication.
func (e *Engine) buildVersion(s, detached *config.Snapshot) (compiledVersion, error) {
	if v, ok := e.cached(s.Revision, s.Hash, false, detached); ok {
		return v, nil
	}
	if detached == nil {
		// Schedule can receive a caller-owned snapshot. A reused plan must keep
		// its nested pointers isolated from later edits to that snapshot.
		var err error
		s, _, err = config.ProjectConfiguration(nil, s)
		if err != nil {
			return compiledVersion{}, err
		}
	}
	p, err := buildPlan(s)
	if err != nil {
		return compiledVersion{}, err
	}
	v := compiledVersion{revision: s.Revision, hash: s.Hash, plan: p, snapshot: detached}
	for _, h := range s.Hosts {
		for _, it := range h.Items {
			for index, step := range it.Preprocessing {
				if step.Type == "JAVASCRIPT" {
					v.jsKeys = append(v.jsKeys, fmt.Sprintf("%d:%d", it.ID, index))
				}
			}
		}
	}
	e.mu.Lock()
	copy(e.versions[1:], e.versions[:len(e.versions)-1])
	e.versions[0] = v
	hotCopy := v
	e.hotVersion.Store(&hotCopy)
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
	if v, ok := e.cached(revision, "", true, nil); ok {
		return v.snapshot, v.plan, nil
	}
	e.publishMu.Lock()
	defer e.publishMu.Unlock()
	if v, ok := e.cached(revision, "", true, nil); ok {
		return v.snapshot, v.plan, nil
	}
	s, err := e.Store.Snapshot(ctx, revision)
	if err != nil {
		return nil, nil, err
	}
	v, err := e.buildVersion(s, s)
	return v.snapshot, v.plan, err
}
