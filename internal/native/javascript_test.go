package native

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "native-eval" {
		if err := EvalWorker(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestJavaScriptWorkerGlobalsBelongToTheItem(t *testing.T) {
	runtime := NewJavaScriptRuntime()
	defer runtime.Close()
	if value, _, err := runtime.Run(t.Context(), "check-a", "1", `itemOnly = value; return itemOnly;`, "first"); err != nil || value != "first" {
		t.Fatal(value, err)
	}
	if value, _, err := runtime.Run(t.Context(), "check-b", "1", `return typeof itemOnly;`, ""); err != nil || value != "undefined" {
		t.Fatal("different item saw another item's JavaScript globals", value, err)
	}
	if value, _, err := runtime.Run(t.Context(), "check-a", "2", `return itemOnly;`, ""); err != nil || value != "first" {
		t.Fatal("editing one check lost its globals", value, err)
	}
}
func TestJavaScriptAdditionalObjectsAndBinaryHashing(t *testing.T) {
	sum := sha256.Sum256([]byte("中文"))
	for code, want := range map[string]string{
		`return "\ud83d\ude00中文";`:                            "😀中文",
		`return value;`:                                       "😀中文",
		`return sha256("中文");`:                                hex.EncodeToString(sum[:]),
		`return md5(new Uint8Array([0,1,255]));`:              func() string { sum := md5.Sum([]byte{0, 1, 255}); return hex.EncodeToString(sum[:]) }(),
		`return btoa(new Uint8Array([0,1,255]));`:             "AAH/",
		`return Array.prototype.join.call(atob("AAH/"),",");`: "0,1,255",
		`Zabbix.log(4,"hello"); console.warn({status:"ok"}); return XML.query("<root/>","/root/missing");`: "",
		`return XML.toJson("<root><a/><a> x </a></root>");`:                                                `{"root":{"a":[null," x "]}}`,
		`return XML.query(XML.fromJson(JSON.stringify({root:{a:"中文"}})),"/root/a");`:                       "<a>中文</a>",
	} {
		value, discard, err := JavaScript(context.Background(), code, "😀中文")
		if code == `Zabbix.log(4,"hello"); console.warn({status:"ok"}); return XML.query("<root/>","/root/missing");` {
			if err != nil || !discard {
				t.Fatal(value, discard, err)
			}
			continue
		}
		if err != nil || discard || value != want {
			t.Fatal(code, value, want, discard, err)
		}
	}
}
func TestJavaScriptHttpRequestAuthHeadersAndProxy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth" {
			user, password, ok := r.BasicAuth()
			if !ok || user != "agent" || password != "secret" {
				w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
				w.WriteHeader(401)
				return
			}
		}
		if r.Method == "POST" {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != `{"v":1}` || r.Header.Get("Content-Type") != "application/json" {
				t.Error("invalid script POST", string(body), r.Header)
			}
		}
		w.Header().Add("X-Value", "one")
		w.Header().Add("X-Value", "two")
		fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	code := `var req=new HttpRequest(); req.setHttpAuth(HTTPAUTH_BASIC,"agent","secret"); var body=req.get(` + strconv.Quote(server.URL+"/auth") + `); req.clearHeader(); var post=req.post(` + strconv.Quote(server.URL) + `,JSON.stringify({v:1})); return body+post+":"+req.getStatus()+":"+req.getHeaders(true)["X-Value"].join(",");`
	value, discard, err := JavaScript(context.Background(), code, "")
	if err != nil || discard || value != "okok:200:one,two" {
		t.Fatal(value, discard, err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "example.invalid" {
			t.Error(r.URL)
		}
		fmt.Fprint(w, "proxy")
	}))
	defer proxy.Close()
	value, _, err = JavaScript(context.Background(), `var req=new HttpRequest();req.setProxy(`+strconv.Quote(proxy.URL)+`);return req.get("http://example.invalid/data");`, "")
	if err != nil || value != "proxy" {
		t.Fatal(value, err)
	}
	_, _, err = JavaScript(context.Background(), `for(var i=0;i<11;i++)new HttpRequest();return 1;`, "")
	if err == nil || !strings.Contains(err.Error(), "ten HttpRequest") {
		t.Fatal(err)
	}
}

func TestReusableJavaScriptWorkerPreservesGlobalsAndResetsAfterFailures(t *testing.T) {
	var r JavaScriptRuntime
	defer r.Close()
	code := `if(typeof counter==='undefined')counter=0;counter++;if(value==='error')throw 'failed';return counter;`
	ctx := context.Background()
	for i, input := range []string{"ok", "ok", "error", "ok", "error", "error", "error", "ok", "error", "error", "error", "error", "ok"} {
		got, discard, err := r.Run(ctx, "item:0", "1", code, input)
		if input == "error" {
			if err == nil {
				t.Fatal(i, got)
			}
			continue
		}
		want := map[int]string{0: "1", 1: "2", 3: "4", 7: "8", 12: "1"}[i]
		if err != nil || discard || got != want {
			t.Fatal(i, got, want, discard, err)
		}
	}
	got, _, err := r.Run(ctx, "item:0", "2", code+`return 10;`, "ok")
	if err != nil || got != "2" {
		t.Fatal(got, err)
	}
	// Request handles from completed executions must be reclaimed, not accumulate
	// toward the per-script ten-object limit of an otherwise healthy worker.
	for i := 0; i < 24; i++ {
		if _, _, err = r.Run(ctx, "http:0", "1", `var req=new HttpRequest();return 1;`, ""); err != nil {
			t.Fatal(i, err)
		}
	}
	for i := 0; i < 2; i++ {
		got, _, err := r.Run(ctx, "function:0", "1", `arguments.callee.count=(arguments.callee.count||0)+1;return arguments.callee.count;`, "")
		if err != nil || got != "1" {
			t.Fatal("cached bytecode retained an invocation's function object", got, err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err = r.Run(cancelled, "item:0", "2", code, "ok"); err == nil {
		t.Fatal("cancelled request executed")
	}
	deadline, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	defer stop()
	if _, _, err = r.Run(deadline, "loop", "1", `while(true){}`, ""); err == nil {
		t.Fatal("infinite script ignored deadline")
	}
	got, _, err = r.Run(ctx, "item:0", "2", code, "ok")
	if err != nil || got != "1" {
		t.Fatal("timed out worker was not replaced", got, err)
	}
	r.Close()
	got, _, err = r.Run(ctx, "item:0", "2", code, "ok")
	if err != nil || got != "1" {
		t.Fatal(got, err)
	}
}

func TestJavaScriptLogBudgetsRejectBeforeAppend(t *testing.T) {
	t.Cleanup(func() { workerLogs = nil; workerLogBytes = 0 })
	workerLogs = nil
	workerLogBytes = 0
	log := func(msg string) error {
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = javascriptCall("log", []json.RawMessage{json.RawMessage("3"), raw})
		return err
	}
	for range 10000 {
		if err := log(""); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := log(""); err == nil || len(workerLogs) != 10000 || workerLogBytes != 10000*64 {
			t.Fatal("unbounded small log entries", err)
		}
	}
	workerLogs = nil
	workerLogBytes = 0
	if err := log(strings.Repeat("x", 8<<20-64)); err != nil {
		t.Fatal(err)
	}
	if err := log(""); err == nil || len(workerLogs) != 1 || workerLogBytes != 8<<20 {
		t.Fatal("log byte budget exceeded", err)
	}
}

func TestPruneWhileScriptRuns(t *testing.T) {
	var r JavaScriptRuntime
	defer r.Close()
	ctx := t.Context()
	for _, key := range []string{"keep", "drop"} {
		if _, _, err := r.Run(ctx, key, "1", "saved=1; return saved;", ""); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(started)
		<-release
	}))
	defer server.Close()
	done := make(chan error, 1)
	r.Prune([]string{"keep", "drop"})
	go func() {
		_, _, err := r.Run(ctx, "busy", "1", `return new HttpRequest().get(value);`, server.URL)
		done <- err
	}()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("script did not enter HTTP call")
	}
	pruned := make(chan struct{})
	go func() { r.Prune([]string{"keep"}); close(pruned) }()
	select {
	case <-pruned:
	case <-time.After(time.Second):
		t.Fatal("Prune blocked on running script")
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"keep", "drop"} {
		want := "undefined"
		if key == "keep" {
			want = "number"
		}
		got, _, err := r.Run(ctx, key, "2", "return typeof saved;", "")
		if err != nil || got != want {
			t.Errorf("%s: %q, want %q (%v)", key, got, want, err)
		}
	}
}

func TestUnsentPruneRetriedOnNextRun(t *testing.T) {
	var r JavaScriptRuntime
	defer r.Close()
	if _, _, err := r.Run(t.Context(), "obsolete", "1", "saved=1;return saved;", ""); err != nil {
		t.Fatal(err)
	}
	r.Prune(nil)
	if _, _, err := r.Run(t.Context(), "driver", "1", "return 1;", strings.Repeat("x", 32<<20)); err == nil {
		t.Fatal("oversized request accepted")
	}
	if _, _, err := r.Run(t.Context(), "driver", "1", "return 1;", ""); err != nil {
		t.Fatal(err)
	}
	if got, _, err := r.Run(t.Context(), "obsolete", "2", "return typeof saved;", ""); err != nil || got != "undefined" {
		t.Fatal(got, err)
	}
}

func TestWorkerRecyclesHeapAndKeepsServing(t *testing.T) {
	var r JavaScriptRuntime
	defer r.Close()
	for _, size := range []int{257, 513} {
		code := fmt.Sprintf("marker=1; retained=new Uint8Array(%d*1024*1024);return retained.length;", size)
		got, _, err := r.Run(t.Context(), "memory", "1", code, "")
		if size == 257 && (err != nil || got != strconv.Itoa(size<<20)) || size == 513 && err == nil {
			t.Fatal(size, got, err)
		}
		if got, _, err := r.Run(t.Context(), "memory", "2", "return typeof marker;", ""); err != nil || got != "undefined" {
			t.Fatal(size, got, err)
		}
	}
}
