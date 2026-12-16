// Package designer 是产品层：把工作区、代码智能、构建、联调拼成一组
// 控制台接口与一个页面。它只依赖 unionstudio/platform 的公开接入点，
// 平台内核不知道 Designer 存在。
package designer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"unionstudio/platform"

	"unionstudio/platform/plugin/buildx"
	"unionstudiodesigner/internal/codeintel"
	"unionstudiodesigner/internal/debugger"
	"unionstudiodesigner/internal/preview"
	"unionstudiodesigner/internal/scaffold"
	"unionstudiodesigner/internal/workspace"
)

// Options 是 Designer 模块的装配参数。
type Options struct {
	// Root 是实例根（config.json 所在目录）：工作区、登记表、插件池都从这里派生。
	Root string
	// USRoot 是 US 源码根，用于解析插件契约（补全与诊断）。
	USRoot string
	// SelfAdmin 是本实例控制台地址，安装插件时回打自己的管理接口。
	SelfAdmin string
	// PluginsRoot 是平台插件池的绝对路径，仅用于界面展示。
	PluginsRoot string
	// GoBin 是 go 可执行文件，默认从 PATH 找。
	GoBin string
	// Version 与 Commit 由构建时注入，仅用于界面展示。
	Version string
	Commit  string
}

// Module 是注册给平台的产品模块。
type Module struct {
	opts  Options
	store *workspace.Store
	idx   *codeintel.Index
	run   *buildx.Runner
	cli   *buildx.Client
	pv    *preview.Manager
	dbg   *debugger.Manager

	mu       sync.Mutex
	goVer    string
	goVerErr string
	bootErr  string
}

// New 装配模块：打开登记表、建立符号索引、必要时落一个示例工作区。
func New(opts Options) (*Module, error) {
	if opts.Root == "" {
		return nil, fmt.Errorf("缺少实例根")
	}
	statePath := filepath.Join(opts.Root, ".designer", "state.json")
	store, err := workspace.OpenStore(statePath)
	if err != nil {
		return nil, err
	}
	idx := codeintel.Build(opts.USRoot)
	// 上次退出时若被强杀，调试副本可能留着；开机清一次，清不掉也不影响启动。
	_ = os.RemoveAll(filepath.Join(opts.Root, ".designer", "debug"))
	m := &Module{
		opts:  opts,
		store: store,
		idx:   idx,
		run:   &buildx.Runner{GoBin: opts.GoBin},
		cli:   buildx.NewClient(opts.SelfAdmin),
		pv:    preview.NewManager(),
		dbg:   debugger.NewManager(),
	}
	if len(store.List()) == 0 {
		if err := m.bootstrap(); err != nil {
			// 示例工作区失败不影响工具本身：界面里会显示这一行原因。
			m.bootErr = err.Error()
		}
	}
	return m, nil
}

// Name 是模块名。
func (m *Module) Name() string { return "designer" }

// Close 退出时收掉预览进程：设计器关了还留一堆插件进程不叫托管。
func (m *Module) Close() error {
	if m.pv != nil {
		m.pv.StopAll()
	}
	if m.dbg != nil {
		m.dbg.StopAll()
	}
	return nil
}

// Index 暴露符号索引，供测试使用。
func (m *Module) Index() *codeintel.Index { return m.idx }

// Routes 注册控制台接口。全部只挂管理面：开发工具不该出现在对外服务上。
func (m *Module) Routes() []platform.Route {
	return []platform.Route{
		{Method: "GET", Pattern: "/api/designer/state", Handler: m.handleState},
		{Method: "POST", Pattern: "/api/designer/projects", Handler: m.handleProjectCreate},
		{Method: "POST", Pattern: "/api/designer/workspaces", Handler: m.handleWorkspaceCreate},
		{Method: "POST", Pattern: "/api/designer/workspaces/open", Handler: m.handleWorkspaceOpen},
		{Method: "POST", Pattern: "/api/designer/workspaces/active", Handler: m.handleWorkspaceActive},
		{Method: "POST", Pattern: "/api/designer/workspaces/remove", Handler: m.handleWorkspaceRemove},
		{Method: "POST", Pattern: "/api/designer/reveal", Handler: m.handleReveal},
		{Method: "POST", Pattern: "/api/designer/units", Handler: m.handleUnitCreate},
		{Method: "DELETE", Pattern: "/api/designer/units", Handler: m.handleUnitDelete},
		{Method: "GET", Pattern: "/api/designer/tree", Handler: m.handleTree},
		{Method: "GET", Pattern: "/api/designer/fs", Handler: m.handleFS},
		{Method: "GET", Pattern: "/api/designer/file", Handler: m.handleFileGet},
		{Method: "PUT", Pattern: "/api/designer/file", Handler: m.handleFilePut},
		{Method: "POST", Pattern: "/api/designer/file", Handler: m.handleFileOp},
		{Method: "GET", Pattern: "/api/designer/manifest", Handler: m.handleManifestGet},
		{Method: "PUT", Pattern: "/api/designer/manifest", Handler: m.handleManifestPut},
		{Method: "POST", Pattern: "/api/designer/complete", Handler: m.handleComplete},
		{Method: "POST", Pattern: "/api/designer/diagnose", Handler: m.handleDiagnose},
		{Method: "POST", Pattern: "/api/designer/build", Handler: m.handleBuild},
		{Method: "POST", Pattern: "/api/designer/publish", Handler: m.handlePublish},
		{Method: "POST", Pattern: "/api/designer/install", Handler: m.handleInstall},
		{Method: "POST", Pattern: "/api/designer/probe", Handler: m.handleProbe},
		{Method: "GET", Pattern: "/api/designer/run", Handler: m.handleRunGet},
		{Method: "POST", Pattern: "/api/designer/run", Handler: m.handleRunStart},
		{Method: "POST", Pattern: "/api/designer/run/stop", Handler: m.handleRunStop},
		{Method: "POST", Pattern: "/api/designer/debug", Handler: m.handleDebugStart},
		{Method: "GET", Pattern: "/api/designer/debug", Handler: m.handleDebugState},
		{Method: "POST", Pattern: "/api/designer/debug/action", Handler: m.handleDebugAction},
		{Pattern: "/designer/preview/{ws}/{unit}/{rest...}", Handler: m.handlePreviewProxy},
		{Method: "GET", Pattern: "/designer/assets/{name}", Handler: m.handleAsset},
	}
}

// ---------- 工作区与单元解析 ----------

// active 返回当前工作区；id 为空时取登记表的活动项。
func (m *Module) active(id string) (*workspace.Workspace, error) {
	refs := m.store.List()
	if len(refs) == 0 {
		return nil, fmt.Errorf("还没有工程：先新建一个")
	}
	if strings.TrimSpace(id) == "" {
		id = m.store.Active()
		if id == "" && len(refs) > 0 {
			id = refs[0].ID
		}
	}
	for _, r := range refs {
		if r.ID != id {
			continue
		}
		w, err := workspace.Load(r.Path)
		if err != nil {
			return nil, fmt.Errorf("工程 %s 打不开: %w", r.Name, err)
		}
		return w, nil
	}
	return nil, fmt.Errorf("工程 %s 未登记", id)
}

// target 解析一次请求要操作的单元。
func (m *Module) target(wsID, unitID string) (*workspace.Workspace, *workspace.Unit, string, error) {
	w, err := m.active(wsID)
	if err != nil {
		return nil, nil, "", err
	}
	u, ok := w.Unit(unitID)
	if !ok {
		return nil, nil, "", fmt.Errorf("工程 %s 不存在", unitID)
	}
	dir, err := w.UnitDir(u)
	if err != nil {
		return nil, nil, "", err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, nil, "", fmt.Errorf("插件目录不见了: %s", u.Dir)
	}
	return w, u, dir, nil
}

// ---------- 示例工作区 ----------

// bootstrap 在第一次启动时落一个能立刻跑通的示例：新建 → 构建 → 联调 → 安装
// 这条链路需要一个真实对象来演示，空界面说明不了任何事。
func (m *Module) bootstrap() error {
	parent := filepath.Join(m.opts.Root, "projects")
	id := "hello-probe"
	// 目录名用插件 id：平台按目录名认插件，中文工程名只放在元文件的 name 里。
	w, err := workspace.Create(parent, id)
	if err != nil {
		return err
	}
	w.Name = "探针示例"
	if err := w.Save(); err != nil {
		return err
	}
	dir := w.Root()
	spec := scaffold.Spec{
		ID: id, Name: "探针示例", Version: "0.1.0",
		Description: "示例一次性插件：平台内置的「说明」报出名称与能力，另有「回显」「报时」「求和」三个操作。",
		Kind:        scaffold.KindOneshot, Capabilities: []string{"回显", "报时", "求和"}, USRoot: m.opts.USRoot,
	}
	if err := scaffold.Create(dir, spec); err != nil {
		return err
	}
	w2, err := workspace.Load(w.Root())
	if err != nil {
		return err
	}
	if err := w2.AddUnit(workspace.Unit{ID: id, Type: workspace.UnitUSPlugin, Dir: ".", Label: spec.Name}); err != nil {
		return err
	}
	_, err = m.store.Register(w2.Root())
	return err
}

// ---------- 环境信息 ----------

// goVersion 只跑一次 go version，结果缓存；失败也缓存，避免每次刷新都卡一下。
func (m *Module) goVersion(ctx context.Context) (string, string) {
	m.mu.Lock()
	if m.goVer != "" || m.goVerErr != "" {
		v, e := m.goVer, m.goVerErr
		m.mu.Unlock()
		return v, e
	}
	m.mu.Unlock()

	bin := m.opts.GoBin
	if bin == "" {
		bin = "go"
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "version").Output()
	v, e := strings.TrimSpace(string(out)), ""
	if err != nil {
		e = err.Error()
	}
	m.mu.Lock()
	m.goVer, m.goVerErr = v, e
	m.mu.Unlock()
	return v, e
}

// unitType 是「新建插件」对话框的数据源：加一种开发对象只需要在这里加一项
// 并在 scaffold 里给模板，页面不需要改结构。
type unitType struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Hint  string   `json:"hint"`
	Kinds []string `json:"kinds"`
}

var unitTypes = []unitType{
	{ID: workspace.UnitUSPlugin, Label: "US 插件", Hint: "带进程的插件：一次性或常驻，在 plugin.json 里声明能力与参数",
		Kinds: []string{scaffold.KindOneshot, scaffold.KindService}},
	{ID: workspace.UnitUSPage, Label: "页面包", Hint: "纯页面插件：只提供 plugin.json 与 page.html，不起进程",
		Kinds: []string{scaffold.KindPage}},
}

// ---------- 通用响应 ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func readJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 8<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("请求体不是合法 JSON: %w", err)
	}
	return nil
}

func query(r *http.Request, key string) string { return strings.TrimSpace(r.URL.Query().Get(key)) }
