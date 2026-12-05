package native

import (
	"context"
	"strings"
	"testing"
)

func TestJavaScriptCoercionErrorAndEmbeddedNUL(t *testing.T) {
	r := NewJavaScriptRuntime()
	defer r.Close()
	ctx := t.Context()

	// Coercion errors inside return values must fail execution instead of
	// succeeding with "TypeError: ..." text.
	if got, _, err := r.Run(ctx, "coerce", "1", `return Object.create(null);`, ""); err == nil {
		t.Fatalf("Object.create(null) coercion error succeeded with %q", got)
	}
	if got, _, err := r.Run(ctx, "coerce2", "1", `return { toString: function() { throw new Error("boom"); } };`, ""); err == nil {
		t.Fatalf("throwing toString succeeded with %q", got)
	}

	// Embedded NUL bytes must survive input and output across Go<->C.
	got, discard, err := r.Run(ctx, "nul", "1", `return value + "\u0000tail";`, "head\x00mid")
	if err != nil || discard || got != "head\x00mid\x00tail" {
		t.Fatalf("embedded NUL truncated: got=%q discard=%v err=%v", got, discard, err)
	}
}

func TestJavaScriptSleepAndAddHeaderValidation(t *testing.T) {
	r := NewJavaScriptRuntime()
	defer r.Close()
	ctx := t.Context()

	for _, expr := range []string{"null", "undefined", "NaN", "Infinity"} {
		if got, _, err := r.Run(ctx, "sleep-"+expr, "1", "Zabbix.sleep("+expr+"); return 'ok';", ""); err == nil {
			t.Fatalf("Zabbix.sleep(%s) unexpectedly succeeded with %q", expr, got)
		}
	}

	// Oversized addHeader must throw without poisoning _headerSize for later calls.
	got, _, err := r.Run(ctx, "hdr", "1", `
		var req = new HttpRequest();
		req.addHeader("X-Small: 1");
		var threw = false;
		try {
			req.addHeader("X-Big: " + new Array(131073).join("a"));
		} catch (e) {
			threw = true;
		}
		req.addHeader("X-After: 2");
		return threw ? "ok" : "no-throw";
	`, "")
	if err != nil || got != "ok" {
		t.Fatalf("addHeader budget corrupted after throw: got=%q err=%v", got, err)
	}
}

func TestAllowedScriptHTTPCaseInsensitiveOrigin(t *testing.T) {
	if !allowedScriptHTTP("https://API.Example.COM/path", "https://API.EXAMPLE.COM/") {
		t.Fatal("case-insensitive allowlist origin did not match")
	}
}

func TestXPathRejectsEmbeddedNULAndXMLToJSONBoundsAttributes(t *testing.T) {
	if _, err := XPath("<root/>", "/root\x00invalid"); err == nil {
		t.Fatal("XPath accepted embedded NUL byte")
	}
	var xmlDoc strings.Builder
	xmlDoc.WriteString("<root>")
	// 1000 elements * 505 attributes = 505,000 attribute tokens > 500,000 limit.
	var attrs strings.Builder
	for i := range 505 {
		attrs.WriteString(" a")
		attrs.WriteString(strings.Repeat("x", i%3+1))
		attrs.WriteByte(byte('0' + i%10))
		attrs.WriteByte(byte('a' + (i/10)%26))
		attrs.WriteByte(byte('a' + (i/260)%26))
		attrs.WriteString(`=""`)
	}
	elem := "<e" + attrs.String() + "/>"
	for range 1000 {
		xmlDoc.WriteString(elem)
	}
	xmlDoc.WriteString("</root>")
	if _, err := XMLToJSON(xmlDoc.String()); err == nil {
		t.Fatal("XMLToJSON did not count attributes against token limit")
	}
}

func TestJavaScriptRuntimeOversizedInputDoesNotCorruptWorker(t *testing.T) {
	r := NewJavaScriptRuntime()
	defer r.Close()
	if _, _, err := r.Run(context.Background(), "big", "1", "return value;", strings.Repeat("a", 33<<20)); err == nil {
		t.Fatal("expected oversized input error")
	}
	got, _, err := r.Run(context.Background(), "ok", "1", "return value;", "healthy")
	if err != nil || got != "healthy" {
		t.Fatalf("worker unhealthy after oversized input: got=%q err=%v", got, err)
	}
}
