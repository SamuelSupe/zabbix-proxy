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
	mu    sync.Mutex
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   io.ReadCloser
	keys  []string
	prune bool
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
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys, r.prune = append([]string(nil), keys...), true
}
func (r *JavaScriptRuntime) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeLocked()
}
func (r *JavaScriptRuntime) closeLocked() {
	if r.cmd != nil {
		r.in.Close()
		r.out.Close()
		r.cmd.Process.Kill()
		r.cmd.Wait()
		r.cmd, r.in, r.out = nil, nil, nil
	}
}
func (r *JavaScriptRuntime) Run(ctx context.Context, key, generation, code, value string) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if r.cmd == nil {
		exe, err := os.Executable()
		if err != nil {
			return "", false, err
		}
		cmd := exec.Command(exe, "native-eval")
		in, err := cmd.StdinPipe()
		if err != nil {
			return "", false, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			in.Close()
			return "", false, err
		}
		cmd.Stderr = io.Discard
		if err = cmd.Start(); err != nil {
			in.Close()
			out.Close()
			return "", false, err
		}
		r.cmd, r.in, r.out = cmd, in, out
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := r.cmd
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { cmd.Process.Kill(); close(finished) })
	defer func() {
		if !stop() {
			<-finished
		}
	}()
	offline, _ := ctx.Value(offlineScriptKey{}).(bool)
	request, err := json.Marshal(JSRequest{Code: code, Value: value, CacheKey: key, Generation: generation, Prune: r.prune, Keys: r.keys, Offline: offline})
	if err == nil && len(request) > 32<<20 {
		return "", false, fmt.Errorf("JavaScript input exceeds 32 MiB")
	}
	if err == nil {
		err = wire.Write(r.in, request, false)
	}
	var body []byte
	if err == nil {
		body, err = wire.Read(r.out, 32<<20)
	}
	var result JSResult
	if err == nil {
		err = json.Unmarshal(body, &result)
	}
	if err != nil || ctx.Err() != nil {
		r.closeLocked()
		return "", false, fmt.Errorf("JavaScript worker failed or exceeded deadline")
	}
	r.prune = false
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
