package gateway

import (
	"crypto/rand"
	"path/filepath"
	"strings"
)

// Saving a draft creates new private files. It never rotates credentials used
// by the active snapshot, and the returned document contains references only.
func (g *Gateway) protectSNMPCredentials(document map[string]any) error {
	hosts, _ := document["hosts"].([]any)
	for _, raw := range hosts {
		host, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		interfaces, _ := host["snmp_interfaces"].([]any)
		for _, raw := range interfaces {
			iface, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"community", "auth_passphrase", "priv_passphrase"} {
				value, ok := iface[key].(string)
				if !ok || value == "" || strings.Contains(value, "{$") {
					continue
				}
				path := ".console-secrets/snmp-" + rand.Text() + ".secret"
				if err := consoleAtomic(filepath.Join(filepath.Dir(g.Config.Path), path), []byte(value), 0600); err != nil {
					return err
				}
				delete(iface, key)
				iface[key+"_file"] = path
			}
		}
	}
	return nil
}
