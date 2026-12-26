package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAuditEN1_ScriptHTTPSSRFProxyAndRedirectHardening(t *testing.T) {
	var worker JavaScriptRuntime
	defer worker.Close()
	ctx := t.Context()

	// 1. Always-blocked SSRF destinations (metadata, unspecified, multicast, broadcast,
	//    IPv4-compatible IPv6, IPv4-mapped metadata, NAT64 metadata, AWS IPv6 IMDS)
	//    must fail even without ZABBIX_PROXY_JAVASCRIPT_HTTP_ORIGINS set.
	blockedURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://0.0.0.0:80/",
		"http://100.100.100.200/latest/meta-data/",
		"http://224.0.0.1/",
		"http://255.255.255.255/",
		"http://[::]/",
		"http://[fd00:ec2::254]/",
		"http://[::ffff:169.254.169.254]/",
		"http://[::169.254.169.254]/",
		"http://[64:ff9b::169.254.169.254]/",
	}
	for _, target := range blockedURLs {
		got, _, err := worker.Run(ctx, "ssrf", "1", `try { new HttpRequest().get(value); return "ALLOWED"; } catch (e) { return e.message; }`, target)
		if err != nil {
			t.Fatalf("target %s: worker error %v", target, err)
		}
		if !strings.Contains(got, "HTTP request failed:") {
			t.Fatalf("target %s was not blocked: got %q", target, got)
		}
	}

	// 2. Proxy scheme, target scheme, and CRLF/NUL validation.
	for _, tc := range []struct {
		name string
		code string
		want string
	}{
		{"socks5-proxy", `var r=new HttpRequest(); r.setProxy("socks5://127.0.0.1:1080"); r.get("http://127.0.0.1:1/");`, "http or https scheme"},
		{"socks4-proxy", `var r=new HttpRequest(); r.setProxy("socks4://127.0.0.1:1080"); r.get("http://127.0.0.1:1/");`, "http or https scheme"},
		{"file-proxy", `var r=new HttpRequest(); r.setProxy("file:///etc/passwd"); r.get("http://127.0.0.1:1/");`, "http or https scheme"},
		{"crlf-proxy", `var r=new HttpRequest(); r.setProxy("http://127.0.0.1:8080\r\nX-Evil: 1"); r.get("http://127.0.0.1:1/");`, "invalid HTTP proxy URL"},
		{"file-target", `new HttpRequest().get("file:///etc/passwd");`, "invalid HTTP URL"},
		{"crlf-target", `new HttpRequest().get("http://127.0.0.1/a\r\nb");`, "invalid HTTP URL"},
		{"nul-target", `new HttpRequest().get("http://127.0.0.1/a\u0000b");`, "invalid HTTP URL"},
		{"crlf-creds", `var r=new HttpRequest(); r.setHttpAuth(HTTPAUTH_BASIC, "u\r\nx", "p"); r.get("http://127.0.0.1:1/");`, "invalid HTTP credentials"},
	} {
		got, _, err := worker.Run(ctx, "validate-"+tc.name, "1", `try { `+tc.code+` return "ALLOWED"; } catch (e) { return e.message; }`, "")
		if err != nil {
			t.Fatalf("%s: worker error %v", tc.name, err)
		}
		if !strings.Contains(got, tc.want) {
			t.Fatalf("%s: got %q want substring %q", tc.name, got, tc.want)
		}
	}

	// 3. Redirect hardening: same-origin preserves credentials & headers; cross-origin
	//    strips HTTP Basic auth and sensitive headers; redirect loop & metadata redirect blocked.
	var sawCrossAuth, sawCrossCookie, sawCrossAPIKey, sawCrossTrace atomic.Value
	originB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawCrossAuth.Store(r.Header.Get("Authorization"))
		sawCrossCookie.Store(r.Header.Get("Cookie"))
		sawCrossAPIKey.Store(r.Header.Get("X-Api-Key"))
		sawCrossTrace.Store(r.Header.Get("X-Trace"))
		fmt.Fprint(w, "from-B")
	}))
	defer originB.Close()

	var sawSameAuth, sawSameCookie, sawSameAPIKey, sawSameTrace atomic.Value
	originA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/same-dest", http.StatusFound)
		case "/same-dest":
			sawSameAuth.Store(r.Header.Get("Authorization"))
			sawSameCookie.Store(r.Header.Get("Cookie"))
			sawSameAPIKey.Store(r.Header.Get("X-Api-Key"))
			sawSameTrace.Store(r.Header.Get("X-Trace"))
			fmt.Fprint(w, "from-A-same")
		case "/cross":
			http.Redirect(w, r, originB.URL+"/dest", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/to-imds":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer originA.Close()

	redirectScript := `
		var r = new HttpRequest();
		r.setHttpAuth(HTTPAUTH_BASIC, "alice", "secret");
		r.addHeader("Cookie: sid=topsecret");
		r.addHeader("X-Api-Key: key-123");
		r.addHeader("X-Trace: trace-ok");
		return r.get(value);
	`
	got, _, err := worker.Run(ctx, "redir-same", "1", redirectScript, originA.URL+"/same")
	if err != nil || got != "from-A-same" {
		t.Fatalf("same-origin redirect failed: got %q err %v", got, err)
	}
	if !strings.HasPrefix(sawSameAuth.Load().(string), "Basic ") || sawSameCookie.Load() != "sid=topsecret" || sawSameAPIKey.Load() != "key-123" || sawSameTrace.Load() != "trace-ok" {
		t.Fatalf("same-origin redirect dropped expected auth/headers: auth=%q cookie=%q key=%q trace=%q",
			sawSameAuth.Load(), sawSameCookie.Load(), sawSameAPIKey.Load(), sawSameTrace.Load())
	}

	got, _, err = worker.Run(ctx, "redir-cross", "1", redirectScript, originA.URL+"/cross")
	if err != nil || got != "from-B" {
		t.Fatalf("cross-origin redirect failed: got %q err %v", got, err)
	}
	if sawCrossAuth.Load() != "" || sawCrossCookie.Load() != "" || sawCrossAPIKey.Load() != "" {
		t.Fatalf("cross-origin redirect leaked credentials: auth=%q cookie=%q key=%q",
			sawCrossAuth.Load(), sawCrossCookie.Load(), sawCrossAPIKey.Load())
	}
	if sawCrossTrace.Load() != "trace-ok" {
		t.Fatalf("cross-origin redirect dropped benign header: trace=%q", sawCrossTrace.Load())
	}

	got, _, err = worker.Run(ctx, "redir-loop", "1", `try { new HttpRequest().get(value); return "ALLOWED"; } catch (e) { return e.message; }`, originA.URL+"/loop")
	if err != nil || !strings.Contains(got, "maximum redirects exceeded") {
		t.Fatalf("redirect loop not bounded: got %q err %v", got, err)
	}

	got, _, err = worker.Run(ctx, "redir-imds", "1", `try { new HttpRequest().get(value); return "ALLOWED"; } catch (e) { return e.message; }`, originA.URL+"/to-imds")
	if err != nil || !strings.Contains(got, "HTTP request failed:") {
		t.Fatalf("redirect to IMDS not blocked: got %q err %v", got, err)
	}

	// 4. Direct redirect policy checks: HTTPS->HTTP downgrade, scheme-relative cross-origin, CRLF.
	httpsOrigin, _ := url.Parse("https://api.example.com:443/v1")
	if _, _, _, err := resolveScriptHTTPRedirect(httpsOrigin, canonicalOrigin(httpsOrigin), "http://api.example.com/v2"); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected HTTPS->HTTP downgrade rejection, got %v", err)
	}
	if _, _, _, err := resolveScriptHTTPRedirect(httpsOrigin, canonicalOrigin(httpsOrigin), "file:///etc/passwd"); err == nil {
		t.Fatal("expected file:// redirect rejection")
	}
	if _, _, _, err := resolveScriptHTTPRedirect(httpsOrigin, canonicalOrigin(httpsOrigin), "https://api.example.com/ok\r\nX: 1"); err == nil {
		t.Fatal("expected CRLF redirect rejection")
	}
	_, _, cross, err := resolveScriptHTTPRedirect(httpsOrigin, canonicalOrigin(httpsOrigin), "https://api.example.com/v2")
	if err != nil || cross {
		t.Fatalf("default :443 vs omitted port should be same-origin: cross=%v err=%v", cross, err)
	}
	_, _, cross, err = resolveScriptHTTPRedirect(httpsOrigin, canonicalOrigin(httpsOrigin), "//other.example.com/v2")
	if err != nil || !cross {
		t.Fatalf("scheme-relative other host must be cross-origin: cross=%v err=%v", cross, err)
	}
}

func TestAuditEN2_ScriptBridgeAndCodecSizeLimits(t *testing.T) {
	// 1. Direct Go bridge limits (fast, covers btoa/atob/md5/sha256/hmac/http.request > 32 MiB).
	big25 := strings.Repeat("a", 25<<20) // base64 is 33.3 MiB > 32 MiB
	raw25, _ := json.Marshal(big25)
	if _, err := javascriptCall("btoa", []json.RawMessage{raw25}); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("btoa allowed >32 MiB output: %v", err)
	}
	big33 := strings.Repeat("b", (33<<20)+1)
	raw33, _ := json.Marshal(big33)
	if _, err := javascriptCall("md5", []json.RawMessage{raw33}); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("md5 allowed >32 MiB input: %v", err)
	}
	if _, err := javascriptCall("sha256", []json.RawMessage{raw33}); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("sha256 allowed >32 MiB input: %v", err)
	}
	shortKey, _ := json.Marshal("k")
	if _, err := javascriptCall("hmac", []json.RawMessage{json.RawMessage(`"sha256"`), shortKey, raw33}); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("hmac allowed >32 MiB input: %v", err)
	}

	// 2. End-to-end worker test: oversized btoa and >48 MiB bridge payload are rejected
	//    cleanly without crashing or killing the worker process.
	var worker JavaScriptRuntime
	defer worker.Close()
	ctx := t.Context()
	if _, _, err := worker.Run(ctx, "alive", "1", "marker = 11; return marker;", ""); err != nil {
		t.Fatal(err)
	}
	pid := worker.cmd.Process.Pid

	got, _, err := worker.Run(ctx, "big-btoa", "1", `
		var s = "a";
		for (var i = 0; i < 24; i++) { s += s; } // 16 MiB
		s = s + s.slice(0, 9 * 1024 * 1024);     // 25 MiB -> 33.3 MiB base64
		try { btoa(s); return "ALLOWED"; } catch (e) { return e.message; }
	`, "")
	if err != nil || !strings.Contains(got, "32 MiB") {
		t.Fatalf("oversized btoa: got %q err %v", got, err)
	}
	if worker.cmd == nil || worker.cmd.Process.Pid != pid {
		t.Fatal("oversized btoa killed worker")
	}

	got, _, err = worker.Run(ctx, "big-bridge", "1", `
		var s = "a";
		for (var i = 0; i < 25; i++) { s += s; } // 32 MiB
		s = s + s.slice(0, 17 * 1024 * 1024);    // 49 MiB > 48 MiB JS_BRIDGE_LIMIT
		try { Zabbix.log(4, s); return "ALLOWED"; } catch (e) { return e.message; }
	`, "")
	if err != nil || !strings.Contains(got, "48 MiB") {
		t.Fatalf("oversized bridge call: got %q err %v", got, err)
	}
	if worker.cmd == nil || worker.cmd.Process.Pid != pid {
		t.Fatal("oversized bridge call killed worker")
	}
	got, _, err = worker.Run(ctx, "alive", "2", "return marker;", "")
	if err != nil || got != "11" {
		t.Fatalf("worker unhealthy after bridge rejection: got %q err %v", got, err)
	}
}

func TestAuditEN3_XMLJSONExpansionAndScalarLimits(t *testing.T) {
	// 1. XMLToJSON: 6 MiB of '<' inside CDATA expands 6x to 36 MiB JSON (\u003c) and
	//    must be rejected before json.Marshal allocates an unbounded buffer.
	cdata := "<r><![CDATA[" + strings.Repeat("<", 6<<20) + "]]></r>"
	if _, err := XMLToJSON(cdata); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("XMLToJSON allowed >32 MiB expanded JSON: %v", err)
	}

	// 2. JSONToXML: >500,000 attributes across few elements must hit complexity limit.
	var sb strings.Builder
	sb.WriteString(`{"r":{"c":[`)
	for i := range 501 {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteByte('{')
		for j := range 1000 {
			if j > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `"@a%d":"1"`, j)
		}
		sb.WriteByte('}')
	}
	sb.WriteString(`]}}`)
	if _, err := JSONToXML(sb.String()); err == nil || !strings.Contains(err.Error(), "complexity") {
		t.Fatalf("JSONToXML allowed >500k attributes: %v", err)
	}

	// 3. JSONToXML: non-scalar @attr and #text values must be rejected, scalars accepted.
	for _, bad := range []string{
		`{"r":{"@a":{"nested":1}}}`,
		`{"r":{"@a":[1,2]}}`,
		`{"r":{"#text":{"nested":1}}}`,
		`{"r":{"#text":[1,2]}}`,
	} {
		if got, err := JSONToXML(bad); err == nil {
			t.Fatalf("JSONToXML accepted non-scalar %s -> %q", bad, got)
		}
	}
	got, err := JSONToXML(`{"r":{"@n":42,"@b":true,"#text":"ok"}}`)
	if err != nil || got != `<r b="true" n="42">ok</r>` {
		t.Fatalf("JSONToXML scalar round-trip failed: got %q err %v", got, err)
	}
}

func TestAuditEN4_JavaScriptBuiltinTamperingAndProtoHeader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["__proto__"] = []string{"polluted"}
		w.Header().Set("X-Safe", "yes")
		fmt.Fprint(w, "hello-body")
	}))
	defer server.Close()

	var worker JavaScriptRuntime
	defer worker.Close()
	got, _, err := worker.Run(t.Context(), "tamper", "1", `
		var origToString = Object.prototype.toString;
		var origHasOwn = Object.prototype.hasOwnProperty;
		var origGetProto = Object.getPrototypeOf;

		// Attempt to hijack globals and pollute Object.prototype / Array.prototype.
		Uint8Array = function(x) { return { hijacked: true, raw: x }; };
		JSON.stringify = function() { throw new Error("hijacked stringify"); };
		JSON.parse = function() { throw new Error("hijacked parse"); };
		String = function() { return "hijacked-string"; };
		Array.prototype.push = function() { throw new Error("hijacked push"); };
		Object.prototype.error = "injected-error";
		Object.defineProperty(Object.prototype, "body", {
			set: function() { throw new Error("hijacked body setter"); },
			configurable: true
		});

		var buf = atob("AQID");
		if (origToString.call(buf) !== "[object Uint8Array]" || buf.length !== 3 || buf[0] !== 1 || buf[2] !== 3) {
			return "BAD_ATOB:" + origToString.call(buf);
		}
		if (btoa("abc") !== "YWJj") {
			return "BAD_BTOA";
		}
		if (XML.toJson("<a/>") !== "{\"a\":null}") {
			return "BAD_XML";
		}

		var req = new HttpRequest();
		req.addHeader("X-Req: 1");
		var body = req.get(value);
		if (body !== "hello-body") {
			return "BAD_BODY:" + body;
		}
		var h = req.getHeaders();
		if (origGetProto(h) !== Object.prototype) {
			return "PROTO_MUTATED";
		}
		if (!origHasOwn.call(h, "__proto__") || h["__proto__"] !== "polluted") {
			return "MISSING_OWN_PROTO_HEADER";
		}
		if (h["X-Safe"] !== "yes") {
			return "MISSING_SAFE_HEADER";
		}
		return "OK";
	`, server.URL)
	if err != nil || got != "OK" {
		t.Fatalf("tampering hardening failed: got %q err %v", got, err)
	}
}

func TestAuditEN14_CacheKeyRejectsNUL(t *testing.T) {
	var worker JavaScriptRuntime
	defer worker.Close()
	ctx := t.Context()

	if _, _, err := worker.Run(ctx, "k", "1", "marker = 99; return marker;", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := worker.Run(ctx, "k\x00evil", "1", "marker = 1; return marker;", ""); err == nil || !strings.Contains(err.Error(), "invalid JavaScript cache key") {
		t.Fatalf("expected NUL cache key rejection, got %v", err)
	}
	// Verify key "k" was untouched.
	got, _, err := worker.Run(ctx, "k", "2", "return marker;", "")
	if err != nil || got != "99" {
		t.Fatalf("key k corrupted by NUL key attempt: got %q err %v", got, err)
	}
	// Verify Prune filters out NUL-containing keys so "k\x00evil" cannot keep "k" alive.
	worker.Prune([]string{"k\x00evil"})
	if _, _, err := worker.Run(ctx, "other", "1", "return 1;", ""); err != nil {
		t.Fatal(err)
	}
	got, _, err = worker.Run(ctx, "k", "3", "return typeof marker;", "")
	if err != nil || got != "undefined" {
		t.Fatalf("NUL key in Prune preserved key k: got %q err %v", got, err)
	}
}
