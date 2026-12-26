package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
)

type consoleDraft struct {
	Document   map[string]any `json:"document"`
	BaseDigest string         `json:"base_digest"`
	Updated    string         `json:"updated"`
	Revision   string         `json:"revision"`
	Saved      bool           `json:"saved"`
	Conflict   bool           `json:"conflict"`
}
type consoleRelease struct {
	consoleReleaseSummary
	Before []byte `json:"before,omitempty"`
}
type consoleReleaseSummary struct {
	ID        string `json:"id"`
	At        string `json:"at"`
	Revision  int64  `json:"revision"`
	Published bool   `json:"published"`
}

func (g *Gateway) consoleDir() string { return filepath.Join(g.Config.StateDir, "console") }
func consoleAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".console-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(mode); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
func (g *Gateway) consoleDraft() (consoleDraft, error) {
	var draft consoleDraft
	source, err := config.ReadSourceFile(g.Config.Path)
	if err != nil {
		return draft, err
	}
	current := assessment.Hash(string(source))
	saved, err := os.ReadFile(filepath.Join(g.consoleDir(), "draft.json"))
	if err == nil {
		if err = json.Unmarshal(saved, &draft); err != nil {
			return draft, err
		}
		draft.Saved = true
		draft.Conflict = current != draft.BaseDigest
	} else if os.IsNotExist(err) {
		if err = yaml.Unmarshal(source, &draft.Document); err != nil {
			return draft, err
		}
		draft.BaseDigest = current
	} else {
		return draft, err
	}
	draft.Revision = assessment.Hash([]any{draft.BaseDigest, draft.Document})
	return draft, nil
}
func (g *Gateway) saveConsoleDraft(draft consoleDraft) error {
	draft.Revision = assessment.Hash([]any{draft.BaseDigest, draft.Document})
	draft.Updated = time.Now().UTC().Format(time.RFC3339)
	draft.Saved = true
	b, err := json.Marshal(draft)
	if err != nil {
		return err
	}
	return consoleAtomic(filepath.Join(g.consoleDir(), "draft.json"), b, 0600)
}

// Drafts use the source directory so existing relative imports and credential
// paths retain their meaning. The staging file never becomes a watched source.
func (g *Gateway) prepareConsole(ctx context.Context, d consoleDraft) (*assessment.Candidate, func(), error) {
	source, err := config.ReadSourceFile(g.Config.Path)
	if err != nil {
		return nil, nil, err
	}
	var trusted map[string]any
	if err := yaml.Unmarshal(source, &trusted); err != nil {
		return nil, nil, err
	}
	for _, field := range []string{"vault", "secret_macros"} {
		if assessment.Hash(d.Document[field]) != assessment.Hash(trusted[field]) {
			return nil, nil, fmt.Errorf("%s 必须通过服务端配置文件管理", field)
		}
	}
	subField := func(doc map[string]any, section, key string) any {
		m, _ := doc[section].(map[string]any)
		return m[key]
	}
	if assessment.Hash(subField(d.Document, "console", "token_file")) != assessment.Hash(subField(trusted, "console", "token_file")) {
		return nil, nil, fmt.Errorf("console.token_file 必须通过服务端配置文件管理")
	}
	for _, key := range []string{"ca", "cert", "key", "crl"} {
		if assessment.Hash(subField(d.Document, "tls", key)) != assessment.Hash(subField(trusted, "tls", key)) {
			return nil, nil, fmt.Errorf("tls.%s 必须通过服务端配置文件管理", key)
		}
	}
	if assessment.Hash(subField(d.Document, "snmp_traps", "file")) != assessment.Hash(subField(trusted, "snmp_traps", "file")) {
		return nil, nil, fmt.Errorf("snmp_traps.file 必须通过服务端配置文件管理")
	}
	trustedSecretMarkers := map[string]bool{}
	collectSecretMacroMarkers(trusted, trustedSecretMarkers)
	draftSecretMarkers := map[string]bool{}
	collectSecretMacroMarkers(d.Document, draftSecretMarkers)
	for marker := range draftSecretMarkers {
		if !trustedSecretMarkers[marker] {
			return nil, nil, fmt.Errorf("Vault 或密文宏引用必须通过服务端配置文件管理")
		}
	}
	b, err := yaml.Marshal(d.Document)
	if err != nil {
		return nil, nil, err
	}
	type consoleFilePolicy struct {
		Imports       []string              `yaml:"imports"`
		Dataway       config.Dataway        `yaml:"dataway"`
		Zabbix        *config.API           `yaml:"zabbix_api"`
		ZabbixForward *config.ZabbixForward `yaml:"zabbix_forward"`
		Hosts         []config.Host         `yaml:"hosts"`
		Templates     []config.Template     `yaml:"templates"`
	}
	var trustedPolicy, draftPolicy consoleFilePolicy
	if err := yaml.Unmarshal(source, &trustedPolicy); err != nil {
		return nil, nil, err
	}
	if err := yaml.Unmarshal(b, &draftPolicy); err != nil {
		return nil, nil, err
	}
	baseDir := filepath.Dir(g.Config.Path)
	resolvePath := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		return filepath.Clean(p)
	}
	trustedImports := map[string]bool{}
	for _, imp := range trustedPolicy.Imports {
		if strings.TrimSpace(imp) != "" {
			trustedImports[resolvePath(imp)] = true
		}
	}
	importsDir := filepath.Clean(filepath.Join(baseDir, ".console-imports"))
	for _, imp := range draftPolicy.Imports {
		if strings.TrimSpace(imp) == "" {
			continue
		}
		resolved := resolvePath(imp)
		if !trustedImports[resolved] && !(filepath.Dir(resolved) == importsDir && strings.HasSuffix(filepath.Base(resolved), ".yaml")) {
			return nil, nil, fmt.Errorf("导入文件 %q 必须来自服务端已有配置或控制台导入目录", imp)
		}
	}
	type credFileSet struct {
		psk, snmp       map[string]bool
		rawPSK, rawSNMP map[string]bool
	}
	newCredFileSet := func() credFileSet {
		return credFileSet{
			psk:     map[string]bool{},
			snmp:    map[string]bool{},
			rawPSK:  map[string]bool{},
			rawSNMP: map[string]bool{},
		}
	}
	hasMacro := func(p string) bool { return strings.Contains(p, "{$") || strings.Contains(p, "{#") }
	var collectCredFiles func(hosts []config.Host, dst credFileSet)
	var collectItemCredFiles func(items []config.Item, dst credFileSet)
	collectItemCredFiles = func(items []config.Item, dst credFileSet) {
		for _, it := range items {
			if it.Discovery != nil {
				collectItemCredFiles(it.Discovery.Prototypes, dst)
				for _, hp := range it.Discovery.Hosts {
					collectCredFiles([]config.Host{hp.Host}, dst)
					for _, tpl := range hp.Templates {
						collectItemCredFiles(tpl.Items, dst)
					}
				}
			}
		}
	}
	collectCredFiles = func(hosts []config.Host, dst credFileSet) {
		for _, h := range hosts {
			if p := strings.TrimSpace(h.PSKFile); p != "" {
				if hasMacro(p) {
					dst.rawPSK[p] = true
				} else {
					dst.psk[resolvePath(p)] = true
				}
			}
			for _, iface := range h.SNMPInterfaces {
				for _, raw := range []string{iface.CommunityFile, iface.AuthPassphraseFile, iface.PrivPassphraseFile} {
					if p := strings.TrimSpace(raw); p != "" {
						if hasMacro(p) {
							dst.rawSNMP[p] = true
						} else {
							dst.snmp[resolvePath(p)] = true
						}
					}
				}
			}
			collectItemCredFiles(h.Items, dst)
		}
	}
	current, err := g.baseline(ctx)
	if err != nil {
		return nil, nil, err
	}
	trustedCreds := newCredFileSet()
	trustedForwardPSK := map[string]bool{}
	collectCredFiles(trustedPolicy.Hosts, trustedCreds)
	if trustedPolicy.ZabbixForward != nil {
		if p := strings.TrimSpace(trustedPolicy.ZabbixForward.PSKFile); p != "" {
			trustedForwardPSK[resolvePath(p)] = true
		}
	}
	for _, tpl := range trustedPolicy.Templates {
		collectItemCredFiles(tpl.Items, trustedCreds)
	}
	if current != nil {
		collectCredFiles(current.Hosts, trustedCreds)
		if current.ZabbixForward != nil {
			if p := strings.TrimSpace(current.ZabbixForward.PSKFile); p != "" {
				trustedForwardPSK[resolvePath(p)] = true
			}
		}
	}
	draftCreds := newCredFileSet()
	collectCredFiles(draftPolicy.Hosts, draftCreds)
	for _, tpl := range draftPolicy.Templates {
		collectItemCredFiles(tpl.Items, draftCreds)
	}
	if draftPolicy.ZabbixForward != nil {
		if p := strings.TrimSpace(draftPolicy.ZabbixForward.PSKFile); p != "" {
			if !trustedForwardPSK[resolvePath(p)] {
				return nil, nil, fmt.Errorf("PSK 凭据文件路径必须来自服务端已有配置")
			}
		}
		if draftPolicy.ZabbixForward.Enabled || strings.TrimSpace(draftPolicy.ZabbixForward.Address) != "" {
			activeAddr := g.activeForwardAddress()
			if activeAddr == "" && trustedPolicy.ZabbixForward != nil {
				activeAddr = trustedPolicy.ZabbixForward.Address
			}
			if err := g.allowConsoleForwardProbe(draftPolicy.ZabbixForward.Address, activeAddr); err != nil {
				return nil, nil, err
			}
		}
	}
	for raw := range draftCreds.rawPSK {
		if !trustedCreds.rawPSK[raw] {
			return nil, nil, fmt.Errorf("PSK 凭据文件路径必须来自服务端已有配置")
		}
	}
	for resolved := range draftCreds.psk {
		if !trustedCreds.psk[resolved] {
			return nil, nil, fmt.Errorf("PSK 凭据文件路径必须来自服务端已有配置")
		}
	}
	for raw := range draftCreds.rawSNMP {
		if !trustedCreds.rawSNMP[raw] {
			return nil, nil, fmt.Errorf("SNMP 凭据文件路径必须来自服务端已有配置或控制台托管凭据")
		}
	}
	for resolved := range draftCreds.snmp {
		if !trustedCreds.snmp[resolved] && !isManagedConsoleSNMPSecret(baseDir, resolved) {
			return nil, nil, fmt.Errorf("SNMP 凭据文件路径必须来自服务端已有配置或控制台托管凭据")
		}
	}
	if draftPolicy.Dataway.TokenFile != "" {
		active := g.sender.Configuration()
		if _, err := g.consoleTokenPath("dataway", draftPolicy.Dataway.URL, draftPolicy.Dataway.TokenFile, active.URL, active.TokenFile); err != nil {
			return nil, nil, err
		}
	}
	if target := draftPolicy.Dataway.Prometheus; target.TokenFile != "" {
		active := g.sender.Configuration().Prometheus
		if _, err := g.consoleTokenPath("prometheus", target.URL, target.TokenFile, active.URL, active.TokenFile); err != nil {
			return nil, nil, err
		}
	}
	if draftPolicy.Zabbix != nil {
		settings, _, err := g.consoleZabbix(*draftPolicy.Zabbix, "", true)
		if err != nil {
			return nil, nil, err
		}
		activeURL := ""
		if source := g.source.Load(); source != nil && source.API != nil {
			activeURL = source.API.URL
		}
		if err := g.allowConsoleProbe(settings.URL, activeURL); err != nil {
			return nil, nil, err
		}
	}
	f, err := os.CreateTemp(filepath.Dir(g.Config.Path), ".console-preview-*.yaml")
	if err != nil {
		return nil, nil, fmt.Errorf("配置目录不可写，无法预览或发布: %w", err)
	}
	cleanup := func() { os.Remove(f.Name()) }
	if _, err = f.Write(b); err != nil {
		f.Close()
		cleanup()
		return nil, nil, err
	}
	if err = f.Close(); err != nil {
		cleanup()
		return nil, nil, err
	}
	candidate := g.prepare(ctx, f.Name(), current)
	checkExpandedCreds := func(hosts []config.Host, templates []config.Template) error {
		expanded := newCredFileSet()
		collectCredFiles(hosts, expanded)
		for _, tpl := range templates {
			collectItemCredFiles(tpl.Items, expanded)
		}
		for raw := range expanded.rawPSK {
			if !trustedCreds.rawPSK[raw] {
				return fmt.Errorf("展开后的 PSK 凭据文件路径未在服务端已有配置中授权")
			}
		}
		for resolved := range expanded.psk {
			if !trustedCreds.psk[resolved] {
				return fmt.Errorf("展开后的 PSK 凭据文件路径未在服务端已有配置中授权")
			}
		}
		for raw := range expanded.rawSNMP {
			if !trustedCreds.rawSNMP[raw] {
				return fmt.Errorf("展开后的 SNMP 凭据文件路径未在服务端已有配置中授权")
			}
		}
		for resolved := range expanded.snmp {
			if !trustedCreds.snmp[resolved] && !isManagedConsoleSNMPSecret(baseDir, resolved) {
				return fmt.Errorf("展开后的 SNMP 凭据文件路径未在服务端已有配置中授权")
			}
		}
		return nil
	}
	if candidate.Snapshot != nil {
		if err := checkExpandedCreds(candidate.Snapshot.Hosts, nil); err != nil {
			cleanup()
			return nil, nil, err
		}
	}
	if candidate.Merged != nil {
		if err := checkExpandedCreds(candidate.Merged.Hosts, candidate.Merged.Templates); err != nil {
			cleanup()
			return nil, nil, err
		}
	}
	return candidate, cleanup, nil
}
func (g *Gateway) consolePreview(ctx context.Context, d consoleDraft) (assessment.Preview, *assessment.Candidate, error) {
	candidate, cleanup, err := g.prepareConsole(ctx, d)
	if err != nil {
		return assessment.Preview{}, nil, err
	}
	defer cleanup()
	current, err := g.baseline(ctx)
	if err != nil {
		return assessment.Preview{}, nil, err
	}
	p := assessment.BuildPreview(candidate, current, g.Config, "active WAL snapshot")
	p.Changes = append(p.Changes, g.consoleZabbixChanges(candidate)...)
	p.NoChanges = candidate.Error() == nil && p.Report.CandidateHash == g.ConfigurationStatus(ctx).CandidateHash
	// Unbound templates do not appear in the active host graph. Compare their
	// local definitions as well so editing them still produces a reviewable plan.
	if source, readErr := config.ReadSourceFile(g.Config.Path); readErr == nil {
		var before, after struct {
			Templates []config.Template `yaml:"templates"`
		}
		payload, _ := yaml.Marshal(d.Document)
		if yaml.Unmarshal(source, &before) == nil && yaml.Unmarshal(payload, &after) == nil {
			asSnapshot := func(templates []config.Template) *config.Snapshot {
				s := &config.Snapshot{}
				for _, t := range templates {
					s.Hosts = append(s.Hosts, config.Host{Name: t.Name, Templates: t.Templates, Macros: t.Macros, Items: t.Items, Triggers: t.Triggers})
				}
				return s
			}
			p.TemplateChanges = assessment.Diff(asSnapshot(before.Templates), asSnapshot(after.Templates))
			for i := range p.TemplateChanges {
				if p.TemplateChanges[i].Kind == "host" {
					p.TemplateChanges[i].Kind = "template"
				}
			}
			assessment.RedactTemplateChanges(p.TemplateChanges, before.Templates, after.Templates, candidate.Merged)
		}
	}
	return p, candidate, p.ValidationError()
}
func (g *Gateway) publishConsole(ctx context.Context, d consoleDraft, expected string, confirmDataway bool) (assessment.Preview, error) {
	return g.publishWithRestart(ctx, d, expected, confirmDataway, false)
}
func (g *Gateway) publishWithRestart(ctx context.Context, d consoleDraft, expected string, confirmDataway, restart bool) (assessment.Preview, error) {
	before, err := config.ReadSourceFile(g.Config.Path)
	if err != nil {
		return assessment.Preview{}, err
	}
	if assessment.Hash(string(before)) != d.BaseDigest {
		return assessment.Preview{}, fmt.Errorf("源配置已被其他操作修改，请重新载入并合并草稿")
	}
	p, candidate, err := g.consolePreview(ctx, d)
	if err != nil {
		return p, err
	}
	if expected == "" || expected != p.PlanHash {
		return p, fmt.Errorf("预览已过期，请重新预览后发布")
	}
	if p.NoChanges {
		return p, fmt.Errorf("配置未发生变化，无需重复发布")
	}
	if len(p.RestartRequired) > 0 && (!restart || g.restart == nil) {
		return p, fmt.Errorf("启动字段发生变化，需要重启，不能从控制台热发布")
	}
	if p.DatawayChange != nil {
		if p.DatawayChange.Retarget && !confirmDataway {
			return p, fmt.Errorf("请确认积压及后续数据将使用新的转发目标地址或凭据，在途请求可能仍向原目标完成")
		}
		target := candidate.Local.Dataway
		if !target.Disabled {
			if _, err = dataway.ReadToken(target.TokenFile); err != nil {
				return p, err
			}
		}
		if target.Prometheus.Enabled && target.Prometheus.TokenFile != "" {
			if _, err = dataway.ReadToken(target.Prometheus.TokenFile); err != nil {
				return p, err
			}
		}
	}
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
	if d.Saved {
		g.consoleMu.Lock()
		latest, draftErr := g.consoleDraft()
		g.consoleMu.Unlock()
		if draftErr != nil || !latest.Saved || latest.Revision != d.Revision {
			return p, fmt.Errorf("草稿已变化，请重新载入后再操作")
		}
	}
	info, err := os.Lstat(g.Config.Path)
	if err != nil {
		return p, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return p, fmt.Errorf("控制台发布需要配置文件的实际路径，不接受符号链接")
	}
	payload, err := yaml.Marshal(d.Document)
	if err != nil {
		return p, err
	}
	currentSource, err := config.ReadSourceFile(g.Config.Path)
	if err != nil || assessment.Hash(string(currentSource)) != d.BaseDigest {
		return p, fmt.Errorf("源配置在校验期间发生变化，请重新载入后再发布")
	}
	release := consoleRelease{consoleReleaseSummary: consoleReleaseSummary{ID: fmt.Sprintf("%d", time.Now().UnixNano()), At: time.Now().UTC().Format(time.RFC3339)}, Before: before}
	historyPath := filepath.Join(g.consoleDir(), "releases", release.ID+".json")
	record, _ := json.Marshal(release)
	if err = consoleAtomic(historyPath, record, 0600); err != nil {
		return p, err
	}
	rollback := func(label string, cause error) error {
		// Do not overwrite an external edit that arrived while the candidate was checked.
		restored := true
		current, readErr := config.ReadSourceFile(g.Config.Path)
		if readErr == nil && string(current) == string(payload) {
			if restoreErr := consoleAtomic(g.Config.Path, before, info.Mode().Perm()); restoreErr != nil {
				return fmt.Errorf("%s且源文件恢复失败: %w", label, restoreErr)
			}
		} else if readErr != nil || string(current) != string(before) {
			restored = false
		}
		if restored {
			_ = os.Remove(historyPath)
		}
		return cause
	}
	// Startup listeners can also have console overrides. Carry explicit YAML edits
	// into those overrides so that restarting actually selects the reviewed ports.
	var nextListeners *listenerSettings
	unlockListeners := func() {}
	if len(p.RestartRequired) > 0 {
		g.consoleMu.Lock()
		unlockListeners = sync.OnceFunc(g.consoleMu.Unlock)
		defer unlockListeners()
		saved, listenerErr := g.loadOperations()
		if listenerErr == nil {
			next := saved
			if candidate.Local.Listen != g.Config.Listen {
				next.Agent = candidate.Local.Listen
			}
			if candidate.Local.Admin != g.Config.Admin {
				next.Admin = candidate.Local.Admin
			}
			if candidate.Local.Workers != g.Config.Workers {
				next.AgentWorkers = candidate.Local.Workers
			}
			listenerErr = checkListenerChange(g.ops.active, next)
			if listenerErr == nil && next != saved {
				if _, statErr := os.Stat(filepath.Join(g.consoleDir(), "listeners.json")); statErr == nil {
					nextListeners = &next
				}
			}
		}
		if listenerErr != nil {
			return p, rollback("监听配置无效", listenerErr)
		}
	}
	if err = consoleAtomic(g.Config.Path, payload, info.Mode().Perm()); err != nil {
		return p, rollback("源文件写入失败", err)
	}
	if nextListeners != nil {
		b, _ := json.Marshal(nextListeners)
		if err = consoleAtomic(filepath.Join(g.consoleDir(), "listeners.json"), b, 0600); err != nil {
			return p, rollback("监听设置写入失败", err)
		}
	}
	unlockListeners()
	if len(p.RestartRequired) == 0 {
		p, err = g.reloadLocked(ctx, g.Config.Path, expected)
	}
	if err != nil {
		return p, rollback("发布失败", err)
	}
	release.Published = true
	release.Revision = g.ConfigurationStatus(ctx).ActiveRevision
	record, _ = json.Marshal(release)
	if err = consoleAtomic(historyPath, record, 0600); err != nil {
		p.Error = "配置已生效，但发布记录完成标记写入失败"
	} else {
		_ = g.pruneConsoleReleases()
	}
	// Cleanup failure must not turn a committed publication into an apparent failure.
	if d.Saved {
		g.consoleMu.Lock()
		latest, draftErr := g.consoleDraft()
		if draftErr == nil && latest.Saved && latest.Revision == d.Revision {
			if err = os.Remove(filepath.Join(g.consoleDir(), "draft.json")); err != nil && !os.IsNotExist(err) {
				p.Error = "配置已生效，但草稿文件清理失败，请重新载入"
			}
		}
		g.consoleMu.Unlock()
	}
	return p, nil
}

const retainedConsoleReleases = 100

func (g *Gateway) releaseFiles() ([]string, error) {
	dir := filepath.Join(g.consoleDir(), "releases")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && releaseID.MatchString(strings.TrimSuffix(entry.Name(), ".json")) && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		if len(names[i]) != len(names[j]) {
			return len(names[i]) > len(names[j])
		}
		return names[i] > names[j]
	})
	return names, nil
}
func (g *Gateway) pruneConsoleReleases() error {
	names, err := g.releaseFiles()
	if err != nil {
		return err
	}
	if len(names) <= retainedConsoleReleases {
		return nil
	}
	dir := filepath.Join(g.consoleDir(), "releases")
	keep := make(map[string]bool, retainedConsoleReleases)
	var unpublished []string
	published := 0
	for _, name := range names {
		s, readErr := readReleaseSummary(filepath.Join(dir, name))
		if readErr == nil && s.Published {
			if published < retainedConsoleReleases {
				keep[name] = true
				published++
			}
		} else {
			unpublished = append(unpublished, name)
		}
	}
	for _, name := range unpublished {
		if len(keep) >= retainedConsoleReleases {
			break
		}
		keep[name] = true
	}
	for _, name := range names {
		if keep[name] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
func (g *Gateway) consoleReleases() ([]consoleReleaseSummary, error) {
	names, err := g.releaseFiles()
	if err != nil {
		return nil, err
	}
	names = names[:min(len(names), retainedConsoleReleases)]
	list := make([]consoleReleaseSummary, 0, len(names))
	for _, name := range names {
		summary, err := readReleaseSummary(filepath.Join(g.consoleDir(), "releases", name))
		if err != nil {
			return nil, err
		}
		list = append(list, summary)
	}
	return list, nil
}

func readReleaseSummary(path string) (consoleReleaseSummary, error) {
	var summary consoleReleaseSummary
	f, err := os.Open(path)
	if err != nil {
		return summary, err
	}
	defer f.Close()
	err = json.NewDecoder(f).Decode(&summary)
	return summary, err
}

const consoleSecretMarkerPrefix = "\x00zabbix-secret:"

func collectSecretMacroMarkers(v any, out map[string]bool) {
	switch x := v.(type) {
	case string:
		if strings.Contains(x, consoleSecretMarkerPrefix) || strings.IndexByte(x, 0) >= 0 {
			out[x] = true
		}
	case map[string]any:
		for k, val := range x {
			if strings.Contains(k, consoleSecretMarkerPrefix) || strings.IndexByte(k, 0) >= 0 {
				out[k] = true
			}
			collectSecretMacroMarkers(val, out)
		}
	case []any:
		for _, elem := range x {
			collectSecretMacroMarkers(elem, out)
		}
	}
}

func configHasSecretMacroMarker(c *config.Config) bool {
	if c == nil {
		return false
	}
	hasInMap := func(m map[string]string) bool {
		for _, v := range m {
			if strings.HasPrefix(v, consoleSecretMarkerPrefix) {
				return true
			}
		}
		return false
	}
	if hasInMap(c.Macros) {
		return true
	}
	var checkItems func(items []config.Item) bool
	var checkHosts func(hosts []config.Host) bool
	checkItems = func(items []config.Item) bool {
		for _, it := range items {
			if it.Discovery != nil {
				if checkItems(it.Discovery.Prototypes) {
					return true
				}
				for _, hp := range it.Discovery.Hosts {
					if checkHosts([]config.Host{hp.Host}) {
						return true
					}
					for _, tpl := range hp.Templates {
						if hasInMap(tpl.Macros) || checkItems(tpl.Items) {
							return true
						}
					}
				}
			}
		}
		return false
	}
	checkHosts = func(hosts []config.Host) bool {
		for _, h := range hosts {
			if hasInMap(h.Macros) || checkItems(h.Items) {
				return true
			}
		}
		return false
	}
	if checkHosts(c.Hosts) {
		return true
	}
	for _, tpl := range c.Templates {
		if hasInMap(tpl.Macros) || checkItems(tpl.Items) {
			return true
		}
	}
	return false
}
func redactRawHost(h config.Host) config.Host {
	if len(h.Macros) > 0 {
		macros := make(map[string]string, len(h.Macros))
		for k, v := range h.Macros {
			if v != "" && config.SensitiveMacroName(k) {
				macros[k] = "<redacted>"
			} else {
				macros[k] = v
			}
		}
		h.Macros = macros
	}
	if len(h.SNMPInterfaces) > 0 {
		ifaces := make([]config.SNMPInterface, len(h.SNMPInterfaces))
		copy(ifaces, h.SNMPInterfaces)
		for i := range ifaces {
			if ifaces[i].Community != "" {
				ifaces[i].Community = "<redacted>"
			}
			if ifaces[i].AuthPassphrase != "" {
				ifaces[i].AuthPassphrase = "<redacted>"
			}
			if ifaces[i].PrivPassphrase != "" {
				ifaces[i].PrivPassphrase = "<redacted>"
			}
		}
		h.SNMPInterfaces = ifaces
	}
	return h
}

func redactConsoleTemplates(templates []config.Template) []config.Template {
	if len(templates) == 0 {
		return templates
	}
	out := make([]config.Template, len(templates))
	for i, tpl := range templates {
		if len(tpl.Macros) > 0 {
			macros := make(map[string]string, len(tpl.Macros))
			for k, v := range tpl.Macros {
				if v != "" && config.SensitiveMacroName(k) {
					macros[k] = "<redacted>"
				} else {
					macros[k] = v
				}
			}
			tpl.Macros = macros
		}
		if len(tpl.Items) > 0 {
			tpl.Items = redactConsoleTemplateItems(tpl.Items)
		}
		out[i] = tpl
	}
	return out
}

func redactConsoleTemplateItems(items []config.Item) []config.Item {
	out := make([]config.Item, len(items))
	for i, it := range items {
		if it.Discovery != nil && (len(it.Discovery.Hosts) > 0 || len(it.Discovery.Prototypes) > 0) {
			d := *it.Discovery
			if len(d.Prototypes) > 0 {
				d.Prototypes = redactConsoleTemplateItems(d.Prototypes)
			}
			if len(d.Hosts) > 0 {
				hosts := make([]config.HostPrototype, len(d.Hosts))
				for j, hp := range d.Hosts {
					hp.Host = redactRawHost(hp.Host)
					hp.Host.DeclaredMacroKeys = nil
					hp.Host.DiscoveryMacros = nil
					hp.Host.DiscoveryDefinition = nil
					hp.Host.DiscoveryIdentity = ""
					if len(hp.Host.Items) > 0 {
						hp.Host.Items = redactConsoleTemplateItems(hp.Host.Items)
					}
					hp.TLS = config.TLS{}
					hp.Base = ""
					hp.Templates = nil
					hp.Macros = nil
					hosts[j] = hp
				}
				d.Hosts = hosts
			}
			it.Discovery = &d
		}
		out[i] = it
	}
	return out
}

func consoleEffective(candidate *assessment.Candidate) any {
	if candidate == nil || candidate.Merged == nil {
		return nil
	}
	c := candidate.Merged
	hosts := []config.Host{}
	for _, host := range c.Hosts {
		expanded, err := c.ExpandHostRedacted(host)
		if err != nil {
			expanded = redactRawHost(host)
		}
		expanded.DeclaredMacroKeys = nil
		expanded.DiscoveryMacros = nil
		expanded.DiscoveryDefinition = nil
		expanded.DiscoveryIdentity = ""
		if len(expanded.Items) > 0 {
			expanded.Items = redactConsoleTemplateItems(expanded.Items)
		}
		hosts = append(hosts, expanded)
	}
	return map[string]any{"hosts": hosts, "templates": redactConsoleTemplates(c.Templates), "correlations": c.Correlations}
}
