package gateway

import (
	"crypto/rand"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
)

// Saving a draft creates new private files. It never rotates credentials used
// by the active snapshot, and the returned document contains references only.
func (g *Gateway) protectSNMPCredentials(document map[string]any) error {
	var protectInterfaces func(list []any) error
	var protectItems func(items []any) error
	var protectHost func(host map[string]any) error
	protectInterfaces = func(list []any) error {
		for _, raw := range list {
			iface, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"community", "auth_passphrase", "priv_passphrase"} {
				value, ok := iface[key].(string)
				if !ok || value == "" || strings.Contains(value, "{$") || strings.Contains(value, "{#") {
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
		return nil
	}
	protectItems = func(items []any) error {
		for _, raw := range items {
			it, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			disc, ok := it["discovery"].(map[string]any)
			if !ok {
				continue
			}
			if protos, ok := disc["item_prototypes"].([]any); ok {
				if err := protectItems(protos); err != nil {
					return err
				}
			}
			if hosts, ok := disc["host_prototypes"].([]any); ok {
				for _, rawHP := range hosts {
					if hp, ok := rawHP.(map[string]any); ok {
						if err := protectHost(hp); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	protectHost = func(host map[string]any) error {
		if interfaces, ok := host["snmp_interfaces"].([]any); ok {
			if err := protectInterfaces(interfaces); err != nil {
				return err
			}
		}
		if items, ok := host["items"].([]any); ok {
			if err := protectItems(items); err != nil {
				return err
			}
		}
		return nil
	}
	hosts, _ := document["hosts"].([]any)
	for _, raw := range hosts {
		if host, ok := raw.(map[string]any); ok {
			if err := protectHost(host); err != nil {
				return err
			}
		}
	}
	templates, _ := document["templates"].([]any)
	for _, raw := range templates {
		if tpl, ok := raw.(map[string]any); ok {
			if items, ok := tpl["items"].([]any); ok {
				if err := protectItems(items); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func normalizeSNMPEndpoint(transport, address string) (string, bool) {
	if transport == "" {
		transport = "udp"
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil {
		return "", false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().WithZone("").String()
	} else {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	return strings.ToLower(transport) + "\x00" + net.JoinHostPort(host, port), true
}

func allowConsoleSNMPTarget(active *config.Snapshot, target config.SNMPInterface) error {
	want, ok := normalizeSNMPEndpoint(target.Transport, target.Address)
	if !ok {
		return fmt.Errorf("SNMP 目标地址格式无效")
	}
	if active != nil {
		for _, h := range active.Hosts {
			if !config.Active(h.Enabled) {
				continue
			}
			for _, iface := range h.SNMPInterfaces {
				if got, ok := normalizeSNMPEndpoint(iface.Transport, iface.Address); ok && got == want {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("该 SNMP 采集地址未在当前生效配置中授权，请先发布配置后再在线采集测试")
}

func collectConsoleHostSecrets(cfg *config.Config, host config.Host) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if cfg != nil {
		for _, secret := range cfg.ResolvedSecrets {
			add(secret)
		}
		for name := range cfg.SecretMacros {
			macro := name
			if hostPart, rest, hasSlash := strings.Cut(name, "/"); hasSlash {
				if hostPart != host.Name {
					continue
				}
				macro = rest
			}
			if v, ok := host.Macros[macro]; ok {
				add(v)
			}
			if canonical, err := config.CanonicalMacroKey(macro); err == nil {
				if v, ok := host.Macros[canonical]; ok {
					add(v)
				}
			}
		}
	}
	for _, iface := range host.SNMPInterfaces {
		add(iface.Community)
		add(iface.AuthPassphrase)
		add(iface.PrivPassphrase)
		for _, path := range []string{iface.CommunityFile, iface.AuthPassphraseFile, iface.PrivPassphraseFile} {
			if path == "" {
				continue
			}
			if b, err := config.ReadRegularFile(path, 4096); err == nil {
				add(strings.TrimRight(string(b), "\r\n"))
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}

func scrubConsoleText(text string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			text = strings.ReplaceAll(text, secret, "<redacted>")
		}
	}
	return text
}

func scrubConsoleError(err error, secrets []string) error {
	if err == nil || len(secrets) == 0 {
		return err
	}
	scrubbed := scrubConsoleText(err.Error(), secrets)
	if scrubbed == err.Error() {
		return err
	}
	return fmt.Errorf("%s", scrubbed)
}

func scrubConsoleItem(it *config.Item, secrets []string) {
	it.Key = scrubConsoleText(it.Key, secrets)
	it.OriginalKey = scrubConsoleText(it.OriginalKey, secrets)
	it.Name = scrubConsoleText(it.Name, secrets)
	it.Master = scrubConsoleText(it.Master, secrets)
	it.Formula = scrubConsoleText(it.Formula, secrets)
	it.SNMPOID = scrubConsoleText(it.SNMPOID, secrets)
	for i := range it.Preprocessing {
		it.Preprocessing[i].ErrorValue = scrubConsoleText(it.Preprocessing[i].ErrorValue, secrets)
		for j := range it.Preprocessing[i].Params {
			it.Preprocessing[i].Params[j] = scrubConsoleText(it.Preprocessing[i].Params[j], secrets)
		}
	}
	for k, vals := range it.Tags {
		for i := range vals {
			vals[i] = scrubConsoleText(vals[i], secrets)
		}
		it.Tags[k] = vals
	}
	for k, v := range it.DiscoveryMacros {
		it.DiscoveryMacros[k] = scrubConsoleText(v, secrets)
	}
}

func scrubConsoleTrigger(tr *config.Trigger, secrets []string) {
	tr.Name = scrubConsoleText(tr.Name, secrets)
	tr.EventName = scrubConsoleText(tr.EventName, secrets)
	tr.Expression = scrubConsoleText(tr.Expression, secrets)
	tr.Recovery = scrubConsoleText(tr.Recovery, secrets)
	for k, vals := range tr.Tags {
		for i := range vals {
			vals[i] = scrubConsoleText(vals[i], secrets)
		}
		tr.Tags[k] = vals
	}
}

func scrubConsoleTestResults(results []engine.TestResult, secrets []string) {
	if len(secrets) == 0 {
		return
	}
	for i := range results {
		results[i].Value = scrubConsoleText(results[i].Value, secrets)
		results[i].Error = scrubConsoleText(results[i].Error, secrets)
		for j := range results[i].Trace {
			results[i].Trace[j].Value = scrubConsoleText(results[i].Trace[j].Value, secrets)
			results[i].Trace[j].Error = scrubConsoleText(results[i].Trace[j].Error, secrets)
		}
		if d := results[i].Discovery; d != nil {
			d.Host = scrubConsoleText(d.Host, secrets)
			scrubConsoleItem(&d.Rule, secrets)
			for j := range d.Errors {
				d.Errors[j] = scrubConsoleText(d.Errors[j], secrets)
			}
			for j := range d.Items {
				scrubConsoleItem(&d.Items[j], secrets)
			}
			for j := range d.Triggers {
				scrubConsoleTrigger(&d.Triggers[j], secrets)
			}
			for j := range d.Nested {
				d.Nested[j].Host = scrubConsoleText(d.Nested[j].Host, secrets)
				d.Nested[j].Key = scrubConsoleText(d.Nested[j].Key, secrets)
				d.Nested[j].Value = scrubConsoleText(d.Nested[j].Value, secrets)
			}
			for j := range d.Hosts {
				h := &d.Hosts[j]
				h.Name = scrubConsoleText(h.Name, secrets)
				h.VisibleName = scrubConsoleText(h.VisibleName, secrets)
				for k := range h.Items {
					scrubConsoleItem(&h.Items[k], secrets)
				}
				for k := range h.Triggers {
					scrubConsoleTrigger(&h.Triggers[k], secrets)
				}
				for k, v := range h.Macros {
					h.Macros[k] = scrubConsoleText(v, secrets)
				}
				for k, v := range h.DiscoveryMacros {
					h.DiscoveryMacros[k] = scrubConsoleText(v, secrets)
				}
			}
		}
	}
}

func isManagedConsoleSNMPSecret(baseDir, resolved string) bool {
	secretsDir := filepath.Clean(filepath.Join(baseDir, ".console-secrets"))
	base := filepath.Base(resolved)
	return filepath.Dir(resolved) == secretsDir && strings.HasPrefix(base, "snmp-") && strings.HasSuffix(base, ".secret")
}

func (g *Gateway) validateExpandedSNMPFiles(active *config.Snapshot, host config.Host) error {
	baseDir := filepath.Dir(g.Config.Path)
	resolvePath := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		return filepath.Clean(p)
	}
	trusted := map[string]bool{}
	if active != nil {
		for _, h := range active.Hosts {
			for _, iface := range h.SNMPInterfaces {
				for _, raw := range []string{iface.CommunityFile, iface.AuthPassphraseFile, iface.PrivPassphraseFile} {
					if p := strings.TrimSpace(raw); p != "" {
						trusted[resolvePath(p)] = true
					}
				}
			}
		}
	}
	for _, iface := range host.SNMPInterfaces {
		for _, raw := range []string{iface.CommunityFile, iface.AuthPassphraseFile, iface.PrivPassphraseFile} {
			p := strings.TrimSpace(raw)
			if p == "" {
				continue
			}
			resolved := resolvePath(p)
			if !trusted[resolved] && !isManagedConsoleSNMPSecret(baseDir, resolved) {
				return fmt.Errorf("SNMP 凭据文件路径必须来自服务端已有配置或控制台托管凭据")
			}
		}
	}
	return nil
}
