package probe

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/buildx"

	"unionstudiodesigner/internal/scaffold"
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

// buildDemo 生成并编译一个最小插件，返回产物路径。测试结束后由 TempDir 清理。
func buildDemo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("没有 go 命令")
	}
	dir := filepath.Join(t.TempDir(), "demo")
	if err := scaffold.Create(dir, scaffold.Spec{
		ID: "demo", Name: "联调演示", Kind: plugin.KindOneshot,
		Capabilities: []string{"回显"}, USRoot: usRoot(t),
	}); err != nil {
		t.Fatalf("scaffold: %v", err)
	}
	exe := filepath.Join(dir, scaffold.ExeName("demo"))
	// 入口由构建器注入：模板里没有 main，直接 go build 会缺主函数。
	raw, err := os.ReadFile(filepath.Join(dir, plugin.ManifestFile))
	if err != nil {
		t.Fatalf("读示例清单: %v", err)
	}
	mf, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatalf("解析示例清单: %v", err)
	}
	res := (&buildx.Runner{}).BuildPlugin(context.Background(), dir, mf)
	if !res.OK {
		t.Fatalf("构建示例插件失败: %s\n%s", res.Error, res.Output)
	}
	exe = res.Exe
	return exe
}

func TestEnvFor(t *testing.T) {
	dir := t.TempDir()
	env, err := EnvFor(Options{Exe: "x", Dir: dir, Kind: plugin.KindService, Ports: map[string]int{"http": 18081}})
	if err != nil {
		t.Fatalf("EnvFor: %v", err)
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"US_MAGIC_COOKIE=" + plugin.MagicCookie,
		"US_TRANSPORT=" + plugin.TransportStdio,
		"US_INSTANCE_ID=designer",
		"US_PORT_HTTP=18081",
		"US_TMP_DIR=",
		"US_SHARED_DIR=",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("环境变量缺少 %s\n%s", want, joined)
		}
	}
	// 目录要真的建出来，插件启动后才有地方写日志。
	for _, sub := range []string{"tmp", "data", "log", "shared"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); err != nil {
			t.Fatalf("目录 %s 未创建: %v", sub, err)
		}
	}
}

func TestRunDescribe(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过构建")
	}
	exe := buildDemo(t)
	res := Run(context.Background(), Options{
		Exe: exe, Dir: t.TempDir(), Kind: plugin.KindOneshot,
		Op: "describe", Timeout: 30 * time.Second, PluginID: "demo",
	})
	if !res.OK || !res.HandshakeOK {
		t.Fatalf("联调失败: %+v\nstderr=%s", res, res.Stderr)
	}
	if res.ExitCode != 0 {
		t.Fatalf("退出码应为 0，实际 %d", res.ExitCode)
	}
	var handshake, response bool
	for _, f := range res.Frames {
		if f.Kind == "handshake" && strings.Contains(f.Text, `"Protocol":"json-frames"`) {
			handshake = true
		}
		if f.Kind == "response" && strings.Contains(f.Text, `"ok":true`) {
			response = true
		}
	}
	if !handshake || !response {
		t.Fatalf("帧序列不完整（握手=%v 响应=%v）: %+v", handshake, response, res.Frames)
	}
}

func TestRunBadCookie(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过构建")
	}
	exe := buildDemo(t)
	res := Run(context.Background(), Options{
		Exe: exe, Dir: t.TempDir(), Kind: plugin.KindOneshot,
		Op: "describe", Timeout: 30 * time.Second, PluginID: "demo", BadCookie: true,
	})
	if res.ExitCode != plugin.ExitBadCookie {
		t.Fatalf("非法 cookie 应退出 %d，实际 %d", plugin.ExitBadCookie, res.ExitCode)
	}
	if res.HandshakeOK {
		t.Fatal("非法 cookie 不该算握手成功")
	}
}

func TestRunEchoArgs(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过构建")
	}
	exe := buildDemo(t)
	res := Run(context.Background(), Options{
		Exe: exe, Dir: t.TempDir(), Kind: plugin.KindOneshot,
		Op: "回显", Args: `{"text":"hi"}`, Timeout: 30 * time.Second, PluginID: "demo",
	})
	if !res.OK {
		t.Fatalf("echo 失败: %+v\nstderr=%s", res, res.Stderr)
	}
	var echoed bool
	for _, f := range res.Frames {
		if f.Kind == "response" && strings.Contains(f.Text, `"text":"hi"`) {
			echoed = true
		}
	}
	if !echoed {
		t.Fatalf("响应里没有回传参数: %+v", res.Frames)
	}
}
