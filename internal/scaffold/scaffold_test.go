package scaffold

import (
	"encoding/json"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unionstudio/platform/plugin"
)

func usRoot(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(filepath.Join("..", "..", "..", "UnionStudio"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(abs, "platform", "plugin", "sdk", "sdk.go")); err != nil {
		if env := os.Getenv("US_ROOT"); env != "" {
			return env
		}
		t.Skip("没有找到 US 源码")
	}
	return abs
}

func TestCreateOneshot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	spec := Spec{
		ID: "demo", Name: "演示", Description: "测试用",
		Kind: plugin.KindOneshot, Capabilities: []string{"echo"},
		USRoot: usRoot(t),
	}
	if err := Create(dir, spec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, name := range []string{"plugin.json", EntryFile, "plugin.go", "go.mod", "README.md", ".gitignore"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("缺文件 %s: %v", name, err)
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	mf, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatalf("生成的清单解析失败: %v\n%s", err, raw)
	}
	if mf.ID != "demo" || mf.Kind != plugin.KindOneshot || mf.Entry != ExeName("demo") {
		t.Fatalf("清单字段不对: %+v", mf)
	}
	if len(mf.Capabilities) != 1 || mf.Capabilities[0] != "echo" {
		t.Fatalf("能力未写入: %+v", mf.Capabilities)
	}
	if mf.Protocol != 1 {
		t.Fatalf("protocol 应为 1: %d", mf.Protocol)
	}

	src, err := os.ReadFile(filepath.Join(dir, "plugin.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "plugin.go", src, parser.ParseComments); err != nil {
		t.Fatalf("生成的 Go 代码语法错误: %v", err)
	}
	formatted, err := format.Source(src)
	if err != nil {
		t.Fatalf("format.Source: %v", err)
	}
	if string(formatted) != string(src) {
		t.Fatal("生成的代码没有经过 gofmt")
	}
	if !strings.Contains(string(src), "func (im *impl) Describe()") || !strings.Contains(string(src), "func (im *impl) Handle(") {
		t.Fatal("plugin.go 应实现 Describe 与 Handle 回调")
	}
	entry, err := os.ReadFile(filepath.Join(dir, EntryFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(entry), "sdk.Run(&impl{})") {
		t.Fatal("生成入口应由设计器生成并调用 sdk.Run")
	}

	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gomod), "replace unionstudio =>") {
		t.Fatalf("go.mod 缺 replace: %s", gomod)
	}
}

func TestCreateServiceAndPage(t *testing.T) {
	root := t.TempDir()
	svc := filepath.Join(root, "svc")
	if err := Create(svc, Spec{ID: "svc", Name: "服务", Kind: plugin.KindService, PortName: "http", USRoot: usRoot(t)}); err != nil {
		t.Fatalf("Create service: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(svc, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mf struct {
		Kind    string `json:"kind"`
		Service struct {
			Ports []struct {
				Name string `json:"name"`
			} `json:"ports"`
		} `json:"service"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("清单不是合法 JSON: %v", err)
	}
	if mf.Kind != "service" || len(mf.Service.Ports) == 0 || mf.Service.Ports[0].Name != "http" {
		t.Fatalf("service 清单缺端口声明: %s", raw)
	}
	code, err := os.ReadFile(filepath.Join(svc, "plugin.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(code), "func (im *impl) Start(") || !strings.Contains(string(code), "func (im *impl) Stop(") ||
		!strings.Contains(string(code), "func (im *impl) Heartbeat(") {
		t.Fatal("service 应实现 Start / Stop / Heartbeat 三个时态")
	}
	if !strings.Contains(string(code), `plugin.PortEnv("http")`) {
		t.Fatal("service 模板应读取注入端口")
	}
	entry, err := os.ReadFile(filepath.Join(svc, EntryFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(entry), "sdk.RunService(&impl{})") {
		t.Fatal("service 入口应调用 sdk.RunService")
	}

	page := filepath.Join(root, "page")
	if err := Create(page, Spec{ID: "page", Name: "页面", Kind: KindPage, USRoot: usRoot(t)}); err != nil {
		t.Fatalf("Create page: %v", err)
	}
	praw, err := os.ReadFile(filepath.Join(page, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm, err := plugin.ParseManifest(praw)
	if err != nil {
		t.Fatalf("页面清单解析失败: %v", err)
	}
	if pm.Entry != "" || pm.UI.Mode != plugin.ModeCustom {
		t.Fatalf("纯页面应无 entry 且 ui.mode=custom: %+v", pm)
	}
	if _, err := os.Stat(filepath.Join(page, "page.html")); err != nil {
		t.Fatalf("缺 page.html: %v", err)
	}
}

func TestNormalizeDefaults(t *testing.T) {
	s := Spec{ID: "x"}
	s.Normalize()
	if s.Name != "x" || s.Version != "0.1.0" || s.Kind != KindOneshot {
		t.Fatalf("默认值不对: %+v", s)
	}
	if s.PortName != "http" || s.MountPath != "/plugin/x" {
		t.Fatalf("端口/挂载默认值不对: %+v", s)
	}
	if got := strings.Join(s.Capabilities, ","); got != "回显,报时,求和" {
		t.Fatalf("缺省能力不对: %+v", s.Capabilities)
	}
}

// 作者自己写 main 要被认出来；设计器生成的入口不算。
func TestCheckUserMain(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "boot.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hits, err := CheckUserMain(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || !strings.HasPrefix(hits[0], "boot.go:") {
		t.Fatalf("应认出 boot.go 里的 main: %+v", hits)
	}

	entry := "// 由 UnionStudioDesigner 生成，每次构建都会重写：不要手改，也不要另写 main。\npackage main\n\nfunc main() {}\n"
	if err := os.WriteFile(filepath.Join(dir, EntryFile), []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	hits, err = CheckUserMain(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("生成入口不该被算成作者写的 main: %+v", hits)
	}
}

// 旧版本留下的 main.go（带生成标记）在重写入口时应当被清掉。
func TestEnsureEntryDropsStaleMain(t *testing.T) {
	dir := t.TempDir()
	stale := "// 由 UnionStudioDesigner 生成，每次构建都会重写：不要手改。\npackage main\n\nfunc main() {}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteEntry(dir, plugin.KindOneshot, "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.go")); err == nil {
		t.Fatal("旧的 main.go 应被删除")
	}
	if _, err := os.Stat(filepath.Join(dir, EntryFile)); err != nil {
		t.Fatalf("新入口没写出来: %v", err)
	}
}
