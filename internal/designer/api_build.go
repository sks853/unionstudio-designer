package designer

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"unionstudio/platform/plugin"

	"unionstudio/platform/plugin/buildx"
	"unionstudiodesigner/internal/scaffold"
)

// handleBuild 编译单元。纯页面插件没有进程，直接返回"无需构建"。
func (m *Module) handleBuild(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Unit string `json:"unit"`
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
		fail(w, http.StatusBadRequest, "invalid_manifest", "plugin.json 有问题，先修好再构建")
		return
	}
	if st.Manifest.Entry == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "纯页面插件没有入口程序，无需构建", "ms": 0})
		return
	}
	// 每次构建前修一次 go.mod：单元可能被复制过，replace 的相对路径要重算。
	if err := scaffold.EnsureGoMod(dir, st.Manifest.ID, m.opts.USRoot); err != nil {
		fail(w, http.StatusInternalServerError, "gomod_failed", err.Error())
		return
	}
	// 入口文件归设计器所有：作者误改或误删都在构建前拉回正轨。
	if err := scaffold.EnsureEntry(dir, st.Manifest); err != nil {
		fail(w, http.StatusInternalServerError, "entry_failed", err.Error())
		return
	}
	if msg := userMainBlock(dir); msg != "" {
		fail(w, http.StatusBadRequest, "user_main", msg)
		return
	}
	res := m.run.BuildPlugin(r.Context(), dir, st.Manifest)
	writeJSON(w, http.StatusOK, res)
}

// handlePublish 构建并发布一个可安装的插件包（.usp，zip 容器）到单元的 .designer 目录。
func (m *Module) handlePublish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Unit string `json:"unit"`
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
		fail(w, http.StatusBadRequest, "invalid_manifest", "plugin.json 有问题，先修好再发布")
		return
	}
	build := buildx.Result{OK: true}
	if st.Manifest.Entry != "" {
		if err := scaffold.EnsureGoMod(dir, st.Manifest.ID, m.opts.USRoot); err != nil {
			fail(w, http.StatusInternalServerError, "gomod_failed", err.Error())
			return
		}
		if err := scaffold.EnsureEntry(dir, st.Manifest); err != nil {
			fail(w, http.StatusInternalServerError, "entry_failed", err.Error())
			return
		}
		if msg := userMainBlock(dir); msg != "" {
			fail(w, http.StatusBadRequest, "user_main", msg)
			return
		}
		build = m.run.BuildPlugin(r.Context(), dir, st.Manifest)
		if !build.OK {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "build": build, "error": "构建失败，未发布"})
			return
		}
	}
	out := filepath.Join(dir, ".designer", st.Manifest.ID+"-"+versionOr(st.Manifest.Version)+".usp")
	path, size, err := buildx.Package(buildx.PackageOptions{
		UnitDir: dir, ID: st.Manifest.ID, Entry: st.Manifest.Entry, OutPath: out,
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, "package_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "build": build,
		"package": map[string]any{"path": path, "size": size},
	})
}

// handleInstall 把单元装进本实例的插件池：构建 → 打包 → 调管理接口安装 → 常驻插件启动。
func (m *Module) handleInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Unit string `json:"unit"`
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
		fail(w, http.StatusBadRequest, "invalid_manifest", "plugin.json 有问题，先修好再安装")
		return
	}
	mf := st.Manifest
	build := buildx.Result{OK: true}
	if mf.Entry != "" {
		if err := scaffold.EnsureGoMod(dir, mf.ID, m.opts.USRoot); err != nil {
			fail(w, http.StatusInternalServerError, "gomod_failed", err.Error())
			return
		}
		if err := scaffold.EnsureEntry(dir, mf); err != nil {
			fail(w, http.StatusInternalServerError, "entry_failed", err.Error())
			return
		}
		if msg := userMainBlock(dir); msg != "" {
			fail(w, http.StatusBadRequest, "user_main", msg)
			return
		}
		build = m.run.BuildPlugin(r.Context(), dir, mf)
		if !build.OK {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "build": build, "error": "构建失败，未安装"})
			return
		}
	}
	// 装到临时目录再上传：不在单元目录里留一个可能过期的安装包。
	tmp, err := os.CreateTemp("", "designer-"+mf.ID+"-*.usp")
	if err != nil {
		fail(w, http.StatusInternalServerError, "temp_failed", err.Error())
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)
	if _, _, err := buildx.Package(buildx.PackageOptions{
		UnitDir: dir, ID: mf.ID, Entry: mf.Entry, OutPath: tmpPath,
	}); err != nil {
		fail(w, http.StatusInternalServerError, "package_failed", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	installed, err := m.cli.Install(ctx, tmpPath)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "build": build, "error": err.Error()})
		return
	}
	out := map[string]any{"ok": true, "build": build, "install": installed}
	if mf.Kind == plugin.KindService {
		if svc, err := m.cli.Service(ctx, mf.ID, "start"); err == nil {
			out["service"] = svc
		} else {
			out["service_error"] = err.Error()
		}
	}
	if info, err := m.cli.Plugin(ctx, mf.ID); err == nil {
		out["plugin"] = info
	}
	writeJSON(w, http.StatusOK, out)
}

func versionOr(v string) string {
	if strings.TrimSpace(v) == "" {
		return "0.0.0"
	}
	return v
}
