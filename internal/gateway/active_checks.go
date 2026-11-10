package gateway

import (
	"context"
	"io"
	"sort"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

type activeCheck struct {
	Key         string `json:"key"`
	OriginalKey string `json:"key_orig"`
	ItemID      int64  `json:"itemid"`
	Delay       any    `json:"delay"`
	Timeout     string `json:"timeout"`
	LastLogSize uint64 `json:"lastlogsize"`
	Mtime       int64  `json:"mtime"`
}

type activeRegexp struct {
	Name          string `json:"name"`
	Expression    string `json:"expression"`
	Type          int    `json:"expression_type"`
	Delimiter     string `json:"exp_delimiter"`
	CaseSensitive int    `json:"case_sensitive"`
}

func (g *Gateway) sendActiveChecks(ctx context.Context, conn io.Writer, host *config.Host, revision int64, req wire.Request) {
	legacy := req.Version == "" || (req.Variant == 1 && versionMajor(req.Version) < 7)
	items := make([]activeCheck, 0, len(host.Items))
	ids := make([]int64, 0, len(host.Items))
	for _, item := range host.Items {
		if !config.Active(item.Enabled) || item.Mode != "active" {
			continue
		}
		var delay any = item.Delay
		if legacy {
			interval, err := config.ParseInterval(item.Delay)
			if err != nil {
				return
			}
			delay = interval.Base
		}
		items = append(items, activeCheck{Key: item.Key, OriginalKey: item.OriginalKey, ItemID: item.ID, Delay: delay, Timeout: item.Timeout})
		ids = append(ids, item.ID)
	}
	cursors, err := g.Store.Cursors(ctx, ids)
	if err != nil {
		return
	}
	for i := range items {
		cursor := cursors[items[i].ItemID]
		items[i].LastLogSize, items[i].Mtime = cursor.Size, cursor.Mtime
	}
	names := make([]string, 0, len(host.RegularExpressions))
	for name := range host.RegularExpressions {
		names = append(names, name)
	}
	sort.Strings(names)
	var regexps []activeRegexp
	for _, name := range names {
		for _, expression := range host.RegularExpressions[name] {
			sensitive := 0
			if config.Active(expression.CaseSensitive) {
				sensitive = 1
			}
			regexps = append(regexps, activeRegexp{name, expression.Expression, expression.Type, expression.Delimiter, sensitive})
		}
	}
	wire.JSON(conn, struct {
		Response string         `json:"response"`
		Revision int64          `json:"config_revision"`
		Data     []activeCheck  `json:"data"`
		Regexps  []activeRegexp `json:"regexp,omitempty"`
	}{"success", revision, items, regexps})
}
