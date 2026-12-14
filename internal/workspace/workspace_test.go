package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefIDStable(t *testing.T) {
	a := RefID(`D:\dev\ws`)
	b := RefID(`D:\dev\ws`)
	if a != b {
		t.Fatalf("同一路径应得到同一 id: %s vs %s", a, b)
	}
	if !strings.HasPrefix(a, "ws-") || len(a) != 11 {
		t.Fatalf("id 形状不对: %s", a)
	}
	if RefID(`D:\dev\ws2`) == a {
		t.Fatal("不同路径不该撞 id")
	}
}

func TestCreateAndReload(t *testing.T) {
	parent := t.TempDir()
	ws, err := Create(parent, "测试 工作区")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if filepath.Base(ws.Root()) != "测试-工作区" {
		t.Fatalf("目录名应来自工作区名称: %s", ws.Root())
	}
	if _, err := os.Stat(ws.MetaPath()); err != nil {
		t.Fatalf("工程文件未生成: %v", err)
	}
	if got := filepath.Base(ws.File()); got != "测试-工作区"+FileExt {
		t.Fatalf("工程文件应叫 <目录名>%s，实际 %s", FileExt, got)
	}
	if _, err := Load(ws.File()); err != nil {
		t.Fatalf("按工程文件直接打开: %v", err)
	}

	u := Unit{ID: "demo", Type: UnitUSPlugin, Dir: "units/demo", Label: "演示", CreatedAt: Now()}
	if err := os.MkdirAll(filepath.Join(ws.Root(), "units", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ws.AddUnit(u); err != nil {
		t.Fatalf("AddUnit: %v", err)
	}
	if err := ws.AddUnit(u); err == nil {
		t.Fatal("重复 id 应被拒绝")
	}
	if _, err := os.Stat(filepath.Join(ws.Root(), "units", "demo")); err != nil {
		t.Fatalf("单元目录未创建: %v", err)
	}

	again, err := Load(ws.Root())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := again.Unit("demo"); !ok {
		t.Fatal("重新加载后单元丢失")
	}
	if err := again.RemoveUnit("demo"); err != nil {
		t.Fatalf("RemoveUnit: %v", err)
	}
	// RemoveUnit 只摘登记：删文件是显式动作，目录应当还在。
	if _, err := os.Stat(filepath.Join(again.Root(), "units", "demo")); err != nil {
		t.Fatalf("RemoveUnit 不应删目录: %v", err)
	}
	if _, ok := again.Unit("demo"); ok {
		t.Fatal("登记应已摘掉")
	}
}

func TestStoreRegisterAndActive(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, ".designer", "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	wsRoot := filepath.Join(dir, "ws-a")
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := Load(wsRoot)
	if err == nil {
		t.Fatalf("空目录不该被当成工作区: %v", ws)
	}
	created, err := Create(wsRoot, "A")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.Register(created.Root()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	id := RefID(created.Root())
	if err := store.SetActive(id); err != nil {
		t.Fatalf("SetActive: %v", err)
	}
	if store.Active() != id {
		t.Fatalf("active 未生效: %s", store.Active())
	}
	if got := len(store.List()); got != 1 {
		t.Fatalf("登记表应有 1 项，实际 %d", got)
	}

	// 重新打开登记表：状态要落盘。
	store2, err := OpenStore(filepath.Join(dir, ".designer", "state.json"))
	if err != nil {
		t.Fatalf("OpenStore 二次: %v", err)
	}
	if len(store2.List()) != 1 || store2.Active() != id {
		t.Fatalf("登记表未持久化: %+v", store2.List())
	}
	if err := store2.Unregister(id); err != nil {
		t.Fatalf("Unregister: %v", err)
	}
	if len(store2.List()) != 0 {
		t.Fatal("注销后列表应为空")
	}
}

func TestSafeJoinRejects(t *testing.T) {
	root := t.TempDir()
	bad := []string{"../x", "..", `C:\Windows\system32`, "/etc/passwd", "a/../../b"}
	for _, rel := range bad {
		if _, err := SafeJoin(root, rel); err == nil {
			t.Fatalf("%q 应被拒绝", rel)
		}
	}
	ok, err := SafeJoin(root, "units/demo/main.go")
	if err != nil {
		t.Fatalf("正常相对路径被拒: %v", err)
	}
	if !strings.HasPrefix(ok, root) {
		t.Fatalf("结果越界: %s", ok)
	}
}

func TestTreeAndText(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteText(filepath.Join(root, "sub", "a.go"), "package main\n"); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin.exe"), []byte{0x4d, 0x5a, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := Tree(root, 100)
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	var sawGo, sawExe bool
	for _, e := range entries {
		if e.Path == "sub/a.go" {
			sawGo = true
		}
		if e.Path == "bin.exe" {
			sawExe = true
		}
	}
	if !sawGo || !sawExe {
		t.Fatalf("文件树缺项: %+v", entries)
	}
	if Editable("bin.exe") {
		t.Fatal("exe 不该可编辑")
	}
	if _, err := ReadText(filepath.Join(root, "bin.exe")); err == nil {
		t.Fatal("读取二进制应报错而不是返回乱码")
	}
	if got, err := ReadText(filepath.Join(root, "sub", "a.go")); err != nil || got != "package main\n" {
		t.Fatalf("ReadText: %q %v", got, err)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"我的插件":    "我的插件",
		"a/b:c*d": "a-b-c-d",
		"  x  ":   "x",
	} {
		if got := Slug(in); got != want {
			t.Fatalf("Slug(%q)=%q，期望 %q", in, got, want)
		}
	}
}
