package designer

import (
	"net/http"
	"os"
	"os/exec"
	"runtime"
)

// handleReveal 在系统文件管理器里定位工程目录。
// 只接受能解析到已登记工程的 ws/unit，不接受调用方给任意路径。
func (m *Module) handleReveal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Unit string `json:"unit"`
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
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		fail(w, http.StatusBadRequest, "missing_dir", "工程目录已不在")
		return
	}
	if err := revealDir(dir); err != nil {
		fail(w, http.StatusInternalServerError, "reveal_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dir})
}

// revealDir 交给系统的文件管理器打开目录。
// 它是独立进程，不等它退出：Windows 的 explorer 退出码不可信，等着只会白占一个 goroutine。
func revealDir(dir string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", dir)
	case "darwin":
		cmd = exec.Command("open", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
