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
	b, err := yaml.Marshal(d.Document)
	if err != nil {
		return nil, nil, err
	}
	var destinations struct {
		Dataway config.Dataway `yaml:"dataway"`
		Zabbix  *config.API    `yaml:"zabbix_api"`
	}
	if err := yaml.Unmarshal(b, &destinations); err != nil {
		return nil, nil, err
	}
	if destinations.Dataway.TokenFile != "" {
		active := g.sender.Configuration()
		if _, err := g.consoleTokenPath("dataway", strings.TrimRight(destinations.Dataway.URL, "/"), destinations.Dataway.TokenFile, active.URL, active.TokenFile); err != nil {
			return nil, nil, err
		}
	}
	if destinations.Zabbix != nil {
		settings, _, err := g.consoleZabbix(*destinations.Zabbix, "", true)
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
	current, err := g.baseline(ctx)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return g.prepare(ctx, f.Name(), current), cleanup, nil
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
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()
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
	release := consoleRelease{consoleReleaseSummary: consoleReleaseSummary{ID: fmt.Sprintf("%d", time.Now().UnixNano()), At: time.Now().UTC().Format(time.RFC3339)}, Before: before}
	historyPath := filepath.Join(g.consoleDir(), "releases", release.ID+".json")
	record, _ := json.Marshal(release)
	if err = consoleAtomic(historyPath, record, 0600); err != nil {
		return p, err
	}
	if err := g.pruneConsoleReleases(); err != nil {
		return p, err
	}
	currentSource, err := config.ReadSourceFile(g.Config.Path)
	if err != nil || assessment.Hash(string(currentSource)) != d.BaseDigest {
		return p, fmt.Errorf("源配置在校验期间发生变化，请重新载入后再发布")
	}
	if err = consoleAtomic(g.Config.Path, payload, info.Mode().Perm()); err != nil {
		currentSource, readErr := config.ReadSourceFile(g.Config.Path)
		if readErr == nil && string(currentSource) == string(payload) {
			if restoreErr := consoleAtomic(g.Config.Path, before, info.Mode().Perm()); restoreErr != nil {
				return p, fmt.Errorf("源文件写入失败且恢复失败: %w", restoreErr)
			}
		}
		return p, err
	}
	p, err = g.reloadLocked(ctx, g.Config.Path, expected)
	if err != nil {
		// Do not overwrite an external edit that arrived while the candidate was checked.
		current, readErr := config.ReadSourceFile(g.Config.Path)
		if readErr == nil && string(current) == string(payload) {
			if restoreErr := consoleAtomic(g.Config.Path, before, info.Mode().Perm()); restoreErr != nil {
				return p, fmt.Errorf("发布失败且源文件恢复失败: %w", restoreErr)
			}
		}
		return p, err
	}
	release.Published = true
	release.Revision = g.ConfigurationStatus(ctx).ActiveRevision
	record, _ = json.Marshal(release)
	if err = consoleAtomic(historyPath, record, 0600); err != nil {
		p.Error = "配置已生效，但发布记录完成标记写入失败"
	}
	// Cleanup failure must not turn a committed publication into an apparent failure.
	if err = os.Remove(filepath.Join(g.consoleDir(), "draft.json")); err != nil && !os.IsNotExist(err) {
		p.Error = "配置已生效，但草稿文件清理失败，请重新载入"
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
	for _, name := range names[min(len(names), retainedConsoleReleases):] {
		if err := os.Remove(filepath.Join(g.consoleDir(), "releases", name)); err != nil {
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
// only the prefix. Legacy records can put the publication flag after "before".
func readReleaseSummary(path string) (consoleReleaseSummary, error) {
	var summary consoleReleaseSummary
	f, err := os.Open(path)
	if err != nil {
		return summary, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return summary, fmt.Errorf("invalid console release header")
	}
	fields := map[string]any{"id": &summary.ID, "at": &summary.At, "revision": &summary.Revision, "published": &summary.Published}
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return summary, err
		}
		name, _ := field.(string)
		dest, ok := fields[name]
		if !ok {
			if _, err := f.Seek(0, 0); err != nil {
				return summary, err
			}
			err = json.NewDecoder(f).Decode(&summary)
			return summary, err
		}
		if err := d.Decode(dest); err != nil {
			return summary, err
		}
		delete(fields, name)
		if len(fields) == 0 {
			return summary, nil
		}
	}
	_, err = d.Token()
	return summary, err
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
