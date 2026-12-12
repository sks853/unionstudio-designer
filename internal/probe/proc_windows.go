//go:build windows

package probe

import "syscall"

const createNoWindow = 0x08000000

// sysProcAttr 让联调时拉起的插件进程不弹控制台窗口。
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
