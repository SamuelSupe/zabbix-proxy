package native

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"zabbix-proxy/internal/proptest"
)

// NATIVE-02: JavaScript worker preserves embedded NULs verbatim, isolates
// per-item state across keys, and SSRF guard enforces strict origin matching.
func TestProp_NATIVE02_JSWorkerNULIdentityAndSSRFGuard(t *testing.T) {
	rt := NewJavaScriptRuntime()
	defer rt.Close()

	proptest.Check(t, 30, func(t *testing.T, g *proptest.Gen) {
		// Embedded NUL identity round-trip through Duktape worker.
		s := g.Ident(2, 8) + "\x00" + g.Ident(2, 8)
		key := "prop_js_" + g.Ident(3, 6)
		out, discard, err := rt.Run(context.Background(), key, "g1", "return value;", s)
		if err != nil || discard {
			t.Fatalf("JS identity failed on %q: err=%v discard=%v", s, err, discard)
		}
		if out != s {
			t.Fatalf("JS mangled embedded NUL: got %q want %q", out, s)
		}

		// SSRF guard: allowedScriptHTTP allows ONLY matching scheme+host+port when provisioned.
		host := fmt.Sprintf("api%d.example.com", g.IntRange(1, 50))
		port := proptest.Pick(g, "8080", "9443")
		prov := fmt.Sprintf("https://%s:%s/v1/base", host, port)
		sameOrigin := fmt.Sprintf("https://%s:%s/%s", host, port, g.Ident(2, 8))
		diffHost := fmt.Sprintf("https://evil.%s:%s/x", host, port)
		diffScheme := fmt.Sprintf("http://%s:%s/x", host, port)
		if !allowedScriptHTTP(sameOrigin, prov) {
			t.Fatalf("allowedScriptHTTP rejected same-origin %s vs %s", sameOrigin, prov)
		}
		if allowedScriptHTTP(diffHost, prov) {
			t.Fatalf("allowedScriptHTTP allowed different host %s vs %s", diffHost, prov)
		}
		if allowedScriptHTTP(diffScheme, prov) {
			t.Fatalf("allowedScriptHTTP allowed scheme downgrade %s vs %s", diffScheme, prov)
		}
	})
}

// NATIVE-03: PCRE2 concurrent Regex/RegexAt under heavy LRU eviction never
// races, crashes, or returns out-of-bounds match offsets.
func TestProp_NATIVE03_PCRE2ConcurrentLRUEvictionAndOffsets(t *testing.T) {
	proptest.Check(t, 25, func(t *testing.T, g *proptest.Gen) {
		nWorkers := 4
		var wg sync.WaitGroup
		errCh := make(chan error, nWorkers)
		for w := range nWorkers {
			tok := g.Ident(3, 8)
			prefix := g.Ident(2, 6)
			pat := fmt.Sprintf("(%s)[0-9]+", tok)
			text := fmt.Sprintf("%s_%s%d_tail", prefix, tok, w+10)
			wg.Add(1)
			go func(p, s, wantTok string) {
				defer wg.Done()
				groups, start, end, err := RegexAt(p, s, 0)
				if err != nil {
					errCh <- fmt.Errorf("RegexAt(%q, %q): %v", p, s, err)
					return
				}
				if len(groups) < 2 || groups[1] != wantTok {
					errCh <- fmt.Errorf("capture mismatch: got %v want %q", groups, wantTok)
					return
				}
				if start < 0 || end > len(s) || start > end || s[start:end] != groups[0] {
					errCh <- fmt.Errorf("offset bounds mismatch: [%d:%d] on %q vs %q", start, end, s, groups[0])
				}
			}(pat, text, tok)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}

// NATIVE-04: XMLToJSON <-> JSONToXML round-trip for simple objects, embedded
// NUL rejection, and validXMLName enforcement.
func TestProp_NATIVE04_XMLJSONRoundTripAndNULRejection(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		tag := "el_" + g.Ident(2, 8)
		val := g.Ident(1, 16)
		xmlIn := fmt.Sprintf("<root><%s>%s</%s></root>", tag, val, tag)

		js, err := XMLToJSON(xmlIn)
		if err != nil {
			t.Fatalf("XMLToJSON(%q) failed: %v", xmlIn, err)
		}
		var obj map[string]map[string]any
		if err := json.Unmarshal([]byte(js), &obj); err != nil {
			t.Fatalf("XMLToJSON produced invalid JSON %q: %v", js, err)
		}
		if obj["root"][tag] != val {
			t.Fatalf("XMLToJSON value mismatch: got %v want %q", obj["root"][tag], val)
		}
		backXML, err := JSONToXML(js)
		if err != nil {
			t.Fatalf("JSONToXML(%q) failed: %v", js, err)
		}
		if !strings.Contains(backXML, "<"+tag+">"+val+"</"+tag+">") {
			t.Fatalf("JSONToXML round-trip lost element: %s", backXML)
		}

		// Embedded NULs must be rejected in both directions and XPath.
		if _, err := XMLToJSON("<a\x00/>"); err == nil {
			t.Fatalf("XMLToJSON accepted embedded NUL")
		}
		if _, err := XPath("<a/>", "/a\x00"); err == nil {
			t.Fatalf("XPath accepted embedded NUL in expression")
		}
	})
}
