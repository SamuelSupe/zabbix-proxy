package snmp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	"zabbix-proxy/internal/config"
)

func TestNetSNMPCollectionSecurityAndDiscovery(t *testing.T) {
	binary, err := exec.LookPath("snmpd")
	if err != nil {
		t.Skip("real net-snmp daemon required (provided by Dockerfile.dev)")
	}
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := socket.LocalAddr().String()
	socket.Close()
	dir := t.TempDir()
	var text strings.Builder
	fmt.Fprintf(&text, "agentAddress udp:%s,tcp:%s\nsysName FixtureDevice\nsysLocation Rack-A\nsysDescr SNMPFixture\nrocommunity test-community 127.0.0.1\n", address, address)
	protocols := []struct{ name, wire string }{{"DES", "DES"}, {"AES128", "AES"}, {"AES192", "AES-192"}, {"AES256", "AES-256"}, {"AES192C", "AES-192-C"}, {"AES256C", "AES-256-C"}}
	var cases []config.SNMPInterface
	for _, version := range []string{"1", "2c"} {
		cases = append(cases, config.SNMPInterface{ID: "if1", Address: address, Version: version, Community: "test-community"})
	}
	cases = append(cases, config.SNMPInterface{ID: "if1", Address: address, Version: "3", SecurityName: "noauth", SecurityLevel: "noAuthNoPriv"})
	text.WriteString("createUser noauth\nrouser noauth noauth\n")
	for _, auth := range []string{"MD5", "SHA1", "SHA224", "SHA256", "SHA384", "SHA512"} {
		wire := auth
		if auth == "SHA1" {
			wire = "SHA"
		}
		name := "user_" + auth
		fmt.Fprintf(&text, "createUser %s %s authentication-secret\nrouser %s auth\n", name, wire, name)
		cases = append(cases, config.SNMPInterface{ID: "if1", Address: address, Version: "3", SecurityName: name, SecurityLevel: "authNoPriv", AuthProtocol: auth, AuthPassphrase: "authentication-secret"})
		for _, priv := range protocols {
			name := "user_" + auth + "_" + priv.name
			fmt.Fprintf(&text, "createUser %s %s authentication-secret %s privacy-secret\nrouser %s priv\n", name, wire, priv.wire, name)
			cases = append(cases, config.SNMPInterface{ID: "if1", Address: address, Version: "3", SecurityName: name, SecurityLevel: "authPriv", AuthProtocol: auth, AuthPassphrase: "authentication-secret", PrivProtocol: priv.name, PrivPassphrase: "privacy-secret"})
		}
	}
	path := filepath.Join(dir, "snmpd.conf")
	if err = os.WriteFile(path, []byte(text.String()), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "snmpd.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(binary, "-f", "-Lo", "-C", "-c", path)
	cmd.Env = append(os.Environ(), "MIBS=", "SNMP_PERSISTENT_DIR="+dir)
	cmd.Stdout = log
	cmd.Stderr = log
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	zero := 0
	item := config.Item{Key: "sysname", SNMPOID: "sysName.0", Mode: "snmp", ValueType: "text", Timeout: "1s"}
	for until := time.Now().Add(5 * time.Second); ; {
		h := config.Host{SNMPInterfaces: []config.SNMPInterface{cases[1]}}
		if err = config.ExpandSNMP(&h, dir); err != nil {
			t.Fatal(err)
		}
		r := Collect(context.Background(), h, []config.Item{item}, 1<<20)
		if r[0].Err == nil {
			break
		}
		if time.Now().After(until) {
			b, _ := os.ReadFile(filepath.Join(dir, "snmpd.log"))
			t.Fatalf("daemon readiness: %v %s", r, b)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, iface := range cases {
		t.Run(iface.Version+"/"+iface.SecurityName, func(t *testing.T) {
			iface.Retries = &zero
			host := config.Host{SNMPInterfaces: []config.SNMPInterface{iface}}
			if err := config.ExpandSNMP(&host, dir); err != nil {
				t.Fatal(err)
			}
			got := Collect(context.Background(), host, []config.Item{item}, 1<<20)
			if got[0].Err != nil || got[0].Value != "FixtureDevice" {
				t.Fatalf("real Net-SNMP %s %s %s: %+v", iface.Version, iface.AuthProtocol, iface.PrivProtocol, got)
			}
		})
	}
	t.Run("device object inventory", func(t *testing.T) {
		for _, iface := range cases {
			if iface.Version == "3" && iface.SecurityName != "user_SHA256_AES128" {
				continue
			}
			iface.Retries = &zero
			h := config.Host{SNMPInterfaces: []config.SNMPInterface{iface}}
			if err := config.ExpandSNMP(&h, dir); err != nil {
				t.Fatal(err)
			}
			readGetNexts := func() uint64 {
				stat := item
				stat.SNMPOID = ".1.3.6.1.2.1.11.16.0"
				got := Collect(context.Background(), h, []config.Item{stat}, 1<<20)[0]
				value, err := strconv.ParseUint(got.Value, 10, 64)
				if got.Err != nil || err != nil {
					t.Fatal(got, err)
				}
				return value
			}
			var before uint64
			if iface.Version == "1" {
				before = readGetNexts()
			}
			var collector Collector
			defer collector.Close()
			device := collector.CollectDevice(t.Context(), h.SNMPInterfaces[0], 1<<20)
			if iface.Version == "3" {
				client, err := Client(t.Context(), h.SNMPInterfaces[0], item.Timeout)
				if err != nil {
					t.Fatal(err)
				}
				id := sessionIdentity(client)
				entry := collector.idle[id]
				if entry == nil {
					t.Fatal("inventory did not retain its SNMPv3 connection")
				}
				first := entry.Value.(idleSession).client
				if result := collector.Collect(t.Context(), h, []config.Item{item}, 1<<20)[0]; result.Err != nil || result.Value != "FixtureDevice" {
					t.Fatal(result)
				}
				if next := collector.idle[id]; next == nil || next.Value.(idleSession).client != first {
					t.Fatal("item collection did not reuse the inventory session")
				}
			}
			if device == nil || device.Name != "FixtureDevice" || device.Location != "Rack-A" || device.Uptime == nil || len(device.Interfaces) == 0 {
				t.Fatalf("SNMP %s %s: %+v", iface.Version, iface.SecurityName, device)
			}
			if iface.Version == "1" {
				requests := readGetNexts() - before
				t.Logf("SNMPv1 inventory used %d GETNEXT requests for %d interfaces", requests, len(device.Interfaces))
				if requests > uint64(15*len(device.Interfaces)+8) {
					t.Fatal("inventory traversed unused table columns", requests)
				}
			}
		}
	})
	host := config.Host{SNMPInterfaces: []config.SNMPInterface{cases[1]}}
	host.SNMPInterfaces[0].MaxRepetitions = 256
	config.ExpandSNMP(&host, dir)
	t.Run("TCP", func(t *testing.T) {
		h := host
		h.SNMPInterfaces = append([]config.SNMPInterface(nil), host.SNMPInterfaces...)
		h.SNMPInterfaces[0].Transport = "tcp"
		got := Collect(context.Background(), h, []config.Item{item}, 1<<20)
		if got[0].Err != nil || got[0].Value != "FixtureDevice" {
			t.Fatal(got)
		}
	})
	t.Run("retained TCP rows match UDP across packets", func(t *testing.T) {
		var udp []string
		for _, transport := range []string{"udp", "tcp"} {
			iface := host.SNMPInterfaces[0]
			iface.Transport = transport
			x, err := Client(t.Context(), iface, "1s")
			if err != nil {
				t.Fatal(err)
			}
			if err := x.Connect(); err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			rows, err := walk(x, ".1.3.6.1.2.1.1.9.1.3", 1<<20, false)
			if err != nil || len(rows) < 2 {
				t.Fatal(len(rows), err)
			}
			var values []string
			for _, row := range rows {
				values = append(values, string(row.Value.([]byte)))
			}
			if transport == "udp" {
				udp = values
			} else if !slices.Equal(values, udp) {
				t.Fatalf("TCP retained values %q, expected %q", values, udp)
			}
		}
	})
	t.Run("v3 partial walk discards session", func(t *testing.T) {
		iface := cases[2]
		iface.Retries = &zero
		h := config.Host{SNMPInterfaces: []config.SNMPInterface{iface}}
		if err := config.ExpandSNMP(&h, dir); err != nil {
			t.Fatal(err)
		}
		var c Collector
		defer c.Close()
		if r := c.Collect(t.Context(), h, []config.Item{item}, 1<<20)[0]; r.Err != nil {
			t.Fatal(r)
		}
		if len(c.idle) != 1 {
			t.Fatal("healthy v3 session was not retained")
		}
		for _, entry := range c.idle {
			idle := entry.Value.(idleSession)
			idle.client.Conn = &failSecondWrite{Conn: idle.client.Conn}
			idle.client.PreSend = func(x *gosnmp.GoSNMP) {
				deadline, ok := x.Context.Deadline()
				if !ok || time.Until(deadline) > 30*time.Second {
					t.Error("missing overall deadline")
				}
			}
		}
		w := item
		w.SNMPOID = "walk[sysName.0,sysLocation.0]"
		r := c.Collect(t.Context(), h, []config.Item{w}, 1<<20)[0]
		if !r.Reachable || r.Err == nil || len(c.idle) != 0 {
			t.Fatalf("partial walk %+v, idle sessions %d", r, len(c.idle))
		}
		if r := c.Collect(t.Context(), h, []config.Item{item}, 1<<20)[0]; r.Err != nil || r.Value != "FixtureDevice" {
			t.Fatal(r)
		}
	})
	for _, kind := range []string{"community", "authentication", "privacy", "context"} {
		t.Run("reject-wrong-"+kind, func(t *testing.T) {
			iface := cases[len(cases)-1]
			switch kind {
			case "community":
				iface = cases[1]
				iface.Community = "wrong-community"
			case "authentication":
				iface.AuthPassphrase = "wrong-authentication"
			case "privacy":
				iface.PrivPassphrase = "wrong-privacy"
			case "context":
				iface.ContextName = "missing-context"
			}
			h := config.Host{SNMPInterfaces: []config.SNMPInterface{iface}}
			if err := config.ExpandSNMP(&h, dir); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
			defer cancel()
			got := Collect(ctx, h, []config.Item{item}, 1<<20)
			if got[0].Err == nil {
				t.Fatal("invalid credentials/context accepted", got)
			}
		})
	}
	for _, oid := range []string{"get[sysName.0]", "sysLocation[index,sysName,FixtureDevice]", "discovery[{#NAME},sysName,{#LOCATION},sysLocation]", "walk[1.3.6.1.2.1.1]"} {
		t.Run(oid, func(t *testing.T) {
			it := item
			it.SNMPOID = oid
			got := Collect(context.Background(), host, []config.Item{it}, 1<<20)
			if got[0].Err != nil {
				t.Fatal(got[0].Err)
			}
			if strings.HasPrefix(oid, "sysLocation") && got[0].Value != "Rack-A" {
				t.Fatal(got)
			}
			if strings.HasPrefix(oid, "discovery") {
				var rows []map[string]string
				if err := json.Unmarshal([]byte(got[0].Value), &rows); err != nil || len(rows) != 1 || rows[0]["{#SNMPINDEX}"] != "0" || rows[0]["{#NAME}"] != "FixtureDevice" {
					t.Fatal(got)
				}
			}
			if strings.HasPrefix(oid, "walk") {
				rows, e := ParseWalk(got[0].Value)
				if e != nil || len(rows) < 6 {
					t.Fatal(len(rows), e)
				}
			}
		})
	}
	t.Run("disabled-combined-uses-getnext-for-discovery", func(t *testing.T) {
		stat := item
		stat.SNMPOID = ".1.3.6.1.2.1.11.16.0"
		read := func() uint64 {
			got := Collect(context.Background(), host, []config.Item{stat}, 1<<20)[0]
			value, err := strconv.ParseUint(got.Value, 10, 64)
			if got.Err != nil || err != nil {
				t.Fatal(got, err)
			}
			return value
		}
		before := read()
		h := host
		h.SNMPInterfaces = append([]config.SNMPInterface(nil), host.SNMPInterfaces...)
		off := false
		h.SNMPInterfaces[0].Combined = &off
		it := item
		it.SNMPOID = "discovery[{#NAME},sysName]"
		got := Collect(context.Background(), h, []config.Item{it}, 1<<20)[0]
		if got.Err != nil {
			t.Fatal(got.Err)
		}
		if after := read(); after <= before {
			t.Fatal("device did not receive GETNEXT", before, after)
		}
	})
	bad := item
	bad.SNMPOID = "1.3.6.1.4.1.99999999.0"
	got := Collect(context.Background(), host, []config.Item{item, bad}, 1<<20)
	if got[0].Err != nil || got[0].Value != "FixtureDevice" || got[1].Err == nil || !got[1].Reachable {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got = Collect(ctx, host, []config.Item{item}, 1<<20); got[0].Err == nil {
		t.Fatal("canceled SNMP collection succeeded")
	}
}

func TestSNMPPreprocessingBinaryAndTableSemantics(t *testing.T) {
	input := ".1.3.6.1.2.1.2.2.1.2.1 = STRING: \"eth0\"\n.1.3.6.1.2.1.2.2.1.6.1 = Hex-STRING: AA BB CC DD EE FF \n.1.3.6.1.2.1.2.2.1.7.1 = BITS: 01 02\n"
	for _, tc := range []struct {
		kind        string
		params      []string
		value, want string
	}{{"SNMP_WALK_VALUE", []string{"ifPhysAddress.1", "2"}, input, "AA:BB:CC:DD:EE:FF"}, {"SNMP_WALK_VALUE", []string{"ifAdminStatus.1", "3"}, input, "513"}, {"SNMP_GET_VALUE", []string{"1"}, "E4 B8 AD E6 96 87", "中文"}, {"SNMP_GET_VALUE", []string{"3"}, "FF FF FF FF FF FF FF FF 00", "18446744073709551615"}} {
		got, err := Preprocess(tc.kind, tc.value, tc.params)
		if err != nil || got != tc.want {
			t.Fatal(tc, got, err)
		}
	}
	value, err := Preprocess("SNMP_WALK_TO_JSON", input, []string{"{#NAME}", "ifDescr", "0", "{#MAC}", "ifPhysAddress", "2"})
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]string
	json.Unmarshal([]byte(value), &rows)
	if len(rows) != 1 || rows[0]["{#SNMPINDEX}"] != "1" || rows[0]["{#NAME}"] != "eth0" || rows[0]["{#MAC}"] != "AA:BB:CC:DD:EE:FF" {
		t.Fatal(rows)
	}
}

func TestSNMPParameterQuotingPreservesStringIndexesAndTrapRegex(t *testing.T) {
	for _, tc := range []struct {
		input, name string
		args        []string
	}{
		{`walk[VENDOR-MIB::row."a,b[1]"]`, "walk", []string{`VENDOR-MIB::row."a,b[1]"`}},
		{`snmptrap["link,\"down\""]`, "snmptrap", []string{`link,"down"`}},
		{`VENDOR-MIB::row."a[b]"`, `VENDOR-MIB::row."a[b]"`, nil},
	} {
		name, args, err := Parameters(tc.input)
		if err != nil || name != tc.name || fmt.Sprint(args) != fmt.Sprint(tc.args) {
			t.Fatal(tc, name, args, err)
		}
	}
}

func TestVendorMIBDisplayHints(t *testing.T) {
	mode := os.Getenv("SNMP_HINT_FIXTURE")
	if mode == "" {
		dir := t.TempDir()
		mib := `UCD-SNMP-MIB DEFINITIONS ::= BEGIN
proxyTest OBJECT IDENTIFIER ::= { iso 3 6 1 4 1 55555 }
ProxyMac ::= TEXTUAL-CONVENTION
    DISPLAY-HINT "1x:"
    STATUS current
    DESCRIPTION "Fixture hardware address."
    SYNTAX OCTET STRING (SIZE (6))
deviceMac OBJECT-TYPE
    SYNTAX ProxyMac
    MAX-ACCESS read-only
    STATUS current
    DESCRIPTION "Fixture address."
    ::= { proxyTest 1 }
END
`
		if err := os.WriteFile(filepath.Join(dir, "UCD-SNMP-MIB.txt"), []byte(mib), 0600); err != nil {
			t.Fatal(err)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		var env []string
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, "MIBS=") && !strings.HasPrefix(value, "MIBDIRS=") {
				env = append(env, value)
			}
		}
		for _, mode := range []string{"default", "enabled"} {
			cmd := exec.Command(executable, "-test.run=^TestVendorMIBDisplayHints$")
			cmd.Env = append(append([]string(nil), env...), "SNMP_HINT_FIXTURE="+mode, "MIBDIRS="+dir)
			if mode == "enabled" {
				cmd.Env = append(cmd.Env, "MIBS=UCD-SNMP-MIB")
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s MIB subprocess: %v %s", mode, err, output)
			}
		}
		return
	}
	if mode == "default" {
		if hasDisplayHint(".1.3.6.1.4.1.55555.1.0") {
			t.Fatal("default MIB modules were loaded without an explicit MIBS setting")
		}
		return
	}
	oid, err := ResolveOID("UCD-SNMP-MIB::deviceMac.0")
	if err != nil || oid != ".1.3.6.1.4.1.55555.1.0" {
		t.Fatal(oid, err)
	}
	// A frequently polled instance must survive a table larger than the cache.
	for i := 1; i <= 4100; i++ {
		if !hasDisplayHint(oid) || !hasDisplayHint(".1.3.6.1.4.1.55555.1."+strconv.Itoa(i)) {
			t.Fatal("lost display hint", i)
		}
	}
	if _, ok := displayHints.get(oid); !ok || displayHints.order.Len() > 4096 {
		t.Fatal("unbounded cache or hot hint evicted")
	}
	if cached, ok := symbolicOIDs.get("UCD-SNMP-MIB::deviceMac.0"); !ok || cached != oid {
		t.Fatal("resolved vendor symbol not cached")
	}
	pdu := gosnmp.SnmpPDU{Name: oid, Type: gosnmp.OctetString, Value: []byte("abcdef")}
	value, err := PlainValue(pdu)
	if err != nil || value != "61:62:63:64:65:66" {
		t.Fatal(value, err)
	}
	line, err := FormatPDU(pdu, true)
	if err != nil || line != oid+` = STRING: "61:62:63:64:65:66"` {
		t.Fatal(line, err)
	}
}

type failSecondWrite struct {
	net.Conn
	sent bool
}

func (c *failSecondWrite) Write(p []byte) (int, error) {
	if c.sent {
		return 0, io.ErrClosedPipe
	}
	c.sent = true
	return c.Conn.Write(p)
}

func TestSplitGetStopsAfterFirstTransportFailure(t *testing.T) {
	for _, status := range []gosnmp.SNMPError{gosnmp.TooBig, gosnmp.NoSuchName} {
		t.Run(status.String(), func(t *testing.T) {
			socket, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer socket.Close()
			x, err := Client(t.Context(), config.SNMPInterface{Address: socket.LocalAddr().String(), Community: "test"}, "100ms")
			if err != nil {
				t.Fatal(err)
			}
			x.Retries = 0
			if err := x.Connect(); err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			done := make(chan error, 1)
			go func() {
				buf := make([]byte, 1024)
				n, peer, err := socket.ReadFrom(buf)
				if err == nil {
					var decoder gosnmp.GoSNMP
					var req *gosnmp.SnmpPacket
					req, err = decoder.SnmpDecodePacket(buf[:n])
					if err == nil {
						req.PDUType, req.Error = gosnmp.GetResponse, status
						if status == gosnmp.NoSuchName {
							req.ErrorIndex = 2
						}
						var body []byte
						body, err = req.MarshalMsg()
						if err == nil {
							_, err = socket.WriteTo(body, peer)
						}
					}
				}
				done <- err
			}()
			sent := 0
			x.PreSend = func(*gosnmp.GoSNMP) { sent++ }
			oids := []string{".1.3.1", ".1.3.2", ".1.3.3", ".1.3.4"}
			results := make([]Result, len(oids))
			ok := getMany(x, oids, results, 0)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if ok || sent != 2 {
				t.Fatalf("transport health %v, sent %d requests", ok, sent)
			}
			for i, r := range results {
				if r.Err == nil || r.Reachable != (status == gosnmp.NoSuchName && i == 1) {
					t.Fatal(results)
				}
			}
		})
	}
}

func TestTCPReconnectAndCancellation(t *testing.T) {
	for _, inventory := range []bool{false, true} {
		for _, redial := range []bool{false, true} {
			t.Run(fmt.Sprintf("inventory=%t/redial=%t", inventory, redial), func(t *testing.T) {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				retries := 1
				iface := config.SNMPInterface{Address: listener.Addr().String(), Transport: "tcp", Community: "test", Retries: &retries}
				done := make(chan bool, 1)
				go func() {
					if inventory {
						done <- CollectDevice(ctx, iface, 1<<20) == nil
						return
					}
					h := config.Host{SNMPInterfaces: []config.SNMPInterface{iface}}
					r := Collect(ctx, h, []config.Item{{SNMPOID: "sysName.0", Timeout: "5s"}}, 1<<20)
					done <- r[0].Err != nil
				}()
				accept := func() net.Conn {
					c, err := listener.Accept()
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { c.Close() })
					c.SetReadDeadline(time.Now().Add(2 * time.Second))
					var b [4096]byte
					if _, err := c.Read(b[:]); err != nil {
						t.Fatal(err)
					}
					return c
				}
				first := accept()
				if !redial {
					listener.Close()
				}
				first.Close()
				if redial {
					accept()
					cancel()
				}
				select {
				case failed := <-done:
					if !failed {
						t.Fatal("collection unexpectedly succeeded")
					}
				case <-time.After(time.Second):
					t.Fatal("collection did not promptly stop")
				}
			})
		}
	}
}

func TestParseWalkMultilineEquals(t *testing.T) {
	const value = "one\nnot an OID = more\nnot/an/oid = still more"
	rows, err := ParseWalk("sysDescr.0 = STRING: " + value + "\nIF-MIB::ifDescr.1 = STRING: port")
	if err != nil || len(rows) != 2 || rows[0].Value != value || rows[1].OID != ".1.3.6.1.2.1.2.2.1.2.1" {
		t.Fatal(rows, err)
	}
}
