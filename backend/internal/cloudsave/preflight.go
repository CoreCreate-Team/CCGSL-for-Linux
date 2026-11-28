package cloudsave

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 上传前预检(fail-closed):**在任何上传请求之前**把"必然失败"的原因说清楚。
//
// 权威:桌面端 cloudPrecheckBackup(core/CCGSLCloudBackup.cpp:495-590)。
// 顺序与文案逐条对齐(五步):
//
//	① caps.ok 为假 ⇒ storage_caps_unavailable(一个上传请求都不发);
//	② partBytes 缺失但 maxFileBytes>0 ⇒ 退化为 N=1(不是 fail-open:上限仍存在);
//	③ 规划(顺带得到 S / 最大文件 / 卷数);
//	④ 服务级单份上限 maxBackupBytes ⇒ backup_too_large;配额 ⇒ quota_exceeded;
//	   caps.lowSpace ⇒ storage_low_space;
//	⑤ 本地磁盘(与**服务端字段解耦**)⇒ disk_low_space。
//
// ⚠ "任何上传请求"的边界:本预检之前**允许**发两条**只读**探测 ——
// `GET /health`(能力)与 `GET /api/v1/me`(配额)。它们不改任何远端状态;
// 真正会建远端对象的是 `POST /backups` 与分片 PUT,预检在这两者**之前**完成。

// Caps 是服务端能力(B2 §4.1 的 6 键白名单;禁止读 storage.backend)。
type Caps struct {
	OK             bool
	MaxFileBytes   int64
	PartBytes      int64
	MaxParts       int
	MaxBackupBytes int64
	PartsSupported bool
	LowSpace       bool
}

// CapsFromHealth 把 coreyun.HealthInfo 折成 Caps(纯函数,便于测试直接构造)。
func CapsFromHealth(ok bool, maxFileBytes, partBytes int64, maxParts int,
	maxBackupBytes int64, partsSupported, lowSpace bool) Caps {
	return Caps{
		OK: ok, MaxFileBytes: maxFileBytes, PartBytes: partBytes, MaxParts: maxParts,
		MaxBackupBytes: maxBackupBytes, PartsSupported: partsSupported, LowSpace: lowSpace,
	}
}

// 工程边(非契约值;桌面端 CCGSLCloudParts.h:88-93 与 CCGSLCloudBackup.cpp:501-502)。
const (
	// SafetyMinBytes 是磁盘安全余量下限(512 MiB)。
	SafetyMinBytes = int64(512) << 20
	// SafetyRatio 是安全余量比例(1% × S)。
	SafetyRatio = 0.01
	// LocalMinFreeBytes 是临时卷至少留的空闲(256 MiB)。
	LocalMinFreeBytes = int64(256) << 20
	kMiB              = int64(1024) * 1024
)

// PrecheckInput 是预检输入。
type PrecheckInput struct {
	ServerName string
	// Plan 是已经算好的分卷计划(③ 的输出)。
	Plan *BackupPlan
	// Caps 是服务端能力(① / ② 的输入)。
	Caps Caps
	// QuotaBytes / UsedBytes 来自 GET /api/v1/me(未知 ⇒ 0,不据此拒绝)。
	QuotaBytes int64
	UsedBytes  int64
	// TempRoot 是 staging / 卷 zip 的落点(默认 <data>/CCGSL/CloudBackupTemp)。
	TempRoot string
	// DiskFree 可注入(测试);nil ⇒ 用系统调用读真实可用空间。
	DiskFree func(path string) (int64, bool)
	// HardLinkProbe 可注入(测试);nil ⇒ 真实探测。
	HardLinkProbe func(samplePath, tempRoot string) bool
}

// PrecheckResult 是预检结果。
type PrecheckResult struct {
	OK       bool
	Error    string
	Caps     Caps
	Plan     *BackupPlan
	PlanOnly bool // true ⇒ 服务端不支持分卷,按单卷处理

	PartBytes       int64
	PartCount       int
	RawTotalBytes   int64
	LargestFile     int64
	TargetPartBytes int64

	RequiredBytes  int64
	AvailableBytes int64
	HardLinkOK     bool
}

// ResolvePartLimits 复刻桌面端预检的第 ①/② 步:把服务端能力折成 (partBytes, maxParts)。
//
//   - 拿不到任何上限(partBytes/maxFileBytes 都为空)⇒ 可执行错误(**fail-closed**);
//   - partBytes 缺失但 maxFileBytes>0 ⇒ 退化为单卷(不是 fail-open:上限仍然存在);
//   - partsSupported=false ⇒ 退化为单卷。
//
// planOnly=true 表示"服务端不支持分卷,按单卷处理"。
func ResolvePartLimits(caps Caps) (partBytes int64, maxParts int, planOnly bool, errText string) {
	if !caps.OK {
		return 0, 0, false,
			"storage_caps_unavailable: 无法读取服务端容量能力,已中止(请检查网络或服务端版本)"
	}
	partBytes = caps.PartBytes
	maxParts = caps.MaxParts
	if maxParts <= 0 {
		maxParts = 1
	}
	if partBytes <= 0 {
		if caps.MaxFileBytes > 0 {
			return caps.MaxFileBytes, 1, true, ""
		}
		return 0, 0, false,
			"storage_caps_unavailable: 服务端未给出任何容量上限(partBytes/maxFileBytes 都为空),已中止"
	}
	if !caps.PartsSupported {
		return partBytes, 1, true, ""
	}
	return partBytes, maxParts, false, ""
}

// Precheck 跑五步预检。**纯函数**(唯一的副作用是读磁盘可用空间与建 tempRoot 目录)。
func Precheck(in PrecheckInput) PrecheckResult {
	res := PrecheckResult{Caps: in.Caps, Plan: in.Plan}

	// ---- ① fail-closed:拿不到能力 ⇒ 直接拒绝,连一个上传请求都不发 ----
	// ---- ② partBytes 缺失但 maxFileBytes>0 ⇒ 合理推断走 N=1(老服务端)----
	partBytes, _, planOnly, limitErr := ResolvePartLimits(in.Caps)
	if limitErr != "" {
		res.Error = limitErr
		return res
	}
	res.PlanOnly = planOnly
	res.PartBytes = partBytes

	// ---- ③ 规划 ----
	plan := in.Plan
	if plan == nil {
		res.Error = ErrStorageCapabilityMissing
		return res
	}
	if !plan.OK {
		res.Error = plan.Error
		return res
	}
	res.RawTotalBytes = plan.TotalBytes
	res.LargestFile = plan.LargestFile
	res.TargetPartBytes = plan.TargetPartBytes
	res.PartCount = plan.PartCount

	// ---- ④ 服务级硬顶 / 配额 / 服务端磁盘 ----
	if in.Caps.MaxBackupBytes > 0 && plan.TotalBytes > in.Caps.MaxBackupBytes {
		res.Error = fmt.Sprintf(
			"backup_too_large: 备份约 %d MB,超过服务级单份上限 %d MB;"+
				"请取消勾选「依赖库(libraries)/版本(versions)/核心 jar」,或改用「仅存档」模式后重试。",
			plan.TotalBytes/kMiB, in.Caps.MaxBackupBytes/kMiB)
		return res
	}
	if in.QuotaBytes > 0 {
		free := in.QuotaBytes - in.UsedBytes
		if in.UsedBytes < 0 {
			free = in.QuotaBytes
		}
		if free > 0 && plan.TotalBytes > free {
			res.Error = fmt.Sprintf(
				"quota_exceeded: 云端剩余配额 %d MB,备份需要 %d MB;请先删除旧备份或升级配额。",
				free/kMiB, plan.TotalBytes/kMiB)
			return res
		}
	}
	if in.Caps.LowSpace {
		res.Error = "storage_low_space: 服务端磁盘空间偏低,已中止(请稍后重试或联系管理员)"
		return res
	}

	// ---- ⑤ 本地磁盘预检(与服务端字段**解耦**)----
	tempRoot := in.TempRoot
	if tempRoot == "" {
		res.Error = "disk_low_space: 临时目录未配置"
		return res
	}
	_ = os.MkdirAll(tempRoot, 0o755)
	diskFree := in.DiskFree
	if diskFree == nil {
		diskFree = VolumeAvailableBytes
	}
	avail, availOK := diskFree(tempRoot)
	if !availOK {
		avail = 0
	}
	res.AvailableBytes = avail

	probe := in.HardLinkProbe
	if probe == nil {
		probe = ProbeHardLink
	}
	sample := ""
	if len(plan.Parts) > 0 && len(plan.Parts[0].Files) > 0 {
		f := plan.Parts[0].Files[0]
		sample = filepath.Join(f.SrcRoot, filepath.FromSlash(f.Rel))
	}
	res.HardLinkOK = sample != "" && probe(sample, tempRoot)

	maxPartRaw := res.TargetPartBytes
	if res.LargestFile > maxPartRaw {
		maxPartRaw = res.LargestFile
	}
	zPartUp := int64(float64(maxPartRaw)*ZipInflation) + kMiB // zip 上界(工程边)
	stageNeed := int64(0)
	if !res.HardLinkOK {
		stageNeed = maxPartRaw
	}
	zipCopy := int64(1)
	if hasNonASCII(tempRoot) {
		zipCopy = 2 // 非 ASCII 前缀 ⇒ zip 双写(桌面端 pathHasNonAscii)
	}
	safety := SafetyMinBytes
	if plan.TotalBytes/100 > safety {
		safety = plan.TotalBytes / 100
	}
	res.RequiredBytes = stageNeed + zipCopy*zPartUp + safety + LocalMinFreeBytes
	if avail <= 0 || avail < res.RequiredBytes {
		have := avail
		if have < 0 {
			have = 0
		}
		res.Error = fmt.Sprintf(
			"disk_low_space: 临时目录可用空间不足:需要约 %d MB,当前可用 %d MB(还差 %d MB)。请清理磁盘后重试。",
			res.RequiredBytes/kMiB, have/kMiB, (res.RequiredBytes-have)/kMiB)
		return res
	}
	res.OK = true
	return res
}

// hasNonASCII 复刻桌面端 pathHasNonAscii(只看路径字节里有没有 >= 0x80)。
func hasNonASCII(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] >= 0x80 {
			return true
		}
	}
	return false
}

// ProbeHardLink 真实探测:同目录硬链接能不能建(srcRoot 与 tempRoot 跨卷时必须回退复制)。
func ProbeHardLink(samplePath, tempRoot string) bool {
	if strings.TrimSpace(samplePath) == "" {
		return false
	}
	if _, err := os.Stat(samplePath); err != nil {
		return false
	}
	probe := filepath.Join(tempRoot, ".ccgsl-link-probe")
	_ = os.Remove(probe)
	if err := os.Link(samplePath, probe); err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

// ---------------------------------------------------------------------------
// 配额 / 用量视图(UI 要的两个数字)
// ---------------------------------------------------------------------------

// QuotaView 是账号区的配额数字(全部来自 GET /api/v1/me)。
type QuotaView struct {
	QuotaBytes   int64 `json:"quotaBytes"`
	UsedBytes    int64 `json:"usedBytes"`
	TrashedBytes int64 `json:"trashedBytes"`
	BackupCount  int   `json:"backupCount"`
	// Percent 是用量百分比(0..100;quota<=0 ⇒ 0,不除零)。
	Percent int `json:"percent"`
	// Text 是**逐字**的展示句:桌面端 CloudSavePage::ApplyQuota 那一句
	// 「已用 <used> / <quota>,共 <N> 份备份」(+ 回收站占用 >0 时的后缀)。
	Text string `json:"text"`
}

// NewQuotaView 组一句与桌面端**逐字**相同的用量文案。
func NewQuotaView(quotaBytes, usedBytes, trashedBytes int64, backupCount int) QuotaView {
	v := QuotaView{
		QuotaBytes: quotaBytes, UsedBytes: usedBytes,
		TrashedBytes: trashedBytes, BackupCount: backupCount,
	}
	if quotaBytes > 0 {
		pct := int(usedBytes * 100 / quotaBytes)
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		v.Percent = pct
	}
	text := fmt.Sprintf("已用 %s / %s", FormatCloudBytes(usedBytes), FormatCloudBytes(quotaBytes))
	text += fmt.Sprintf(",共 %d 份备份", backupCount)
	if trashedBytes > 0 {
		text += ";其中回收站占用 " + FormatCloudBytes(trashedBytes)
	}
	v.Text = text
	return v
}

// FormatCloudBytes 复刻桌面端 cloudFmtBytes(ui/Pages/CloudUiHelpers.h:15-32)。
func FormatCloudBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	v := float64(bytes)
	switch {
	case v >= 1024.0*1024.0*1024.0:
		return fmt.Sprintf("%.2f GB", v/(1024.0*1024.0*1024.0))
	case v >= 1024.0*1024.0:
		return fmt.Sprintf("%.1f MB", v/(1024.0*1024.0))
	case v >= 1024.0:
		return fmt.Sprintf("%.0f KB", v/1024.0)
	}
	return fmt.Sprintf("%d B", bytes)
}
