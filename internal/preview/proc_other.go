//go:build !windows

package preview

import "os/exec"

// hideWindow 在非 Windows 上没有额外处理。
func hideWindow(cmd *exec.Cmd) {}
