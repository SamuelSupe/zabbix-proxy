package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTLSConcurrentHandshakesAndReadsUseNetpoll(t *testing.T) {
	const pairs = 96
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	key := PSK{Identity: "netpoll", Hex: strings.Repeat("aa", 32)}
	progress := make(chan error, pairs)
	results := make(chan error, pairs)
	payload := bytes.Repeat([]byte("record\x00"), 12<<10)
	threadsBefore, _ := runtime.ThreadCreateProfile(nil)
	var servers sync.WaitGroup
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for range pairs {
			tcp, err := listener.AcceptTCP()
			if err != nil {
				return
			}
			servers.Go(func() {
				c, err := TLS(tcp, TLSConfig{Context: ctx, Deadline: time.Now().Add(15 * time.Second), ServerKeys: map[string]string{key.Identity: key.Hex}}, true)
				if err != nil {
					progress <- err
					return
				}
				defer c.Close()
				have := make([]byte, len(payload))
				_, err = io.ReadFull(c, have)
				if err == nil && (!bytes.Equal(have, payload) || c.Identity != key.Identity || c.Protocol != "TLSv1.3") {
					err = fmt.Errorf("wrong payload or PSK identity")
				}
				progress <- err
				if err == nil {
					var tail [1]byte
					_, err = c.Read(tail[:])
					results <- err
				}
			})
		}
	}()
	var clients sync.WaitGroup
	clientErr := make(chan error, pairs)
	for range pairs {
		clients.Go(func() {
			tcp, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
			if err != nil {
				clientErr <- err
				return
			}
			c, err := TLS(tcp.(*net.TCPConn), TLSConfig{Context: ctx, Deadline: time.Now().Add(15 * time.Second), Keys: []PSK{key}, ClientIdentity: key.Identity}, false)
			if err != nil {
				clientErr <- err
				return
			}
			defer c.Close()
			if n, err := c.Write(payload); err != nil || n != len(payload) {
				clientErr <- fmt.Errorf("TLS write %d/%d: %v", n, len(payload), err)
				return
			}
			// Leave the authenticated connection open until server reads are interrupted.
			<-ctx.Done()
		})
	}
	defer func() {
		cancel()
		listener.Close()
		<-accepted
		servers.Wait()
		clients.Wait()
	}()
	for range pairs {
		select {
		case err := <-clientErr:
			t.Fatal(err)
		case err := <-progress:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// A blocking C SSL_read needs an OS thread for every waiting server.
	time.Sleep(30 * time.Millisecond)
	threadsAfter, _ := runtime.ThreadCreateProfile(nil)
	t.Logf("%d simultaneous TLS connections used %d additional OS threads", pairs, threadsAfter-threadsBefore)
	if threadsAfter-threadsBefore >= pairs/2 {
		t.Fatalf("TLS blocked OS threads: before=%d after=%d", threadsBefore, threadsAfter)
	}
	cancel()
	for range pairs {
		select {
		case err := <-results:
			var op *net.OpError
			if !errors.As(err, &op) && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("interrupted TLS read returned %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("TLS read remained blocked")
		}
	}
}

func TestScriptNativeTimeoutsPreserveWorker(t *testing.T) {
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer stalled.Close()
	var worker JavaScriptRuntime
	defer worker.Close()
	if _, _, err := worker.Run(t.Context(), "persistent", "0", `marker = 7; return marker;`, ""); err != nil {
		t.Fatal(err)
	}
	process := worker.cmd.Process
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	got, _, err := worker.Run(ctx, "http", "0", `try { new HttpRequest().get(value); } catch(e) { return e.message; } return "missed timeout";`, stalled.URL)
	cancel()
	if err != nil || !strings.HasPrefix(got, "HTTP request failed:") || worker.cmd == nil || worker.cmd.Process != process {
		t.Fatalf("HTTP timeout: %q, %v", got, err)
	}
	got, _, err = worker.Run(t.Context(), "sleep", "0", `try { Zabbix.sleep(60000); } catch(e) { return e.message; } return "missed timeout";`, "")
	if err != nil || !strings.Contains(got, "sleep exceeds execution deadline") {
		t.Fatalf("sleep timeout: %q, %v", got, err)
	}
	got, _, err = worker.Run(t.Context(), "persistent", "1", `return marker;`, "")
	if err != nil || got != "7" || worker.cmd == nil || worker.cmd.Process != process {
		t.Fatalf("worker or scope restarted: %q, %v", got, err)
	}
}

func TestScriptHTTPReusesConnectionAndPreservesBody(t *testing.T) {
	var connections atomic.Int32
	const largeBody = 32 << 20
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			body, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(body, []byte{0, 255, 5}) {
				t.Errorf("binary post received %v (%v)", body, err)
			}
			_, _ = io.WriteString(w, "😀中文\xff\x00x")
			return
		}
		chunk := strings.Repeat("<>&\\xxx\n", 4096)
		for written := 0; written < largeBody; {
			n, err := io.WriteString(w, chunk[:min(len(chunk), largeBody-written)])
			written += n
			if err != nil {
				t.Error(err)
				break
			}
		}
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	var worker JavaScriptRuntime
	defer worker.Close()
	const post = `var a=new Uint8Array([1,0,255,5,9]); var text=new HttpRequest().post(value,a.subarray(1,4));return text.length+":"+text.charCodeAt(0)+":"+text.charCodeAt(4)+":"+text.charCodeAt(5)+":"+text.charAt(6);`
	for _, check := range []struct{ code, want string }{
		{post, "7:55357:65533:0:x"},
		{`return new HttpRequest().get(value).length;`, fmt.Sprint(largeBody)},
	} {
		got, _, err := worker.Run(t.Context(), "transfer", check.want, check.code, server.URL)
		if err != nil || got != check.want {
			t.Fatalf("body round trip %q, want %q, err=%v", got, check.want, err)
		}
	}
	if connections.Load() != 1 {
		t.Fatalf("worker opened %d HTTP connections", connections.Load())
	}
}

func TestScriptLargeBinaryAndFourthFailureHeapRecycle(t *testing.T) {
	var worker JavaScriptRuntime
	defer worker.Close()
	const binary = `var x=new Uint8Array(16*1024*1024); x[x.length-1]=255;var decoded=atob(btoa(x));return decoded.length+":"+decoded[decoded.length-1]+":"+btoa([])+":"+btoa(atob("")); `
	if got, _, err := worker.Run(t.Context(), "binary", "0", binary, ""); err != nil || got != "16777216:255::" {
		t.Fatalf("binary round trip %q, %v", got, err)
	}
	process := worker.cmd.Process
	const fail = `if(typeof tries==="undefined")tries=0; if(++tries===4)new Uint8Array(513*1024*1024);throw "script error";`
	for i := range 4 {
		if _, _, err := worker.Run(t.Context(), "oom", "1", fail, ""); err == nil || worker.cmd == nil || worker.cmd.Process != process {
			t.Fatalf("failure %d exited the worker: %v", i+1, err)
		} else if i == 3 && strings.Contains(err.Error(), "script error") {
			t.Fatalf("expected an allocation failure after three script errors: %v", err)
		}
	}
	if got, _, err := worker.Run(t.Context(), "oom", "2", `return typeof tries;`, ""); err != nil || got != "undefined" {
		t.Fatalf("scope survived engine recycle: %q, %v", got, err)
	}
}

func TestXPathAttributeBudgetAndLargeNodeSet(t *testing.T) {
	var element strings.Builder
	element.WriteString("<x")
	for i := range 16 {
		fmt.Fprintf(&element, " a%d=\"v\"", i)
	}
	element.WriteString("/>")
	xml := "<r>" + strings.Repeat(element.String(), 28000) + "</r>"
	if _, err := XPath(xml, "count(//x)"); err == nil || !strings.Contains(err.Error(), "complexity") {
		t.Fatal("attributes escaped the token budget", err)
	}
	node := "<x>" + strings.Repeat("abc", 680) + "</x>"
	doc := "<r>" + strings.Repeat(node, 16000) + "</r>"
	got, err := XPath(doc, "/r/x")
	if err != nil || len(got) != len(doc)-len("<r></r>") || got != doc[3:len(doc)-4] {
		t.Fatalf("large node set: got %d bytes, err=%v", len(got), err)
	}
}
