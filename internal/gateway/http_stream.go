package gateway

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/GuanceCloud/cliutils/point"
	"math"
	"net/http"
	"strconv"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

type historyRow struct {
	Key     string                        `json:"key"`
	ItemKey string                        `json:"key_"`
	Host    struct{ Host string }         `json:"host"`
	ItemID  uint64                        `json:"itemid"`
	Name    string                        `json:"name"`
	Clock   int64                         `json:"clock"`
	NS      int64                         `json:"ns"`
	Type    *int                          `json:"type"`
	Tags    []struct{ Tag, Value string } `json:"item_tags"`
	Value   json.RawMessage               `json:"value"`
}

func streamPoint(line []byte, mapped bool) (store.Output, error) {
	var v historyRow
	if err := json.Unmarshal(line, &v); err != nil {
		return store.Output{}, err
	}
	if v.Type == nil || v.ItemID == 0 || v.Host.Host == "" || v.Clock <= 0 || v.NS < 0 || v.NS >= 1e9 || v.Clock > (math.MaxInt64-v.NS)/1e9 {
		return store.Output{}, fmt.Errorf("incomplete item or invalid timestamp")
	}
	value := string(v.Value)
	if len(v.Value) > 0 && v.Value[0] == '"' {
		if err := json.Unmarshal(v.Value, &value); err != nil {
			return store.Output{}, err
		}
	}
	var field string
	var number any
	switch *v.Type {
	case 0:
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return store.Output{}, fmt.Errorf("invalid float")
		}
		field, number = "value_float", n
	case 3:
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return store.Output{}, fmt.Errorf("invalid unsigned integer")
		}
		field, number = "value_uint", n
	default:
		return store.Output{}, fmt.Errorf("connector must select numeric item values (0 or 3)")
	}
	key := v.Key
	if key == "" {
		key = v.ItemKey
	} else if v.ItemKey != "" && key != v.ItemKey {
		return store.Output{}, fmt.Errorf("conflicting item keys")
	}
	raw := &wire.SenderValue{Host: v.Host.Host, Key: key, SourceItemID: v.ItemID, Value: value, Clock: v.Clock, NS: v.NS}
	if !mapped {
		return store.Output{Category: "metric", Raw: raw}, nil
	}
	tags := point.NewTags(map[string]string{"host": v.Host.Host, "itemid": strconv.FormatUint(v.ItemID, 10), "item_name": v.Name, "zabbix_proxy": "true"})
	if len(v.Tags) > 128 {
		return store.Output{}, fmt.Errorf("too many item tags")
	}
	itemTags := map[string]string{}
	for _, tag := range v.Tags {
		if tag.Tag != "" {
			key := "item_tag_" + tag.Tag
			if prior, ok := itemTags[key]; ok {
				itemTags[key] = prior + "," + tag.Value
			} else {
				itemTags[key] = tag.Value
			}
		}
	}
	for k, val := range itemTags {
		tags = tags.AddTag(k, val)
	}
	out, err := engine.EncodeOutput("metric", "zabbix_stream", tags.Add(field, number), v.Clock*1e9+v.NS)
	out.Raw = raw
	return out, err
}
func (g *Gateway) streamHandler(settings listenerSettings) http.Handler {
	slots := make(chan struct{}, settings.HTTPWorkers)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/history", func(w http.ResponseWriter, r *http.Request) {
		if settings.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+settings.Token)) != 1 {
			g.ops.unauthorized.Add(1)
			http.Error(w, "unauthorized", 401)
			return
		}
		scanner := bufio.NewScanner(http.MaxBytesReader(w, r.Body, 2<<20))
		scanner.Buffer(make([]byte, 4096), 128<<10)
		mapped := true
		if g.sender != nil {
			targets := g.sender.Configuration()
			mapped = !targets.Disabled || targets.Prometheus.Enabled
		}
		var outputs []store.Output
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			if len(outputs) >= 4096 {
				g.ops.invalid.Add(1)
				http.Error(w, "maximum 4096 values per batch", 413)
				return
			}
			out, err := streamPoint(line, mapped)
			if err != nil {
				g.ops.invalid.Add(1)
				http.Error(w, fmt.Sprintf("invalid numeric item at record %d", len(outputs)+1), 400)
				return
			}
			outputs = append(outputs, out)
		}
		if err := scanner.Err(); err != nil {
			g.ops.invalid.Add(1)
			http.Error(w, "incomplete or oversized stream body", 413)
			return
		}
		if len(outputs) == 0 {
			g.ops.invalid.Add(1)
			http.Error(w, "empty batch", 400)
			return
		}
		if err := g.Store.QueueOutputs(r.Context(), outputs); err != nil {
			if errors.Is(err, store.ErrFull) {
				g.ops.queueFull.Add(1)
			} else {
				g.ops.queueErrors.Add(1)
			}
			if errors.Is(err, store.ErrRecordTooLarge) {
				http.Error(w, "reduce batch size", 413)
				return
			}
			w.Header().Set("Retry-After", "1")
			http.Error(w, "queue unavailable", 503)
			return
		}
		g.ops.accepted.Add(int64(len(outputs)))
		w.WriteHeader(200)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.serveBounded(&g.ops.stream, slots, mux, w, r) })
}
