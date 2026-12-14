package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/gateway"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
)

var version = "dev"
var revision = "unknown"

func main() {
	for {
		e := run()
		if errors.Is(e, gateway.ErrConsoleRestart) {
			continue
		}
		if e != nil {
			slog.Error("zabbix-proxy", "error", e)
			os.Exit(1)
		}
		return
	}
}
func run() error {
	if len(os.Args) < 2 {
		return fmt.Errorf("usage: zabbix-proxy version, zabbix-proxy encrypt-state -state-dir path, or zabbix-proxy run|run-cluster|check-config|inspect-config|compatibility-report|preview-config|reload-config|status|replay-failed|problems|close-problem|set-discovered-state -config path")
	}
	command := os.Args[1]
	if command == "run" {
		gateway.CaptureProcessLogs()
	}
	if command == "version" {
		fmt.Printf("zabbix-proxy %s %s/%s %s\n", version, runtime.GOOS, runtime.GOARCH, revision)
		return nil
	}
	if command == "native-eval" {
		return native.EvalWorker()
	}
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	path := f.String("config", "examples/proxy.yaml", "configuration file")
	format := f.String("format", "json", "report format: json or text")
	active := f.Bool("active", false, "inspect the active durable snapshot instead of files")
	against := f.String("against", "", "baseline configuration file for offline preview")
	expected := f.String("expected-hash", "", "require the exact preview plan hash")
	hostName := f.String("host", "", "host technical name")
	triggerID := f.String("trigger", "", "gateway trigger ID")
	itemKey := f.String("item", "", "discovered item key")
	enabled := f.String("enabled", "", "discovered state: true or false")
	faultID := f.String("fault", "", "df_fault_id to close")
	stateDir := f.String("state-dir", "", "management socket directory; works even when YAML is invalid")
	if e := f.Parse(os.Args[2:]); e != nil {
		return e
	}
	if *format != "json" && *format != "text" {
		return fmt.Errorf("format must be json or text")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if command == "encrypt-state" {
		if *stateDir == "" {
			return fmt.Errorf("encrypt-state requires -state-dir")
		}
		return store.EncryptState(ctx, *stateDir)
	}
	absPath, e := filepath.Abs(*path)
	if e != nil {
		return e
	}
	*path = absPath
	if command == "run-cluster" {
		return gateway.RunCluster(ctx, *path, serveControl)
	}
	if command == "check-config" || command == "inspect-config" && !*active || command == "compatibility-report" {
		candidate := assessment.Prepare(ctx, *path)
		if command == "check-config" && candidate.Error() == nil {
			fmt.Println("configuration valid")
			return nil
		}
		if e := assessment.Print(os.Stdout, candidate.Report, *format); e != nil {
			return e
		}
		return candidate.Error()
	}
	c, readErr := config.Read(*path)
	dir := *stateDir
	if dir == "" && c != nil {
		dir = c.StateDir
	}
	if command == "set-discovered-state" {
		if dir == "" || *hostName == "" || (*enabled != "true" && *enabled != "false") {
			return fmt.Errorf("set-discovered-state requires -host, -enabled true|false and a readable configuration or -state-dir")
		}
		request := store.DiscoveredStateRequest{Host: *hostName, Item: *itemKey, Trigger: *triggerID, Enabled: *enabled == "true"}
		var response any
		handled, err := callControl(ctx, dir, command, request, &response)
		if !handled {
			return fmt.Errorf("discovery management requires a running service")
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(response)
	}
	if command == "problems" || command == "close-problem" {
		if dir == "" {
			return fmt.Errorf("problem management requires -state-dir or a readable configuration")
		}
		var response any
		request := any(nil)
		if command == "close-problem" {
			if *hostName == "" || *triggerID == "" || *faultID == "" {
				return fmt.Errorf("close-problem requires -host, -trigger and -fault")
			}
			request = map[string]string{"host": *hostName, "trigger_id": *triggerID, "fault": *faultID}
		}
		handled, err := callControl(ctx, dir, command, request, &response)
		if !handled {
			return fmt.Errorf("problem management requires a running service")
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(response)
	}

	if command == "inspect-config" && *active {
		if dir == "" {
			return fmt.Errorf("active inspection requires -state-dir or a readable configuration file")
		}
		var report assessment.Report
		handled, err := callControl(ctx, dir, "inspect-config", nil, &report)
		if !handled {
			return fmt.Errorf("active inspection requires a running service")
		}
		if e := assessment.Print(os.Stdout, report, *format); e != nil {
			return e
		}
		return err
	}
	if command == "preview-config" || command == "reload-config" {
		var preview assessment.Preview
		request := map[string]string{"path": *path, "expected_hash": *expected}
		if *against == "" && dir != "" {
			handled, err := callControl(ctx, dir, command, request, &preview)
			if handled {
				if e := assessment.Print(os.Stdout, preview, *format); e != nil {
					return e
				}
				return err
			}
		}
		if command == "reload-config" {
			return fmt.Errorf("reload requires a running service; use -state-dir to locate its socket when YAML is invalid")
		}
		next := assessment.Prepare(ctx, *path)
		if *against != "" {
			base := assessment.Prepare(ctx, *against)
			if e := base.Error(); e != nil {
				return fmt.Errorf("baseline configuration is invalid")
			}
			preview = assessment.BuildPreview(next, base.Snapshot, base.Local, "baseline file")
		} else {
			checkDir := dir
			if checkDir == "" && c != nil {
				checkDir = c.StateDir
			}
			if checkDir != "" {
				if _, e := os.Stat(filepath.Join(checkDir, "checkpoint")); e == nil {
					return fmt.Errorf("active baseline unavailable; start the service or use -against baseline.yaml")
				}
			}
			preview = assessment.BuildPreview(next, nil, nil, "empty (initial deployment)")
		}
		if e := assessment.Print(os.Stdout, preview, *format); e != nil {
			return e
		}
		return preview.ValidationError()
	}
	if command == "status" || command == "replay-failed" {
		if dir != "" {
			var response map[string]any
			var out any
			if command == "status" {
				out = &response
			}
			handled, err := callControl(ctx, dir, command, nil, out)
			if handled {
				if command == "status" && response != nil {
					json.NewEncoder(os.Stdout).Encode(response)
				}
				return err
			}
		}
	}
	if (command == "status" || command == "replay-failed") && *stateDir != "" {
		if c == nil {
			c = &config.Config{MaxPending: 1000000}
		}
		c.StateDir = *stateDir
		readErr = nil
	}
	if readErr != nil {
		return fmt.Errorf("configuration cannot be loaded; run compatibility-report for structured diagnostics")
	}
	switch command {
	case "run", "status", "replay-failed":
		var s *store.Store
		var e error
		if command == "run" {
			s, e = openRunStore(ctx, c.StateDir, c.MaxPending)
		} else {
			s, e = store.Open(c.StateDir, c.MaxPending)
		}
		if e != nil {
			return e
		}
		defer s.Close()
		if command == "status" {
			v, e := s.Status(ctx)
			if e != nil {
				return e
			}
			return json.NewEncoder(os.Stdout).Encode(v)
		}
		if command == "replay-failed" {
			return s.Replay(ctx)
		}
		g, e := gateway.New(ctx, c, s)
		if e != nil {
			return e
		}
		closeControl, e := serveControl(g, c.StateDir)
		if e != nil {
			return e
		}
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		reloadCtx, cancelReload := context.WithCancel(ctx)
		var reloads sync.WaitGroup
		defer func() {
			signal.Stop(hup)
			cancelReload()
			closeControl()
			reloads.Wait()
		}()
		reloads.Go(func() {
			for {
				select {
				case <-reloadCtx.Done():
					return
				case <-hup:
					if _, err := g.Reload(reloadCtx, c.Path, ""); err != nil {
						slog.Warn("SIGHUP reload rejected; inspect status diagnostics", "error", err)
					}
				}
			}
		})
		return g.Run(ctx)
	default:
		return fmt.Errorf("unknown command %s", command)
	}
}

// Offline management briefly owns the same lock. Give it time to finish when a
// service is starting, without evicting a writer or retrying storage I/O faults.
func openRunStore(ctx context.Context, path string, max int) (*store.Store, error) {
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	for {
		if err := wait.Err(); err != nil {
			return nil, fmt.Errorf("waiting for state writer: %w", err)
		}
		s, err := store.Open(path, max)
		if !errors.Is(err, store.ErrLocked) {
			return s, err
		}
		select {
		case <-wait.Done():
			return nil, fmt.Errorf("waiting for state writer: %w", wait.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
