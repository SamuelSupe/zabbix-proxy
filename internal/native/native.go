package native

/*
#cgo pkg-config: openssl libcurl libpcre2-8 libxml-2.0
#cgo LDFLAGS: -lduktape
#include <stdlib.h>
#include "native.h"
*/
import "C"
import (
	"container/list"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"runtime/cgo"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
	"zabbix-proxy/internal/wire"
)

type PSK struct{ Identity, Hex string }
type TLSConfig struct {
	CA, CRL, Cert, Key string
	Keys               []PSK
	ServerKeys         map[string]string
	ClientIdentity     string
	ServerName         string
	Deadline           time.Time
	Context            context.Context
}
type Conn struct {
	ssl                       *C.zconn
	tcp                       *net.TCPConn
	Identity, Issuer, Subject string
	Protocol                  string
	mu                        sync.Mutex
	ioMu                      sync.Mutex
	readErr                   error
	ioErr                     error
	closed                    bool
	stopContext               func() bool
}

type tlsContextKey struct {
	files       [4]string
	server, psk bool
}

type cachedTLSContext struct {
	value   *C.zcontext
	files   [4]os.FileInfo
	checked time.Time
}

var tlsContexts = struct {
	sync.Mutex
	entries map[tlsContextKey]cachedTLSContext
}{entries: make(map[tlsContextKey]cachedTLSContext)}

func acquireTLSContext(c TLSConfig, server bool) (*C.zcontext, error) {
	key := tlsContextKey{files: [4]string{c.CA, c.CRL, c.Cert, c.Key}, server: server,
		psk: server && (len(c.ServerKeys) != 0 || len(c.Keys) != 0) || !server && c.ClientIdentity != ""}
	if !server && key.psk {
		key.files = [4]string{}
	}
	tlsContexts.Lock()
	defer tlsContexts.Unlock()
	entry := tlsContexts.entries[key]
	now := time.Now()
	if entry.value != nil && now.Sub(entry.checked) < time.Second && C.zcontext_acquire(entry.value) == 1 {
		return entry.value, nil
	}
	var files [4]os.FileInfo
	unchanged := entry.value != nil
	for i, path := range key.files {
		if path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("TLS certificate or trust file unavailable: %w", err)
		}
		files[i] = info
		prior := entry.files[i]
		unchanged = unchanged && prior != nil && os.SameFile(prior, info) && prior.Size() == info.Size() && prior.ModTime() == info.ModTime()
	}
	if unchanged {
		entry.checked = now
		tlsContexts.entries[key] = entry
	} else {
		if entry.value != nil {
			C.zcontext_release(entry.value)
			delete(tlsContexts.entries, key)
		}
		var paths [4]*C.char
		for i, path := range key.files {
			paths[i] = C.CString(path)
			defer C.free(unsafe.Pointer(paths[i]))
		}
		var mode, psk C.int
		if server {
			mode = 1
		}
		if key.psk {
			psk = 1
		}
		value := C.zcontext_new(mode, psk, paths[0], paths[1], paths[2], paths[3])
		if value == nil {
			return nil, fmt.Errorf("TLS certificate or trust configuration is invalid")
		}
		if len(tlsContexts.entries) >= 32 {
			var oldest time.Time
			var evict tlsContextKey
			for k, v := range tlsContexts.entries {
				if oldest.IsZero() || v.checked.Before(oldest) {
					oldest, evict = v.checked, k
				}
			}
			C.zcontext_release(tlsContexts.entries[evict].value)
			delete(tlsContexts.entries, evict)
		}
		entry = cachedTLSContext{value: value, files: files, checked: now}
		tlsContexts.entries[key] = entry
	}
	if C.zcontext_acquire(entry.value) != 1 {
		return nil, fmt.Errorf("cannot retain TLS context")
	}
	return entry.value, nil
}

//export zlookup_psk
func zlookup_psk(handle C.uintptr_t, identity *C.char, out *C.uchar, capacity C.uint) C.uint {
	key := strings.TrimSpace(cgo.Handle(handle).Value().(map[string]string)[C.GoString(identity)])
	if len(key)%2 != 0 {
		return 0
	}
	n := hex.DecodedLen(len(key))
	if n < 16 || n > 256 || n > int(capacity) {
		return 0
	}
	var scratch [256]byte
	if _, err := hex.Decode(scratch[:n], []byte(key)); err != nil {
		return 0
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(out)), n), scratch[:n])
	clear(scratch[:n])
	return C.uint(n)
}

func TLS(tcp *net.TCPConn, c TLSConfig, server bool) (*Conn, error) {
	conn := &Conn{tcp: tcp}
	success := false
	defer func() {
		if !success {
			conn.Close()
		}
	}()
	deadline := c.Deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(10 * time.Second)
	}
	if !time.Now().Before(deadline) {
		return nil, os.ErrDeadlineExceeded
	}
	if err := tcp.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if c.Context != nil {
		if err := c.Context.Err(); err != nil {
			return nil, err
		}
		conn.stopContext = context.AfterFunc(c.Context, conn.Interrupt)
	}
	var keys cgo.Handle
	if server && len(c.ServerKeys) > 0 {
		keys = cgo.NewHandle(c.ServerKeys)
		defer keys.Delete()
	}
	cfg := C.zconfig_new(C.uintptr_t(keys))
	if cfg == nil {
		return nil, fmt.Errorf("allocate TLS configuration")
	}
	defer C.zconfig_free(cfg)
	for _, k := range c.Keys {
		b, e := hex.DecodeString(strings.TrimSpace(k.Hex))
		if e != nil || len(b) < 16 || len(b) > 256 {
			return nil, fmt.Errorf("invalid PSK length/encoding")
		}
		id := C.CString(k.Identity)
		added := C.zconfig_key(cfg, id, (*C.uchar)(unsafe.Pointer(&b[0])), C.int(len(b)))
		C.free(unsafe.Pointer(id))
		clear(b)
		if added == 0 {
			return nil, fmt.Errorf("allocate TLS PSK")
		}
	}
	tlsContext, e := acquireTLSContext(c, server)
	if e != nil {
		return nil, e
	}
	defer C.zcontext_release(tlsContext)
	id := C.CString(c.ClientIdentity)
	defer C.free(unsafe.Pointer(id))
	mode := 0
	if server {
		mode = 1
	}
	z := C.zconnect(tlsContext, C.int(mode), id, cfg)
	if z == nil {
		return nil, fmt.Errorf("TLS: cannot initialize connection")
	}
	conn.ssl = z
	if !server && c.ClientIdentity == "" && c.ServerName != "" {
		serverName := strings.TrimSpace(c.ServerName)
		if strings.HasPrefix(serverName, "[") && strings.HasSuffix(serverName, "]") {
			serverName = serverName[1 : len(serverName)-1]
		}
		if serverName == "" || strings.ContainsAny(serverName, "\x00\r\n") {
			return nil, fmt.Errorf("TLS: invalid server name")
		}
		isIP := C.int(0)
		if addr, err := netip.ParseAddr(serverName); err == nil {
			if addr.Zone() != "" {
				return nil, fmt.Errorf("TLS: invalid server name")
			}
			serverName = addr.String()
			isIP = 1
		}
		cname := C.CString(serverName)
		ok := C.zset_servername(z, cname, isIP)
		C.free(unsafe.Pointer(cname))
		if ok != 1 {
			return nil, fmt.Errorf("TLS: cannot configure server name verification")
		}
	}
	err := conn.handshake()
	if c.Context != nil && c.Context.Err() != nil {
		return nil, c.Context.Err()
	}
	if err != nil {
		return nil, err
	}
	conn.Identity, conn.Issuer, conn.Subject = C.GoString(C.zidentity(z)), C.GoString(C.zissuer(z)), C.GoString(C.zsubject(z))
	conn.Protocol = C.GoString(C.zprotocol(z))
	success = true
	return conn, nil
}

const (
	tlsRecordSize     = 16 << 10
	tlsCiphertextSize = tlsRecordSize + 2048
)

var tlsBuffers = sync.Pool{New: func() any { return new([tlsCiphertextSize]byte) }}

func (c *Conn) handshake() error {
	buf := tlsBuffers.Get().(*[tlsCiphertextSize]byte)
	defer tlsBuffers.Put(buf)
	for {
		var want C.int
		status := C.zhandshake_step(c.ssl, &want)
		err := c.flushTLS(buf)
		if status < 0 {
			return fmt.Errorf("TLS: handshake or certificate validation failed")
		}
		if err != nil || status == 1 {
			return err
		}
		if want == C.ZTLS_WANT_READ {
			if err := c.feedTLS(buf); err != nil {
				if errors.Is(err, io.EOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
		}
	}
}

func (c *Conn) flushTLS(buf *[tlsCiphertextSize]byte) error {
	for {
		n := int(C.zbio_drain(c.ssl, unsafe.Pointer(buf), C.int(len(buf))))
		if n == 0 {
			return nil
		}
		if n < 0 {
			return fmt.Errorf("TLS: cannot drain ciphertext")
		}
		if _, err := c.tcp.Write(buf[:n]); err != nil {
			return err
		}
		if n < len(buf) {
			return nil
		}
	}
}

func (c *Conn) feedTLS(buf *[tlsCiphertextSize]byte) error {
	if c.readErr != nil {
		return c.readErr
	}
	n, err := c.tcp.Read(buf[:])
	c.readErr = err
	if n == 0 {
		return err
	}
	if int(C.zbio_feed(c.ssl, unsafe.Pointer(buf), C.int(n))) != n {
		return fmt.Errorf("TLS: cannot feed ciphertext")
	}
	return nil
}

func (c *Conn) Read(b []byte) (int, error) {
	return c.transfer(b, false)
}
func (c *Conn) Write(b []byte) (int, error) {
	return c.transfer(b, true)
}
func (c *Conn) transfer(b []byte, write bool) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	c.ioMu.Lock()
	defer c.ioMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return 0, net.ErrClosed
	}
	if c.ioErr != nil {
		return 0, c.ioErr
	}
	buf := tlsBuffers.Get().(*[tlsCiphertextSize]byte)
	defer tlsBuffers.Put(buf)
	total := 0
	for total < len(b) {
		size := C.int(min(len(b)-total, tlsRecordSize))
		var n C.int
		if write {
			n = C.zwrite_step(c.ssl, unsafe.Pointer(&b[total]), size)
		} else {
			n = C.zread_step(c.ssl, unsafe.Pointer(&b[total]), size)
		}
		err := c.flushTLS(buf)
		if err == nil {
			switch n {
			case C.ZTLS_WANT_READ:
				err = c.feedTLS(buf)
				if err == nil {
					continue
				}
				// Only OpenSSL can report an authenticated close_notify.
				if errors.Is(err, io.EOF) {
					err = io.ErrUnexpectedEOF
				}
			case C.ZTLS_WANT_WRITE:
				continue
			case 0:
				err = io.EOF
			case -1:
				err = fmt.Errorf("TLS I/O failed")
			default:
				total += int(n)
				if !write {
					return total, nil
				}
				continue
			}
		}
		if write || !errors.Is(err, io.EOF) {
			// A failed flush can leave a TLS record partially sent.
			c.ioErr = err
		}
		if !write && n > 0 {
			total += int(n)
		}
		return total, err
	}
	return total, nil
}

// Interrupt wakes TCP I/O without freeing the active SSL object.
func (c *Conn) Interrupt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		_ = c.tcp.SetDeadline(time.Unix(1, 0))
	}
}

func (c *Conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if c.stopContext != nil {
		c.stopContext()
	}
	err := c.tcp.Close()
	c.mu.Unlock()
	c.ioMu.Lock()
	defer c.ioMu.Unlock()
	if c.ssl != nil {
		C.zclose(c.ssl)
		c.ssl = nil
	}
	return err
}
func IsTLS(c *net.TCPConn) (bool, error) {
	raw, e := c.SyscallConn()
	if e != nil {
		return false, e
	}
	var b [1]byte
	var n int
	var err error
	e = raw.Read(func(fd uintptr) bool {
		for {
			n, _, err = syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK)
			if err != syscall.EINTR {
				break
			}
		}
		return err != syscall.EAGAIN && err != syscall.EWOULDBLOCK
	})
	if e != nil {
		return false, e
	}
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, io.EOF
	}
	return b[0] == 22, nil
}
func Regex(pattern, value string) ([]string, error) {
	groups, _, _, err := RegexAt(pattern, value, 0)
	return groups, err
}

type compiledPattern struct {
	pattern string
	code    *C.zregex
	refs    atomic.Int64
}

func (p *compiledPattern) release() {
	if p.refs.Add(-1) == 0 {
		C.zregex_free(p.code)
	}
}

var compiledRegex = struct {
	sync.Mutex
	entries map[string]*list.Element
	order   list.List
}{entries: make(map[string]*list.Element)}

func acquireRegex(pattern string) *compiledPattern {
	cache := &compiledRegex
	// A cache entry and each in-flight match own independent references.
	lookup := func() *compiledPattern {
		if e := cache.entries[pattern]; e != nil {
			cache.order.MoveToFront(e)
			p := e.Value.(*compiledPattern)
			p.refs.Add(1)
			return p
		}
		return nil
	}
	cache.Lock()
	hit := lookup()
	cache.Unlock()
	if hit != nil {
		return hit
	}
	expr := C.CString(pattern)
	code := C.zregex_compile(expr)
	C.free(unsafe.Pointer(expr))
	if code == nil {
		return nil
	}
	p := &compiledPattern{code: code}
	p.refs.Store(1)
	if len(pattern) > 16<<10 {
		return p
	}
	cache.Lock()
	if hit := lookup(); hit != nil {
		cache.Unlock()
		p.release()
		return hit
	}
	var evicted *compiledPattern
	if cache.order.Len() >= 4096 {
		evicted = cache.order.Remove(cache.order.Back()).(*compiledPattern)
		delete(cache.entries, evicted.pattern)
	}
	p.pattern = strings.Clone(pattern)
	p.refs.Add(1)
	cache.entries[p.pattern] = cache.order.PushFront(p)
	cache.Unlock()
	if evicted != nil {
		evicted.release()
	}
	return p
}

// RegexAt matches the complete subject starting at a UTF-8 byte offset, so
// repeated matches retain lookbehind and anchor semantics of the original input.
func RegexAt(pattern, value string, offset int) ([]string, int, int, error) {
	if offset < 0 || offset > len(value) {
		return nil, 0, 0, fmt.Errorf("invalid regex offset")
	}
	if strings.IndexByte(pattern, 0) >= 0 {
		return nil, 0, 0, fmt.Errorf("invalid PCRE2 expression")
	}
	p := acquireRegex(pattern)
	if p == nil {
		return nil, 0, 0, fmt.Errorf("invalid PCRE2 expression")
	}
	defer p.release()
	var count C.int
	var problem *C.char
	subject := (*C.char)(unsafe.Pointer(unsafe.StringData(value)))
	groups := C.zregex_at(p.code, subject, C.size_t(len(value)), C.size_t(offset), &count, &problem)
	runtime.KeepAlive(value)
	if problem != nil {
		defer C.free(unsafe.Pointer(problem))
		return nil, 0, 0, fmt.Errorf("PCRE2: %s", C.GoString(problem))
	}
	if groups == nil {
		return nil, 0, 0, nil
	}
	defer C.free(unsafe.Pointer(groups))
	pairs := unsafe.Slice(groups, 2*int(count))
	result := make([]string, int(count))
	for i := range result {
		start, end := pairs[2*i], pairs[2*i+1]
		if start == ^C.size_t(0) {
			continue
		}
		if start > end || end > C.size_t(len(value)) {
			return nil, 0, 0, fmt.Errorf("PCRE2: invalid capture offsets")
		}
		result[i] = value[start:end]
	}
	return result, int(pairs[0]), int(pairs[1]), nil
}

func XPath(value, path string) (string, error) {
	result, _, err := XPathResult(value, path)
	return result, err
}

// XPathResult distinguishes an empty node set from an empty scalar string.
func XPathResult(value, path string) (string, bool, error) {
	return xpathDocument(value, path, true)
}

func xpathDocument(value, path string, precheck bool) (string, bool, error) {
	if len(value) > 32<<20 {
		return "", false, fmt.Errorf("XML exceeds 32 MiB")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", false, fmt.Errorf("XPath: invalid NUL byte in expression")
	}
	var v *C.char
	var zeroByte [1]C.char
	if len(value) > 0 {
		v = (*C.char)(unsafe.Pointer(unsafe.StringData(value)))
	} else {
		v = &zeroByte[0]
	}
	if precheck {
		if err := C.zxml_check(v, C.int(len(value))); err != nil {
			runtime.KeepAlive(value)
			return "", false, fmt.Errorf("XPath: %s", C.GoString(err))
		}
	}
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	var err *C.char
	var empty C.int
	r := C.zxpath(v, C.int(len(value)), p, &empty, &err)
	runtime.KeepAlive(value)
	if r == nil {
		defer C.free(unsafe.Pointer(err))
		return "", false, fmt.Errorf("XPath: %s", C.GoString(err))
	}
	defer C.free(unsafe.Pointer(r))
	return C.GoString(r), empty != 0, nil
}

type JSRequest struct {
	Code, Value, CacheKey, Generation string
	TimeoutMS                         int64
	DeadlineUnixMS                    int64
	Prune                             bool
	Offline                           bool
	Keys                              []string
}
type JSResult struct {
	Logs    []scriptLog `json:",omitempty"`
	Value   string
	Discard bool
	Error   string
}

func JavaScript(ctx context.Context, code, value string) (string, bool, error) {
	var runtime JavaScriptRuntime
	defer runtime.Close()
	return runtime.Run(ctx, "standalone", "", code, value)
}
func EvalWorker() error {
	var engine *C.zjsengine
	workerHTTPShare = C.zhttp_share_new()
	defer C.zhttp_share_free(workerHTTPShare)
	compiled := map[string]string{}
	failures := make(map[string]int)
	defer func() {
		if engine != nil {
			C.zjs_free(engine)
		}
		clearWorkerRequests()
	}()
	for {
		body, err := wire.Read(os.Stdin, 32<<20)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var req JSRequest
		if err = json.Unmarshal(body, &req); err != nil {
			return err
		}
		workerLogBytes = 0
		workerLogs = nil
		workerOffline = req.Offline
		budget := time.Duration(max(0, min(req.TimeoutMS, 10000))) * time.Millisecond
		margin := min(500*time.Millisecond, max(time.Millisecond, budget/4))
		workerDeadline = time.Now().Add(budget - margin)
		if req.DeadlineUnixMS != 0 {
			// Account for serialization and pipe transit in the parent budget.
			parent := time.UnixMilli(req.DeadlineUnixMS).Add(-margin)
			if parent.Before(workerDeadline) {
				workerDeadline = parent
			}
		}
		out := JSResult{}
		var execution C.int
		if engine == nil {
			prelude := C.CString(javascriptObjects)
			var problem *C.char
			engine = C.zjs_new(prelude, &problem)
			C.free(unsafe.Pointer(prelude))
			if problem != nil {
				out.Error = C.GoString(problem)
				C.free(unsafe.Pointer(problem))
			}
			compiled = map[string]string{}
			clear(failures)
		}
		if engine != nil && strings.IndexByte(req.CacheKey, 0) >= 0 {
			out.Error = "invalid JavaScript cache key"
		} else if engine != nil {
			if req.Prune {
				keep := map[string]bool{req.CacheKey: true}
				for _, key := range req.Keys {
					if strings.IndexByte(key, 0) < 0 {
						keep[key] = true
					}
				}
				for key := range compiled {
					if !keep[key] {
						c := C.CString(key)
						ok := C.zjs_forget(engine, c, 1)
						C.free(unsafe.Pointer(c))
						if ok == 0 {
							return fmt.Errorf("JavaScript worker could not prune scope")
						}
						delete(compiled, key)
						delete(failures, key)
					}
				}
			}
			signature := req.Generation + "\x00" + req.Code
			if compiled[req.CacheKey] != signature {
				key := C.CString(req.CacheKey)
				ok := C.zjs_forget(engine, key, 0)
				C.free(unsafe.Pointer(key))
				if ok == 0 {
					return fmt.Errorf("JavaScript worker could not invalidate bytecode")
				}
				compiled[req.CacheKey] = signature
			}
			var code, value *C.char
			if len(req.Code) > 0 {
				code = (*C.char)(unsafe.Pointer(unsafe.StringData(req.Code)))
			}
			if len(req.Value) > 0 {
				value = (*C.char)(unsafe.Pointer(unsafe.StringData(req.Value)))
			}
			key := C.CString(req.CacheKey)
			var problem *C.char
			var discard C.int
			var resultLen C.size_t
			result := C.zjs_eval(engine, key, code, C.size_t(len(req.Code)), value, C.size_t(len(req.Value)), &resultLen, &discard, &execution, &problem)
			runtime.KeepAlive(&req)
			clearWorkerRequests()
			C.free(unsafe.Pointer(key))
			out.Discard = discard != 0
			out.Logs = workerLogs
			if problem != nil {
				out.Error = C.GoString(problem)
				C.free(unsafe.Pointer(problem))
			}
			if result == nil && problem == nil && !out.Discard {
				out.Error = "JavaScript execution failed or out of memory"
			}
			if result != nil {
				out.Value, err = javascriptText(C.GoStringN(result, C.int(resultLen)))
				C.free(unsafe.Pointer(result))
				if err != nil {
					out.Error = err.Error()
				}
			}
		}
		if execution == 2 {
			failures[req.CacheKey]++
		} else if execution == 1 {
			delete(failures, req.CacheKey)
		}
		if engine != nil && (C.zjs_heap_used(engine) > 256<<20 || C.zjs_heap_oom(engine) != 0) {
			C.zjs_free(engine)
			engine = nil
			clear(compiled)
			clear(failures)
		}
		// The supported native releases test error_count > 3, so the fourth
		// consecutive call failure invalidates the item's scope. Compilation is separate.
		if engine != nil && failures[req.CacheKey] > 3 {
			key := C.CString(req.CacheKey)
			ok := C.zjs_forget(engine, key, 1)
			C.free(unsafe.Pointer(key))
			if ok == 0 {
				return fmt.Errorf("JavaScript worker could not reset scope")
			}
			delete(compiled, req.CacheKey)
			delete(failures, req.CacheKey)
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if len(encoded) > 32<<20 {
			encoded = []byte(`{"Error":"JavaScript result exceeds 32 MiB"}`)
		}
		if err = wire.Write(os.Stdout, encoded, false); err != nil {
			return err
		}
	}
}
func clearWorkerRequests() {
	for _, request := range workerRequests {
		if request != nil {
			C.zhttp_free(request)
		}
	}
	clear(workerRequests)
}
