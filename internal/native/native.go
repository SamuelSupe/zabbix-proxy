package native

/*
#cgo pkg-config: openssl libcurl libpcre2-8 libxml-2.0
#cgo LDFLAGS: -lduktape
#include <stdlib.h>
#include "native.h"
*/
import "C"
import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime/cgo"
	"strings"
	"sync"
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
	Deadline           time.Time
	Context            context.Context
}
type Conn struct {
	ssl                       *C.zconn
	file                      *os.File
	Identity, Issuer, Subject string
	Protocol                  string
	mu                        sync.Mutex
	deadline                  *time.Timer
	closed                    bool
	stopContext               func() bool
}

//export zlookup_psk
func zlookup_psk(handle C.uintptr_t, identity *C.char, out *C.uchar, capacity C.uint) C.uint {
	key := cgo.Handle(handle).Value().(map[string]string)[C.GoString(identity)]
	n := hex.DecodedLen(len(key))
	if n < 16 || n > 256 || n > int(capacity) {
		return 0
	}
	if _, err := hex.Decode(unsafe.Slice((*byte)(unsafe.Pointer(out)), n), []byte(key)); err != nil {
		return 0
	}
	return C.uint(n)
}

func TLS(tcp *net.TCPConn, c TLSConfig, server bool) (*Conn, error) {
	f, e := tcp.File()
	tcp.Close()
	if e != nil {
		return nil, e
	}
	syscall.SetNonblock(int(f.Fd()), false)
	conn := &Conn{file: f}
	deadline := c.Deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(10 * time.Second)
	}
	// tcp.File detaches Go's deadline handling. Shutdown interrupts blocking
	// OpenSSL I/O at the original absolute deadline, including a stalled handshake.
	conn.deadline = time.AfterFunc(time.Until(deadline), conn.Interrupt)
	if c.Context != nil {
		conn.stopContext = context.AfterFunc(c.Context, conn.Interrupt)
	}
	success := false
	defer func() {
		if !success {
			conn.Close()
		}
	}()
	tv := syscall.NsecToTimeval(int64(time.Until(deadline)))
	syscall.SetsockoptTimeval(int(f.Fd()), syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	syscall.SetsockoptTimeval(int(f.Fd()), syscall.SOL_SOCKET, syscall.SO_SNDTIMEO, &tv)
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
		C.zconfig_key(cfg, id, (*C.uchar)(unsafe.Pointer(&b[0])), C.int(len(b)))
		C.free(unsafe.Pointer(id))
	}
	ca, crl, cert, key, id := C.CString(c.CA), C.CString(c.CRL), C.CString(c.Cert), C.CString(c.Key), C.CString(c.ClientIdentity)
	defer C.free(unsafe.Pointer(ca))
	defer C.free(unsafe.Pointer(crl))
	defer C.free(unsafe.Pointer(cert))
	defer C.free(unsafe.Pointer(key))
	defer C.free(unsafe.Pointer(id))
	mode := 0
	if server {
		mode = 1
	}
	var err *C.char
	z := C.zconnect(C.int(f.Fd()), C.int(mode), ca, crl, cert, key, id, cfg, &err)
	if z == nil {
		defer C.free(unsafe.Pointer(err))
		return nil, fmt.Errorf("TLS: %s", C.GoString(err))
	}
	conn.ssl = z
	conn.Identity, conn.Issuer, conn.Subject = C.GoString(C.zidentity(z)), C.GoString(C.zissuer(z)), C.GoString(C.zsubject(z))
	conn.Protocol = C.GoString(C.zprotocol(z))
	success = true
	return conn, nil
}
func (c *Conn) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	n := C.zread(c.ssl, unsafe.Pointer(&b[0]), C.int(len(b)))
	if n <= 0 {
		return 0, io.EOF
	}
	return int(n), nil
}
func (c *Conn) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	n := C.zwrite(c.ssl, unsafe.Pointer(&b[0]), C.int(len(b)))
	if n <= 0 {
		return 0, fmt.Errorf("TLS write failed")
	}
	return int(n), nil
}

// Interrupt cancels blocking native I/O without freeing the active SSL object.
func (c *Conn) Interrupt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		syscall.Shutdown(int(c.file.Fd()), syscall.SHUT_RDWR)
	}
}
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.deadline != nil {
		c.deadline.Stop()
	}
	if c.stopContext != nil {
		c.stopContext()
	}
	if c.ssl != nil {
		C.zclose(c.ssl)
	}
	return c.file.Close()
}
func IsTLS(c *net.TCPConn) (bool, error) {
	raw, e := c.SyscallConn()
	if e != nil {
		return false, e
	}
	var b [1]byte
	var err error
	e = raw.Read(func(fd uintptr) bool {
		_, _, err = syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK)
		return err != syscall.EAGAIN && err != syscall.EWOULDBLOCK
	})
	if e != nil {
		return false, e
	}
	if err != nil {
		return false, err
	}
	return b[0] == 22, nil
}
func Regex(pattern, value string) ([]string, error) {
	groups, _, _, err := RegexAt(pattern, value, 0)
	return groups, err
}

// RegexAt matches the complete subject starting at a UTF-8 byte offset, so
// repeated matches retain lookbehind and anchor semantics of the original input.
func RegexAt(pattern, value string, offset int) ([]string, int, int, error) {
	if offset < 0 || offset > len(value) {
		return nil, 0, 0, fmt.Errorf("invalid regex offset")
	}
	p, v := C.CString(pattern), C.CString(value)
	defer C.free(unsafe.Pointer(p))
	defer C.free(unsafe.Pointer(v))
	var count C.int
	var begin, end C.size_t
	var problem *C.char
	groups := C.zregex_at(p, v, C.size_t(len(value)), C.size_t(offset), &begin, &end, &count, &problem)
	if problem != nil {
		defer C.free(unsafe.Pointer(problem))
		return nil, 0, 0, fmt.Errorf("PCRE2: %s", C.GoString(problem))
	}
	if groups == nil {
		return nil, 0, 0, nil
	}
	defer C.zstrings_free(groups, count)
	result := make([]string, int(count))
	for i, capture := range unsafe.Slice(groups, int(count)) {
		result[i] = C.GoString(capture)
	}
	return result, int(begin), int(end), nil
}

func XPath(value, path string) (string, error) {
	result, _, err := XPathResult(value, path)
	return result, err
}

// XPathResult distinguishes an empty node set from an empty scalar string.
func XPathResult(value, path string) (string, bool, error) {
	v, p := C.CString(value), C.CString(path)
	defer C.free(unsafe.Pointer(v))
	defer C.free(unsafe.Pointer(p))
	var err *C.char
	var empty C.int
	r := C.zxpath(v, C.int(len(value)), p, &empty, &err)
	if r == nil {
		defer C.free(unsafe.Pointer(err))
		return "", false, fmt.Errorf("XPath: %s", C.GoString(err))
	}
	defer C.free(unsafe.Pointer(r))
	return C.GoString(r), empty != 0, nil
}

type JSRequest struct {
	Code, Value, CacheKey, Generation string
	Prune                             bool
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
	compiled := map[string]string{}
	failures := 0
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
		workerCreated = 0
		workerLogs = nil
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
		}
		if engine != nil {
			if req.Prune {
				keep := map[string]bool{req.CacheKey: true}
				for _, key := range req.Keys {
					keep[key] = true
				}
				for key := range compiled {
					if !keep[key] {
						c := C.CString(key)
						C.zjs_forget(engine, c)
						C.free(unsafe.Pointer(c))
						delete(compiled, key)
					}
				}
			}
			signature := req.Generation + "\x00" + req.Code
			if compiled[req.CacheKey] != signature {
				key := C.CString(req.CacheKey)
				C.zjs_forget(engine, key)
				C.free(unsafe.Pointer(key))
				compiled[req.CacheKey] = signature
			}
			code, value, key := C.CString(req.Code), C.CString(req.Value), C.CString(req.CacheKey)
			var problem *C.char
			var discard C.int
			result := C.zjs_eval(engine, key, code, value, &discard, &execution, &problem)
			C.free(unsafe.Pointer(code))
			C.free(unsafe.Pointer(value))
			C.free(unsafe.Pointer(key))
			out.Discard = discard != 0
			out.Logs = workerLogs
			if problem != nil {
				out.Error = C.GoString(problem)
				C.free(unsafe.Pointer(problem))
			}
			if result != nil {
				out.Value, err = javascriptText(C.GoString(result))
				C.free(unsafe.Pointer(result))
				if err != nil {
					out.Error = err.Error()
				}
			}
		}
		if execution == 2 {
			failures++
		} else if execution == 1 {
			failures = 0
		}
		// The supported native releases test error_count > 3, so the fourth
		// consecutive call failure invalidates the VM; compilation is separate.
		if failures > 3 {
			C.zjs_free(engine)
			engine = nil
			clearWorkerRequests()
			failures = 0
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
	workerRequests = nil
	workerLogBytes = 0
	workerLogs = nil
}
