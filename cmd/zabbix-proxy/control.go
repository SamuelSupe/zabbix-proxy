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
	path := filepath.Join(dir, "control.sock")
	if e := os.Remove(path); e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	ln, e := net.Listen("unix", path)
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(path, 0600); e != nil {
		ln.Close()
		return nil, e
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		v, e := s.Status(r.Context())
		if e != nil {
			http.Error(w, e.Error(), 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		response := map[string]any{"configuration": g.ConfigurationStatus(r.Context())}
		for k, n := range v {
			response[k] = n
		}
		json.NewEncoder(w).Encode(response)
	})
	mux.HandleFunc("GET /inspect-config", func(w http.ResponseWriter, r *http.Request) {
		snap, err := s.ActiveSnapshotView(r.Context())
		if err != nil {
			http.Error(w, "active configuration unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(assessment.ActiveReport(snap))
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
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rows)
	})
	mux.HandleFunc("POST /set-discovered-state", func(w http.ResponseWriter, r *http.Request) {
		var request store.DiscoveredStateRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			http.Error(w, "invalid discovery state request", 400)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "trailing discovery state request", 400)
			return
		}
		if err := s.SetDiscoveredState(r.Context(), request); err != nil {
			http.Error(w, err.Error(), 422)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{"updated": true})
	})
	mux.HandleFunc("POST /close-problem", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Host      string `json:"host"`
			TriggerID string `json:"trigger_id"`
			Fault     string `json:"fault"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			http.Error(w, "invalid close request", 400)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "trailing close request", 400)
			return
		}
		id, err := s.QueueProblemClose(r.Context(), request.Host, store.ProblemClose{TriggerID: request.TriggerID, Fault: request.Fault})
		if err != nil {
			http.Error(w, err.Error(), 422)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]int64{"queued": id})
	})

	for _, command := range []string{"preview-config", "reload-config"} {
		command := command
		mux.HandleFunc("POST /"+command, func(w http.ResponseWriter, r *http.Request) {
			var request struct {
				Path     string `json:"path"`
				Expected string `json:"expected_hash"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&request); err != nil {
				http.Error(w, "invalid management request", 400)
				return
			}
			if err := decoder.Decode(new(any)); err != io.EOF {
				http.Error(w, "trailing management request", 400)
				return
			}
			var result any
			var err error
			if command == "preview-config" {
				result, err = g.Preview(r.Context(), request.Path)
			} else {
				result, err = g.Reload(r.Context(), request.Path, request.Expected)
			}
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				if preview, ok := result.(assessment.Preview); ok {
					preview.Error = err.Error()
					result = preview
				}
				w.WriteHeader(422)
			}
			json.NewEncoder(w).Encode(result)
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
