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
	"syscall"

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
	Request                   json.RawMessage `json:",omitempty"`
}

type agentIngress struct {
	reading  chan struct{}
	shared   chan struct{}
	reserved map[string]chan struct{}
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
	admission := agentIngress{reading: make(chan struct{}, agentReaderLimit(c.config.Workers)), reserved: map[string]chan struct{}{}}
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
	var delay time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if retryNetwork(ctx, err, &delay) {
				continue
			}
			return err
		}
		delay = 0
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
	if sc, ok := r.(syscall.Conn); ok {
		if raw, err := sc.SyscallConn(); err == nil {
			total := 0
			var peek [107]byte
			for total < len(line) {
				var n int
				var recvErr error
				ctlErr := raw.Read(func(fd uintptr) bool {
					for {
						n, _, recvErr = syscall.Recvfrom(int(fd), peek[:len(line)-total], syscall.MSG_PEEK)
						if recvErr != syscall.EINTR {
							break
						}
					}
					return recvErr != syscall.EAGAIN && recvErr != syscall.EWOULDBLOCK
				})
				if ctlErr != nil {
					return "", ctlErr
				}
				if recvErr != nil {
					return "", recvErr
				}
				if n == 0 {
					return "", io.EOF
				}
				if idx := bytes.IndexByte(peek[:n], '\n'); idx >= 0 {
					if _, err := io.ReadFull(r, line[total:total+idx+1]); err != nil {
						return "", err
					}
					return parseProxyV1Line(line[:total+idx])
				}
				if _, err := io.ReadFull(r, line[total:total+n]); err != nil {
					return "", err
				}
				total += n
			}
			return "", fmt.Errorf("invalid PROXY v1 TCP header")
		}
	}
	for i := range line {
		if _, err := io.ReadFull(r, line[i:i+1]); err != nil {
			return "", err
		}
		if line[i] != '\n' {
			continue
		}
		return parseProxyV1Line(line[:i])
	}
	return "", fmt.Errorf("invalid PROXY v1 TCP header")
}

func parseProxyV1Line(raw []byte) (string, error) {
	if len(raw) == 0 || raw[len(raw)-1] != '\r' {
		return "", fmt.Errorf("invalid PROXY v1 TCP header")
	}
	parts := strings.Split(string(raw[:len(raw)-1]), " ")
	if len(parts) != 6 || parts[0] != "PROXY" || parts[1] != "TCP4" && parts[1] != "TCP6" {
		return "", fmt.Errorf("invalid PROXY v1 TCP header")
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
	return "", fmt.Errorf("invalid PROXY v1 TCP header")
}

func agentTLSConfig(t config.TLS, routes map[string]agentRoute, cache *credentialFiles) (native.TLSConfig, map[string]string) {
	tc := native.TLSConfig{CA: t.CA, CRL: t.CRL, Cert: t.Cert, Key: t.Key}
	keys := map[string]string{}
	files := map[string]string{}
	conflicts := map[string]bool{}
	for _, r := range routes {
		if r.PSKIdentity == "" || strings.IndexByte(r.PSKIdentity, 0) >= 0 {
			continue
		}
		key := r.PSKHex
		if key == "" && r.PSKFile != "" && cache != nil {
			var exists bool
			if key, exists = files[r.PSKFile]; !exists {
				data, err := cache.read(r.PSKFile, maxPSKFileBytes)
				if err == nil {
					hexKey := strings.TrimSpace(data)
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
	deadline := time.Now().Add(agentFrameTimeout)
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
	if encrypted {
		tc := directory.tls
		tc.Context, tc.Deadline = ctx, agentHandshakeDeadline(deadline)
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
	if err := tcp.SetDeadline(deadline); err != nil {
		return
	}
	raw, releaseFrame, err := readAgentFrame(conn, c.config.MaxFrame, &c.frameBytes)
	if err != nil {
		return
	}
	release := sync.OnceFunc(releaseFrame)
	defer release()
	host, fastValid, ok := extractAgentRouteHost(raw)
	if !ok {
		return
	}
	route := directory.routes[host]
	if route.Domain == "" {
		release()
		agentFailure(conn, "host route unavailable or ambiguous")
		return
	}
	slot := admission.dispatch(route.Domain)
	if slot == nil {
		release()
		agentFailure(conn, "domain ingress busy")
		return
	}
	<-admission.reading
	reading = false
	defer func() { <-slot }()
	d := c.config.Domains[route.Domain]
	proof.Epoch, proof.FrameBytes = d.Epoch, len(raw)
	if d.Primary == c.config.Node {
		var req wire.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return
		}
		release()
		local := c.local[route.Domain]
		local.handlers.RLock()
		defer local.handlers.RUnlock()
		if g := c.primary(route.Domain); g != nil {
			c.respondRelay(ctx, conn, g, req, proof)
		} else {
			agentFailure(conn, "domain primary unavailable")
		}
		return
	}
	if !fastValid && !json.Valid(raw) {
		return
	}
	resp, err := c.forwardAgent(ctx, d.Primary, route.Domain, proof, raw, release)
	if err != nil {
		release()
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

// The metadata and the validated JSON frame share a request body without
// copying the frame. Hand its byte reservation back as the transport drains it.
func (c *clusterNode) forwardAgent(ctx context.Context, node, domain string, proof agentRelay, raw []byte, release func()) (*http.Response, error) {
	header, err := json.Marshal(proof)
	if err != nil {
		return nil, err
	}
	header = append(header[:len(header)-1], `,"Request":`...)
	reader := io.MultiReader(bytes.NewReader(header), bytes.NewReader(raw), strings.NewReader("}"))
	size := int64(len(header) + len(raw) + 1)
	body := &relayBody{reader, size, release}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.Nodes[node]+"/domains/"+domain+"/agent", body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	return c.clients[node].Do(req)
}

type relayBody struct {
	reader    io.Reader
	remaining int64
	release   func()
}

func (b *relayBody) Read(p []byte) (int, error) {
	if b.reader == nil {
		return 0, io.EOF
	}
	n, err := b.reader.Read(p)
	b.remaining -= int64(n)
	if b.remaining == 0 || err != nil {
		b.reader = nil
		b.release()
	}
	return n, err
}

func agentFailure(w io.Writer, message string) {
	wire.JSON(w, map[string]string{"response": "failed", "info": message})
}

func (c *clusterNode) dispatchRelay(id string) chan struct{} {
	if reserved := c.relayReserved[id]; reserved != nil {
		select {
		case reserved <- struct{}{}:
			return reserved
		default:
		}
	}
	select {
	case c.relaySlots <- struct{}{}:
		return c.relaySlots
	default:
		return nil
	}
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
	slot := c.dispatchRelay(id)
	if slot == nil {
		http.Error(w, "agent relay busy", 503)
		return
	}
	defer func() { <-slot }()
	limit := int64(c.config.MaxFrame) + (64 << 10)
	if r.ContentLength > limit {
		http.Error(w, "invalid agent relay", 400)
		return
	}
	if r.ContentLength >= 0 {
		limit = r.ContentLength
	}
	// The JSON envelope and its embedded RawMessage coexist during decoding.
	size := 2 * limit
	if !reserveBytes(&c.frameBytes, size, c.config.MaxFrame) {
		http.Error(w, "agent relay busy", 503)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var req wire.Request
	env := relayEnvelope{Request: relayRequestDecoder{maxFrame: c.config.MaxFrame, target: &req}}
	valid := err == nil && json.Unmarshal(raw, &env) == nil && env.Epoch == c.config.Domains[id].Epoch &&
		env.FrameBytes >= 0 && max(env.FrameBytes, env.Request.length) <= c.config.MaxFrame && env.Request.seen
	c.frameBytes.Add(-size)
	if !valid {
		http.Error(w, "invalid agent relay or epoch", 400)
		return
	}
	proof := agentRelay{
		Epoch:      env.Epoch,
		FrameBytes: max(env.FrameBytes, env.Request.length),
		IP:         env.IP,
		Transport:  env.Transport,
		Identity:   env.Identity,
		Subject:    env.Subject,
		Issuer:     env.Issuer,
		PSKDigest:  env.PSKDigest,
	}
	local := c.local[id]
	local.handlers.RLock()
	defer local.handlers.RUnlock()
	if c.primary(id) != g {
		http.Error(w, "domain primary unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	c.respondRelay(r.Context(), w, g, req, proof)
}

type relayEnvelope struct {
	Epoch                     uint64
	FrameBytes                int
	IP, Transport             string
	Identity, Subject, Issuer string
	PSKDigest                 string
	Request                   relayRequestDecoder
}

type relayRequestDecoder struct {
	maxFrame int
	target   *wire.Request
	length   int
	seen     bool
}

func (d *relayRequestDecoder) UnmarshalJSON(data []byte) error {
	d.seen = true
	d.length = len(data)
	if d.length > d.maxFrame {
		return fmt.Errorf("agent frame exceeds limit")
	}
	*d.target = wire.Request{}
	return json.Unmarshal(data, d.target)
}

// extractAgentRouteHost reads top-level "host" (or data[0].host) in a single
// zero-allocation scan while strictly validating JSON syntax. Falls back to
// json.Unmarshal on escaped strings or unusual syntax.
func extractAgentRouteHost(raw []byte) (host string, fastValid bool, ok bool) {
	if h, valid := scanAgentRouteHost(raw); valid {
		return h, true, true
	}
	var header struct {
		Host string
		Data [1]struct{ Host string }
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return "", false, false
	}
	if header.Host == "" {
		header.Host = header.Data[0].Host
	}
	return header.Host, false, true
}

func eqASCII4(b []byte, a0, a1, a2, a3 byte) bool {
	return len(b) == 4 && (b[0]|0x20) == a0 && (b[1]|0x20) == a1 && (b[2]|0x20) == a2 && (b[3]|0x20) == a3
}

func scanAgentRouteHost(b []byte) (string, bool) {
	skipWS := func(i int) int {
		for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
			i++
		}
		return i
	}
	scanSimpleStr := func(i int) ([]byte, int, bool) {
		if i >= len(b) || b[i] != '"' {
			return nil, 0, false
		}
		start := i + 1
		for j := start; j < len(b); j++ {
			c := b[j]
			if c == '"' {
				return b[start:j], j + 1, true
			}
			if c == '\\' || c < 0x20 {
				return nil, 0, false
			}
		}
		return nil, 0, false
	}
	skipStr := func(i int) (int, bool) {
		if i >= len(b) || b[i] != '"' {
			return 0, false
		}
		i++
		for i < len(b) {
			c := b[i]
			if c == '"' {
				return i + 1, true
			}
			if c == '\\' {
				i++
				if i >= len(b) {
					return 0, false
				}
				switch b[i] {
				case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
					i++
				case 'u':
					if i+4 >= len(b) {
						return 0, false
					}
					for k := 1; k <= 4; k++ {
						h := b[i+k]
						if !((h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F')) {
							return 0, false
						}
					}
					i += 5
				default:
					return 0, false
				}
				continue
			}
			if c < 0x20 {
				return 0, false
			}
			i++
		}
		return 0, false
	}
	skipNum := func(i int) (int, bool) {
		if i < len(b) && b[i] == '-' {
			i++
		}
		if i >= len(b) {
			return 0, false
		}
		if b[i] == '0' {
			i++
		} else if b[i] >= '1' && b[i] <= '9' {
			i++
			for i < len(b) && b[i] >= '0' && b[i] <= '9' {
				i++
			}
		} else {
			return 0, false
		}
		if i < len(b) && b[i] == '.' {
			i++
			if i >= len(b) || b[i] < '0' || b[i] > '9' {
				return 0, false
			}
			for i < len(b) && b[i] >= '0' && b[i] <= '9' {
				i++
			}
		}
		if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
			i++
			if i < len(b) && (b[i] == '+' || b[i] == '-') {
				i++
			}
			if i >= len(b) || b[i] < '0' || b[i] > '9' {
				return 0, false
			}
			for i < len(b) && b[i] >= '0' && b[i] <= '9' {
				i++
			}
		}
		return i, true
	}
	var skipVal func(i, depth int) (int, bool)
	skipVal = func(i, depth int) (int, bool) {
		if depth > 64 {
			return 0, false
		}
		i = skipWS(i)
		if i >= len(b) {
			return 0, false
		}
		switch b[i] {
		case '"':
			return skipStr(i)
		case '{':
			i = skipWS(i + 1)
			if i >= len(b) {
				return 0, false
			}
			if b[i] == '}' {
				return i + 1, true
			}
			for {
				var ok bool
				i, ok = skipStr(i)
				if !ok {
					return 0, false
				}
				i = skipWS(i)
				if i >= len(b) || b[i] != ':' {
					return 0, false
				}
				i, ok = skipVal(i+1, depth+1)
				if !ok {
					return 0, false
				}
				i = skipWS(i)
				if i >= len(b) {
					return 0, false
				}
				if b[i] == '}' {
					return i + 1, true
				}
				if b[i] != ',' {
					return 0, false
				}
				i = skipWS(i + 1)
			}
		case '[':
			i = skipWS(i + 1)
			if i >= len(b) {
				return 0, false
			}
			if b[i] == ']' {
				return i + 1, true
			}
			for {
				var ok bool
				i, ok = skipVal(i, depth+1)
				if !ok {
					return 0, false
				}
				i = skipWS(i)
				if i >= len(b) {
					return 0, false
				}
				if b[i] == ']' {
					return i + 1, true
				}
				if b[i] != ',' {
					return 0, false
				}
				i = skipWS(i + 1)
			}
		case 't':
			if i+4 <= len(b) && string(b[i:i+4]) == "true" {
				return i + 4, true
			}
			return 0, false
		case 'f':
			if i+5 <= len(b) && string(b[i:i+5]) == "false" {
				return i + 5, true
			}
			return 0, false
		case 'n':
			if i+4 <= len(b) && string(b[i:i+4]) == "null" {
				return i + 4, true
			}
			return 0, false
		default:
			return skipNum(i)
		}
	}
	i := skipWS(0)
	if i >= len(b) || b[i] != '{' {
		return "", false
	}
	i = skipWS(i + 1)
	if i >= len(b) {
		return "", false
	}
	var host, dataHost string
	if b[i] == '}' {
		return "", skipWS(i+1) == len(b)
	}
	for {
		k, next, ok := scanSimpleStr(i)
		if !ok {
			return "", false
		}
		i = skipWS(next)
		if i >= len(b) || b[i] != ':' {
			return "", false
		}
		i = skipWS(i + 1)
		switch {
		case eqASCII4(k, 'h', 'o', 's', 't'):
			if i+4 <= len(b) && string(b[i:i+4]) == "null" {
				i += 4
			} else {
				v, next, ok := scanSimpleStr(i)
				if !ok {
					return "", false
				}
				host = string(v)
				i = next
			}
		case eqASCII4(k, 'd', 'a', 't', 'a'):
			dataHost = ""
			if i < len(b) && b[i] == '[' {
				j := skipWS(i + 1)
				if j < len(b) && b[j] == '{' {
					j = skipWS(j + 1)
					if j < len(b) && b[j] != '}' {
						for {
							fk, fnext, fok := scanSimpleStr(j)
							if !fok {
								return "", false
							}
							j = skipWS(fnext)
							if j >= len(b) || b[j] != ':' {
								return "", false
							}
							j = skipWS(j + 1)
							if eqASCII4(fk, 'h', 'o', 's', 't') {
								if j+4 <= len(b) && string(b[j:j+4]) == "null" {
									j += 4
								} else {
									v, fnext, fok := scanSimpleStr(j)
									if !fok {
										return "", false
									}
									dataHost = string(v)
									j = fnext
								}
							} else {
								j, fok = skipVal(j, 2)
								if !fok {
									return "", false
								}
							}
							j = skipWS(j)
							if j >= len(b) {
								return "", false
							}
							if b[j] == '}' {
								break
							}
							if b[j] != ',' {
								return "", false
							}
							j = skipWS(j + 1)
						}
					}
				}
			}
			i, ok = skipVal(i, 1)
			if !ok {
				return "", false
			}
		default:
			i, ok = skipVal(i, 1)
			if !ok {
				return "", false
			}
		}
		i = skipWS(i)
		if i >= len(b) {
			return "", false
		}
		if b[i] == '}' {
			if skipWS(i+1) != len(b) {
				return "", false
			}
			if host == "" {
				host = dataHost
			}
			return host, true
		}
		if b[i] != ',' {
			return "", false
		}
		i = skipWS(i + 1)
	}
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
	g.advanceCurrent(snap)
	g.respondAgent(ctx, w, snap, req, secure, proof.IP, proof.PSKDigest)
}
