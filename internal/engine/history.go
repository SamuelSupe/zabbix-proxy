package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func (e *Engine) function(ctx context.Context, s *config.Snapshot, h *config.Host, in *store.Input, r *store.Result, fn string, args []string) val {
	if timeFunctions[fn] {
		return dateTimeValue(fn, in.Value.Clock, h.Timezone)
	}
	if isForeach(fn) {
		return e.foreach(ctx, s, h, in, r, fn, args)
	}
	if len(args) == 0 {
		return val{}
	}
	ref := args[0]
	if !strings.HasPrefix(ref, "/") {
		return val{}
	}
	parts := strings.SplitN(ref[1:], "/", 2)
	if len(parts) != 2 {
		return val{}
	}
	host := parts[0]
	if host == "" {
		host = h.Name
	}
	lookup, ok := ctx.Value(executionPlanKey{}).(*executionPlan)
	var item *config.Item
	if ok {
		owner := lookup.lookup.hosts[host]
		if owner != nil && config.Active(owner.Enabled) {
			item = lookup.lookup.items[host][parts[1]]
		}
	} else {
		for i := range s.Hosts {
			owner := &s.Hosts[i]
			if owner.Name != host || !config.Active(owner.Enabled) {
				continue
			}
			for j := range owner.Items {
				if v := &owner.Items[j]; v.Key == parts[1] && !v.HostObjectItem {
					item = v
					break
				}
			}
			break
		}
	}
	if item == nil || !config.Active(item.Enabled) {
		return val{}
	}
	if fn == "trendstl" {
		return e.trendSTL(ctx, h, item, in, r, args)
	}
	if baselineFunctions[fn] {
		return e.baseline(ctx, h, item, in, r, fn, args)
	}
	if trendFunctions[fn] {
		return e.trend(ctx, h, item, in, r, fn, args)
	}
	if fn != "nodata" {
		key := fmt.Sprintf("item:%d", item.ID)
		raw, ok := r.State[key]
		if !ok {
			var err error
			raw, err = e.readState(ctx, key)
			if err != nil {
				return val{}
			}
		}
		if raw != "" {
			var status struct{ Error string }
			if json.Unmarshal([]byte(raw), &status) != nil || status.Error != "" {
				return val{}
			}
		}
	}
	w, err := parseHistoryWindowIn(fn, args, in.Value.Clock, in.Value.NS, h.Timezone)
	if err != nil {
		return val{}
	}
	if fn == "nodata" {
		for _, sample := range r.History {
			if sample.ItemID == item.ID && sample.InPeriod(w.Since, w.End, w.NS) {
				return num(0)
			}
		}
		var found bool
		if batch, ok := ctx.Value(computationKey{}).(*store.ComputationBatch); ok {
			found, err = batch.HasHistoryInPeriod(ctx, item.ID, w.Since, w.End, w.NS)
		} else {
			found, err = e.Store.HasHistoryInPeriod(ctx, item.ID, w.Since, w.End, w.NS)
		}
		if err != nil {
			recordReadError(ctx, err)
			return val{}
		}
		strict := len(args) > 2 && argumentString(args[2]) == "strict"
		if !found && !strict {
			raw, err := e.readState(ctx, "runtime:started")
			if err != nil {
				return val{}
			}
			if raw != "" {
				started, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || started > w.Since {
					return val{}
				}
			}
		}
		return boolean(!found)
	}
	hs, err := e.readHistory(ctx, item.ID, w.Since, w.End, w.NS, w.Limit)
	if err != nil {
		return val{}
	}
	var pending []store.Sample
	for i := len(r.History) - 1; i >= 0; i-- {
		cur := r.History[i]
		if cur.ItemID == item.ID && cur.Clock >= w.Since && (cur.Clock < w.End || cur.Clock == w.End && cur.NS <= w.NS) {
			pending = append(pending, cur)
		}
	}
	if len(pending) > 0 {
		// Equal timestamps remain distinct samples. Uncommitted results arrived
		// after persisted history, and the last result in this transaction wins.
		hs = append(pending, hs...)
		sort.SliceStable(hs, func(i, j int) bool {
			if hs[i].Clock == hs[j].Clock {
				return hs[i].NS > hs[j].NS
			}
			return hs[i].Clock > hs[j].Clock
		})
	}
	if w.Period {
		filtered := hs[:0]
		for _, sample := range hs {
			if sample.Clock > w.Since || sample.Clock == w.Since && sample.NS > w.NS {
				filtered = append(filtered, sample)
			}
		}
		hs = filtered
	}
	if fn == "last_foreach_window" && len(hs) > 1 {
		hs = hs[:1]
	}
	if w.Count == 0 && len(hs) > 100000 {
		return val{}
	}

	if w.Count > 0 && len(hs) > w.Count {
		hs = hs[:w.Count]
	}
	count := w.Count
	if fn == "forecast" || fn == "timeleft" {
		return predictiveValue(fn, args, hs, in.Value.Clock, in.Value.NS, h.SemanticsVersion)
	}
	if len(hs) == 0 && (fn == "count" || fn == "find" || fn == "countunique") {
		return num(0)
	}
	if len(hs) == 0 || (fn == "change" || fn == "diff") && len(hs) < 2 || fn != "find" && (singleHistoryValue(fn) || fn == "change" || fn == "diff") && len(hs) < count {
		return val{}
	}
	if value, handled := extendedHistory(fn, args, hs, w, in.Value.Clock); handled {
		return value
	}
	if fn == "lastclock" {
		return num(float64(hs[len(hs)-1].Clock))
	}
	if fn == "firstclock" {
		return num(float64(hs[len(hs)-1].Clock))
	}
	if strings.HasPrefix(fn, "log") {
		sample := hs[len(hs)-1]
		if item.ValueType != "log" || sample.Log == nil {
			return val{}
		}
		switch fn {
		case "logseverity":
			return num(float64(sample.Log.Severity))
		case "logtimestamp":
			if sample.Log.Timestamp == 0 {
				return val{}
			}
			return num(float64(sample.Log.Timestamp))
		case "logeventid", "logsource":
			text := sample.Log.Source
			if fn == "logeventid" {
				text = strconv.FormatInt(sample.Log.EventID, 10)
			}
			pattern := ""
			if len(args) > 2 {
				pattern = argumentString(args[2])
			}
			matched, err := config.MatchRegularExpression(h.RegularExpressions, pattern, text, false)
			if err != nil {
				return val{}
			}
			return boolean(matched)
		}
	}
	if fn == "last" || fn == "first" || fn == "last_foreach_window" {
		v := hs[len(hs)-1]
		if count <= 1 && fn != "first" {
			v = hs[0]
		}
		if v.Type == "float" || v.Type == "uint" {
			if v.Type == "uint" {
				u, e := strconv.ParseUint(v.Value, 10, 64)
				if e == nil {
					return unum(u)
				}
			}
			n, err := strconv.ParseFloat(v.Value, 64)
			if err == nil {
				return num(n)
			}
		}
		return val{s: v.Value, str: true, known: true}
	}
	if fn == "strlen" {
		index := max(0, count-1)
		return num(float64(utf8.RuneCountInString(hs[index].Value)))
	}
	if fn == "countunique" {
		seen := map[string]bool{}
		unique := hs[:0]
		for _, sample := range hs {
			if !seen[sample.Value] {
				seen[sample.Value] = true
				unique = append(unique, sample)
			}
		}
		hs = unique
	}
	if fn == "count" || fn == "find" || fn == "countunique" {
		count, err := matchSamples(hs, args, h.RegularExpressions, fn == "find")
		if err != nil {
			return val{}
		}
		if fn == "find" {
			return boolean(count > 0)
		}
		return num(float64(count))
	}
	if fn == "diff" {
		return boolean(hs[0].Value != hs[1].Value)
	}
	if fn == "change" && hs[0].Type != "float" && hs[0].Type != "uint" {
		return boolean(hs[0].Value != hs[1].Value)
	}
	if fn == "change" && hs[0].Type == "uint" {
		a, ea := strconv.ParseUint(hs[0].Value, 10, 64)
		b, eb := strconv.ParseUint(hs[1].Value, 10, 64)
		if ea != nil || eb != nil {
			return val{}
		}
		if a >= b {
			return num(float64(a - b))
		}
		return num(-float64(b - a))
	}
	if statisticalFunctions[fn] {
		numbers := make([]float64, len(hs))
		for i, sample := range hs {
			n, e := strconv.ParseFloat(sample.Value, 64)
			if e != nil || !finiteFloat(n) {
				return val{}
			}
			numbers[i] = n
		}
		return statistics(fn, numbers)
	}
	var sum, min, max float64
	for i, v := range hs {
		n, err := strconv.ParseFloat(v.Value, 64)
		if err != nil || !finiteFloat(n) {
			return val{}
		}
		if i == 0 {
			min = n
			max = n
		}
		if n < min {
			min = n
		}
		if n > max {
			max = n
		}
		sum += n
	}
	switch fn {
	case "avg":
		return num(sum / float64(len(hs)))
	case "sum":
		return num(sum)
	case "min":
		return num(min)
	case "max":
		return num(max)
	case "change":
		a, _ := strconv.ParseFloat(hs[0].Value, 64)
		b, _ := strconv.ParseFloat(hs[1].Value, 64)
		return num(a - b)
	}
	return val{}
}
