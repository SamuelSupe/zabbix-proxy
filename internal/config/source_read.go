package config

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

// OpenRegularFile allows symlink-based rotation and checks the opened target.
// O_NONBLOCK prevents a FIFO from blocking before its type can be checked.
func OpenRegularFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("expected a regular file")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func ReadRegularFile(path string, limit int64) ([]byte, error) {
	f, err := OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if limit <= 0 {
		return io.ReadAll(f)
	}
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if st.Size() > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return data, err
}

const maxSourceFileBytes = 64 << 20

// ReadSourceFile reads fresh configuration bytes, allowing up to 100ms for a
// transient missing file during replacement. Other errors return immediately.
func ReadSourceFile(path string) ([]byte, error) {
	// Host-side atomic replacement can briefly return ENOENT through a VM bind
	// mount. A source that reappears may also be visible before its first write.
	missing := false
	for attempt := 0; ; attempt++ {
		data, err := ReadRegularFile(path, maxSourceFileBytes)
		absent := os.IsNotExist(err)
		if attempt == 10 || !absent && !(missing && err == nil && len(data) == 0) {
			return data, err
		}
		missing = missing || absent
		time.Sleep(10 * time.Millisecond)
	}
}
