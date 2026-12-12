// Package buildx 负责把单元变成可安装的插件包：编译、打包、装进平台。
//
// 编译走本机的 go 工具链（GOWORK=off，避免被外面的 go.work 干扰）；
// 打包只收运行期需要的东西（清单、入口、页面、静态资源），源码不进包；
// 安装复用平台自己的管理接口，所以校验、解压、探测这些规则不需要在这里重写。
package buildx

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Result 是一次编译的结果。
type Result struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
	MS     int64  `json:"ms"`
	Exe    string `json:"exe,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Runner 用本机 go 工具链构建单元。
type Runner struct {
	GoBin string
}

// Build 在单元目录里编译入口文件。产出直接落在单元目录下（与清单 entry 对齐）。
func (r *Runner) Build(ctx context.Context, unitDir, entry string) Result {
	start := time.Now()
	goBin := r.GoBin
	if goBin == "" {
		goBin = "go"
	}
	if entry == "" {
		return Result{Error: "清单没有声明 entry，纯页面插件不需要构建"}
	}
	cctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, goBin, "build", "-trimpath", "-buildvcs=false", "-o", entry, ".")
	cmd.Dir = unitDir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	if len(out) > 64000 {
		out = out[:32000] + "\n…\n" + out[len(out)-32000:]
	}
	res := Result{OK: err == nil, Output: out, MS: time.Since(start).Milliseconds()}
	if err != nil {
		res.Error = err.Error()
		if cctx.Err() == context.DeadlineExceeded {
			res.Error = "构建超时（180 秒）"
		}
		return res
	}
	res.Exe = filepath.Join(unitDir, entry)
	return res
}

// PackageOptions 是一次打包的输入。
type PackageOptions struct {
	UnitDir string
	ID      string
	Entry   string
	OutPath string // 目标 zip；为空时写到 <unitDir>/.designer/<id>.zip
}

// assets 是运行期需要一并带上的目录：页面与静态资源常放在这些名字下。
var assets = []string{"assets", "static", "web", "public", "templates", "pages"}

// Package 打一个平台能直接装的 zip。包内是扁平结构：plugin.json 必须在最浅层。
func Package(o PackageOptions) (string, int64, error) {
	if o.ID == "" {
		return "", 0, fmt.Errorf("缺少插件 id")
	}
	out := o.OutPath
	if out == "" {
		out = filepath.Join(o.UnitDir, ".designer", o.ID+".zip")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", 0, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, path string) error {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(raw)
		return err
	}
	if err := add("plugin.json", filepath.Join(o.UnitDir, "plugin.json")); err != nil {
		return "", 0, err
	}
	if o.Entry != "" {
		if err := add(o.Entry, filepath.Join(o.UnitDir, filepath.FromSlash(o.Entry))); err != nil {
			return "", 0, fmt.Errorf("打包失败（entry 不存在或读不了）: %w", err)
		}
	}
	for _, name := range []string{"page.html", "README.md", "LICENSE"} {
		p := filepath.Join(o.UnitDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			if err := add(name, p); err != nil {
				return "", 0, err
			}
		}
	}
	for _, dir := range assets {
		root := filepath.Join(o.UnitDir, dir)
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(o.UnitDir, path)
			if err != nil {
				return nil
			}
			if st, err := d.Info(); err == nil && st.Size() > 64<<20 {
				return nil
			}
			return add(filepath.ToSlash(rel), path)
		})
		if err != nil {
			return "", 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return "", 0, err
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return "", 0, err
	}
	return out, int64(buf.Len()), nil
}

// Client 是平台管理接口的最小客户端：只用到安装与常驻控制两组。
type Client struct {
	Base string
	HTTP *http.Client
}

// NewClient 用本实例的控制台地址构造客户端。
func NewClient(adminAddr string) *Client {
	base := strings.TrimSpace(adminAddr)
	if base == "" {
		base = "127.0.0.1:8081"
	}
	if !strings.HasPrefix(base, "http") {
		base = "http://" + base
	}
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{Timeout: 120 * time.Second}}
}

// Install 把 zip 交给平台的安装接口。返回平台解析出的插件信息。
func (c *Client) Install(ctx context.Context, zipPath string) (map[string]any, error) {
	f, err := os.Open(zipPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(zipPath))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/api/plugins/install", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.do(req)
}

// Service 控制一个常驻插件的启停。
func (c *Client) Service(ctx context.Context, id, action string) (map[string]any, error) {
	payload, _ := json.Marshal(map[string]string{"action": action})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/api/plugins/"+urlPath(id)+"/service", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

// Toggle 启用或停用插件。
func (c *Client) Toggle(ctx context.Context, id string, enabled bool) (map[string]any, error) {
	payload, _ := json.Marshal(map[string]bool{"enabled": enabled})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/api/plugins/"+urlPath(id)+"/toggle", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

// Plugin 查一个插件的当前状态。
func (c *Client) Plugin(ctx context.Context, id string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/api/plugins", nil)
	if err != nil {
		return nil, err
	}
	all, err := c.do(req)
	if err != nil {
		return nil, err
	}
	items, _ := all["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if fmt.Sprint(m["id"]) == id {
			return m, nil
		}
	}
	return nil, fmt.Errorf("插件池里没有 %s", id)
}

func (c *Client) do(req *http.Request) (map[string]any, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上控制台 %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("接口返回的不是 JSON（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		if e, ok := out["error"].(map[string]any); ok {
			return out, fmt.Errorf("%v: %v", e["code"], e["message"])
		}
		return out, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return out, nil
}

func urlPath(id string) string {
	r := strings.NewReplacer("/", "", "\\", "", "?", "", "#", "", " ", "")
	return r.Replace(id)
}
