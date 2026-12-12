package scaffold

// oneshotTmpl 是一次性插件的入口。它刻意保持"能直接跑"的最小形态：
// 一次调用一个进程，describe 让平台拿到展示名，echo 验证参数透传。
const oneshotTmpl = `// {{.Name}}：US 一次性插件。
//
// 平台每次调用拉一个新进程：注入目录与参数、写一帧请求、读一帧响应后退出。
// 能力清单要与 case 分支一致，平台按能力清单放行 describe 以外的操作。
package main

import (
	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

func main() {
	sdk.Serve(handle)
}

func handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return plugin.Response{
			OK:           true,
			Name:         "{{.Name}}",
			Version:      "{{.Version}}",
			Capabilities: []string{ {{- range $i, $c := .Capabilities}}{{if $i}}, {{end}}"{{$c}}"{{- end}} },
		}
	case "echo":
		// 参数原样回传：最简单的一次联调，确认帧通路是通的。
		return plugin.Response{OK: true, Data: req.Args}
	}
	return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}
`

// serviceTmpl 是常驻插件。三件事必须做对：从注入的端口变量读端口、
// 只监听回环、用 sdk.ServeService 进入常驻循环（平台靠心跳判断健康）。
const serviceTmpl = `// {{.Name}}：US 常驻插件。
//
// 平台托管生命周期：注入端口 → 插件监听回环 → 平台反代到 /plugin/{{.ID}}/，
// 并按心跳判断它是否还健康。
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

func main() {
	env := plugin.PortEnv("{{.PortName}}")
	port := os.Getenv(env)
	if port == "" {
		fmt.Fprintln(os.Stderr, "未注入端口 "+env+"：插件只能由平台启动")
		os.Exit(1)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, "{\"ok\":true,\"plugin\":%q}", "{{.ID}}")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><meta charset=\"utf-8\"><title>{{.Name}}</title><h1>{{.Name}}</h1><p>%s</p>", r.URL.Path)
	})
	srv := &http.Server{Handler: mux}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "监听 127.0.0.1:"+port+" 失败: "+err.Error())
		os.Exit(1)
	}
	go func() { _ = srv.Serve(ln) }()

	sdk.ServeService(handle)
}

func handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "describe":
		return plugin.Response{
			OK:           true,
			Name:         "{{.Name}}",
			Version:      "{{.Version}}",
			Capabilities: []string{ {{- range $i, $c := .Capabilities}}{{if $i}}, {{end}}"{{$c}}"{{- end}} },
		}
	case "echo":
		sdk.ConnOpened()
		defer sdk.ConnClosed()
		return plugin.Response{OK: true, Data: req.Args}
	}
	return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}
`

// pageTmpl 是纯页面插件：没有进程，平台只把它当一张页面挂进控制台。
const pageTmpl = `<!DOCTYPE html>
<html lang="zh">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Name}}</title>
  <style>
    body { margin: 0; padding: 28px; font: 14px/1.6 system-ui, "Segoe UI", "Microsoft YaHei", sans-serif; color: #e8eff7; background: #0b0e13; }
    h1 { margin: 0 0 6px; font-size: 18px; }
    p { margin: 0; color: #8d9aab; }
    code { font-family: Consolas, monospace; color: #7aa2ff; }
  </style>
</head>
<body>
  <h1>{{.Name}}</h1>
  <p>{{.Description}}</p>
  <p>这是纯页面插件的入口：改这个文件就能改页面，<code>plugin.json</code> 里 ui.mode 是 custom。</p>
</body>
</html>
`
