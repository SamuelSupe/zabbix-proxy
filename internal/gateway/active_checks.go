package gateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

type activeCheckCache struct {
	once          sync.Once
	frame         []byte
	logIDs        []int64
	cursorOffsets []int
}

const (
	zeroLogCursor  = `0,"mtime":0`
	frameHeaderLen = 13
)

var activeCheckWriterPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(io.Discard, 32<<10) },
}

func writeAllBytes(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func (g *Gateway) sendActiveChecks(ctx context.Context, conn io.Writer, entry *agentHost, revision int64, req wire.Request) {
	legacy := req.Version == "" || (req.Variant == 1 && versionMajor(req.Version) < 7)
	reply := &entry.responses[0]
	if legacy {
		reply = &entry.responses[1]
	}
	reply.once.Do(func() { reply.build(entry.host, revision, legacy) })
	frame := reply.frame
	if frame == nil {
		agentFailure(conn, "active checks unavailable")
		return
	}
	if len(reply.logIDs) > 0 {
		cursors, err := g.Store.Cursors(ctx, reply.logIDs)
		if err != nil {
			return
		}
		if len(cursors) > 0 {
			payloadLen := len(frame) - frameHeaderLen
			var tmp [48]byte
			for _, id := range reply.logIDs {
				cursor := cursors[id]
				buf := strconv.AppendUint(tmp[:0], cursor.Size, 10)
				buf = append(buf, `,"mtime":`...)
				buf = strconv.AppendInt(buf, cursor.Mtime, 10)
				payloadLen += len(buf) - len(zeroLogCursor)
			}
			var hdr [frameHeaderLen]byte
			copy(hdr[:], "ZBXD")
			hdr[4] = 1
			binary.LittleEndian.PutUint32(hdr[5:9], uint32(payloadLen))
			bw := activeCheckWriterPool.Get().(*bufio.Writer)
			bw.Reset(conn)
			defer func() {
				bw.Reset(io.Discard)
				activeCheckWriterPool.Put(bw)
			}()
			if _, err := bw.Write(hdr[:]); err != nil {
				return
			}
			start := frameHeaderLen
			for i, offset := range reply.cursorOffsets {
				if _, err := bw.Write(frame[start:offset]); err != nil {
					return
				}
				cursor := cursors[reply.logIDs[i]]
				buf := strconv.AppendUint(tmp[:0], cursor.Size, 10)
				buf = append(buf, `,"mtime":`...)
				buf = strconv.AppendInt(buf, cursor.Mtime, 10)
				if _, err := bw.Write(buf); err != nil {
					return
				}
				start = offset + len(zeroLogCursor)
			}
			if _, err := bw.Write(frame[start:]); err != nil {
				return
			}
			_ = bw.Flush()
			return
		}
	}
	_ = writeAllBytes(conn, frame)
}

func (c *activeCheckCache) build(host *config.Host, revision int64, legacy bool) {
	size := 64
	for _, item := range host.Items {
		if config.Active(item.Enabled) && item.Mode == "active" {
			size += 104 + len(item.Key) + len(item.OriginalKey) + len(item.Delay) + len(item.Timeout)
		}
	}
	frame := make([]byte, frameHeaderLen, frameHeaderLen+size)
	copy(frame[:], "ZBXD")
	frame[4] = 1
	frame = append(frame, `{"response":"success","config_revision":`...)
	frame = strconv.AppendInt(frame, revision, 10)
	frame = append(frame, `,"data":[`...)
	first := true
	for _, item := range host.Items {
		if !config.Active(item.Enabled) || item.Mode != "active" {
			continue
		}
		if !first {
			frame = append(frame, ',')
		}
		first = false
		frame = append(frame, `{"key":`...)
		frame = appendJSONString(frame, item.Key)
		frame = append(frame, `,"key_orig":`...)
		frame = appendJSONString(frame, item.OriginalKey)
		frame = append(frame, `,"itemid":`...)
		frame = strconv.AppendInt(frame, item.ID, 10)
		frame = append(frame, `,"delay":`...)
		if legacy {
			interval, err := config.ParseInterval(item.Delay)
			if err != nil {
				c.logIDs = nil
				c.cursorOffsets = nil
				return
			}
			frame = strconv.AppendInt(frame, int64(interval.Base), 10)
		} else {
			frame = appendJSONString(frame, item.Delay)
		}
		frame = append(frame, `,"timeout":`...)
		frame = appendJSONString(frame, item.Timeout)
		frame = append(frame, `,"lastlogsize":`...)
		key, _, _ := strings.Cut(item.Key, "[")
		switch key {
		case "log", "logrt", "log.count", "logrt.count", "eventlog", "eventlog.count":
			c.logIDs = append(c.logIDs, item.ID)
			c.cursorOffsets = append(c.cursorOffsets, len(frame))
		}
		frame = append(frame, zeroLogCursor...)
		frame = append(frame, '}')
	}
	frame = append(frame, ']')
	frame = append(appendActiveRegexps(frame, host.RegularExpressions), '}')
	binary.LittleEndian.PutUint32(frame[5:9], uint32(len(frame)-frameHeaderLen))
	c.frame = frame
}

func appendActiveRegexps(payload []byte, regexps map[string][]config.RegularExpression) []byte {
	if len(regexps) == 0 {
		return payload
	}
	names := make([]string, 0, len(regexps))
	for name := range regexps {
		names = append(names, name)
	}
	sort.Strings(names)
	first := true
	for _, name := range names {
		for _, expression := range regexps[name] {
			if first {
				payload = append(payload, `,"regexp":[`...)
				first = false
			} else {
				payload = append(payload, ',')
			}
			payload = append(payload, `{"name":`...)
			payload = appendJSONString(payload, name)
			payload = append(payload, `,"expression":`...)
			payload = appendJSONString(payload, expression.Expression)
			payload = append(payload, `,"expression_type":`...)
			payload = strconv.AppendInt(payload, int64(expression.Type), 10)
			payload = append(payload, `,"exp_delimiter":`...)
			payload = appendJSONString(payload, expression.Delimiter)
			payload = append(payload, `,"case_sensitive":`...)
			if config.Active(expression.CaseSensitive) {
				payload = append(payload, '1', '}')
			} else {
				payload = append(payload, '0', '}')
			}
		}
	}
	if !first {
		payload = append(payload, ']')
	}
	return payload
}

// Match json.Marshal's escaping, including HTML characters and invalid UTF-8.
// strconv.AppendQuote can emit Go escapes that JSON does not accept.
func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b >= utf8.RuneSelf {
			r, n := utf8.DecodeRuneInString(s[i:])
			switch {
			case r == utf8.RuneError && n == 1:
				dst = append(append(dst, s[start:i]...), `\ufffd`...)
			case r == '\u2028' || r == '\u2029':
				dst = append(append(dst, s[start:i]...), '\\', 'u', '2', '0', '2', hex[r&0xf])
			default:
				i += n
				continue
			}
			i += n
			start = i
			continue
		}
		if b >= ' ' && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&' {
			i++
			continue
		}
		dst = append(dst, s[start:i]...)
		switch b {
		case '"', '\\':
			dst = append(dst, '\\', b)
		case '\b':
			dst = append(dst, `\b`...)
		case '\f':
			dst = append(dst, `\f`...)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&0xf])
		}
		i++
		start = i
	}
	return append(append(dst, s[start:]...), '"')
}
