package designer

import (
	"net/http"
	"path/filepath"
	"strings"

	"unionstudiodesigner/internal/debugger"
)

// handleDebugStart 在沙箱里编一份带调试信息的副本，用 dlv 跑起来。
// 断点按工程内相对路径传进来，调试副本里的绝对路径由后端换算。
func (m *Module) handleDebugStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS          string           `json:"ws"`
		Unit        string           `json:"unit"`
		Breakpoints map[string][]int `json:"breakpoints"`
		Op          string           `json:"op"`
		Args        string           `json:"args"`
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
		fail(w, http.StatusBadRequest, "invalid_manifest", "plugin.json 有问题，先修好再调试")
		return
	}
	snap, err := m.dbg.Start(debugger.StartOptions{
		Key:         debugKey(req.WS, req.Unit),
		UnitDir:     dir,
		Manifest:    st.Manifest,
		USRoot:      m.opts.USRoot,
		GoBin:       m.opts.GoBin,
		Sandbox:     filepath.Join(m.opts.Root, ".designer", "debug"),
		DLV:         filepath.Join(m.opts.Root, ".tools", "dlv.exe"),
		Breakpoints: req.Breakpoints,
		Op:          req.Op,
		Args:        req.Args,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "debug": snap})
}

func (m *Module) handleDebugState(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("ws")
	unit := r.URL.Query().Get("unit")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "debug": m.dbg.Snapshot(debugKey(ws, unit))})
}

// handleDebugAction 继续 / 单步 / 跳过 / 跳出 / 暂停 / 停止。
func (m *Module) handleDebugAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS     string `json:"ws"`
		Unit   string `json:"unit"`
		Action string `json:"action"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	snap, err := m.dbg.Action(debugKey(req.WS, req.Unit), strings.TrimSpace(req.Action))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "debug": snap})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "debug": snap})
}

func debugKey(ws, unit string) string { return ws + "|" + unit }
