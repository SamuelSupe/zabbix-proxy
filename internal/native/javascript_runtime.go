package native

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"zabbix-proxy/internal/wire"
)

// JavaScriptRuntime owns one isolated, reusable Duktape worker. A timeout kills
// that worker rather than leaving native code running in the gateway process.
type JavaScriptRuntime struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	in         io.WriteCloser
	out        io.ReadCloser
	stopWorker func()
	pruneMu    sync.Mutex
	keys       []string
	prune      bool
}

type offlineScriptKey struct{}

func WithoutScriptHTTP(ctx context.Context) context.Context {
	return context.WithValue(ctx, offlineScriptKey{}, true)
}

func NewJavaScriptRuntime() *JavaScriptRuntime {
	r := &JavaScriptRuntime{}
	runtime.SetFinalizer(r, func(r *JavaScriptRuntime) { r.Close() })
	return r
}
func (r *JavaScriptRuntime) Prune(keys []string) {
	r.pruneMu.Lock()
	defer r.pruneMu.Unlock()
	r.keys, r.prune = append([]string(nil), keys...), true
}
func (r *JavaScriptRuntime) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeLocked()
}
func (r *JavaScriptRuntime) closeLocked() {
	if r.stopWorker != nil {
		r.stopWorker()
		r.cmd, r.in, r.out, r.stopWorker = nil, nil, nil, nil
		return
	}
	if r.cmd != nil {
		r.in.Close()
		r.out.Close()
		r.cmd.Process.Kill()
		r.cmd.Wait()
		r.cmd, r.in, r.out = nil, nil, nil
	}
}

func startJSWorker() (*exec.Cmd, io.WriteCloser, io.ReadCloser, func(), error) {
	type started struct {
		cmd  *exec.Cmd
		in   io.WriteCloser
		out  io.ReadCloser
		stop func()
		err  error
	}
	resCh := make(chan started, 1)
	go func() {
		// Linux PR_SET_PDEATHSIG delivers SIGKILL when the spawning OS thread
		// exits. Hold a dedicated locked OS thread for the worker's lifetime so
		// caller goroutine/thread exits never kill a live worker.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		exe, err := os.Executable()
		if err != nil {
			resCh <- started{err: err}
			return
		}
		cmd := exec.Command(exe, "native-eval")
		setWorkerParentDeathSignal(cmd)
		in, err := cmd.StdinPipe()
		if err != nil {
			resCh <- started{err: err}
			return
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			in.Close()
			resCh <- started{err: err}
			return
		}
		cmd.Stderr = os.Stderr
		if err = cmd.Start(); err != nil {
			in.Close()
			out.Close()
			resCh <- started{err: err}
			return
		}
		stopCh := make(chan struct{})
		doneCh := make(chan struct{})
		var once sync.Once
		stop := func() {
			once.Do(func() { close(stopCh) })
			<-doneCh
		}
		resCh <- started{cmd: cmd, in: in, out: out, stop: stop}
		<-stopCh
		_ = in.Close()
		_ = out.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		close(doneCh)
	}()
	s := <-resCh
	return s.cmd, s.in, s.out, s.stop, s.err
}
func (r *JavaScriptRuntime) Run(ctx context.Context, key, generation, code, value string) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	offline, _ := ctx.Value(offlineScriptKey{}).(bool)
	req := JSRequest{Code: code, Value: value, CacheKey: key, Generation: generation, Offline: offline}
	r.pruneMu.Lock()
	if r.prune {
		req.Prune, req.Keys = true, r.keys
		r.prune, r.keys = false, nil
	}
	r.pruneMu.Unlock()
	if req.Prune {
		defer func() {
			// A newer configuration always supersedes an unacknowledged prune.
			if req.Prune {
				r.pruneMu.Lock()
				if !r.prune {
					r.prune, r.keys = true, req.Keys
				}
				r.pruneMu.Unlock()
			}
		}()
	}
	deadline, _ := ctx.Deadline()
	req.TimeoutMS = time.Until(deadline).Milliseconds()
	req.DeadlineUnixMS = deadline.UnixMilli()
	request, err := json.Marshal(req)
	if err != nil {
		return "", false, err
	}
	if len(request) > 32<<20 {
		return "", false, fmt.Errorf("JavaScript input exceeds 32 MiB")
	}
	if r.cmd == nil {
		cmd, in, out, stopWorker, err := startJSWorker()
		if err != nil {
			return "", false, err
		}
		r.cmd, r.in, r.out, r.stopWorker = cmd, in, out, stopWorker
	}
	cmd := r.cmd
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { cmd.Process.Kill(); close(finished) })
	err = wire.Write(r.in, request, false)
	var body []byte
	if err == nil {
		body, err = wire.Read(r.out, 32<<20)
	}
	// Stop the timeout killer before unmarshaling or flushing logs so an
	// expired context cannot kill r.cmd after Run returns without reaping it.
	killed := !stop()
	if killed {
		<-finished
	}
	var result JSResult
	if !killed && err == nil {
		err = json.Unmarshal(body, &result)
	}
	if killed || err != nil || ctx.Err() != nil {
		r.closeLocked()
		return "", false, fmt.Errorf("JavaScript worker failed or exceeded deadline")
	}
	req.Prune = false
	for _, entry := range result.Logs {
		level := slog.LevelDebug
		if entry.Level <= 3 {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "JavaScript preprocessing", "zabbix_level", entry.Level, "message", entry.Message)
	}
	if result.Error != "" {
		return "", false, fmt.Errorf("JavaScript: %s", result.Error)
	}
	return result.Value, result.Discard, nil
}
