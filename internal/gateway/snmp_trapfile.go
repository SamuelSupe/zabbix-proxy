package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"

	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/wire"
)

var trapHeader = regexp.MustCompile(`(?m)^[^\r\n]*ZBXTRAP[ \t]+([^\r\n \t]+)[^\r\n]*\r?\n`)

type trapCursor struct {
	Device, Inode uint64
	Offset        int64
	Generation    uint64
}

// The canonical ZBXTRAP file is trusted local input from snmptrapd/SNMPTT.
// Authentication belongs to that receiver. Its cursor advances only after all
// routed values have committed, including during rename rotation.
func (g *Gateway) readSNMPTrapFile(ctx context.Context) error {
	path := g.Config.SNMPTraps.File
	key := fmt.Sprintf("snmp:trap-file:%x", sha256.Sum256([]byte(path)))
	raw, err := g.Store.State(ctx, key)
	if err != nil {
		return err
	}
	var cursor trapCursor
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), &cursor); err != nil {
			return err
		}
	}
	resume := cursor.Inode != 0
	openPath := path
	var droppingLine bool
	var file *os.File
	var buffer []byte
	var offset int64
	var changed time.Time
	var blocked, eof, truncated, draining bool
	chunk := make([]byte, 65536)
	defer func() {
		if file != nil {
			file.Close()
		}
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		if !draining {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
		}
		draining = false
		info, statErr := os.Stat(path)
		if statErr != nil && !os.IsNotExist(statErr) {
			return statErr
		}
		if file == nil && info == nil && !resume && openPath == path {
			continue
		}
		var current *syscall.Stat_t
		if file == nil {
			if resume {
				file, openPath, err = openTrapAtCursor(path, cursor)
			} else {
				file, err = config.OpenRegularFile(openPath)
			}
			if os.IsNotExist(err) {
				openPath = path
				continue
			}
			if err != nil {
				return err
			}
			resume = false
			info, err = file.Stat()
			if err != nil {
				return err
			}
			current, _ = info.Sys().(*syscall.Stat_t)
			if current == nil {
				return fmt.Errorf("SNMP trap file has no filesystem identity")
			}
			if cursor.Device == uint64(current.Dev) && cursor.Inode == current.Ino && cursor.Offset <= info.Size() {
				offset = cursor.Offset
			} else {
				offset = 0
				cursor.Generation++
			}
			if _, err = file.Seek(offset, io.SeekStart); err != nil {
				return err
			}
			cursor.Device = uint64(current.Dev)
			cursor.Inode = current.Ino
			// Publish the file identity before its first routed receipt. A crash
			// between that receipt and the offset commit must still find this inode.
			cursor.Offset = offset
			snap, err := g.Store.ActiveSnapshotView(ctx)
			if err != nil {
				return err
			}
			data, _ := json.Marshal(cursor)
			if _, _, err = g.Store.AcceptCollected(ctx, snap, "", nil, map[string]string{key: string(data)}, ""); err != nil {
				return err
			}
			eof, truncated = false, false
		} else if info != nil {
			current, _ = info.Sys().(*syscall.Stat_t)
			if current == nil {
				return fmt.Errorf("SNMP trap file has no filesystem identity")
			}
		}
		rotated := current != nil && (cursor.Device != uint64(current.Dev) || cursor.Inode != current.Ino)
		if current != nil && !rotated && info.Size() < offset+int64(len(buffer)) {
			truncated = true
		}
		if !blocked && !truncated {
			n, readErr := file.Read(chunk)
			eof = readErr == io.EOF
			if n > 0 {
				buffer = append(buffer, chunk[:n]...)
				changed = time.Now()
			}
			if readErr != nil && readErr != io.EOF {
				return readErr
			}
			draining = n == len(chunk) && !eof
		}
		blocked = false
		for len(buffer) > 0 {
			if droppingLine {
				n := bytes.IndexByte(buffer, '\n')
				if n < 0 {
					offset += int64(len(buffer))
					buffer = nil
					break
				}
				offset += int64(n + 1)
				buffer = buffer[n+1:]
				droppingLine = false
				continue
			}
			headers := trapHeader.FindAllSubmatchIndex(buffer, 2)
			if len(headers) == 0 {
				break
			}
			if headers[0][0] != 0 {
				n := headers[0][0]
				slog.Warn("skipping invalid SNMP trap file prefix", "path", path, "offset", offset, "bytes", n)
				offset += int64(n)
				buffer = buffer[n:]
				continue
			}
			end := 0
			if len(headers) > 1 {
				end = headers[1][0]
			} else if (eof || truncated) && time.Since(changed) >= time.Second && buffer[len(buffer)-1] == '\n' {
				end = len(buffer)
			}
			if end == 0 {
				break
			}
			if end > g.Config.MaxFrame {
				slog.Warn("skipping oversized SNMP trap file record", "path", path, "offset", offset, "bytes", end)
				offset += int64(end)
				buffer = buffer[end:]
				continue
			}
			source := string(buffer[headers[0][2]:headers[0][3]])
			marker := strings.LastIndex(string(buffer[:headers[0][2]]), "ZBXTRAP")
			after := headers[0][3]
			if after+1 < end && buffer[after] == '\r' && buffer[after+1] == '\n' {
				after += 2
			} else if after < end {
				after++
			}
			message := strings.TrimSuffix(strings.TrimSuffix(string(buffer[:marker])+string(buffer[after:end]), "\n"), "\r")
			snapshot, release, err := g.Store.AcquireSnapshot(ctx)
			if err != nil {
				return err
			}
			now := time.Now()
			receipt := fmt.Sprintf("file:%d:%d:%d:%d:%x", cursor.Device, cursor.Inode, cursor.Generation, offset, sha256.Sum256(buffer[:end]))
			committed := true
			for _, host := range snapshot.Hosts {
				if !config.Active(host.Enabled) {
					continue
				}
				var values []wire.Value
				for _, iface := range host.SNMPInterfaces {
					if !trapFilePeer(ctx, iface, source) {
						continue
					}
					for _, item := range matchingTrapItems(host, iface.ID, message) {
						v := message
						timestamp := int64(0)
						if item.ValueType == "log" {
							timestamp = snmp.LogTimestamp(message, item.LogTimeFormat)
						}
						values = append(values, wire.Value{ItemID: item.ID, Value: &v, Clock: now.Unix(), NS: int64(now.Nanosecond()), Timestamp: timestamp})
					}
				}
				if len(values) > 0 {
					if _, failed, e := g.Store.AcceptCollected(ctx, snapshot, host.Name, values, nil, receipt); e != nil || failed > 0 {
						committed = false
						break
					}
				}
			}
			if !committed {
				release()
				blocked = true
				break
			}
			next := cursor
			next.Offset = offset + int64(end)
			b, _ := json.Marshal(next)
			_, _, err = g.Store.AcceptCollected(ctx, snapshot, "", nil, map[string]string{key: string(b)}, "")
			release()
			if err != nil {
				blocked = true
				break
			}
			cursor = next
			offset = next.Offset
			buffer = buffer[end:]
		}
		if !blocked && len(buffer) > g.Config.MaxFrame {
			slog.Warn("skipping oversized SNMP trap file record", "path", path, "offset", offset)
			// Keep the last partial line: it may be the beginning of the next header.
			n := bytes.LastIndexByte(buffer, '\n') + 1
			if n == 0 {
				n = len(buffer)
				droppingLine = true
			}
			offset += int64(n)
			buffer = buffer[n:]
		}
		if !blocked && (eof || truncated) && (rotated || truncated) {
			if len(buffer) > 0 && time.Since(changed) >= time.Second {
				// An incomplete old record cannot be joined to the new file.
				slog.Warn("discarding incomplete SNMP trap at rotation", "path", path, "offset", offset, "bytes", len(buffer))
				buffer = nil
			}
			if len(buffer) == 0 {
				// Numbered archives are drained from older to newer before the active file.
				if rotated {
					archive, name, _ := trapArchive(path, cursor)
					if archive != nil {
						archive.Close()
						openPath = name
					}
				}
				n, _ := strconv.Atoi(strings.TrimPrefix(openPath, path+"."))
				openPath = path
				if n > 0 {
					for n--; n >= 0; n-- {
						nextArchive := path + "." + strconv.Itoa(n)
						if _, err := os.Stat(nextArchive); err == nil {
							openPath = nextArchive
							break
						}
					}
				}
				droppingLine = false
				file.Close()
				file = nil
				cursor = trapCursor{Generation: cursor.Generation}
				offset = 0
			}
		}
		draining = draining && !blocked && !truncated
	}
}

func trapFilePeer(ctx context.Context, iface config.SNMPInterface, source string) bool {
	if ip := net.ParseIP(strings.Trim(source, "[]")); ip != nil {
		return trapPeer(ctx, iface, ip)
	}
	if len(iface.TrapSources) > 0 {
		for _, allowed := range iface.TrapSources {
			if strings.EqualFold(allowed, source) {
				return true
			}
		}
		return false
	}
	host, _, err := net.SplitHostPort(iface.Address)
	if err == nil && strings.EqualFold(host, source) {
		return true
	}
	return false
}

func matchingTrapItems(host config.Host, iface, message string) []config.Item {
	var matched, fallback []config.Item
	for _, item := range host.Items {
		if item.Mode != "snmptrap" || !config.Active(item.Enabled) {
			continue
		}
		selected, e := config.SNMPForItem(host, item)
		if e != nil || selected.ID != iface {
			continue
		}
		name, args, e := snmp.Parameters(item.Key)
		if e != nil {
			continue
		}
		if name == "snmptrap.fallback" {
			fallback = append(fallback, item)
		} else if len(args) == 1 {
			ok, e := config.MatchRegularExpression(host.RegularExpressions, args[0], message, false)
			if e == nil && ok {
				matched = append(matched, item)
			}
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return fallback
}
