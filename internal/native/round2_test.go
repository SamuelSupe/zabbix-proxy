package native

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func TestJSResultOver32MiBRejectedCleanly(t *testing.T) {
	r := NewJavaScriptRuntime()
	defer r.Close()
	// Construct a string exceeding 32 MiB inside JS (fits within Duktape's 64 MiB heap)
	// and verify native.c rejects it cleanly before malloc without poisoning the worker.
	script := `var s = "a"; for (var i = 0; i < 25; i++) s = s + s; return s + "x";`
	if got, _, err := r.Run(t.Context(), "huge-out", "1", script, ""); err == nil {
		t.Fatalf("expected error for >32 MiB JS return, got len=%d", len(got))
	}
	// Worker must stay usable afterward.
	got, _, err := r.Run(t.Context(), "after-huge", "1", `return "ok";`, "")
	if err != nil || got != "ok" {
		t.Fatalf("JS runtime unhealthy after oversized return: got=%q err=%v", got, err)
	}
}

func TestIsTLSReturnsEOFOnImmediatePeerClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err == nil {
			_ = c.Close()
		}
	}()
	srv, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	isTLS, err := IsTLS(srv.(*net.TCPConn))
	if isTLS || !errors.Is(err, io.EOF) {
		t.Fatalf("IsTLS on immediate peer EOF returned isTLS=%v err=%v, want false, io.EOF", isTLS, err)
	}
}

func TestXMLToJSONRejectsNonUTF8AndUnsupportedEncoding(t *testing.T) {
	if _, err := XMLToJSON("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><r>caf\xe9</r>"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("expected UTF-8 error for raw ISO-8859-1 bytes, got %v", err)
	}
	if _, err := XMLToJSON("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><r>cafe</r>"); err == nil || !strings.Contains(err.Error(), "encoding") {
		t.Fatalf("expected unsupported encoding error, got %v", err)
	}
	got, err := XMLToJSON("<?xml version=\"1.0\" encoding=\"UTF-8\"?><r>café</r>")
	if err != nil || got != `{"r":"café"}` {
		t.Fatalf("valid UTF-8 XML with declaration failed: got=%q err=%v", got, err)
	}
}
