package gateway

import (
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
	"zabbix-proxy/internal/store"
)

const numericRow = `{"host":{"host":"db01"},"itemid":44457,"name":"Free bytes","clock":1673454303,"ns":800155804,"type":3,"value":18446744073709551615,"item_tags":[{"tag":"component","value":"storage"}]}`

func TestHTTPStreamThroughDataway(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token := filepath.Join(dir, "token")
	if err = os.WriteFile(token, []byte("testing"), 0600); err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 3)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, e := gzip.NewReader(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		defer reader.Close()
		payload, e := io.ReadAll(reader)
		if e != nil {
			t.Error(e)
			return
		}
		dec := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
		defer point.PutDecoder(dec)
		pts, e := dec.Decode(payload)
		if e != nil {
			t.Error(e)
			return
		}
		for _, p := range pts {
			if p.Name() == "zabbix_stream" && (p.GetTag("host") != "db01" || p.GetTag("item_tag_component") != "storage" || p.Get("value_uint") != uint64(18446744073709551615)) {
				t.Errorf("unexpected stream point %v", p)
			}
			received <- r.URL.Path + "/" + p.Name()
		}
	}))
	defer mock.Close()
	sender := dataway.New(s, config.Dataway{URL: mock.URL, TokenFile: token, Batch: 10})
	g := &Gateway{Config: &config.Config{StateDir: dir}, Store: s, sender: sender}
	h := g.streamHandler(listenerSettings{HTTPWorkers: 2, Token: "stream-test"})
	post := func(body, authorization string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/history", strings.NewReader(body))
		r.Header.Set("Authorization", authorization)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	post(numericRow, "", 401)
	post(numericRow+"\n{", "Bearer stream-test", 400)
	post(numericRow, "Bearer stream-test", 200)
	post(strings.Repeat(numericRow+"\n", 3), "Bearer stream-test", 503)
	if err = g.queueSelfMetrics(t.Context()); err != nil {
		t.Fatal(err)
	}
	proxyLogs.Lock()
	proxyLogs.sequence = 1
	proxyLogs.count = 1
	proxyLogs.next = 1
	proxyLogs.entries[0] = logEntry{time.Now().UnixNano(), "INFO", "proxy test"}
	proxyLogs.Unlock()
	if n, e := g.uploadLogs(t.Context()); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	for _, cat := range []string{"metric", "logging"} {
		go func() { done <- sender.Run(ctx, cat) }()
	}
	defer func() { cancel(); <-done; <-done }()
	want := map[string]bool{"/v1/write/metric/zabbix_stream": true, "/v1/write/metric/zabbix_proxy": true, "/v1/write/logging/zabbix_proxy": true}
	for len(want) > 0 {
		select {
		case got := <-received:
			if !want[got] {
				t.Fatalf("unexpected %s", got)
			}
			delete(want, got)
		case <-time.After(5 * time.Second):
			t.Fatalf("missing %v", want)
		}
	}
}
func TestHTTPStreamBusy(t *testing.T) {
	h := (&Gateway{}).streamHandler(listenerSettings{HTTPWorkers: 1, Token: "abc"})
	reader, writer := io.Pipe()
	defer writer.Close()
	r := httptest.NewRequest("POST", "/v1/history", reader)
	r.Header.Set("Authorization", "Bearer abc")
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(httptest.NewRecorder(), r) }()
	if _, err := writer.Write([]byte(" ")); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/history", nil))
	if w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatal(w.Code)
	}
	writer.Close()
	<-done
}

func TestListenerSettingsPersistence(t *testing.T) {
	g := &Gateway{Config: &config.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:10051", Admin: "127.0.0.1:10052", Workers: 16}}
	g.ops.standalone = true
	opts, err := g.loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	g.ops.active = opts
	update := func(stream string, want int) {
		t.Helper()
		r := httptest.NewRequest("PUT", "/console/api/listeners", strings.NewReader(`{"agent":"127.0.0.1:10051","admin":"127.0.0.1:10052","stream":"`+stream+`","agent_workers":32,"http_workers":8,"report":true}`))
		w := httptest.NewRecorder()
		g.operationsAPI(w, r)
		if w.Code != want {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	update("0.0.0.0:10052", 400)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	stream := occupied.Addr().String()
	update(stream, 400)
	if saved, err := g.loadOperations(); err != nil || saved != opts || g.ops.report.Load() {
		t.Fatal("rejected settings changed startup or reporting state", err)
	}
	occupied.Close()
	update(stream, 200)
	saved, err := g.loadOperations()
	if err != nil || saved.Token == "" || saved.Stream != stream || saved.HTTPWorkers != 8 || !g.ops.report.Load() {
		t.Fatal("settings were not persisted", err)
	}
	active := saved
	_, port, _ := net.SplitHostPort(stream)
	active.Stream = "127.0.0.2:" + port
	conflict, err := net.Listen("tcp", stream)
	if err != nil {
		t.Fatal(err)
	}
	defer conflict.Close()
	if err := checkListenerChange(active, saved); err == nil {
		t.Fatal("a port on a different IP was assumed to be owned by the proxy")
	}
}

func TestHTTPStreamConcurrentBatches(t *testing.T) {
	const clients = 32
	const batchSize = 128
	s, err := store.Open(t.TempDir(), clients*batchSize)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g := Gateway{Store: s}
	server := httptest.NewServer(g.streamHandler(listenerSettings{HTTPWorkers: clients, Token: "test"}))
	defer server.Close()
	batch := strings.Repeat(numericRow+"\n", batchSize)
	statuses := make(chan int, clients)
	start := make(chan struct{})
	for range clients {
		go func() {
			<-start
			req, _ := http.NewRequest("POST", server.URL+"/v1/history", strings.NewReader(batch))
			req.Header.Set("Authorization", "Bearer test")
			resp, err := server.Client().Do(req)
			if err != nil {
				statuses <- 0
				return
			}
			resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	begin := time.Now()
	close(start)
	for range clients {
		if status := <-statuses; status != 200 {
			t.Errorf("batch response %d", status)
		}
	}
	status, err := s.Status(t.Context())
	if err != nil || status["outbox_metric"] != clients*batchSize {
		t.Fatal(status, err)
	}
	t.Logf("%d clients committed %d points in %v", clients, clients*batchSize, time.Since(begin))
}
