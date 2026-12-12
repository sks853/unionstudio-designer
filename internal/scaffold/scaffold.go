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
		caps = []string{"echo"}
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
		tmpl := oneshotTmpl
		if spec.Kind == KindService {
			tmpl = serviceTmpl
		}
		if err := writeGo(filepath.Join(dir, "main.go"), tmpl, spec); err != nil {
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
	t, err := template.New("main.go").Parse(tmpl)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, spec); err != nil {
		return err
	}
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return fmt.Errorf("生成的 main.go 不是合法 Go 代码: %w", err)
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
	b.WriteString("\n在 UnionStudio Designer 里点「构建 → 联调 → 安装」即可完成一次闭环；\n")
	b.WriteString("也可以直接在本目录执行 `go build -o " + ExeName(s.ID) + " .`。\n")
	return b.String()
}
