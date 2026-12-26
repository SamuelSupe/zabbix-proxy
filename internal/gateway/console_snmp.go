package gateway

import (
	"crypto/rand"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/engine"
)

const consoleRedacted = "<redacted>"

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
				if !ok || value == "" {
					continue
				}
				if value == consoleRedacted {
					delete(iface, key)
					continue
				}
				if strings.Contains(value, "{$") || strings.Contains(value, "{#") {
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
					hp, ok := rawHP.(map[string]any)
					if !ok {
						continue
					}
					if cfg, ok := hp["configuration"].(map[string]any); ok {
						if err := protectHost(cfg); err != nil {
							return err
						}
					}
					if err := protectHost(hp); err != nil {
						return err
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

func scrubReflectValue(v reflect.Value, secrets []string) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			v.SetString(scrubConsoleText(v.String(), secrets))
		}
	case reflect.Pointer:
		if !v.IsNil() {
			scrubReflectValue(v.Elem(), secrets)
		}
	case reflect.Slice:
		for i := range v.Len() {
			scrubReflectValue(v.Index(i), secrets)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				scrubReflectValue(v.Field(i), secrets)
			}
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		for _, k := range v.MapKeys() {
			elem := v.MapIndex(k)
			if elem.Kind() == reflect.String {
				v.SetMapIndex(k, reflect.ValueOf(scrubConsoleText(elem.String(), secrets)))
			} else if elem.Kind() == reflect.Slice {
				scrubReflectValue(elem, secrets)
			}
		}
	}
}

func scrubConsoleTestResults(results []engine.TestResult, secrets []string) {
	if len(secrets) == 0 {
		return
	}
	scrubReflectValue(reflect.ValueOf(results), secrets)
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

func cloneConsoleValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneConsoleValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = cloneConsoleValue(elem)
		}
		return out
	default:
		return v
	}
}

// redactConsoleDraft returns a deep-cloned HTTP response view of draft with
// inline SNMP credentials and sensitive macro values masked to "<redacted>",
// leaving the on-disk draft and Revision intact.
func redactConsoleDraft(d consoleDraft) consoleDraft {
	if d.Document == nil {
		return d
	}
	doc, _ := cloneConsoleValue(d.Document).(map[string]any)
	d.Document = doc
	redactMacros := func(raw any) {
		m, ok := raw.(map[string]any)
		if !ok {
			return
		}
		for k, v := range m {
			if s, ok := v.(string); ok && s != "" && config.SensitiveMacroName(k) {
				m[k] = consoleRedacted
			}
		}
	}
	redactInterfaces := func(raw any) {
		list, ok := raw.([]any)
		if !ok {
			return
		}
		for _, elem := range list {
			iface, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"community", "auth_passphrase", "priv_passphrase"} {
				if s, ok := iface[key].(string); ok && s != "" && !strings.Contains(s, "{$") && !strings.Contains(s, "{#") {
					iface[key] = consoleRedacted
				}
			}
		}
	}
	var redactItems func(raw any)
	var redactHost func(host map[string]any)
	redactItems = func(raw any) {
		list, ok := raw.([]any)
		if !ok {
			return
		}
		for _, elem := range list {
			it, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			disc, ok := it["discovery"].(map[string]any)
			if !ok {
				continue
			}
			redactItems(disc["item_prototypes"])
			if hosts, ok := disc["host_prototypes"].([]any); ok {
				for _, rawHP := range hosts {
					hp, ok := rawHP.(map[string]any)
					if !ok {
						continue
					}
					if cfg, ok := hp["configuration"].(map[string]any); ok {
						redactHost(cfg)
					}
					redactHost(hp)
				}
			}
		}
	}
	redactHost = func(host map[string]any) {
		redactMacros(host["macros"])
		redactInterfaces(host["snmp_interfaces"])
		redactItems(host["items"])
	}
	redactMacros(doc["macros"])
	if hosts, ok := doc["hosts"].([]any); ok {
		for _, raw := range hosts {
			if host, ok := raw.(map[string]any); ok {
				redactHost(host)
			}
		}
	}
	if templates, ok := doc["templates"].([]any); ok {
		for _, raw := range templates {
			if tpl, ok := raw.(map[string]any); ok {
				redactMacros(tpl["macros"])
				redactItems(tpl["items"])
			}
		}
	}
	return d
}

// restoreRedactedDraftSecrets replaces untouched "<redacted>" sentinels in next
// with their prior on-disk values from prior, or deletes sentinels that had no
// local inline value so "<redacted>" is never persisted as a real secret.
func restoreRedactedDraftSecrets(next, prior map[string]any) {
	if next == nil {
		return
	}
	indexByField := func(list []any, field string) map[string]map[string]any {
		out := make(map[string]map[string]any, len(list))
		for _, raw := range list {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if id, ok := m[field].(string); ok && id != "" {
				out[id] = m
			}
		}
		return out
	}
	restoreMacros := func(nextRaw, priorRaw any) {
		nm, ok := nextRaw.(map[string]any)
		if !ok {
			return
		}
		pm, _ := priorRaw.(map[string]any)
		for k, v := range nm {
			s, ok := v.(string)
			if !ok || s != consoleRedacted {
				continue
			}
			if pm != nil {
				if prev, ok := pm[k].(string); ok && prev != "" && prev != consoleRedacted {
					nm[k] = prev
					continue
				}
			}
			delete(nm, k)
		}
	}
	restoreInterfaces := func(nextRaw, priorRaw any) {
		nlist, ok := nextRaw.([]any)
		if !ok {
			return
		}
		plist, _ := priorRaw.([]any)
		pByID := indexByField(plist, "id")
		for idx, elem := range nlist {
			iface, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			var pIface map[string]any
			if id, ok := iface["id"].(string); ok && id != "" {
				pIface = pByID[id]
			}
			if pIface == nil && idx < len(plist) && len(nlist) == len(plist) {
				pIface, _ = plist[idx].(map[string]any)
			}
			for _, key := range []string{"community", "auth_passphrase", "priv_passphrase"} {
				s, ok := iface[key].(string)
				if !ok || s != consoleRedacted {
					continue
				}
				fileRef, _ := iface[key+"_file"].(string)
				if strings.TrimSpace(fileRef) == "" && pIface != nil {
					if prev, ok := pIface[key].(string); ok && prev != "" && prev != consoleRedacted {
						iface[key] = prev
						continue
					}
				}
				delete(iface, key)
			}
		}
	}
	var restoreItems func(nextRaw, priorRaw any)
	var restoreHost func(nextHost, priorHost map[string]any)
	hpKey := func(hp map[string]any) string {
		if id, ok := hp["id"].(string); ok && id != "" {
			return "id:" + id
		}
		if cfg, ok := hp["configuration"].(map[string]any); ok {
			if h, ok := cfg["host"].(string); ok && h != "" {
				return "host:" + h
			}
		}
		if h, ok := hp["host"].(string); ok && h != "" {
			return "host:" + h
		}
		return ""
	}
	restoreItems = func(nextRaw, priorRaw any) {
		nlist, ok := nextRaw.([]any)
		if !ok {
			return
		}
		plist, _ := priorRaw.([]any)
		pByKey := indexByField(plist, "key")
		for _, elem := range nlist {
			it, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			ndisc, ok := it["discovery"].(map[string]any)
			if !ok {
				continue
			}
			var pdisc map[string]any
			if k, ok := it["key"].(string); ok && k != "" {
				if pit := pByKey[k]; pit != nil {
					pdisc, _ = pit["discovery"].(map[string]any)
				}
			}
			var priorProtos, priorHPs any
			if pdisc != nil {
				priorProtos = pdisc["item_prototypes"]
				priorHPs = pdisc["host_prototypes"]
			}
			restoreItems(ndisc["item_prototypes"], priorProtos)
			nhps, ok := ndisc["host_prototypes"].([]any)
			if !ok {
				continue
			}
			phps, _ := priorHPs.([]any)
			pHPByKey := make(map[string]map[string]any, len(phps))
			for _, rawHP := range phps {
				if m, ok := rawHP.(map[string]any); ok {
					if k := hpKey(m); k != "" {
						pHPByKey[k] = m
					}
				}
			}
			for _, rawHP := range nhps {
				hp, ok := rawHP.(map[string]any)
				if !ok {
					continue
				}
				php := pHPByKey[hpKey(hp)]
				if cfg, ok := hp["configuration"].(map[string]any); ok {
					var pcfg map[string]any
					if php != nil {
						pcfg, _ = php["configuration"].(map[string]any)
					}
					restoreHost(cfg, pcfg)
				}
				restoreHost(hp, php)
			}
		}
	}
	restoreHost = func(nextHost, priorHost map[string]any) {
		var pm, pi, pit any
		if priorHost != nil {
			pm = priorHost["macros"]
			pi = priorHost["snmp_interfaces"]
			pit = priorHost["items"]
		}
		restoreMacros(nextHost["macros"], pm)
		restoreInterfaces(nextHost["snmp_interfaces"], pi)
		restoreItems(nextHost["items"], pit)
	}
	var priorMacros, priorHosts, priorTemplates any
	if prior != nil {
		priorMacros = prior["macros"]
		priorHosts = prior["hosts"]
		priorTemplates = prior["templates"]
	}
	restoreMacros(next["macros"], priorMacros)
	if nhosts, ok := next["hosts"].([]any); ok {
		phosts, _ := priorHosts.([]any)
		pByName := indexByField(phosts, "host")
		for _, raw := range nhosts {
			host, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name, _ := host["host"].(string)
			restoreHost(host, pByName[name])
		}
	}
	if ntpls, ok := next["templates"].([]any); ok {
		ptpls, _ := priorTemplates.([]any)
		pByName := indexByField(ptpls, "name")
		for _, raw := range ntpls {
			tpl, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name, _ := tpl["name"].(string)
			ptpl := pByName[name]
			var pm, pit any
			if ptpl != nil {
				pm = ptpl["macros"]
				pit = ptpl["items"]
			}
			restoreMacros(tpl["macros"], pm)
			restoreItems(tpl["items"], pit)
		}
	}
}
