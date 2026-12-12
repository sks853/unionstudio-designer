//go:build !windows

package probe

import "syscall"

// sysProcAttr 在非 Windows 平台上不需要额外属性。
func sysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }
