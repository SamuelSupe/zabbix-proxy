package native

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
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
