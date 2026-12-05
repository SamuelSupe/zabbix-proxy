package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
	consoleField := func(doc map[string]any, key string) any {
		m, _ := doc["console"].(map[string]any)
		return m[key]
	}
	if assessment.Hash(consoleField(d.Document, "token_file")) != assessment.Hash(consoleField(trusted, "token_file")) {
		return nil, nil, fmt.Errorf("console.token_file 必须通过服务端配置文件管理")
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
		Imports   []string          `yaml:"imports"`
		Dataway   config.Dataway    `yaml:"dataway"`
		Zabbix    *config.API       `yaml:"zabbix_api"`
		Hosts     []config.Host     `yaml:"hosts"`
		Templates []config.Template `yaml:"templates"`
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
	collectCredFiles(trustedPolicy.Hosts, trustedCreds)
	for _, tpl := range trustedPolicy.Templates {
		collectItemCredFiles(tpl.Items, trustedCreds)
	}
	if current != nil {
		collectCredFiles(current.Hosts, trustedCreds)
	}
	draftCreds := newCredFileSet()
	collectCredFiles(draftPolicy.Hosts, draftCreds)
	for _, tpl := range draftPolicy.Templates {
		collectItemCredFiles(tpl.Items, draftCreds)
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
	if candidate.Snapshot != nil {
		expanded := newCredFileSet()
		collectCredFiles(candidate.Snapshot.Hosts, expanded)
		for resolved := range expanded.psk {
			if !trustedCreds.psk[resolved] {
				cleanup()
				return nil, nil, fmt.Errorf("展开后的 PSK 凭据文件路径未在服务端已有配置中授权")
			}
		}
		for resolved := range expanded.snmp {
			if !trustedCreds.snmp[resolved] && !isManagedConsoleSNMPSecret(baseDir, resolved) {
				cleanup()
				return nil, nil, fmt.Errorf("展开后的 SNMP 凭据文件路径未在服务端已有配置中授权")
			}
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
		}
	}
	return p, candidate, p.ValidationError()
}
func (g *Gateway) publishConsole(ctx context.Context, d consoleDraft, expected string, confirmDataway bool) (assessment.Preview, error) {
	before, err := config.ReadSourceFile(g.Config.Path)
	if err != nil {
		return assessment.Preview{}, err
	}
	if assessment.Hash(string(before)) != d.BaseDigest {
		return assessment.Preview{}, fmt.Errorf("源配置已被其他操作修改，请重新载入并合并草稿")
	}
	p, _, err := g.consolePreview(ctx, d)
	if err != nil {
		return p, err
	}
	if expected == "" || expected != p.PlanHash {
		return p, fmt.Errorf("预览已过期，请重新预览后发布")
	}
	if p.NoChanges {
		return p, fmt.Errorf("配置未发生变化，无需重复发布")
	}
	if len(p.RestartRequired) > 0 {
		return p, fmt.Errorf("启动字段发生变化，需要重启，不能从控制台热发布")
	}
	if p.DatawayChange != nil {
		if p.DatawayChange.Retarget && !confirmDataway {
			return p, fmt.Errorf("请确认未确认的积压及后续数据将使用新 DataWay 目标，在途请求可能仍向原目标完成")
		}
		if _, err = dataway.ReadToken(p.DatawayChange.After.TokenFile); err != nil {
			return p, err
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
	if err = consoleAtomic(g.Config.Path, payload, info.Mode().Perm()); err != nil {
		restored := true
		currentSource, readErr := config.ReadSourceFile(g.Config.Path)
		if readErr == nil && string(currentSource) == string(payload) {
			if restoreErr := consoleAtomic(g.Config.Path, before, info.Mode().Perm()); restoreErr != nil {
				return p, fmt.Errorf("源文件写入失败且恢复失败: %w", restoreErr)
			}
		} else if readErr != nil || string(currentSource) != string(before) {
			restored = false
		}
		if restored {
			_ = os.Remove(historyPath)
		}
		return p, err
	}
	p, err = g.reloadLocked(ctx, g.Config.Path, expected)
	if err != nil {
		// Do not overwrite an external edit that arrived while the candidate was checked.
		restored := true
		current, readErr := config.ReadSourceFile(g.Config.Path)
		if readErr == nil && string(current) == string(payload) {
			if restoreErr := consoleAtomic(g.Config.Path, before, info.Mode().Perm()); restoreErr != nil {
				return p, fmt.Errorf("发布失败且源文件恢复失败: %w", restoreErr)
			}
		} else if readErr != nil || string(current) != string(before) {
			restored = false
		}
		if restored {
			_ = os.Remove(historyPath)
		}
		return p, err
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

// New records put all four metadata fields before the restore payload. Read
// only the prefix into a stack buffer. Legacy records can put fields after "before".
func readReleaseSummary(path string) (consoleReleaseSummary, error) {
	var summary consoleReleaseSummary
	f, err := os.Open(path)
	if err != nil {
		return summary, err
	}
	defer f.Close()
	var buf [512]byte
	n, readErr := f.Read(buf[:])
	if readErr != nil && readErr != io.EOF {
		return summary, readErr
	}
	if fast, ok := scanReleaseSummaryPrefix(buf[:n]); ok {
		return fast, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return summary, err
	}
	err = json.NewDecoder(f).Decode(&summary)
	return summary, err
}

func scanReleaseSummaryPrefix(b []byte) (consoleReleaseSummary, bool) {
	var summary consoleReleaseSummary
	skipWS := func(i int) int {
		for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
			i++
		}
		return i
	}
	scanSimple := func(i int) ([]byte, int, bool) {
		if i >= len(b) || b[i] != '"' {
			return nil, 0, false
		}
		start := i + 1
		for j := start; j < len(b); j++ {
			c := b[j]
			if c == '"' {
				return b[start:j], j + 1, true
			}
			if c == '\\' || c < 0x20 {
				return nil, 0, false
			}
		}
		return nil, 0, false
	}
	i := skipWS(0)
	if i >= len(b) || b[i] != '{' {
		return summary, false
	}
	i = skipWS(i + 1)
	if i >= len(b) {
		return summary, false
	}
	if b[i] == '}' {
		return summary, skipWS(i+1) == len(b)
	}
	seen := uint8(0)
	for {
		k, next, ok := scanSimple(i)
		if !ok {
			return summary, false
		}
		i = skipWS(next)
		if i >= len(b) || b[i] != ':' {
			return summary, false
		}
		i = skipWS(i + 1)
		switch string(k) {
		case "id":
			v, next, ok := scanSimple(i)
			if !ok {
				return summary, false
			}
			summary.ID = string(v)
			seen |= 1
			i = next
		case "at":
			v, next, ok := scanSimple(i)
			if !ok {
				return summary, false
			}
			summary.At = string(v)
			seen |= 2
			i = next
		case "revision":
			start := i
			if i < len(b) && b[i] == '-' {
				i++
			}
			digits := i
			for i < len(b) && b[i] >= '0' && b[i] <= '9' {
				i++
			}
			if i == digits || i >= len(b) {
				return summary, false
			}
			rev, err := strconv.ParseInt(string(b[start:i]), 10, 64)
			if err != nil {
				return summary, false
			}
			summary.Revision = rev
			seen |= 4
		case "published":
			if i+4 <= len(b) && string(b[i:i+4]) == "true" {
				summary.Published = true
				i += 4
			} else if i+5 <= len(b) && string(b[i:i+5]) == "false" {
				summary.Published = false
				i += 5
			} else {
				return summary, false
			}
			seen |= 8
		default:
			return summary, false
		}
		i = skipWS(i)
		if i >= len(b) {
			return summary, false
		}
		if seen == 0x0f && (b[i] == ',' || b[i] == '}') {
			return summary, true
		}
		if b[i] == '}' {
			return summary, skipWS(i+1) == len(b)
		}
		if b[i] != ',' {
			return summary, false
		}
		i = skipWS(i + 1)
	}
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
func consoleEffective(candidate *assessment.Candidate) any {
	if candidate == nil || candidate.Merged == nil {
		return nil
	}
	c := candidate.Merged
	hosts := []config.Host{}
	for _, host := range c.Hosts {
		expanded, err := c.ExpandHostRedacted(host)
		if err != nil {
			expanded = host
		}
		expanded.DeclaredMacroKeys = nil
		expanded.DiscoveryMacros = nil
		expanded.DiscoveryDefinition = nil
		expanded.DiscoveryIdentity = ""
		hosts = append(hosts, expanded)
	}
	return map[string]any{"hosts": hosts, "templates": c.Templates, "correlations": c.Correlations}
}
