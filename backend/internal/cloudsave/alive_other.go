//go:build !linux

package cloudsave

import (
	"errors"
	"os"
	"syscall"
)

// ProcessAliveAt 在非 Linux 平台上退化为"pid 是否还存在"(信号 0)。
//
// ⚠ **已知降级(诚实声明)**:这些平台读不到"进程启动时刻",所以 **PID 复用判定失效**;
// 存在但读不到启动时刻时本函数**保守返回 true**(宁可少删,不可误删)。
// 生产目标是 Linux(那里走 /proc 的完整判定);这个分支只为让本仓库在 macOS 开发机上
// 能编译、能跑测试。
func ProcessAliveAt(pid int, processStartTimeMS int64) (bool, string) {
	if pid <= 0 {
		return false, "marker has no pid"
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, "process not found"
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			return false, "process not found"
		}
		// EPERM 等 ⇒ 进程存在(只是不属于我们)。
		return true, ""
	}
	if processStartTimeMS > 0 {
		return true, "start time unverifiable (conservative)"
	}
	return true, ""
}
