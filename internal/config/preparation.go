package config

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

// Protect the dependency records also exposed by the legacy standalone methods.
// All I/O and expansion take place outside this lock.
var dependencyMu sync.Mutex

type configPass struct {
	*Config
	ctx          context.Context
	templates    map[string]*Template
	sourceIDs    []uint64
	secretNames  map[string]map[string]bool
	loggedMacros map[string]bool
	secrets      map[SecretReference]string
	failures     map[SecretReference]error
	client       *http.Client
	token        string
	vaultFailure error
	prototypes   map[[32]byte]validatedPrototype
	projection   *PreparedProjection
}

func newConfigPass(ctx context.Context, c *Config) *configPass {
	p := &configPass{Config: c, ctx: ctx, templates: make(map[string]*Template, len(c.Templates)), secretNames: make(map[string]map[string]bool), secrets: make(map[SecretReference]string), loggedMacros: make(map[string]bool)}
	for i := range c.Templates {
		t := &c.Templates[i]
		p.templates[t.Name] = t
		if id, err := strconv.ParseUint(t.SourceID, 10, 64); err == nil && id != 0 {
			p.sourceIDs = append(p.sourceIDs, id)
		}
	}
	slices.Sort(p.sourceIDs)
	return p
}

func (p *configPass) close() {
	if p.client != nil {
		p.client.CloseIdleConnections()
	}
}

// BeginPreparation returns a private configuration view for one sequential review.
// Its legacy ExpandHost and Compile calls share the caller's context, Vault client
// and cache. Call finish before publishing the view or starting another review.
func (c *Config) BeginPreparation(ctx context.Context) (*Config, func()) {
	dependencyMu.Lock()
	view := *c
	view.Files = maps.Clone(c.Files)
	view.ResolvedSecrets = nil
	dependencyMu.Unlock()
	p := newConfigPass(ctx, &view)
	view.pass = p
	return &view, func() { p.close(); view.pass = nil }
}

// Explicit context calls on a preparation view share its cache and honor both
// cancellation lifetimes. The view belongs to one sequential preparation.
func (c *Config) passFor(ctx context.Context) (*configPass, func()) {
	if c.pass == nil {
		p := newConfigPass(ctx, c)
		return p, p.close
	}
	p := c.pass
	prior := p.ctx
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(prior, cancel)
	if prior.Err() != nil {
		cancel()
	}
	p.ctx = call
	return p, func() {
		p.ctx = prior
		stop()
		cancel()
	}
}

// PreparedProjection is the result observed during a sequential configuration review.
type PreparedProjection struct {
	Current  *Snapshot
	Revision int64
	Hash     string
	Snapshot *Snapshot
	Impact   ProjectionImpact
}

// CaptureProjection lets a review retain the projection that its graph check
// computes. Call release before publishing the compiled snapshot.
func (c *Config) CaptureProjection() (*PreparedProjection, func(*Snapshot)) {
	projection := &PreparedProjection{}
	if c.pass == nil {
		return projection, func(*Snapshot) {}
	}
	c.pass.projection = projection
	return projection, func(s *Snapshot) {
		c.pass.projection = nil
		if s != nil {
			s.preparedProjection = nil
		}
	}
}
