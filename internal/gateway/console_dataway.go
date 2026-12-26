package gateway

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
)

func normalizeConsoleURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func (g *Gateway) allowConsoleProbe(destination, active string) error {
	dest := normalizeConsoleURL(destination)
	if dest == normalizeConsoleURL(active) {
		return nil
	}
	for _, allowed := range g.Config.Console.ProbeURLs {
		if dest == normalizeConsoleURL(allowed) {
			return nil
		}
	}
	return fmt.Errorf("该探测地址未在服务端 console.probe_urls 中授权")
}

func normalizeForwardProbeTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 6 && strings.EqualFold(s[:6], "tcp://") {
		s = s[6:]
	} else if strings.Contains(s, "://") {
		return ""
	}
	s = strings.TrimRight(s, "/")
	host, port, err := net.SplitHostPort(s)
	if err != nil || strings.TrimSpace(host) == "" || port == "" {
		return ""
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().WithZone("").String()
	} else {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	return net.JoinHostPort(host, port)
}

func (g *Gateway) allowConsoleForwardProbe(address, active string) error {
	dest := normalizeForwardProbeTarget(address)
	if dest == "" {
		return fmt.Errorf("请填写 Zabbix Server 地址")
	}
	if active != "" && dest == normalizeForwardProbeTarget(active) {
		return nil
	}
	for _, allowed := range g.Config.Console.ProbeURLs {
		if got := normalizeForwardProbeTarget(allowed); got != "" && dest == got {
			return nil
		}
	}
	return fmt.Errorf("该探测地址未在服务端 console.probe_urls 中授权")
}

func (g *Gateway) consoleTokenPath(kind, destination, path, activeURL, activePath string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("请提供新 Token")
	}
	destination = normalizeConsoleURL(destination)
	activeURL = normalizeConsoleURL(activeURL)
	resolve := func(path string) string {
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(g.Config.Path), path)
		}
		return filepath.Clean(path)
	}
	path = resolve(path)
	if destination == activeURL && activePath != "" && path == resolve(activePath) {
		return path, nil
	}
	dir := filepath.Join(filepath.Dir(g.Config.Path), ".console-secrets")
	prefix := kind + "-" + assessment.Hash(destination) + "-"
	if filepath.Dir(path) == filepath.Clean(dir) && strings.HasPrefix(filepath.Base(path), prefix) && strings.HasSuffix(path, ".token") {
		return path, nil
	}
	return "", fmt.Errorf("Token 文件必须属于该服务和目标地址，请提供新 Token")
}

func (g *Gateway) consoleDestination(c config.Dataway, token string) (config.Dataway, string, error) {
	c.URL = strings.TrimRight(strings.TrimSpace(c.URL), "/")
	c.TokenFile = strings.TrimSpace(c.TokenFile)
	if c.Batch == 0 {
		c.Batch = 500
	}
	if err := c.Validate(); err != nil {
		return c, "", err
	}
	if c.Disabled && token == "" {
		return c, "", nil
	}
	var err error
	if token != "" {
		token, err = dataway.ValidateToken(token)
	} else {
		active := g.sender.Configuration()
		path, err := g.consoleTokenPath("dataway", c.URL, c.TokenFile, active.URL, active.TokenFile)
		if err != nil {
			return c, "", err
		}
		token, err = dataway.ReadToken(path)
		return c, token, err
	}
	return c, token, err
}

func (g *Gateway) saveConsoleDataway(draft consoleDraft, c config.Dataway, token string) error {
	// The legacy endpoint only edits Dataway. Older consoles omit the other targets.
	encoded, err := yaml.Marshal(draft.Document["dataway"])
	if err != nil {
		return err
	}
	var previous config.Dataway
	if err = yaml.Unmarshal(encoded, &previous); err != nil {
		return err
	}
	c.Disabled, c.Prometheus, c.ZabbixServer = previous.Disabled, previous.Prometheus, previous.ZabbixServer
	if err := g.setTargets(draft, c, token, ""); err != nil {
		return err
	}
	return g.saveConsoleDraft(draft)
}

func (g *Gateway) writeTargetToken(kind, url, token string) (string, error) {
	value, err := dataway.ValidateToken(token)
	if err != nil {
		return "", err
	}
	path := ".console-secrets/" + kind + "-" + assessment.Hash(normalizeConsoleURL(url)) + "-" + rand.Text() + ".token"
	return path, consoleAtomic(filepath.Join(filepath.Dir(g.Config.Path), path), []byte(value), 0600)
}

func (g *Gateway) setTargets(draft consoleDraft, c config.Dataway, token, promToken string) error {
	resolved, _, err := g.consoleDestination(c, token)
	if err != nil {
		return err
	}
	if token != "" {
		resolved.TokenFile, err = g.writeTargetToken("dataway", resolved.URL, token)
		if err != nil {
			return err
		}
	}
	if promToken != "" {
		resolved.Prometheus.TokenFile, err = g.writeTargetToken("prometheus", resolved.Prometheus.URL, promToken)
		if err != nil {
			return err
		}
	}
	b, err := yaml.Marshal(resolved)
	if err != nil {
		return err
	}
	var value map[string]any
	if err = yaml.Unmarshal(b, &value); err != nil {
		return err
	}
	draft.Document["dataway"] = value
	return nil
}

// Publish only the destination section. Keep unrelated console draft edits staged.
func (g *Gateway) applyTargets(ctx context.Context, draft consoleDraft, c config.Dataway, token, promToken string, confirm bool) error {
	if draft.Conflict {
		return fmt.Errorf("配置文件已更新，请先合并草稿")
	}
	source, err := config.ReadSourceFile(g.Config.Path)
	if err != nil {
		return err
	}
	next := consoleDraft{BaseDigest: assessment.Hash(string(source))}
	if next.BaseDigest != draft.BaseDigest {
		return fmt.Errorf("配置已变化，请刷新")
	}
	if err = yaml.Unmarshal(source, &next.Document); err != nil {
		return err
	}
	if err = g.setTargets(next, c, token, promToken); err != nil {
		return err
	}
	preview, _, err := g.consolePreview(ctx, next)
	if err != nil {
		return err
	}
	if !preview.NoChanges {
		if _, err = g.publishConsole(ctx, next, preview.PlanHash, confirm); err != nil {
			return err
		}
	}
	g.consoleMu.Lock()
	defer g.consoleMu.Unlock()
	pending, err := g.consoleDraft()
	if err != nil {
		return err
	}
	if !pending.Saved || pending.BaseDigest != draft.BaseDigest {
		return nil
	}
	// Leave concurrent edits to the same section intact for explicit reconciliation.
	if assessment.Hash(pending.Document["dataway"]) != assessment.Hash(draft.Document["dataway"]) {
		return nil
	}
	source, err = config.ReadSourceFile(g.Config.Path)
	if err != nil {
		return err
	}
	var active map[string]any
	if err = yaml.Unmarshal(source, &active); err != nil {
		return err
	}
	if assessment.Hash(active) != assessment.Hash(next.Document) {
		return nil
	}
	pending.Document["dataway"] = active["dataway"]
	pending.BaseDigest = assessment.Hash(string(source))
	return g.saveConsoleDraft(pending)
}
