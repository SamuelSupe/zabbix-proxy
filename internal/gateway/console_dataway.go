package gateway

import (
	"crypto/rand"
	"fmt"
	"path/filepath"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
)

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
		path := c.TokenFile
		if path == "" {
			return c, "", fmt.Errorf("请提供 DataWay Token 或服务端 Token 文件路径")
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(g.Config.Path), path)
		}
		token, err = dataway.ReadToken(path)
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
		resolved.TokenFile = ".console-secrets/dataway-" + rand.Text() + ".token"
		if err = consoleAtomic(filepath.Join(filepath.Dir(g.Config.Path), resolved.TokenFile), []byte(value), 0600); err != nil {
			return fmt.Errorf("无法保存 DataWay Token 文件: %w", err)
		}
	}
	draft.Document["dataway"] = map[string]any{"url": resolved.URL, "token_file": resolved.TokenFile, "batch": resolved.Batch}
	return g.saveConsoleDraft(draft)
}
