package codeintel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unionstudio/platform/plugin"
)

// usRoot 在测试里定位 US 源码：仓库布局下 Designer 与 US 同级。
func usRoot(t *testing.T) string {
	t.Helper()
	cands := []string{
		filepath.Join("..", "..", "..", "UnionStudio"),
		filepath.Join("..", "..", "UnionStudio"),
	}
	if env := os.Getenv("US_ROOT"); env != "" {
		cands = append([]string{env}, cands...)
	}
	for _, c := range cands {
		if _, err := os.Stat(filepath.Join(c, "platform", "plugin", "sdk", "sdk.go")); err == nil {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	t.Skip("没有找到 US 源码，跳过索引相关测试")
	return ""
}

func newIndex(t *testing.T) *Index {
	t.Helper()
	idx := Build(usRoot(t))
	if len(idx.Types) == 0 {
		t.Fatal("索引为空")
	}
	return idx
}

func TestBuildIndex(t *testing.T) {
	idx := newIndex(t)
	for _, key := range []string{"plugin.Request", "plugin.Response", "sdk.Host", "plugin.Manifest"} {
		if _, ok := idx.Type(key); !ok {
			t.Fatalf("索引缺类型 %s（共 %d 个）", key, len(idx.Types))
		}
	}
	stats := idx.Stats()
	if stats["fields"] < 50 || stats["envs"] < 5 {
		t.Fatalf("索引规模异常: %+v", stats)
	}
}

func TestCompleteSelector(t *testing.T) {
	idx := newIndex(t)
	src := "package main\n\nfunc f(req plugin.Request) {\n\treq.\n}\n"
	off := strings.Index(src, "req.") + len("req.")
	res := idx.Complete(src, off)
	if res.Context == "" || len(res.Items) == 0 {
		t.Fatalf("req. 应有成员补全，实际 %+v", res)
	}
	has := func(name string) bool {
		for _, it := range res.Items {
			if it.Label == name {
				return true
			}
		}
		return false
	}
	if !has("Op") || !has("Args") {
		t.Fatalf("缺关键字段: %+v", res.Items)
	}
}

func TestCompleteCompositeLiteral(t *testing.T) {
	idx := newIndex(t)
	src := "package main\n\nfunc f() plugin.Response {\n\treturn plugin.Response{\n\t\tOK: true,\n\t\t\n\t}\n}\n"
	off := strings.Index(src, "\t\t\n\t}") + 2
	res := idx.Complete(src, off)
	if !strings.HasPrefix(res.Context, "字段") {
		t.Fatalf("应在字面量内补字段，实际 context=%q", res.Context)
	}
	for _, it := range res.Items {
		if it.Label == "OK" {
			t.Fatal("已写过的字段不该再出现")
		}
	}
	if len(res.Items) == 0 {
		t.Fatal("没有任何字段候选")
	}
}

func TestCompleteSnippet(t *testing.T) {
	idx := newIndex(t)
	src := "package main\n\nfunc f() {\n\tswitch\n}\n"
	off := strings.Index(src, "switch") + len("switch")
	res := idx.Complete(src, off)
	var snippet bool
	for _, it := range res.Items {
		if it.Kind == "snippet" {
			snippet = true
		}
	}
	if !snippet {
		t.Fatalf("标识符位置应给出代码片段: %+v", res.Items)
	}
}

func TestCompleteKeywordAndLocal(t *testing.T) {
	idx := newIndex(t)
	// 语法不完整是编辑时的常态：少一个右花括号，解析器仍要给得出候选。
	src := "package main\n\nfunc f() {\n\treq := 1\n\t_ = re"
	res := idx.Complete(src, len(src))
	var kw, local bool
	for _, it := range res.Items {
		switch it.Label {
		case "return":
			kw = true
		case "req":
			local = true
		}
	}
	if !kw {
		t.Fatalf("关键字候选缺失: %+v", res.Items)
	}
	if !local {
		t.Fatalf("本函数内声明的变量应可补全: %+v", res.Items)
	}

	// 只有前缀、没有完整词时也要有候选，否则界面上的补全就像没反应。
	src2 := "package main\n\nfunc f() {\n\tsel"
	res2 := idx.Complete(src2, len(src2))
	var hasSelect bool
	for _, it := range res2.Items {
		if it.Label == "select" {
			hasSelect = true
		}
	}
	if !hasSelect {
		t.Fatalf("sel 应补出 select: %+v", res2.Items)
	}
}

func TestDiagnoseUnknownField(t *testing.T) {
	idx := newIndex(t)
	src := `package main

import "unionstudio/platform/plugin"

func f() plugin.Response {
	return plugin.Response{Nope: 1}
}
`
	issues := idx.Diagnose(src, "main.go", nil)
	var found bool
	for _, is := range issues {
		if is.Level == "error" && strings.Contains(is.Message, "Nope") {
			found = true
			if is.Line != 6 {
				t.Fatalf("行号应指向字面量所在行，实际 %d", is.Line)
			}
		}
	}
	if !found {
		t.Fatalf("未报出未知字段: %+v", issues)
	}
}

func TestDiagnoseServeFormMismatch(t *testing.T) {
	idx := newIndex(t)
	src := `package main

import (
	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

func main() { sdk.RunService(&impl{}) }

func handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return plugin.Response{OK: true}
	}
	return plugin.Response{}
}
`
	mf := &plugin.Manifest{ID: "x", Name: "x", Version: "0.1.0", Kind: plugin.KindOneshot, Protocol: 1}
	var found bool
	for _, is := range idx.Diagnose(src, "main.go", mf) {
		if is.Level == "warn" && strings.Contains(is.Message, "RunService") {
			found = true
		}
	}
	if !found {
		t.Fatal("oneshot 清单配常驻入口应给出提示")
	}
}

func TestOpsParsesCases(t *testing.T) {
	src := `package main
func f() {
	switch req.Op {
	case "describe":
	case "search", "detail":
	}
}`
	ops := Ops(src)
	want := map[string]bool{"describe": true, "search": true, "detail": true}
	if len(ops) != len(want) {
		t.Fatalf("解析结果 %v", ops)
	}
	for _, op := range ops {
		if !want[op] {
			t.Fatalf("多余的操作 %s", op)
		}
	}
}

func TestCheckUnit(t *testing.T) {
	idx := newIndex(t)
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mf := `{"id":"demo","name":"演示","version":"0.1.0","kind":"service","protocol":1,"entry":"demo.exe","capabilities":["echo"],"service":{"ports":[{"name":"http","label":"HTTP"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo.exe"), []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `package main
import (
	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)
func handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return plugin.Response{OK: true}
	}
	return plugin.Response{}
}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := `// 由 UnionStudioDesigner 生成，每次构建都会重写：不要手改，也不要另写 main。
package main

import "unionstudio/platform/plugin/sdk"

func main() { sdk.RunService(&impl{}) }
`
	if err := os.WriteFile(filepath.Join(dir, "usentry_gen.go"), []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	st := idx.CheckUnit(dir)
	var portWarn bool
	for _, is := range st.Issues {
		if strings.Contains(is.Message, "id 是") {
			t.Fatalf("id 与目录名一致，不该报错: %+v", is)
		}
		if strings.Contains(is.Message, "端口") {
			portWarn = true
		}
	}
	if !portWarn {
		t.Fatalf("代码没读注入端口，应给出提示: %+v", st.Issues)
	}

	// 补上端口读取与能力分支后，交叉检查应当干净。
	src += `
func port() string { return plugin.PortEnv("http") }`
	src = strings.Replace(src, `case "describe":`, `case "describe":
	case "echo":`, 1)
	if err := os.WriteFile(filepath.Join(dir, "plugin.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	st = idx.CheckUnit(dir)
	if len(st.Issues) != 0 {
		t.Fatalf("修正后仍有问题: %+v", st.Issues)
	}
}

// 作者自己写 main 必须被拦下：插件没有主函数，入口归设计器。
func TestCheckUnitRejectsUserMain(t *testing.T) {
	idx := newIndex(t)
	dir := filepath.Join(t.TempDir(), "self")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mf := `{"id":"self","name":"自跑","version":"0.1.0","kind":"oneshot","protocol":1,"entry":"self.exe","capabilities":["echo"]}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "self.exe"), []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `package main

func main() {}
`
	if err := os.WriteFile(filepath.Join(dir, "boot.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, is := range idx.CheckUnit(dir).Issues {
		if is.Level == "error" && strings.Contains(is.Message, "不能自己写 main") {
			found = true
		}
	}
	if !found {
		t.Fatal("作者自写 main 应报错")
	}
}
