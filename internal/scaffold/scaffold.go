// Package scaffold 负责从模板生成一个可构建的插件工程：清单、go.mod、
// 入口代码与页面。生成物必须一步到位能用——用户点「新建」之后立刻按
// 构建就能通过，否则模板本身就是第一个坑。
package scaffold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"

	"unionstudio/platform/plugin"

	"unionstudiodesigner/internal/workspace"
)

// Kind 是生成形态：oneshot / service / page。
const (
	KindOneshot = "oneshot"
	KindService = "service"
	KindPage    = "page"
)

// Spec 是一次生成的输入。
type Spec struct {
	ID           string
	Name         string
	Version      string
	Description  string
	Kind         string
	Capabilities []string
	Config       []plugin.Field
	PortName     string
	PortLabel    string
	MountPath    string
	USRoot       string
}

// ExeName 返回当前平台上入口文件的名字：清单里的 entry 必须与产物一致。
func ExeName(id string) string {
	if runtime.GOOS == "windows" {
		return id + ".exe"
	}
	return id
}

// Normalize 补齐缺省值：模板对空值敏感，先在这里收敛。
func (s *Spec) Normalize() {
	s.ID = strings.TrimSpace(s.ID)
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		s.Name = s.ID
	}
	if s.Version == "" {
		s.Version = "0.1.0"
	}
	switch s.Kind {
	case KindService, KindPage:
	default:
		s.Kind = KindOneshot
	}
	if s.PortName == "" {
		s.PortName = "http"
	}
	if s.PortLabel == "" {
		s.PortLabel = "HTTP 端口"
	}
	if s.MountPath == "" {
		s.MountPath = "/plugin/" + s.ID
	}
	caps := make([]string, 0, len(s.Capabilities))
	for _, c := range s.Capabilities {
		if c = strings.TrimSpace(strings.ToLower(c)); c != "" {
			caps = append(caps, c)
		}
	}
	if len(caps) == 0 && s.Kind != KindPage {
		// 示例操作直接用中文名：界面与清单里不出现英文术语，
		// 操作标识只是协议里的字符串，插件作者可以随意命名。
		if s.Kind == KindService {
			caps = []string{"回显", "报时"}
		} else {
			caps = []string{"回显", "报时", "求和"}
		}
	}
	s.Capabilities = caps
}

// manifestOut 是写进 plugin.json 的结构。单独定义而不是复用 plugin.Manifest：
// 后者带一堆零值字段，写出来是 "args": null 这种噪声。
type manifestOut struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Version      string              `json:"version,omitempty"`
	Description  string              `json:"description,omitempty"`
	Kind         string              `json:"kind"`
	Container    string              `json:"container,omitempty"`
	UI           *uiOut              `json:"ui,omitempty"`
	Entry        string              `json:"entry,omitempty"`
	Protocol     int                 `json:"protocol"`
	TimeoutSec   int                 `json:"timeout_sec,omitempty"`
	Capabilities []string            `json:"capabilities,omitempty"`
	Config       []plugin.Field      `json:"config,omitempty"`
	Service      *plugin.ServiceSpec `json:"service,omitempty"`
}

type uiOut struct {
	Mode string `json:"mode"`
}

// Create 在 dir 生成一个完整单元。dir 必须为空或不存在。
func Create(dir string, spec Spec) error {
	spec.Normalize()
	if spec.ID == "" {
		return fmt.Errorf("插件 id 不能为空")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	kind := plugin.KindOneshot
	if spec.Kind == KindService {
		kind = plugin.KindService
	}
	m := manifestOut{
		ID: spec.ID, Name: spec.Name, Version: spec.Version, Description: spec.Description,
		Kind: kind, Container: plugin.DefaultContainer, Protocol: plugin.ProtocolVersion,
		Capabilities: spec.Capabilities, Config: spec.Config,
	}
	if spec.Kind == KindPage || spec.Kind == KindService {
		m.UI = &uiOut{Mode: plugin.ModeCustom}
	}
	switch spec.Kind {
	case KindService:
		m.Entry = ExeName(spec.ID)
		m.Service = &plugin.ServiceSpec{
			Ports:        []plugin.PortSpec{{Name: spec.PortName, Label: spec.PortLabel}},
			Mounts:       []plugin.MountSpec{{Path: spec.MountPath, Port: spec.PortName}},
			HeartbeatSec: 15,
		}
	case KindPage:
		// 纯页面：没有 entry，也不起进程。
	default:
		m.Entry = ExeName(spec.ID)
	}
	raw, err := marshalJSON(m)
	if err != nil {
		return err
	}
	if err := workspace.WriteFileAtomic(filepath.Join(dir, plugin.ManifestFile), raw); err != nil {
		return err
	}

	if spec.Kind == KindPage {
		if err := writeTemplate(filepath.Join(dir, "page.html"), pageTmpl, spec); err != nil {
			return err
		}
	} else {
		tmpl := pluginTmpl
		if spec.Kind == KindService {
			tmpl = pluginServiceTmpl
		}
		// 作者文件：业务回调都写在这里。
		if err := writeGo(filepath.Join(dir, "plugin.go"), tmpl, spec); err != nil {
			return err
		}
		// 入口文件：由设计器生成并维护，作者不改。
		if err := WriteEntry(dir, spec.Kind, spec.ID); err != nil {
			return err
		}
	}
	if err := workspace.WriteFileAtomic(filepath.Join(dir, "README.md"), []byte(readme(spec))); err != nil {
		return err
	}
	if err := EnsureGoMod(dir, spec.ID, spec.USRoot); err != nil {
		return err
	}
	return workspace.WriteFileAtomic(filepath.Join(dir, ".gitignore"), []byte("# 构建产物与工作区缓存\n*.exe\n"+spec.ID+"\n.designer/\n"))
}

// EntryFile 是设计器拥有的进程入口文件名。它不是作者的代码：文件树里不显示，
// 每次构建由设计器重写。作者写的只有 plugin.go 里的五个时态回调。
const EntryFile = workspace.EntryFileName

// entryMarker 是生成入口的头部标记，用来认出"这是我们写的"，从而安全地清理旧文件。
const entryMarker = "由 UnionStudioDesigner 生成"

// EntryOwned 判断某个相对路径是不是设计器维护的入口文件。
func EntryOwned(rel string) bool {
	return strings.EqualFold(filepath.ToSlash(rel), EntryFile)
}

// WriteEntry 按形态重写入口文件：一次性调 Run，常驻调 RunService。
func WriteEntry(dir, kind, id string) error {
	tmpl := entryTmpl
	if kind == plugin.KindService {
		tmpl = entryServiceTmpl
	}
	if err := writeGo(filepath.Join(dir, EntryFile), tmpl, Spec{ID: id, Kind: kind}); err != nil {
		return err
	}
	return dropStaleEntry(dir, EntryFile)
}

// dropStaleEntry 删掉以前版本留下的、同样由设计器生成的旧入口（例如 main.go）。
// 只删带生成标记的文件：作者自己写的同名文件不碰，交给 CheckUserMain 去报错。
func dropStaleEntry(dir, keep string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.EqualFold(name, keep) || !strings.HasSuffix(strings.ToLower(name), ".go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if !strings.Contains(string(raw[:min(len(raw), 256)]), entryMarker) {
			continue
		}
		if strings.Contains(string(raw), "func main(") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return nil
}

// CheckUserMain 找出作者自己写的 main 函数：插件没有自己的主函数，
// 入口只有设计器生成的那一个。返回相对路径（含行号）供界面直接展示。
func CheckUserMain(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var hits []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".go") || strings.EqualFold(name, EntryFile) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(raw), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "//") {
				continue
			}
			if strings.HasPrefix(t, "func main(") {
				hits = append(hits, fmt.Sprintf("%s:%d", name, i+1))
			}
		}
	}
	return hits, nil
}

// EnsureEntry 在构建前把入口文件拉回正轨：作者误改、误删都能自动恢复。
func EnsureEntry(dir string, mf *plugin.Manifest) error {
	if mf == nil || mf.Entry == "" {
		return nil
	}
	return WriteEntry(dir, mf.Kind, mf.ID)
}

func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// EnsureGoMod 写入（或修复）单元的 go.mod：模块名用单元 id，
// 并把 US 源码根以相对路径 replace 进来，构建时不需要联网也不需要 GOPATH。
func EnsureGoMod(dir, module, usRoot string) error {
	if module == "" {
		module = filepath.Base(dir)
	}
	rel := ".."
	if usRoot != "" {
		if r, err := filepath.Rel(dir, usRoot); err == nil {
			rel = filepath.ToSlash(r)
		} else {
			// 跨盘符时没法相对：Windows 上 C: 的工作区指向 D: 的源码，
			// 只有绝对路径能把 replace 表达出来。
			rel = filepath.ToSlash(usRoot)
		}
	}
	body := fmt.Sprintf("module %s\n\ngo 1.24\n\nrequire unionstudio v0.0.0\n\nreplace unionstudio => %s\n", module, rel)
	return workspace.WriteFileAtomic(filepath.Join(dir, "go.mod"), []byte(body))
}

func writeTemplate(path, tmpl string, spec Spec) error {
	t, err := template.New(filepath.Base(path)).Parse(tmpl)
	if err != nil {
		return fmt.Errorf("模板 %s 解析失败: %w", filepath.Base(path), err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, spec); err != nil {
		return err
	}
	return workspace.WriteFileAtomic(path, buf.Bytes())
}

func writeGo(path, tmpl string, spec Spec) error {
	t, err := template.New(filepath.Base(path)).Parse(tmpl)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, spec); err != nil {
		return err
	}
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return fmt.Errorf("生成的 %s 不是合法 Go 代码: %w", filepath.Base(path), err)
	}
	return workspace.WriteFileAtomic(path, formatted)
}

func readme(s Spec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", s.Name, s.Description)
	fmt.Fprintf(&b, "- 插件 id：`%s`\n- 形态：`%s`\n", s.ID, s.Kind)
	if len(s.Capabilities) > 0 {
		fmt.Fprintf(&b, "- 能力：%s\n", strings.Join(s.Capabilities, ", "))
	}
	if s.Kind != KindPage {
		b.WriteString("\n业务写在 `plugin.go`：插件没有自己的 main，只有五个时态和一个响应回调。\n")
		b.WriteString("`Create` / `Start` / `Stop` / `Destroy` / `Heartbeat` 由 US 拉起的运行时按序调度，`Handle` 应答平台请求。\n")
		b.WriteString("`" + EntryFile + "` 是设计器生成的入口，文件树里不显示，每次构建都会重写。\n")
	}
	b.WriteString("\n在 UnionStudio Designer 里点「构建 → 联调 → 安装」即可完成一次闭环。\n")
	return b.String()
}
