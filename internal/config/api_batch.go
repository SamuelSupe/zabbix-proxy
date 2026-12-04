package config

import (
	"context"
	"fmt"
	"maps"
	"reflect"
)

const apiGetBatchSize = 256
const apiExportBatchSize = 128

// Join disjoint selector batches in request order. Cross-host triggers can
// occur in several batches, so their caller supplies a result identity.
func getAPI[T any](ctx context.Context, client *apiClient, method string, params map[string]any, out *[]T, identity ...func(T) string) error {
	filter, _ := params["filter"].(map[string]any)
	key := "host"
	ids, _ := filter[key].([]string)
	for _, name := range []string{"hostids", "templateids", "discoveryids", "triggerids", "groupids"} {
		if values, ok := params[name].([]string); ok && len(values) > apiGetBatchSize {
			key, ids = name, values
			break
		}
	}
	if len(ids) <= apiGetBatchSize {
		return client.call(ctx, method, params, out)
	}
	query := maps.Clone(params)
	if key == "host" {
		filter = maps.Clone(filter)
		query["filter"] = filter
	}
	var result []T
	prior := map[string]T{}
	for start := 0; start < len(ids); start += apiGetBatchSize {
		batch := ids[start:min(start+apiGetBatchSize, len(ids))]
		if key == "host" {
			filter[key] = batch
		} else {
			query[key] = batch
		}
		var rows []T
		if err := client.call(ctx, method, query, &rows); err != nil {
			return err
		}
		if len(identity) != 0 {
			for _, row := range rows {
				id := identity[0](row)
				if old, exists := prior[id]; id != "" && exists {
					if !reflect.DeepEqual(old, row) {
						return fmt.Errorf("inconsistent Zabbix API %s result across batches", method)
					}
					continue
				}
				result = append(result, row)
			}
			for _, row := range rows {
				prior[identity[0](row)] = row
			}
		} else {
			result = append(result, rows...)
		}
	}
	*out = result
	return nil
}

func exportAPI(ctx context.Context, client *apiClient, hosts, templates []string) (export, error) {
	fetch := func(h, t []string) (export, error) {
		params := map[string]any{"format": "json", "options": map[string]any{"hosts": h, "templates": t}}
		var body string
		if err := client.call(ctx, "configuration.export", params, &body); err != nil {
			return export{}, err
		}
		return decodeExport([]byte(body))
	}
	if len(hosts) <= apiExportBatchSize && len(templates) <= apiExportBatchSize {
		return fetch(hosts, templates)
	}
	var out export
	// An expression spanning two batches can be exported by both.
	type triggerKey struct{ uuid, ref string }
	seen := map[triggerKey]exportTrigger{}
	for len(hosts)+len(templates) > 0 {
		nh, nt := min(len(hosts), apiExportBatchSize), min(len(templates), apiExportBatchSize)
		part, err := fetch(hosts[:nh], templates[:nt])
		if err != nil {
			return export{}, err
		}
		hosts, templates = hosts[nh:], templates[nt:]
		if out.Version == "" {
			out.Version = part.Version
		}
		if out.Version != part.Version {
			return export{}, fmt.Errorf("inconsistent Zabbix export versions across batches")
		}
		out.Hosts = append(out.Hosts, part.Hosts...)
		out.Templates = append(out.Templates, part.Templates...)
		identity := func(t exportTrigger) triggerKey {
			return triggerKey{t.UUID, triggerReference(t.Name, t.Expression, t.Recovery)}
		}
		for _, t := range part.Triggers {
			if old, ok := seen[identity(t)]; ok {
				old.Meta, t.Meta = nil, nil
				if !reflect.DeepEqual(old, t) {
					return export{}, fmt.Errorf("inconsistent trigger definition across Zabbix export batches")
				}
			} else {
				out.Triggers = append(out.Triggers, t)
			}
		}
		for _, t := range part.Triggers {
			seen[identity(t)] = t
		}
	}
	return out, nil
}
