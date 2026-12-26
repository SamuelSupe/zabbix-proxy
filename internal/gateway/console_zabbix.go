package gateway

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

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

func (g *Gateway) trustedForwardPSKFiles(ctx context.Context) map[string]bool {
	trusted := map[string]bool{}
	baseDir := filepath.Dir(g.Config.Path)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		trusted[filepath.Clean(p)] = true
	}
	if source, err := config.ReadSourceFile(g.Config.Path); err == nil {
		var doc struct {
			ZabbixForward *config.ZabbixForward `yaml:"zabbix_forward"`
		}
		if yaml.Unmarshal(source, &doc) == nil && doc.ZabbixForward != nil {
			add(doc.ZabbixForward.PSKFile)
		}
	}
	if current, err := g.baseline(ctx); err == nil && current != nil && current.ZabbixForward != nil {
		add(current.ZabbixForward.PSKFile)
	}
	return trusted
}

func (g *Gateway) activeForwardAddress() string {
	if g.forwarder != nil {
		if active := g.forwarder.Configuration(); active != nil && strings.TrimSpace(active.Address) != "" {
			return active.Address
		}
	}
	if source := g.source.Load(); source != nil && source.ZabbixForward != nil && strings.TrimSpace(source.ZabbixForward.Address) != "" {
		return source.ZabbixForward.Address
	}
	return ""
}

func (g *Gateway) consoleZabbixForward(ctx context.Context, f config.ZabbixForward, forProbe bool) (config.ZabbixForward, error) {
	f.Normalize()
	if len(f.Hosts) > 0 {
		cleaned := make([]string, 0, len(f.Hosts))
		seen := make(map[string]bool, len(f.Hosts))
		for _, host := range f.Hosts {
			host = strings.TrimSpace(host)
			if host == "" || seen[host] {
				continue
			}
			seen[host] = true
			cleaned = append(cleaned, host)
		}
		slices.Sort(cleaned)
		f.Hosts = cleaned
	} else {
		f.Hosts = nil
	}
	if f.PSKFile != "" {
		resolved := f.PSKFile
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(filepath.Dir(g.Config.Path), resolved)
		}
		resolved = filepath.Clean(resolved)
		if !g.trustedForwardPSKFiles(ctx)[resolved] {
			return f, fmt.Errorf("PSK 凭据文件路径必须来自服务端已有配置")
		}
		if forProbe {
			f.PSKFile = resolved
		}
	}
	check := f
	if forProbe {
		check.Enabled = true
	}
	if err := check.Validate(g.Config.TLS); err != nil {
		return f, err
	}
	if forProbe || f.Enabled || f.Address != "" {
		if err := g.allowConsoleForwardProbe(f.Address, g.activeForwardAddress()); err != nil {
			return f, err
		}
	}
	return f, nil
}

func (g *Gateway) applyConsoleZabbixForward(ctx context.Context, draft consoleDraft, f *config.ZabbixForward) error {
	if f == nil || (!f.Enabled && strings.TrimSpace(f.Address) == "" && strings.TrimSpace(f.PSKIdentity) == "" && strings.TrimSpace(f.PSKFile) == "" && len(f.Hosts) == 0) {
		delete(draft.Document, "zabbix_forward")
		return nil
	}
	resolved, err := g.consoleZabbixForward(ctx, *f, false)
	if err != nil {
		return err
	}
	entry := map[string]any{
		"enabled":           resolved.Enabled,
		"address":           resolved.Address,
		"timeout":           resolved.Timeout,
		"max_queue":         resolved.MaxQueue,
		"batch":             resolved.Batch,
		"workers":           resolved.Workers,
		"forward_heartbeat": config.Active(resolved.ForwardHeartbeat),
		"tls_mode":          resolved.TLSMode,
	}
	if resolved.PSKIdentity != "" {
		entry["psk_identity"] = resolved.PSKIdentity
	}
	if resolved.PSKFile != "" {
		entry["psk_file"] = resolved.PSKFile
	}
	if len(resolved.Hosts) > 0 {
		entry["hosts"] = resolved.Hosts
	}
	draft.Document["zabbix_forward"] = entry
	return nil
}

func (g *Gateway) saveConsoleZabbixSettings(ctx context.Context, draft consoleDraft, updateAPI bool, a *config.API, token string, updateForward bool, f *config.ZabbixForward) error {
	if updateAPI {
		if a == nil {
			delete(draft.Document, "zabbix_api")
		} else {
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
		}
	}
	if updateForward {
		if err := g.applyConsoleZabbixForward(ctx, draft, f); err != nil {
			return err
		}
	}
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
