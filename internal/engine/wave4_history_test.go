package engine

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func TestTransientHistoryReadAbortsComputation(t *testing.T) {
	const child = "ZABBIX_WAVE4_FD_CHILD"
	if os.Getenv(child) == "" {
		// File descriptor exhaustion is process-wide, including under -race.
		cmd := exec.Command(os.Args[0], "-test.run=^TestTransientHistoryReadAbortsComputation$")
		cmd.Env = append(os.Environ(), child+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("history read subprocess: %v\n%s", err, output)
		}
		return
	}

	const clock = 1700000000
	for _, path := range []string{"problem", "recovery", "event-sample", "event-name", "calculated"} {
		t.Run(path, func(t *testing.T) {
			tr := config.Trigger{ID: "go", Name: "event", Expression: "last(//fire)>0"}
			host := config.Host{Items: []config.Item{{Key: "seed", ValueType: "uint"}, {Key: "fire", ValueType: "uint"}}}
			var initial string
			switch path {
			case "problem":
				tr.Expression = "last(//seed)>0 and last(//fire)>0"
			case "recovery":
				tr.Expression = "last(//fire)>1"
				tr.Recovery = "last(//seed)>0"
				raw, _ := json.Marshal(triggerState{Fault: "previous", Problem: true})
				initial = string(raw)
			case "event-sample":
				tr.Expression = "last(//fire)>0 or last(//seed)>0"
				tr.Tags = config.Tags{"captured": {"{ITEM.VALUE2}"}}
			case "event-name":
				tr.EventName = "{?last(//seed)}"
			}
			if path == "calculated" {
				host.Items = append(host.Items, config.Item{Key: "calculated", Mode: "calculated", Formula: "last(//seed)", ValueType: "uint"})
			} else {
				host.Triggers = []config.Trigger{tr}
			}
			e, snap, dir := semanticEngine(t, host)
			ctx := t.Context()
			acceptWave4Value(t, e, snap, "seed", "7", clock)
			seed, err := e.Store.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			triggerKey := "trigger:h:go"
			if err := e.Store.Commit(ctx, seed, store.Result{
				History: []store.Sample{{ItemID: seed.ItemID, Value: "7", Type: "uint", Clock: clock}},
				State:   map[string]string{triggerKey: initial},
			}); err != nil {
				t.Fatal(err)
			}
			if err := e.Store.Checkpoint(ctx); err != nil {
				t.Fatal(err)
			}
			if path == "calculated" {
				if err := e.Schedule(ctx, snap, clock+1); err != nil {
					t.Fatal(err)
				}
			} else {
				acceptWave4Value(t, e, snap, "fire", "1", clock+1)
			}
			// The checkpoint separates the files. Reopen to discard cached readers,
			// then prime only the inbox reader so history must open a different file.
			e.Store.Close()
			reopened, err := store.Open(dir, 10000)
			if err != nil {
				t.Fatal(err)
			}
			e.Store = reopened
			t.Cleanup(reopened.Close)
			if _, err := e.Store.Next(ctx); err != nil {
				t.Fatal(err)
			}
			if _, _, err := e.processingPlan(ctx, snap.Revision); err != nil {
				t.Fatal(err)
			}

			readErr := func() error {
				var original syscall.Rlimit
				if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
					t.Fatal(err)
				}
				limit := original
				limit.Cur = min(limit.Cur, 64)
				if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
						t.Fatal(err)
					}
				}()
				var files []*os.File
				defer func() {
					for _, f := range files {
						f.Close()
					}
				}()
				for {
					f, err := os.Open(os.DevNull)
					if errors.Is(err, syscall.EMFILE) {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					files = append(files, f)
				}
				return e.processBatch(ctx)
			}()
			if !errors.Is(readErr, syscall.EMFILE) || !store.IsTransientReadError(readErr) {
				t.Fatalf("expected transient WAL history read error, got %v", readErr)
			}
			state, err := e.Store.State(ctx, triggerKey)
			if err != nil || state != initial {
				t.Fatalf("failed evaluation changed trigger state: %q (%v)", state, err)
			}
			status, err := e.Store.Status(ctx)
			if err != nil || status["inbox"] != 1 || status["history"] != 1 || status["outbox"] != 0 {
				t.Fatalf("failed evaluation changed committed results: %v (%v)", status, err)
			}
			runWave4UntilDrained(t, e)
			status, err = e.Store.Status(ctx)
			if err != nil || status["history"] != 2 {
				t.Fatalf("could not retry the original input: %v (%v)", status, err)
			}
			if path != "calculated" && status["outbox_keyevent"] != 1 {
				t.Fatalf("retry lost the expected event: %v", status)
			}
		})
	}
}
