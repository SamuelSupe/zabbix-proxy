package native

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSONToXMLPreservesValidXMLAndRegexComplexPattern(t *testing.T) {
	xmlOut, err := JSONToXML(`{"root":{"a":"1","b":"<tag>&"}}`)
	if err != nil {
		t.Fatalf("JSONToXML: %v", err)
	}
	if !strings.Contains(xmlOut, "<root>") || !strings.Contains(xmlOut, "&lt;tag&gt;&amp;") {
		t.Fatalf("unexpected JSONToXML output: %q", xmlOut)
	}
	// Pattern with deep repetition exercises PCRE2 matching cleanly.
	groups, err := Regex(`^(a+)+b$`, strings.Repeat("a", 24)+"b")
	if err != nil || len(groups) == 0 {
		t.Fatalf("Regex failed: groups=%v err=%v", groups, err)
	}
}

func TestScriptHTTPTextCapsUTF8ExpansionAt32MiB(t *testing.T) {
	// 12 MiB of invalid 0x80 bytes expands 3x to 36 MiB (> 32 MiB) when normalized to U+FFFD.
	payload := make([]byte, 12<<20)
	for i := range payload {
		payload[i] = 0x80
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	rt := NewJavaScriptRuntime()
	defer rt.Close()
	code := `var r = new HttpRequest(); return r.get(` + `"` + srv.URL + `"` + `);`
	_, _, err := rt.Run(context.Background(), "http-expand-cap", "1", code, "")
	if err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("expected 32 MiB UTF-8 expansion error, got %v", err)
	}
}
