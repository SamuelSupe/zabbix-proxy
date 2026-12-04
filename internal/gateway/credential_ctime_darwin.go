package gateway

import (
	"os"
	"syscall"
)

func fileChangeTime(info os.FileInfo) syscall.Timespec {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ctimespec
	}
	return syscall.Timespec{}
}
