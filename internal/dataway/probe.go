package dataway

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
)

type ProbeResult struct {
	Category string `json:"category"`
	Accepted bool   `json:"accepted"`
	Status   int    `json:"status"`
	Error    string `json:"error,omitempty"`
}

// Probe writes one explicitly identified test point to each write API. It does
// not modify the active destination, retry production data or inspect downstream storage.
func (s *Sender) Probe(ctx context.Context, c config.Dataway, token string) ([]ProbeResult, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	var err error
	if token == "" {
		token, err = ReadToken(c.TokenFile)
	} else {
		token, err = ValidateToken(token)
	}
	if err != nil {
		return nil, err
	}
	if s.Store == nil {
		defer s.CloseIdleConnections()
	}
	id := rand.Text()
	results := make([]ProbeResult, 0, 4)
	for _, category := range []string{"metric", "logging", "keyevent", "object"} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		kvs := point.NewTags(map[string]string{"service": "zabbix_proxy_console", "test_id": id})
		if category == "metric" {
			kvs = kvs.Add("value_float", float64(1))
		} else if category == "object" {
			kvs = kvs.AddTag("name", "console-test-"+id).AddTag("host", "zabbix_proxy_console").Add("message", `{"host":{"meta":{"host_name":"zabbix_proxy_console"}}}`)
		} else if category == "logging" {
			kvs = kvs.Add("message", "Zabbix Proxy console connection test")
		} else {
			kvs = kvs.AddTag("df_source", "zabbix").AddTag("df_status", "info").AddTag("df_sub_status", "info").AddTag("df_event_id", id).
				Add("df_title", "DataWay connection test").Add("df_message", "Zabbix Proxy console connection test")
		}
		encoder := point.GetEncoder(point.WithEncEncoding(point.Protobuf))
		opts := []point.Option{point.WithTimestamp(time.Now().UnixNano())}
		if category == "object" {
			opts = append(point.DefaultObjectOptions(), opts...)
		}
		parts, encodeErr := encoder.Encode([]*point.Point{point.NewPoint("zabbix_proxy_connection_test", kvs, opts...)})
		point.PutEncoder(encoder)
		if encodeErr != nil {
			return nil, encodeErr
		}
		var payload []byte
		for _, part := range parts {
			payload = append(payload, part...)
		}
		test, cancel := context.WithTimeout(ctx, 10*time.Second)
		status, _, sendErr := s.send(test, c, token, category, payload)
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result := ProbeResult{Category: category, Accepted: sendErr == nil, Status: status}
		if sendErr != nil {
			result.Error = sendErr.Error()
		}
		results = append(results, result)
	}
	return results, nil
}
