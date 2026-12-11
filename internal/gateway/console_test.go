package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestConsoleAuthenticatedDraftPreviewPublicationAndRollback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	token := "console-test-admin-token-at-least-24-bytes"
	if err := os.WriteFile(filepath.Join(dir, "console.token"), []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	original := configBody("manual", 2, "console: {enabled: true, token_file: console.token}")
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	g.mountConsole(mux)
	for _, method := range []string{"GET", "HEAD"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/", nil))
		if w.Code != http.StatusFound || w.Header().Get("Location") != "/console/#/dashboard" {
			t.Fatalf("root %s returned %d %q", method, w.Code, w.Header().Get("Location"))
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/unknown", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown path returned %d", w.Code)
	}

	server := httptest.NewServer(mux)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	call := func(method, endpoint string, body any, origin string, status int) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		r, _ := http.NewRequest(method, server.URL+"/console/api/"+endpoint, bytes.NewReader(b))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		if response.StatusCode != status {
			t.Fatalf("%s: HTTP %d, %s", endpoint, response.StatusCode, raw)
		}
		var value map[string]any
		json.Unmarshal(raw, &value)
		return value
	}
	call("GET", "workspace", nil, "", 401)
	call("POST", "session", map[string]string{"token": token}, "https://foreign.example", 403)
	call("POST", "session", map[string]string{"token": "wrong"}, server.URL, 401)
	call("POST", "session", map[string]string{"token": token}, server.URL, 200)
	initial := call("GET", "workspace", nil, "", 200)
	draft := initial["draft"].(map[string]any)
	document := draft["document"].(map[string]any)
	host := document["hosts"].([]any)[0].(map[string]any)
	item := host["items"].([]any)[0].(map[string]any)
	item["delay"] = "30s"
	call("PUT", "workspace", map[string]any{"expected": draft["revision"], "document": document}, "https://foreign.example", 403)
	saved := call("PUT", "workspace", map[string]any{"expected": draft["revision"], "document": document}, server.URL, 200)
	call("PUT", "workspace", map[string]any{"expected": draft["revision"], "document": document}, server.URL, 409)
	before, _ := s.Status(ctx)
	// Samples use a private cache; neither production history nor queues change.
	trial := map[string]any{"expected": saved["revision"], "host": "h", "item": map[string]any{"key": "k", "value_type": "uint", "preprocessing": []any{map[string]any{"type": "MULTIPLIER", "parameters": []string{"2"}}}}, "samples": []any{map[string]any{"value": "3", "clock": 100}}}
	requestBody, _ := json.Marshal(trial)
	request, _ := http.NewRequest("POST", server.URL+"/console/api/test", bytes.NewReader(requestBody))
	request.Header.Set("Origin", server.URL)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var tested []map[string]any
	json.NewDecoder(response.Body).Decode(&tested)
	response.Body.Close()
	if response.StatusCode != 200 || len(tested) != 1 || tested[0]["value"] != "6" {
		t.Fatal(tested, response.Status)
	}
	after, _ := s.Status(ctx)
	if assessment.Hash(before) != assessment.Hash(after) {
		t.Fatal("sample test mutated production state", before, after)
	}
	preview := call("POST", "preview", map[string]any{"expected": saved["revision"]}, server.URL, 200)
	if preview["can_hot_reload"] != true {
		t.Fatal(preview)
	}
	call("POST", "publish", map[string]any{"expected": saved["revision"], "plan_hash": "stale"}, server.URL, 409)
	raw, _ := os.ReadFile(path)
	if string(raw) != original {
		t.Fatal("stale publication changed source")
	}
	call("POST", "publish", map[string]any{"expected": saved["revision"], "plan_hash": preview["plan_hash"]}, server.URL, 200)
	snap, _ := s.Snapshot(ctx, 0)
	if snap.Hosts[0].Items[0].Delay != "30s" {
		t.Fatal(snap)
	}
	history, err := g.consoleReleases()
	if err != nil || len(history) != 1 || !history[0].Published {
		t.Fatal(history, err)
	}
	active := call("GET", "workspace", nil, "", 200)["draft"].(map[string]any)
	restored := call("POST", "restore", map[string]any{"expected": active["revision"], "release": history[0].ID}, server.URL, 200)
	snap, _ = s.Snapshot(ctx, 0)
	if snap.Hosts[0].Items[0].Delay != "30s" {
		t.Fatal("restore published without preview")
	}
	raw, _ = json.Marshal(restored["document"])
	if bytes.Contains(raw, []byte("30s")) {
		t.Fatal("restore retained fields absent from original source", string(raw))
	}
	// Import keeps the original export as a separate source, without filling
	// absent local fields with normalized defaults or losing explicit zeros.
	beforeImport, _ := g.consoleDraft()
	export := `{"zabbix_export":{"version":"7.0","templates":[{"template":"Imported","name":"Imported","items":[{"key":"agent.version","type":"ZABBIX_ACTIVE","value_type":"TEXT","delay":"60s"}]}]}}`
	imported := call("POST", "import", map[string]any{"expected": beforeImport.Revision, "content": export}, server.URL, 200)
	importedDoc := imported["document"].(map[string]any)
	if assessment.Hash(importedDoc["hosts"]) != assessment.Hash(beforeImport.Document["hosts"]) {
		t.Fatal("import flattened local definitions")
	}
	importedDraft, _ := g.consoleDraft()
	importPreview, _, importErr := g.consolePreview(ctx, importedDraft)
	if importErr != nil || importPreview.Report.Status != "ready" {
		t.Fatal(importPreview, importErr)
	}
	imports := importedDoc["imports"].([]any)
	if len(imports) != 1 {
		t.Fatal(importedDoc)
	}
	source, _ := os.ReadFile(filepath.Join(dir, imports[0].(string)))
	if string(source) != export {
		t.Fatal("original export was rewritten")
	}
	// Rotating the token invalidates existing sessions on the next request.
	if err = os.WriteFile(c.Console.TokenFile, []byte(token+"-rotated"), 0600); err != nil {
		t.Fatal(err)
	}
	call("GET", "workspace", nil, "", 401)
}

func TestConsoleDatawayPublicationRetargetsBacklogAndRestoresDurableTarget(t *testing.T) {
	ctx := context.Background()
	var oldCalls, newCalls atomic.Int64
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldCalls.Add(1)
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(503)
	}))
	defer old.Close()
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "new-dataway-test-token" {
			t.Error("new destination did not use the new credential")
		}
		newCalls.Add(1)
	}))
	defer next.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	body := strings.Replace(configBody("manual", 2, ""), "url: 'http://127.0.0.1:9'", "url: '"+old.URL+"', token_file: dataway.token", 1)
	os.WriteFile(path, []byte(body), 0600)
	os.WriteFile(filepath.Join(dir, "dataway.token"), []byte("old-token"), 0600)
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := s.Snapshot(ctx, 0)
	value := "3"
	if _, _, err = s.Accept(ctx, snap, "h", "", []wire.Value{{Key: "k", Value: &value}}); err != nil {
		t.Fatal(err)
	}
	in, _ := s.Next(ctx)
	result, err := (&engine.Engine{Store: s}).Process(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Commit(ctx, in, result); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { defer close(done); done <- g.sender.Run(run, "metric") }()
	defer func() { cancel(); <-done }()
	waitConfiguration(t, func() bool { return oldCalls.Load() > 0 })
	draft, _ := g.consoleDraft()
	if err = g.saveConsoleDataway(draft, config.Dataway{URL: next.URL, Batch: 10}, "new-dataway-test-token"); err != nil {
		t.Fatal(err)
	}
	draft, _ = g.consoleDraft()
	encoded, _ := json.Marshal(draft)
	if bytes.Contains(encoded, []byte("new-dataway-test-token")) || g.sender.Configuration().URL != old.URL {
		t.Fatal("draft disclosed credentials or changed the active target")
	}
	original, _ := os.ReadFile(c.Dataway.TokenFile)
	if string(original) != "old-token" {
		t.Fatal("draft rotated the active token")
	}
	p, _, err := g.consolePreview(ctx, draft)
	if err != nil || !p.CanHotReload || p.DatawayChange == nil || !p.DatawayChange.Retarget {
		t.Fatal(p, err)
	}
	info, err := os.Stat(p.DatawayChange.After.TokenFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("credential file is not private", err)
	}
	if _, err = g.publishConsole(ctx, draft, p.PlanHash, false); err == nil {
		t.Fatal("retarget did not require explicit confirmation")
	}
	if g.sender.Configuration().URL != old.URL {
		t.Fatal("rejected publication switched the target")
	}
	if _, err = g.publishConsole(ctx, draft, p.PlanHash, true); err != nil {
		t.Fatal(err)
	}
	waitConfiguration(t, func() bool { status, _ := s.Status(ctx); return status["outbox"] == 0 })
	if newCalls.Load() != 1 {
		t.Fatal("backlog was not retried at the new destination", newCalls.Load())
	}
	active, _ := s.Snapshot(ctx, 0)
	if active.Revision <= snap.Revision || active.Hash != snap.Hash || active.Hosts[0].Items[0].ID != snap.Hosts[0].Items[0].ID || active.Dataway.URL != next.URL {
		t.Fatal("target publication changed the collection graph or failed to persist", active)
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	s.Close()
	reopened, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	// A readable but invalid replacement must not override the last committed target.
	os.WriteFile(path, []byte(strings.Replace(body, "key: k,", "key: k, mode: unsupported,", 1)), 0600)
	broken, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := New(ctx, broken, reopened)
	if err != nil || recovered.sender.Configuration() != *active.Dataway {
		t.Fatal("durable target was not recovered", err)
	}
}
func TestConsolePublicationRejectsChangedSourceAndRestartFields(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	original := configBody("manual", 2, "")
	os.WriteFile(path, []byte(original), 0600)
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	draft.Document["workers"] = 32
	p, _, err := g.consolePreview(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.publishConsole(ctx, draft, p.PlanHash, false); err == nil {
		t.Fatal("restart field hot-published")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != original {
		t.Fatal("rejected publication changed source")
	}
	delete(draft.Document, "workers")
	os.WriteFile(path, []byte(original+"\n# external edit"), 0600)
	if _, err = g.publishConsole(ctx, draft, p.PlanHash, false); err == nil {
		t.Fatal("concurrent source edit overwritten")
	}
	raw, _ = os.ReadFile(path)
	if !bytes.Contains(raw, []byte("external edit")) {
		t.Fatal("external edit lost")
	}
}

func TestConsoleTrustedProxyOriginAndSecureSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	token := "console-test-random-token-at-least-24-bytes"
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: &config.Config{Console: config.Console{Enabled: true, TokenFile: path, Origin: "https://monitor.example"}}}
	request := func(origin string) *http.Request {
		r := httptest.NewRequest("POST", "http://internal:10052/console/api/session", bytes.NewBufferString(`{"token":"`+token+`"}`))
		r.Header.Set("Origin", origin)
		return r
	}
	denied := httptest.NewRecorder()
	g.consoleSession(denied, request("https://foreign.example"))
	if denied.Code != 403 {
		t.Fatal(denied.Code)
	}
	accepted := httptest.NewRecorder()
	g.consoleSession(accepted, request("https://monitor.example"))
	if accepted.Code != 200 {
		t.Fatal(accepted.Code, accepted.Body.String())
	}
	cookies := accepted.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal(cookies)
	}
	r := request("https://monitor.example")
	r.AddCookie(cookies[0])
	if !g.consoleAuthenticated(r) {
		t.Fatal("proxy session rejected")
	}
	if err := validateConsoleOrigin("https://monitor.example/path"); err == nil {
		t.Fatal("path accepted as origin")
	}
}

func TestConsolePreviewIncludesUnboundTemplateEditsAndRejectsNoopPublication(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	original := configBody("manual", 2, "templates: [{name: Unbound, items: [{key: agent.version, value_type: text, delay: 60s}]}]")
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	draft, _ := g.consoleDraft()
	preview, _, err := g.consolePreview(ctx, draft)
	if err != nil || !preview.NoChanges {
		t.Fatal(preview, err)
	}
	if _, err = g.publishConsole(ctx, draft, preview.PlanHash, false); err == nil {
		t.Fatal("unchanged publication created a release")
	}
	history, _ := g.consoleReleases()
	if len(history) != 0 {
		t.Fatal(history)
	}
	item := draft.Document["templates"].([]any)[0].(map[string]any)["items"].([]any)[0].(map[string]any)
	item["delay"] = "30s"
	if err = g.saveConsoleDraft(draft); err != nil {
		t.Fatal(err)
	}
	draft, _ = g.consoleDraft()
	preview, _, err = g.consolePreview(ctx, draft)
	if err != nil || preview.NoChanges || len(preview.TemplateChanges) != 1 || preview.TemplateChanges[0].Object != "agent.version" || len(preview.Changes) != 0 {
		t.Fatal(preview, err)
	}
	if _, err = g.publishConsole(ctx, draft, preview.PlanHash, false); err != nil {
		t.Fatal(err)
	}
	active, err := config.Read(path)
	if err != nil || active.Templates[0].Items[0].Delay != "30s" {
		t.Fatal(active, err)
	}
}

func TestConsoleKeepsHostWithBrokenTemplateReferenceEditable(t *testing.T) {
	c := &assessment.Candidate{Merged: &config.Config{Hosts: []config.Host{{Name: "broken", Templates: []string{"missing"}, Items: []config.Item{{Key: "k"}}}}}}
	view := consoleEffective(c).(map[string]any)
	hosts := view["hosts"].([]config.Host)
	if len(hosts) != 1 || hosts[0].Name != "broken" || hosts[0].Items[0].Key != "k" {
		t.Fatal("invalid host disappeared from the editing workspace", hosts)
	}
}

func TestConsoleZabbixCredentialsSelectionPublicationAndLastGood(t *testing.T) {
	const token = "private-zabbix-source-token"
	var delay atomic.Int32
	delay.Store(30)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		if request.Method != "apiinfo.version" && r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("API credentials missing")
		}
		var result any
		switch request.Method {
		case "apiinfo.version":
			result = "7.4.16"
		case "host.get":
			result = []any{map[string]any{"hostid": "1", "host": "h", "name": "Fixture host", "status": "0", "parentTemplates": []any{}}}
		case "item.get":
			result = []any{
				map[string]string{"itemid": "11", "hostid": "1", "key_": "k"},
				map[string]string{"itemid": "12", "hostid": "1", "key_": "remote"},
			}
		case "configuration.export":
			result = fmt.Sprintf(`{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","items":[{"key":"k","type":"ZABBIX_ACTIVE","value_type":"UNSIGNED","delay":"30s"},{"key":"remote","type":"ZABBIX_ACTIVE","value_type":"UNSIGNED","delay":"%ds"}]}]}}`, delay.Load())
		case "correlation.get":
			result = []any{map[string]any{"correlationid": "9", "name": "source rule", "status": "0", "filter": map[string]any{"evaltype": "1", "conditions": []any{map[string]string{"type": "1", "tag": "close"}}}, "operations": []any{map[string]string{"type": "1"}}}}
		case "usermacro.get", "regexp.get":
			result = []any{}
		default:
			t.Error(request.Method)
		}
		json.NewEncoder(w).Encode(map[string]any{"result": result})
	}))
	defer upstream.Close()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	initial := []byte("reload_mode: manual\nconsole: {probe_urls: [" + upstream.URL + "/api_jsonrpc.php]}\ndataway: {url: http://localhost:9}\nhosts:\n  - host: h\n    allowed_ips: [127.0.0.1]\n    items:\n      - key: k\n        value_type: uint\n        delay: 15s\n")
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	watchCtx, cancelWatch := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		g.refresh(watchCtx)
	}()
	defer func() { cancelWatch(); <-watchDone }()
	// Let the watcher process a local change while the API is disabled.
	if err := os.WriteFile(path, []byte("unknown_test_option: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	waitConfiguration(t, func() bool { return g.ConfigurationStatus(ctx).UsingLastValid })
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	waitConfiguration(t, func() bool { return !g.ConfigurationStatus(ctx).UsingLastValid })
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	settings := config.API{URL: upstream.URL, Hosts: []string{"h"}, Interval: "1s", SyncCorrelations: true}
	if err = g.saveConsoleZabbix(draft, &settings, token); err != nil {
		t.Fatal(err)
	}
	draft, _ = g.consoleDraft()
	encoded, _ := json.Marshal(draft)
	if bytes.Contains(encoded, []byte(token)) {
		t.Fatal("private API token returned in draft")
	}
	src := draft.Document["zabbix_api"].(map[string]any)
	if src["sync_correlations"] != true {
		t.Fatal("correlation sync selection was not saved")
	}
	credential := filepath.Join(dir, src["token_file"].(string))
	info, err := os.Stat(credential)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if g.ConfigurationStatus(ctx).Zabbix != nil {
		t.Fatal("draft changed active API connection")
	}
	preview, _, err := g.consolePreview(ctx, draft)
	if err != nil {
		t.Fatal(preview, err)
	}
	found := false
	for _, change := range preview.Changes {
		if change.Object == "zabbix_api" {
			found = true
		}
	}
	if !found || !preview.CanHotReload {
		t.Fatal(preview)
	}
	if _, err = g.publishConsole(ctx, draft, preview.PlanHash, false); err != nil {
		t.Fatal(err)
	}
	active := g.ConfigurationStatus(ctx)
	unchanged, _ := g.consoleDraft()
	unchangedPreview, _, err := g.consolePreview(ctx, unchanged)
	if err != nil || !unchangedPreview.NoChanges {
		t.Fatal(unchangedPreview, err)
	}
	g.recordStage(unchangedPreview, nil)
	if g.ConfigurationStatus(ctx).Pending {
		t.Fatal("unchanged console refresh created a pending configuration")
	}
	if active.Zabbix == nil || active.Zabbix.URL != upstream.URL+"/api_jsonrpc.php" || !active.Zabbix.SyncCorrelations {
		t.Fatal(active)
	}
	snap, _ := s.Snapshot(ctx, 0)
	if len(snap.Correlations) != 1 || snap.Correlations[0].SourceID != "9" {
		t.Fatal("published source correlation missing", snap.Correlations)
	}
	if snap.Hosts[0].Items[0].Delay != "15s" {
		t.Fatal("API overwrote explicit local delay")
	}
	// The interval starts after publication even though the watcher was already running.
	delay.Store(60)
	before := snap.Revision
	waitConfiguration(t, func() bool { return g.ConfigurationStatus(ctx).Pending })
	if status := g.ConfigurationStatus(ctx); status.ActiveRevision != before || status.LastValidated == "" {
		t.Fatal(status)
	}
	upstream.Close()
	waitConfiguration(t, func() bool { return g.ConfigurationStatus(ctx).UsingLastValid })
	if status := g.ConfigurationStatus(ctx); status.ActiveRevision != before || !status.UsingLastValid {
		t.Fatal(status)
	}
	draft, _ = g.consoleDraft()
	if err = g.saveConsoleZabbix(draft, nil, ""); err != nil {
		t.Fatal(err)
	}
	draft, _ = g.consoleDraft()
	preview, _, err = g.consolePreview(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.publishConsole(ctx, draft, preview.PlanHash, false); err != nil {
		t.Fatal(err)
	}
	if g.ConfigurationStatus(ctx).Zabbix != nil {
		t.Fatal("disable did not stop API synchronization")
	}
}

func TestConsoleWorkspaceRedactsResolvedExternalMacro(t *testing.T) {
	const value = "fixture-resolved-credential"
	t.Setenv("CONSOLE_REDACTION_FIXTURE", value)
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(store.StateKeyEnvironment, key)
	path := filepath.Join(dir, "proxy.yaml")
	source := configBody("manual", 1, `secret_macros: {'{$BINDING}': {env: CONSOLE_REDACTION_FIXTURE}}`)
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(t.Context(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	g.consoleAPI(w, httptest.NewRequest("GET", "/console/api/workspace", nil))
	var response struct{ Effective struct{ Hosts []config.Host } }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Effective.Hosts) != 1 {
		t.Fatal("workspace unavailable", w.Code)
	}
	if strings.Contains(w.Body.String(), value) || response.Effective.Hosts[0].Macros["{$BINDING}"] != "<redacted>" {
		t.Fatal("workspace did not redact the external macro")
	}
}

func TestConsoleReleaseRetentionAndLegacySummaries(t *testing.T) {
	g := Gateway{Config: &config.Config{StateDir: t.TempDir()}}
	dir := filepath.Join(g.consoleDir(), "releases")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 102; i++ {
		id := fmt.Sprint(i)
		// Legacy records put the restore payload before the publication marker.
		body := fmt.Sprintf(`{"id":%q,"before":%q,"published":true}`, id, "eWFtbA==")
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.pruneConsoleReleases(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 100 {
		t.Fatal(len(files), err)
	}
	releases, err := g.consoleReleases()
	if err != nil || len(releases) != 100 || releases[0].ID != "102" || releases[99].ID != "3" || !releases[0].Published {
		t.Fatal("incorrect release history", err)
	}
	response, err := json.Marshal(releases)
	if err != nil || bytes.Contains(response, []byte("before")) {
		t.Fatal("restore payload leaked into summary")
	}
}

func TestNetworkProbeDoesNotBlockWorkspace(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(200)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.yaml")
	body := strings.Replace(configBody("manual", 1, ""), "http://127.0.0.1:9", upstream.URL, 1)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g, err := New(t.Context(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	d, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(map[string]any{"expected": d.Revision, "dataway": map[string]any{"url": upstream.URL}, "content": "fixture-token"})
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.consoleAPI(httptest.NewRecorder(), httptest.NewRequest("POST", "/console/api/dataway-test", bytes.NewReader(request)))
	}()
	defer func() { close(release); <-done }()
	select {
	case <-started:
	case <-done:
		t.Fatal("probe never contacted the fixture")
	case <-time.After(2 * time.Second):
		t.Fatal("probe startup timed out")
	}
	workspace := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		g.consoleAPI(w, httptest.NewRequest("GET", "/console/api/workspace", nil))
		workspace <- w.Code
	}()
	select {
	case code := <-workspace:
		if code != 200 {
			t.Fatal(code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("network probe blocked workspace")
	}
}

func BenchmarkReleaseSummary(b *testing.B) {
	for _, size := range []int{128, 1 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			r := consoleRelease{consoleReleaseSummary: consoleReleaseSummary{ID: "123", At: "2026-12-02", Revision: 1, Published: true}, Before: make([]byte, size)}
			data, err := json.Marshal(r)
			if err != nil {
				b.Fatal(err)
			}
			path := filepath.Join(b.TempDir(), "123.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				s, err := readReleaseSummary(path)
				if err != nil || s != r.consoleReleaseSummary {
					b.Fatal(s, err)
				}
			}
		})
	}
}

type observedConsoleUpload struct {
	io.Reader
	started chan struct{}
	once    sync.Once
}

func (r *observedConsoleUpload) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	return r.Reader.Read(p)
}

func TestConsolePreviewUploadAndZabbixSyncLeaveWorkspaceAvailable(t *testing.T) {
	entered, unblock := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	zabbix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Method string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if first.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-unblock:
			case <-r.Context().Done():
				return
			}
		}
		var result any = []any{}
		switch req.Method {
		case "apiinfo.version":
			result = "7.4.16"
		case "host.get":
			result = []any{map[string]any{"hostid": "1", "host": "h", "name": "Fixture", "status": "0", "parentTemplates": []any{}}}
		case "item.get":
			result = []any{map[string]string{"itemid": "11", "hostid": "1", "key_": "k"}}
		case "configuration.export":
			result = `{"zabbix_export":{"version":"7.4","hosts":[{"host":"h","items":[{"key":"k","type":"ZABBIX_ACTIVE","value_type":"UNSIGNED","delay":"30s"}]}]}}`
		}
		json.NewEncoder(w).Encode(map[string]any{"result": result})
	}))
	defer zabbix.Close()
	path := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(path, []byte(configBody("manual", 1, "console: {probe_urls: ["+zabbix.URL+"/api_jsonrpc.php]}")), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(c.StateDir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, err := New(t.Context(), c, db)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	settings := &config.API{URL: zabbix.URL, Hosts: []string{"h"}}
	if err := g.saveConsoleZabbix(draft, settings, "fixture-zabbix-token"); err != nil {
		t.Fatal(err)
	}
	draft, err = g.consoleDraft()
	if err != nil {
		t.Fatal(err)
	}
	body, writer := io.Pipe()
	upload := &observedConsoleUpload{Reader: body, started: make(chan struct{})}
	preview := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.consoleAPI(preview, httptest.NewRequestWithContext(t.Context(), "POST", "/console/api/preview", upload))
	}()
	release := sync.OnceFunc(func() { close(unblock) })
	defer func() { writer.Close(); release(); <-done }()
	wait := func(ch <-chan struct{}, phase string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s did not start", phase)
		}
	}
	workspace := func(phase string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			g.consoleAPI(w, httptest.NewRequestWithContext(ctx, "GET", "/console/api/workspace", nil))
			result <- w
		}()
		select {
		case w := <-result:
			if w.Code != http.StatusOK {
				t.Fatalf("workspace returned HTTP %d during %s: %s", w.Code, phase, w.Body)
			}
		case <-time.After(3 * time.Second):
			// Unblock the preview before waiting for the workspace goroutine.
			writer.Close()
			release()
			cancel()
			<-result
			t.Fatalf("preview blocked the workspace during %s", phase)
		}
	}
	// The workspace prepares the same draft, so reserve the fixture's one
	// blocked upstream call for the preview after the upload completes.
	first.Store(true)
	wait(upload.started, "preview upload")
	workspace("body upload")
	first.Store(false)
	if err := json.NewEncoder(writer).Encode(map[string]string{"expected": draft.Revision}); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	wait(entered, "Zabbix API call")
	workspace("Zabbix API call")
	release()
	wait(done, "preview completion")
	if preview.Code != http.StatusOK {
		t.Fatalf("preview returned HTTP %d: %s", preview.Code, preview.Body)
	}
}
