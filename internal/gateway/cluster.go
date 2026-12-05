package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

type clusterConfig struct {
	Node           string                     `yaml:"node"`
	Listen         string                     `yaml:"listen"`
	InternalListen string                     `yaml:"internal_listen"`
	InternalTLS    config.TLS                 `yaml:"internal_tls"`
	AgentTLS       config.TLS                 `yaml:"agent_tls"`
	ProxyFrom      []string                   `yaml:"proxy_from"`
	Workers        int                        `yaml:"workers"`
	MaxFrame       int                        `yaml:"max_frame"`
	Nodes          map[string]string          `yaml:"nodes"`
	Domains        map[string]domainPlacement `yaml:"domains"`
}

type domainPlacement struct {
	Primary string `yaml:"primary"`
	Standby string `yaml:"standby"`
	Epoch   uint64 `yaml:"epoch"`
	Config  string `yaml:"config"`
}

type clusterDomain struct {
	handlers sync.RWMutex
	config   *config.Config
	store    atomic.Pointer[store.Store]
	active   atomic.Pointer[Gateway]
}

type clusterNode struct {
	config     clusterConfig
	proxies    []netip.Prefix
	clients       map[string]*http.Client
	walClients    map[string]*http.Client
	relaySlots    chan struct{}
	relayReserved map[string]chan struct{}
	frameBytes    atomic.Int64
	local      map[string]*clusterDomain
	agents     atomic.Pointer[agentDirectory]
	control    func(*Gateway, string) (func(), error)
}

var clusterName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func readCluster(path string) (clusterConfig, []netip.Prefix, error) {
	var c clusterConfig
	f, err := os.Open(path)
	if err != nil {
		return c, nil, err
	}
	defer f.Close()
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		return c, nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return c, nil, fmt.Errorf("cluster configuration must contain one YAML document")
	}
	if c.Listen == "" {
		c.Listen = ":10051"
	}
	if c.Workers == 0 {
		c.Workers = 64
	}
	if c.MaxFrame == 0 {
		c.MaxFrame = 16 << 20
	}
	if c.Nodes[c.Node] == "" || c.InternalListen == "" || len(c.Domains) == 0 ||
		c.Workers < 1 || c.Workers > 4096 || c.MaxFrame < 1 || c.MaxFrame > 64<<20 {
		return c, nil, fmt.Errorf("invalid cluster node, internal listener, domains or ingress limits")
	}
	addresses := map[string]bool{}
	for id, addr := range c.Nodes {
		u, err := url.Parse(addr)
		if err != nil || !clusterName.MatchString(id) || u.Scheme != "https" || u.Hostname() == "" ||
			u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || addresses[u.Host] {
			return c, nil, fmt.Errorf("invalid or duplicate HTTPS peer address for %s", id)
		}
		addresses[u.Host] = true
	}
	relative := func(v string) string {
		if v != "" && !filepath.IsAbs(v) {
			return filepath.Join(filepath.Dir(path), v)
		}
		return v
	}
	for _, t := range []*config.TLS{&c.InternalTLS, &c.AgentTLS} {
		t.CA, t.Cert, t.Key, t.CRL = relative(t.CA), relative(t.Cert), relative(t.Key), relative(t.CRL)
	}
	if c.InternalTLS.CA == "" || c.InternalTLS.Cert == "" || c.InternalTLS.Key == "" || c.InternalTLS.CRL != "" {
		return c, nil, fmt.Errorf("internal_tls requires ca, cert and key")
	}
	for id, d := range c.Domains {
		if !clusterName.MatchString(id) || d.Primary == d.Standby || c.Nodes[d.Primary] == "" ||
			c.Nodes[d.Standby] == "" || d.Epoch == 0 || d.Config == "" {
			return c, nil, fmt.Errorf("invalid placement for domain %s", id)
		}
		d.Config = relative(d.Config)
		c.Domains[id] = d
	}
	var proxies []netip.Prefix
	for _, raw := range c.ProxyFrom {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil || prefix.Bits() == 0 {
			return c, nil, fmt.Errorf("proxy_from must contain explicit trusted CIDRs")
		}
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		proxies = append(proxies, prefix)
	}
	return c, proxies, nil
}

// RunCluster serves an arbitrary ingress on every node. Only the configured
// primary starts a domain's existing engine, pollers, console and senders.
func RunCluster(parent context.Context, path string, control func(*Gateway, string) (func(), error)) error {
	cfg, proxies, err := readCluster(path)
	if err != nil {
		return err
	}
	pair, err := tls.LoadX509KeyPair(cfg.InternalTLS.Cert, cfg.InternalTLS.Key)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != cfg.Node {
		return fmt.Errorf("internal certificate must identify this node with exactly one DNS SAN")
	}
	ca, err := os.ReadFile(cfg.InternalTLS.CA)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return fmt.Errorf("invalid cluster CA")
	}
	c := &clusterNode{config: cfg, proxies: proxies, local: map[string]*clusterDomain{}, clients: map[string]*http.Client{}, control: control}
	c.walClients = make(map[string]*http.Client)
	c.relayReserved = make(map[string]chan struct{})
	localPrimaries := 0
	for _, d := range cfg.Domains {
		if cfg.Node == d.Primary {
			localPrimaries++
		}
	}
	if localPrimaries <= cfg.Workers {
		for id, d := range cfg.Domains {
			if cfg.Node == d.Primary {
				c.relayReserved[id] = make(chan struct{}, 1)
			}
		}
	}
	c.relaySlots = make(chan struct{}, cfg.Workers-len(c.relayReserved))
	for id := range cfg.Nodes {
		tc := &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, ServerName: id, MinVersion: tls.VersionTLS12}
		c.clients[id] = peerClient(tc)
		c.walClients[id] = peerClient(tc)
		defer c.clients[id].CloseIdleConnections()
		defer c.walClients[id].CloseIdleConnections()
	}
	for id, d := range cfg.Domains {
		if cfg.Node == d.Primary || cfg.Node == d.Standby {
			c.local[id] = &clusterDomain{}
		}
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	internal, err := net.Listen("tcp", cfg.InternalListen)
	if err != nil {
		return err
	}
	defer internal.Close()
	ingress, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer ingress.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /domains/{id}/wal", c.receiveWAL)
	mux.HandleFunc("GET /domains/{id}/agents", c.listAgents)
	mux.HandleFunc("POST /domains/{id}/agent", c.relayAgent)
	var handlers sync.RWMutex
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.RLock()
		defer handlers.RUnlock()
		if ctx.Err() != nil {
			http.Error(w, "shutting down", 503)
			return
		}
		mux.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 12 * time.Second,
		WriteTimeout: 12 * time.Second, IdleTimeout: time.Minute,
		BaseContext: func(net.Listener) context.Context { return ctx },
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: roots,
			ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}}
	errs := make(chan error, len(c.local)+2)
	var wg sync.WaitGroup
	wg.Go(func() { errs <- server.ServeTLS(internal, "", "") })
	wg.Go(func() { errs <- c.acceptAgents(ctx, ingress) })
	wg.Go(func() { c.refreshAgentRoutes(ctx) })
	domains, stopDomains := context.WithCancel(context.WithoutCancel(parent))
	var domainWG sync.WaitGroup
	for id, local := range c.local {
		domainWG.Go(func() {
			if err := c.runDomain(domains, id, local); err != nil {
				errs <- err
			}
		})
	}
	var result error
	select {
	case <-ctx.Done():
	case result = <-errs:
	}
	cancel()
	ingress.Close()
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	if err := server.Shutdown(shutdown); err != nil {
		server.Close()
	}
	stop()
	wg.Wait()
	handlers.Lock()
	stopDomains()
	handlers.Unlock()
	domainWG.Wait()
	return result
}

func peerClient(tc *tls.Config) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // Peers are reached directly, independent of HTTP_PROXY.
	tr.ForceAttemptHTTP2 = true
	tr.TLSClientConfig = tc.Clone()
	tr.DialContext = (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 15 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 3 * time.Second
	tr.IdleConnTimeout = 30 * time.Second
	tr.HTTP2 = &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 3 * time.Second}
	return &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c *clusterNode) runDomain(ctx context.Context, id string, local *clusterDomain) error {
	d := c.config.Domains[id]
	dc, err := config.Read(d.Config)
	if err != nil {
		return fmt.Errorf("load domain %s: %w", id, err)
	}
	options := store.ReplicaOptions{ReplicaAssignment: store.ReplicaAssignment{
		Domain: id, Epoch: d.Epoch, Primary: d.Primary, Standby: d.Standby,
	}, Node: c.config.Node}
	if c.config.Node == d.Primary {
		options.Send = func(ctx context.Context, body []byte) error {
			ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.Nodes[d.Standby]+"/domains/"+id+"/wal", bytes.NewReader(body))
			if err != nil {
				return err
			}
			resp, err := c.walClients[d.Standby].Do(req)
			if err != nil {
				return err
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				return fmt.Errorf("standby %s rejected WAL (%d)", d.Standby, resp.StatusCode)
			}
			return nil
		}
	}
	st, err := store.OpenReplicated(dc.StateDir, dc.MaxPending, options)
	if err != nil {
		return fmt.Errorf("open domain %s: %w", id, err)
	}
	defer st.Close()
	local.config = dc
	local.store.Store(st)
	defer local.store.Store(nil)
	if c.config.Node == d.Primary {
		return c.runPrimary(ctx, id, local, st)
	}
	<-ctx.Done()
	return nil
}

func (c *clusterNode) runPrimary(ctx context.Context, id string, local *clusterDomain, st *store.Store) error {
	// A replication interruption restarts the workers, but Zabbix resets the
	// preprocessing baseline only when the primary process starts.
	initialized := false
	for ctx.Err() == nil {
		err := st.ResumeReplication(ctx)
		if err == nil {
			var g *Gateway
			g, err = newGateway(ctx, local.config, st, true)
			if err == nil && !initialized {
				err = st.ResetRuntimeCaches(ctx)
				initialized = err == nil
			}
			if err == nil {
				var stop func()
				stop, err = c.control(g, local.config.StateDir)
				if err == nil {
					local.active.Store(g)
					err = g.run(ctx, false)
					local.handlers.Lock()
					local.active.Store(nil)
					local.handlers.Unlock()
					stop()
					if src := g.source.Load(); src != nil {
						local.config = src
					}
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			if !errors.Is(err, store.ErrReplicaUnavailable) && !store.IsTransientReadError(err) {
				return fmt.Errorf("domain %s primary failed: %w", id, err)
			}
			slog.Warn("domain primary unavailable", "domain", id, "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (c *clusterNode) peer(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		return ""
	}
	names := r.TLS.VerifiedChains[0][0].DNSNames
	if len(names) == 1 && c.config.Nodes[names[0]] != "" {
		return names[0]
	}
	return ""
}

func (c *clusterNode) receiveWAL(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, local := c.config.Domains[id], c.local[id]
	if local == nil || c.config.Node != d.Standby || c.peer(r) != d.Primary {
		http.Error(w, "replica source is not authorized", http.StatusForbidden)
		return
	}
	st := local.store.Load()
	if st == nil {
		http.Error(w, "domain standby opening", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, store.MaxReplicaRecord))
	if err != nil {
		http.Error(w, "invalid replica record", http.StatusBadRequest)
		return
	}
	if err := st.ApplyReplica(r.Context(), d.Primary, body); err != nil {
		slog.Warn("WAL replica rejected transaction", "domain", id, "error", err)
		http.Error(w, "replica cannot apply transaction", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *clusterNode) primary(id string) *Gateway {
	if d := c.local[id]; d != nil && c.config.Domains[id].Primary == c.config.Node {
		return d.active.Load()
	}
	return nil
}

func (c *clusterNode) listAgents(w http.ResponseWriter, r *http.Request) {
	if c.peer(r) == "" {
		http.Error(w, "unknown peer", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	g := c.primary(id)
	if g == nil {
		http.Error(w, "domain primary unavailable", http.StatusServiceUnavailable)
		return
	}
	directory, err := c.domainAgents(r.Context(), g, id, false)
	if err != nil {
		http.Error(w, "domain directory unavailable", http.StatusServiceUnavailable)
		return
	}
	digest := directory.etag
	w.Header().Set("ETag", digest)
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Header.Get("If-None-Match") == digest {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(directory.body)
}

type domainDirectory struct {
	revision   int64
	keyVersion uint64
	routes     []agentRoute
	body       []byte
	etag       string
}

func (c *clusterNode) domainAgents(ctx context.Context, g *Gateway, id string, refreshKeys bool) (*domainDirectory, error) {
	snap, err := g.Store.ActiveSnapshotView(ctx)
	if err != nil {
		return nil, err
	}
	// The local route-sync worker refreshes file-backed keys every second.
	// Peer GETs can reuse the bytes it published for this revision.
	if !refreshKeys {
		g.directoryMu.Lock()
		d := g.directory
		g.directoryMu.Unlock()
		if d != nil && d.revision >= snap.Revision {
			return d, nil
		}
	}
	tls, _, version := g.tlsDirectory(snap)
	g.directoryMu.Lock()
	defer g.directoryMu.Unlock()
	if d := g.directory; d != nil && (d.revision > snap.Revision || d.revision == snap.Revision && d.keyVersion >= version) {
		return d, nil
	}
	routes := make([]agentRoute, 0, len(snap.Hosts))
	for _, h := range snap.Hosts {
		if !config.Active(h.Enabled) || len(h.Allowed) == 0 && !config.AgentAccepts(h, "psk") && !config.AgentAccepts(h, "cert") {
			continue
		}
		route := agentRoute{Host: h.Name, Domain: id}
		if config.AgentAccepts(h, "psk") {
			route.PSKIdentity, route.PSKHex = h.PSKIdentity, tls.ServerKeys[h.PSKIdentity]
		}
		routes = append(routes, route)
	}
	body, err := json.Marshal(routes)
	if err != nil || len(body) > 16<<20 {
		return nil, fmt.Errorf("domain directory exceeds limit")
	}
	g.directory = &domainDirectory{snap.Revision, version, routes, body, fmt.Sprintf("\"%x\"", sha256.Sum256(body))}
	return g.directory, nil
}

func (c *clusterNode) refreshAgentRoutes(ctx context.Context) {
	type update struct {
		id     string
		routes []agentRoute
	}
	updates := make(chan update, len(c.config.Domains))
	var workers sync.WaitGroup
	defer workers.Wait()
	for id, placement := range c.config.Domains {
		workers.Go(func() {
			var previous []agentRoute
			var etag string
			first := true
			for ctx.Err() == nil {
				routes, unchanged, err := c.fetchAgentRoutes(ctx, id, placement, &etag)
				if err == nil && !unchanged && (first || !slices.Equal(previous, routes)) {
					select {
					case updates <- update{id, routes}:
					case <-ctx.Done():
						return
					}
					previous, first = routes, false
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		})
	}
	known := map[string][]agentRoute{}
	grace := time.NewTimer(1500 * time.Millisecond)
	defer grace.Stop()
	waiting := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-grace.C:
			if !waiting {
				continue
			}
			waiting = false
		case u := <-updates:
			known[u.id] = u.routes
		}
		if len(known) == 0 || waiting && len(known) < len(c.config.Domains) {
			continue
		}
		waiting = false
		routes := mergeAgentRoutes(known)
		tlsConfig, digests := agentTLSConfig(c.config.AgentTLS, routes, nil)
		c.agents.Store(&agentDirectory{routes: routes, tls: tlsConfig, pskDigests: digests})
	}
}

func mergeAgentRoutes(known map[string][]agentRoute) map[string]agentRoute {
	routes := map[string]agentRoute{}
	for _, group := range known {
		for _, h := range group {
			if _, exists := routes[h.Host]; exists {
				// Technical names must have a unique domain across the LB.
				routes[h.Host] = agentRoute{}
			} else {
				routes[h.Host] = h
			}
		}
	}
	return routes
}

func (c *clusterNode) fetchAgentRoutes(ctx context.Context, id string, placement domainPlacement, etag *string) ([]agentRoute, bool, error) {
	if c.config.Node != placement.Primary {
		return c.remoteAgents(ctx, id, placement, etag)
	}
	if g := c.primary(id); g != nil {
		d, err := c.domainAgents(ctx, g, id, true)
		if err != nil {
			return nil, false, err
		}
		unchanged := *etag == d.etag
		*etag = d.etag
		return d.routes, unchanged, nil
	}
	return nil, false, fmt.Errorf("local domain not ready")
}

func (c *clusterNode) remoteAgents(ctx context.Context, id string, d domainPlacement, etag *string) ([]agentRoute, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.config.Nodes[d.Primary]+"/domains/"+id+"/agents", nil)
	if err != nil {
		return nil, false, err
	}
	if *etag != "" {
		req.Header.Set("If-None-Match", *etag)
	}
	resp, err := c.clients[d.Primary].Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && *etag != "" {
		return nil, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("domain directory unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if err != nil || len(raw) > 16<<20 {
		return nil, false, fmt.Errorf("domain directory unavailable or exceeds limit")
	}
	var routes []agentRoute
	if err := json.Unmarshal(raw, &routes); err != nil {
		return nil, false, err
	}
	for i := range routes {
		routes[i].Domain = id
	}
	*etag = resp.Header.Get("ETag")
	return routes, false, nil
}
