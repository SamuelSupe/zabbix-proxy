package gateway

import (
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"zabbix-proxy/internal/config"
)

// Pin the active descriptor first so a rename during startup cannot make a
// cursor for the old file appear to belong to the new one.
func openTrapAtCursor(path string, cursor trapCursor) (*os.File, string, error) {
	active, err := config.OpenRegularFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, path, err
	}
	if active != nil {
		info, err := active.Stat()
		if err != nil {
			active.Close()
			return nil, path, err
		}
		if id, ok := info.Sys().(*syscall.Stat_t); ok && cursor.Inode == id.Ino && cursor.Device == uint64(id.Dev) {
			return active, path, nil
		}
	}
	archive, name, err := trapArchive(path, cursor)
	if archive != nil || err != nil {
		if active != nil {
			active.Close()
		}
		return archive, name, err
	}
	if active == nil {
		return nil, path, os.ErrNotExist
	}
	slog.Warn("previous SNMP trap inode is unavailable", "path", path, "offset", cursor.Offset)
	return active, path, nil
}

// Recover the descriptor named by the WAL, even when logrotate renamed it
// while the gateway was stopped. Recheck the opened descriptor after Stat.
func trapArchive(path string, cursor trapCursor) (*os.File, string, error) {
	if cursor.Inode == 0 {
		return nil, "", nil
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, "", err
		}
		id, ok := info.Sys().(*syscall.Stat_t)
		if !ok || id.Ino != cursor.Inode || uint64(id.Dev) != cursor.Device {
			continue
		}
		name := filepath.Join(filepath.Dir(path), entry.Name())
		f, err := config.OpenRegularFile(name)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, "", err
		}
		opened, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, "", err
		}
		if os.SameFile(opened, info) {
			return f, name, nil
		}
		f.Close()
	}
	return nil, "", nil
}
