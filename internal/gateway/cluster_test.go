package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"zabbix-proxy/internal/store"

	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
)

func TestAgentRoutesPublishWhileAnotherDomainIsStalled(t *testing.T) {
	stalled, released := make(chan struct{}), make(chan struct{})
	var slowRequests, fastRequests atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch slowRequests.Add(1) {
		case 1:
			json.NewEncoder(w).Encode([]agentRoute{{Host: "slow-host"}})
		case 2:
			close(stalled)
			<-r.Context().Done()
			close(released)
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := "old-host"
		if fastRequests.Add(1) > 1 {
			select {
			case <-stalled:
				host = "new-host"
			case <-r.Context().Done():
				return
			}
		}
		json.NewEncoder(w).Encode([]agentRoute{{Host: host}})
	}))
	defer fast.Close()
	c := clusterNode{
		config: clusterConfig{Node: "ingress", Nodes: map[string]string{"a": slow.URL, "b": fast.URL},
			Domains: map[string]domainPlacement{"slow": {Primary: "a"}, "fast": {Primary: "b"}}},
		clients: map[string]*http.Client{"a": slow.Client(), "b": fast.Client()},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); c.refreshAgentRoutes(ctx) }()
	defer func() { cancel(); <-done }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-released:
			t.Fatal("healthy route waited for the stalled domain's request to finish")
		case <-ctx.Done():
			t.Fatal("timed out waiting for updated route")
		case <-ticker.C:
			directory := c.agents.Load()
			if directory == nil || directory.routes["new-host"].Domain != "fast" {
				continue
			}
			if directory.routes["old-host"].Domain != "" || directory.routes["slow-host"].Domain != "slow" {
				t.Fatal("directory did not retain the stalled domain and replace the updated one")
			}
			return
		}
	}
}

func TestPartialStartupDirectoryReconcilesLateConflicts(t *testing.T) {
	var recovered atomic.Bool
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/domains/healthy/agents":
			json.NewEncoder(w).Encode([]agentRoute{{Host: "healthy"}, {Host: "shared"}})
		default:
			if !recovered.Load() {
				http.Error(w, "opening", 503)
				return
			}
			json.NewEncoder(w).Encode([]agentRoute{{Host: "recovered"}, {Host: "shared"}})
		}
	}))
	defer backend.Close()
	c := clusterNode{config: clusterConfig{Node: "ingress", Nodes: map[string]string{"peer": backend.URL}, Domains: map[string]domainPlacement{"healthy": {Primary: "peer"}, "late": {Primary: "peer"}}}, clients: map[string]*http.Client{"peer": backend.Client()}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); c.refreshAgentRoutes(ctx) }()
	defer func() { cancel(); <-done }()
	waitConfiguration(t, func() bool { d := c.agents.Load(); return d != nil && d.routes["healthy"].Domain == "healthy" })
	recovered.Store(true)
	waitConfiguration(t, func() bool {
		d := c.agents.Load()
		return d.routes["recovered"].Domain == "late" && d.routes["shared"].Domain == "" && d.routes["healthy"].Domain == "healthy"
	})
}

func peerRequest(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.SetPathValue("id", "test")
	r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{DNSNames: []string{"peer"}}}}}
	return r
}

func TestRelayAdmissionAndReleaseBeforeResponse(t *testing.T) {
	c := clusterNode{config: clusterConfig{Node: "self", Nodes: map[string]string{"peer": "peer"}, Domains: map[string]domainPlacement{"test": {Primary: "self", Epoch: 1}}, MaxFrame: 1 << 20}, local: map[string]*clusterDomain{"test": {}}, relaySlots: make(chan struct{}, 1)}
	c.local["test"].active.Store(&Gateway{Config: &config.Config{MaxFrame: 1024}})
	const message = `{"Epoch":1,"IP":"invalid","Request":{"request":"active checks"}}`
	c.relaySlots <- struct{}{}
	check := func(want int) {
		t.Helper()
		r := peerRequest("POST", "/domains/test/agent", strings.NewReader(message))
		w := httptest.NewRecorder()
		c.relayAgent(w, r)
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
	}
	check(http.StatusServiceUnavailable)
	<-c.relaySlots
	c.frameBytes.Store(65 << 20)
	check(http.StatusServiceUnavailable)
	if c.frameBytes.Load() != 65<<20 {
		t.Fatal("rejected body changed reservations")
	}
	c.frameBytes.Store(0)
	check(http.StatusOK)
	if len(c.relaySlots) != 0 || c.frameBytes.Load() != 0 {
		t.Fatal("relay admission not released")
	}

	received := make(chan struct{})
	finish := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var proof agentRelay
		if err := json.NewDecoder(r.Body).Decode(&proof); err != nil || proof.Epoch != 1 || string(proof.Request) != `{"host":"example"}` {
			t.Errorf("relay envelope changed: %+v %v", proof, err)
		}
		close(received)
		<-finish
	}))
	defer server.Close()
	c.clients = map[string]*http.Client{"peer": server.Client()}
	c.config.Nodes["peer"] = server.URL
	released := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		resp, err := c.forwardAgent(t.Context(), "peer", "test", agentRelay{Epoch: 1}, []byte(`{"host":"example"}`), func() { close(released) })
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	defer func() {
		close(finish)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not receive request")
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("frame held while peer delayed response")
	}
}

func TestPeerTransportsUseIndependentConnections(t *testing.T) {
	var conns sync.Map
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { conns.Store(r.RemoteAddr, true); w.WriteHeader(204) }))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tc := &tls.Config{RootCAs: pool}
	for _, client := range []*http.Client{peerClient(tc), peerClient(tc)} {
		defer client.CloseIdleConnections()
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.ProtoMajor != 2 {
			t.Fatal(resp.Proto)
		}
		tr := client.Transport.(*http.Transport)
		if tr.HTTP2.SendPingTimeout != 5*time.Second || tr.HTTP2.PingTimeout != 3*time.Second {
			t.Fatal("missing HTTP/2 health checks")
		}
	}
	count := 0
	conns.Range(func(any, any) bool { count++; return true })
	if count != 2 {
		t.Fatal("peer clients shared one connection")
	}
}

func TestAgentDirectoryETagFollowsPSKAndSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.psk")
	write := func(key string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(strings.Repeat("12", 16))
	db, err := store.Open(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := config.Host{Name: "device", PSKIdentity: "fixture", PSKFile: path, Transport: "psk"}
	if err := db.Apply(t.Context(), &config.Snapshot{Hash: "first", Hosts: []config.Host{h}}); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: &config.Config{}, Store: db}
	c := clusterNode{config: clusterConfig{Node: "self", Nodes: map[string]string{"peer": "peer"}, Domains: map[string]domainPlacement{"test": {Primary: "self"}}}, local: map[string]*clusterDomain{"test": {}}}
	c.local["test"].active.Store(g)
	get := func(tag string, code int) string {
		t.Helper()
		r := peerRequest("GET", "/domains/test/agents", nil)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		c.listAgents(w, r)
		if w.Code != code || w.Code == 304 && w.Body.Len() != 0 {
			t.Fatalf("unexpected directory response HTTP %d", w.Code)
		}
		return w.Header().Get("ETag")
	}
	tag := get("", 200)
	if tag == "" || get(tag, 304) != tag {
		t.Fatal("missing stable directory ETag")
	}
	write(strings.Repeat("34", 24))
	g.tlsRefresh = time.Time{}
	if _, err := c.domainAgents(t.Context(), g, "test", true); err != nil {
		t.Fatal(err)
	}
	rotated := get(tag, 200)
	if rotated == tag {
		t.Fatal("key rotation did not invalidate ETag")
	}
	h.Name = "renamed"
	if err := db.Apply(t.Context(), &config.Snapshot{Hash: "second", Hosts: []config.Host{h}}); err != nil {
		t.Fatal(err)
	}
	if get(rotated, 200) == rotated {
		t.Fatal("revision change retained stale agent list")
	}
}

type transientListener struct {
	net.Listener
	calls int
}

func (l *transientListener) Accept() (net.Conn, error) {
	l.calls++
	if l.calls == 1 {
		return nil, syscall.EMFILE
	}
	return nil, net.ErrClosed
}
func TestAcceptAgentsRetriesTransientErrorAndStopsOnClose(t *testing.T) {
	c := clusterNode{config: clusterConfig{Workers: 1}}
	ln := &transientListener{}
	if err := c.acceptAgents(t.Context(), ln); !errors.Is(err, net.ErrClosed) || ln.calls != 2 {
		t.Fatal("unexpected accept termination", ln.calls, err)
	}
}

func TestDomainAgentDirectoryRejectsOlderPublication(t *testing.T) {
	db, err := store.Open(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Apply(t.Context(), &config.Snapshot{Hash: "older", Hosts: []config.Host{{Name: "h", Allowed: []string{"127.0.0.1"}}}}); err != nil {
		t.Fatal(err)
	}
	view, err := db.ActiveSnapshotView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: &config.Config{}, Store: db}
	c := &clusterNode{}
	for _, tc := range []struct {
		name string
		dir  *domainDirectory
	}{
		{"older revision", &domainDirectory{revision: view.Revision + 1, keyVersion: 1, etag: "newer-revision"}},
		{"older key version", &domainDirectory{revision: view.Revision, keyVersion: 2, etag: "rotated-key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.directory = tc.dir
			g.tlsSnapshot, g.tlsRefresh, g.keyVersion = view, time.Now().Add(time.Minute), 1
			var calls sync.WaitGroup
			for i := range 12 {
				calls.Go(func() {
					got, err := c.domainAgents(t.Context(), g, "test", i%2 == 0)
					if err != nil || got != tc.dir {
						t.Errorf("stale work replaced the published directory: %v %v", got, err)
					}
				})
			}
			calls.Wait()
		})
	}
}
