package codeintel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strings"
)

// Item 是一条补全候选。
type Item struct {
	Label  string `json:"label"`
	Kind   string `json:"kind"` // field / method / func / type / const / var / keyword / snippet
	Detail string `json:"detail,omitempty"`
	Doc    string `json:"doc,omitempty"`
	Insert string `json:"insert"`
}

// Result 是一次补全的结果。Context 给界面显示"当前在补全什么"。
type Result struct {
	Items   []Item `json:"items"`
	Context string `json:"context,omitempty"`
	Word    string `json:"word"`
}

// builtinOps 是协议内置动作：平台按固定语义调用，不需要声明能力。
var builtinOps = []string{"describe", "search", "files", "resolve", "detail", "siblings", "logo"}

// Complete 在 offset 处给出候选。src 是编辑器里的完整正文。
func (idx *Index) Complete(src string, offset int) Result {
	if offset < 0 || offset > len(src) {
		offset = len(src)
	}
	start := identStart(src, offset)
	word := src[start:offset]
	res := Result{Word: word}

	// 1. 选择器：xxx. 之后补成员。
	if start > 0 && src[start-1] == '.' {
		rEnd := start - 1
		rStart := identStart(src, rEnd)
		recv := src[rStart:rEnd]
		if recv != "" {
			return idx.completeSelector(src, recv, word, res)
		}
	}

	// 2. 复合字面量内部：plugin.Response{ ... } 里补字段名。
	if pkg, typ, used, ok := compositeAt(src, offset); ok {
		if t, found := idx.Type(pkg + "." + typ); found {
			res.Context = "字段 " + t.Name
			for _, f := range t.Fields {
				if used[f.Name] || !prefixOK(f.Name, word) {
					continue
				}
				res.Items = append(res.Items, Item{
					Label: f.Name, Kind: "field", Detail: f.Type, Doc: f.Doc, Insert: f.Name,
				})
			}
			if len(res.Items) > 0 {
				return res
			}
		}
	}

	// 3. 普通标识符位置：关键字、文件内声明、代码片段。
	res.Context = "标识符"
	res.Items = idx.bareItems(src, offset, word)
	return res
}

func (idx *Index) completeSelector(src, recv, word string, res Result) Result {
	if idx == nil {
		return res
	}
	// 包名直接给包级符号。
	if recv == "plugin" || recv == "sdk" {
		res.Context = "包 " + recv
		for _, t := range sortedTypes(idx, recv) {
			if !prefixOK(t.Name, word) {
				continue
			}
			detail := t.Kind
			if t.Kind == "struct" {
				detail = "struct · " + itoa(len(t.Fields)) + " 字段"
			}
			res.Items = append(res.Items, Item{Label: t.Name, Kind: "type", Detail: detail, Doc: t.Doc, Insert: t.Name})
		}
		for _, f := range idx.Funcs {
			if f.Pkg != recv || !prefixOK(f.Name, word) {
				continue
			}
			res.Items = append(res.Items, Item{Label: f.Name, Kind: "func", Detail: f.Sig, Doc: f.Doc, Insert: f.Name})
		}
		for _, c := range idx.Consts {
			if c.Pkg != recv || !prefixOK(c.Name, word) {
				continue
			}
			res.Items = append(res.Items, Item{Label: c.Name, Kind: "const", Detail: c.Value, Doc: c.Doc, Insert: c.Name})
		}
		sortItems(res.Items)
		return res
	}

	key := idx.ResolveIn(src, recv)
	if key == "" {
		return res
	}
	t, ok := idx.Type(key)
	if !ok {
		return res
	}
	res.Context = recv + " · " + t.Name
	for _, f := range t.Fields {
		if !prefixOK(f.Name, word) {
			continue
		}
		res.Items = append(res.Items, Item{Label: f.Name, Kind: "field", Detail: f.Type, Doc: f.Doc, Insert: f.Name})
	}
	for _, m := range t.Methods {
		if !prefixOK(m.Name, word) {
			continue
		}
		res.Items = append(res.Items, Item{Label: m.Name, Kind: "method", Detail: m.Sig, Doc: m.Doc, Insert: m.Name})
	}
	sortItems(res.Items)
	return res
}

func sortedTypes(idx *Index, pkg string) []*Type {
	out := make([]*Type, 0, 8)
	for _, t := range idx.Types {
		if t.Pkg == pkg && (t.Kind == "struct" || t.Kind == "interface") {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var (
	// 显式声明：req plugin.Request / host *sdk.Host（参数、字段、var 都长这样）。
	reDecl = regexp.MustCompile(`(?m)\b([A-Za-z_][A-Za-z0-9_]*)\s+\*?\s*(plugin|sdk)\.([A-Za-z_][A-Za-z0-9_]*)`)
	// 短声明：resp := plugin.Response{...}
	reShort = regexp.MustCompile(`(?m)\b([A-Za-z_][A-Za-z0-9_]*)\s*:=\s*\*?\s*(plugin|sdk)\.([A-Za-z_][A-Za-z0-9_]*)`)
)

// ResolveIn 在给定源码里解析变量类型；编辑器每次请求都带全文，
// 所以不需要缓存，也不会被别的文件干扰。
func (idx *Index) ResolveIn(src, name string) string {
	if idx == nil || name == "" {
		return ""
	}
	for _, m := range reDecl.FindAllStringSubmatch(src, -1) {
		if m[1] == name {
			if _, ok := idx.Type(m[2] + "." + m[3]); ok {
				return m[2] + "." + m[3]
			}
		}
	}
	for _, m := range reShort.FindAllStringSubmatch(src, -1) {
		if m[1] == name {
			if _, ok := idx.Type(m[2] + "." + m[3]); ok {
				return m[2] + "." + m[3]
			}
		}
	}
	if byName, ok := commonNames[name]; ok {
		if _, found := idx.Type(byName); found {
			return byName
		}
	}
	return ""
}

var commonNames = map[string]string{
	"req":      "plugin.Request",
	"request":  "plugin.Request",
	"resp":     "plugin.Response",
	"res":      "plugin.Response",
	"response": "plugin.Response",
	"host":     "sdk.Host",
	"m":        "plugin.Manifest",
	"mf":       "plugin.Manifest",
	"manifest": "plugin.Manifest",
	"field":    "plugin.Field",
	"f":        "plugin.Field",
}

// goWords 是 Go 关键字与内建标识符的全集。
// 只挑一部分列出来会有一个很难查的后果：输入几个字母后没有任何候选，
// 界面上看起来就是「补全根本没反应」。
var goWords = []string{
	"break", "case", "chan", "const", "continue", "default", "defer", "else",
	"fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
	"map", "package", "range", "return", "select", "struct", "switch", "type", "var",
}

var builtinWords = []string{
	"any", "append", "bool", "byte", "cap", "close", "comparable", "complex",
	"complex64", "complex128", "copy", "delete", "error", "false", "float32",
	"float64", "imag", "int", "int8", "int16", "int32", "int64", "iota", "len",
	"make", "new", "nil", "panic", "print", "println", "real", "recover", "rune",
	"string", "true", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
}

func (idx *Index) bareItems(src string, offset int, word string) []Item {
	var out []Item
	add := func(words []string, kind, detail string) {
		for _, w := range words {
			if prefixOK(w, word) {
				out = append(out, Item{Label: w, Kind: kind, Detail: detail, Insert: w})
			}
		}
	}
	add(goWords, "keyword", "关键字")
	add(builtinWords, "keyword", "内建")
	out = append(out, declaredNames(src, offset, word)...)

	for _, sn := range snippets {
		if prefixOK(sn.Trigger, word) {
			out = append(out, Item{Label: sn.Trigger, Kind: "snippet", Detail: sn.Detail, Insert: sn.Body})
		}
	}
	sortItems(out)
	return out
}

// declaredNames 收集当前文件里的顶层声明与所在函数的参数名，让补全能补到
// 用户自己刚写下的东西——这是"补全"最常被用到的部分，比补 SDK 更频繁。
//
// 编辑中的代码几乎总是「语法不完整」的（少个右括号、正在敲一半的字符串），
// 但 Go 的解析器会带着错误返回一棵部分 AST；只要拿到这棵树就够用，不能因为
// 有语法错误就整个放弃——否则补全在最需要的时候正好失效。
func declaredNames(src string, offset int, word string) []Item {
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, "edit.go", src, parser.SkipObjectResolution|parser.AllErrors)
	if f == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []Item
	add := func(name, kind, detail string) {
		if name == "" || name == "_" || seen[name] || !prefixOK(name, word) {
			return
		}
		seen[name] = true
		out = append(out, Item{Label: name, Kind: kind, Detail: detail, Insert: name})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				add(d.Name.Name, "func", signature(d.Type))
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					add(s.Name.Name, "type", "本文件类型")
				case *ast.ValueSpec:
					for _, n := range s.Names {
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						add(n.Name, kind, "本文件声明")
					}
				}
			}
		}
	}
	// 光标所在函数的参数。
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		start := fset.Position(fd.Body.Pos()).Offset
		end := fset.Position(fd.Body.End()).Offset
		if offset < start || offset > end {
			continue
		}
		if fd.Type.Params != nil {
			for _, fld := range fd.Type.Params.List {
				for _, n := range fld.Names {
					add(n.Name, "var", exprString(fld.Type))
				}
			}
		}
		// 函数体里在光标之前出现过的局部变量：用户自己刚写下的名字，
		// 比补 SDK 更常被用到。
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if n == nil || fset.Position(n.End()).Offset > offset {
				return true // 还没写到的代码不能剪枝，继续往下找光标之前的部分
			}
			switch s := n.(type) {
			case *ast.AssignStmt:
				if s.Tok != token.DEFINE {
					return true
				}
				for i, lhs := range s.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok {
						continue
					}
					detail := ""
					if i < len(s.Rhs) {
						detail = "本函数内声明"
					}
					add(id.Name, "var", detail)
				}
			case *ast.GenDecl:
				for _, spec := range s.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							add(n.Name, "var", "本函数内声明")
						}
					}
				}
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{s.Key, s.Value} {
					if id, ok := e.(*ast.Ident); ok {
						add(id.Name, "var", "range 变量")
					}
				}
			}
			return true
		})
	}
	return out
}

type snippet struct {
	Trigger string
	Detail  string
	Body    string
}

var snippets = []snippet{
	{
		Trigger: "switchreq",
		Detail:  "按 req.Op 分派并兜底",
		Body: "switch req.Op {\n" +
			"case \"describe\":\n" +
			"\treturn plugin.Response{OK: true, Name: \"\", Version: \"1.0.0\", Capabilities: []string{}}\n" +
			"}\n" +
			"return plugin.Response{OK: false, Error: \"不支持的操作: \" + req.Op}",
	},
	{Trigger: "okresp", Detail: "成功响应", Body: "plugin.Response{OK: true}"},
	{Trigger: "errresp", Detail: "失败响应", Body: "plugin.Response{OK: false, Error: \"\"}"},
	{Trigger: "hostlog", Detail: "写宿主日志", Body: "host.Log(\"info\", \"\")"},
	{Trigger: "portenv", Detail: "读注入端口", Body: "os.Getenv(plugin.PortEnv(\"http\"))"},
	{Trigger: "servestart", Detail: "常驻入口（很少需要手写）", Body: "sdk.ServeService(func(req plugin.Request, host *sdk.Host) plugin.Response {})"},
}

// compositeAt 判断 offset 是否落在 plugin.X{ ... } 内部，返回类型与已用字段。
func compositeAt(src string, offset int) (pkg, typ string, used map[string]bool, ok bool) {
	depth := 0
	open := -1
	for i := offset - 1; i >= 0; i-- {
		switch src[i] {
		case '}':
			depth++
		case '{':
			if depth == 0 {
				open = i
				i = -1
			} else {
				depth--
			}
		}
	}
	if open <= 0 {
		return "", "", nil, false
	}
	j := open - 1
	for j >= 0 && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
		j--
	}
	end := j + 1
	start := selectorStart(src, end)
	sel := src[start:end] // Response 或 plugin.Response
	dot := strings.IndexByte(sel, '.')
	if dot < 0 {
		return "", "", nil, false
	}
	pkg = sel[:dot]
	typ = sel[dot+1:]
	if pkg != "plugin" && pkg != "sdk" {
		return "", "", nil, false
	}
	used = map[string]bool{}
	// 已写过的键：Key: value 在顶层（深度 0）。
	depth = 0
	for i := open + 1; i < offset && i < len(src); i++ {
		switch src[i] {
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			depth--
		case ':':
			if depth == 0 {
				k := i - 1
				for k > open && (src[k] == ' ' || src[k] == '\t' || src[k] == '\n' || src[k] == '\r') {
					k--
				}
				ke := k + 1
				ks := identStart(src, ke)
				if ke > ks {
					used[src[ks:ke]] = true
				}
			}
		}
	}
	return pkg, typ, used, true
}

// selectorStart 向左吃掉 a.b.c 这样的链，用于识别字面量类型名。
func selectorStart(src string, pos int) int {
	i := pos
	for i > 0 {
		b := src[i-1]
		if isIdentByte(b) || b == '.' {
			i--
			continue
		}
		break
	}
	return i
}

func identStart(src string, pos int) int {
	i := pos
	for i > 0 && isIdentByte(src[i-1]) {
		i--
	}
	return i
}

func isIdentByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func prefixOK(name, word string) bool {
	if word == "" {
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), strings.ToLower(word))
}

func sortItems(items []Item) {
	rank := map[string]int{
		"field": 0, "method": 1, "func": 2, "type": 3, "const": 4, "var": 5, "keyword": 6, "snippet": 7,
	}
	sort.SliceStable(items, func(i, j int) bool {
		if rank[items[i].Kind] != rank[items[j].Kind] {
			return rank[items[i].Kind] < rank[items[j].Kind]
		}
		return items[i].Label < items[j].Label
	})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
