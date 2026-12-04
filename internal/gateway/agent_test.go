package gateway

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func TestActiveMixedBatchPartialAcceptanceAndDurableRetry(t *testing.T) {
	for _, capacity := range []int{1, 10} {
		t.Run(strconv.Itoa(capacity), func(t *testing.T) {
			ctx := context.Background()
			s, err := store.Open(filepath.Join(t.TempDir(), "state"), capacity)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			disabled := false
			snap := &config.Snapshot{Hash: "active-batch", Hosts: []config.Host{{Name: "h", Transport: "unencrypted", Allowed: []string{"127.0.0.1"}, Items: []config.Item{
				{Key: "active", Mode: "active"}, {Key: "passive", Mode: "passive"}, {Key: "disabled", Mode: "active", Enabled: &disabled},
			}}}}
			if err := s.Apply(ctx, snap); err != nil {
				t.Fatal(err)
			}
			g := &Gateway{Config: &config.Config{MaxFrame: 4096}, Store: s}
			ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				for i := 0; i < 2; i++ {
					conn, err := ln.AcceptTCP()
					if err != nil {
						return
					}
					g.handle(ctx, conn)
				}
			}()
			value := "42"
			req := wire.Request{Request: "agent data", Host: "h", Session: "session", Data: []wire.Value{
				{ID: 1, ItemID: snap.Hosts[0].Items[0].ID, Value: &value, Clock: 1700000000},
				{ID: 2, Key: "active", Value: &value, Clock: 1700000000},
				{ID: 3, ItemID: snap.Hosts[0].Items[1].ID, Key: "active", Value: &value},
				{ID: 4, Key: "disabled", Value: &value},
				{ID: 5, Key: "unknown", Value: &value},
				{ID: 6, Key: "active", Host: "other", Value: &value},
			}}
			b, _ := json.Marshal(req)
			for i := 0; i < 2; i++ {
				conn, err := net.Dial("tcp", ln.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				if err := wire.Write(conn, b, true); err != nil {
					t.Fatal(err)
				}
				response, err := wire.Read(conn, 4096)
				conn.Close()
				if err != nil {
					t.Fatal(err)
				}
				var ack struct{ Response, Info string }
				if err := json.Unmarshal(response, &ack); err != nil {
					t.Fatal(err)
				}
				if capacity == 1 {
					if ack.Response != "failed" {
						t.Fatal(ack)
					}
				} else if ack.Response != "success" || !strings.Contains(ack.Info, "processed: 2; failed: 4; total: 6;") {
					t.Fatal(ack)
				}
			}
			<-done
			status, err := s.Status(ctx)
			want := int64(2)
			if capacity == 1 {
				want = 0
			}
			if err != nil || status["inbox"] != want {
				t.Fatal(status, err)
			}
		})
	}
}

func TestStandaloneBadPSKDoesNotBlockOtherHosts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := native.PSK{Identity: "shared-id", Hex: strings.Repeat("ab", 32)}
	goodFile, badFile := filepath.Join(dir, "good.psk"), filepath.Join(dir, "bad.psk")
	for path, value := range map[string]string{goodFile: key.Hex, badFile: "invalid key"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(filepath.Join(dir, "state"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "psk", Hosts: []config.Host{
		{Name: "good", Transport: "psk", PSKIdentity: key.Identity, PSKFile: goodFile},
		{Name: "bad", Transport: "psk", PSKIdentity: key.Identity, PSKFile: badFile},
		{Name: "other-bad", Transport: "psk", PSKIdentity: "broken-id", PSKFile: badFile},
	}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: &config.Config{MaxFrame: 4096}, Store: s}
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			tcp, err := ln.AcceptTCP()
			if err != nil {
				return
			}
			g.handle(ctx, tcp)
		}
	}()
	defer func() { ln.Close(); <-done }()
	for _, test := range []struct {
		name, host, response string
		rotateAfterHandshake bool
	}{
		{"valid key", "good", "success", false},
		{"broken key", "bad", "failed", false},
		{"key rotated after handshake", "good", "failed", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tcp, err := net.DialTCP("tcp", nil, ln.Addr().(*net.TCPAddr))
			if err != nil {
				t.Fatal(err)
			}
			conn, err := native.TLS(tcp, native.TLSConfig{Keys: []native.PSK{key}, ClientIdentity: key.Identity, Deadline: time.Now().Add(2 * time.Second)}, false)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if test.rotateAfterHandshake {
				if err := os.WriteFile(goodFile, []byte(strings.Repeat("cd", 32)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := wire.JSON(conn, wire.Request{Request: "active checks", Host: test.host, Version: "7.4.16"}); err != nil {
				t.Fatal(err)
			}
			raw, err := wire.Read(conn, 4096)
			if err != nil {
				t.Fatal(err)
			}
			var response struct{ Response string }
			if err := json.Unmarshal(raw, &response); err != nil || response.Response != test.response {
				t.Fatal(string(raw), err)
			}
		})
	}
}

func TestIdleAgentConnectionStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Apply(ctx, &config.Snapshot{Hash: "idle", Hosts: []config.Host{{Name: "h"}}}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := ln.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	g := &Gateway{Config: &config.Config{MaxFrame: 4096}, Store: s}
	started := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); close(started); g.handle(ctx, conn) }()
	<-started
	select {
	case <-done:
		t.Fatal("idle connection closed before cancellation")
	case <-time.After(25 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		conn.Close()
		<-done
		t.Fatal("idle connection delayed shutdown instead of following cancellation")
	}
}

func BenchmarkActiveChecksResponse(b *testing.B) {
	for _, count := range []int{100, 10000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, err := store.Open(filepath.Join(b.TempDir(), "state"), 100000)
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			host := config.Host{Name: "h", Transport: "unencrypted", Allowed: []string{"127.0.0.1"}}
			for i := range count {
				key := "sample[" + strconv.Itoa(i) + "]"
				host.Items = append(host.Items, config.Item{Key: key, OriginalKey: key, Mode: "active", Delay: "60s", Timeout: "3s"})
			}
			if err := s.Apply(ctx, &config.Snapshot{Hash: "active-bench", Hosts: []config.Host{host}}); err != nil {
				b.Fatal(err)
			}
			g := &Gateway{Config: &config.Config{MaxFrame: 4096}, Store: s}
			ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
			if err != nil {
				b.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					conn, err := ln.AcceptTCP()
					if err != nil {
						return
					}
					g.handle(ctx, conn)
				}
			}()
			defer func() { ln.Close(); <-done }()
			request := []byte(`{"request":"active checks","host":"h","version":"7.4.16"}`)
			send := func() []byte {
				conn, err := net.Dial("tcp", ln.Addr().String())
				if err != nil {
					b.Fatal(err)
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				if err := wire.Write(conn, request, false); err != nil {
					b.Fatal(err)
				}
				raw, err := wire.Read(conn, 4<<20)
				if err != nil {
					b.Fatal(err)
				}
				return raw
			}
			first := send()
			var response struct {
				Response string
				Data     []json.RawMessage
			}
			if err := json.Unmarshal(first, &response); err != nil || response.Response != "success" || len(response.Data) != count {
				b.Fatalf("active checks response: %d items, %v", len(response.Data), err)
			}
			b.SetBytes(int64(len(first)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if got := len(send()); got != len(first) {
					b.Fatal("active response size changed", got)
				}
			}
		})
	}
}

func TestActiveChecksPreserveCursorVersionAndRevisionOnWire(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	off := false
	host := config.Host{Name: "h", Allowed: []string{"127.0.0.1"}, Transport: "unencrypted",
		Items: []config.Item{
			{Key: "log[/tmp/test]", OriginalKey: "log[{$FILE}]", Mode: "active", Delay: "60s", Timeout: "3s"},
			{Key: "passive", Mode: "passive"},
			{Key: "disabled", Mode: "active", Enabled: &off},
		},
		RegularExpressions: map[string][]config.RegularExpression{
			"z": {{Expression: "^z$", Type: 3, Delimiter: ",", CaseSensitive: &off}},
			"a": {{Expression: "^a$", Type: 3, Delimiter: ","}},
		},
	}
	snap := &config.Snapshot{Hash: "active-wire", Hosts: []config.Host{host}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	id := snap.Hosts[0].Items[0].ID
	size, mtime := uint64(123), int64(456)
	value := "message"
	if n, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: id, Value: &value, LastLogSize: &size, Mtime: &mtime}}); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	g := &Gateway{Config: &config.Config{MaxFrame: 4096}, Store: s}
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for i, request := range []struct {
		version string
		delay   string
		rev     int64
	}{{"", "60", 0}, {"6.0.49", "60", 0}, {"7.0.0", `"60s"`, 0}, {"7.4.16", `"60s"`, 0}, {"7.4.16", "", snap.Revision}} {
		if i == 1 || i == 3 {
			size, mtime = size+200, mtime+100
			if n, _, err := s.Accept(ctx, snap, "h", "", []wire.Value{{ItemID: id, Value: &value, LastLogSize: &size, Mtime: &mtime}}); n != 1 || err != nil {
				t.Fatal(n, err)
			}
		}
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		accepted, err := ln.AcceptTCP()
		if err != nil {
			conn.Close()
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); g.handle(ctx, accepted) }()
		if err = wire.JSON(conn, wire.Request{Request: "active checks", Host: "h", Version: request.version, Variant: 1, Revision: request.rev}); err != nil {
			conn.Close()
			<-done
			t.Fatal(err)
		}
		raw, err := wire.Read(conn, 4096)
		conn.Close()
		<-done
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Response string
			Revision int64 `json:"config_revision"`
			Data     []struct {
				Key      string
				Original string `json:"key_orig"`
				ID       int64  `json:"itemid"`
				Delay    json.RawMessage
				Timeout  string
				Size     uint64 `json:"lastlogsize"`
				Mtime    int64
			}
			Regexps []struct {
				Name string
				Case int `json:"case_sensitive"`
			} `json:"regexp"`
		}
		if err = json.Unmarshal(raw, &reply); err != nil || reply.Response != "success" {
			t.Fatal(string(raw), err)
		}
		if request.rev != 0 {
			if len(reply.Data) != 0 || reply.Revision != 0 {
				t.Fatal("same revision must remain a no-op", string(raw))
			}
			continue
		}
		if reply.Revision != snap.Revision || len(reply.Data) != 1 {
			t.Fatal(string(raw))
		}
		item := reply.Data[0]
		if item.Key != "log[/tmp/test]" || item.Original != "log[{$FILE}]" || item.ID != id ||
			string(item.Delay) != request.delay || item.Timeout != "3s" || item.Size != size || item.Mtime != mtime {
			t.Fatal(string(raw))
		}
		if len(reply.Regexps) != 2 || reply.Regexps[0].Name != "a" || reply.Regexps[0].Case != 1 ||
			reply.Regexps[1].Name != "z" || reply.Regexps[1].Case != 0 {
			t.Fatal(string(raw))
		}
	}
}

func TestStandaloneTLSDirectoryRefreshesFilesAndSnapshots(t *testing.T) {
	p := filepath.Join(t.TempDir(), "device.psk")
	set := func(value string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old, fresh := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	set(old)
	snap := &config.Snapshot{Hosts: []config.Host{{Name: "h", Transport: "psk", PSKIdentity: "device", PSKFile: p}}}
	g := Gateway{Config: &config.Config{}}
	first, digests := g.tlsConfig(snap)
	if digests["device"] != pskDigest(old) {
		t.Fatal("missing initial identity")
	}
	set(fresh)
	// A handshake in progress keeps its immutable directory. New handshakes use the rotated key after refresh.
	g.tlsRefresh = time.Time{}
	next, digests := g.tlsConfig(snap)
	if next.ServerKeys["device"] != fresh || first.ServerKeys["device"] != old || digests["device"] != pskDigest(fresh) {
		t.Fatal("PSK rotation did not publish a new directory")
	}
	_, digests = g.tlsConfig(&config.Snapshot{Revision: 2})
	if len(digests) != 0 {
		t.Fatal("removed identity retained after configuration publication")
	}
}

func TestSmallFrameReserveAndAccounting(t *testing.T) {
	const maxFrame = 16 << 20
	var used atomic.Int64
	for range 2 {
		if !reserveBytes(&used, 2*maxFrame, maxFrame) {
			t.Fatal("bulk admission failed")
		}
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 100 {
				if reserveBytes(&used, 1<<20, maxFrame) {
					t.Error("bulk admission exceeded budget")
					return
				}
				if !reserveBytes(&used, 256, maxFrame) {
					t.Error("small admission starved")
					return
				}
				used.Add(-256)
			}
		})
	}
	wg.Wait()
	if used.Load() != 4*maxFrame {
		t.Fatal("incorrect outstanding reservation", used.Load())
	}
}

func TestStandaloneBusyRespondsAfterReleasingFrame(t *testing.T) {
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var used atomic.Int64
	g := Gateway{Config: &config.Config{MaxFrame: 4096}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tcp, err := ln.AcceptTCP()
		if err != nil {
			return
		}
		g.handleAdmitted(t.Context(), tcp, &used, func() bool {
			if used.Load() != 0 {
				t.Error("frame still reserved at dispatch")
			}
			return false
		})
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { conn.Close(); <-done }()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if err := wire.JSON(conn, wire.Request{Request: "active check heartbeat", Host: "fixture"}); err != nil {
		t.Fatal(err)
	}
	frame, err := wire.Read(conn, 4096)
	var reply struct{ Response string }
	if err != nil || json.Unmarshal(frame, &reply) != nil || reply.Response != "failed" {
		t.Fatal("missing busy response", err, string(frame))
	}
}

func TestCredentialCacheTracksAtomicRotationAndReadFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credential")
	var files credentialFiles
	when := time.Unix(1700000000, 0)
	for _, value := range []string{"old-value", "new-value"} {
		tmp := filepath.Join(dir, "replacement")
		if err := os.WriteFile(tmp, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(tmp, when, when); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		got, err := files.read(path, 64)
		if err != nil || got != value {
			t.Fatal("rotated key was not loaded", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := files.read(path, 64); err == nil {
		t.Fatal("deleted credential remained usable")
	}
	if _, ok := files.entries.Load(path); ok {
		t.Fatal("deleted credential remained cached")
	}
}
