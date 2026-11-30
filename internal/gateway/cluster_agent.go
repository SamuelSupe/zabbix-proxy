package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/wire"
)

type agentRoute struct {
	Host, Domain string
	PSKIdentity  string `json:",omitempty"`
	PSKHex       string `json:",omitempty"`
	PSKFile      string `json:"-"`
}

type agentDirectory struct {
	routes     map[string]agentRoute
	tls        native.TLSConfig
	pskDigests map[string]string
}

type agentRelay struct {
	Epoch                     uint64
	FrameBytes                int `json:",omitempty"`
	IP, Transport             string
	Identity, Subject, Issuer string
	PSKDigest                 string
	Request                   json.RawMessage
}

type agentIngress struct {
	reading    chan struct{}
	shared     chan struct{}
	reserved   map[string]chan struct{}
	frameBytes atomic.Int64
}

func (a *agentIngress) dispatch(domain string) chan struct{} {
	reserved := a.reserved[domain]
	select {
	case reserved <- struct{}{}:
		return reserved
	default:
	}
	select {
	case a.shared <- struct{}{}:
		return a.shared
	default:
		return nil
	}
}

func pskDigest(key string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(key))))
	return hex.EncodeToString(sum[:])
}

func (c *clusterNode) acceptAgents(ctx context.Context, ln net.Listener) error {
	admission := agentIngress{reading: make(chan struct{}, max(32, 4*c.config.Workers)), reserved: map[string]chan struct{}{}}
	// A routed request can wait on a remote primary. Keep that wait out of
	// the reader pool and leave one dispatch slot for each other domain.
	if len(c.config.Domains) <= c.config.Workers {
		for id := range c.config.Domains {
			admission.reserved[id] = make(chan struct{}, 1)
		}
	}
	admission.shared = make(chan struct{}, c.config.Workers-len(admission.reserved))
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		select {
		case admission.reading <- struct{}{}:
			wg.Go(func() { c.acceptAgent(ctx, conn.(*net.TCPConn), &admission) })
		default:
			conn.Close()
		}
	}
}

func (c *clusterNode) agentSource(tcp *net.TCPConn) (string, error) {
	addr := tcp.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	if len(c.proxies) == 0 {
		return addr.String(), nil
	}
	for _, p := range c.proxies {
		if p.Contains(addr) {
			return readProxySource(tcp)
		}
	}
	return "", fmt.Errorf("untrusted load balancer address")
}

// Read exactly the header so OpenSSL can read the following ClientHello from
// the original socket. This listener requires a trusted PROXY v1 sender.
func readProxySource(r io.Reader) (string, error) {
	var line [107]byte
	for i := range line {
		if _, err := io.ReadFull(r, line[i:i+1]); err != nil {
			return "", err
		}
		if line[i] != '\n' {
			continue
		}
		if i == 0 || line[i-1] != '\r' {
			break
		}
		parts := strings.Split(string(line[:i-1]), " ")
		if len(parts) != 6 || parts[0] != "PROXY" || parts[1] != "TCP4" && parts[1] != "TCP6" {
			break
		}
		src, srcErr := netip.ParseAddr(parts[2])
		dst, dstErr := netip.ParseAddr(parts[3])
		_, sportErr := strconv.ParseUint(parts[4], 10, 16)
		_, dportErr := strconv.ParseUint(parts[5], 10, 16)
		ipv4 := parts[1] == "TCP4"
		if srcErr == nil && dstErr == nil && sportErr == nil && dportErr == nil &&
			src.Is4() == ipv4 && dst.Is4() == ipv4 && src.Zone() == "" && dst.Zone() == "" {
			return src.Unmap().String(), nil
		}
		break
	}
	return "", fmt.Errorf("invalid PROXY v1 TCP header")
}

func agentTLSConfig(t config.TLS, routes map[string]agentRoute) (native.TLSConfig, map[string]string) {
	tc := native.TLSConfig{CA: t.CA, CRL: t.CRL, Cert: t.Cert, Key: t.Key}
	keys := map[string]string{}
	files := map[string]string{}
	conflicts := map[string]bool{}
	for _, r := range routes {
		if r.PSKIdentity == "" || strings.IndexByte(r.PSKIdentity, 0) >= 0 {
			continue
		}
		key := r.PSKHex
		if key == "" && r.PSKFile != "" {
			var exists bool
			if key, exists = files[r.PSKFile]; !exists {
				data, err := config.ReadRegularFile(r.PSKFile, maxPSKFileBytes)
				if err == nil {
					hexKey := strings.TrimSpace(string(data))
					if raw, err := hex.DecodeString(hexKey); err == nil && len(raw) >= 16 && len(raw) <= 256 {
						key = strings.ToLower(hexKey)
					}
				}
				files[r.PSKFile] = key
			}
		}
		if key == "" {
			continue
		}
		if previous, exists := keys[r.PSKIdentity]; exists && previous != key {
			conflicts[r.PSKIdentity] = true
		}
		keys[r.PSKIdentity] = key
	}
	digests := map[string]string{}
	for id, key := range keys {
		if !conflicts[id] {
			digests[id] = pskDigest(key)
		} else {
			delete(keys, id)
		}
	}
	tc.ServerKeys = keys
	return tc, digests
}

func (c *clusterNode) acceptAgent(parent context.Context, tcp *net.TCPConn, admission *agentIngress) {
	defer tcp.Close()
	reading := true
	defer func() {
		if reading {
			<-admission.reading
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	tcp.SetDeadline(time.Now().Add(time.Second))
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { tcp.Close() })
	defer stop()
	ip, err := c.agentSource(tcp)
	if err != nil {
		return
	}
	directory := c.agents.Load()
	if directory == nil {
		return
	}
	var conn io.ReadWriteCloser = tcp
	proof := agentRelay{IP: ip, Transport: "unencrypted"}
	encrypted, err := native.IsTLS(tcp)
	if err != nil {
		return
	}
	tcp.SetDeadline(deadline)
	if encrypted {
		tc := directory.tls
		tc.Context, tc.Deadline = ctx, deadline
		tlsConn, err := native.TLS(tcp, tc, true)
		if err != nil {
			return
		}
		defer tlsConn.Close()
		conn = tlsConn
		proof.Transport, proof.Subject, proof.Issuer = "cert", tlsConn.Subject, tlsConn.Issuer
		if tlsConn.Identity != "" {
			proof.Transport, proof.Identity = "psk", tlsConn.Identity
			proof.PSKDigest = directory.pskDigests[tlsConn.Identity]
		}
	}
	raw, releaseFrame, err := readAgentFrame(conn, c.config.MaxFrame, &admission.frameBytes)
	defer releaseFrame()
	if err != nil {
		return
	}
	var req wire.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return
	}
	route := directory.routes[agentRequestHost(req)]
	if route.Domain == "" {
		agentFailure(conn, "host route unavailable or ambiguous")
		return
	}
	slot := admission.dispatch(route.Domain)
	if slot == nil {
		agentFailure(conn, "domain ingress busy")
		return
	}
	<-admission.reading
	reading = false
	defer func() { <-slot }()
	d := c.config.Domains[route.Domain]
	proof.Epoch, proof.FrameBytes, proof.Request = d.Epoch, len(raw), raw
	if d.Primary == c.config.Node {
		if g := c.primary(route.Domain); g != nil {
			c.respondRelay(ctx, conn, g, req, proof)
		} else {
			agentFailure(conn, "domain primary unavailable")
		}
		return
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(proof); err != nil {
		return
	}
	resp, err := c.call(ctx, d.Primary, http.MethodPost, "/domains/"+route.Domain+"/agent", body.Bytes())
	if err != nil {
		agentFailure(conn, "domain primary unavailable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		agentFailure(conn, "domain primary unavailable")
		return
	}
	io.Copy(conn, resp.Body)
}

func agentFailure(w io.Writer, message string) {
	wire.JSON(w, map[string]string{"response": "failed", "info": message})
}

func (c *clusterNode) relayAgent(w http.ResponseWriter, r *http.Request) {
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
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(c.config.MaxFrame)+(64<<10)))
	if err != nil {
		http.Error(w, "invalid agent relay", http.StatusBadRequest)
		return
	}
	var proof agentRelay
	var req wire.Request
	if json.Unmarshal(raw, &proof) != nil || proof.Epoch != c.config.Domains[id].Epoch ||
		proof.FrameBytes < 0 || max(proof.FrameBytes, len(proof.Request)) > c.config.MaxFrame || json.Unmarshal(proof.Request, &req) != nil {
		http.Error(w, "invalid agent relay or epoch", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	c.respondRelay(r.Context(), w, g, req, proof)
}

func (c *clusterNode) respondRelay(ctx context.Context, w io.Writer, g *Gateway, req wire.Request, proof agentRelay) {
	if max(proof.FrameBytes, len(proof.Request)) > g.Config.MaxFrame {
		agentFailure(w, "agent frame exceeds domain limit")
		return
	}
	if net.ParseIP(proof.IP) == nil {
		agentFailure(w, "invalid client address")
		return
	}
	var secure *native.Conn
	switch proof.Transport {
	case "unencrypted":
	case "cert":
		secure = &native.Conn{Subject: proof.Subject, Issuer: proof.Issuer}
	case "psk":
		if proof.Identity == "" || proof.PSKDigest == "" {
			agentFailure(w, "invalid PSK identity")
			return
		}
		secure = &native.Conn{Identity: proof.Identity}
	default:
		agentFailure(w, "invalid agent transport")
		return
	}
	snap, release, err := g.Store.AcquireSnapshot(ctx)
	if err != nil {
		agentFailure(w, "durable storage unavailable")
		return
	}
	defer release()
	g.current.Store(snap)
	g.respondAgent(ctx, w, snap, req, secure, proof.IP, proof.PSKDigest)
}
