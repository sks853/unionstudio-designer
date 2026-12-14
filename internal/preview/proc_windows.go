//go:build windows

package preview

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// hideWindow 让预览进程不弹控制台窗口：日志在面板里看就够了。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
