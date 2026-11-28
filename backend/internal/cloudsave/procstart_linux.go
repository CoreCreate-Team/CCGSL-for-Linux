//go:build linux

package cloudsave

import (
	"os"
	"strconv"
	"strings"
	"sync"
)

// ProcStartTimeMS 返回 pid 的**进程启动时刻**(Unix 毫秒)。
//
// 这是派工单要求的 Linux 替代物:桌面端用 Win32 的"进程启动时刻 + 2s 容差"防 PID 复用
// (core/CCGSLCloudParts.cpp:130-160),Linux 侧用 /proc/<pid>/stat 的第 22 字段
// (starttime,单位 = 自开机以来的时钟节拍)+ /proc/stat 的 btime(开机时刻秒)。
//
// 返回 ok=false 表示**判定不了**(进程不在 / 读不到 / 解析失败)——
// 调用方必须把它当作"不能证明它活着"处理,而**不是**当作"它活着"。
func ProcStartTimeMS(pid int) (int64, bool) {
	if pid <= 0 {
		return 0, false
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	start, ok := procStartTicks(raw)
	if !ok {
		return 0, false
	}
	boot, ok := bootTimeMS()
	if !ok {
		return 0, false
	}
	// USER_HZ = 100 是 Linux 用户态的既定取值(内核不导出 clock tick 常量;
	// 真实的 CLK_TCK 在绝大多数架构上恒为 100)。
	return boot + start*10, true
}

var (
	bootOnce sync.Once
	bootMS   int64
	bootOK   bool
)

func bootTimeMS() (int64, bool) {
	bootOnce.Do(func() {
		raw, err := os.ReadFile("/proc/stat")
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "btime ") {
				continue
			}
			sec, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
			if err != nil {
				return
			}
			bootMS, bootOK = sec*1000, true
			return
		}
	})
	return bootMS, bootOK
}

// procStartTicks 从 /proc/<pid>/stat 里取第 22 字段。
//
// ⚠ 第 2 字段 comm 是**带括号的进程名**,里面可能含空格与括号 ⇒ 必须先定位**最后一个 ')'**
// 再按空格切分,否则字段号会整体错位(经典坑)。
func procStartTicks(raw []byte) (int64, bool) {
	idx := -1
	for i := len(raw) - 1; i >= 0; i-- {
		if raw[i] == ')' {
			idx = i
			break
		}
	}
	if idx < 0 || idx+2 >= len(raw) {
		return 0, false
	}
	fields := strings.Fields(string(raw[idx+1:]))
	// comm 之后的第 1 个字段是 state(总第 3 字段)⇒ starttime(总第 22 字段)是这里的下标 19。
	const startIndex = 22 - 3
	if len(fields) <= startIndex {
		return 0, false
	}
	n, err := strconv.ParseInt(fields[startIndex], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
