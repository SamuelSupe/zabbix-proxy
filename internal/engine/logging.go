package engine

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/GuanceCloud/cliutils/point"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func logDestination(h *config.Host, it config.Item) (source, service string, err error) {
	choose := func(name, explicit, fallback string) (string, error) {
		value := explicit
		if value == "" {
			for _, tags := range []config.Tags{it.Tags, h.Tags} {
				if len(tags[name]) > 1 {
					return "", fmt.Errorf("log %s tag must have one value; set %s explicitly", name, name)
				}
				if len(tags[name]) == 1 {
					value = tags[name][0]
					break
				}
			}
		}
		if value == "" {
			value = fallback
		}
		if strings.TrimSpace(value) == "" || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return "", fmt.Errorf("invalid log %s", name)
		}
		return value, nil
	}
	fallback := it.Measurement
	if fallback == "" {
		fallback = "zabbix_agent"
	}
	source, err = choose("source", it.Source, fallback)
	if err != nil {
		return "", "", err
	}
	service, err = choose("service", it.Service, source)
	return source, service, err
}

func logSample(in *store.Input, h *config.Host, it config.Item, value string) (store.Output, error) {
	source, service, err := logDestination(h, it)
	if err != nil {
		return store.Output{}, err
	}
	values := config.MergeTags(h.Tags, it.Tags).PointTags()
	// Guance derives source from the point name; a separate tag can conflict with it.
	delete(values, "source")
	// User tags must not replace the message or fabricate absent log metadata.
	for _, field := range []string{"message", "zabbix_severity", "zabbix_log_source", "zabbix_logeventid", "zabbix_log_timestamp", "zabbix_log_offset", "zabbix_log_mtime"} {
		delete(values, field)
	}
	values["service"], values["host"], values["item_key"] = service, h.Name, it.Key
	kvs := point.NewTags(values).Add("message", value).Add("zabbix_severity", int64(in.Value.Severity))
	if in.Value.Source != "" {
		kvs = kvs.Add("zabbix_log_source", in.Value.Source)
	}
	if in.Value.EventID != 0 {
		kvs = kvs.Add("zabbix_logeventid", in.Value.EventID)
	}
	if in.Value.Timestamp != 0 {
		kvs = kvs.Add("zabbix_log_timestamp", in.Value.Timestamp)
	}
	if in.Value.LastLogSize != nil {
		kvs = kvs.Add("zabbix_log_offset", *in.Value.LastLogSize)
	}
	if in.Value.Mtime != nil {
		kvs = kvs.Add("zabbix_log_mtime", *in.Value.Mtime)
	}
	return encode("logging", source, kvs, in.Value.Clock*1e9+in.Value.NS)
}
