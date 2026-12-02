//go:build linux

package native

import (
	"os/exec"
	"syscall"
)

func setWorkerParentDeathSignal(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
