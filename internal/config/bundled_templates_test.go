package config

import (
	"path/filepath"
	"testing"
)

func TestBundledOfficialTemplatesImport(t *testing.T) {
	for _, name := range []string{"linux.yaml", "windows.yaml", "network-generic-snmp.yaml"} {
		t.Run(name, func(t *testing.T) {
			var cfg Config
			if err := cfg.Import(filepath.Join("..", "..", "templates", "official", "7.0", name)); err != nil {
				t.Fatal(err)
			}
			if len(cfg.Templates) == 0 || len(cfg.Templates[0].Items) == 0 {
				t.Fatal("template has no items")
			}
		})
	}
}
