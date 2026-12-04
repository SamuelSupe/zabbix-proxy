package config

import (
	"context"
	"fmt"
)

func fetchCorrelations(ctx context.Context, base *Config, client *apiClient) error {
	var rows []struct {
		ID          string                 `json:"correlationid"`
		Name        string                 `json:"name"`
		Description string                 `json:"description"`
		Status      string                 `json:"status"`
		Filter      CorrelationFilter      `json:"filter"`
		Operations  []CorrelationOperation `json:"operations"`
	}
	if err := client.call(ctx, "correlation.get", map[string]any{"output": "extend", "selectFilter": "extend", "selectOperations": "extend", "limit": 1001}, &rows); err != nil {
		return err
	}
	if len(rows) > 1000 {
		return fmt.Errorf("incomplete correlation selection: limit exceeded")
	}
	groupIDs := map[string]bool{}
	var ids []string
	for _, r := range rows {
		for _, c := range r.Filter.Conditions {
			if c.Type == "2" && !groupIDs[c.GroupID] {
				groupIDs[c.GroupID] = true
				ids = append(ids, c.GroupID)
			}
		}
	}
	names := map[string]string{}
	if len(ids) > 0 {
		var groups []struct {
			ID   string `json:"groupid"`
			Name string `json:"name"`
		}
		if err := getAPI(ctx, client, "hostgroup.get", map[string]any{"output": []string{"groupid", "name"}, "groupids": ids}, &groups); err != nil {
			return err
		}
		for _, g := range groups {
			if !groupIDs[g.ID] || names[g.ID] != "" || g.Name == "" {
				return fmt.Errorf("unexpected correlation host group selection")
			}
			names[g.ID] = g.Name
		}
		if len(names) != len(ids) {
			return fmt.Errorf("incomplete correlation host group permissions")
		}
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.ID == "" || seen[r.ID] {
			return fmt.Errorf("invalid or repeated correlation ID")
		}
		seen[r.ID] = true
		for i := range r.Filter.Conditions {
			c := &r.Filter.Conditions[i]
			if c.Type == "2" {
				c.Group = names[c.GroupID]
			}
		}
		rule := Correlation{SourceID: r.ID, Name: r.Name, Description: r.Description, Status: r.Status, Filter: r.Filter, Operations: r.Operations, Meta: &Metadata{Fields: map[string][]Location{}}}
		for _, f := range []string{"name", "source_id", "description", "status", "filter", "operations"} {
			rule.Meta.Fields[f] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: client.version}, Path: "correlation.get." + r.ID + "." + f}}
		}
		base.Correlations = append(base.Correlations, rule)
	}
	return nil
}
