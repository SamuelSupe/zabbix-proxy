package gateway

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"path/filepath"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/market"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

var ErrConsoleRestart = errors.New("console requested restart")

type Gateway struct {
	history dashboardHistory
	catalog *market.Catalog
	restart chan struct{}
	ops     operations

	Config                *config.Config
	Store                 *store.Store
	current               atomic.Pointer[config.Snapshot]
	syncError             atomic.Bool
	replicaSourceMismatch atomic.Bool
	source                atomic.Pointer[config.Config]
	watched               atomic.Pointer[config.Config]
	syncedFingerprint     atomic.Pointer[string]
	reloadMu              sync.Mutex
	statusMu              sync.RWMutex
	configStatus          ConfigurationStatus
	consoleMu             sync.Mutex
	consoleAuth           consoleAuthState
	sender                *dataway.Sender
	forwarder             *zabbixForwarder
	passiveLegacy         sync.Map
	legacyMu              sync.Mutex
	legacyEndpoints       map[string]bool
	hostsMu               sync.Mutex
	hosts                 atomic.Pointer[agentHosts]
	files                 credentialFiles
	tlsBuild              sync.Mutex
	directoryMu           sync.Mutex
	directory             *domainDirectory
	keyVersion            uint64
	tlsMu                 sync.Mutex
	tlsSnapshot           *config.Snapshot
	tlsRefresh            time.Time
	tlsCredGen            uint64
	agentTLS              native.TLSConfig
	agentDigests          map[string]string
}

func New(ctx context.Context, c *config.Config, s *store.Store) (*Gateway, error) {
	return newGateway(ctx, c, s, false)
}

func newGateway(ctx context.Context, c *config.Config, s *store.Store, replicated bool) (*Gateway, error) {
	if len(c.SecretMacros) != 0 && !s.Encrypted() {
		return nil, fmt.Errorf("external macro secrets require state encryption via %s", store.StateKeyEnvironment)
	}
	if c.Console.Enabled {
		if err := validateConsoleOrigin(c.Console.Origin); err != nil {
			return nil, err
		}
		if _, err := consoleKey(c.Console.TokenFile); err != nil {
			return nil, err
		}
	}
	g := &Gateway{Config: c, Store: s, sender: dataway.New(s, c.Dataway)}
	g.forwarder = newZabbixForwarder(g, c.ZabbixForward)
	g.source.Store(c)
	g.watched.Store(c)
	if replicated {
		old, err := s.Snapshot(ctx, 0)
		if err != nil && err != store.ErrEmpty {
			return nil, err
		}
		if old != nil && !replicaSourcesMatch(c, old) {
			if err := g.restoreSnapshot(old); err != nil {
				return nil, err
			}
			g.replicaSourceMismatch.Store(true)
			g.configStatus.Path, g.configStatus.Mode = c.Path, c.ReloadMode
			g.configStatus.UsingLastValid = true
			g.configStatus.LastError = "local configuration differs from replicated sources; review and explicitly publish before resuming automatic refresh"
			slog.Warn(g.configStatus.LastError)
			return g, nil
		}
		if old != nil && c.ReloadMode == "manual" {
			if err := g.restoreSnapshotClean(old); err != nil {
				return nil, err
			}
			g.configStatus.Path, g.configStatus.Mode = c.Path, c.ReloadMode
			if c.Path != "" {
				preview, err := g.Stage(ctx, c.Path)
				if err != nil {
					slog.Warn("manual configuration staging failed after primary resume; retaining replicated snapshot", "error", err)
				} else if !preview.SourcesChanged && len(preview.Changes) == 0 && len(preview.RestartRequired) == 0 {
					g.statusMu.Lock()
					g.configStatus.CandidateHash = preview.Report.CandidateHash
					g.configStatus.Pending = false
					g.configStatus.PendingPlanHash = ""
					g.configStatus.PendingRevision = 0
					g.statusMu.Unlock()
				}
			}
			return g, nil
		}
	}
	if e := g.reload(ctx); e != nil {
		old, err := s.Snapshot(ctx, 0)
		if err != nil {
			return nil, e
		}
		if err = g.restoreSnapshot(old); err != nil {
			return nil, err
		}
		slog.Warn("configuration refresh failed; using durable snapshot", "error", e)
	}
	return g, nil
}

func (g *Gateway) restoreSnapshot(snap *config.Snapshot) error {
	if err := g.restoreSnapshotClean(snap); err != nil {
		return err
	}
	g.syncError.Store(true)
	return nil
}

func (g *Gateway) restoreSnapshotClean(snap *config.Snapshot) error {
	if err := engine.Validate(snap); err != nil {
		return err
	}
	g.current.Store(snap)
	if snap.Dataway != nil {
		g.sender.Configure(*snap.Dataway)
	}
	if g.forwarder != nil {
		g.forwarder.Configure(snap.ZabbixForward)
	}
	return nil
}

func (g *Gateway) ForwardStatus() ForwardStatus {
	if g.forwarder == nil {
		return ForwardStatus{}
	}
	return g.forwarder.Status()
}

func (g *Gateway) advanceCurrent(snap *config.Snapshot) {
	if snap == nil {
		return
	}
	for {
		cur := g.current.Load()
		if cur != nil && cur.Revision >= snap.Revision {
			return
		}
		if g.current.CompareAndSwap(cur, snap) {
			return
		}
	}
}

func replicaSourcesMatch(c *config.Config, snap *config.Snapshot) bool {
	matched := false
	for _, src := range snap.Sources {
		if src.Kind == "local" || src.Kind == "import" {
			if src.Digest == "" || c.Files[src.Name] != src.Digest {
				return false
			}
			matched = matched || src.Kind == "local" && src.Name == c.Path
		}
	}
	return matched
}
func (g *Gateway) reload(ctx context.Context) error {
	_, err := g.Reload(ctx, g.Config.Path, "")
	return err
}
func (g *Gateway) Run(ctx context.Context) error {
	if err := g.Store.ResetRuntimeCaches(ctx); err != nil {
		return err
	}
	return g.run(ctx, true)
}

func (g *Gateway) run(ctx context.Context, acceptAgents bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer g.sender.CloseIdleConnections()
	settings, err := g.loadOperations()
	if err != nil {
		return err
	}
	g.ops.active = settings
	g.ops.standalone = acceptAgents
	g.ops.report.Store(settings.Report)
	g.ops.reportLogs.Store(acceptAgents && settings.ReportLogs)
	var listener net.Listener
	if acceptAgents {
		var err error
		listener, err = net.Listen("tcp", settings.Agent)
		if err != nil {
			return err
		}
		defer listener.Close()
	}
	admin, e := net.Listen("tcp", settings.Admin)
	if e != nil {
		return e
	}
	defer admin.Close()
	var stream net.Listener
	if settings.Stream != "" {
		stream, e = net.Listen("tcp", settings.Stream)
		if e != nil {
			return e
		}
		defer stream.Close()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		status, e := g.Store.Status(r.Context())
		if e != nil || status["inbox"]+status["outbox"]+status["failed"] >= int64(g.Config.MaxPending) {
			http.Error(w, "not ready", 503)
			return
		}
		w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		metrics, err := g.collectMetrics(r.Context())
		if err != nil {
			http.Error(w, "storage unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		for k, v := range metrics {
			kind := "gauge"
			if strings.HasSuffix(k, "_total") {
				kind = "counter"
			}
			fmt.Fprintf(w, "# TYPE zabbix_proxy_%s %s\nzabbix_proxy_%s %d\n", k, kind, k, v)
		}
	})
	if g.Config.Console.Enabled {
		g.catalog, err = market.New(filepath.Join(g.Config.StateDir, "template-market"))
		if err != nil {
			return err
		}
		if acceptAgents {
			g.restart = make(chan struct{}, 1)
		}
	}
	g.mountConsole(mux)
	var adminMu sync.Mutex
	var adminHandlers sync.WaitGroup
	adminClosing := false
	adminSlots := make(chan struct{}, settings.HTTPWorkers)
	server := &http.Server{
		ConnState:   g.ops.admin.connectionLimit(settings.HTTPWorkers),
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			adminMu.Lock()
			if adminClosing {
				adminMu.Unlock()
				http.Error(w, "shutting down", http.StatusServiceUnavailable)
				return
			}
			adminHandlers.Add(1)
			adminMu.Unlock()
			defer adminHandlers.Done()
			g.serveBounded(&g.ops.admin, adminSlots, mux, w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 60 * time.Second,
	}
	errs := make(chan error, 5)
	var wg sync.WaitGroup
	start := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := fn(); e != nil && ctx.Err() == nil {
				select {
				case errs <- e:
				default:
				}
			}
		}()
	}
	if g.catalog != nil {
		start(func() error { g.catalog.Run(ctx); return nil })
		start(func() error { g.sampleDashboard(ctx); return nil })
	}
	start(func() error { return server.Serve(admin) })
	if stream != nil {
		streamServer := &http.Server{ConnState: g.ops.stream.connectionLimit(settings.HTTPWorkers), BaseContext: func(net.Listener) context.Context { return ctx }, Handler: g.streamHandler(settings), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
		start(func() error { return streamServer.Serve(stream) })
		start(func() error {
			<-ctx.Done()
			deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			if err := streamServer.Shutdown(deadline); err != nil {
				streamServer.Close()
			}
			return nil
		})
	}
	start(func() error { g.reportMetrics(ctx); return nil })
	start(func() error { g.reportRuleObjects(ctx); return nil })
	eng := &engine.Engine{Store: g.Store}
	start(func() error { return eng.Run(ctx) })
	for _, cat := range []string{"metric", "logging", "keyevent", "object", "prometheus", "zabbix_server"} {
		cat := cat
		start(func() error { return g.sender.Run(ctx, cat) })
	}
	if g.forwarder != nil {
		start(func() error { return g.forwarder.Run(ctx) })
	}
	start(func() error { g.poll(ctx); return nil })
	start(func() error { g.refresh(ctx); return nil })
	var peers trapPeerCache
	if g.Config.SNMPTraps.Listen != "" || g.Config.SNMPTraps.File != "" {
		start(func() error { g.resolveTrapPeers(ctx, &peers); return nil })
	}
	if g.Config.SNMPTraps.Listen != "" {
		start(func() error { return g.receiveSNMPTraps(ctx, &peers) })
	}
	if g.Config.SNMPTraps.File != "" {
		start(func() error {
			for ctx.Err() == nil {
				if err := g.readSNMPTrapFile(ctx, &peers); err != nil && ctx.Err() == nil {
					if _, storageErr := g.Store.Status(ctx); storageErr != nil {
						return storageErr
					}
					slog.Error("SNMP trap file reader paused", "error", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(5 * time.Second):
				}
			}
			return nil
		})
	}
	start(func() error {
		hostsFirst := false
		calculate := time.NewTicker(time.Second)
		defer calculate.Stop()
		timer := time.NewTicker(30 * time.Second)
		defer timer.Stop()
		prune := time.NewTicker(time.Minute)
		defer prune.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-calculate.C:
				snap, err := g.Store.ActiveSnapshotView(ctx)
				if err != nil {
					return err
				}
				clock := time.Now().Unix()
				// Alternate priority so a saturated one-slot queue can serve both schedulers.
				for _, hostObjects := range []bool{hostsFirst, !hostsFirst} {
					if hostObjects {
						if err := g.Store.QueueHostObjects(ctx, snap, clock); err != nil {
							slog.Warn("host object scheduling deferred", "error", err)
						}
					} else if err := eng.Schedule(ctx, snap, clock); err != nil {
						slog.Warn("calculated scheduling deferred", "error", err)
					}
				}
				hostsFirst = !hostsFirst
			case <-timer.C:
				if err := g.Store.ExpireSNMPReceipts(ctx, time.Now().Unix()); err != nil {
					return err
				}
				snap, err := g.Store.ActiveSnapshotView(ctx)
				if err != nil {
					return err
				}
				if err := g.Store.QueueTimer(ctx, snap); err != nil {
					slog.Warn("timer enqueue deferred", "error", err)
				}
			case <-prune.C:
				if err := g.Store.Prune(ctx, g.current.Load()); err != nil {
					if store.IsTransientReadError(err) {
						continue
					}
					return err
				}
			}
		}
	})
	if listener != nil {
		slots := make(chan struct{}, settings.AgentWorkers)
		readers := make(chan struct{}, agentReaderLimit(settings.AgentWorkers))
		var frameBytes atomic.Int64
		start(func() error {
			var delay time.Duration
			for {
				conn, e := listener.Accept()
				if e != nil {
					if retryNetwork(ctx, e, &delay) {
						continue
					}
					return e
				}
				delay = 0
				g.ops.agent.total.Add(1)
				select {
				case readers <- struct{}{}:
					wg.Go(func() {
						g.ops.agent.active.Add(1)
						defer g.ops.agent.active.Add(-1)
						reading := true
						defer func() {
							if reading {
								<-readers
							} else {
								<-slots
							}
						}()
						g.handleAdmitted(ctx, conn.(*net.TCPConn), &frameBytes, func() bool {
							select {
							case slots <- struct{}{}:
								<-readers
								reading = false
								return true
							default:
								g.ops.agent.rejected.Add(1)
								return false
							}
						})
					})
				default:
					g.ops.agent.rejected.Add(1)
					conn.Close()
				}
			}
		})
	}
	var result error
	select {
	case <-ctx.Done():
	case <-g.restart:
		result = ErrConsoleRestart
	case result = <-errs:
	}
	cancel()
	adminMu.Lock()
	adminClosing = true
	adminMu.Unlock()
	if listener != nil {
		listener.Close()
	}
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	if err := server.Shutdown(shutdown); err != nil {
		_ = server.Close()
	}
	stop()
	adminHandlers.Wait()
	wg.Wait()
	return result
}

const (
	maxPSKFileBytes       = 4096
	agentFrameTimeout     = 10 * time.Second
	agentHandshakeTimeout = 3 * time.Second
	agentSmallFrame       = 64 << 10
)

func agentReaderLimit(workers int) int {
	// Readers hold sockets before the agent has authenticated or found a route.
	return max(32, 4*min(workers, 64))
}

func agentHandshakeDeadline(frameDeadline time.Time) time.Time {
	handshake := time.Now().Add(agentHandshakeTimeout)
	if frameDeadline.Before(handshake) {
		return frameDeadline
	}
	return handshake
}

func (g *Gateway) tlsConfig(snap *config.Snapshot) (native.TLSConfig, map[string]string) {
	state, digests, _ := g.tlsDirectory(snap)
	return state, digests
}

func (g *Gateway) tlsDirectory(snap *config.Snapshot) (native.TLSConfig, map[string]string, uint64) {
	g.tlsMu.Lock()
	if g.tlsSnapshot == snap && time.Now().Before(g.tlsRefresh) {
		defer g.tlsMu.Unlock()
		return g.agentTLS, g.agentDigests, g.keyVersion
	}
	g.tlsMu.Unlock()
	g.tlsBuild.Lock()
	defer g.tlsBuild.Unlock()
	g.tlsMu.Lock()
	if g.tlsSnapshot == snap && time.Now().Before(g.tlsRefresh) {
		defer g.tlsMu.Unlock()
		return g.agentTLS, g.agentDigests, g.keyVersion
	}
	sameSnap := g.tlsSnapshot == snap
	credGen := g.tlsCredGen
	g.tlsMu.Unlock()
	routes := g.hostsFor(snap).pskRoutes
	if sameSnap {
		seen := make(map[string]struct{}, len(routes))
		for _, r := range routes {
			if r.PSKFile != "" {
				if _, ok := seen[r.PSKFile]; !ok {
					seen[r.PSKFile] = struct{}{}
					_, _ = g.files.read(r.PSKFile, maxPSKFileBytes)
				}
			}
		}
		if g.files.gen.Load() == credGen {
			g.tlsMu.Lock()
			defer g.tlsMu.Unlock()
			g.tlsRefresh = time.Now().Add(time.Second)
			return g.agentTLS, g.agentDigests, g.keyVersion
		}
	}
	genBefore := g.files.gen.Load()
	tc, digests := agentTLSConfig(g.Config.TLS, routes, &g.files)
	g.tlsMu.Lock()
	defer g.tlsMu.Unlock()
	if !maps.Equal(g.agentDigests, digests) {
		g.keyVersion++
	}
	g.agentTLS, g.agentDigests = tc, digests
	g.tlsSnapshot, g.tlsRefresh, g.tlsCredGen = snap, time.Now().Add(time.Second), genBefore
	return tc, digests, g.keyVersion
}
func (g *Gateway) handle(ctx context.Context, tcp *net.TCPConn) {
	g.handleAdmitted(ctx, tcp, nil, func() bool { return true })
}

func (g *Gateway) handleAdmitted(parent context.Context, tcp *net.TCPConn, frameBytes *atomic.Int64, admit func() bool) {
	defer tcp.Close()
	deadline := time.Now().Add(agentFrameTimeout)
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { tcp.Close() })
	defer stop()
	tcp.SetDeadline(time.Now().Add(time.Second))
	var peerAddr netip.Addr
	if ta, ok := tcp.RemoteAddr().(*net.TCPAddr); ok {
		peerAddr = ta.AddrPort().Addr().Unmap()
	} else if addr, _, err := net.SplitHostPort(tcp.RemoteAddr().String()); err == nil {
		if parsed, err := netip.ParseAddr(addr); err == nil {
			peerAddr = parsed.Unmap()
		}
	}
	encrypted, e := native.IsTLS(tcp)
	if e != nil {
		return
	}
	var conn io.ReadWriteCloser = tcp
	var secure *native.Conn
	var proof string
	if encrypted {
		handshakeDeadline := agentHandshakeDeadline(deadline)
		snap, err := g.Store.ActiveSnapshotView(ctx)
		if err != nil {
			return
		}
		tc, digests := g.tlsConfig(snap)
		tc.Deadline = handshakeDeadline
		tc.Context = ctx
		secure, e = native.TLS(tcp, tc, true)
		if e != nil {
			return
		}
		defer secure.Close()
		conn = secure
		proof = digests[secure.Identity]
	}
	if err := tcp.SetDeadline(deadline); err != nil {
		return
	}
	b, releaseFrame, e := readAgentFrame(conn, g.Config.MaxFrame, frameBytes)
	if e != nil {
		return
	}
	var req wire.Request
	e = json.Unmarshal(b, &req)
	releaseFrame()
	if e != nil {
		return
	}
	if !admit() {
		agentFailure(conn, "agent ingress busy")
		return
	}
	snap, release, err := g.Store.AcquireSnapshot(ctx)
	if err != nil {
		return
	}
	defer release()
	g.advanceCurrent(snap)
	g.respondAgentAddr(ctx, conn, snap, req, secure, peerAddr, proof)
}

func readAgentFrame(conn io.Reader, maxFrame int, usage *atomic.Int64) ([]byte, func(), error) {
	if usage == nil {
		body, err := wire.Read(conn, maxFrame)
		return body, func() {}, err
	}
	var reserved, scratch int64
	body, err := wire.ReadAdmitted(conn, maxFrame, func(size int64) bool {
		// Joining a multi-chunk frame briefly holds both copies.
		if size > agentSmallFrame {
			scratch = size
		}
		if size > math.MaxInt64-scratch || !reserveBytes(usage, size+scratch, maxFrame) {
			return false
		}
		reserved = size + scratch
		return true
	})
	release := func() { usage.Add(-reserved) }
	if err != nil {
		release()
		return nil, func() {}, err
	}
	if scratch != 0 {
		usage.Add(-scratch)
		reserved -= scratch
	}
	return body, release, nil
}

func reserveBytes(usage *atomic.Int64, size int64, maxFrame int) bool {
	limit := max(64<<20, 4*int64(maxFrame))
	// Keep a lane for small requests even when bulk callers fill their budget.
	if size <= agentSmallFrame {
		limit += 1 << 20
	}
	for {
		used := usage.Load()
		if size < 0 || size > limit-used {
			return false
		}
		if usage.CompareAndSwap(used, used+size) {
			return true
		}
	}
}

func retryNetwork(ctx context.Context, err error, delay *time.Duration) bool {
	if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
		return false
	}
	*delay = min(time.Second, max(5*time.Millisecond, 2**delay))
	slog.Warn("listener I/O failed, retrying", "error", err, "delay", *delay)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(*delay):
		return true
	}
}

func agentRequestHost(req wire.Request) string {
	if req.Host == "" && len(req.Data) > 0 {
		return req.Data[0].Host
	}
	return req.Host
}

func makeZBXDFrame(payload string) []byte {
	frame := make([]byte, 13+len(payload))
	copy(frame[:4], "ZBXD")
	frame[4] = 1
	binary.LittleEndian.PutUint32(frame[5:9], uint32(len(payload)))
	copy(frame[13:], payload)
	return frame
}

var (
	zbxdSuccessFrame            = makeZBXDFrame(`{"response":"success"}`)
	zbxdUnauthorizedFrame       = makeZBXDFrame(`{"info":"host is not authorized","response":"failed"}`)
	zbxdStorageUnavailableFrame = makeZBXDFrame(`{"info":"durable storage unavailable","response":"failed"}`)
	zbxdUnsupportedFrame        = makeZBXDFrame(`{"info":"unsupported request","response":"failed"}`)
)

func (g *Gateway) respondAgent(ctx context.Context, conn io.Writer, snap *config.Snapshot, req wire.Request, secure *native.Conn, addr, pskProof string) {
	var peer netip.Addr
	if parsed, err := netip.ParseAddr(addr); err == nil {
		peer = parsed.Unmap()
	}
	g.respondAgentAddr(ctx, conn, snap, req, secure, peer, pskProof)
}

func (g *Gateway) respondAgentAddr(ctx context.Context, conn io.Writer, snap *config.Snapshot, req wire.Request, secure *native.Conn, peer netip.Addr, pskProof string) {
	host := agentRequestHost(req)
	entry := g.hostsFor(snap).byName[host]
	if entry == nil || !config.Active(entry.host.Enabled) || !entry.authorizedAddr(secure, peer) {
		_ = writeAllBytes(conn, zbxdUnauthorizedFrame)
		return
	}
	h := entry.host
	if secure != nil && secure.Identity != "" {
		digest, err := g.files.readDigest(h.PSKFile, maxPSKFileBytes)
		if err != nil || digest != pskProof {
			_ = writeAllBytes(conn, zbxdUnauthorizedFrame)
			return
		}
	}
	switch req.Request {
	case "active checks":
		if e := g.Store.Touch(ctx, host, "last_config"); e != nil {
			return
		}
		if req.Revision == snap.Revision && req.Revision != 0 {
			_ = writeAllBytes(conn, zbxdSuccessFrame)
			return
		}
		g.sendActiveChecks(ctx, conn, entry, snap.Revision, req)
	case "agent data":
		var ok, failed int
		var admitted []wire.Value
		var e error
		forward := g.forwarder != nil && g.forwarder.EnabledForHost(host)
		if forward {
			ok, failed, admitted, e = g.Store.AcceptAgentAdmitted(ctx, snap, host, req.Session, req.Data)
		} else {
			ok, failed, e = g.Store.AcceptAgent(ctx, snap, host, req.Session, req.Data)
		}
		if e != nil {
			_ = writeAllBytes(conn, zbxdStorageUnavailableFrame)
			return
		}
		var buf [192]byte
		payload := append(buf[:0], `{"info":"processed: `...)
		payload = strconv.AppendInt(payload, int64(ok), 10)
		payload = append(payload, `; failed: `...)
		payload = strconv.AppendInt(payload, int64(failed), 10)
		payload = append(payload, `; total: `...)
		payload = strconv.AppendInt(payload, int64(ok+failed), 10)
		payload = append(payload, `; seconds spent: 0.000001","response":"success"}`...)
		_ = wire.Write(conn, payload, false)
		if forward && len(admitted) > 0 {
			g.forwarder.EnqueueData(host, entry, admitted)
		}
	case "active check heartbeat":
		if e := g.Store.Heartbeat(ctx, host, req.Heartbeat); e != nil {
			return
		}
		_ = writeAllBytes(conn, zbxdSuccessFrame)
		if g.forwarder != nil && g.forwarder.EnabledForHost(host) {
			g.forwarder.EnqueueHeartbeat(host, req.Heartbeat)
		}
	default:
		_ = writeAllBytes(conn, zbxdUnsupportedFrame)
	}
}
func versionMajor(v string) int { n, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0]); return n }
func authorized(h *config.Host, c *native.Conn, addr string) bool {
	return (&agentHost{host: h, allowed: allowedPrefixes(h.Allowed)}).authorized(c, addr)
}
func (entry *agentHost) authorized(c *native.Conn, addr string) bool {
	var peer netip.Addr
	if parsed, err := netip.ParseAddr(addr); err == nil {
		peer = parsed.Unmap()
	}
	return entry.authorizedAddr(c, peer)
}
func (entry *agentHost) authorizedAddr(c *native.Conn, ip netip.Addr) bool {
	h := entry.host
	if c == nil {
		if !config.AgentAccepts(*h, "unencrypted") || !ip.IsValid() {
			return false
		}
		for _, p := range entry.allowed {
			if p.Contains(ip) {
				return true
			}
		}
		return false
	}
	mode := "cert"
	if c.Identity != "" {
		mode = "psk"
	}
	return config.AgentAccepts(*h, mode) && authorizedMode(h, c, "", mode)
}
func authorizedMode(h *config.Host, c *native.Conn, addr, mode string) bool {
	switch mode {
	case "psk":
		return c != nil && c.Identity == h.PSKIdentity
	case "cert":
		return c != nil && c.Identity == "" && c.Subject == h.Subject && (h.Issuer == "" || c.Issuer == h.Issuer)

	}
	return false
}
