package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"zabbix-proxy/internal/store"
)

func TestStartupWaitsForTransientOfflineManagementLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	holder, err := store.Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	type result struct {
		s   *store.Store
		err error
	}
	done := make(chan result, 1)
	go func() { s, err := openRunStore(ctx, path, 100); done <- result{s, err} }()
	select {
	case got := <-done:
		if got.s != nil {
			got.s.Close()
		}
		t.Fatal("startup failed or acquired an owned lock", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	holder.Close()
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.s.Close()
	if _, err := got.s.Status(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestStartupLockWaitHonorsCancellationWithoutTakingOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	holder, err := store.Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if s, err := openRunStore(ctx, path, 100); !errors.Is(err, context.DeadlineExceeded) || s != nil {
		if s != nil {
			s.Close()
		}
		t.Fatal(s, err)
	}
	if _, err := holder.Status(context.Background()); err != nil {
		t.Fatal("waiting caller changed existing writer", err)
	}
}
