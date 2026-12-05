//go:build darwin || freebsd || openbsd || netbsd

package gateway

import (
	"context"
	"net"
	"os/exec"
	"runtime"
)

func pingCommand(ctx context.Context, target string) (*exec.Cmd, func(int) bool) {
	noReply := func(code int) bool { return code == 1 || code == 2 }
	if ip := net.ParseIP(target); ip != nil && ip.To4() == nil {
		if runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd" {
			return exec.CommandContext(ctx, "ping6", "-n", "-q", "-c", "3", "-i", "1", "-s", "56", "-w", "4", "--", target), noReply
		}
		return exec.CommandContext(ctx, "ping6", "-n", "-q", "-c", "3", "-i", "1", "-s", "56", "-x", "4000", "--", target), noReply
	}
	return exec.CommandContext(ctx, "ping", "-n", "-q", "-c", "3", "-i", "1", "-s", "56", "-W", "1000", "--", target), noReply
}
