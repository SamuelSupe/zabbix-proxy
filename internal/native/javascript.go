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
var workerDeadline time.Time
var workerHTTPShare *C.zhttp_share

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
		if allowed, ok := scriptHTTPOrigin(strings.TrimRight(strings.TrimSpace(raw), "/")); ok && allowed == origin {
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
	if utf8.ValidString(s) {
		return s, nil
	}
	var out strings.Builder
	out.Grow(len(s))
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
	if len(raw) >= 4 && raw[0] == '[' && raw[1] == '"' && raw[len(raw)-2] == '"' && raw[len(raw)-1] == ']' {
		encoded := raw[2 : len(raw)-2]
		out := make([]byte, base64.StdEncoding.DecodedLen(len(encoded)))
		n, err := base64.StdEncoding.Decode(out, encoded)
		if err != nil {
			return nil, fmt.Errorf("invalid binary data")
		}
		return out[:n], nil
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return nil, fmt.Errorf("expected string or binary buffer")
	}
	return []byte(text), nil
}
func jsText(raw json.RawMessage) string { var text string; _ = json.Unmarshal(raw, &text); return text }

type scriptHTTPResponse struct {
	Status  int64               `json:"status"`
	Headers map[string][]string `json:"headers"`
	body    *C.char
	size    C.size_t
}

//export zjs_call_go
func zjs_call_go(payload *C.char, size C.size_t, reply *C.zjs_reply) {
	var request struct {
		Op   string
		Args []json.RawMessage
	}
	result := map[string]any{}
	if uint64(size) > maxScriptBridgeBytes {
		result["error"] = "JavaScript native bridge request exceeds 48 MiB"
	} else if err := json.Unmarshal(unsafe.Slice((*byte)(unsafe.Pointer(payload)), int(size)), &request); err != nil {
		result["error"] = "invalid native bridge request"
	} else {
		value, err := javascriptCall(request.Op, request.Args)
		if err != nil {
			result["error"] = err.Error()
		} else {
			if response, ok := value.(scriptHTTPResponse); ok {
				text, textSize, err := scriptHTTPText(response.body, response.size)
				if err != nil {
					result["error"] = err.Error()
				} else {
					reply.text, reply.text_size = text, textSize
					result["value"] = value
				}
			} else {
				result["value"] = value
			}
		}
	}
	body, err := json.Marshal(result)
	if err != nil {
		if reply.text != nil {
			C.free(unsafe.Pointer(reply.text))
			reply.text, reply.text_size = nil, 0
		}
		body = []byte(`{"error":"native result encoding failed"}`)
	} else if len(body) > maxScriptBridgeBytes {
		if reply.text != nil {
			C.free(unsafe.Pointer(reply.text))
			reply.text, reply.text_size = nil, 0
		}
		body = []byte(`{"error":"JavaScript native bridge response exceeds 48 MiB"}`)
	}
	reply.json = C.CString(asciiJSON(body))
}

// JSON escapes supplementary characters as a pair of UTF-16 code units for Duktape.
func asciiJSON(body []byte) string {
	for i, b := range body {
		if b >= utf8.RuneSelf {
			var out strings.Builder
			out.Grow(len(body))
			out.Write(body[:i])
			const hex = "0123456789abcdef"
			escape := func(r rune) {
				out.WriteString("\\u")
				out.WriteByte(hex[r>>12])
				out.WriteByte(hex[r>>8&15])
				out.WriteByte(hex[r>>4&15])
				out.WriteByte(hex[r&15])
			}
			for rest := body[i:]; len(rest) > 0; {
				r, n := utf8.DecodeRune(rest)
				rest = rest[n:]
				switch {
				case r < utf8.RuneSelf:
					out.WriteByte(byte(r))
				case r <= 0xffff:
					escape(r)
				default:
					high, low := utf16.EncodeRune(r)
					escape(high)
					escape(low)
				}
			}
			return out.String()
		}
	}
	// C.CString copies the bytes before returning to C.
	return unsafe.String(unsafe.SliceData(body), len(body))
}

const maxScriptHTTPBytes = 32 << 20
const maxScriptBridgeBytes = 48 << 20

// Leave ordinary UTF-8 in the libcurl buffer. Match the old JSON bridge's
// replacement of invalid bytes and Duktape's surrogate-pair string semantics.
func scriptHTTPText(body *C.char, size C.size_t) (*C.char, C.size_t, error) {
	if uint64(size) > maxScriptHTTPBytes {
		C.free(unsafe.Pointer(body))
		return nil, 0, fmt.Errorf("HTTP response exceeds 32 MiB")
	}
	data := unsafe.Slice((*byte)(unsafe.Pointer(body)), int(size))
	for i := 0; i < len(data); {
		if data[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, n := utf8.DecodeRune(data[i:])
		if n == 4 || r == utf8.RuneError && n == 1 {
			out := make([]byte, 0, len(data))
			out = append(out, data[:i]...)
			for i < len(data) {
				r, n := utf8.DecodeRune(data[i:])
				i += n
				if n == 4 {
					if len(out)+6 > maxScriptHTTPBytes {
						C.free(unsafe.Pointer(body))
						return nil, 0, fmt.Errorf("HTTP response exceeds 32 MiB after UTF-8 normalization")
					}
					high, low := utf16.EncodeRune(r)
					for _, unit := range [...]rune{high, low} {
						out = append(out, byte(0xe0|unit>>12), byte(0x80|unit>>6&63), byte(0x80|unit&63))
					}
				} else {
					add := utf8.RuneLen(r)
					if add < 0 {
						add = 3
					}
					if len(out)+add > maxScriptHTTPBytes {
						C.free(unsafe.Pointer(body))
						return nil, 0, fmt.Errorf("HTTP response exceeds 32 MiB after UTF-8 normalization")
					}
					out = utf8.AppendRune(out, r)
				}
			}
			C.free(unsafe.Pointer(body))
			return (*C.char)(C.CBytes(out)), C.size_t(len(out)), nil
		}
		i += n
	}
	return body, size, nil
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
		msg := text(1)
		size := len(msg) + 64
		if len(workerLogs) >= 10000 {
			return nil, fmt.Errorf("JavaScript logs exceed 10000 entries")
		}
		if size > 8<<20-workerLogBytes {
			return nil, fmt.Errorf("JavaScript logs exceed 8 MiB")
		}
		workerLogs = append(workerLogs, scriptLog{level, msg})
		workerLogBytes += size
		return nil, nil
	case "sleep":
		var delay *float64
		if json.Unmarshal(arg(0), &delay) != nil || delay == nil || *delay < 0 || *delay > 4294967295 {
			return nil, fmt.Errorf("invalid script sleep delay")
		}
		duration := time.Duration(uint64(*delay)) * time.Millisecond
		if duration > time.Until(workerDeadline) {
			return nil, fmt.Errorf("JavaScript sleep exceeds execution deadline")
		}
		time.Sleep(duration)
		return nil, nil
	case "xml.toJson":
		return XMLToJSON(text(0))
	case "xml.fromJson":
		return JSONToXML(text(0))
	case "xml.query":
		result, empty, err := XPathResult(text(0), text(1))
		if err != nil || empty {
			return nil, err
		}
		return result, nil

	case "btoa":
		value, err := jsBinary(arg(0))
		if err != nil {
			return nil, err
		}
		if len(value) > maxScriptHTTPBytes || base64.StdEncoding.EncodedLen(len(value)) > maxScriptHTTPBytes {
			return nil, fmt.Errorf("base64 input exceeds 32 MiB")
		}
		return base64.StdEncoding.EncodeToString(value), nil
	case "atob":
		raw := text(0)
		if len(raw) > maxScriptBridgeBytes || base64.StdEncoding.DecodedLen(len(raw)) > maxScriptHTTPBytes+3 {
			return nil, fmt.Errorf("base64 input exceeds 32 MiB")
		}
		decoded, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid base64")
		}
		if len(decoded) > maxScriptHTTPBytes {
			return nil, fmt.Errorf("base64 output exceeds 32 MiB")
		}
		return decoded, nil
	case "md5", "sha256":
		value, err := jsBinary(arg(0))
		if err != nil {
			return nil, err
		}
		if len(value) > maxScriptHTTPBytes {
			return nil, fmt.Errorf("hash input exceeds 32 MiB")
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
		if len(key) > maxScriptHTTPBytes || len(data) > maxScriptHTTPBytes {
			return nil, fmt.Errorf("HMAC input exceeds 32 MiB")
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
		if len(data) > maxScriptHTTPBytes {
			return nil, fmt.Errorf("signature input exceeds 32 MiB")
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
		request := C.zhttp_new(workerHTTPShare)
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
			if len(data) > maxScriptHTTPBytes {
				return nil, fmt.Errorf("HTTP request body exceeds 32 MiB")
			}
		}
		if len(headers) == 0 && hasData {
			kind := "text/plain"
			if json.Valid(data) {
				kind = "application/json"
			}
			headers = []string{"Content-Type: " + kind}
		}
		proxy := text(5)
		setProxy := 0
		if string(arg(5)) != "null" {
			setProxy = 1
		}
		if setProxy == 1 {
			if err := validateScriptHTTPProxy(proxy); err != nil {
				return nil, err
			}
		}
		username, password := text(7), text(8)
		if strings.ContainsAny(username, "\x00\r\n") || strings.ContainsAny(password, "\x00\r\n") {
			return nil, fmt.Errorf("invalid HTTP credentials")
		}
		method := strings.ToUpper(text(1))
		if method == "" || strings.ContainsAny(method, "\x00\r\n \t") {
			return nil, fmt.Errorf("invalid HTTP method")
		}
		target := text(2)
		curURL, err := validateScriptHTTPTarget(target)
		if err != nil {
			return nil, err
		}
		restricted := 0
		if origins, configured := os.LookupEnv(scriptHTTPOrigins); configured {
			if !allowedScriptHTTP(target, origins) || proxy != "" {
				return nil, fmt.Errorf("HTTP destination is outside the configured JavaScript network policy")
			}
			restricted = 1
		}
		curOrigin := canonicalOrigin(curURL)
		for redirects := 0; ; redirects++ {
			timeout := time.Until(workerDeadline).Milliseconds()
			if timeout <= 0 {
				return nil, fmt.Errorf("HTTP request exceeds JavaScript execution deadline")
			}
			present := 0
			if hasData {
				present = 1
			}
			var responseSize C.size_t
			var status C.long
			var responseHeaders, problem *C.char
			cTarget := C.CString(target)
			cMethod := C.CString(method)
			cHeaders := C.CString(strings.Join(headers, "\n"))
			cProxy := C.CString(proxy)
			cUser := C.CString(username)
			cPass := C.CString(password)
			response := C.zhttp_request(workerRequests[id], cTarget, cMethod, (*C.char)(unsafe.Pointer(unsafe.SliceData(data))), C.size_t(len(data)), C.int(present), cHeaders, cProxy, C.int(setProxy), C.int(restricted), C.long(auth), cUser, cPass, C.long(timeout), C.long(min(5000, timeout)), &responseSize, &status, &responseHeaders, &problem)
			C.free(unsafe.Pointer(cTarget))
			C.free(unsafe.Pointer(cMethod))
			C.free(unsafe.Pointer(cHeaders))
			C.free(unsafe.Pointer(cProxy))
			C.free(unsafe.Pointer(cUser))
			C.free(unsafe.Pointer(cPass))
			if problem != nil {
				msg := C.GoString(problem)
				C.free(unsafe.Pointer(problem))
				return nil, fmt.Errorf("HTTP request failed: %s", msg)
			}
			if response == nil {
				return nil, fmt.Errorf("HTTP request failed")
			}
			rawHeaders := C.GoString(responseHeaders)
			C.free(unsafe.Pointer(responseHeaders))
			fields := map[string][]string{}
			for _, line := range strings.Split(rawHeaders, "\n") {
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
			if restricted == 0 && isRedirectStatus(status) {
				locations := fields["Location"]
				if len(locations) > 0 && locations[len(locations)-1] != "" {
					C.free(unsafe.Pointer(response))
					if redirects >= 10 {
						return nil, fmt.Errorf("HTTP request failed: maximum redirects exceeded")
					}
					nextURL, nextOrigin, crossOrigin, err := resolveScriptHTTPRedirect(curURL, curOrigin, locations[len(locations)-1])
					if err != nil {
						return nil, err
					}
					if crossOrigin {
						auth, username, password = 0, "", ""
						headers = stripCrossOriginHeaders(headers)
					}
					if status == 303 || ((status == 301 || status == 302) && method == "POST") {
						method = "GET"
						hasData = false
						data = nil
						headers = stripBodyHeaders(headers)
					}
					curURL = nextURL
					curOrigin = nextOrigin
					target = nextURL.String()
					continue
				}
			}
			return scriptHTTPResponse{int64(status), fields, response, responseSize}, nil
		}
	}
	return nil, fmt.Errorf("unsupported native script operation %s", strconv.Quote(op))
}

func validateScriptHTTPTarget(raw string) (*url.URL, error) {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n\\") {
		return nil, fmt.Errorf("invalid HTTP URL")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid HTTP URL")
	}
	return u, nil
}

func validateScriptHTTPProxy(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsAny(raw, "\x00\r\n\\") {
		return fmt.Errorf("invalid HTTP proxy URL")
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return fmt.Errorf("HTTP proxy must use http or https scheme")
		}
		return nil
	}
	u, err := url.Parse("http://" + raw)
	if err != nil || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid HTTP proxy URL")
	}
	return nil
}

func canonicalOrigin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host + ":" + port
}

func isRedirectStatus(status C.long) bool {
	return status == 301 || status == 302 || status == 303 || status == 307 || status == 308
}

func resolveScriptHTTPRedirect(curURL *url.URL, curOrigin, loc string) (*url.URL, string, bool, error) {
	if strings.ContainsAny(loc, "\x00\r\n\\") {
		return nil, "", false, fmt.Errorf("invalid HTTP redirect location")
	}
	nextURL, err := curURL.Parse(loc)
	if err != nil || (nextURL.Scheme != "http" && nextURL.Scheme != "https") || nextURL.Hostname() == "" {
		return nil, "", false, fmt.Errorf("invalid HTTP redirect location")
	}
	if curURL.Scheme == "https" && nextURL.Scheme != "https" {
		return nil, "", false, fmt.Errorf("HTTP redirect downgrade from HTTPS to HTTP is not permitted")
	}
	nextOrigin := canonicalOrigin(nextURL)
	return nextURL, nextOrigin, nextOrigin != curOrigin, nil
}

func stripCrossOriginHeaders(headers []string) []string {
	out := make([]string, 0, len(headers))
	for _, h := range headers {
		name, _, ok := strings.Cut(h, ":")
		if ok {
			switch textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name)) {
			case "Authorization", "Proxy-Authorization", "Cookie",
				"X-Api-Key", "Api-Key", "X-Auth-Token", "X-Access-Token",
				"Private-Token", "X-Csrf-Token", "X-Xsrf-Token":
				continue
			}
		}
		out = append(out, h)
	}
	return out
}

func stripBodyHeaders(headers []string) []string {
	out := make([]string, 0, len(headers))
	for _, h := range headers {
		name, _, ok := strings.Cut(h, ":")
		if ok {
			switch textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name)) {
			case "Content-Length", "Content-Type", "Transfer-Encoding":
				continue
			}
		}
		out = append(out, h)
	}
	return out
}
