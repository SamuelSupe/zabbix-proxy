package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/gateway"
	"zabbix-proxy/internal/store"
)

// The writer lock is held before this socket is created. Only the local service
// account can request mutations; no replay endpoint is exposed on the TCP admin port.
func serveControl(g *gateway.Gateway, dir string) (func(), error) {
	s := g.Store
	if err := ensurePrivateControlDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "control.sock")
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refusing to replace non-socket control path")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	rawLn, e := net.Listen("unix", path)
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(path, 0600); e != nil {
		rawLn.Close()
		return nil, e
	}
	ln := &peerCredListener{Listener: rawLn, allowedUID: uint32(os.Geteuid())}
	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		if status != 200 {
			w.WriteHeader(status)
		}
		json.NewEncoder(w).Encode(v)
	}
	decodeStrict := func(w http.ResponseWriter, r *http.Request, limit int64, label string, dst any) bool {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst); err != nil {
			http.Error(w, "invalid "+label, 400)
			return false
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			http.Error(w, "trailing "+label, 400)
			return false
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Status(r.Context())
		if e != nil {
			http.Error(w, e.Error(), 503)
			return
		}
		response := map[string]any{"configuration": g.ConfigurationStatus(r.Context()), "zabbix_forward": g.ForwardStatus()}
		for k, n := range v {
			response[k] = n
		}
		writeJSON(w, 200, response)
	})
	mux.HandleFunc("GET /inspect-config", func(w http.ResponseWriter, r *http.Request) {
		snap, err := s.ActiveSnapshotView(r.Context())
		if err != nil {
			http.Error(w, "active configuration unavailable", 503)
			return
		}
		writeJSON(w, 200, assessment.ActiveReport(snap))
	})
	mux.HandleFunc("POST /replay-failed", func(w http.ResponseWriter, r *http.Request) {
		if e := s.Replay(r.Context()); e != nil {
			http.Error(w, e.Error(), 503)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /problems", func(w http.ResponseWriter, r *http.Request) {
		rows, err := s.Problems(r.Context())
		if err != nil {
			http.Error(w, err.Error(), 503)
			return
		}
		writeJSON(w, 200, rows)
	})
	mux.HandleFunc("POST /set-discovered-state", func(w http.ResponseWriter, r *http.Request) {
		var request store.DiscoveredStateRequest
		if !decodeStrict(w, r, 65536, "discovery state request", &request) {
			return
		}
		if err := s.SetDiscoveredState(r.Context(), request); err != nil {
			http.Error(w, err.Error(), 422)
			return
		}
		writeJSON(w, 200, map[string]bool{"updated": true})
	})
	mux.HandleFunc("POST /close-problem", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Host      string `json:"host"`
			TriggerID string `json:"trigger_id"`
			Fault     string `json:"fault"`
		}
		if !decodeStrict(w, r, 65536, "close request", &request) {
			return
		}
		id, err := s.QueueProblemClose(r.Context(), request.Host, store.ProblemClose{TriggerID: request.TriggerID, Fault: request.Fault})
		if err != nil {
			http.Error(w, err.Error(), 422)
			return
		}
		writeJSON(w, 200, map[string]int64{"queued": id})
	})

	for _, command := range []string{"preview-config", "reload-config"} {
		command := command
		mux.HandleFunc("POST /"+command, func(w http.ResponseWriter, r *http.Request) {
			var request struct {
				Path     string `json:"path"`
				Expected string `json:"expected_hash"`
			}
			if !decodeStrict(w, r, 1<<20, "management request", &request) {
				return
			}
			var result any
			var err error
			if command == "preview-config" {
				result, err = g.Preview(r.Context(), request.Path)
			} else {
				result, err = g.Reload(r.Context(), request.Path, request.Expected)
			}
			status := 200
			if err != nil {
				if preview, ok := result.(assessment.Preview); ok {
					preview.Error = err.Error()
					result = preview
				}
				status = 422
			}
			writeJSON(w, status, result)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	var handlers sync.RWMutex
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.RLock()
		defer handlers.RUnlock()
		if ctx.Err() != nil {
			http.Error(w, "shutting down", 503)
			return
		}
		mux.ServeHTTP(w, r)
	}), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 2 * time.Minute}
	done := make(chan struct{})
	go func() { defer close(done); server.Serve(ln) }()
	return func() {
		cancel()
		shutdown, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if server.Shutdown(shutdown) != nil {
			server.Close()
		}
		<-done
		handlers.Lock()
		defer handlers.Unlock()
		os.Remove(path)
	}, nil
}

func ensurePrivateControlDir(dir string) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("control socket directory must be a non-symlink directory")
	}
	if info.Mode().Perm()&0077 != 0 {
		if err := os.Chmod(dir, 0700); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("control socket directory permissions must be 0700")
		}
	}
	return nil
}

type peerCredListener struct {
	net.Listener
	allowedUID uint32
}

func (l *peerCredListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := verifyControlPeer(conn, l.allowedUID); err != nil {
			conn.Close()
			continue
		}
		return conn, nil
	}
}
func callControl(ctx context.Context, dir, command string, body any, out any) (bool, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "control.sock"))
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Minute}
	method := "GET"
	if command != "status" && command != "inspect-config" && command != "problems" {
		method = "POST"
	}
	var input bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&input).Encode(body); err != nil {
			return true, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://local/"+command, &input)
	if err != nil {
		return true, err
	}
	response, err := client.Do(request)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return false, nil
		}
		return true, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return true, err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			if response.StatusCode/100 != 2 {
				return true, fmt.Errorf("local management rejected %s (%s): %s", command, response.Status, strings.TrimSpace(string(raw)))
			}
			return true, fmt.Errorf("invalid local management response")
		}
	}
	if response.StatusCode/100 != 2 {
		if msg := strings.TrimSpace(string(raw)); out == nil && msg != "" {
			return true, fmt.Errorf("local management rejected %s (%s): %s", command, response.Status, msg)
		}
		return true, fmt.Errorf("local management rejected %s (%s); inspect the returned report", command, response.Status)
	}
	return true, nil
}
