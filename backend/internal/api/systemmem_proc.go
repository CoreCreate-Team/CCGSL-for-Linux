package api

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
)

// parseMeminfo 从 /proc/meminfo 的内容里取 (MemTotal, MemAvailable),单位 kB。
//
// /proc/meminfo 是内核稳定 ABI,格式形如:
//
//	MemTotal:        8138024 kB
//	MemAvailable:    7647316 kB
//
// 冒号后的空格数量不固定(内核按列对齐),所以按空白切分取第 2 个字段,不能按固定
// 列宽截取。
//
// 拿不到 MemAvailable(内核 < 3.14)或数值非法时返回 ok=false,由调用方回退到偏保守的
// sysinfo(2) 并标注。
//
// 这个解析函数刻意放在**不带 build tag** 的文件里:它是纯字符串处理,放这里就能在
// 任意平台(包括开发机 macOS)上跑单元测试,用真实机器上抓下来的 /proc/meminfo
// 内容验证解析与口径,见 systemmem_proc_test.go。
func parseMeminfo(r io.Reader) (totalKB, availKB uint64, ok bool) {
	var haveTotal, haveAvail bool
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			if v, okv := meminfoValue(line); okv {
				totalKB, haveTotal = v, true
			}
		case strings.HasPrefix(line, "MemAvailable:"):
			if v, okv := meminfoValue(line); okv {
				availKB, haveAvail = v, true
			}
		}
		if haveTotal && haveAvail {
			break
		}
	}
	if !haveTotal || !haveAvail || totalKB == 0 {
		return 0, 0, false
	}
	if availKB > totalKB {
		// 理论上不会发生;真出现了也不能报出"可用 > 总内存"。
		availKB = totalKB
	}
	return totalKB, availKB, true
}

// meminfoValue 取 "Key:  <数字> kB" 里的数字。
func meminfoValue(line string) (uint64, bool) {
	f := strings.Fields(line)
	if len(f) < 2 {
		return 0, false
	}
	v, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// readMeminfoFile 打开并解析 /proc/meminfo(仅 Linux 会读到内容;其他平台没有这个
// 文件,返回 ok=false,不影响编译)。
func readMeminfoFile() (totalKB, availKB uint64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	return parseMeminfo(f)
}
