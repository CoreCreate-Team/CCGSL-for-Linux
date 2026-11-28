//go:build windows

package steam

import "os/exec"

// setProcessGroup Windows 上没有 POSIX 进程组,保持默认行为。
func setProcessGroup(cmd *exec.Cmd) {}
