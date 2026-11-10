package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/store"
)

func TestSNMPDeviceObjectSurvivesWALReopenAndReachesDataWay(t *testing.T) {
	binary, err := exec.LookPath("snmpd")
	if err != nil {
		t.Skip("real Net-SNMP daemon required (provided by Dockerfile.dev)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := socket.LocalAddr().String()
	socket.Close()
	unavailable, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer unavailable.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "snmpd.conf")
	fixture := fmt.Sprintf("agentAddress udp:%s\nsysName FixtureSwitch\nsysDescr Test SNMP device\nsysLocation Rack 42\nrocommunity fixture 127.0.0.1\n", address)
	if err = os.WriteFile(file, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-f", "-Lo", "-C", "-c", file)
	cmd.Env = append(os.Environ(), "MIBS=", "SNMP_PERSISTENT_DIR="+dir)
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	zero, main := 0, true
	c := &config.Config{Workers: 2, MaxPending: 100, MaxFrame: 1 << 20,
		SNMPObjects: &config.SNMPObjects{Namespace: "lab"}, Hosts: []config.Host{{Name: "fixture", Tags: config.Tags{"device_type": {"switch"}, "device_meta": {"wrong"}},
			SNMPInterfaces: []config.SNMPInterface{
				{ID: "unavailable", Main: &main, Address: unavailable.LocalAddr().String(), Version: "2c", Community: "fixture", Retries: &zero},
				{ID: "snmp1", Address: address, Version: "2c", Community: "fixture", Retries: &zero},
			}}}}
	snap, err := c.Compile()
	if err != nil {
		t.Fatal(err)
	}
	check := config.Item{SNMPInterface: "snmp1", SNMPOID: "sysName.0", Timeout: "200ms"}
	waitConfiguration(t, func() bool {
		return snmp.Collect(ctx, snap.Hosts[0], []config.Item{check}, c.MaxFrame)[0].Value == "FixtureSwitch"
	})
	stateDir := filepath.Join(dir, "state")
	db, err := store.Open(stateDir, c.MaxPending)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Config: c, Store: db}
	pollCtx, stopPoll := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { g.poll(pollCtx); close(done) }()
	defer func() { stopPoll(); <-done }()
	waitConfiguration(t, func() bool {
		status, err := db.Status(ctx)
		return err == nil && status["outbox_object"] == 1
	})
	stopPoll()
	<-done
	queued, err := db.Batch(ctx, "object", 1)
	if err != nil || len(queued.IDs) != 1 {
		t.Fatal(queued, err)
	}
	db.Close()
	reopened, err := store.Open(stateDir, c.MaxPending)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	posted := make(chan []byte, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/write/object" || r.URL.Query().Get("token") != "test-token" {
			w.WriteHeader(400)
			return
		}
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		defer z.Close()
		payload, err := io.ReadAll(z)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		select {
		case posted <- payload:
		default:
		}
		w.WriteHeader(200)
	}))
	defer destination.Close()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	sender := dataway.New(reopened, config.Dataway{URL: destination.URL, TokenFile: token, Batch: 1})
	sendCtx, stopSender := context.WithCancel(ctx)
	sent := make(chan error, 1)
	go func() { sent <- sender.Run(sendCtx, "object") }()
	defer func() {
		stopSender()
		if err := <-sent; err != nil {
			t.Error(err)
		}
	}()
	var payload []byte
	select {
	case payload = <-posted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for the recovered object at DataWay")
	}
	if !bytes.Equal(queued.Payload, payload) {
		t.Fatal("object payload changed after WAL reopen")
	}
	d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(d)
	points, err := d.Decode(payload)
	if err != nil || len(points) != 1 {
		t.Fatal(points, err)
	}
	p := points[0]
	if p.Name() != "snmp_object" || p.GetTag("name") != "lab_127.0.0.1_FixtureSwitch" || p.GetTag("host") != "127.0.0.1" ||
		p.GetTag("device_namespace") != "lab" || p.GetTag("device_type") != "switch" || p.GetTag("zabbix_host") != "fixture" {
		t.Fatal(p.LineProto())
	}
	if uptime, ok := p.Get("uptime").(float64); !ok || uptime < 0 {
		t.Fatal("missing numeric uptime", p.LineProto())
	}
	var meta struct {
		Namespace string
		Devices   []struct {
			ID, Name, Location string
			Status             int
			ObjectID           string `json:"sys_object_id"`
		}
		Interfaces []struct {
			Name  string
			Index int
		}
	}
	raw, _ := p.Get("device_meta").(string)
	if err := json.Unmarshal([]byte(raw), &meta); err != nil || meta.Namespace != "lab" || len(meta.Devices) != 1 ||
		meta.Devices[0].ID != "lab:127.0.0.1" || meta.Devices[0].Status != 1 || meta.Devices[0].Location != "Rack 42" ||
		meta.Devices[0].ObjectID == "" || len(meta.Interfaces) == 0 || meta.Interfaces[0].Index <= 0 {
		t.Fatal(raw, err)
	}
	var interfaces []struct {
		Interface string
		Fields    map[string]float64
	}
	interfaceJSON, _ := p.Get("interfaces").(string)
	if err := json.Unmarshal([]byte(interfaceJSON), &interfaces); err != nil || len(interfaces) != len(meta.Interfaces) ||
		interfaces[0].Interface != meta.Interfaces[0].Name || interfaces[0].Fields["ifType"] == 0 {
		t.Fatal(interfaceJSON, err)
	}
	waitConfiguration(t, func() bool {
		status, err := reopened.Status(ctx)
		return err == nil && status["outbox_object"] == 0
	})
}
