package designer

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"unionstudiodesigner/internal/probe"
)

// handleProbe 在本地按平台规则跑一次插件：注入同一组环境变量，发一帧请求，
// 替宿主回帧，把整条链路录成时间线。它是"不用装进平台也能确认协议对不对"的入口。
func (m *Module) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS           string `json:"ws"`
		Unit         string `json:"unit"`
		Op           string `json:"op"`
		Args         string `json:"args"`
		BadCookie    bool   `json:"bad_cookie"`
		TimeoutSec   int    `json:"timeout_sec"`
		HeartbeatSec int    `json:"heartbeat_sec"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	_, _, dir, err := m.target(req.WS, req.Unit)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	st := m.idx.CheckUnit(dir)
	if st.Manifest == nil {
		fail(w, http.StatusBadRequest, "invalid_manifest", "plugin.json 有问题，先修好")
		return
	}
	mf := st.Manifest
	if mf.Entry == "" {
		fail(w, http.StatusBadRequest, "no_entry", "纯页面插件没有进程可联调")
		return
	}
	exe := filepath.Join(dir, filepath.FromSlash(mf.Entry))
	if st, err := os.Stat(exe); err != nil || st.IsDir() {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": "还没有构建产物：" + mf.Entry + "，先点「构建」",
		})
		return
	}

	// 端口：清单给了建议值就用它，否则现要一个空闲端口——端口冲突是联调里
	// 最容易被误判成"插件写坏了"的一类问题。
	ports := map[string]int{}
	if mf.Service != nil {
		for _, p := range mf.Service.Ports {
			port := p.Default
			if port <= 0 {
				port = freePort()
			}
			ports[p.Name] = port
		}
	}
	cfg := map[string]string{}
	for _, f := range mf.Config {
		cfg[f.Key] = f.Default
	}

	timeout := time.Duration(req.TimeoutSec) * time.Second
	if req.TimeoutSec <= 0 {
		timeout = mf.Timeout()
	}
	hb := time.Duration(req.HeartbeatSec) * time.Second

	res := probe.Run(r.Context(), probe.Options{
		Exe:           exe,
		Dir:           filepath.Join(dir, ".designer", "probe"),
		Kind:          mf.Kind,
		Op:            req.Op,
		Args:          req.Args,
		Timeout:       timeout,
		HeartbeatWait: hb,
		BadCookie:     req.BadCookie,
		Ports:         ports,
		Config:        cfg,
		PluginID:      mf.ID,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     res.OK,
		"result": res,
		"ports":  ports,
		"exe":    exe,
	})
}

// freePort 要一个当前空闲的回环端口。取到后立刻放掉：插件起来时会有极短的
// 竞争窗口，但比写死 8080 撞车的概率低得多。
func freePort() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer ln.Close()
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}
