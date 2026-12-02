//go:build linux

package native

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWorkerDiesWithParentDuringScript(t *testing.T) {
	const helper = "ZABBIX_TEST_WORKER_PARENT"
	if os.Getenv(helper) == "1" {
		var r JavaScriptRuntime
		defer r.Close()
		if _, _, err := r.Run(t.Context(), "ready", "", "return 1;", ""); err != nil {
			t.Fatal(err)
		}
		pid := r.cmd.Process.Pid
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			fmt.Println(pid)
			os.Exit(0)
		}))
		defer server.Close()
		// Keep the worker busy even if losing the parent interrupts its HTTP call.
		_, _, err := r.Run(t.Context(), "busy", "", "try { new HttpRequest().get(value); } finally { Zabbix.sleep(8000); }", server.URL)
		t.Fatalf("parent survived the worker's HTTP request: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerDiesWithParentDuringScript$")
	cmd.Env = append(os.Environ(), helper+"=1")
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("worker parent: %v, %s", err, output)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid worker PID %q", output)
	}
	deadline := time.Now().Add(time.Second)
	for {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if os.IsNotExist(err) || strings.Contains(string(stat), ") Z ") {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("native-eval still executing after parent exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
