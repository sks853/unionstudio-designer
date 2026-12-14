package designer

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"unionstudio/platform/plugin"
	"unionstudio/platform/web"

	"unionstudiodesigner/internal/scaffold"
	"unionstudiodesigner/internal/ui"
	"unionstudiodesigner/internal/workspace"
)

type unitView struct {
	workspace.Unit
	Kind   string `json:"kind"`
	Entry  string `json:"entry,omitempty"`
	Issues int    `json:"issues"`
	Exists bool   `json:"exists"`
}

type wsView struct {
	workspace.Ref
	Exists bool       `json:"exists"`
	Units  []unitView `json:"units"`
}

// handleState 是页面首屏与每次刷新拿到的全量快照。
func (m *Module) handleState(w http.ResponseWriter, r *http.Request) {
	goVer, goErr := m.goVersion(r.Context())
	refs := m.store.List()
	views := make([]wsView, 0, len(refs))
	for _, ref := range refs {
		v := wsView{Ref: ref, Units: []unitView{}}
		ws, err := workspace.Load(ref.Path)
		if err == nil {
			v.Exists = true
			v.Name = ws.Name
			v.Units = m.unitViews(ws)
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"root":         m.opts.Root,
		"version":      m.opts.Version,
		"commit":       m.opts.Commit,
		"us_root":      m.opts.USRoot,
		"go":           goVer,
		"go_error":     goErr,
		"active":       m.store.Active(),
		"workspaces":   views,
		"types":        unitTypes,
		"plugins_root": m.opts.PluginsRoot,
		"admin":        m.opts.SelfAdmin,
		"page":         "/p/designer",
		"boot_error":   m.bootErr,
		"index": map[string]any{
			"root":  m.idx.Root,
			"err":   m.idx.Err,
			"files": m.idx.Files,
			"stats": m.idx.Stats(),
			"pkgs":  m.idx.Pkgs,
		},
	})
}

func (m *Module) unitViews(ws *workspace.Workspace) []unitView {
	out := make([]unitView, 0, len(ws.Units))
	for _, u := range ws.Units {
		vv := unitView{Unit: u}
		dir, err := ws.UnitDir(&u)
		if err != nil {
			out = append(out, vv)
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			vv.Exists = true
			st := m.idx.CheckUnit(dir)
			// 卡片上的「问题」只算错误与警告，提示（例如还没构建）不计。
			for _, is := range st.Issues {
				if is.Level == "error" || is.Level == "warn" {
					vv.Issues++
				}
			}
			if st.Manifest != nil {
				vv.Kind = st.Manifest.Kind
				vv.Entry = st.Manifest.Entry
				if st.Manifest.Kind == plugin.KindOneshot && st.Manifest.Entry == "" {
					vv.Kind = "page"
				}
			}
		}
		out = append(out, vv)
	}
	return out
}

// handleWorkspaceCreate 新建一个工作区目录并登记。
func (m *Module) handleWorkspaceCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		fail(w, http.StatusBadRequest, "bad_params", "工程名称不能为空")
		return
	}
	parent := filepath.Join(m.opts.Root, "workspaces")
	ws, err := workspace.Create(parent, req.Name)
	if err != nil {
		fail(w, http.StatusInternalServerError, "create_failed", err.Error())
		return
	}
	if _, err := m.store.Register(ws.Root()); err != nil {
		fail(w, http.StatusInternalServerError, "register_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": refOf(ws.Root()), "path": ws.Root()})
}

// handleWorkspaceOpen 打开一个已有工程：可以给工程目录，也可以直接给 .uspp 文件。
func (m *Module) handleWorkspaceOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		fail(w, http.StatusBadRequest, "bad_params", "路径不能为空")
		return
	}
	// 选中工程文件与选中工程目录等价。
	path = workspace.DirOf(path)
	if !filepath.IsAbs(path) {
		// 相对路径先按实例根解析，再按 run\projects 解析：占位提示里两种写法都有人试。
		for _, base := range []string{m.opts.Root, filepath.Join(m.opts.Root, "projects")} {
			cand := filepath.Join(base, path)
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				path = cand
				break
			}
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(m.opts.Root, "projects", path)
		}
	}
	path = filepath.Clean(path)
	// 目录里没有 .uspp 但确实是插件工程（带 plugin.json）时直接收编：
	// 「打开工程」指向任何一个插件目录或它的旧元文件都能打开，不会得到空工程。
	if _, err := workspace.Load(path); err != nil {
		if _, aerr := workspace.Adopt(path); aerr != nil {
			fail(w, http.StatusBadRequest, "open_failed", err.Error())
			return
		}
	}
	// 已经登记过的目录直接返回它：重复「打开工程」不该报错，也不该多出一张卡片。
	for _, ref := range m.store.List() {
		if filepath.Clean(ref.Path) == path {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.ID, "path": ref.Path, "existing": true})
			return
		}
	}
	ws, err := m.store.Register(path)
	if err != nil {
		fail(w, http.StatusBadRequest, "open_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": refOf(ws.Root()), "path": ws.Root()})
}

// handleProjectCreate 新建一个「工程」。页面上的工程就是一个插件工程，
// 所以工作区与插件单元两步合一；插件建失败时把空工作区摘掉，不留垃圾。
func (m *Module) handleProjectCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		ID   string `json:"id"`
		Type string `json:"type"`
		Kind string `json:"kind"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	id := strings.TrimSpace(req.ID)
	if !reUnitID.MatchString(id) {
		fail(w, http.StatusBadRequest, "bad_params", "标识只能由字母、数字、_ 或 - 组成，长度 1..64")
		return
	}
	if name == "" {
		name = id
	}
	parent := filepath.Join(m.opts.Root, "projects")
	// 目录名必须等于插件 id（平台按目录名扫描），显示名另外记在元文件里。
	ws, err := workspace.Create(parent, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "create_failed", err.Error())
		return
	}
	ws.Name = name
	if err := ws.Save(); err != nil {
		fail(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	spec := scaffold.Spec{ID: id, Name: name, USRoot: m.opts.USRoot}
	switch req.Type {
	case workspace.UnitUSPage:
		spec.Kind = scaffold.KindPage
		spec.Description = "纯页面插件：只有清单与页面。"
	case "", workspace.UnitUSPlugin:
		spec.Kind = req.Kind
		if spec.Kind != scaffold.KindService {
			spec.Kind = scaffold.KindOneshot
		}
		if spec.Kind == scaffold.KindService {
			spec.Description = "常驻插件：平台分配端口并反代。"
		} else {
			spec.Description = "一次性插件：一次调用一个进程。"
		}
	default:
		_ = m.store.Unregister(refOf(ws.Root()))
		fail(w, http.StatusBadRequest, "bad_params", "未知插件类型: "+req.Type)
		return
	}
	dir := ws.Root()
	if err := scaffold.Create(dir, spec); err != nil {
		_ = m.store.Unregister(refOf(ws.Root()))
		fail(w, http.StatusInternalServerError, "scaffold_failed", err.Error())
		return
	}
	ws2, err := workspace.Load(ws.Root())
	if err != nil {
		fail(w, http.StatusInternalServerError, "reload_failed", err.Error())
		return
	}
	unit := workspace.Unit{ID: id, Type: req.Type, Dir: ".", Label: name, Manifest: "plugin.json"}
	if unit.Type == "" {
		unit.Type = workspace.UnitUSPlugin
	}
	// 插件属性同时记进工程文件：以后打开 .uspp 不必先读清单才知道这是什么形态。
	unit.Kind = spec.Kind
	if unit.Type != workspace.UnitUSPage {
		unit.Entry = scaffold.ExeName(id)
	}
	if err := ws2.AddUnit(unit); err != nil {
		fail(w, http.StatusInternalServerError, "register_failed", err.Error())
		return
	}
	_ = m.store.Touch(ws2)
	_ = m.store.SetActive(refOf(ws2.Root()))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ws": refOf(ws2.Root()), "unit": unit})
}

func (m *Module) handleWorkspaceActive(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if err := m.store.SetActive(req.ID); err != nil {
		fail(w, http.StatusNotFound, "unknown_workspace", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleWorkspaceRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	// 移除登记前先把它名下的预览进程收掉：工程没了，进程不该还占着端口。
	for _, ref := range m.store.List() {
		if ref.ID != req.ID {
			continue
		}
		if w, err := workspace.Load(ref.Path); err == nil {
			for _, u := range w.Units {
				m.pv.Stop(runKey(ref.ID, u.ID))
			}
		}
	}
	if err := m.store.Unregister(req.ID); err != nil {
		fail(w, http.StatusNotFound, "unknown_workspace", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var reUnitID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// handleUnitCreate 按类型与形态生成一个插件工程。
func (m *Module) handleUnitCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	ws, err := m.active(req.WS)
	if err != nil {
		fail(w, http.StatusNotFound, "unknown_workspace", err.Error())
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if !reUnitID.MatchString(req.ID) {
		fail(w, http.StatusBadRequest, "bad_params", "id 只能由字母、数字、_ 或 - 组成，长度 1..64")
		return
	}
	if _, exists := ws.Unit(req.ID); exists {
		fail(w, http.StatusConflict, "exists", "插件 "+req.ID+" 已存在")
		return
	}
	dir := filepath.Join(ws.Root(), "units", req.ID)
	if _, err := os.Stat(dir); err == nil {
		fail(w, http.StatusConflict, "exists", "目录已经存在: "+dir)
		return
	}

	spec := scaffold.Spec{
		ID: req.ID, Name: req.Name, Description: "",
		USRoot: m.opts.USRoot,
	}
	switch req.Type {
	case workspace.UnitUSPage:
		spec.Kind = scaffold.KindPage
		if strings.TrimSpace(spec.Name) == "" {
			spec.Name = req.ID
		}
		spec.Description = "纯页面插件：只有清单与页面。"
	case "", workspace.UnitUSPlugin:
		spec.Kind = req.Kind
		if spec.Kind != scaffold.KindService {
			spec.Kind = scaffold.KindOneshot
		}
		if strings.TrimSpace(spec.Name) == "" {
			spec.Name = req.ID
		}
		if spec.Description == "" {
			if spec.Kind == scaffold.KindService {
				spec.Description = "常驻插件：平台分配端口并反代。"
			} else {
				spec.Description = "一次性插件：一次调用一个进程。"
			}
		}
	default:
		fail(w, http.StatusBadRequest, "bad_params", "未知插件类型: "+req.Type)
		return
	}
	if err := scaffold.Create(dir, spec); err != nil {
		fail(w, http.StatusInternalServerError, "scaffold_failed", err.Error())
		return
	}
	ws2, err := workspace.Load(ws.Root())
	if err != nil {
		fail(w, http.StatusInternalServerError, "reload_failed", err.Error())
		return
	}
	unit := workspace.Unit{
		ID: req.ID, Type: req.Type, Dir: "units/" + req.ID, Label: spec.Name,
		Manifest: "plugin.json", Kind: spec.Kind,
	}
	if unit.Type == "" {
		unit.Type = workspace.UnitUSPlugin
	}
	if unit.Type != workspace.UnitUSPage {
		unit.Entry = scaffold.ExeName(req.ID)
	}
	if err := ws2.AddUnit(unit); err != nil {
		fail(w, http.StatusInternalServerError, "register_failed", err.Error())
		return
	}
	_ = m.store.Touch(ws2)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unit": unit})
}

// handleUnitDelete 删除一个单元目录。要求确认串与单元 id 一致：
// 这是唯一会删用户文件的地方，宁可多一步。
func (m *Module) handleUnitDelete(w http.ResponseWriter, r *http.Request) {
	wsID, unitID := query(r, "ws"), query(r, "unit")
	if query(r, "confirm") != unitID || unitID == "" {
		fail(w, http.StatusBadRequest, "need_confirm", "删除插件需要 confirm 参数等于插件 id")
		return
	}
	ws, u, dir, err := m.target(wsID, unitID)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		fail(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	if err := ws.RemoveUnit(u.ID); err != nil {
		fail(w, http.StatusInternalServerError, "unregister_failed", err.Error())
		return
	}
	_ = m.store.Touch(ws)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTree 返回单元下的文件树。
func (m *Module) handleTree(w http.ResponseWriter, r *http.Request) {
	_, _, dir, err := m.target(query(r, "ws"), query(r, "unit"))
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	entries, err := workspace.Tree(dir, 0)
	if err != nil {
		fail(w, http.StatusInternalServerError, "tree_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"root": dir, "entries": entries})
}

// handleAsset 提供页面自己的样式与脚本。
func (m *Module) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.PathValue("name"), "/")
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	raw, err := fs.ReadFile(ui.FS, name)
	if err != nil {
		// 自己没带这份资源就向平台借：资源管理器与选择器是平台的基础能力，
		// 设计器只引用，不复制一份会漂移的副本。
		if pf := web.AssetFS(); pf != nil {
			raw, err = fs.ReadFile(pf, name)
		}
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctype := "text/plain; charset=utf-8"
	switch filepath.Ext(name) {
	case ".js":
		ctype = "application/javascript; charset=utf-8"
	case ".css":
		ctype = "text/css; charset=utf-8"
	case ".svg":
		ctype = "image/svg+xml"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(raw)
}

func refOf(path string) string { return workspace.RefID(path) }
