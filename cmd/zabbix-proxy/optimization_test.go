package main

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestCallControlPreservesPlainTextError(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "control.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "storage faulted: disk full", http.StatusInternalServerError)
	})}
	go srv.Serve(ln)
	defer srv.Close()

	var out map[string]any
	handled, err := callControl(context.Background(), dir, "status", nil, &out)
	if !handled || err == nil {
		t.Fatalf("expected handled error, got handled=%v err=%v", handled, err)
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("expected plain-text error preserved, got %q", err.Error())
	}
}
