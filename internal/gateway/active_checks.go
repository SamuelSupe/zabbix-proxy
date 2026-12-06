package gateway

import (
	"context"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"sync"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

type activeCheckCache struct {
	once   sync.Once
	frame  []byte
	logIDs []int64
}

type activeCheckItem struct {
	Key         string `json:"key"`
	KeyOrig     string `json:"key_orig"`
	ItemID      int64  `json:"itemid"`
	Delay       any    `json:"delay"`
	Timeout     string `json:"timeout"`
	LastLogSize uint64 `json:"lastlogsize"`
	Mtime       int64  `json:"mtime"`
}

type activeRegexpItem struct {
	Name           string `json:"name"`
	Expression     string `json:"expression"`
	ExpressionType int    `json:"expression_type"`
	ExpDelimiter   string `json:"exp_delimiter"`
	CaseSensitive  int    `json:"case_sensitive"`
}

type activeCheckResponse struct {
	Response       string             `json:"response"`
	ConfigRevision int64              `json:"config_revision"`
	Data           []activeCheckItem  `json:"data"`
	Regexp         []activeRegexpItem `json:"regexp,omitempty"`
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
	if reply.frame == nil {
		agentFailure(conn, "active checks unavailable")
		return
	}
	if len(reply.logIDs) > 0 {
		cursors, err := g.Store.Cursors(ctx, reply.logIDs)
		if err != nil {
			return
		}
		if len(cursors) > 0 {
			payload, ok := buildActiveChecksPayload(entry.host, revision, legacy, cursors)
			if !ok {
				agentFailure(conn, "active checks unavailable")
				return
			}
			_ = wire.Write(conn, payload, false)
			return
		}
	}
	_ = wire.Write(conn, reply.frame, false)
}

func (c *activeCheckCache) build(host *config.Host, revision int64, legacy bool) {
	for _, item := range host.Items {
		if !config.Active(item.Enabled) || item.Mode != "active" {
			continue
		}
		key, _, _ := strings.Cut(item.Key, "[")
		switch key {
		case "log", "logrt", "log.count", "logrt.count", "eventlog", "eventlog.count":
			c.logIDs = append(c.logIDs, item.ID)
		}
	}
	payload, ok := buildActiveChecksPayload(host, revision, legacy, nil)
	if !ok {
		c.logIDs = nil
		return
	}
	c.frame = payload
}

func buildActiveChecksPayload(host *config.Host, revision int64, legacy bool, cursors map[int64]store.LogCursor) ([]byte, bool) {
	resp := activeCheckResponse{
		Response:       "success",
		ConfigRevision: revision,
		Data:           make([]activeCheckItem, 0, len(host.Items)),
	}
	for _, item := range host.Items {
		if !config.Active(item.Enabled) || item.Mode != "active" {
			continue
		}
		var delay any = item.Delay
		if legacy {
			interval, err := config.ParseInterval(item.Delay)
			if err != nil {
				return nil, false
			}
			delay = int64(interval.Base)
		}
		cursor := cursors[item.ID]
		resp.Data = append(resp.Data, activeCheckItem{
			Key:         item.Key,
			KeyOrig:     item.OriginalKey,
			ItemID:      item.ID,
			Delay:       delay,
			Timeout:     item.Timeout,
			LastLogSize: cursor.Size,
			Mtime:       cursor.Mtime,
		})
	}
	if len(host.RegularExpressions) > 0 {
		names := make([]string, 0, len(host.RegularExpressions))
		for name := range host.RegularExpressions {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			for _, expression := range host.RegularExpressions[name] {
				cs := 0
				if config.Active(expression.CaseSensitive) {
					cs = 1
				}
				resp.Regexp = append(resp.Regexp, activeRegexpItem{
					Name:           name,
					Expression:     expression.Expression,
					ExpressionType: expression.Type,
					ExpDelimiter:   expression.Delimiter,
					CaseSensitive:  cs,
				})
			}
		}
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return nil, false
	}
	return b, true
}

func appendJSONString(dst []byte, s string) []byte {
	b, _ := json.Marshal(s)
	return append(dst, b...)
}
