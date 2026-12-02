package config

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func Fetch(ctx context.Context, c *Config, current ...*Snapshot) (*Config, error) {
	if c.API == nil {
		return c, nil
	}
	a := c.API
	token, err := ReadAPIToken(a.TokenFile)
	if err != nil {
		return nil, err
	}
	client, err := newAPIClient(ctx, *a, token)
	if err != nil {
		return nil, err
	}
	version := client.version
	call := func(method string, params, out any) error { return client.call(ctx, method, params, out) }
	type selectedHost struct {
		ID            string          `json:"hostid"`
		Name          string          `json:"host"`
		Status        string          `json:"status"`
		TLSConnect    string          `json:"tls_connect"`
		TLSAccept     string          `json:"tls_accept"`
		Issuer        string          `json:"tls_issuer"`
		Subject       string          `json:"tls_subject"`
		PSKIdentity   string          `json:"tls_psk_identity"`
		InventoryMode *string         `json:"inventory_mode"`
		Inventory     json.RawMessage `json:"inventory"`
		Templates     []struct {
			ID string `json:"templateid"`
		} `json:"parentTemplates"`
	}
	var hosts []selectedHost
	requested := map[string]bool{}
	unboundNames := map[string]bool{}
	bindings := map[string]string{}
	var unbound, bound []string
	scope := "api:" + digest([]byte(a.URL))[:16] + ":host:"
	for _, name := range a.Hosts {
		if requested[name] {
			return nil, fmt.Errorf("duplicate requested API host")
		}
		requested[name] = true
		id := ""
		if len(current) > 0 && current[0] != nil {
			for _, h := range current[0].Hosts {
				selector := h.APISelectionName
				if selector == "" {
					selector = h.Name
				}
				origin := h.APISourceID
				if origin == "" {
					origin = h.SourceID
				}
				if selector == name && strings.HasPrefix(origin, scope) {
					id = strings.TrimPrefix(origin, scope)
					break
				}
			}
		}
		if id != "" {
			if bindings[id] != "" {
				return nil, fmt.Errorf("API host selected twice")
			}
			bindings[id] = name
			bound = append(bound, id)
		} else {
			unbound = append(unbound, name)
			unboundNames[name] = true
		}
	}
	selectHosts := func(params map[string]any) error {
		// tls_psk_identity is write-only in the Zabbix host API.
		params["output"] = []string{"hostid", "host", "status", "inventory_mode", "tls_connect", "tls_accept", "tls_issuer", "tls_subject"}
		params["selectInventory"] = "extend"
		params["selectParentTemplates"] = []string{"templateid"}
		var values []selectedHost
		if err := call("host.get", params, &values); err != nil {
			return err
		}
		hosts = append(hosts, values...)
		return nil
	}
	if len(unbound) > 0 {
		if err := selectHosts(map[string]any{"filter": map[string]any{"host": unbound}}); err != nil {
			return nil, err
		}
	}
	if len(bound) > 0 {
		if err := selectHosts(map[string]any{"hostids": bound}); err != nil {
			return nil, err
		}
	}
	if len(hosts) != len(a.Hosts) {
		return nil, fmt.Errorf("incomplete host selection: requested %d, received %d; keeping previous configuration", len(a.Hosts), len(hosts))
	}
	received := map[string]bool{}
	selectedNames := map[string]bool{}
	for _, h := range hosts {
		selector := bindings[h.ID]
		if selector == "" && unboundNames[h.Name] {
			selector = h.Name
		}
		if selector == "" || received[selector] || h.ID == "" || selectedNames[h.Name] {
			return nil, fmt.Errorf("incomplete or unexpected API host selection; keeping previous configuration")
		}
		bindings[h.ID] = selector
		received[selector] = true
		selectedNames[h.Name] = true
	}
	ids, templates := []string{}, []string{}
	seen := map[string]bool{}
	addTemplate := func(id string) error {
		if !seen[id] {
			if len(templates) >= 10_000 {
				return fmt.Errorf("template graph limit exceeded")
			}
			seen[id] = true
			templates = append(templates, id)
		}
		return nil
	}
	for _, h := range hosts {
		ids = append(ids, h.ID)
		for _, t := range h.Templates {
			if err := addTemplate(t.ID); err != nil {
				return nil, err
			}
		}
	}
	templateIDs := map[string]string{}
	templatePosition := 0
	rounds := 0
	resolveTemplates := func() error {
		pos := templatePosition
		for pos < len(templates) {
			rounds++
			if rounds > 64 {
				return fmt.Errorf("template graph round limit exceeded")
			}
			batch := append([]string{}, templates[pos:]...)
			pos = len(templates)
			var parents []struct {
				ID        string `json:"templateid"`
				Name      string `json:"host"`
				Templates []struct {
					ID string `json:"templateid"`
				} `json:"parentTemplates"`
			}
			if e := call("template.get", map[string]any{"output": []string{"templateid", "host"}, "templateids": batch, "selectParentTemplates": []string{"templateid"}}, &parents); e != nil {
				return e
			}
			if len(parents) != len(batch) {
				return fmt.Errorf("incomplete template permissions")
			}
			expectedTemplates := map[string]bool{}
			for _, id := range batch {
				expectedTemplates[id] = true
			}
			for _, p := range parents {
				if !expectedTemplates[p.ID] {
					return fmt.Errorf("incomplete or unexpected template selection")
				}
				delete(expectedTemplates, p.ID)
			}
			for _, p := range parents {
				if p.Name != "" {
					templateIDs[p.Name] = p.ID
				}
				for _, t := range p.Templates {
					if err := addTemplate(t.ID); err != nil {
						return err
					}
				}
			}
		}
		templatePosition = pos
		return nil
	}
	if err := resolveTemplates(); err != nil {
		return nil, err
	}

	loadPrototypeTemplates := func(missing []string) error {
		if len(missing) > 10_000 {
			return fmt.Errorf("host prototype template graph limit exceeded")
		}
		var linked []struct {
			ID   string `json:"templateid"`
			Name string `json:"host"`
		}
		if err := call("template.get", map[string]any{"output": []string{"templateid", "host"}, "filter": map[string]any{"host": missing}}, &linked); err != nil {
			return err
		}
		if len(linked) != len(missing) {
			return fmt.Errorf("incomplete host prototype template permissions for %q", missing)
		}
		expected := map[string]bool{}
		for _, name := range missing {
			expected[name] = true
		}
		for _, link := range linked {
			if !expected[link.Name] || link.ID == "" {
				return fmt.Errorf("unexpected host prototype template selection")
			}
			delete(expected, link.Name)
			if err := addTemplate(link.ID); err != nil {
				return err
			}
		}
		return resolveTemplates()
	}

	hostIDs := map[string]string{}
	idToHost := map[string]string{}
	for _, h := range hosts {
		hostIDs[h.Name] = h.ID
		idToHost[h.ID] = h.Name
	}
	var base *Config
	for round := 0; ; round++ {
		if round >= 64 {
			return nil, fmt.Errorf("host prototype template graph limit exceeded")
		}
		var exported string
		if err := call("configuration.export", map[string]any{"format": "json", "options": map[string]any{"hosts": ids, "templates": templates}}, &exported); err != nil {
			return nil, err
		}
		document, err := decodeExport([]byte(exported))
		if err != nil {
			return nil, err
		}
		if missing := prototypeTemplateNames(document); len(missing) > 0 {
			if err := loadPrototypeTemplates(missing); err != nil {
				return nil, err
			}
			continue
		}
		base = &Config{}
		if err := base.importExport(document, Source{Format: "json", Kind: "api", Name: "zabbix_api", Version: version}); err != nil {
			return nil, err
		}
		for i := range base.Hosts {
			base.Hosts[i].SourceID = scope + hostIDs[base.Hosts[i].Name]
			base.Hosts[i].APISourceID = base.Hosts[i].SourceID
			base.Hosts[i].APISelectionName = bindings[hostIDs[base.Hosts[i].Name]]
		}
		for i := range base.Templates {
			if id := templateIDs[base.Templates[i].Name]; id != "" {
				base.Templates[i].SourceID = id
				if base.Templates[i].Meta == nil {
					base.Templates[i].Meta = &Metadata{Fields: map[string][]Location{}}
				}
				base.Templates[i].Meta.Fields["source_id"] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "template.get.templateid"}}
			}
		}

		effective := make([]Host, len(base.Hosts))
		pass := newConfigPass(ctx, base)
		for i, h := range base.Hosts {
			effective[i], err = pass.expandHost(h)
			if err != nil {
				return nil, err
			}
		}
		if err := bindAPIItemIDs(ctx, base, client, hostIDs, effective, a.URL); err != nil {
			return nil, err
		}
		if err := bindAPITriggers(ctx, base, client, hostIDs, idToHost, effective, a.URL); err != nil {
			return nil, err
		}
		if err := bindAPIPrototypeIDs(ctx, base, client, hostIDs, idToHost, effective, a.URL); err != nil {
			return nil, err
		}
		if missing := missingAPIPrototypeTemplates(base); len(missing) > 0 {
			if err := loadPrototypeTemplates(missing); err != nil {
				return nil, err
			}
			continue
		}
		break
	}

	if len(base.Hosts) != len(requested) {
		return nil, fmt.Errorf("incomplete host export; keeping previous configuration")
	}
	exportedNames := map[string]bool{}
	for _, h := range base.Hosts {
		if !selectedNames[h.Name] || exportedNames[h.Name] {
			return nil, fmt.Errorf("unexpected host in export; keeping previous configuration")
		}
		exportedNames[h.Name] = true
	}
	for i := range base.Hosts {
		for _, h := range hosts {
			if h.Name == base.Hosts[i].Name {
				enabled := h.Status == "0"
				base.Hosts[i].Enabled = &enabled
				if base.Hosts[i].Meta == nil {
					base.Hosts[i].Meta = &Metadata{Fields: map[string][]Location{}}
				}
				base.Hosts[i].Meta.Fields["enabled"] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get.status"}}
				target := &base.Hosts[i]
				for _, entry := range []struct {
					field, value string
					dest         *string
				}{{"tls_issuer", h.Issuer, &target.Issuer}, {"tls_subject", h.Subject, &target.Subject}, {"tls_psk_identity", h.PSKIdentity, &target.PSKIdentity}} {
					if entry.value != "" {
						*entry.dest = entry.value
						name := map[string]string{"tls_issuer": "issuer", "tls_subject": "subject", "tls_psk_identity": "psk_identity"}[entry.field]
						target.Meta.Fields[name] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get." + entry.field}}
					}
				}
				if h.TLSConnect != "" {
					mode, err := apiTLSConnect(h.TLSConnect)
					if err != nil {
						return nil, err
					}
					target.TLSConnect = mode
					target.Meta.Fields["tls_connect"] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get.tls_connect"}}
				}
				if h.TLSAccept != "" {
					modes, err := apiTLSAccept(h.TLSAccept)
					if err != nil {
						return nil, err
					}
					target.TLSAccept = modes
					target.Meta.Fields["tls_accept"] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get.tls_accept"}}
				}

				if h.InventoryMode != nil {
					base.Hosts[i].InventoryMode = *h.InventoryMode
					base.Hosts[i].Meta.Fields["inventory_mode"] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get.inventory_mode"}}
				}
				if len(h.Inventory) > 0 && string(h.Inventory) != "null" {
					inventory := map[string]string{}
					if string(h.Inventory) != "[]" {
						if err := json.Unmarshal(h.Inventory, &inventory); err != nil {
							var empty []any
							if json.Unmarshal(h.Inventory, &empty) != nil || len(empty) != 0 {
								return nil, fmt.Errorf("host %s: invalid API inventory: %w", h.Name, err)
							}
						}
					}
					delete(inventory, "hostid")
					delete(inventory, "inventory_mode")
					base.Hosts[i].Inventory = inventory
					base.Hosts[i].Meta.Fields["inventory"] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get.inventory"}}
					for key := range inventory {
						base.Hosts[i].Meta.Fields["inventory."+key] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "host.get.inventory." + key}}
					}
				}
			}
		}
	}
	var macros []struct {
		Macro string `json:"macro"`
		Value string `json:"value"`
		Type  string `json:"type"`
	}
	if e := call("usermacro.get", map[string]any{"globalmacro": true, "output": "extend"}, &macros); e != nil {
		return nil, e
	}
	base.Macros = map[string]string{}
	base.Meta = &Metadata{Fields: map[string][]Location{}}
	for _, m := range macros {
		base.Macros[m.Macro] = importedMacro(m.Type, m.Value)
		base.Meta.Fields["macros."+m.Macro] = []Location{{Source: Source{Kind: "api", Name: "zabbix_api", Version: version}, Path: "global_macros." + m.Macro}}
	}

	var regexps []struct {
		Name        string `json:"name"`
		Expressions []struct {
			Expression    string `json:"expression"`
			Type          string `json:"expression_type"`
			Delimiter     string `json:"exp_delimiter"`
			CaseSensitive string `json:"case_sensitive"`
		} `json:"expressions"`
	}
	if err := call("regexp.get", map[string]any{"output": []string{"name"}, "selectExpressions": "extend"}, &regexps); err != nil {
		return nil, err
	}
	base.RegularExpressions = map[string][]RegularExpression{}
	for _, group := range regexps {
		if _, exists := base.RegularExpressions[group.Name]; exists {
			return nil, fmt.Errorf("duplicate global regular expression %s", group.Name)
		}
		for _, expression := range group.Expressions {
			kind, err := strconv.Atoi(expression.Type)
			if err != nil || (expression.CaseSensitive != "0" && expression.CaseSensitive != "1") {
				return nil, fmt.Errorf("invalid global regular expression %s", group.Name)
			}
			sensitive := expression.CaseSensitive == "1"
			base.RegularExpressions[group.Name] = append(base.RegularExpressions[group.Name], RegularExpression{Expression: expression.Expression, Type: kind, Delimiter: expression.Delimiter, CaseSensitive: &sensitive})
		}
	}
	if a.SyncCorrelations {
		if err := fetchCorrelations(base, call, version); err != nil {
			return nil, err
		}
	}
	return Merge(base, c), nil
}
