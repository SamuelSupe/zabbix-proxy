package native

/*
#include <stdlib.h>
#include "native.h"
*/
import "C"

import (
	"crypto"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

//go:embed javascript.js
var javascriptObjects string
var workerRequests = map[int]*C.zhttp{}
var workerNextRequest int
var workerOffline bool

const scriptHTTPOrigins = "ZABBIX_PROXY_JAVASCRIPT_HTTP_ORIGINS"

func scriptHTTPOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), true
}

func allowedScriptHTTP(target, provisioned string) bool {
	origin, ok := scriptHTTPOrigin(target)
	if !ok || strings.ContainsAny(target, "\x00\r\n\\") {
		return false
	}
	for raw := range strings.SplitSeq(provisioned, ",") {
		if strings.TrimRight(strings.TrimSpace(raw), "/") == origin {
			return true
		}
	}
	return false
}

type scriptLog struct {
	Level   int
	Message string
}

var workerLogs []scriptLog
var workerLogBytes int

// Duktape returns supplementary characters as either UTF-8 or two CESU-8
// surrogate code units. Normalize before JSON encoding can replace their bytes.
func javascriptText(s string) (string, error) {
	var out strings.Builder
	for len(s) > 0 {
		if len(s) >= 3 && s[0] == 0xed && s[1] >= 0xa0 && s[1] <= 0xbf && s[2]&0xc0 == 0x80 {
			if s[1] >= 0xb0 || len(s) < 6 || s[3] != 0xed || s[4] < 0xb0 || s[4] > 0xbf || s[5]&0xc0 != 0x80 {
				return "", fmt.Errorf("cannot convert JavaScript return value to UTF-8")
			}
			high := rune(0xd000) | rune(s[1]&0x3f)<<6 | rune(s[2]&0x3f)
			low := rune(0xd000) | rune(s[4]&0x3f)<<6 | rune(s[5]&0x3f)
			out.WriteRune(utf16.DecodeRune(high, low))
			s = s[6:]
			continue
		}
		r, size := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			return "", fmt.Errorf("cannot convert JavaScript return value to UTF-8")
		}
		out.WriteString(s[:size])
		s = s[size:]
	}
	return out.String(), nil
}

func jsBinary(raw json.RawMessage) ([]byte, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []byte(text), nil
	}
	var values []int
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("expected binary data")
	}
	out := make([]byte, len(values))
	for i, n := range values {
		if n < 0 || n > 255 {
			return nil, fmt.Errorf("invalid binary byte")
		}
		out[i] = byte(n)
	}
	return out, nil
}
func jsText(raw json.RawMessage) string { var text string; _ = json.Unmarshal(raw, &text); return text }

//export zjs_call_go
func zjs_call_go(payload *C.char) *C.char {
	var request struct {
		Op   string
		Args []json.RawMessage
	}
	result := map[string]any{}
	if err := json.Unmarshal([]byte(C.GoString(payload)), &request); err != nil {
		result["error"] = "invalid native bridge request"
	} else {
		value, err := javascriptCall(request.Op, request.Args)
		if err != nil {
			result["error"] = err.Error()
		} else {
			result["value"] = value
		}
	}
	body, err := json.Marshal(result)
	if err != nil {
		body = []byte(`{"error":"native result encoding failed"}`)
	}
	// Duktape uses UTF-16 strings. ASCII JSON carries non-BMP characters across
	// the C boundary without treating CESU-8 surrogate bytes as invalid UTF-8.
	var ascii strings.Builder
	for _, r := range string(body) {
		if r < 128 {
			ascii.WriteRune(r)
		} else if r <= 65535 {
			fmt.Fprintf(&ascii, "\\u%04x", r)
		} else {
			a, b := utf16.EncodeRune(r)
			fmt.Fprintf(&ascii, "\\u%04x\\u%04x", a, b)
		}
	}
	return C.CString(ascii.String())
}
func javascriptCall(op string, args []json.RawMessage) (any, error) {
	arg := func(i int) json.RawMessage {
		if i >= len(args) {
			return nil
		}
		return args[i]
	}
	text := func(i int) string { return jsText(arg(i)) }
	switch op {
	case "log":
		var level int
		_ = json.Unmarshal(arg(0), &level)
		workerLogs = append(workerLogs, scriptLog{level, text(1)})
		workerLogBytes += len(text(1))
		if workerLogBytes > 8<<20 {
			return nil, fmt.Errorf("JavaScript logs exceed 8 MiB")
		}
		return nil, nil
	case "sleep":
		var delay float64
		if json.Unmarshal(arg(0), &delay) != nil || delay < 0 || delay > 4294967295 {
			return nil, fmt.Errorf("invalid script sleep delay")
		}
		time.Sleep(time.Duration(uint64(delay)) * time.Millisecond)
		return nil, nil
	case "xml.toJson":
		return XMLToJSON(text(0))
	case "xml.fromJson":
		return JSONToXML(text(0))
	case "xml.query":
		value, path := C.CString(text(0)), C.CString(text(1))
		defer C.free(unsafe.Pointer(value))
		defer C.free(unsafe.Pointer(path))
		var empty C.int
		var problem *C.char
		result := C.zxpath(value, C.int(len(text(0))), path, &empty, &problem)
		if problem != nil {
			defer C.free(unsafe.Pointer(problem))
			return nil, fmt.Errorf("XPath: %s", C.GoString(problem))
		}
		if result == nil {
			return nil, fmt.Errorf("XPath failed")
		}
		defer C.free(unsafe.Pointer(result))
		if empty != 0 {
			return nil, nil
		}
		return C.GoString(result), nil

	case "btoa":
		value, err := jsBinary(arg(0))
		if err != nil {
			return nil, err
		}
		return base64.StdEncoding.EncodeToString(value), nil
	case "atob":
		decoded, err := base64.StdEncoding.DecodeString(text(0))
		if err != nil {
			return nil, fmt.Errorf("invalid base64")
		}
		values := make([]int, len(decoded))
		for i, b := range decoded {
			values[i] = int(b)
		}
		return values, nil
	case "md5", "sha256":
		value, err := jsBinary(arg(0))
		if err != nil {
			return nil, err
		}
		if op == "md5" {
			sum := md5.Sum(value)
			return hex.EncodeToString(sum[:]), nil
		}
		sum := sha256.Sum256(value)
		return hex.EncodeToString(sum[:]), nil
	case "hmac":
		key, err := jsBinary(arg(1))
		if err != nil {
			return nil, err
		}
		data, err := jsBinary(arg(2))
		if err != nil {
			return nil, err
		}
		var algorithm func() hash.Hash
		switch text(0) {
		case "md5":
			algorithm = md5.New
		case "sha256":
			algorithm = sha256.New
		default:
			return nil, fmt.Errorf("unsupported HMAC hash")
		}
		sum := hmac.New(algorithm, key)
		sum.Write(data)
		return hex.EncodeToString(sum.Sum(nil)), nil
	case "sign":
		if text(0) != "sha256" {
			return nil, fmt.Errorf("only SHA-256 RSA signatures are supported")
		}
		data, err := jsBinary(arg(2))
		if err != nil {
			return nil, err
		}
		encoded := strings.ReplaceAll(text(1), `\n`, "\n")
		var unquoted string
		if json.Unmarshal([]byte(encoded), &unquoted) == nil {
			encoded = unquoted
		}
		block, _ := pem.Decode([]byte(encoded))
		if block == nil {
			return nil, fmt.Errorf("invalid RSA private key")
		}
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			generic, e := x509.ParsePKCS8PrivateKey(block.Bytes)
			if e != nil {
				return nil, fmt.Errorf("invalid RSA private key")
			}
			var ok bool
			key, ok = generic.(*rsa.PrivateKey)
			if !ok {
				return nil, fmt.Errorf("private key is not RSA")
			}
		}
		sum := sha256.Sum256(data)
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			return nil, err
		}
		return base64.StdEncoding.EncodeToString(signature), nil
	case "http.new":
		if workerOffline {
			return nil, fmt.Errorf("HTTP is disabled for this JavaScript invocation")
		}
		if len(workerRequests) >= 10 {
			return nil, fmt.Errorf("at most ten HttpRequest objects are allowed")
		}
		request := C.zhttp_new()
		if request == nil {
			return nil, fmt.Errorf("cannot allocate HttpRequest")
		}
		workerNextRequest++
		workerRequests[workerNextRequest] = request
		return workerNextRequest, nil
	case "http.request":
		var id, auth int
		if json.Unmarshal(arg(0), &id) != nil || workerRequests[id] == nil || json.Unmarshal(arg(6), &auth) != nil || auth < 0 || auth > 15 {
			return nil, fmt.Errorf("invalid HTTP object or authentication")
		}
		var headers []string
		if json.Unmarshal(arg(4), &headers) != nil {
			return nil, fmt.Errorf("invalid HTTP headers")
		}
		headerBytes := 0
		for _, header := range headers {
			headerBytes += len(header) + 1
			if headerBytes > 128<<10 || strings.ContainsAny(header, "\x00\r\n") {
				return nil, fmt.Errorf("invalid HTTP header or header size")
			}
		}
		hasData := string(arg(3)) != "null"
		data := []byte(nil)
		var err error
		if hasData {
			data, err = jsBinary(arg(3))
			if err != nil {
				return nil, err
			}
		}
		if len(headers) == 0 && hasData {
			kind := "text/plain"
			if json.Valid(data) {
				kind = "application/json"
			}
			headers = []string{"Content-Type: " + kind}
		}
		var pointers []*C.char
		cstr := func(s string) *C.char { p := C.CString(s); pointers = append(pointers, p); return p }
		defer func() {
			for _, p := range pointers {
				C.free(unsafe.Pointer(p))
			}
		}()
		proxy := text(5)
		setProxy := 0
		if string(arg(5)) != "null" {
			setProxy = 1
		}
		present := 0
		if hasData {
			present = 1
		}
		var responseSize C.size_t
		var status C.long
		var responseHeaders, problem *C.char
		method := strings.ToUpper(text(1))
		if method == "" || strings.ContainsAny(method, "\x00\r\n \t") {
			return nil, fmt.Errorf("invalid HTTP method")
		}
		target := text(2)
		restricted := 0
		if origins, configured := os.LookupEnv(scriptHTTPOrigins); configured {
			if !allowedScriptHTTP(target, origins) || proxy != "" {
				return nil, fmt.Errorf("HTTP destination is outside the configured JavaScript network policy")
			}
			restricted = 1
		}
		response := C.zhttp_request(workerRequests[id], cstr(target), cstr(method), cstr(string(data)), C.size_t(len(data)), C.int(present), cstr(strings.Join(headers, "\n")), cstr(proxy), C.int(setProxy), C.int(restricted), C.long(auth), cstr(text(7)), cstr(text(8)), &responseSize, &status, &responseHeaders, &problem)
		if problem != nil {
			defer C.free(unsafe.Pointer(problem))
			return nil, fmt.Errorf("HTTP request failed: %s", C.GoString(problem))
		}
		if response == nil {
			return nil, fmt.Errorf("HTTP request failed")
		}
		defer C.free(unsafe.Pointer(response))
		defer C.free(unsafe.Pointer(responseHeaders))
		fields := map[string][]string{}
		for _, line := range strings.Split(C.GoString(responseHeaders), "\n") {
			if strings.HasPrefix(line, "HTTP/") {
				fields = map[string][]string{}
				continue
			}
			key, value, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
			if ok {
				key = textproto.CanonicalMIMEHeaderKey(key)
				fields[key] = append(fields[key], strings.TrimSpace(value))
			}
		}
		return map[string]any{"status": int64(status), "headers": fields, "body": C.GoStringN(response, C.int(responseSize))}, nil
	}
	return nil, fmt.Errorf("unsupported native script operation %s", strconv.Quote(op))
}
