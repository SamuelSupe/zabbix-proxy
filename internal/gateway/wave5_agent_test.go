package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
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

func TestAgentIngressSeparatesHandshakeAndFrameDeadlines(t *testing.T) {
	for _, name := range []string{"standalone", "cluster"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			key := native.PSK{Identity: "fixture", Hex: strings.Repeat("ab", 32)}
			dir := t.TempDir()
			pskFile := filepath.Join(dir, "fixture.psk")
			if err := os.WriteFile(pskFile, []byte(key.Hex), 0600); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(filepath.Join(dir, "state"), 10)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			host := config.Host{Name: "h", Transport: "psk", PSKIdentity: key.Identity, PSKFile: pskFile}
			if err := db.Apply(ctx, &config.Snapshot{Hash: "tls-deadlines", Hosts: []config.Host{host}}); err != nil {
				t.Fatal(err)
			}
			g := &Gateway{Config: &config.Config{MaxFrame: 4096}, Store: db}
			ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				if name == "cluster" {
					c := clusterNode{
						config: clusterConfig{Workers: 4096, MaxFrame: 4096, Node: "self",
							Domains: map[string]domainPlacement{"test": {Primary: "self"}}},
						local: map[string]*clusterDomain{"test": {}},
					}
					c.local["test"].active.Store(g)
					routes := map[string]agentRoute{"h": {Host: "h", Domain: "test", PSKIdentity: key.Identity, PSKHex: key.Hex}}
					tc, digests := agentTLSConfig(config.TLS{}, routes, nil)
					c.agents.Store(&agentDirectory{routes: routes, tls: tc, pskDigests: digests})
					_ = c.acceptAgents(ctx, ln)
					return
				}
				var requests sync.WaitGroup
				defer requests.Wait()
				for {
					tc, err := ln.AcceptTCP()
					if err != nil {
						return
					}
					requests.Go(func() { g.handle(ctx, tc) })
				}
			}()
			defer func() { cancel(); ln.Close(); <-done }()
			dial := func() *net.TCPConn {
				t.Helper()
				conn, err := net.DialTCP("tcp", nil, ln.Addr().(*net.TCPAddr))
				if err != nil {
					t.Fatal(err)
				}
				return conn
			}
			pending := dial()
			defer pending.Close()
			start := time.Now()
			pending.SetReadDeadline(start.Add(5 * time.Second))
			if _, err = pending.Write([]byte{0x16}); err != nil {
				t.Fatal(err)
			}
			client := dial()
			secure, err := native.TLS(client, native.TLSConfig{
				ClientIdentity: key.Identity, Keys: []native.PSK{key}, Deadline: start.Add(8 * time.Second),
			}, false)
			if err != nil {
				t.Fatal(err)
			}
			defer secure.Close()
			afterHandshake := time.Now()
			if _, err := pending.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Fatalf("incomplete TLS handshake was not closed by the listener: %v", err)
			}
			if elapsed := time.Since(start); elapsed < 2*time.Second {
				t.Fatalf("incomplete TLS handshake closed before its deadline: %s", elapsed)
			}
			time.Sleep(time.Until(afterHandshake.Add(agentHandshakeTimeout + 200*time.Millisecond)))
			if err := wire.JSON(secure, wire.Request{Request: "active checks", Host: "h", Version: "7.4.16"}); err != nil {
				t.Fatal(err)
			}
			reply, err := wire.Read(secure, 4096)
			if err != nil || !bytes.Contains(reply, []byte(`"response":"success"`)) {
				t.Fatalf("completed TLS handshake did not retain the frame deadline: %s %v", reply, err)
			}
		})
	}
}

func TestAgentReaderLimitAtMaximumWorkers(t *testing.T) {
	for _, tc := range []struct{ workers, want int }{{1, 32}, {32, 128}, {4096, 256}} {
		if got := agentReaderLimit(tc.workers); got != tc.want {
			t.Errorf("%d workers allowed %d readers, want %d", tc.workers, got, tc.want)
		}
	}
}

func TestCredentialCacheRevalidatesInPlaceRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.psk")
	mtime := time.Now().Truncate(time.Second)
	oldKey, rotatedKey := strings.Repeat("ab", 32), strings.Repeat("ef", 32)
	replace := func(key string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	var cache credentialFiles
	assertKey := func(key string) {
		t.Helper()
		if got, err := cache.read(path, 64); err != nil || got != key {
			t.Fatalf("credential bytes did not match the current key: %v", err)
		}
	}
	replace(oldKey)
	assertKey(oldKey)
	replace(rotatedKey)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cache.entries.Store(path, credentialFile{info: info, data: oldKey, cachedAt: mtime})
	assertKey(rotatedKey)

	// Simulate matching file metadata on a coarse-timestamp filesystem, and
	// expire the entry without a wall-clock wait.
	mtime = mtime.Add(-time.Minute)
	replace(oldKey)
	assertKey(oldKey)
	replace(rotatedKey)
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cache.entries.Store(path, credentialFile{info: info, data: oldKey, cachedAt: time.Now().Add(-credentialRecheck)})
	assertKey(rotatedKey)
	assertKey(rotatedKey)
}

func TestActiveChecksNoLogCacheIsConcurrentAndRevisionScoped(t *testing.T) {
	const key = "custom[\x01\x0b<&>\u2028日本語]"
	snap := &config.Snapshot{Revision: 1, Hosts: []config.Host{{Name: "h", Items: []config.Item{
		{ID: 1, Key: key, OriginalKey: key, Delay: "60s", Timeout: "3s", Mode: "active"},
	}}}}
	g := &Gateway{} // A non-log response can render without a store cursor read.
	check := func(snapshot *config.Snapshot, version string, delay any) {
		t.Helper()
		var out bytes.Buffer
		g.sendActiveChecks(t.Context(), &out, g.hostsFor(snapshot).byName["h"], snapshot.Revision, wire.Request{Version: version, Variant: 1})
		payload, err := wire.Read(&out, 4096)
		quotedKey, _ := json.Marshal(key)
		quotedDelay, _ := json.Marshal(delay)
		want := fmt.Sprintf(`{"response":"success","config_revision":%d,"data":[{"key":%s,"key_orig":%s,"itemid":1,"delay":%s,"timeout":"3s","lastlogsize":0,"mtime":0}]}`,
			snapshot.Revision, quotedKey, quotedKey, quotedDelay)
		if err != nil || string(payload) != want {
			t.Errorf("%s: response %s, want %s: %v", version, payload, want, err)
		}
	}
	var readers sync.WaitGroup
	for range 16 {
		readers.Go(func() { check(snap, "6.0.49", 60) })
		readers.Go(func() { check(snap, "7.0.0", "60s") })
	}
	readers.Wait()
	check(&config.Snapshot{Revision: 2, Hosts: snap.Hosts}, "7.4.16", "60s")
}

func TestActiveCheckJSONStringMatchesWireEscaping(t *testing.T) {
	input := []string{"", "<?>\"\\", "\u2028\u2029", "⛸\uFFFD☃", "\xc0\xaf\xed\xa0\x80"}
	for i := range 256 {
		input = append(input, string([]byte{'a', byte(i), 'z'}))
	}
	for _, value := range input {
		want, _ := json.Marshal(value)
		if got := appendJSONString(nil, value); !bytes.Equal(got, want) {
			t.Fatalf("quoted %q as %s, want %s", value, got, want)
		}
	}
}

func TestAgentFrameReservesJoinScratchUntilReadCompletes(t *testing.T) {
	const size = 16 << 20
	stream, peer := net.Pipe()
	defer stream.Close()
	defer peer.Close()
	var used atomic.Int64
	done := make(chan error, 1)
	go func() {
		_, release, err := readAgentFrame(stream, size, &used)
		release()
		done <- err
	}()
	var header [14]byte
	copy(header[:], "ZBXD\x01")
	binary.LittleEndian.PutUint32(header[5:9], size)
	if _, err := peer.Write(header[:]); err != nil {
		t.Fatal(err)
	}
	if got := used.Load(); got != 2*size {
		t.Errorf("reserved %d bytes during chunked read, want %d", got, 2*size)
	}
	peer.Close()
	if err := <-done; err == nil || used.Load() != 0 {
		t.Fatalf("truncated frame leaked reservation: %d %v", used.Load(), err)
	}
	const completeSize = 256 << 10
	var frame bytes.Buffer
	if err := wire.Write(&frame, make([]byte, completeSize), false); err != nil {
		t.Fatal(err)
	}
	payload, release, err := readAgentFrame(&frame, size, &used)
	if err != nil || len(payload) != completeSize || used.Load() != completeSize {
		t.Errorf("completed frame retained scratch reservation: length %d, reserved %d, %v", len(payload), used.Load(), err)
	}
	release()
	if used.Load() != 0 {
		t.Fatalf("completed frame leaked reservation: %d", used.Load())
	}
}
