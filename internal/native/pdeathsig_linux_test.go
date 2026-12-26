//go:build linux

package native

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWorkerSurvivesSpawningOSThreadExit(t *testing.T) {
	var r JavaScriptRuntime
	defer r.Close()
	type startRes struct {
		pid int
		err error
	}
	ch := make(chan startRes, 1)
	go func() {
		// Lock to a fresh OS thread and exit WITHOUT unlocking so the Go runtime
		// terminates this OS thread. Previously PR_SET_PDEATHSIG on Linux killed
		// the native-eval worker when the caller's OS thread exited.
		runtime.LockOSThread()
		if _, _, err := r.Run(t.Context(), "thread-exit", "1", "marker = 42; return marker;", ""); err != nil {
			ch <- startRes{err: err}
			return
		}
		ch <- startRes{pid: r.cmd.Process.Pid}
	}()
	res := <-ch
	if res.err != nil {
		t.Fatal(res.err)
	}
	time.Sleep(150 * time.Millisecond)
	got, _, err := r.Run(t.Context(), "thread-exit", "2", "return marker;", "")
	if err != nil {
		t.Fatalf("worker died after spawning OS thread exited: %v", err)
	}
	if got != "42" {
		t.Fatalf("worker state lost after spawning OS thread exited: got %q want 42", got)
	}
	if r.cmd == nil || r.cmd.Process.Pid != res.pid {
		t.Fatalf("worker PID changed: got %v want %d", r.cmd, res.pid)
	}
}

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
