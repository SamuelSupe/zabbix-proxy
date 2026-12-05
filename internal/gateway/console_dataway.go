package gateway

import (
	"crypto/rand"
	"fmt"
	"path/filepath"
	"strings"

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
	resolved, value, err := g.consoleDestination(c, token)
	if err != nil {
		return err
	}
	if token != "" {
		// New credentials get their own file so saving a draft cannot rotate the
		// active token, and release rollback can still refer to the previous file.
		resolved.TokenFile = ".console-secrets/dataway-" + assessment.Hash(resolved.URL) + "-" + rand.Text() + ".token"
		if err = consoleAtomic(filepath.Join(filepath.Dir(g.Config.Path), resolved.TokenFile), []byte(value), 0600); err != nil {
			return fmt.Errorf("无法保存 DataWay Token 文件: %w", err)
		}
	}
	draft.Document["dataway"] = map[string]any{"url": resolved.URL, "token_file": resolved.TokenFile, "batch": resolved.Batch}
	return g.saveConsoleDraft(draft)
}
