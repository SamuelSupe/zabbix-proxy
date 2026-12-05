//go:build !(darwin || freebsd || openbsd || netbsd)

package gateway

import (
	"context"
	"os/exec"
)

func pingCommand(ctx context.Context, target string) (*exec.Cmd, func(int) bool) {
	return exec.CommandContext(ctx, "ping", "-n", "-q", "-c", "3", "-i", "1", "-s", "56", "-W", "1", "--", target),
		func(code int) bool { return code == 1 }
}
