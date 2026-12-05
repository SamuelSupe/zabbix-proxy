package gateway

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"zabbix-proxy/internal/config"
)

// Pin the active descriptor first so a rename during startup cannot make a
// cursor for the old file appear to belong to the new one.
func openTrapAtCursor(ctx context.Context, path string, cursor trapCursor) (*os.File, string, error) {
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
	archive, name, err := trapArchive(ctx, path, cursor)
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
func trapArchive(ctx context.Context, path string, cursor trapCursor) (*os.File, string, error) {
	if cursor.Inode == 0 {
		return nil, "", nil
	}
	cleanPath := filepath.Clean(path)
	dir, base := filepath.Dir(cleanPath), filepath.Base(cleanPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", err
	}
	check := func(entry os.DirEntry, strict bool) (*os.File, string, error) {
		if !entry.Type().IsRegular() {
			return nil, "", nil
		}
		info, err := entry.Info()
		if err != nil {
			if os.IsNotExist(err) || (!strict && (os.IsPermission(err) || errors.Is(err, syscall.ELOOP))) {
				return nil, "", nil
			}
			return nil, "", err
		}
		id, ok := info.Sys().(*syscall.Stat_t)
		if !ok || id.Ino != cursor.Inode || uint64(id.Dev) != cursor.Device {
			return nil, "", nil
		}
		name := filepath.Join(dir, entry.Name())
		f, err := config.OpenRegularFile(name)
		if err != nil {
			if os.IsNotExist(err) || (!strict && (os.IsPermission(err) || errors.Is(err, syscall.ELOOP))) {
				return nil, "", nil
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
		return nil, "", nil
	}
	for _, matchPrefix := range []bool{true, false} {
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
			if strings.HasPrefix(entry.Name(), base) != matchPrefix {
				continue
			}
			f, name, err := check(entry, matchPrefix)
			if err != nil || f != nil {
				return f, name, err
			}
		}
	}
	return nil, "", nil
}

func rotationNumber(name, base string) (int, bool) {
	s, ok := strings.CutPrefix(filepath.Clean(name), filepath.Clean(base)+".")
	if !ok || len(s) > 4 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 0 && n <= 1000 && strconv.Itoa(n) == s
}

func nextTrapFile(ctx context.Context, path, archive string) (string, error) {
	cleanPath := filepath.Clean(path)
	n, ok := rotationNumber(archive, cleanPath)
	if !ok || n == 0 {
		return path, nil
	}
	entries, err := os.ReadDir(filepath.Dir(cleanPath))
	if err != nil {
		return "", err
	}
	best := -1
	base := filepath.Base(cleanPath)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if k, ok := rotationNumber(entry.Name(), base); ok && entry.Type().IsRegular() && k < n && k > best {
			best = k
		}
	}
	if best >= 0 {
		return cleanPath + "." + strconv.Itoa(best), nil
	}
	return path, nil
}
