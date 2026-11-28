//go:build linux

package cloudsave

// ProcessAliveAt 判定"pid 现在还活着,且确实是当初那个进程"(PID 复用防护:
// 比对 /proc/<pid>/stat 的启动时刻,**容差 2s** —— 与桌面端 Win32 实现同口径)。
//
// 返回 (false, why) 的三种情形:进程不存在 / 标记没有 pid / pid 被复用(启动时刻不符)。
func ProcessAliveAt(pid int, processStartTimeMS int64) (bool, string) {
	if pid <= 0 {
		return false, "marker has no pid"
	}
	start, ok := ProcStartTimeMS(pid)
	if !ok {
		return false, "process not found"
	}
	if processStartTimeMS > 0 {
		const toleranceMS = 2000
		if start < processStartTimeMS-toleranceMS || start > processStartTimeMS+toleranceMS {
			return false, "pid reused (start time differs)"
		}
	}
	return true, ""
}
