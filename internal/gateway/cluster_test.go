package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentRoutesPublishWhileAnotherDomainIsStalled(t *testing.T) {
	stalled, released := make(chan struct{}), make(chan struct{})
	var slowRequests, fastRequests atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch slowRequests.Add(1) {
		case 1:
			json.NewEncoder(w).Encode([]agentRoute{{Host: "slow-host"}})
		case 2:
			close(stalled)
			<-r.Context().Done()
			close(released)
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := "old-host"
		if fastRequests.Add(1) > 1 {
			select {
			case <-stalled:
				host = "new-host"
			case <-r.Context().Done():
				return
			}
		}
		json.NewEncoder(w).Encode([]agentRoute{{Host: host}})
	}))
	defer fast.Close()
	c := clusterNode{
		config: clusterConfig{Node: "ingress", Nodes: map[string]string{"a": slow.URL, "b": fast.URL},
			Domains: map[string]domainPlacement{"slow": {Primary: "a"}, "fast": {Primary: "b"}}},
		clients: map[string]*http.Client{"a": slow.Client(), "b": fast.Client()},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); c.refreshAgentRoutes(ctx) }()
	defer func() { cancel(); <-done }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-released:
			t.Fatal("healthy route waited for the stalled domain's request to finish")
		case <-ctx.Done():
			t.Fatal("timed out waiting for updated route")
		case <-ticker.C:
			directory := c.agents.Load()
			if directory == nil || directory.routes["new-host"].Domain != "fast" {
				continue
			}
			if directory.routes["old-host"].Domain != "" || directory.routes["slow-host"].Domain != "slow" {
				t.Fatal("directory did not retain the stalled domain and replace the updated one")
			}
			return
		}
	}
}
