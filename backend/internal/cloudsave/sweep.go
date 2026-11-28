package cloudsave

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 崩溃残留回收(桌面端 `sweepCloudBackupTemp`,core/CCGSLCloudParts.cpp:167-300)。
//
// 三条纪律(逐条照抄):
//  1. **白名单**:只删认识的名字(stage_ / restore_ / part_*.zip / *.zip);不认识的**只 WARN 不删**
//     —— 清理器宁可少删,不可误删;
//  2. **保护当前会话**:本次进程自己的 staging(pid == self)一律不删;调用方还可以用
//     ProtectPaths 拉黑刚建出来的路径;
//  3. **两档年龄**:
//     · 有 owner.json 但**判不了存活**(或那个 pid 已经不在了)⇒ createdAtMs 起算 **>6h** 才删;
//     · 无 owner.json ⇒ 看 mtime,**>24h** 才删。
//
// Linux 侧的存活判定:/proc/<pid>/stat 的 starttime(见 procstart_linux.go)+ 2s 容差防 PID 复用
// (桌面端用 Win32 进程启动时刻 + 2s,core/CCGSLCloudParts.cpp:130-160)。
// 判定不了 ⇒ **保守保留**(不能证明它是垃圾 = 不删)。

// SweepOptions 是回收输入(零值 = 契约默认)。
type SweepOptions struct {
	// TempDir 缺省 <调用方给的 data>/CCGSL/CloudBackupTemp(由 SweepCloudBackupTemp 填)。
	TempDir string
	// NowMS 是"现在"(0 = 真实时钟;自测注入)。
	NowMS int64
	// CurrentPID 是"本进程"(0 = os.Getpid();自测注入)。
	CurrentPID int
	// DryRun=true 只统计不删。
	DryRun bool
	// ProtectPaths 是本次会话新建的路径(规范化后比较)一律不删。
	ProtectPaths []string
	// YoungKeepMS 是有标记却判不了存活的保留时长(默认 6h)。
	YoungKeepMS int64
	// NoMarkerKeepMS 是无标记的保留时长(默认 24h)。
	NoMarkerKeepMS int64
	// ProcessAlive 可注入(测试);nil ⇒ 平台默认实现。
	ProcessAlive func(pid int, startTimeMS int64) (bool, string)
	// MtimeMS 可注入(测试);nil ⇒ 真实 os.Stat。
	MtimeMS func(path string) (int64, bool)
}

// SweepResult 是回收结果(计数字段与桌面端 CloudTempSweepResult 同名同义)。
type SweepResult struct {
	Scanned         int      `json:"scanned"`
	Removed         int      `json:"removed"`
	KeptYoung       int      `json:"keptYoung"`
	KeptUnknownName int      `json:"keptUnknownName"`
	KeptInUse       int      `json:"keptInUse"`
	Failed          int      `json:"failed"`
	RemovedNames    []string `json:"removedNames"`
	Warnings        []string `json:"warnings"`
}

// 默认保留时长(桌面端 CloudTempSweepOptions 的两个默认值)。
const (
	DefaultYoungKeepMS    = int64(6) * 3600 * 1000
	DefaultNoMarkerKeepMS = int64(24) * 3600 * 1000
)

// TempNameWhitelisted 复刻 cloudTempNameWhitelisted。
func TempNameWhitelisted(name string) bool {
	return strings.HasPrefix(name, "stage_") ||
		strings.HasPrefix(name, "restore_") ||
		isPartZipName(name) ||
		strings.HasSuffix(name, ".zip")
}

func isPartZipName(name string) bool {
	return strings.HasPrefix(name, "part_") && strings.HasSuffix(name, ".zip")
}

// SweepCloudBackupTemp 扫一遍 staging 根目录。**纯本地操作,不发任何网络请求。**
func SweepCloudBackupTemp(opts SweepOptions) SweepResult {
	res := SweepResult{RemovedNames: []string{}, Warnings: []string{}}
	dir := opts.TempDir
	if dir == "" {
		return res
	}
	now := opts.NowMS
	if now <= 0 {
		now = time.Now().UnixMilli()
	}
	selfPID := opts.CurrentPID
	if selfPID <= 0 {
		selfPID = os.Getpid()
	}
	youngKeep := opts.YoungKeepMS
	if youngKeep <= 0 {
		youngKeep = DefaultYoungKeepMS
	}
	noMarkerKeep := opts.NoMarkerKeepMS
	if noMarkerKeep <= 0 {
		noMarkerKeep = DefaultNoMarkerKeepMS
	}
	alive := opts.ProcessAlive
	if alive == nil {
		alive = ProcessAliveAt
	}
	mtime := opts.MtimeMS
	if mtime == nil {
		mtime = fileMtimeMS
	}
	protect := map[string]bool{}
	for _, p := range opts.ProtectPaths {
		protect[normalizePathForCompare(p)] = true
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return res // 目录不存在 / 读不动 ⇒ 什么都没做
	}
	for _, e := range entries {
		res.Scanned++
		name := e.Name()
		full := normalizePathForCompare(filepath.Join(dir, name))

		if name == OwnerMarkerName {
			continue // 根目录的标记不删
		}
		if !TempNameWhitelisted(name) {
			res.KeptUnknownName++
			res.Warnings = append(res.Warnings, "unknown temp name kept: "+name)
			continue
		}
		if protect[full] {
			res.KeptInUse++
			continue
		}

		marker, hasMarker := readOwnerMarkerQuiet(filepath.Join(dir, name))
		if hasMarker {
			if marker.PID == selfPID {
				res.KeptInUse++ // ① 绝不删当前进程自己的
				continue
			}
			if ok, _ := alive(marker.PID, marker.ProcessStartTimeMs); ok {
				res.KeptInUse++ // ② 另一个活进程在用
				continue
			}
			age := now - marker.CreatedAtMs
			if marker.CreatedAtMs <= 0 || age < youngKeep {
				res.KeptYoung++ // ③ 有标记但无法判定存活:>6h 才删
				continue
			}
		} else {
			// ④ 无标记:看 mtime,>24h 才删
			mt, ok := mtime(full)
			if !ok || now-mt < noMarkerKeep {
				res.KeptYoung++
				continue
			}
		}

		res.RemovedNames = append(res.RemovedNames, name)
		if opts.DryRun {
			res.Removed++
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			res.Failed++
			res.Warnings = append(res.Warnings, "remove failed: "+name)
			continue
		}
		res.Removed++
	}
	return res
}

// SweepDataDir 是"用数据目录扫一遍"的便捷入口(临时目录 = <data>/CCGSL/CloudBackupTemp)。
func SweepDataDir(dataDir string, opts SweepOptions) SweepResult {
	if opts.TempDir == "" {
		opts.TempDir = CloudBackupTempDir(dataDir)
	}
	if opts.ProtectPaths == nil {
		opts.ProtectPaths = []string{CloudBackupTempDir(dataDir)}
	}
	return SweepCloudBackupTemp(opts)
}

var sweepOnce sync.Once

// SweepCloudBackupTempAsync 是启动期形态(桌面端同形):**非阻塞**,延迟让启动路径先过去,
// 失败重试若干次;任何异常都不许逃逸。进程内**只跑一次**(sync.Once)。
func SweepCloudBackupTempAsync(dataDir string) {
	sweepOnce.Do(func() {
		go func() {
			defer func() { _ = recover() }()
			time.Sleep(6 * time.Second)
			for attempt := 0; attempt < 10; attempt++ {
				r := SweepDataDir(dataDir, SweepOptions{})
				if r.Removed > 0 || r.Failed == 0 {
					return
				}
				time.Sleep(time.Duration(attempt+1) * time.Second)
			}
		}()
	})
}

// ReadOwnerMarkerAt 读一个 staging 目录的 owner.json(导出给 api/自测用)。
func ReadOwnerMarkerAt(root string) (OwnerMarker, bool) {
	m, ok := readOwnerMarkerQuiet(root)
	return m, ok
}

func readOwnerMarkerQuiet(root string) (OwnerMarker, bool) {
	m, err := ReadOwnerMarker(root)
	if err != nil {
		return OwnerMarker{}, false
	}
	if m.PID <= 0 {
		return m, false // 标记没有 pid ⇒ 与"没有标记"同义(桌面端 cloudReadOwnerMarker 的 false)
	}
	return m, true
}

func fileMtimeMS(path string) (int64, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return st.ModTime().UnixMilli(), true
}

func normalizePathForCompare(p string) string {
	s := strings.ReplaceAll(p, `\`, "/")
	for strings.HasSuffix(s, "/") && len(s) > 1 {
		s = strings.TrimSuffix(s, "/")
	}
	return s
}
