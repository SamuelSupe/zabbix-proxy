//go:build !linux

package native

import "os/exec"

func setWorkerParentDeathSignal(*exec.Cmd) {}
