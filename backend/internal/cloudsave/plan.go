package cloudsave

import (
	"fmt"
	"sort"
	"strings"
)

// 分卷规划的工程边(**非契约值**,B1 §2.7 —— 桌面端 core/CCGSLCloudParts.h:88-93):
//
//	PartTargetRatio  = 0.9   目标分卷 = floor(partBytes × 0.9)
//	SingleFileMargin = 0.98  单文件独占一卷的安全边
//	ZipInflation     = 1.01  分卷 zip 相对原始字节的膨胀上界
//
// 单文件上限**不硬编码**:以服务端 /health 的 maxFileBytes / partBytes 为准;
// 未知 ⇒ 客户端不做体积预检(服务端 413 是权威)。
const (
	PartTargetRatio  = 0.9
	SingleFileMargin = 0.98
	ZipInflation     = 1.01
)

// 规划阶段的原因串(与桌面端 planBackupParts 逐字一致,UI/自测按前缀分派):
const (
	// ErrStorageCapabilityMissing = 服务端能力没拿到(partBytes/maxParts)⇒ 不做任何规划。
	ErrStorageCapabilityMissing = "storage capability missing (partBytes/maxParts)"
	// ErrNothingToBackUp = 全部条目被排除(不产出"只含清单的空包")。
	ErrNothingToBackUp = "nothing to back up (all entries excluded)"
	// ErrEmptyPartPlanned 是硬约束之一(每卷 > 0)。
	ErrEmptyPartPlanned = "empty part planned"
	// CodeSingleFileTooLarge / CodeBackupTooLarge / CodePartTooLarge 是三条结构化 code。
	CodeSingleFileTooLarge = "single_file_too_large"
	CodeBackupTooLarge     = "backup_too_large"
	CodePartTooLarge       = "part_too_large"
)

// PlanEntry 是规划用的一个文件条目(与桌面端 BackupPlanEntry 同字段语义)。
type PlanEntry struct {
	SrcRoot string // 源根目录(绝对路径;server 树 = 服务器目录,serverconfig 树 = serverconfig/<name>)
	Rel     string // 相对该源根的相对路径(**不带** serverconfig 前缀)
	Size    int64
	Tree    Tree
	// ArchivePath 是包内路径(带/不带 serverconfig 前缀);空则取 Rel。
	ArchivePath string
}

// ArchiveName 返回包内路径。
func (e PlanEntry) ArchiveName() string {
	if e.ArchivePath != "" {
		return e.ArchivePath
	}
	return e.Rel
}

// PlannedPart 是一卷的计划(**自包含的一个 zip**)。
type PlannedPart struct {
	Index           int
	Files           []PlanEntry
	RawBytes        int64
	PlannedZipBytes int64
}

// BackupPlan 是规划结果。
type BackupPlan struct {
	OK bool
	// Error 是失败原因串(空 = 成功);文案与桌面端逐字一致(见 PlanParts 的注释)。
	Error           string
	Parts           []PlannedPart
	PartCount       int
	TotalBytes      int64
	LargestFile     int64
	ExcludedCount   int64
	TargetPartBytes int64
	PartBytes       int64
	MaxParts        int
}

// PlanOptions 是规划输入。
type PlanOptions struct {
	// PartBytes 是服务端单卷上限(权威值来自 /health)。
	PartBytes int64
	// MaxParts 是服务端允许的最大卷数。
	MaxParts int
	// ExcludedCount 是被过滤器排除的条目数(只进清单,不参与分组)。
	ExcludedCount int64
}

// PlanParts 按桌面端 planBackupParts 的算法分组(core/CCGSLCloudParts.cpp:624-720):
//
//	T = floor(0.9 × partBytes)
//	按 (SrcRoot, Rel) 稳定排序(跨树顺序固定 ⇒ planFingerprint 才稳定)
//	累积到 T 即收卷;单文件 > T 独占一卷
//	单文件 > 0.98 × partBytes ⇒ 直接拒绝(single_file_too_large)
//	Σ 计划字节必须**精确等于**总字节(否则 planned sum mismatch)
//
// 返回的 plan.Error 就是用户可见的原因串;**故意不做 error 类型区分**,
// 因为 UI/自测按前缀分派(与桌面端同一口径)。
func PlanParts(entries []PlanEntry, opts PlanOptions) *BackupPlan {
	plan := &BackupPlan{PartBytes: opts.PartBytes, MaxParts: opts.MaxParts, ExcludedCount: opts.ExcludedCount}
	if opts.PartBytes <= 0 || opts.MaxParts <= 0 {
		plan.Error = ErrStorageCapabilityMissing
		return plan
	}

	sorted := append([]PlanEntry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].SrcRoot != sorted[j].SrcRoot {
			return sorted[i].SrcRoot < sorted[j].SrcRoot
		}
		return sorted[i].Rel < sorted[j].Rel
	})

	var total, largest int64
	for _, e := range sorted {
		total += e.Size
		if e.Size > largest {
			largest = e.Size
		}
	}
	plan.TotalBytes = total
	plan.LargestFile = largest
	plan.TargetPartBytes = int64(float64(opts.PartBytes) * PartTargetRatio)
	if plan.TargetPartBytes <= 0 {
		plan.TargetPartBytes = opts.PartBytes
	}

	// 单文件独占一卷的安全边(0.98 × partBytes;**工程边,非契约值**)。
	singleFileLimit := int64(float64(opts.PartBytes) * SingleFileMargin)
	if plan.LargestFile > singleFileLimit {
		plan.Error = fmt.Sprintf(
			"%s: 有一个文件 %d 字节,超过单卷可用上限 %d 字节;"+
				"请取消勾选「依赖库/版本/核心 jar」或改用「仅存档」模式。",
			CodeSingleFileTooLarge, plan.LargestFile, singleFileLimit)
		return plan
	}

	var cur PlannedPart
	cur.Index = 1
	flush := func() {
		if len(cur.Files) == 0 {
			return
		}
		plan.Parts = append(plan.Parts, cur)
		cur = PlannedPart{}
		cur.Index = len(plan.Parts) + 1
	}
	for _, e := range sorted {
		alone := e.Size > plan.TargetPartBytes
		if alone {
			// 先收尾当前卷,再让这个文件独占一卷。
			flush()
			solo := PlannedPart{
				Index:           len(plan.Parts) + 1,
				Files:           []PlanEntry{e},
				RawBytes:        e.Size,
				PlannedZipBytes: e.Size,
			}
			plan.Parts = append(plan.Parts, solo)
			cur = PlannedPart{}
			cur.Index = len(plan.Parts) + 1
			continue
		}
		if cur.RawBytes+e.Size > plan.TargetPartBytes && len(cur.Files) > 0 {
			flush()
		}
		cur.Files = append(cur.Files, e)
		cur.RawBytes += e.Size
		cur.PlannedZipBytes += e.Size
	}
	flush()

	plan.PartCount = len(plan.Parts)
	if plan.PartCount <= 0 {
		plan.Error = ErrNothingToBackUp
		return plan
	}
	if plan.PartCount > opts.MaxParts {
		plan.Error = fmt.Sprintf(
			"%s: 需要 %d 个分卷,超过上限 %d 卷(单卷上限 %d 字节);"+
				"请取消勾选「依赖库(libraries)/版本(versions)/核心 jar」,或改用「仅存档」模式后重试。",
			CodeBackupTooLarge, plan.PartCount, opts.MaxParts, opts.PartBytes)
		return plan
	}

	// 硬约束:每卷 >0 且 Σ 精确等于总量。
	var sum int64
	for _, p := range plan.Parts {
		if p.RawBytes <= 0 {
			plan.Error = ErrEmptyPartPlanned
			return plan
		}
		if p.RawBytes > opts.PartBytes {
			plan.Error = fmt.Sprintf("%s(计划值 %d > partBytes %d);请取消勾选「依赖库/版本/核心 jar」。",
				CodePartTooLarge, p.RawBytes, opts.PartBytes)
			return plan
		}
		sum += p.PlannedZipBytes
	}
	if sum != plan.TotalBytes {
		plan.Error = fmt.Sprintf("planned sum mismatch: %d != %d", sum, plan.TotalBytes)
		return plan
	}
	plan.OK = true
	return plan
}

// PlanFingerprint 是续传元数据 v3 的认领键(桌面端 cloudPlanFingerprint,
// core/CCGSLCloudParts.cpp:358-370):
//
//	canon = serverName + "\n"
//	        + 每卷( "index|" + 每条(srcRoot + "/" + rel + "|" + size + ";") ) + "\n"
//	fingerprint = sha256(canon)
//
// ⚠ 本地 root 路径进规范串 ⇒ 换机器天然对不上(**设计如此**:跨机不续传)。
func PlanFingerprint(serverName string, plan *BackupPlan) string {
	var b strings.Builder
	b.WriteString(serverName)
	b.WriteByte('\n')
	for _, part := range plan.Parts {
		b.WriteString(itoa(int64(part.Index)))
		b.WriteByte('|')
		for _, f := range part.Files {
			b.WriteString(f.SrcRoot + "/" + f.Rel + "|" + itoa(f.Size) + ";")
		}
		b.WriteByte('\n')
	}
	return SHA256HexOfBytes([]byte(b.String()))
}

// PlanFromEntries 把收集结果(文件条目)变成规划条目。
func PlanFromEntries(entries []Entry) []PlanEntry {
	files := FileEntries(entries)
	out := make([]PlanEntry, 0, len(files))
	for _, e := range files {
		srcRoot, rel := splitSrcRoot(e)
		out = append(out, PlanEntry{
			SrcRoot:     srcRoot,
			Rel:         rel,
			Size:        e.Size,
			Tree:        e.Tree,
			ArchivePath: e.Path,
		})
	}
	return out
}

// splitSrcRoot 从绝对路径与包内路径推出 (源根, 相对路径)。
// 包内路径里 serverconfig 树可能带 `serverconfig/<name>/` 前缀 ⇒ 用**后缀**对齐:
// 相对路径是包内路径里去掉前缀的那一段,源根 = AbsPath 去掉同一段。
func splitSrcRoot(e Entry) (string, string) {
	rel := strings.ReplaceAll(e.Path, `\`, "/")
	if e.Tree == TreeServerConfig {
		if i := strings.LastIndex(rel, "/"); i >= 0 {
			rel = rel[i+1:]
		}
	}
	abs := strings.ReplaceAll(e.AbsPath, `\`, "/")
	abs = strings.TrimSuffix(abs, "/"+rel)
	return abs, rel
}

// 续传/重声明两条原因串(裁决 §7-M3;UI 只提供「放弃并删除」,**绝不假装续传**)。
const (
	// ErrNoLocalPlan 是本地没有分卷清单时的原因串。
	ErrNoLocalPlan = "no_local_plan: 本地没有该备份的分卷清单,无法续传(只能「放弃并删除」后重新备份)"
	// ErrBadLocalPlanPrefix 是清单不符时的前缀。
	ErrBadLocalPlanPrefix = "bad_local_plan: "
)

// PartDeclVerdict 是"重打包后的卷 vs 首次声明"的三态判据
// (桌面端 judgePartDeclaration,core/CCGSLCloudUploadDetail.h:319-336)。
type PartDeclVerdict int

const (
	// PartDeclOK:大小与内容标识都与首次声明一致 ⇒ 正常续传。
	PartDeclOK PartDeclVerdict = iota
	// PartDeclSizeDrift:**大小不同** ⇒ 不许按旧声明发分片。
	PartDeclSizeDrift
	// PartDeclContentDrift:**大小相同、内容标识不同** ⇒ 只能明确失败(不许发)。
	PartDeclContentDrift
)

// PartDeclView 是判据的三态输入。
type PartDeclView struct {
	DeclaredOnServer bool   // 该卷是否**成功**向服务端声明过
	DeclaredBytes    int64  // 首次成功 init 声明的字节数
	DeclaredSHA      string // 首次成功 init 声明的内容标识(卷 zip 的 sha256)
	PackBytes        int64  // 本次重新打包出来的字节数
	PackSHA          string // 本次重新打包出来的内容标识
}

// JudgePartDeclaration 判定重打包出来的卷能不能按旧声明发分片。
// 服务端从没成功收下过声明 ⇒ Ok(这次就是"首次声明")。
func JudgePartDeclaration(v PartDeclView) PartDeclVerdict {
	if !v.DeclaredOnServer {
		return PartDeclOK
	}
	if v.DeclaredBytes > 0 && v.PackBytes != v.DeclaredBytes {
		return PartDeclSizeDrift
	}
	if v.DeclaredSHA != "" && v.PackSHA != "" && v.PackSHA != v.DeclaredSHA {
		return PartDeclContentDrift
	}
	return PartDeclOK
}

// PartDeclVerdictName 返回判据的名字(日志/自测按它断言,不靠中文子串猜)。
func PartDeclVerdictName(v PartDeclVerdict) string {
	switch v {
	case PartDeclSizeDrift:
		return "SizeDrift"
	case PartDeclContentDrift:
		return "ContentDrift"
	}
	return "Ok"
}

// PartDeclDriftMessage 生成漂移的用户可见文案(**只含三个数字**,不含凭据、不做网络处置)。
// 完整的 409 分派文案由传输切片补齐(它要读 HTTP 回执的 code/Details)。
func PartDeclDriftMessage(partIndex, partCount int, declaredBytes, wantBytes, uploadedBytes int64) string {
	who := fmt.Sprintf("第 %d 卷", partIndex)
	if partCount > 1 {
		who = fmt.Sprintf("第 %d/%d 卷", partIndex, partCount)
	}
	declared := "未给出"
	if declaredBytes > 0 {
		declared = itoa(declaredBytes)
	}
	want := "未知"
	if wantBytes > 0 {
		want = itoa(wantBytes)
	}
	msg := fmt.Sprintf("part_declared_size_changed: %s的声明大小与服务端已记下的不一致(服务端 %s 字节,本次重新打包 %s 字节",
		who, declared, want)
	if uploadedBytes > 0 {
		msg += ",该卷已上传 " + itoa(uploadedBytes) + " 字节"
	}
	msg += ");一个分片都不会发,请「放弃并删除」后重新备份。"
	return msg
}

// PartZipName 是分卷 zip 的文件名:`part_<3 位序号>_<epoch毫秒>.zip`
// (桌面端 cloudPartZipPath,core/CCGSLCloudParts.cpp:343-349)。
func PartZipName(partIndex int, epochMs int64) string {
	return fmt.Sprintf("%s%03d_%d.zip", PartZipPrefix, partIndex, epochMs)
}
