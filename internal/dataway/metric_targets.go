package dataway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

type numericSample struct {
	measurement, field string
	tags               map[string]string
	at                 time.Time
	value              float64
}

func numericSamples(payload []byte) ([]numericSample, error) {
	decoder := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
	defer point.PutDecoder(decoder)
	points, err := decoder.Decode(payload)
	if err != nil {
		return nil, err
	}
	var result []numericSample
	for _, p := range points {
		tags := p.MapTags()
		for _, f := range p.PBPoint().Fields {
			if f.IsTag {
				continue
			}
			s := numericSample{measurement: p.Name(), field: f.Key, tags: tags, at: p.Time()}
			switch v := f.Val.(type) {
			case *point.Field_F:
				s.value = v.F
			case *point.Field_I:
				s.value = float64(v.I)
			case *point.Field_U:
				s.value = float64(v.U)
			default:
				continue
			}
			result = append(result, s)
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("batch contains no numeric samples")
	}
	return result, nil
}

func (s *Sender) sendMetrics(ctx context.Context, c config.Dataway, category string, payload []byte) (int, time.Duration, error) {
	if category == "zabbix_server" {
		var values []wire.SenderValue
		var needsKey bool
		dec := json.NewDecoder(bytes.NewReader(payload))
		for {
			var v wire.SenderValue
			err := dec.Decode(&v)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil || v.Host == "" || (v.Key == "" && v.SourceItemID == 0) {
				return 422, 0, fmt.Errorf("Zabbix queue record has no recoverable raw sample; resubmit source observation")
			}
			needsKey = needsKey || v.Key == ""
			values = append(values, v)
		}
		if len(values) == 0 {
			return 422, 0, fmt.Errorf("empty Zabbix sender batch")
		}
		if needsKey {
			if err := s.Store.ResolveStreamKeys(ctx, values); err != nil {
				if errors.Is(err, store.ErrMissingStreamKey) {
					return 422, 0, err
				}
				return 0, 0, err
			}
		}
		code, err := sendZabbix(ctx, c.ZabbixServer.Address, values)
		return code, 0, err
	}
	samples, err := numericSamples(payload)
	if err != nil {
		return 422, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Prometheus.URL, bytes.NewReader(remoteWrite(samples)))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "snappy")
	req.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")
	req.Header.Set("User-Agent", "zabbix-proxy")
	var token string
	if c.Prometheus.TokenFile != "" {
		token, err = ReadToken(c.Prometheus.TokenFile)
		if err != nil {
			return 0, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := s.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		return 0, 0, fmt.Errorf("Prometheus remote write transport failure: %s", sanitizeTransportError(err, token))
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode/100 != 2 {
		return res.StatusCode, retryAfter(res.Header.Get("Retry-After"), time.Now()), fmt.Errorf("Prometheus remote write: HTTP %d", res.StatusCode)
	}
	return res.StatusCode, 0, nil
}

var invalidPromChar = regexp.MustCompile("[^a-zA-Z0-9_]")
var validLabel = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]*$")

func sampleName(s numericSample) string {
	if strings.HasPrefix(s.field, s.measurement+".") {
		return s.field
	}
	return s.measurement + "." + s.field
}

// Encode WriteRequest v1. Identical label sets form one ordered time series.
func pbBytes(b []byte, n protowire.Number, v []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(b, n, protowire.BytesType), v)
}
func remoteWrite(samples []numericSample) []byte {
	series := make(map[string][]numericSample)
	for _, s := range samples {
		name := invalidPromChar.ReplaceAllString(sampleName(s), "_")
		if name == "" || name[0] >= '0' && name[0] <= '9' {
			name = "_" + name
		}
		labels := map[string]string{"__name__": name, "zbx_field": s.field, "zbx_measurement": s.measurement}
		for k, v := range s.tags {
			if k == "" || v == "" {
				continue
			}
			if !validLabel.MatchString(k) || strings.HasPrefix(k, "__") || strings.HasPrefix(k, "zbx_") {
				k = "zbx_tag_" + hex.EncodeToString([]byte(k))
			}
			labels[k] = v
		}
		names := make([]string, 0, len(labels))
		for k := range labels {
			names = append(names, k)
		}
		sort.Strings(names)
		var labelsWire []byte
		for _, k := range names {
			label := pbBytes(nil, 1, []byte(k))
			labelsWire = pbBytes(labelsWire, 1, pbBytes(label, 2, []byte(labels[k])))
		}
		key := string(labelsWire)
		series[key] = append(series[key], s)
	}
	var request []byte
	for labels, group := range series {
		sort.SliceStable(group, func(i, j int) bool { return group[i].at.Before(group[j].at) })
		ts := []byte(labels)
		for _, s := range group {
			data := protowire.AppendFixed64(protowire.AppendTag(nil, 1, protowire.Fixed64Type), math.Float64bits(s.value))
			data = protowire.AppendVarint(protowire.AppendTag(data, 2, protowire.VarintType), uint64(s.at.UnixMilli()))
			ts = pbBytes(ts, 2, data)
		}
		request = pbBytes(request, 1, ts)
	}
	return snappy.Encode(nil, request)
}

func sendZabbix(ctx context.Context, address string, data []wire.SenderValue) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return 0, err
	}
	if err = wire.JSON(conn, map[string]any{"request": "sender data", "data": data, "clock": time.Now().Unix()}); err != nil {
		return 0, err
	}
	body, err := wire.Read(conn, 1<<20)
	if err != nil {
		return 0, err
	}
	var reply struct{ Response, Info string }
	if err = json.Unmarshal(body, &reply); err != nil {
		return 0, err
	}
	var processed, failed, total int
	n, _ := fmt.Sscanf(reply.Info, "processed: %d; failed: %d; total: %d", &processed, &failed, &total)
	if reply.Response != "success" || n != 3 || total != len(data) || processed+failed != total {
		return 0, fmt.Errorf("Zabbix Server did not confirm the batch")
	}
	if failed != 0 {
		return 422, fmt.Errorf("Zabbix Server rejected %d of %d values; check trapper host and item key", failed, total)
	}
	return 200, nil
}
