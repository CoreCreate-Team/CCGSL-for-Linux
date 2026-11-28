//go:build darwin

package api

import (
	"context"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// sysctlLE 读取一个整数型 sysctl 并按小端整数解码。
//
// ⚠ Go 的 syscall.Sysctl 返回的是原始字节串,并且**会丢掉结尾的 0 字节**
// (例如 hw.memsize = 0x4_0000_0000 拿回来只有 7 字节),所以绝不能按固定宽度
// (uint64/uint32)解码 —— 那样高位会错位;正确做法是剩余几字节就按几字节的小端
// 整数解释。
func sysctlLE(name string) (uint64, bool) {
	s, err := syscall.Sysctl(name)
	if err != nil {
		return 0, false
	}
	b := []byte(s)
	if len(b) > 8 {
		return 0, false
	}
	var v uint64
	for i := len(b) - 1; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v, true
}

// vmStatPages 用 /usr/bin/vm_stat 读 macOS 权威的分页统计。
//
// 「可回收」的页里最大一块是 **inactive**,但它没有对应的 sysctl
// (vm.page_inactive_count → "unknown oid");权威取法是 Mach 的 host_statistics64(),
// vm_stat 与"活动监视器"用的就是它,纯 Go 标准库调不到(需要 cgo 或 x/sys,本项目零依赖)。
// 于是这里按固定绝对路径跑一次 vm_stat(无 shell、无外部输入、3 秒超时),解析
// free/inactive/speculative/purgeable 与 page size。任何一步失败就返回 ok=false,
// 由调用方回退到 sysctl 累加(那份是真实可用内存的**下界**)。
//
// 本文件只在 darwin 编译:部署目标 Linux 走 /proc/meminfo 的 MemAvailable,不经过这里。
func vmStatPages() (pages, pageSize uint64, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
	if err != nil {
		return 0, 0, false
	}
	return parseVMStat(string(out))
}

// parseVMStat 解析 vm_stat 的输出(纯字符串处理,单独拆出来便于单测,见
// systemmem_darwin_test.go;那里用的是真实机器上抓下来的输出)。
func parseVMStat(out string) (pages, pageSize uint64, ok bool) {
	keys := map[string]bool{
		"Pages free": true, "Pages inactive": true,
		"Pages speculative": true, "Pages purgeable": true,
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Mach Virtual Memory Statistics") {
			// 形如:(page size of 16384 bytes)
			if i := strings.Index(line, "page size of "); i >= 0 {
				rest := line[i+len("page size of "):]
				num := rest
				if j := strings.IndexAny(rest, " \t"); j >= 0 {
					num = rest[:j]
				}
				if v, err := strconv.ParseUint(num, 10, 64); err == nil && v > 0 {
					pageSize = v
				}
			}
			continue
		}
		i := strings.Index(line, ":")
		if i < 0 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(line[:i]), `"`)
		if !keys[name] {
			continue
		}
		num := strings.TrimSuffix(strings.TrimSpace(line[i+1:]), ".")
		if v, err := strconv.ParseUint(num, 10, 64); err == nil {
			pages += v
		}
	}
	if pages == 0 || pageSize == 0 {
		return 0, 0, false
	}
	return pages, pageSize, true
}

// systemMemoryKB 返回 (总内存 KB, 可用内存 KB)。
//
// 总内存:hw.memsize。
//
// 可用内存:优先 vm_stat 的 free+inactive+speculative+purgeable(与活动监视器同一份
// Mach 数据,语义对齐 Windows GlobalMemoryStatusEx 的 ullAvailPhys:可回收的页也算可用);
// vm_stat 取不到时退化为 sysctl 累加 free+speculative+purgeable —— 注意那份少了
// inactive(≈ 4 GiB/16 GiB 的大头),只是**下界**,会在日志里标注一次。
func systemMemoryKB() (totalKB, freeKB uint64) {
	total, ok := sysctlLE("hw.memsize")
	if !ok || total == 0 {
		return 0, 0
	}
	pageSize, ok := sysctlLE("hw.pagesize")
	if !ok || pageSize == 0 {
		pageSize = 4096
	}
	var pages uint64
	viaVMStat := false
	if p, ps, ok := vmStatPages(); ok {
		pages, pageSize, viaVMStat = p, ps, true
	} else {
		for _, k := range []string{
			"vm.page_free_count",
			"vm.page_speculative_count",
			"vm.page_purgeable_count",
			// 这一项在 macOS 上不存在(unknown oid),保留在列表里是为了留下证据:缺了它,
			// inactive 页(可用内存里最大的一块)就没被计入。
			"vm.page_inactive_count",
		} {
			if v, ok := sysctlLE(k); ok {
				pages += v
			}
		}
	}
	totalKB = total / 1024
	freeKB = pages * pageSize / 1024
	if freeKB > totalKB {
		freeKB = totalKB
	}
	warnDarwinMemEstimate(viaVMStat)
	return totalKB, freeKB
}

var darwinMemOnce sync.Once

// warnDarwinMemEstimate 在回退到 sysctl 估算时标注一次(每个进程一次)。
func warnDarwinMemEstimate(viaVMStat bool) {
	if viaVMStat {
		return
	}
	darwinMemOnce.Do(func() {
		if _, ok := sysctlLE("vm.page_inactive_count"); !ok {
			log.Printf("系统内存统计(macOS):vm_stat 不可用,且 vm.page_inactive_count 这个 sysctl 不存在," +
				"可回收的 inactive 页无法计入:「可用内存」按 free+speculative+purgeable 估算,是真实可用内存的下界;" +
				"要精确只能用 Mach host_statistics64(vm_stat,需 cgo 或 x/sys)")
		}
	})
}

// kernelRelease 读取内核版本(对应 Linux 的 /proc/sys/kernel/osrelease)。
func kernelRelease() string {
	s, err := syscall.Sysctl("kern.osrelease")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(s)
}
