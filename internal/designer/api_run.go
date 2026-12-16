package designer

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"unionstudiodesigner/internal/preview"
	"unionstudiodesigner/internal/scaffold"
)

// handleRunGet 返回预览状态：跑没跑、端口、日志、帧、可跳转的错误位置。
func (m *Module) handleRunGet(w http.ResponseWriter, r *http.Request) {
	ws, unit := query(r, "ws"), query(r, "unit")
	if _, _, _, err := m.target(ws, unit); err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s := m.pv.Get(runKey(ws, unit))
	if s == nil {
		writeJSON(w, http.StatusOK, map[string]any{"running": false, "status": "idle", "logs": []string{}, "frames": []any{}})
		return
	}
	snap := s.Snapshot()
	writeJSON(w, http.StatusOK, runView(ws, unit, snap))
}

// handleRunStart 先构建、再在沙箱里拉起预览。debug 只是把同一套托管流程
// 标成调试：日志与错误位置更完整地留在面板里，进程仍然独立于设计器。
func (m *Module) handleRunStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS    string `json:"ws"`
		Unit  string `json:"unit"`
		Debug bool   `json:"debug"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	_, _, dir, err := m.target(req.WS, req.Unit)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	st := m.idx.CheckUnit(dir)
	if st.Manifest == nil {
		fail(w, http.StatusBadRequest, "invalid_manifest", "plugin.json 有问题，先修好再运行")
		return
	}
	mf := st.Manifest
	if mf.Entry == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": "纯页面插件没有进程可运行：它由平台直接渲染，不需要预览进程",
		})
		return
	}
	if err := scaffold.EnsureGoMod(dir, mf.ID, m.opts.USRoot); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "修 go.mod 失败：" + err.Error()})
		return
	}
	if err := scaffold.EnsureEntry(dir, mf); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "修入口失败：" + err.Error()})
		return
	}
	if msg := userMainBlock(dir); msg != "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": msg})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Second)
	defer cancel()
	build := m.run.BuildPlugin(ctx, dir, mf)
	if !build.OK {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "build": build, "error": "构建失败，未运行"})
		return
	}

	ports := map[string]int{}
	if mf.Service != nil {
		for _, p := range mf.Service.Ports {
			port := p.Default
			if port <= 0 {
				port = freePort()
			}
			ports[p.Name] = port
		}
	}
	cfg := map[string]string{}
	for _, f := range mf.Config {
		cfg[f.Key] = f.Default
	}
	s := m.pv.Start(preview.Options{
		Key:     runKey(req.WS, req.Unit),
		Exe:     filepath.Join(dir, filepath.FromSlash(mf.Entry)),
		UnitDir: dir,
		Dir:     filepath.Join(m.opts.Root, ".designer", "preview", preview.Slug(req.WS+"-"+req.Unit)),
		Kind:    mf.Kind,
		Ports:   ports,
		Config:  cfg,
		ID:      mf.ID,
		Debug:   req.Debug,
	})
	snap := s.Snapshot()
	out := runView(req.WS, req.Unit, snap)
	out["ok"] = snap.Running
	out["build"] = build
	writeJSON(w, http.StatusOK, out)
}

// handleRunStop 停止预览。
func (m *Module) handleRunStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Unit string `json:"unit"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	m.pv.Stop(runKey(req.WS, req.Unit))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePreviewProxy 把服务型插件的页面反代到设计器域名下，面板里直接内嵌。
func (m *Module) handlePreviewProxy(w http.ResponseWriter, r *http.Request) {
	ws, unit := r.PathValue("ws"), r.PathValue("unit")
	s := m.pv.Get(runKey(ws, unit))
	if s == nil {
		http.Error(w, "预览没有运行", http.StatusBadGateway)
		return
	}
	port := s.Port()
	if port <= 0 {
		http.Error(w, "预览还没有可用的端口", http.StatusBadGateway)
		return
	}
	rest := r.PathValue("rest")
	target := &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port), Path: "/" + rest, RawQuery: r.URL.RawQuery}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, v := range r.Header {
		switch strings.ToLower(k) {
		case "host", "connection", "accept-encoding", "content-length":
			continue
		}
		req.Header[k] = v
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		http.Error(w, "预览进程没有响应："+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		switch strings.ToLower(k) {
		case "content-length", "content-encoding", "transfer-encoding", "connection":
			continue
		}
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func runKey(ws, unit string) string { return ws + "|" + unit }

// runView 拼一份界面要的状态：URL 只在服务型插件真有端口时给。
func runView(ws, unit string, snap preview.Snapshot) map[string]any {
	out := map[string]any{
		"ws": ws, "unit": unit,
		"running": snap.Running, "status": snap.Status, "debug": snap.Debug,
		"pid": snap.PID, "port": snap.Port, "ports": snap.Ports,
		"started_ms": snap.StartedMS, "exe": snap.Exe, "error": snap.Error,
		"exit_code": snap.ExitCode, "heartbeats": snap.Heartbeats,
		"logs": snap.Logs, "frames": snap.Frames, "locations": snap.Locations,
	}
	if snap.Port > 0 {
		out["url"] = "/designer/preview/" + url.PathEscape(ws) + "/" + url.PathEscape(unit) + "/"
	}
	return out
}
