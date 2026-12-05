package gateway

import (
	"crypto/rand"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
)

func (g *Gateway) consoleZabbix(a config.API, token string, selection bool) (config.API, string, error) {
	a.URL = strings.TrimRight(strings.TrimSpace(a.URL), "/")
	var active config.API
	if source := g.source.Load(); source != nil && source.API != nil {
		active = *source.API
	}
	keepRaw := a.URL == normalizeConsoleURL(active.URL)
	if !keepRaw {
		for _, allowed := range g.Config.Console.ProbeURLs {
			if a.URL == normalizeConsoleURL(allowed) {
				keepRaw = true
				break
			}
		}
	}
	if !keepRaw {
		if parsed, err := url.Parse(a.URL); err == nil && !strings.HasSuffix(parsed.Path, ".php") {
			parsed.Path += "/api_jsonrpc.php"
			a.URL = parsed.String()
		}
	}
	a.TokenFile = strings.TrimSpace(a.TokenFile)
	if a.Interval == "" {
		a.Interval = "60s"
	}
	// Validate through the same API schema without requiring a host selection for browsing.
	check := a
	if !selection {
		check.Hosts = []string{"probe"}
	}
	if check.TokenFile == "" && token != "" {
		check.TokenFile = "new-token"
	}
	if err := check.Validate(); err != nil {
		return a, "", err
	}
	var err error
	if token != "" {
		token, err = config.ValidateAPIToken(token)
	} else {
		path, err := g.consoleTokenPath("zabbix", a.URL, a.TokenFile, active.URL, active.TokenFile)
		if err != nil {
			return a, "", err
		}
		token, err = config.ReadAPIToken(path)
		return a, token, err
	}
	return a, token, err
}
func (g *Gateway) saveConsoleZabbix(draft consoleDraft, a *config.API, token string) error {
	if a == nil {
		delete(draft.Document, "zabbix_api")
		return g.saveConsoleDraft(draft)
	}
	resolved, value, err := g.consoleZabbix(*a, token, true)
	if err != nil {
		return err
	}
	if token != "" {
		resolved.TokenFile = ".console-secrets/zabbix-" + assessment.Hash(resolved.URL) + "-" + rand.Text() + ".token"
		if err = consoleAtomic(filepath.Join(filepath.Dir(g.Config.Path), resolved.TokenFile), []byte(value), 0600); err != nil {
			return fmt.Errorf("无法保存 Zabbix API Token 文件")
		}
	}
	draft.Document["zabbix_api"] = map[string]any{"url": resolved.URL, "token_file": resolved.TokenFile, "hosts": resolved.Hosts, "interval": resolved.Interval, "sync_correlations": resolved.SyncCorrelations}
	return g.saveConsoleDraft(draft)
}

func (g *Gateway) consoleZabbixChanges(candidate *assessment.Candidate) []assessment.Change {
	current := g.source.Load()
	if current == nil || candidate.Local == nil || assessment.Hash(current.API) == assessment.Hash(candidate.Local.API) {
		return nil
	}
	fields := func(a *config.API) map[string]any {
		if a == nil {
			return map[string]any{"enabled": false}
		}
		return map[string]any{"enabled": true, "url": a.URL, "token_file": a.TokenFile, "hosts": a.Hosts, "interval": a.Interval, "sync_correlations": a.SyncCorrelations}
	}
	before, after := fields(current.API), fields(candidate.Local.API)
	change := assessment.Change{Kind: "service", Object: "zabbix_api", Action: "update"}
	for _, key := range []string{"enabled", "url", "token_file", "hosts", "interval", "sync_correlations"} {
		if assessment.Hash(before[key]) != assessment.Hash(after[key]) {
			change.Fields = append(change.Fields, assessment.FieldChange{Field: key, Before: before[key], After: after[key]})
		}
	}
	return []assessment.Change{change}
}
