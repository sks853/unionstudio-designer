package codeintel

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"unionstudio/platform/plugin"
)

// Issue 是一条诊断。Level 与编辑器里的颜色一一对应。
type Issue struct {
	Level   string `json:"level"`  // error / warn / info
	Source  string `json:"source"` // code / manifest
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

var (
	reRun       = regexp.MustCompile(`\bsdk\.Run\s*\(`)
	reRunSvc    = regexp.MustCompile(`\bsdk\.RunService\s*\(`)
	reServeIO   = regexp.MustCompile(`\bsdk\.ServeIO\s*\(`)
	reGoComment = regexp.MustCompile(`//[^\n]*`)
)

// Diagnose 检查一份 Go 源码。mf 非空时同时把代码与清单的形态做交叉校验。
func (idx *Index) Diagnose(src, path string, mf *plugin.Manifest) []Issue {
	var out []Issue
	add := func(level, msg, hint string, line, col int) {
		if line <= 0 {
			line = 1
		}
		if col <= 0 {
			col = 1
		}
		out = append(out, Issue{Level: level, Source: "code", Path: path, Line: line, Col: col, Message: msg, Hint: hint})
	}

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.AllErrors)
	if err != nil {
		if list, ok := err.(scanner.ErrorList); ok {
			for _, e := range list {
				add("error", cleanParseMsg(e.Msg), "", e.Pos.Line, e.Pos.Column)
			}
		} else {
			add("error", cleanParseMsg(err.Error()), "", 1, 1)
		}
		// 语法都不对，后面的语义检查没有意义。
		return dedupe(out)
	}

	// 插件没有自己的主函数：入口由构建器注入，作者只写五个时态与 Handle。
	if !isGeneratedEntry([]byte(src)) {
		if line, col, ok := userMainAt([]byte(src)); ok {
			add("error", "插件不能自己写 main", "进程入口由构建器注入：初始化和收尾写在 Create / Destroy，服务写在 Start / Stop", line, col)
		}
	}

	// 形态与清单是否一致：service 插件用一次性入口是常见错误，
	// 平台侧的表现为"description 拿不到、心跳永远不来"。
	if mf != nil {
		switch mf.Kind {
		case plugin.KindService:
			if m := reRun.FindStringIndex(stripComments(src)); m != nil && !reRunSvc.MatchString(src) {
				line, col := offsetPos(fset, m[0])
				add("warn", "plugin.json 声明常驻，但入口按一次性插件生成（sdk.Run）", "常驻插件要用 sdk.RunService，否则平台收不到心跳", line, col)
			}
		default:
			if m := reRunSvc.FindStringIndex(stripComments(src)); m != nil {
				line, col := offsetPos(fset, m[0])
				add("warn", "plugin.json 声明一次性，但入口按常驻插件生成（sdk.RunService）", "一次性插件要用 sdk.Run，处理完一帧就退出", line, col)
			}
		}
	}

	// 结构体字面量字段名：字段写错时编译器会报，但编辑器里等编译太慢。
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := cl.Type.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		t, found := idx.Type(pkgIdent.Name + "." + sel.Sel.Name)
		if !found {
			return true
		}
		for _, el := range cl.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			if _, _, ok := t.Member(key.Name); !ok {
				p := fset.Position(key.Pos())
				add("error", fmt.Sprintf("%s 没有字段 %s", t.Name, key.Name), "可用字段: "+fieldNames(t), p.Line, p.Column)
			}
		}
		return true
	})

	// 已知类型变量上的成员访问：req.Foo 这种手误会一直编译到报错。
	ast.Inspect(f, func(n ast.Node) bool {
		se, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := se.X.(*ast.Ident)
		if !ok {
			return true
		}
		key := idx.ResolveIn(src, x.Name)
		if key == "" {
			return true
		}
		t, found := idx.Type(key)
		if !found {
			return true
		}
		if _, _, ok := t.Member(se.Sel.Name); !ok {
			p := fset.Position(se.Sel.Pos())
			add("warn", fmt.Sprintf("%s 没有成员 %s", t.Name, se.Sel.Name), "可用成员: "+memberNames(t), p.Line, p.Column)
		}
		return true
	})

	// gofmt：格式不统一不影响运行，但会影响 review，给一条提示。
	if formatted, err := format.Source([]byte(src)); err == nil && string(formatted) != src {
		add("info", "格式与 gofmt 不一致", "保存时按 Ctrl+Shift+F 或交给构建前的 gofmt 处理", 1, 1)
	}

	// describe 现在有两种答法：在 Handle 里分支，或实现 Describe() 交给 SDK 应答；
	// 入口文件是设计器生成的（sdk.Run / sdk.RunService），不该按业务代码要求它。
	generatedEntry := strings.Contains(src, "sdk.Run(") || strings.Contains(src, "sdk.RunService(")
	if mf != nil && mf.Entry != "" && !generatedEntry && !strings.Contains(src, `"describe"`) && !strings.Contains(src, "Describe()") {
		add("info", "没有应答「说明」请求", "平台靠「说明」取展示名与能力列表，缺失时列表里只剩目录名", 1, 1)
	}

	return dedupe(out)
}

func cleanParseMsg(msg string) string { return strings.TrimSpace(msg) }

// generatedEntryMark 是设计器生成入口的头部标记。
const generatedEntryMark = "由 UnionStudioDesigner 生成"

// isGeneratedEntry 判断一段源码是不是设计器自己写的入口。
func isGeneratedEntry(src []byte) bool {
	head := src
	if len(head) > 256 {
		head = head[:256]
	}
	return strings.Contains(string(head), generatedEntryMark) &&
		(strings.Contains(string(src), "sdk.Run(") || strings.Contains(string(src), "sdk.RunService("))
}

// userMainAt 找作者手写的 main：跳过注释行，返回行号与列号。
func userMainAt(src []byte) (int, int, bool) {
	for i, line := range strings.Split(string(src), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "//") {
			continue
		}
		if strings.HasPrefix(t, "func main(") {
			return i + 1, strings.Index(line, "func") + 1, true
		}
	}
	return 0, 0, false
}

func stripComments(src string) string {
	return reGoComment.ReplaceAllString(src, "")
}

func offsetPos(fset *token.FileSet, off int) (int, int) {
	var target *token.File
	fset.Iterate(func(f *token.File) bool {
		if target == nil {
			target = f
		}
		return true
	})
	if target == nil || off < 0 || off > target.Size() {
		return 1, 1
	}
	p := fset.Position(target.Pos(off))
	return p.Line, p.Column
}

func fieldNames(t *Type) string {
	names := make([]string, 0, len(t.Fields))
	for _, f := range t.Fields {
		names = append(names, f.Name)
	}
	return strings.Join(names, ", ")
}

func memberNames(t *Type) string {
	names := make([]string, 0, len(t.Fields)+len(t.Methods))
	for _, f := range t.Fields {
		names = append(names, f.Name)
	}
	for _, m := range t.Methods {
		names = append(names, m.Name+"()")
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func dedupe(in []Issue) []Issue {
	seen := map[string]bool{}
	out := in[:0]
	for _, it := range in {
		key := fmt.Sprintf("%s|%d|%d|%s", it.Path, it.Line, it.Col, it.Message)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Col < out[j].Col
	})
	return out
}

// Ops 从源码里取出 switch req.Op 的 case 字符串，也就是插件实际实现的动作。
func Ops(src string) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "ops.go", src, parser.SkipObjectResolution)
	if err != nil || f == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		sel, ok := sw.Tag.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Op" {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, e := range cc.List {
				lit, ok := e.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v := strings.Trim(lit.Value, "`\"")
				if v != "" && !seen[v] {
					seen[v] = true
					out = append(out, v)
				}
			}
		}
		return true
	})
	sort.Strings(out)
	return out
}

// ManifestState 是一个单元清单与代码的检查结果。
type ManifestState struct {
	Path     string            `json:"path"`
	Raw      string            `json:"raw"`
	Manifest *plugin.Manifest  `json:"manifest,omitempty"`
	Issues   []Issue           `json:"issues"`
	Ops      []string          `json:"ops"`
	Code     []string          `json:"code"`
	Missing  bool              `json:"missing"`
	Extra    map[string]string `json:"extra,omitempty"`
	// Stamp 是 plugin.json 的修改时间：界面靠它发现文件在磁盘上变了，
	// 自己去重新读，不用人点“重新读取”。
	Stamp int64 `json:"stamp,omitempty"`
}

// CheckUnit 读取单元目录下的 plugin.json 与 Go 源码，做一致性检查。
func (idx *Index) CheckUnit(unitDir string) ManifestState {
	st := ManifestState{Path: plugin.ManifestFile, Issues: []Issue{}}
	raw, err := os.ReadFile(filepath.Join(unitDir, plugin.ManifestFile))
	if err != nil {
		st.Missing = true
		st.Issues = append(st.Issues, Issue{Level: "error", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
			Message: "缺少 plugin.json", Hint: "在「信息」面板里填基本信息后保存即可生成"})
		return st
	}
	if info, err := os.Stat(filepath.Join(unitDir, plugin.ManifestFile)); err == nil {
		st.Stamp = info.ModTime().UnixNano()
	}
	st.Raw = string(raw)
	mf, err := plugin.ParseManifest(raw)
	if err != nil {
		st.Issues = append(st.Issues, Issue{Level: "error", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
			Message: err.Error()})
		return st
	}
	st.Manifest = mf

	if base := filepath.Base(unitDir); mf.ID != base {
		st.Issues = append(st.Issues, Issue{Level: "error", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
			Message: fmt.Sprintf("plugin.json 的 id 是 %s，与目录名 %s 不一致", mf.ID, base),
			Hint:    "平台按目录名扫描插件，id 必须与目录名相同"})
	}
	if mf.Entry != "" {
		if info, err := os.Stat(filepath.Join(unitDir, filepath.FromSlash(mf.Entry))); err != nil || info.IsDir() {
			st.Issues = append(st.Issues, Issue{Level: "info", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
				Message: fmt.Sprintf("entry %s 还没构建", mf.Entry), Hint: "点「构建」生成产物，构建后这条提示会消失"})
		}
	}
	if mf.Kind == plugin.KindOneshot && mf.Entry == "" && mf.UI.Mode != plugin.ModeCustom {
		st.Issues = append(st.Issues, Issue{Level: "warn", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
			Message: "纯页面插件建议把 ui.mode 设为 custom", Hint: "否则平台会按声明式界面渲染，page.html 不会出现在插件页上"})
	}
	if mf.Kind == plugin.KindService && (mf.Service == nil || len(mf.Service.Ports) == 0) {
		st.Issues = append(st.Issues, Issue{Level: "error", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
			Message: "service 形态至少需要一个端口声明"})
	}

	// 汇总代码：能力与端口是"清单说要做、代码里真的做了没有"的对照面。
	// 设计器生成的入口不参与汇总：它不是作者的代码。
	var all strings.Builder
	ents, _ := os.ReadDir(unitDir)
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(unitDir, e.Name()))
		if err != nil {
			continue
		}
		if isGeneratedEntry(b) {
			continue
		}
		st.Code = append(st.Code, e.Name())
		all.Write(b)
		all.WriteString("\n")
		// 插件没有自己的主函数：作者写的 main 会让插件绕过平台自己跑起来。
		if line, col, ok := userMainAt(b); ok {
			st.Issues = append(st.Issues, Issue{Level: "error", Source: "code", Path: e.Name(), Line: line, Col: col,
				Message: "插件不能自己写 main",
				Hint:    "进程入口由构建器注入：初始化和收尾写在 Create / Destroy，服务写在 Start / Stop，别让插件自己从头跑"})
		}
	}
	src := all.String()
	st.Ops = Ops(src)

	if mf.Entry != "" {
		declared := map[string]bool{}
		for _, c := range mf.Capabilities {
			declared[strings.ToLower(c)] = true
		}
		builtin := map[string]bool{}
		for _, op := range builtinOps {
			builtin[op] = true
		}
		for _, op := range st.Ops {
			if builtin[op] || declared[strings.ToLower(op)] {
				continue
			}
			st.Issues = append(st.Issues, Issue{Level: "warn", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
				Message: fmt.Sprintf("代码实现了 op %q，但 plugin.json 里没有声明同名能力", op),
				Hint:    "除了「说明」，每个操作都要在这里声明，缺声明的调用会被拒"})
		}
		if mf.Kind == plugin.KindService && mf.Service != nil {
			for _, p := range mf.Service.Ports {
				env := plugin.PortEnv(p.Name)
				if strings.Contains(src, `PortEnv("`+p.Name+`")`) || strings.Contains(src, env) {
					continue
				}
				st.Issues = append(st.Issues, Issue{Level: "warn", Source: "manifest", Path: plugin.ManifestFile, Line: 1, Col: 1,
					Message: fmt.Sprintf("代码没有读取端口 %s 的注入值", p.Name),
					Hint:    fmt.Sprintf(`从环境变量读：os.Getenv(%q)，或 plugin.PortEnv(%q)`, env, p.Name)})
			}
		}
	}
	return st
}
