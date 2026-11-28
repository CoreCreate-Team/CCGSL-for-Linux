//go:build linux

package api

import (
	"log"
	"os"
	"strings"
	"sync"
	"syscall"
)

// systemMemoryKB 返回 (总内存 KB, 可用内存 KB)。
//
// Linux 必须优先读 /proc/meminfo 的 **MemAvailable**:它是内核估算的"在不触发 swap
// 的前提下还能交给新应用多少内存"(≈ 完全空闲页 + 大部分 page cache + 可回收 slab),
// 也就是 `free -m` 里 available 那一列的口径。
// 而 syscall.Sysinfo 的 Freeram 只是**完全空闲**的页,不含 page cache 与可回收 slab,
// 繁忙机器上会比真实可用内存小好几倍,拿它当「可用」会让系统报告谎报"内存快满了"
//
// 回退:/proc/meminfo 读不到、或没有 MemAvailable 字段(内核 < 3.14)时,退回 sysinfo(2)
// 的 Freeram,并在日志里标注一次(见 warnMemFallback)。
func systemMemoryKB() (totalKB, freeKB uint64) {
	if total, avail, ok := readMeminfoFile(); ok {
		return total, avail
	}
	warnMemFallback()
	var sys syscall.Sysinfo_t
	if err := syscall.Sysinfo(&sys); err != nil {
		return 0, 0
	}
	unit := uint64(sys.Unit)
	if unit == 0 {
		unit = 1
	}
	return sys.Totalram * unit / 1024, sys.Freeram * unit / 1024
}

var memFallbackOnce sync.Once

// warnMemFallback 在回退路径上标注一次:系统报告里的「可用内存」会偏小。
func warnMemFallback() {
	memFallbackOnce.Do(func() {
		log.Printf("系统内存统计:读不到 /proc/meminfo 的 MemAvailable,已回退 sysinfo(2) 的 Freeram;" +
			"该值不含 page cache 与可回收 slab,「可用内存」会明显偏小")
	})
}

func kernelRelease() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}
