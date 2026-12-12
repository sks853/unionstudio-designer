// Package codeintel 是 Designer 的静态代码智能：它把 US 内核里的插件契约
// （platform/plugin 与 platform/plugin/sdk）解析成一份符号索引，再用索引
// 给编辑器提供补全与诊断。
//
// 之所以不用一个真正的语言服务器：插件代码只依赖这两个包，契约面很窄，
// 把它们的类型、字段、方法、环境变量常量读出来就够了；同时整个过程是纯
// 本地 AST 解析，没有外部进程、没有网络，秒级可用，也容易测试。
package codeintel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Field 是结构体里的一个字段。
type Field struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Tag  string `json:"tag,omitempty"`
	Doc  string `json:"doc,omitempty"`
}

// Method 是类型上的一个方法。
type Method struct {
	Name string `json:"name"`
	Sig  string `json:"sig"`
	Doc  string `json:"doc,omitempty"`
}

// Type 是索引里的一个类型。
type Type struct {
	Pkg     string   `json:"pkg"`
	Name    string   `json:"name"`
	Kind    string   `json:"kind"` // struct / interface / other
	Doc     string   `json:"doc"`
	Fields  []Field  `json:"fields,omitempty"`
	Methods []Method `json:"methods,omitempty"`
}

// Func 是包级函数。
type Func struct {
	Pkg  string `json:"pkg"`
	Name string `json:"name"`
	Sig  string `json:"sig"`
	Doc  string `json:"doc,omitempty"`
}

// Const 是包级常量。
type Const struct {
	Pkg   string `json:"pkg"`
	Name  string `json:"name"`
	Value string `json:"value"`
	Doc   string `json:"doc,omitempty"`
}

// EnvVar 是 US_ 开头的环境变量契约。
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Doc   string `json:"doc,omitempty"`
}

// Index 是插件契约的符号索引。
type Index struct {
	Root   string            `json:"root"`
	Pkgs   []string          `json:"pkgs"`
	Types  map[string]*Type  `json:"-"`
	Funcs  []*Func           `json:"funcs"`
	Consts []*Const          `json:"consts"`
	Envs   []EnvVar          `json:"envs"`
	Files  int               `json:"files"`
	Built  time.Time         `json:"built"`
	Err    string            `json:"err,omitempty"`
	Extra  map[string]string `json:"extra,omitempty"`
}

// Empty 返回一个可用但什么都没有的索引：US 源码找不到时编辑器仍然能用。
func Empty() *Index {
	return &Index{Types: map[string]*Type{}, Built: time.Now()}
}

// Build 解析 US 源码里的插件契约。任何一个文件解析失败都跳过——索引是辅助，
// 不能因为内核源码里有一处写坏就整体不可用。
func Build(usRoot string) *Index {
	idx := Empty()
	idx.Root = usRoot
	if usRoot == "" {
		idx.Err = "没有配置 US 源码根，补全与诊断不可用"
		return idx
	}
	pkgDirs := []struct{ pkg, dir string }{
		{"plugin", filepath.Join(usRoot, "platform", "plugin")},
		{"sdk", filepath.Join(usRoot, "platform", "plugin", "sdk")},
	}
	for _, pd := range pkgDirs {
		ents, err := os.ReadDir(pd.dir)
		if err != nil {
			idx.Err = "读取 " + pd.dir + " 失败: " + err.Error()
			continue
		}
		idx.Pkgs = append(idx.Pkgs, pd.pkg)
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pd.dir, e.Name()), nil, parser.ParseComments)
			if err != nil {
				continue
			}
			idx.Files++
			idx.collect(pd.pkg, f)
		}
	}
	sort.Slice(idx.Funcs, func(i, j int) bool {
		if idx.Funcs[i].Pkg != idx.Funcs[j].Pkg {
			return idx.Funcs[i].Pkg < idx.Funcs[j].Pkg
		}
		return idx.Funcs[i].Name < idx.Funcs[j].Name
	})
	sort.Slice(idx.Envs, func(i, j int) bool { return idx.Envs[i].Value < idx.Envs[j].Value })
	return idx
}

func (idx *Index) collect(pkg string, f *ast.File) {
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			doc := text(d.Doc)
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					t := &Type{Pkg: pkg, Name: s.Name.Name, Kind: kindOf(s.Type), Doc: joinDoc(doc, text(s.Doc))}
					if st, ok := s.Type.(*ast.StructType); ok && st.Fields != nil {
						for _, fld := range st.Fields.List {
							ft := exprString(fld.Type)
							tag := ""
							if fld.Tag != nil {
								tag, _ = strconv.Unquote(fld.Tag.Value)
							}
							if len(fld.Names) == 0 {
								t.Fields = append(t.Fields, Field{Name: embeddedName(ft), Type: ft, Tag: tag, Doc: text(fld.Doc)})
								continue
							}
							for _, n := range fld.Names {
								t.Fields = append(t.Fields, Field{Name: n.Name, Type: ft, Tag: tag, Doc: text(fld.Doc)})
							}
						}
					}
					idx.Types[pkg+"."+s.Name.Name] = t
				case *ast.ValueSpec:
					if d.Tok != token.CONST {
						continue
					}
					for i, n := range s.Names {
						val := ""
						if i < len(s.Values) {
							val = exprString(s.Values[i])
							if lit, ok := s.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if unq, err := strconv.Unquote(lit.Value); err == nil {
									val = unq
								}
							}
						}
						c := &Const{Pkg: pkg, Name: n.Name, Value: val, Doc: joinDoc(doc, text(s.Doc))}
						idx.Consts = append(idx.Consts, c)
						if pkg == "plugin" && strings.HasPrefix(val, "US_") {
							idx.Envs = append(idx.Envs, EnvVar{Name: n.Name, Value: val, Doc: c.Doc})
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil {
				idx.Funcs = append(idx.Funcs, &Func{Pkg: pkg, Name: d.Name.Name, Sig: signature(d.Type), Doc: text(d.Doc)})
				continue
			}
			recv := recvName(d.Recv)
			key := pkg + "." + recv
			t, ok := idx.Types[key]
			if !ok {
				t = &Type{Pkg: pkg, Name: recv, Kind: "other"}
				idx.Types[key] = t
			}
			t.Methods = append(t.Methods, Method{Name: d.Name.Name, Sig: signature(d.Type), Doc: text(d.Doc)})
		}
	}
}

func kindOf(e ast.Expr) string {
	switch e.(type) {
	case *ast.StructType:
		return "struct"
	case *ast.InterfaceType:
		return "interface"
	}
	return "other"
}

func embeddedName(ft string) string {
	if i := strings.LastIndex(ft, "."); i >= 0 {
		return ft[i+1:]
	}
	return ft
}

func recvName(fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	return strings.TrimPrefix(strings.TrimPrefix(exprString(fl.List[0].Type), "*"), "*")
}

func exprString(e ast.Expr) string {
	if e == nil {
		return ""
	}
	return types.ExprString(e)
}

// signature 生成一段可读签名，例如 func(req plugin.Request, host *sdk.Host)。
func signature(ft *ast.FuncType) string {
	return "func(" + fieldList(ft.Params) + ")" + resultPart(ft.Results)
}

func fieldList(fl *ast.FieldList) string {
	if fl == nil {
		return ""
	}
	parts := make([]string, 0, len(fl.List))
	for _, f := range fl.List {
		t := exprString(f.Type)
		if len(f.Names) == 0 {
			parts = append(parts, t)
			continue
		}
		names := make([]string, 0, len(f.Names))
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
		parts = append(parts, strings.Join(names, ", ")+" "+t)
	}
	return strings.Join(parts, ", ")
}

func resultPart(fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	s := fieldList(fl)
	if len(fl.List) > 1 {
		return " (" + s + ")"
	}
	if strings.Contains(s, " ") {
		return " (" + s + ")"
	}
	return " " + s
}

func text(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.TrimSpace(cg.Text())
}

func joinDoc(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

// Stats 是给界面显示的一行索引概况。
func (idx *Index) Stats() map[string]int {
	fields := 0
	for _, t := range idx.Types {
		fields += len(t.Fields)
	}
	return map[string]int{
		"files":  idx.Files,
		"types":  len(idx.Types),
		"fields": fields,
		"funcs":  len(idx.Funcs),
		"consts": len(idx.Consts),
		"envs":   len(idx.Envs),
	}
}

// Type 按 "pkg.Name" 取类型。
func (idx *Index) Type(key string) (*Type, bool) {
	if idx == nil {
		return nil, false
	}
	t, ok := idx.Types[key]
	return t, ok
}

// Member 判断类型是否有某个字段或方法。
func (t *Type) Member(name string) (kind string, typ string, ok bool) {
	for _, f := range t.Fields {
		if f.Name == name {
			return "field", f.Type, true
		}
	}
	for _, m := range t.Methods {
		if m.Name == name {
			return "method", m.Sig, true
		}
	}
	return "", "", false
}
