package cloudsave

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 云存档 · **恢复流程**(桌面端 core/CCGSLRestoreFlow.h/.cpp 的 Go 形态):
// 9 个可观察阶段 + 两条硬约束 + 包内清单逐条核对 + 冲突/缺失分类 + 三层配置 + 启动前校验。
//
// # 九阶段(与桌面端 enum class RestoreStep 逐条对应)
//
//	1 SelectBackupAndName    选定备份并定名(必须过 ValidateName)
//	2 DownloadAndVerify      下载全部分卷并逐卷校验(逐卷 sha256)
//	3 ReadManifest           读包内清单并核对(清单 vs 包内条目:missing/extra/sizeMismatch)
//	4 ConfirmBeforeApply     展示"将要恢复什么"并确认(**可取消**)
//	5 RegisterTargetServer   登记目标服务器(★ 硬约束 1 + 硬约束 2 的闸门)
//	6 ApplyFiles             落地文件(只覆盖同名,**从不删除**)
//	7 ApplyConfig            应用配置(三层 + 白名单投影)
//	8 Report                 出恢复记录
//	9 PreStartCheckAndLaunch 启动前置校验并启动
//
// 推进的**唯一入口** = EnterRestoreStep(调用方不许自己改 Step);取消 = CancelRestoreRun。
//
// # 两条硬约束
//
//	硬约束 1(顺序铁律):**先 createServer 成功 → 再 restore**。
//	  createServer 的失败回滚会 remove_all(serverDir) —— 反过来做,而 createServer
//	  在任何一步失败 ⇒ 回滚会把**刚恢复的整棵目录删掉**,用户看到"恢复完成"之后
//	  服务器凭空消失。落地:CheckHardConstraint1Order + EnterRestoreStep(ApplyFiles) 的闸门。
//	硬约束 2(显式登记):恢复完成后**必须显式登记**,不能指望启动时的自动修复。
//
// # 取消语义
//
//	ApplyFiles **之前**取消 ⇒ 什么都没动(目标目录一个字节都没动);
//	**之后**取消 ⇒ **不回滚已落地的文件**(ApplyRolledBackServerDir 恒 false)。

// RestoreStep 是 9 个可观察阶段的编号(从 1 起,与桌面端同序)。
type RestoreStep int

const (
	StepSelectBackupAndName    RestoreStep = 1
	StepDownloadAndVerify      RestoreStep = 2
	StepReadManifest           RestoreStep = 3
	StepConfirmBeforeApply     RestoreStep = 4
	StepRegisterTargetServer   RestoreStep = 5
	StepApplyFiles             RestoreStep = 6
	StepApplyConfig            RestoreStep = 7
	StepReport                 RestoreStep = 8
	StepPreStartCheckAndLaunch RestoreStep = 9
)

// RestoreStepCount 是阶段总数(桌面端 kRestoreStepCount = 9)。
const RestoreStepCount = 9

// RestoreStepName 是阶段的**用户可见中文名**(与桌面端 restoreStepName 逐字一致;
// UI 的阶段标签读它,判据也读它 —— 单一来源)。
func RestoreStepName(s RestoreStep) string {
	switch s {
	case StepSelectBackupAndName:
		return "选定备份并定名"
	case StepDownloadAndVerify:
		return "下载全部分卷并逐卷校验"
	case StepReadManifest:
		return "读包内清单并核对"
	case StepConfirmBeforeApply:
		return "展示将要恢复什么并确认"
	case StepRegisterTargetServer:
		return "登记目标服务器"
	case StepApplyFiles:
		return "落地文件"
	case StepApplyConfig:
		return "应用配置(三层)"
	case StepReport:
		return "出恢复记录"
	case StepPreStartCheckAndLaunch:
		return "启动前置校验并启动"
	}
	return "未知步骤"
}

// RestoreStepSpecRef 是每一阶段的出处(判据用它钉住"七步一个不少")。
func RestoreStepSpecRef(s RestoreStep) string {
	switch s {
	case StepSelectBackupAndName:
		return "SPEC §B10.4 步骤 1"
	case StepDownloadAndVerify:
		return "SPEC §B12.3 步骤 3"
	case StepReadManifest:
		return "SPEC §B10.4 步骤 2 / §B12.3 步骤 4"
	case StepConfirmBeforeApply:
		return "SPEC §B12.3 步骤 5(C4:下载后、应用前确认)"
	case StepRegisterTargetServer:
		return "SPEC §B10.4 步骤 3(硬约束 2)"
	case StepApplyFiles:
		return "SPEC §B10.4 步骤 4 / §B12.3 步骤 6"
	case StepApplyConfig:
		return "SPEC §B10.4 步骤 5 / §B12.3 步骤 7"
	case StepReport:
		return "SPEC §B12.3 步骤 8 / §B10.3"
	case StepPreStartCheckAndLaunch:
		return "SPEC §B10.4 步骤 6 / §B10.4 步骤 7"
	}
	return ""
}

// RestoreStepMapEntry 是"阶段 → 名字 → 出处"的一行(自检/UI 共用)。
type RestoreStepMapEntry struct {
	Step    RestoreStep `json:"step"`
	Name    string      `json:"name"`
	SpecRef string      `json:"spec_ref"`
}

// RestoreStepMap 返回 9 个阶段的完整映射(顺序固定 1..9)。
func RestoreStepMap() []RestoreStepMapEntry {
	out := make([]RestoreStepMapEntry, 0, RestoreStepCount)
	for i := 1; i <= RestoreStepCount; i++ {
		s := RestoreStep(i)
		out = append(out, RestoreStepMapEntry{Step: s, Name: RestoreStepName(s), SpecRef: RestoreStepSpecRef(s)})
	}
	return out
}

// RestoreStepDecision 是一次推进判定的结果。
type RestoreStepDecision struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// RestoreRunState 是恢复过程的**唯一**状态(一切跳步都由 EnterRestoreStep 判)。
type RestoreRunState struct {
	Step RestoreStep

	TargetIsNewServer bool // 目标是"恢复为新服务器"(否则是既有服务器)
	NameValidated     bool // 新名过了面板的 ValidateName(步骤 1)
	UserConfirmed     bool // 步骤 4 的"要求确认"已给出
	Cancelled         bool // 用户取消(取消后**不应用**、不登记)

	// 硬约束 1 的事实(顺序铁律)
	CreateServerAttempted      bool
	CreateServerOK             bool // createServer 返回 nil = 成功
	CreatedByThisCall          bool // 是**本次调用**创建的
	TargetExists               bool // 目标已登记(在服务器列表里)
	RestoreStartedBeforeCreate bool // 违规事实(变异体会置真)

	// 硬约束 2 的事实(显式登记)
	RegisteredExplicitly           bool // 建目录 + 写全局列表 + 写每服配置留档
	ReliedOnRepairServerList       bool // 指望启动时自动登记 ⇒ 违规
	TargetInServerListAfterRestore bool
	ServerConfigFileWritten        bool

	// 内容阶段的事实
	ManifestVerified               bool
	ApplyStarted                   bool
	FilesApplied                   bool
	ConfigApplied                  bool
	RestoreFailedAfterApplyStarted bool
	// ApplyRolledBackServerDir **绝不允许发生**(硬约束 1 的反面)。
	ApplyRolledBackServerDir bool

	CoreFileHandoffShown           bool
	CoreFileHandoffTriggeredByUser bool
}

// EnterRestoreStep 是推进到 next 的**唯一入口**:必须"下一步"、且各类闸门全过。
func EnterRestoreStep(st *RestoreRunState, next RestoreStep) RestoreStepDecision {
	if st == nil {
		return RestoreStepDecision{Reason: "状态为空"}
	}
	cur, want := int(st.Step), int(next)
	allow := func() RestoreStepDecision {
		st.Step = next
		return RestoreStepDecision{OK: true}
	}
	if st.Cancelled {
		return RestoreStepDecision{Reason: "已取消:本次恢复不会再推进任何步骤"}
	}
	if want != cur+1 {
		return RestoreStepDecision{Reason: fmt.Sprintf(
			"不许跳步:当前是『%s』,只能进入下一步『%s』",
			RestoreStepName(st.Step), RestoreStepName(RestoreStep(cur+1)))}
	}
	switch next {
	case StepDownloadAndVerify:
		if st.TargetIsNewServer && !st.NameValidated {
			return RestoreStepDecision{Reason: "新服务器名还没过校验(SPEC §B10.4 步骤 1 要求走面板的 " +
				"ValidateName,不许自己拼路径)"}
		}
		return allow()
	case StepReadManifest:
		return allow()
	case StepConfirmBeforeApply:
		if !st.ManifestVerified {
			return RestoreStepDecision{Reason: "包内清单还没核对通过:不许在没核对之前让用户确认"}
		}
		return allow()
	case StepRegisterTargetServer:
		if !st.UserConfirmed {
			return RestoreStepDecision{Reason: "用户还没确认『将要恢复什么』(SPEC §B12.3 步骤 5)"}
		}
		return allow()
	case StepApplyFiles:
		// ★ 硬约束 1(顺序铁律)+ 硬约束 2(显式登记)都在这道闸门上。
		h1 := CheckHardConstraint1Order(*st)
		if !h1.OK {
			return RestoreStepDecision{Reason: "硬约束 1(先 createServer 成功再 restore):" + h1.Violation}
		}
		h2 := CheckHardConstraint2ExplicitRegistration(*st)
		if !h2.OK {
			return RestoreStepDecision{Reason: "硬约束 2(必须显式登记):" + h2.Violation}
		}
		return allow()
	case StepApplyConfig:
		if !st.FilesApplied {
			return RestoreStepDecision{Reason: "文件还没落地:配置的落地必须排在文件之后(否则清单与目录对不上)"}
		}
		return allow()
	case StepReport:
		if !st.ApplyStarted {
			return RestoreStepDecision{Reason: "还没开始应用:没有可报告的结果"}
		}
		return allow()
	case StepPreStartCheckAndLaunch:
		if !st.ConfigApplied && !st.ApplyStarted {
			return RestoreStepDecision{Reason: "配置还没处理完:启动前校验会读到半成品"}
		}
		return allow()
	}
	return RestoreStepDecision{Reason: "未知步骤"}
}

// CancelRestoreRun reports the writes already made by registration or merge.
func CancelRestoreRun(st *RestoreRunState) RestoreStepDecision {
	if st == nil {
		return RestoreStepDecision{Reason: "状态为空"}
	}
	if st.ApplyStarted {
		st.Cancelled = true
		return RestoreStepDecision{OK: true,
			Reason: "已取消后续步骤;已经落地的文件**不回滚**(不会删你刚恢复的数据)"}
	}
	st.Cancelled = true
	if st.CreatedByThisCall {
		return RestoreStepDecision{OK: true,
			Reason: "已取消，存档尚未写入，已登记的新服务器和初始文件保留。"}
	}
	return RestoreStepDecision{OK: true,
		Reason: "已取消:目标目录一个字节都没动(临时物由调用方清理)"}
}

// HardConstraintResult 是硬约束的判定结果。
type HardConstraintResult struct {
	OK        bool   `json:"ok"`
	Violation string `json:"violation,omitempty"`
	SpecRef   string `json:"spec_ref,omitempty"`
}

// CheckHardConstraint1Order 判"先 createServer 成功 → 再 restore"。**fail-closed**:
// 任何一项事实不成立 ⇒ ok=false(不许"大概是吧"就放行)。
func CheckHardConstraint1Order(st RestoreRunState) HardConstraintResult {
	r := HardConstraintResult{SpecRef: "SPEC §B10.4 硬约束 1"}
	if st.RestoreStartedBeforeCreate {
		r.Violation = "restore 在 createServer 之前就开始了 —— createServer 的失败回滚会执行 " +
			"remove_all(serverDir(name)),会把刚恢复的整棵目录删掉"
		return r
	}
	if !st.TargetIsNewServer {
		// 恢复到**既有**目标:没有 createServer 参与 ⇒ 顺序铁律的实质只有一条:
		// 目标必须**真的存在**(真机版 serverDir() 只是字符串拼接;不存在的目录不构成
		// 恢复目标)。"存在"的口径 = 在服务器列表里 **或** 目录已在盘上。
		if !st.TargetExists {
			r.Violation = "目标既不在服务器列表里,目录也不存在"
			return r
		}
		r.OK = true
		return r
	}
	if !st.CreateServerAttempted {
		r.Violation = "还没调用 createServer 就直接进入落地阶段"
		return r
	}
	if !st.CreateServerOK {
		r.Violation = "createServer 没有返回成功 ⇒ 必须中止(此时目录是干净的),绝不许继续往里恢复"
		return r
	}
	if !st.CreatedByThisCall {
		r.Violation = "目标服务器不是**本次调用**创建的(可能是别人建的/残留的)⇒ 不许往里恢复"
		return r
	}
	if !st.TargetExists {
		r.Violation = "createServer 报成功但目标不是已登记状态 ⇒ 顺序前提不成立"
		return r
	}
	r.OK = true
	return r
}

// CheckHardConstraint2ExplicitRegistration 判"恢复完成后必须**显式登记**"。
func CheckHardConstraint2ExplicitRegistration(st RestoreRunState) HardConstraintResult {
	r := HardConstraintResult{SpecRef: "SPEC §B10.4 硬约束 2"}
	if st.ReliedOnRepairServerList {
		r.Violation = "流程指望启动时自动登记 —— 面板的 loadRecords() 只读 CCGSL_ServerList.json," +
			"**根本不扫 Servers/ 目录** ⇒ 当次会话绝不会自动登记"
		return r
	}
	if !st.RegisteredExplicitly {
		r.Violation = "没有做显式登记(建目录 + 写全局列表 + 写 serverconfig/<name>/CCGSLServerConfig.json)"
		return r
	}
	// "恢复完成后列表里有它 + 每服配置写出来了"这两条证据是给**新建**服务器准备的。
	if st.TargetIsNewServer {
		if !st.TargetInServerListAfterRestore {
			r.Violation = "恢复完成后服务器列表里没有这台服务器"
			return r
		}
		if !st.ServerConfigFileWritten {
			r.Violation = "serverconfig/<新名>/CCGSLServerConfig.json 没有写出来"
			return r
		}
	}
	r.OK = true
	return r
}

// RollbackSafetyFacts 是"失败后已恢复的文件仍在"的事实(桌面端判据 9k)。
type RollbackSafetyFacts struct {
	CreateServerBeforeRestore  bool
	ApplyStarted               bool
	RestoreFailedAfterApply    bool
	ServerDirRemovedAfterApply bool // remove_all(serverDir) 是否发生过
}

// CheckRecoveredFilesSurviveRestoreFailure 是硬约束 1 的反面断言:
// 恢复失败时**已恢复的文件仍在**(证明没有先 restore 再 createServer)。
func CheckRecoveredFilesSurviveRestoreFailure(f RollbackSafetyFacts) HardConstraintResult {
	r := HardConstraintResult{SpecRef: "SPEC §B11 判据 9k"}
	if !f.CreateServerBeforeRestore {
		r.Violation = "顺序反了:createServer 之前就开始 restore(这正是会把数据删掉的写法)"
		return r
	}
	if f.ServerDirRemovedAfterApply {
		r.Violation = "应用开始之后有人 remove_all(serverDir) ⇒ 已恢复的文件被删掉了"
		return r
	}
	if f.ApplyStarted && f.RestoreFailedAfterApply {
		r.OK = true
		return r
	}
	if !f.ApplyStarted {
		r.Violation = "没进到应用阶段:这条断言不成立(没有可保护的已恢复文件)"
		return r
	}
	r.OK = true
	return r
}

// ---------------------------------------------------------------------------
// 用户可见的原文(逐字;不许改写 —— UI 与判据读同一句话)
// ---------------------------------------------------------------------------

// RestoreOverwriteWarning 是目标选择弹窗里的 tip 原文
// (桌面端 ui/Pages/CloudSavePageCards.cpp:418 与 core/CCGSLI18nDict.cpp:1439 逐字)。
const RestoreOverwriteWarning = "恢复会把云端备份合并进目标服务器的目录:同名文件会被覆盖," +
	"目标目录里已有的其它文件不会被删除。"

// RestoreMergedNotice 是合并完成后的提示原文(core/CCGSLBackupMsg.cpp:26)。
const RestoreMergedNotice = "备份已经合并进目标服务器的目录。"

// RestoreVisibilityNotice 是"运维者可见性"明示(桌面端 restoreVisibilityNotice() 逐字:
// core/CCGSLRestoreFlow.cpp:506-510)。确认页必须**再显示一次**。
func RestoreVisibilityNotice() string {
	return "备份内容对服务器运维者可见:备份包会上传到服务器并由服务器运维者读取;" +
		"请勿把不想让运维者看到的内容放进服务器目录。"
}

// RestoreIncompleteBackupText 是"未完成备份不能恢复"的原文。
const RestoreIncompleteBackupText = "这个备份还没有上传完成,不能恢复。"

// RestoreRowsUnverifiedScopeText 是范围声明(不许升格)。
const RestoreRowsUnverifiedScopeText = "范围说明:「恢复完直接启动」已实测成立的范围**仅限同一台机器 / " +
	"同一服务器目录**;跨设备**未验证**(本报告不做该承诺)。"

// RestoreCancellableBoundaries 明确写出"哪些阶段边界可取消"(UI 与判据共用一份)。
//
// 口径(桌面端 cancelRestoreRun 的同一条):
//   - 登记新服务器前取消 ⇒ **零改动**;登记完成后的初始文件会保留。
//   - 步骤 6(落地文件)**开始之后**取消 ⇒ 停止后续步骤,但**已落地的文件不回滚**;
//   - 步骤 7..9 取消 ⇒ 同上(已有落地文件,不回滚)。
func RestoreCancellableBoundaries() []string {
	return []string{
		"阶段 1-5(选定备份并定名 → 登记目标服务器之前):可取消,取消后目标目录**零改动**",
		"阶段 4 的等待确认期间:可取消,取消后目标目录**零改动**(包已下载但未解压)",
		"阶段 5 登记新服务器后取消:已登记的服务器和初始文件保留。",
		"阶段 6 落地文件**开始之后**:可取消,但**已落地的文件不回滚**(不会删你刚恢复的数据)",
		"阶段 7-9:可取消,同样不回滚已落地的文件",
	}
}

// ---------------------------------------------------------------------------
// 包内清单逐条核对(桌面端 verifyRestorePackage)
// ---------------------------------------------------------------------------

// RestorePartInput 是"一卷:实际下载到的第几卷 + 读回来的清单 + 该卷的实际条目名"。
type RestorePartInput struct {
	DownloadedIndex int // 1-based
	Manifest        *BackupManifest
	ManifestErr     string
	ZipEntryNames   []string
}

// RestorePackageVerification 是核对结果。
type RestorePackageVerification struct {
	OK                   bool     `json:"ok"`
	Error                string   `json:"error,omitempty"`
	DownloadedParts      int      `json:"downloaded_parts"`
	DeclaredPartCount    int      `json:"declared_part_count"`
	ManifestEntries      int64    `json:"manifest_entries"`
	ManifestEntriesBytes int64    `json:"manifest_entries_bytes"`
	Problems             []string `json:"problems,omitempty"`
	PartInconsistent     []string `json:"part_inconsistent,omitempty"`
	Missing              []string `json:"missing,omitempty"`
	Extra                []string `json:"extra,omitempty"`
	SizeMismatch         []string `json:"size_mismatch,omitempty"`
	ContentUnavailable   []string `json:"content_unavailable,omitempty"`
	ManifestPresent      bool     `json:"manifest_present"`
	SelectionUsable      bool     `json:"selection_usable"`
}

// SelectionUsable 复刻桌面端 selectionUsable:至少一棵树/一个开关/一条额外规则。
//
// ⚠ 为什么**不**要求 manifest 有 content 段:合法包完全可以是"该服务器没有自己的
// backup_content、走契约默认值"(selection_source=contract_defaults)。把它当"内容不可用"
// 会把这一整类正常包判死。
func SelectionUsable(sel Selection) bool {
	return sel.IncludeWorlds || sel.IncludeMods || sel.IncludePlugins || sel.IncludeConfig ||
		sel.IncludeCoreJar || sel.IncludeLibraries || sel.IncludeVersions ||
		sel.IncludeRunningData || len(sel.ExtraIncludes) > 0 || len(sel.ExtraExcludes) > 0
}

// VerifyRestorePackage 逐条核对(条数 / 大小 / part_index+part_count / 内容可用性 /
// 清单 vs 包内条目)。sizeOfPart 可为 nil ⇒ 只比条目名(不判大小)。
func VerifyRestorePackage(parts []RestorePartInput,
	sizeOfPart func(partIndex int, path string) (int64, bool)) RestorePackageVerification {

	var v RestorePackageVerification
	if len(parts) == 0 {
		v.Error = "一卷都没有下载到:无法核对包内清单"
		v.Problems = []string{v.Error}
		return v
	}
	v.DownloadedParts = len(parts)
	seen := map[int]bool{}
	for _, p := range parts {
		idx := p.DownloadedIndex
		// ① 清单本身读得出来吗
		if p.Manifest == nil {
			reason := p.ManifestErr
			if reason == "" {
				reason = "清单为空"
			}
			v.ContentUnavailable = append(v.ContentUnavailable,
				fmt.Sprintf("第 %d 卷的包内清单读不出来:%s", idx, reason))
			v.Problems = append(v.Problems, fmt.Sprintf("清单不可读(第 %d 卷)", idx))
			continue
		}
		v.ManifestPresent = true
		if p.Manifest.Version != ManifestVersion {
			v.Problems = append(v.Problems, fmt.Sprintf("清单版本不认识: %d", p.Manifest.Version))
		}
		// ② part_index / part_count 一致性
		if p.Manifest.PartCount != v.DownloadedParts {
			v.PartInconsistent = append(v.PartInconsistent, fmt.Sprintf(
				"第 %d 卷清单写 part_count=%d,实际下载到 %d 卷", idx, p.Manifest.PartCount, v.DownloadedParts))
		}
		if p.Manifest.PartIndex != idx {
			v.PartInconsistent = append(v.PartInconsistent, fmt.Sprintf(
				"第 %d 卷清单写 part_index=%d(与实际卷号不符)", idx, p.Manifest.PartIndex))
		}
		if seen[idx] {
			v.PartInconsistent = append(v.PartInconsistent, fmt.Sprintf("第 %d 卷重复出现", idx))
		}
		seen[idx] = true
		if v.DeclaredPartCount == 0 {
			v.DeclaredPartCount = p.Manifest.PartCount
		} else if p.Manifest.PartCount != v.DeclaredPartCount {
			v.PartInconsistent = append(v.PartInconsistent, fmt.Sprintf(
				"各卷清单的 part_count 互不相同(%d vs %d)", v.DeclaredPartCount, p.Manifest.PartCount))
		}
		// ③ 内容可用性
		if !SelectionUsable(p.Manifest.Selection) {
			v.ContentUnavailable = append(v.ContentUnavailable, fmt.Sprintf(
				"第 %d 卷的内容选择不可用(backup_content 缺 / 开关全关)", idx))
		}
		if len(p.Manifest.Entries) == 0 {
			v.ContentUnavailable = append(v.ContentUnavailable,
				fmt.Sprintf("第 %d 卷的清单里一个条目都没有", idx))
		}
		v.ManifestEntries += int64(len(p.Manifest.Entries))
		v.ManifestEntriesBytes += p.Manifest.EntriesBytes
		// ④ 清单 vs 包内实际条目(缺 / 多 / 大小不符)
		var sizeOf func(path string) int64
		if sizeOfPart != nil {
			sizeOf = func(path string) int64 {
				n, ok := sizeOfPart(idx, path)
				if !ok {
					return -1
				}
				return n
			}
		}
		zc := CheckManifestAgainstZipEntries(p.Manifest, p.ZipEntryNames, sizeOf)
		for _, m := range zc.Missing {
			v.Missing = append(v.Missing, fmt.Sprintf("第 %d 卷:%s", idx, m))
		}
		for _, e := range zc.Extra {
			v.Extra = append(v.Extra, fmt.Sprintf("第 %d 卷:%s", idx, e))
		}
		for _, s := range zc.SizeMismatch {
			v.SizeMismatch = append(v.SizeMismatch, fmt.Sprintf("第 %d 卷:%s", idx, s))
		}
	}
	// ⑤ 卷号集合必须恰好是 {1..N}(缺卷 = 恢复不完整)
	for i := 1; i <= v.DownloadedParts; i++ {
		if !seen[i] {
			v.PartInconsistent = append(v.PartInconsistent, fmt.Sprintf(
				"卷号集合不是 {1..%d}:缺第 %d 卷", v.DownloadedParts, i))
		}
	}
	if !v.ManifestPresent {
		v.Error = "包里没有可读的 CCGSLBackupManifest.json(旧包或包被动过)"
	}
	v.Problems = append(v.Problems, v.PartInconsistent...)
	v.Problems = append(v.Problems, v.Missing...)
	v.Problems = append(v.Problems, v.Extra...)
	v.Problems = append(v.Problems, v.SizeMismatch...)
	v.Problems = append(v.Problems, v.ContentUnavailable...)
	v.SelectionUsable = len(v.ContentUnavailable) == 0
	v.OK = len(v.Problems) == 0
	if !v.OK && v.Error == "" {
		if len(v.Problems) == 0 {
			v.Error = "清单核对失败"
		} else {
			v.Error = v.Problems[0]
		}
	}
	return v
}

// ManifestZipCheck 是"清单 vs zip 条目"的判定结果(桌面端 ManifestZipCheck)。
type ManifestZipCheck struct {
	OK           bool
	Error        string
	Missing      []string
	Extra        []string
	SizeMismatch []string
}

// CheckManifestAgainstZipEntries 复刻桌面端 checkManifestAgainstZipEntries:
// 目录条目与清单自身不参与核对;sizeOf 为 nil ⇒ 只比名字。
func CheckManifestAgainstZipEntries(m *BackupManifest, zipEntryNames []string,
	sizeOf func(path string) int64) ManifestZipCheck {
	var out ManifestZipCheck
	if m == nil {
		out.Error = "清单没读出来"
		return out
	}
	inZip := map[string]bool{}
	for _, n := range zipEntryNames {
		if n == "" || strings.HasSuffix(n, "/") {
			continue // 目录条目不参与核对(清单列的是文件)
		}
		if n == ManifestEntryName {
			continue // 清单自己不算条目
		}
		inZip[n] = true
	}
	inManifest := map[string]bool{}
	for _, e := range m.Entries {
		inManifest[e.Path] = true
		if !inZip[e.Path] {
			out.Missing = append(out.Missing, e.Path)
			continue
		}
		if sizeOf != nil {
			if actual := sizeOf(e.Path); actual >= 0 && actual != e.Size {
				out.SizeMismatch = append(out.SizeMismatch, fmt.Sprintf("%s(清单 %d / 包里 %d)",
					e.Path, e.Size, actual))
			}
		}
	}
	for n := range inZip {
		if !inManifest[n] {
			out.Extra = append(out.Extra, n)
		}
	}
	sort.Strings(out.Missing)
	sort.Strings(out.Extra)
	sort.Strings(out.SizeMismatch)
	out.OK = len(out.Missing) == 0 && len(out.Extra) == 0 && len(out.SizeMismatch) == 0
	if !out.OK {
		out.Error = fmt.Sprintf("包内条目与清单不符:缺 %d / 多 %d / 大小不符 %d",
			len(out.Missing), len(out.Extra), len(out.SizeMismatch))
	}
	return out
}

// ---------------------------------------------------------------------------
// 冲突/缺失分类(桌面端 classifyRestorePayload)
// ---------------------------------------------------------------------------

// RestoreTargetFacts 是"目标目录里已有条目"的事实(调用方喂;本层不碰文件系统)。
type RestoreTargetFacts struct {
	// ExistingPaths 是目标服务器目录里已存在的**相对路径**(正斜杠;目录不带尾斜杠)。
	ExistingPaths   []string
	TargetDirExists bool
	// IsSameMachineAndDir = 同一台机器/同一目录(§Σ.9.2 的已验证范围)。
	IsSameMachineAndDir bool
}

// RestoreFileClassification 是冲突分类结果。
type RestoreFileClassification struct {
	// SameNameOverwrites 会被**覆盖**的(包里有、目标也有同名)。
	SameNameOverwrites []string `json:"same_name_overwrites"`
	// NewFiles 目标里没有 ⇒ 新增落地。
	NewFiles []string `json:"new_files"`
	// LocalOnlyKept 目标里已有、包里没有 ⇒ **不删**(合并只覆盖写)。
	LocalOnlyKept []string `json:"local_only_kept"`
	// PresentCoreFiles 包内带来的核心游戏文件。
	PresentCoreFiles []string `json:"present_core_files"`
	// MissingCoreFiles 包里没有 **且** 目标里也没有 ⇒ 响亮报告 + 交接。
	MissingCoreFiles []string `json:"missing_core_files"`

	OverwriteCount int `json:"overwrite_count"`
	NewCount       int `json:"new_count"`
	LocalOnlyCount int `json:"local_only_count"`
}

// HasLocalOnly 表示目标目录里有包内没有的文件(合并语义必须把它们留下)。
func (c RestoreFileClassification) HasLocalOnly() bool { return c.LocalOnlyCount > 0 }

// ClassifyRestorePayload 按桌面端同一口径分类。coreFileName 为空时按 "server.jar" 兜底。
func ClassifyRestorePayload(packageEntryPaths []string, target RestoreTargetFacts,
	coreFileName string) RestoreFileClassification {

	var c RestoreFileClassification
	core := coreFileName
	if core == "" {
		core = "server.jar"
	}
	localSet := map[string]bool{}
	localNorm := make([]string, 0, len(target.ExistingPaths))
	for _, raw := range target.ExistingPaths {
		p := NormalizeZipRelPath(raw)
		if p == "" {
			continue
		}
		localNorm = append(localNorm, p)
		localSet[p] = true
	}
	pkgNorm := make([]string, 0, len(packageEntryPaths))
	pkgSet := map[string]bool{}
	for _, raw := range packageEntryPaths {
		p := NormalizeZipRelPath(raw)
		if p == "" {
			continue
		}
		if pkgSet[p] {
			continue
		}
		pkgSet[p] = true
		pkgNorm = append(pkgNorm, p)
	}
	for _, p := range pkgNorm {
		if isCoreGameFile(p) {
			c.PresentCoreFiles = append(c.PresentCoreFiles, p)
		}
		if localSet[p] {
			c.SameNameOverwrites = append(c.SameNameOverwrites, p)
			c.OverwriteCount++
			continue
		}
		c.NewFiles = append(c.NewFiles, p)
		c.NewCount++
	}
	for _, p := range localNorm {
		if !pkgSet[p] {
			c.LocalOnlyKept = append(c.LocalOnlyKept, p)
			c.LocalOnlyCount++
		}
	}
	// ★ 缺失的核心游戏文件:包里没有 **且** 目标目录也没有 ⇒ 响亮报告 + 交接。
	if !pkgSet[core] && !localSet[core] {
		c.MissingCoreFiles = append(c.MissingCoreFiles, core)
	}
	if !hasPrefixEntry(pkgNorm, "libraries/") && !hasPrefixEntry(localNorm, "libraries/") {
		c.MissingCoreFiles = append(c.MissingCoreFiles, "libraries/")
	}
	if !hasPrefixEntry(pkgNorm, "versions/") && !hasPrefixEntry(localNorm, "versions/") {
		c.MissingCoreFiles = append(c.MissingCoreFiles, "versions/")
	}
	sort.Strings(c.SameNameOverwrites)
	sort.Strings(c.NewFiles)
	sort.Strings(c.LocalOnlyKept)
	sort.Strings(c.PresentCoreFiles)
	return c
}

// isCoreGameFile 复刻桌面端 classifyRestoreSubject:核心 jar = 服务器目录**根级**的 *.jar;
// libraries/ 与 versions/ 是前缀。
func isCoreGameFile(rel string) bool {
	p := NormalizeZipRelPath(rel)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "libraries/") || strings.HasPrefix(p, "versions/") {
		return true
	}
	if strings.Contains(p, "/") {
		return false
	}
	return strings.HasSuffix(strings.ToLower(p), ".jar")
}

func hasPrefixEntry(paths []string, prefix string) bool {
	for _, p := range paths {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// RestoreClassificationReportText 是"恢复了什么"那段可见记录(桌面端同形;不含凭据)。
func RestoreClassificationReportText(c RestoreFileClassification, targetServerName string) string {
	var b strings.Builder
	b.WriteString("恢复内容(目标服务器:" + targetServerName + ")\n")
	fmt.Fprintf(&b, "  · 同名覆盖 %d 个\n", c.OverwriteCount)
	fmt.Fprintf(&b, "  · 新增文件 %d 个\n", c.NewCount)
	fmt.Fprintf(&b, "  · 目标目录里已有、包里没有的文件 %d 个(**不删**,恢复只覆盖同名文件)\n",
		c.LocalOnlyCount)
	if len(c.PresentCoreFiles) > 0 {
		fmt.Fprintf(&b, "  · 包内带来的核心游戏文件 %d 个(显式勾选备份过才有)\n", len(c.PresentCoreFiles))
	}
	if len(c.MissingCoreFiles) > 0 {
		b.WriteString("  · ⚠ 缺失的核心游戏文件:" + strings.Join(c.MissingCoreFiles, "、") +
			"(见下面的交接说明)\n")
	}
	return b.String()
}

// ScanExistingRelPaths 扫目标目录里已存在的相对路径(目录不带尾斜杠)。
// zipSlip 之外的一切按原样列出;目录不可读 ⇒ 返回 ok=false + 原因(调用方响亮报告)。
func ScanExistingRelPaths(dir string) (paths []string, ok bool, reason string) {
	st, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, true, ""
		}
		return nil, false, err.Error()
	}
	if !st.IsDir() {
		return nil, false, "目标不是目录: " + dir
	}
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == "" {
			return nil
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return nil, false, err.Error()
	}
	sort.Strings(paths)
	return paths, true, ""
}
