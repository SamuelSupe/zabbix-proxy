package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"zabbix-proxy/internal/assessment"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/dataway"
	"zabbix-proxy/internal/engine"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/snmp"
	"zabbix-proxy/internal/webui"
)

var releaseID = regexp.MustCompile(`^[0-9]{1,24}$`)

func (g *Gateway) mountConsole(mux *http.ServeMux) {
	if !g.Config.Console.Enabled {
		return
	}
	mux.Handle("GET /{$}", http.RedirectHandler("/console/#/dashboard", http.StatusFound))
	api := http.HandlerFunc(g.consoleAPI)
	static := http.StripPrefix("/console/", webui.Handler())
	mux.Handle("/console/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self' https://api.github.com https://raw.githubusercontent.com; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.URL.Path == "/console/api/session" && r.Method == "POST" {
			g.consoleSession(w, r)
			return
		}
		if len(r.URL.Path) >= 13 && r.URL.Path[:13] == "/console/api/" {
			if !g.consoleAuthenticated(r) {
				consoleError(w, 401, fmt.Errorf("请先登录控制台"))
				return
			}
			if r.Method != "GET" && !g.consoleOrigin(r) {
				consoleError(w, 403, fmt.Errorf("same-origin request required"))
				return
			}
			api.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		static.ServeHTTP(w, r)
	}))
}
func (g *Gateway) consoleAPI(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if r.URL.Path == "/console/api/session" && r.Method == "DELETE" {
		g.revokeConsoleSession(r)
		http.SetCookie(w, &http.Cookie{Name: consoleCookie, Path: "/console/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || strings.HasPrefix(g.Config.Console.Origin, "https://")})
		consoleJSON(w, 200, map[string]bool{"authenticated": false})
		return
	}
	if r.Method == "GET" {
		switch r.URL.Path {
		case "/console/api/dashboard":
			g.history.RLock()
			samples := append([]dashboardSample{}, g.history.samples...)
			g.history.RUnlock()
			consoleJSON(w, 200, samples)
			return
		case "/console/api/market", "/console/api/market-file":
			if g.catalog == nil {
				consoleError(w, 503, fmt.Errorf("模板目录尚未加载"))
				return
			}
			if r.URL.Path == "/console/api/market" {
				consoleJSON(w, 200, g.catalog.List())
				return
			}
			b, err := g.catalog.Read(r.URL.Query().Get("version"), r.URL.Query().Get("path"))
			if err != nil {
				consoleError(w, 404, fmt.Errorf("模板不可用"))
				return
			}
			consoleJSON(w, 200, map[string]string{"content": string(b)})
			return
		}
	}
	if r.Method == "POST" && r.URL.Path == "/console/api/restart-listeners" {
		g.consoleMu.Lock()
		defer g.consoleMu.Unlock()
		saved, err := g.loadOperations()
		if err != nil || g.restart == nil {
			consoleError(w, 409, fmt.Errorf("当前实例不能重启监听"))
			return
		}
		active := g.ops.active
		active.Report = saved.Report
		active.ReportLogs = saved.ReportLogs
		if active == saved {
			consoleError(w, 409, fmt.Errorf("没有待应用的监听更改"))
			return
		}
		if err = checkListenerChange(active, saved); err != nil {
			consoleError(w, 422, err)
			return
		}
		consoleJSON(w, 202, map[string]bool{"restarting": true})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case g.restart <- struct{}{}:
		default:
		}
		return
	}
	if r.URL.Path == "/console/api/listeners" {
		g.operationsAPI(w, r)
		return
	}
	if r.URL.Path == "/console/api/upload-logs" && r.Method == "POST" {
		if !g.ops.standalone {
			consoleError(w, 400, fmt.Errorf("当前仅支持独立 Proxy 的进程日志"))
			return
		}
		n, err := g.uploadLogs(ctx)
		if err != nil {
			consoleError(w, 503, err)
			return
		}
		consoleJSON(w, 200, map[string]int{"queued": n})
		return
	}
	if r.URL.Path == "/console/api/status" && r.Method == "GET" {
		status, err := g.Store.Status(ctx)
		if err != nil {
			consoleError(w, 503, err)
			return
		}
		consoleJSON(w, 200, map[string]any{"configuration": g.ConfigurationStatus(ctx), "queues": status, "zabbix_forward": g.ForwardStatus()})
		return
	}
	if r.URL.Path == "/console/api/active" && r.Method == "GET" {
		snap, err := g.Store.ActiveSnapshotView(ctx)
		if err != nil {
			consoleError(w, 503, err)
			return
		}
		consoleJSON(w, 200, assessment.ActiveReport(snap))
		return
	}
	var request struct {
		Zabbix         *config.API           `json:"zabbix"`
		ZabbixForward  *config.ZabbixForward `json:"zabbix_forward"`
		UpdateZabbix   *bool                 `json:"update_zabbix"`
		UpdateForward  bool                  `json:"update_forward"`
		Query          string                `json:"query"`
		Expected       string                `json:"expected"`
		PlanHash       string                `json:"plan_hash"`
		Document       map[string]any        `json:"document"`
		PromToken      string                `json:"prometheus_token"`
		Content        string                `json:"content"`
		Release        string                `json:"release"`
		Host           string                `json:"host"`
		Item           config.Item           `json:"item"`
		Samples        []engine.TestSample   `json:"samples"`
		Dataway        *config.Dataway       `json:"dataway"`
		Restart        bool                  `json:"restart"`
		ConfirmDataway bool                  `json:"confirm_dataway"`
	}
	releases := r.Method == http.MethodGet && r.URL.Path == "/console/api/releases"
	workspace := r.Method == http.MethodGet && r.URL.Path == "/console/api/workspace"
	if !releases && !workspace {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			consoleError(w, 400, fmt.Errorf("invalid console request: %w", err))
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			consoleError(w, 400, fmt.Errorf("trailing JSON"))
			return
		}
	}
	g.consoleMu.Lock()
	unlock := sync.OnceFunc(g.consoleMu.Unlock)
	defer unlock()
	if releases {
		releases, err := g.consoleReleases()
		unlock()
		if err != nil {
			consoleError(w, 500, err)
			return
		}
		consoleJSON(w, 200, releases)
		return
	}
	draft, err := g.consoleDraft()
	if err != nil {
		consoleError(w, 500, err)
		return
	}
	if workspace {
		unlock()
		candidate, cleanup, err := g.prepareConsole(ctx, draft)
		if err != nil {
			consoleJSON(w, 200, map[string]any{"draft": redactConsoleDraft(draft), "configuration": g.ConfigurationStatus(ctx), "error": err.Error()})
			return
		}
		defer cleanup()
		consoleJSON(w, 200, map[string]any{"draft": redactConsoleDraft(draft), "effective": consoleEffective(candidate), "report": candidate.Report, "configuration": g.ConfigurationStatus(ctx)})
		return
	}
	if request.Expected == "" || request.Expected != draft.Revision {
		consoleError(w, 409, fmt.Errorf("草稿已变化，请重新载入后再操作"))
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "PUT /console/api/zabbix":
		updateAPI := request.UpdateZabbix == nil || *request.UpdateZabbix
		err = g.saveConsoleZabbixSettings(ctx, draft, updateAPI, request.Zabbix, request.Content, request.UpdateForward, request.ZabbixForward)
	case "PUT /console/api/zabbix-forward":
		err = g.saveConsoleZabbixSettings(ctx, draft, false, nil, "", true, request.ZabbixForward)
	case "POST /console/api/zabbix-forward-test":
		if request.ZabbixForward == nil {
			consoleError(w, 400, fmt.Errorf("Zabbix forward configuration is required"))
			return
		}
		settings, testErr := g.consoleZabbixForward(ctx, *request.ZabbixForward, true)
		if testErr != nil {
			consoleError(w, 422, testErr)
			return
		}
		unlock()
		result, testErr := g.forwarder.Probe(ctx, settings, request.Host)
		if testErr != nil {
			consoleError(w, 422, testErr)
			return
		}
		consoleJSON(w, 200, result)
		return
	case "POST /console/api/zabbix-test":
		if request.Zabbix == nil {
			consoleError(w, 400, fmt.Errorf("Zabbix configuration is required"))
			return
		}
		settings, token, testErr := g.consoleZabbix(*request.Zabbix, request.Content, false)
		if testErr != nil {
			consoleError(w, 422, testErr)
			return
		}
		activeURL := ""
		if source := g.source.Load(); source != nil && source.API != nil {
			activeURL = source.API.URL
		}
		if err := g.allowConsoleProbe(settings.URL, activeURL); err != nil {
			consoleError(w, 422, err)
			return
		}
		unlock()
		result, testErr := config.ProbeAPI(ctx, settings, token, request.Query)
		if testErr != nil {
			consoleError(w, 422, testErr)
			return
		}
		consoleJSON(w, 200, result)
		return
	case "POST /console/api/zabbix-refresh":
		if draft.Saved || draft.Conflict {
			consoleError(w, 409, fmt.Errorf("请先发布或放弃已保存草稿，再读取生效连接的最新配置"))
			return
		}
		source := g.source.Load()
		if source == nil || source.API == nil {
			consoleError(w, 422, fmt.Errorf("尚未启用 Zabbix Server 同步"))
			return
		}
		beforeRev := g.ConfigurationStatus(ctx).ActiveRevision
		unlock()
		preview, _, previewErr := g.consolePreview(ctx, draft)
		g.reloadMu.Lock()
		if g.ConfigurationStatus(ctx).ActiveRevision == beforeRev {
			_, _ = g.recordStage(preview, previewErr)
		}
		g.reloadMu.Unlock()
		if previewErr != nil && preview.Report.SchemaVersion == 0 {
			consoleError(w, 422, previewErr)
			return
		}
		consoleJSON(w, 200, preview)
		return
	case "PUT /console/api/targets":
		if request.Dataway == nil {
			consoleError(w, 400, fmt.Errorf("转发目标配置不能为空"))
			return
		}
		unlock()
		if err = g.applyTargets(ctx, draft, *request.Dataway, request.Content, request.PromToken, request.ConfirmDataway); err != nil {
			consoleError(w, 409, err)
			return
		}
		consoleJSON(w, 200, map[string]bool{"applied": true})
		return
	case "PUT /console/api/dataway":
		if request.Dataway == nil {
			consoleError(w, 400, fmt.Errorf("dataway configuration is required"))
			return
		}
		err = g.saveConsoleDataway(draft, *request.Dataway, request.Content)
	case "POST /console/api/dataway-test":
		if request.Dataway == nil {
			consoleError(w, 400, fmt.Errorf("dataway configuration is required"))
			return
		}
		request.Dataway.Disabled = false
		c, token, testErr := g.consoleDestination(*request.Dataway, request.Content)
		if testErr != nil {
			consoleError(w, 422, testErr)
			return
		}
		if err := g.allowConsoleProbe(c.URL, g.sender.Configuration().URL); err != nil {
			consoleError(w, 422, err)
			return
		}
		unlock()
		probe := dataway.New(nil, c)
		defer probe.CloseIdleConnections()
		results, testErr := probe.Probe(ctx, c, token)
		if testErr != nil {
			consoleError(w, 422, testErr)
			return
		}
		consoleJSON(w, 200, results)
		return
	case "PUT /console/api/workspace":
		if request.Document == nil {
			consoleError(w, 400, fmt.Errorf("configuration document is required"))
			return
		}
		restoreRedactedDraftSecrets(request.Document, draft.Document)
		draft.Document = request.Document
		err = g.protectSNMPCredentials(draft.Document)
		if err == nil {
			err = g.saveConsoleDraft(draft)
		}
	case "DELETE /console/api/workspace":
		err = os.Remove(filepath.Join(g.consoleDir(), "draft.json"))
		if os.IsNotExist(err) {
			err = nil
		}
	case "POST /console/api/preview":
		unlock()
		p, _, previewErr := g.consolePreview(ctx, draft)
		if previewErr != nil && p.Report.SchemaVersion == 0 {
			consoleError(w, 422, previewErr)
			return
		}
		consoleJSON(w, 200, p)
		return
	case "POST /console/api/publish":
		unlock()
		p, publishErr := g.publishWithRestart(ctx, draft, request.PlanHash, request.ConfirmDataway, request.Restart)
		if publishErr != nil {
			consoleJSON(w, 409, map[string]any{"error": publishErr.Error(), "preview": p})
			return
		}
		consoleJSON(w, 200, p)
		if request.Restart && len(p.RestartRequired) > 0 {
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case g.restart <- struct{}{}:
			default:
			}
		}
		return
	case "POST /console/api/restore":
		if !releaseID.MatchString(request.Release) {
			consoleError(w, 400, fmt.Errorf("invalid release"))
			return
		}
		b, readErr := os.ReadFile(filepath.Join(g.consoleDir(), "releases", request.Release+".json"))
		if readErr != nil {
			consoleError(w, 404, fmt.Errorf("release not found"))
			return
		}
		var release consoleRelease
		if err = json.Unmarshal(b, &release); err != nil {
			break
		}
		draft.Document = nil
		if err = yaml.Unmarshal(release.Before, &draft.Document); err != nil {
			break
		}
		source, readErr := config.ReadSourceFile(g.Config.Path)
		if readErr != nil {
			err = readErr
			break
		}
		draft.BaseDigest = assessment.Hash(string(source))
		err = g.protectSNMPCredentials(draft.Document)
		if err == nil {
			err = g.saveConsoleDraft(draft)
		}
	case "POST /console/api/import":
		part := &config.Config{}
		if err = part.ImportBytes([]byte(request.Content)); err != nil {
			break
		}
		if len(part.Diagnostics) > 0 {
			err = fmt.Errorf("导出包含不支持的配置: %s", part.Diagnostics[0].Message)
			break
		}
		if configHasSecretMacroMarker(part) {
			err = fmt.Errorf("导入配置包含 Vault 或密文宏，必须通过服务端配置文件管理")
			break
		}
		// Keep the original export and its field presence rather than serializing
		// normalized objects, which would turn defaults into explicit overrides.
		name := ".console-imports/" + assessment.Hash(request.Content) + ".yaml"
		if err = consoleAtomic(filepath.Join(filepath.Dir(g.Config.Path), name), []byte(request.Content), 0600); err != nil {
			break
		}
		imports, _ := draft.Document["imports"].([]any)
		found := false
		for _, existing := range imports {
			if existing == name {
				found = true
			}
		}
		if !found {
			imports = append(imports, name)
		}
		draft.Document["imports"] = imports
		err = g.saveConsoleDraft(draft)
	case "POST /console/api/test", "POST /console/api/collect":
		unlock()
		candidate, cleanup, prepErr := g.prepareConsole(ctx, draft)
		if prepErr != nil {
			consoleError(w, 422, prepErr)
			return
		}
		defer cleanup()
		if candidate.Merged == nil {
			consoleError(w, 422, fmt.Errorf("configuration cannot be resolved"))
			return
		}
		for _, source := range candidate.Merged.Hosts {
			if source.Name != request.Host {
				continue
			}
			redactedHost, expandErr := candidate.Merged.ExpandHostRedacted(source)
			if expandErr != nil {
				consoleError(w, 422, expandErr)
				return
			}
			var secrets []string
			if r.URL.Path == "/console/api/collect" {
				if request.Item.Mode != "snmp" {
					consoleError(w, 422, fmt.Errorf("仅支持 SNMP 只读采集测试"))
					return
				}
				active, activeErr := g.Store.ActiveSnapshotView(ctx)
				if activeErr != nil {
					consoleError(w, 503, activeErr)
					return
				}
				liveHost, liveErr := candidate.Merged.ExpandHostContext(ctx, source)
				if liveErr != nil {
					consoleError(w, 422, liveErr)
					return
				}
				if err := config.ExpandSNMP(&liveHost, candidate.Merged.Base); err != nil {
					consoleError(w, 422, err)
					return
				}
				if err := g.validateExpandedSNMPFiles(active, liveHost); err != nil {
					consoleError(w, 422, err)
					return
				}
				secrets = collectConsoleHostSecrets(candidate.Merged, liveHost)
				item := request.Item
				if item.Timeout == "" {
					item.Timeout = "3s"
				}
				if err := config.ExpandItem(&item, redactedHost.Macros, redactedHost.Name, redactedHost.MacroPriority); err != nil {
					consoleError(w, 422, scrubConsoleError(err, secrets))
					return
				}
				targetIface, ifaceErr := config.SNMPForItem(liveHost, item)
				if ifaceErr != nil {
					consoleError(w, 422, scrubConsoleError(ifaceErr, secrets))
					return
				}
				if err := allowConsoleSNMPTarget(active, targetIface); err != nil {
					consoleError(w, 422, err)
					return
				}
				probe, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				result := snmp.Collect(probe, liveHost, []config.Item{item}, 1<<20)[0]
				if result.Err != nil {
					consoleError(w, 422, scrubConsoleError(result.Err, secrets))
					return
				}
				request.Samples = []engine.TestSample{{Value: result.Value, Clock: float64(time.Now().Unix())}}
			}
			results, testErr := engine.TestItem(native.WithoutScriptHTTP(ctx), redactedHost, request.Item, request.Samples)
			if testErr != nil {
				consoleError(w, 422, scrubConsoleError(testErr, secrets))
				return
			}
			scrubConsoleTestResults(results, secrets)
			consoleJSON(w, 200, results)
			return
		}
		consoleError(w, 404, fmt.Errorf("host not found"))
		return
	default:
		consoleError(w, 404, fmt.Errorf("console route not found"))
		return
	}
	if err != nil {
		consoleError(w, 422, err)
		return
	}
	next, err := g.consoleDraft()
	if err != nil {
		consoleError(w, 500, err)
		return
	}
	consoleJSON(w, 200, redactConsoleDraft(next))
}
