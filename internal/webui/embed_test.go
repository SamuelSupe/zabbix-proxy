package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesIndexAndBlocksDirectoryListings(t *testing.T) {
	h := Handler()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype html>") {
		t.Fatalf("GET / body did not return index.html: %q", rec.Body.String())
	}

	for _, dirPath := range []string{"/assets/", "/assets", "/assets/../assets/"} {
		req := httptest.NewRequest(http.MethodGet, dirPath, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404 (body=%q)", dirPath, rec.Code, rec.Body.String())
		}
	}

	files, err := fs.Sub(assets, "dist/assets")
	if err != nil {
		t.Fatalf("fs.Sub dist/assets: %v", err)
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil || len(entries) == 0 {
		t.Fatalf("ReadDir dist/assets: entries=%d err=%v", len(entries), err)
	}
	var jsAsset string
	var hasForward bool
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "index-") && strings.HasSuffix(entry.Name(), ".js") {
			jsAsset = entry.Name()
			body, readErr := fs.ReadFile(files, entry.Name())
			if readErr != nil {
				t.Fatalf("ReadFile %s: %v", entry.Name(), readErr)
			}
			if strings.Contains(string(body), "zabbix-forward") {
				hasForward = true
			}
		}
	}
	if jsAsset == "" {
		t.Fatalf("expected index-*.js bundle in dist/assets")
	}
	if !hasForward {
		t.Fatalf("embedded bundle %s is out of sync with web/src (missing zabbix-forward)", jsAsset)
	}

	assetReq := httptest.NewRequest(http.MethodGet, "/assets/"+jsAsset, nil)
	assetRec := httptest.NewRecorder()
	h.ServeHTTP(assetRec, assetReq)
	if assetRec.Code != http.StatusOK || assetRec.Body.Len() == 0 {
		t.Fatalf("GET /assets/%s status = %d len = %d", jsAsset, assetRec.Code, assetRec.Body.Len())
	}

	missingReq := httptest.NewRequest(http.MethodGet, "/assets/does-not-exist.js", nil)
	missingRec := httptest.NewRecorder()
	h.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("GET missing asset status = %d, want 404", missingRec.Code)
	}
}
