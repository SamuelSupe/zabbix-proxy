package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

type pingResult struct {
	received int
	seconds  float64
}

func probeICMP(ctx context.Context, address string) (pingResult, error) {
	target, _, err := net.SplitHostPort(address)
	if err != nil {
		return pingResult{}, fmt.Errorf("invalid ICMP interface address")
	}
	// Bound DNS and the entire three-packet probe even when the process stalls.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ping", "-n", "-q", "-c", "3", "-i", "1", "-s", "56", "-W", "1", "--", target)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return pingResult{}, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil {
		if !errors.As(err, &exit) {
			return pingResult{}, fmt.Errorf("ICMP probe failed: %w", err)
		}
		if reason := strings.TrimSpace(string(exit.Stderr)); reason != "" {
			return pingResult{}, fmt.Errorf("ICMP probe failed: %s", reason)
		}
		if exit.ExitCode() != 1 {
			return pingResult{}, fmt.Errorf("ICMP probe failed: %w", err)
		}
	}
	return parsePingSummary(string(output))
}

func parsePingSummary(output string) (pingResult, error) {
	var result pingResult
	complete, timed := false, false
	for _, line := range strings.Split(output, "\n") {
		if tail, ok := strings.CutPrefix(line, "3 packets transmitted, "); ok {
			n, rest, ok := strings.Cut(tail, " ")
			count, err := strconv.Atoi(n)
			if ok && err == nil && count >= 0 && count <= 3 && strings.HasPrefix(strings.TrimPrefix(rest, "packets "), "received,") {
				result.received, complete = count, true
			}
		}
		kind, times, measured := strings.Cut(line, " = ")
		if measured && (kind == "rtt min/avg/max/mdev" || kind == "round-trip min/avg/max" || kind == "round-trip min/avg/max/stddev") {
			values := strings.Split(times, "/")
			if len(values) == 3 || len(values) == 4 {
				ms, err := strconv.ParseFloat(values[1], 64)
				if err == nil && ms >= 0 && !math.IsInf(ms, 0) && !math.IsNaN(ms) {
					result.seconds, timed = math.Max(ms/1000, 0.0001), true
				}
			}
		}
	}
	if !complete || timed != (result.received > 0) {
		return pingResult{}, fmt.Errorf("incomplete ICMP probe statistics")
	}
	return result, nil
}

type icmpTarget struct {
	address string
	err     error
}

func collectICMP(ctx context.Context, target icmpTarget, items []config.Item) []wire.Value {
	var probe pingResult
	err := target.err
	if err == nil {
		probe, err = probeICMP(ctx, target.address)
	}
	now := time.Now()
	values := make([]wire.Value, 0, len(items))
	for _, it := range items {
		value := "0"
		state := 0
		if err != nil {
			value, state = err.Error(), 1
		} else {
			switch strings.TrimSuffix(it.Key, "[]") {
			case "icmpping":
				if probe.received > 0 {
					value = "1"
				}
			case "icmppingloss":
				value = strconv.FormatFloat(100*float64(3-probe.received)/3, 'g', -1, 64)
			case "icmppingsec":
				value = strconv.FormatFloat(probe.seconds, 'g', -1, 64)
			}
		}
		values = append(values, wire.Value{ItemID: it.ID, Value: &value, State: state, Clock: now.Unix(), NS: int64(now.Nanosecond())})
	}
	return values
}
