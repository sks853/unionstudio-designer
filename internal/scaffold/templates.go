package scaffold

// entryTmpl 是设计器生成的进程入口：一次性形态。
// 平台拥有 main，插件作者不碰它；每次构建都会按清单重写一遍。
const entryTmpl = `// 由 UnionStudioDesigner 生成，每次构建都会重写：不要手改，也不要另写 main。
// 入口只做一件事：把插件挂到运行时上，握手、心跳、生命周期调度都在 SDK 里。
package main

import "unionstudio/platform/plugin/sdk"

func main() {
	sdk.Run(&impl{})
}
`

// entryServiceTmpl 是常驻形态的进程入口，生命周期同样由平台托管。
const entryServiceTmpl = `// 由 UnionStudioDesigner 生成，每次构建都会重写：不要手改，也不要另写 main。
// 入口只做一件事：把插件挂到运行时上，握手、心跳、生命周期调度都在 SDK 里。
package main

import "unionstudio/platform/plugin/sdk"

func main() {
	sdk.RunService(&impl{})
}
`

// pluginTmpl 是作者唯一的业务文件：只写五个时态与响应回调，不写 main、不碰帧协议。
const pluginTmpl = `// {{.Name}}：US 一次性插件。
//
// 入口由设计器生成，进程由 US 拉起；这里只写插件的五个时态和响应回调：
//
//	Create    进程起来、握手完成：读配置、建连、准备资源
//	Start     开始对外服务
//	Stop      平台要求停下：停止接新请求，等在途的收尾
//	Destroy   退出前最后一步：释放句柄、落盘未写的状态
//	Heartbeat 心跳上报的负载
//
// 五个时态都已在 sdk.Base 里有空实现，只覆盖用得上的那几个即可。
package main

import (
	"encoding/json"
	"time"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

// impl 是插件的全部实现。
type impl struct {
	sdk.Base
}

// Describe 回答平台内置的「说明」请求：平台据此拿到展示名与能力清单。
func (im *impl) Describe() plugin.Response {
	return plugin.Response{
		OK:           true,
		Name:         "{{.Name}}",
		Version:      "{{.Version}}",
		Capabilities: []string{ {{- range $i, $c := .Capabilities}}{{if $i}}, {{end}}"{{$c}}"{{- end}} },
	}
}

// Create 在进程被 US 拉起、握手完成后调用一次：需要初始化的东西放这里。
func (im *impl) Create(host *sdk.Host) error {
	return nil
}

// Handle 是响应回调：平台每来一条请求调一次，返回值即响应。
// 能力清单要和这里的分支一致，平台按能力清单放行「说明」以外的操作。
func (im *impl) Handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "回显":
		// 参数原样回传：最简单的一次调用，确认帧通路是通的。
		return plugin.Response{OK: true, Data: req.Args}
	case "报时":
		raw, _ := json.Marshal(map[string]string{"时间": time.Now().Format("2006-01-02 15:04:05")})
		return plugin.Response{OK: true, Data: raw}
	case "求和":
		var in map[string]int
		if err := json.Unmarshal(req.Args, &in); err != nil {
			return plugin.Response{OK: false, Error: "参数要是 {\"a\":1,\"b\":2} 这样的 JSON"}
		}
		raw, _ := json.Marshal(map[string]int{"和": in["a"] + in["b"]})
		return plugin.Response{OK: true, Data: raw}
	}
	return plugin.Response{OK: false, Error: "不支持的操作: " + req.Op}
}
`

// pluginServiceTmpl 是常驻插件：Create 准备、Start 起监听、Stop 收尾、Heartbeat 上报负载。
const pluginServiceTmpl = `// {{.Name}}：US 常驻插件。
//
// 入口由设计器生成，进程由 US 拉起并托管；这里只写五个时态和响应回调：
//
//	Create    读配置、准备资源
//	Start     在平台注入的端口上起监听
//	Stop      停止接新请求，等在途的收尾
//	Destroy   释放句柄
//	Heartbeat 心跳上报的连接数与作业数
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"unionstudio/platform/plugin"
	"unionstudio/platform/plugin/sdk"
)

// impl 是插件的全部实现；没覆盖的时态用 sdk.Base 的空实现。
type impl struct {
	sdk.Base
	srv   *http.Server
	conns int64
}

// Describe 回答平台内置的「说明」请求：平台据此拿到展示名与能力清单。
func (im *impl) Describe() plugin.Response {
	return plugin.Response{
		OK:           true,
		Name:         "{{.Name}}",
		Version:      "{{.Version}}",
		Capabilities: []string{ {{- range $i, $c := .Capabilities}}{{if $i}}, {{end}}"{{$c}}"{{- end}} },
	}
}

// Create 在握手完成后调用一次：常驻插件在这里做启动前的准备。
func (im *impl) Create(host *sdk.Host) error {
	return nil
}

// Start 在平台注入的端口上起监听；端口值只能来自平台，插件不能自选。
func (im *impl) Start(host *sdk.Host) error {
	env := plugin.PortEnv("{{.PortName}}")
	port := os.Getenv(env)
	if port == "" {
		return fmt.Errorf("未注入端口 %s：插件只能由平台启动", env)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprintf(w, "{\"ok\":true,\"plugin\":%q}", "{{.ID}}")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&im.conns, 1)
		defer atomic.AddInt64(&im.conns, -1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><meta charset=\"utf-8\"><title>{{.Name}}</title><h1>{{.Name}}</h1><p>%s</p>", r.URL.Path)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return fmt.Errorf("监听 127.0.0.1:%s 失败: %w", port, err)
	}
	im.srv = &http.Server{Handler: mux}
	go func() { _ = im.srv.Serve(ln) }()
	return nil
}

// Stop 在平台要求停止时收尾：给在途请求 3 秒。
func (im *impl) Stop(host *sdk.Host) error {
	if im.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return im.srv.Shutdown(ctx)
}

// Heartbeat 是心跳里的负载：连接数与在跑的作业数。
func (im *impl) Heartbeat() sdk.Status {
	return sdk.Status{Connections: atomic.LoadInt64(&im.conns)}
}

// Handle 是响应回调：平台每来一条请求调一次。
func (im *impl) Handle(req plugin.Request, host *sdk.Host) plugin.Response {
	switch req.Op {
	case "回显":
		return plugin.Response{OK: true, Data: req.Args}
	case "报时":
		raw, _ := json.Marshal(map[string]string{"时间": time.Now().Format("2006-01-02 15:04:05")})
		return plugin.Response{OK: true, Data: raw}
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
