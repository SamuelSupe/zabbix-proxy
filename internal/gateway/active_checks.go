package gateway

import (
	"context"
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
	payload       []byte
	logIDs        []int64
	cursorOffsets []int
}

const zeroLogCursor = `0,"mtime":0`

func (g *Gateway) sendActiveChecks(ctx context.Context, conn io.Writer, entry *agentHost, revision int64, req wire.Request) {
	legacy := req.Version == "" || (req.Variant == 1 && versionMajor(req.Version) < 7)
	reply := &entry.responses[0]
	if legacy {
		reply = &entry.responses[1]
	}
	reply.once.Do(func() { reply.build(entry.host, revision, legacy) })
	payload := reply.payload
	if payload == nil {
		return
	}
	if len(reply.logIDs) > 0 {
		cursors, err := g.Store.Cursors(ctx, reply.logIDs)
		if err != nil {
			return
		}
		if len(cursors) > 0 {
			payload = make([]byte, 0, len(reply.payload)+len(cursors)*40)
			start := 0
			for i, offset := range reply.cursorOffsets {
				payload = append(payload, reply.payload[start:offset]...)
				cursor := cursors[reply.logIDs[i]]
				payload = strconv.AppendUint(payload, cursor.Size, 10)
				payload = append(payload, `,"mtime":`...)
				payload = strconv.AppendInt(payload, cursor.Mtime, 10)
				start = offset + len(zeroLogCursor)
			}
			payload = append(payload, reply.payload[start:]...)
		}
	}
	wire.Write(conn, payload, false)
}

func (c *activeCheckCache) build(host *config.Host, revision int64, legacy bool) {
	size := 64
	for _, item := range host.Items {
		if config.Active(item.Enabled) && item.Mode == "active" {
			size += 104 + len(item.Key) + len(item.OriginalKey) + len(item.Delay) + len(item.Timeout)
		}
	}
	payload := make([]byte, 0, size)
	payload = append(payload, `{"response":"success","config_revision":`...)
	payload = strconv.AppendInt(payload, revision, 10)
	payload = append(payload, `,"data":[`...)
	first := true
	for _, item := range host.Items {
		if !config.Active(item.Enabled) || item.Mode != "active" {
			continue
		}
		if !first {
			payload = append(payload, ',')
		}
		first = false
		payload = append(payload, `{"key":`...)
		payload = appendJSONString(payload, item.Key)
		payload = append(payload, `,"key_orig":`...)
		payload = appendJSONString(payload, item.OriginalKey)
		payload = append(payload, `,"itemid":`...)
		payload = strconv.AppendInt(payload, item.ID, 10)
		payload = append(payload, `,"delay":`...)
		if legacy {
			interval, err := config.ParseInterval(item.Delay)
			if err != nil {
				return
			}
			payload = strconv.AppendInt(payload, int64(interval.Base), 10)
		} else {
			payload = appendJSONString(payload, item.Delay)
		}
		payload = append(payload, `,"timeout":`...)
		payload = appendJSONString(payload, item.Timeout)
		payload = append(payload, `,"lastlogsize":`...)
		key, _, _ := strings.Cut(item.Key, "[")
		switch key {
		case "log", "logrt", "log.count", "logrt.count", "eventlog", "eventlog.count":
			c.logIDs = append(c.logIDs, item.ID)
			c.cursorOffsets = append(c.cursorOffsets, len(payload))
		}
		payload = append(payload, zeroLogCursor...)
		payload = append(payload, '}')
	}
	payload = append(payload, ']')
	c.payload = append(appendActiveRegexps(payload, host.RegularExpressions), '}')
}

func appendActiveRegexps(payload []byte, regexps map[string][]config.RegularExpression) []byte {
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
