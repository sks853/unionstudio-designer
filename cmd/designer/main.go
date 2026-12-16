// UnionStudio Designer 是 US 插件的开发工作台：它本身就是一个 US 产品，
// 通过 platform.Run 接入内核，自己只贡献一个页面与一组 /api/designer 接口。
//
// 这样做的直接好处是：插件开发需要的"装进平台看效果"不需要另起一套宿主，
// Designer 的插件池就是它自己所在实例的插件池。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"unionstudio/platform"

	"unionstudiodesigner/internal/designer"
	"unionstudiodesigner/internal/ui"
)

// 由构建脚本通过 -ldflags 注入；源码里保持可运行的占位值。
var (
	version   = "dev"
	commit    = "none"
	buildTime = "unknown"
)

// defaultConfig 是首次启动时写下的实例配置。共享根固定在工作区内的 shared/，
// 不落到用户主目录——开发工具不该在工程目录之外留下任何东西。
const defaultConfig = `{
  "admin_listen": "127.0.0.1:8500",
  "shared_dir": "shared",
  "log": { "enabled": false, "dir": "logs", "max_size_mb": 20, "keep_days": 7 },
  "download": { "dir": "downloads", "parallel": 2 },
  "update": { "feed_url": "", "channel": "stable", "auto_check": false, "check_interval_hours": 24 },
  "plugins": []
}
`

func main() {
	var (
		configPath = flag.String("config", "", "配置文件路径，留空则用 <exe 目录>/../run/config.json")
		usRoot     = flag.String("us", "", "US 源码根目录，留空自动查找")
		open       = flag.Bool("open", false, "启动后打开浏览器")
		showVer    = flag.Bool("version", false, "打印版本并退出")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("unionstudio-designer %s\ncommit: %s\nbuilt:  %s\n", version, commit, buildTime)
		return
	}

	cfgPath, err := resolveConfigPath(*configPath)
	if err != nil {
		fatal(err)
	}
	adminAddr, err := ensureConfig(cfgPath)
	if err != nil {
		fatal(err)
	}
	root := filepath.Dir(cfgPath)

	usr, usrErr := findUSRoot(*usRoot, root)
	if usrErr != nil {
		fmt.Fprintf(os.Stderr, "[designer] %v：补全与诊断会退化为空索引\n", usrErr)
	}

	pluginsRoot := filepath.Join(root, "shared", "plugins")
	mod, err := designer.New(designer.Options{
		Root:        root,
		USRoot:      usr,
		SelfAdmin:   adminAddr,
		PluginsRoot: pluginsRoot,
		Version:     version,
		Commit:      commit,
	})
	if err != nil {
		fatal(err)
	}

	if *open {
		go func() {
			time.Sleep(900 * time.Millisecond)
			openBrowser("http://" + adminAddr + "/p/designer")
		}()
	}

	// 界面词典与导航文案合成一份交给平台：缺一份就少一种语言，页面仍能用。
	dicts, err := ui.Dicts()
	if err != nil {
		fatal(err)
	}
	if dicts["zh"] == nil {
		dicts["zh"] = map[string]string{}
	}
	dicts["zh"]["nav.designer"] = "插件设计器"
	for lang, label := range map[string]string{
		"en": "Plugin designer",
		"ja": "プラグイン設計",
		"ko": "플러그인 디자이너",
		"de": "Plugin-Designer",
		"fr": "Concepteur de plugins",
		"ru": "Дизайнер плагинов",
	} {
		if dicts[lang] == nil {
			dicts[lang] = map[string]string{}
		}
		dicts[lang]["nav.designer"] = label
	}

	err = platform.Run(platform.Options{
		Name:       "UnionStudio Designer",
		Version:    version,
		Commit:     commit,
		BuildTime:  buildTime,
		ConfigPath: cfgPath,
		// 页面文案走平台字典：内核先合并这份词典再渲染，
		// 导航、副标题、浏览器标题都从同一处取字，产品侧不再改壳子 DOM。
		// 界面词典由页面资源目录提供，语言与平台内置的七种一致。
		Dict: dicts,
		Pages: []platform.Page{{
			ID: "designer", Label: "插件设计器", LabelKey: "nav.designer",
			Icon: "✎", Order: 20,
			Template: "page.html", FS: ui.FS,
		}},
		Modules: []platform.Module{mod},
	})
	if err != nil {
		fatal(err)
	}
}

// resolveConfigPath：默认把实例放在可执行文件旁边的 run/ 里。
// 这样 bin/ 只放二进制，run/ 放配置与数据，整个工程搬走仍然自洽。
func resolveConfigPath(flagVal string) (string, error) {
	if v := strings.TrimSpace(flagVal); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, _ = filepath.Abs(exe)
	return filepath.Join(filepath.Dir(exe), "..", "run", "config.json"), nil
}

// ensureConfig 在配置不存在时写一份，并返回控制台地址。
// 必须自己写：平台的默认配置会把共享根落到用户主目录，那是工程目录之外。
func ensureConfig(path string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if err := os.WriteFile(path, []byte(defaultConfig), 0o644); err != nil {
			return "", err
		}
		raw = []byte(defaultConfig)
	} else if err != nil {
		return "", err
	}
	var cfg struct {
		AdminListen string `json:"admin_listen"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("配置不是合法 JSON: %w", err)
	}
	if strings.TrimSpace(cfg.AdminListen) == "" {
		return "127.0.0.1:8500", nil
	}
	return cfg.AdminListen, nil
}

// findUSRoot 依次尝试：显式参数、环境变量、可执行文件旁边的相对位置。
// 判定标准是 sdk 源码真的存在——只看目录名会把空目录当成内核。
func findUSRoot(explicit, instanceRoot string) (string, error) {
	cands := []string{}
	if v := strings.TrimSpace(explicit); v != "" {
		cands = append(cands, v)
	}
	if v := strings.TrimSpace(os.Getenv("US_ROOT")); v != "" {
		cands = append(cands, v)
	}
	if exe, err := os.Executable(); err == nil {
		exe, _ = filepath.Abs(exe)
		bin := filepath.Dir(exe)
		cands = append(cands,
			filepath.Join(bin, "..", "..", "UnionStudio"),
			filepath.Join(bin, "..", "UnionStudio"),
		)
	}
	cands = append(cands, filepath.Join(instanceRoot, "..", "..", "UnionStudio"))
	for _, c := range cands {
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(abs, "platform", "plugin", "sdk", "sdk.go")); err == nil {
			return abs, nil
		}
	}
	return "", fmt.Errorf("没有找到 US 源码根（可用 -us 指定，或用 US_ROOT 环境变量）")
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	} else {
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "[designer] %v\n", err)
	os.Exit(1)
}
