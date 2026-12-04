//go:build !linux && !darwin

package gateway

import "os"

func fileChangeTime(os.FileInfo) struct{} { return struct{}{} }
