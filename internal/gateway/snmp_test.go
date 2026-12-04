package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
)

func snmpReceiver(t *testing.T, hosts []config.Host, max int) (*Gateway, func()) {
	t.Helper()
	socket, e := net.ListenPacket("udp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	address := socket.LocalAddr().String()
	socket.Close()
	c := &config.Config{StateDir: filepath.Join(t.TempDir(), "state"), MaxFrame: 1 << 20, MaxPending: max, SNMPTraps: config.SNMPTraps{Listen: address}, Dataway: config.Dataway{URL: "http://127.0.0.1:9", Batch: 1}, Hosts: hosts}
	snapshot, e := c.Compile()
	if e != nil {
		t.Fatal(e)
	}
	if e = engine.Validate(snapshot); e != nil {
		t.Fatal(e)
	}
	s, e := store.Open(c.StateDir, max)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	if e = s.Apply(context.Background(), snapshot); e != nil {
		t.Fatal(e)
	}
	g := &Gateway{Config: c, Store: s}
	stop := startSNMPReceiver(t, g)
	return g, stop
}
func runTrapFixture(parent context.Context, g *Gateway, run func(context.Context, *trapPeerCache) error) error {
	ctx, cancel := context.WithCancel(parent)
	var peers trapPeerCache
	var workers sync.WaitGroup
	workers.Go(func() { g.resolveTrapPeers(ctx, &peers) })
	defer func() { cancel(); workers.Wait() }()
	return run(ctx, &peers)
}

func startSNMPReceiver(t *testing.T, g *Gateway) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	before, _ := g.Store.State(ctx, "snmp:engine:boots")
	go func() { done <- runTrapFixture(ctx, g, g.receiveSNMPTraps) }()
	waitConfiguration(t, func() bool {
		raw, e := g.Store.State(ctx, "snmp:engine:boots")
		return e == nil && raw != "" && raw != before
	})
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}
func trapHost(name string, iface config.SNMPInterface) config.Host {
	iface.ID = "snmp1"
	iface.Address = "127.0.0.1:161"
	return config.Host{Name: name, SNMPInterfaces: []config.SNMPInterface{iface}, Items: []config.Item{{Key: `snmptrap["linkDown"]`, Mode: "snmptrap", Delay: "0", ValueType: "log"}, {Key: "snmptrap.fallback", Mode: "snmptrap", Delay: "0", ValueType: "log"}}}
}

func TestRealNetSNMPTrapSecurityMatrixAndRouting(t *testing.T) {
	binary, e := exec.LookPath("snmptrap")
	if e != nil {
		t.Skip("Net-SNMP CLI required")
	}
	type testCase struct {
		host config.Host
		args []string
	}
	var cases []testCase
	cases = append(cases, testCase{trapHost("v1", config.SNMPInterface{Version: "1", Community: "one"}), []string{"-v1", "-c", "one"}}, testCase{trapHost("v2", config.SNMPInterface{Version: "2c", Community: "two"}), []string{"-v2c", "-c", "two"}})
	cases = append(cases, testCase{trapHost("v3none", config.SNMPInterface{Version: "3", SecurityName: "none", SecurityLevel: "noAuthNoPriv"}), []string{"-v3", "-l", "noAuthNoPriv", "-u", "none"}})
	for _, auth := range []string{"MD5", "SHA1", "SHA224", "SHA256", "SHA384", "SHA512"} {
		wire := auth
		if auth == "SHA1" {
			wire = "SHA"
		}
		name := "user_" + auth
		iface := config.SNMPInterface{Version: "3", SecurityName: name, SecurityLevel: "authNoPriv", AuthProtocol: auth, AuthPassphrase: "authentication-secret"}
		args := []string{"-v3", "-u", name, "-l", "authNoPriv", "-a", wire, "-A", "authentication-secret", "-e", "80000000010203040506", "-Z", "5,100"}
		cases = append(cases, testCase{trapHost(name, iface), args})
		for _, priv := range []struct{ name, wire string }{{"DES", "DES"}, {"AES128", "AES"}, {"AES192", "AES-192"}, {"AES256", "AES-256"}, {"AES192C", "AES-192-C"}, {"AES256C", "AES-256-C"}} {
			name := "user_" + auth + "_" + priv.name
			iface.SecurityName = name
			iface.SecurityLevel = "authPriv"
			iface.PrivProtocol = priv.name
			iface.PrivPassphrase = "privacy-secret"
			args := []string{"-v3", "-u", name, "-l", "authPriv", "-a", wire, "-A", "authentication-secret", "-x", priv.wire, "-X", "privacy-secret", "-e", "80000000010203040506", "-Z", "5,100"}
			cases = append(cases, testCase{trapHost(name, iface), args})
		}
	}
	var hosts []config.Host
	for _, c := range cases {
		if c.host.Name == "user_SHA256" {
			c.host.StateIdentity = "host/stable-trap-source"
		}
		hosts = append(hosts, c.host)
	}
	g, stop := snmpReceiver(t, hosts, 10000)
	defer stop()
	ctx := t.Context()
	security := &gosnmp.UsmSecurityParameters{UserName: "user_SHA256", AuthoritativeEngineID: "\x80\x00\x00\x00\x01\x02\x03\x04\x05\x06"}
	legacyClock := trapClockKey("user_SHA256", security)
	stableClock := trapClockKey("host/stable-trap-source", security)
	snapshot, err := g.Store.Snapshot(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"Boots":5,"Clock":100,"Observed":%d}`, time.Now().Unix())
	if _, _, err := g.Store.AcceptCollected(ctx, snapshot, "user_SHA256", nil, map[string]string{legacyClock: raw}, ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.host.Name, func(t *testing.T) {
			args := append([]string{"-m", ""}, tc.args...)
			args = append(args, g.Config.SNMPTraps.Listen)
			if tc.host.Name == "v1" {
				args = append(args, ".1.3.6.1.4.1.99999", "127.0.0.1", "2", "0", "100")
			} else {
				args = append(args, "100", ".1.3.6.1.6.3.1.1.5.3")
			}
			args = append(args, ".1.3.6.1.4.1.99999.1", "s", "security-matrix")
			cmd := exec.Command(binary, args...)
			cmd.Env = append(os.Environ(), "MIBS=", "SNMP_PERSISTENT_DIR="+dir)
			if out, e := cmd.CombinedOutput(); e != nil {
				t.Fatalf("net-snmp sender: %v %s", e, out)
			}
			waitConfiguration(t, func() bool { status, _ := g.Store.Status(context.Background()); return status["inbox"] == 1 })
			if tc.host.Name == "user_SHA256" {
				stable, err := g.Store.State(ctx, stableClock)
				if err != nil || !strings.Contains(stable, "host/stable-trap-source") {
					t.Fatal("trap clock was not transferred to the stable identity", stable, err)
				}
				legacy, err := g.Store.State(ctx, legacyClock)
				if err != nil || legacy != "" {
					t.Fatal("legacy trap clock survived its transfer", legacy, err)
				}
			}
			in, e := g.Store.Next(context.Background())
			if e != nil || in.Host != tc.host.Name || in.Value.Value == nil || !strings.Contains(*in.Value.Value, "security-matrix") {
				t.Fatal(in, e)
			}
			snapshot, _ := g.Store.Snapshot(context.Background(), 0)
			var item config.Item
			for _, host := range snapshot.Hosts {
				if host.Name == in.Host {
					for _, it := range host.Items {
						if it.ID == in.ItemID {
							item = it
						}
					}
				}
			}
			if item.Key != `snmptrap["linkDown"]` {
				t.Fatal("trap did not match regular item", item)
			}
			eng := &engine.Engine{Store: g.Store}
			result, e := eng.Process(context.Background(), in)
			if e != nil {
				t.Fatal(e)
			}
			if e = g.Store.Commit(context.Background(), in, result); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestInformCommitDedupCapacityAndRestart(t *testing.T) {
	for _, version := range []string{"2c", "3"} {
		t.Run(version, func(t *testing.T) {
			g, stop := snmpReceiver(t, []config.Host{trapHost("inform", config.SNMPInterface{Version: version, Community: "two", SecurityName: "inform", SecurityLevel: "authPriv", AuthProtocol: "SHA256", AuthPassphrase: "authentication-secret", PrivProtocol: "AES128", PrivPassphrase: "privacy-secret"})}, 1)
			snapshot, _ := g.Store.Snapshot(context.Background(), 0)
			iface := snapshot.Hosts[0].SNMPInterfaces[0]
			iface.Address = g.Config.SNMPTraps.Listen
			client, e := snmp.Client(context.Background(), iface, "200ms")
			if e != nil {
				t.Fatal(e)
			}
			client.Retries = 0
			if e = client.Connect(); e != nil {
				t.Fatal(e)
			}
			defer client.Conn.Close()
			trap := gosnmp.SnmpTrap{IsInform: true, Variables: []gosnmp.SnmpPDU{{Name: ".1.3.6.1.2.1.1.3.0", Type: gosnmp.TimeTicks, Value: uint32(100)}, {Name: ".1.3.6.1.6.3.1.1.4.1.0", Type: gosnmp.ObjectIdentifier, Value: ".1.3.6.1.6.3.1.1.5.4"}}}
			var requestID uint32 = 42
			for i := 0; i < 2; i++ {
				client.SetRequestID(requestID - 1)
				response, err := client.SendTrap(trap)
				if err != nil {
					t.Fatal(err)
				}
				requestID = response.RequestID
			}
			status, _ := g.Store.Status(context.Background())
			if status["inbox"] != 1 {
				t.Fatal("Inform retry duplicated durable receipt", status)
			}
			client.SetRequestID(requestID)
			if _, e = client.SendTrap(trap); e == nil {
				t.Fatal("unpersisted Inform acknowledged while WAL full")
			}
			stop()
			g.Store.Close()
			s, e := store.Open(g.Config.StateDir, 1)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			g.Store = s
			stop = startSNMPReceiver(t, g)
			defer stop()
			if sec, ok := client.SecurityParameters.(*gosnmp.UsmSecurityParameters); ok {
				sec.AuthoritativeEngineBoots = 2
				sec.AuthoritativeEngineTime = 0
			}
			client.SetRequestID(requestID - 1)
			if _, e = client.SendTrap(trap); e != nil {
				t.Fatal("durable retry failed after restart", e)
			}
			status, _ = s.Status(context.Background())
			if status["inbox"] != 1 {
				t.Fatal(status)
			}
			boots, _ := s.State(context.Background(), "snmp:engine:boots")
			if boots != "2" {
				t.Fatal("SNMP engine boots not durable", boots)
			}
		})
	}
}

func TestTrapFileCursorAndRenameRotation(t *testing.T) {
	g, stop := snmpReceiver(t, []config.Host{trapHost("file", config.SNMPInterface{Version: "2c", Community: "unused"})}, 100)
	stop()
	path := filepath.Join(t.TempDir(), "traps.log")
	g.Config.SNMPTraps.File = path
	if e := os.WriteFile(path, []byte("2026-11-07 ZBXTRAP 127.0.0.1\nlinkDown first\n"), 0600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
	waitConfiguration(t, func() bool { status, _ := g.Store.Status(ctx); return status["inbox"] == 1 })
	cancel()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	ctx, cancel = context.WithCancel(context.Background())
	go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
	if e := os.Rename(path, path+".1"); e != nil {
		t.Fatal(e)
	}
	os.WriteFile(path, []byte("2026-11-07 ZBXTRAP 127.0.0.1\nlinkDown second\n"), 0600)
	waitConfiguration(t, func() bool { status, _ := g.Store.Status(ctx); return status["inbox"] == 2 })
	cancel()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}

func TestTrapFileDrainsRenamedHandleAndSkipsIncompleteTail(t *testing.T) {
	g, stop := snmpReceiver(t, []config.Host{trapHost("file", config.SNMPInterface{Version: "2c", Community: "unused"})}, 100)
	stop()
	path := filepath.Join(t.TempDir(), "traps.log")
	g.Config.SNMPTraps.File = path
	const header = "2026-11-07 ZBXTRAP 127.0.0.1\n"
	if err := os.WriteFile(path, []byte(header+"linkDown first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	wait := func(want int64) {
		waitConfiguration(t, func() bool { s, _ := g.Store.Status(ctx); return s["inbox"] == want })
	}
	wait(1)
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	old, err := os.OpenFile(path+".1", os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.WriteString(header + "linkDown second\n" + header + "incomplete")
	old.Close()
	if err != nil {
		t.Fatal(err)
	}
	wait(2) // The replacement does not exist yet.
	if err := os.WriteFile(path, []byte(header+"linkDown third\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wait(3)
	// Truncate while a partial record is buffered. The new file is larger
	// than the last committed offset but smaller than the descriptor offset.
	current, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = current.WriteString(header + "linkDown fourth\n" + header + strings.Repeat("x", 512))
	current.Close()
	if err != nil {
		t.Fatal(err)
	}
	wait(4)
	if err := os.WriteFile(path, []byte(header+strings.Repeat("padding ", 20)+"linkDown fifth\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wait(5)
	for _, want := range []string{"first", "second", "third", "fourth", "fifth"} {
		in, err := g.Store.Next(ctx)
		if err != nil || in.Value.Value == nil || !strings.HasSuffix(*in.Value.Value, "linkDown "+want) {
			t.Fatalf("expected %s trap: %+v, %v", want, in, err)
		}
		if err := g.Store.Commit(ctx, in, store.Result{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativeSNMPTrapComparison(t *testing.T) {
	path := os.Getenv("ZABBIX_NATIVE_VECTORS")
	if path == "" {
		t.Skip("run scripts/zabbix-semantics.py for original trap history")
	}
	dir := filepath.Dir(path)
	raw, err := os.ReadFile(filepath.Join(dir, "snmp-trap.json"))
	if os.IsNotExist(err) {
		t.Skip("older oracle has no SNMP trap fixture")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Record string
		Native struct {
			Value, Source string
			Timestamp     string
		}
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	export, err := os.ReadFile(filepath.Join(dir, "snmp-export.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := &config.Config{}
	if err = c.ImportBytes(export); err != nil {
		t.Fatal(err)
	}
	g, stop := snmpReceiver(t, c.Hosts, 100)
	stop()
	g.Config.SNMPTraps.File = filepath.Join(t.TempDir(), "native-trap.log")
	if err = os.WriteFile(g.Config.SNMPTraps.File, []byte(fixture.Record), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitConfiguration(t, func() bool { s, _ := g.Store.Status(ctx); return s["inbox"] == 1 })
	in, err := g.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if in.Value.Value == nil || *in.Value.Value != fixture.Native.Value || strconv.FormatInt(in.Value.Timestamp, 10) != fixture.Native.Timestamp || in.Value.Source != fixture.Native.Source {
		t.Fatalf("native %+v gateway %+v", fixture.Native, in.Value)
	}
}

func TestTrapArchiveRecoveredAfterRestartWithUncleanPath(t *testing.T) {
	g, stop := snmpReceiver(t, []config.Host{trapHost("file", config.SNMPInterface{Version: "2c", Community: "unused"})}, 100)
	stop()
	path := t.TempDir() + "//traps.log"
	g.Config.SNMPTraps.File = path
	const header = "2026-11-07 ZBXTRAP 127.0.0.1\nlinkDown "
	if err := os.WriteFile(path, []byte(header+"first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(count int64) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		waitConfiguration(t, func() bool { st, _ := g.Store.Status(ctx); return st["inbox"] >= count })
	}
	read(1)
	rawKey := fmt.Sprintf("snmp:trap-file:%x", sha256.Sum256([]byte(path)))
	if cursor, err := g.Store.State(t.Context(), rawKey); err != nil || cursor == "" {
		t.Fatalf("trap cursor must use the configured path: %q %v", cursor, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprint(f, header+"second\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(header+"third\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".1", path+".2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".0", []byte(header+"fourth\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(header+"fifth\n"), 0600); err != nil {
		t.Fatal(err)
	}
	g.Store.Close()
	reopened, openErr := store.Open(g.Config.StateDir, 100)
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer reopened.Close()
	g.Store = reopened
	read(5)
	var messages []string
	for {
		in, err := g.Store.Next(t.Context())
		if err == store.ErrEmpty {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, *in.Value.Value)
		if err = g.Store.Commit(t.Context(), in, store.Result{}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"first", "second", "third", "fourth", "fifth"}
	if len(messages) != len(want) {
		t.Fatalf("unexpected messages after restart: %v", messages)
	}
	for i, suffix := range want {
		if !strings.HasSuffix(messages[i], suffix) {
			t.Fatalf("record %d after restart: %q, want suffix %q", i, messages[i], suffix)
		}
	}
}

func TestPollBatchFitsQueue(t *testing.T) {
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := socket.LocalAddr().String()
	socket.Close()
	h := config.Host{Name: "device", SNMPInterfaces: []config.SNMPInterface{{ID: "snmp1", Version: "2c", Community: "test", Address: addr}}}
	for i := range 3 {
		h.Items = append(h.Items, config.Item{Key: fmt.Sprintf("k%d", i), Mode: "snmp", SNMPOID: fmt.Sprintf("1.3.6.1.2.1.1.%d.0", i+1), Delay: "30s", Timeout: "1s", ValueType: "text"})
	}
	g, stop := snmpReceiver(t, []config.Host{h}, 2)
	stop()
	g.Config.Workers = 1
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { g.poll(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitConfiguration(t, func() bool { st, _ := g.Store.Status(ctx); return st["inbox"] > 0 })
	// The SNMP read completes even for an unavailable endpoint. Its
	// unsupported samples must reach the WAL before the worker takes another job.
	first, err := g.Store.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.Value.State != 1 {
		t.Fatalf("expected unavailable endpoint sample, got %+v", first.Value)
	}
}

func TestTrapReaderResumesAtNextHeader(t *testing.T) {
	g, stop := snmpReceiver(t, []config.Host{trapHost("file", config.SNMPInterface{Version: "2c", Community: "unused"})}, 100)
	stop()
	path := filepath.Join(t.TempDir(), "traps.log")
	g.Config.SNMPTraps.File = path
	g.Config.MaxFrame = 1024
	const header = "2026-11-07 ZBXTRAP 127.0.0.1\nlinkDown "
	input := "bad prefix\n" + header + strings.Repeat("x", 140000) + "\n" + header + "valid\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
	waitConfiguration(t, func() bool { st, _ := g.Store.Status(ctx); return st["inbox"] == 1 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	in, err := g.Store.Next(t.Context())
	if err != nil || !strings.HasSuffix(*in.Value.Value, "valid") {
		t.Fatal(in, err)
	}
}

func TestTrapFileDateRotationSkipsHistoricalArchive(t *testing.T) {
	g, stop := snmpReceiver(t, []config.Host{trapHost("file", config.SNMPInterface{Version: "2c", Community: "fixture"})}, 100)
	stop()
	path := filepath.Join(t.TempDir(), "snmptrapd.log")
	g.Config.SNMPTraps.File = path
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(name, []byte("ZBXTRAP 127.0.0.1\nlinkDown "+body+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path+".20261201", "history")
	write(path, "first")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runTrapFixture(ctx, g, g.readSNMPTrapFile) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("trap reader did not stop")
		}
	}()
	waitValue := func(want string) {
		t.Helper()
		waitConfiguration(t, func() bool {
			in, err := g.Store.Next(ctx)
			if err == store.ErrEmpty {
				return false
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(*in.Value.Value, want) {
				t.Fatalf("received %q, want %q", *in.Value.Value, want)
			}
			if err := g.Store.Commit(ctx, in, store.Result{}); err != nil {
				t.Fatal(err)
			}
			return true
		})
	}
	waitValue("first")
	if err := os.Rename(path, path+".20261202"); err != nil {
		t.Fatal(err)
	}
	write(path, "active")
	waitValue("active")
	for _, suffix := range []string{".00", ".01", ".1001", ".20261202", ".20261202153000"} {
		next, err := nextTrapFile(ctx, path, path+suffix)
		if err != nil || next != path {
			t.Fatal(suffix, next, err)
		}
	}
}

func TestTrapPeerRetainsLastSuccessfulResolution(t *testing.T) {
	var peers sync.Map
	ip := net.IPv4(192, 0, 2, 1)
	iface := config.SNMPInterface{Address: "router.example:161"}
	for _, failure := range []bool{false, true} {
		refreshTrapAddress(t.Context(), &peers, "router.example", func(context.Context, string, string) ([]net.IP, error) {
			if failure {
				return nil, context.DeadlineExceeded
			}
			return []net.IP{ip}, nil
		})
		if !trapFilePeer(iface, ip.String(), &peers) || !trapPeer(iface, ip, &peers) {
			t.Fatal("lost cached trap route", failure)
		}
	}
}

func TestTrapHeaderScanAcrossLongPartialLine(t *testing.T) {
	var scan trapHeaderScan
	b := []byte("stamp ZBXTRAP 127.0.0.1\n")
	for range 40 {
		if h := scan.find(b); len(h) != 1 {
			t.Fatal("lost first header", h)
		}
		b = append(b, strings.Repeat("x", 8192)...)
	}
	b = append(b, "\npartial ZBX"...)
	if h := scan.find(b); len(h) != 1 {
		t.Fatal(h)
	}
	b = append(b, "TRAP localhost\nbody\n"...)
	h := scan.find(b)
	if len(h) != 2 || string(b[h[1][2]:h[1][3]]) != "localhost" {
		t.Fatal("split header not found", h)
	}
}

func TestTrapCodecDeduplicatesSharedUSMCredentials(t *testing.T) {
	iface := config.SNMPInterface{Version: "3", SecurityName: "shared", SecurityLevel: "authPriv",
		AuthProtocol: "SHA256", AuthPassphrase: "authentication-secret", PrivProtocol: "AES128", PrivPassphrase: "privacy-secret"}
	snapshot := &config.Snapshot{}
	for n := range 200 {
		snapshot.Hosts = append(snapshot.Hosts, trapHost(strconv.Itoa(n), iface))
	}
	count := func(want int) {
		t.Helper()
		codec := trapCodec(snapshot, nil)
		keys, err := codec.GetTrapSecurityParametersTable().Get(iface.SecurityName)
		if err != nil || len(keys) != want {
			t.Fatalf("USM user has %d entries, want %d: %v", len(keys), want, err)
		}
	}
	count(1)
	iface.PrivPassphrase = "different-privacy-secret"
	snapshot.Hosts = append(snapshot.Hosts, trapHost("distinct", iface))
	count(2)
}

func TestTrapPeerGateRunsBeforeSNMPDecode(t *testing.T) {
	disabled := false
	host := trapHost("device", config.SNMPInterface{Version: "3", TrapSources: []string{
		"192.0.2.1", "::ffff:192.0.2.1", "192.0.2.0/24", "router.example",
	}})
	other := trapHost("other", config.SNMPInterface{Version: "3", TrapSources: []string{"router.example"}})
	off := trapHost("off", config.SNMPInterface{Version: "3", TrapSources: []string{"198.51.100.5"}})
	off.Enabled = &disabled
	view := &config.Snapshot{Hosts: []config.Host{host, other, off}}
	var table trapReceiverConfig
	table.refresh(&Gateway{}, view, time.Now())
	var decoded bytes.Buffer
	table.codec.Logger = gosnmp.NewLogger(log.New(&decoded, "", 0))
	discovery := &gosnmp.SnmpPacket{Version: gosnmp.Version3, MsgFlags: gosnmp.Reportable,
		SecurityModel: gosnmp.UserSecurityModel, SecurityParameters: &gosnmp.UsmSecurityParameters{},
		MsgID: 1, MsgMaxSize: 65535, RequestID: 1, PDUType: gosnmp.GetRequest}
	body, err := discovery.MarshalMsg()
	if err != nil {
		t.Fatal(err)
	}
	var peers trapPeerCache
	peers.byIP.Store(&map[netip.Addr][]string{
		netip.MustParseAddr("192.0.2.1"):   {"router.example"},
		netip.MustParseAddr("203.0.113.1"): {"router.example"},
	})
	for _, ip := range []string{"198.51.100.1", "198.51.100.5"} {
		packet, routes := table.decode(trapDatagram{body, &net.UDPAddr{IP: net.ParseIP(ip)}}, &peers)
		if packet != nil || len(routes) != 0 || decoded.Len() != 0 {
			t.Fatalf("unauthorized peer %s reached the decoder", ip)
		}
	}
	for _, tc := range []struct {
		ip string
		n  int
	}{{"192.0.2.1", 2}, {"192.0.2.2", 1}, {"203.0.113.1", 2}} {
		packet, routes := table.decode(trapDatagram{body, &net.UDPAddr{IP: net.ParseIP(tc.ip)}}, &peers)
		if packet == nil || packet.PDUType != gosnmp.GetRequest || len(routes) != tc.n || decoded.Len() == 0 {
			t.Fatalf("peer %s did not reach the decoder with %d distinct routes: %v", tc.ip, tc.n, routes)
		}
		for i, index := range routes {
			if index != i {
				t.Fatalf("routes out of snapshot order: %v", routes)
			}
		}
		decoded.Reset()
	}
}

func TestTrapCodecRefreshFollowsCredentialContentAndRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const old, rotated = "old-authentication-key", "new-authentication-key"
	write(old)
	host := trapHost("device", config.SNMPInterface{Version: "3", SecurityName: "user", SecurityLevel: "authNoPriv",
		AuthProtocol: "SHA256", AuthPassphraseFile: path})
	view := &config.Snapshot{Revision: 1, Hosts: []config.Host{host}}
	g := &Gateway{}
	var table trapReceiverConfig
	now := time.Now()
	table.refresh(g, view, now)
	first := table.codec
	write(old + "\n")
	table.refresh(g, view, now.Add(5*time.Second))
	if table.codec != first {
		t.Fatal("unchanged USM credentials rebuilt the codec")
	}
	write(rotated)
	table.refresh(g, view, now.Add(10*time.Second))
	keys, err := table.codec.GetTrapSecurityParametersTable().Get("user")
	if table.codec == first || err != nil || len(keys) != 1 ||
		keys[0].(*gosnmp.UsmSecurityParameters).AuthenticationPassphrase != rotated {
		t.Fatal("rotated USM credential was not loaded", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	table.refresh(g, view, now.Add(15*time.Second))
	if _, err := table.codec.GetTrapSecurityParametersTable().Get("user"); err == nil {
		t.Fatal("deleted USM credential was retained")
	}
	table.refresh(g, &config.Snapshot{Revision: 2}, now.Add(16*time.Second))
	if table.snapshot.Revision != 2 || len(table.index.routes) != 0 || len(table.files) != 0 {
		t.Fatal("configuration change retained old trap routes or credentials")
	}
}

func TestConsumeTrapBufferReleasesLargeBackingArray(t *testing.T) {
	const size = 32 << 20
	buffer := make([]byte, size)
	const pending = "next ZBXTRAP 127.0.0.1\nunfinished\n"
	copy(buffer[size-len(pending):], pending)
	if got := consumeBuffer(buffer, len(buffer)); got != nil {
		t.Fatal("fully consumed trap buffer retained storage")
	}
	if got := consumeBuffer(buffer, size-len(pending)); string(got) != pending {
		t.Fatalf("trap data lost during compaction: %q", got)
	} else if &got[0] == &buffer[size-len(pending)] {
		t.Fatal("pending trap still points into the large backing array")
	}
}
