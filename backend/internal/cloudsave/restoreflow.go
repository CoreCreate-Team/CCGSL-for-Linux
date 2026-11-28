package cloudsave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// RunRestore 是恢复的**唯一入口**:按九阶段推进,每个阶段边界都过 EnterRestoreStep 的闸门。
//
// 调用方(api 层)负责:把 ctx 接到任务中心的取消、把 Progress 接到 taskBus 的进度、
// 把 Confirm 接到"下载后、应用前"的确认闸门(阻塞到用户确认/取消/超时)。
func RunRestore(ctx context.Context, opts RestoreOptions, deps RestoreDeps,
	confirm func(ctx context.Context, preview RestorePreview) ConfirmDecision,
	progress func(p RestoreProgress)) RestoreRunResult {

	if ctx == nil {
		ctx = context.Background()
	}
	res := RestoreRunResult{Step: StepSelectBackupAndName, StepLabel: RestoreStepName(StepSelectBackupAndName)}
	var releaseBeforeStart func()
	emit := func(p RestoreProgress) {
		if progress == nil {
			return
		}
		p.Label = RestoreStepName(p.Step)
		progress(p)
	}
	fail := func(stage RestoreStep, msg string) RestoreRunResult {
		res.Step, res.StepLabel = stage, RestoreStepName(stage)
		res.Error = msg
		res.Problems = append(res.Problems, msg)
		return res
	}
	if deps.Server == nil {
		return fail(StepSelectBackupAndName, "恢复流程缺少面板侧能力(Server 为空)")
	}
	if deps.Client == nil {
		return fail(StepSelectBackupAndName, "恢复流程缺少账号域元数据读取口")
	}
	if strings.TrimSpace(deps.Token) == "" {
		return fail(StepSelectBackupAndName, ErrDownloadNotLoggedIn)
	}
	if strings.TrimSpace(deps.TransferBase) == "" {
		return fail(StepSelectBackupAndName, ErrDownloadNoBaseURL)
	}
	if !validCloudSafeID(opts.ID) {
		return fail(StepSelectBackupAndName, "备份 id 不合法")
	}

	serverDir := deps.Server.Dir(opts.TargetName)
	cfgDir := deps.Server.ConfigDir(opts.TargetName)
	targetRegistered := deps.Server.Exists(opts.TargetName)
	var targetIdentity string
	if targetRegistered && deps.TargetIdentity != nil {
		var err error
		targetIdentity, err = deps.TargetIdentity(opts.TargetName)
		if err != nil || targetIdentity == "" {
			return fail(StepSelectBackupAndName, "无法确认目标服务器身份，请重新选择")
		}
	}
	coreName := opts.CoreFileName
	if strings.TrimSpace(coreName) == "" {
		coreName = "server.jar"
	}

	// 目标目录的**既有条目**(合并语义要用:目标里已有、包里没有的一律不删)。
	existingPaths, ok, reason := ScanExistingRelPaths(serverDir)
	if !ok {
		return fail(StepSelectBackupAndName, "目标目录读不动: "+reason)
	}
	targetDirExists := PathExistsOnDisk(serverDir)

	state := RestoreRunState{Step: StepSelectBackupAndName, TargetIsNewServer: opts.TargetIsNew,
		TargetExists: targetRegistered}
	step := func(next RestoreStep) bool {
		d := EnterRestoreStep(&state, next)
		if !d.OK {
			res.Error = d.Reason
			res.Problems = append(res.Problems, d.Reason)
			return false
		}
		res.Step, res.StepLabel = state.Step, RestoreStepName(state.Step)
		return true
	}

	// ================================================================ 阶段 1
	// 选定备份并定名:新名**必须**过面板的 ValidateName;目标要么已登记、要么目录在盘上。
	if opts.TargetName == "" {
		return fail(StepSelectBackupAndName, "目标服务器名不能为空")
	}
	if opts.TargetIsNew {
		if err := deps.Server.ValidateName(opts.TargetName); err != nil {
			return fail(StepSelectBackupAndName, err.Error())
		}
		state.NameValidated = true
		if targetRegistered {
			return fail(StepSelectBackupAndName,
				"服务器已存在: "+opts.TargetName+"(恢复为新服务器时目标名不能被占用)")
		}
	} else if !targetRegistered && !targetDirExists {
		return fail(StepSelectBackupAndName,
			"目标服务器不存在: "+opts.TargetName+"(既有服务器恢复要求它在服务器列表里或有目录)")
	}
	// 详情读 **account 域**(调用点写明归属)。
	detail, status, errText := deps.Client(ctx, deps.Token, opts.ID)
	if errText != "" {
		if ctx.Err() != nil {
			// 取消落在这一读里 ⇒ 是**取消**(什么都没动),不是失败。
			return cancelled(ctx, &state, &res)
		}
		return fail(StepSelectBackupAndName, "读取备份详情失败: "+errText)
	}
	if detail.ID == "" {
		detail.ID = opts.ID
	}
	if status != 0 && (status < 200 || status >= 300) {
		return fail(StepSelectBackupAndName, fmt.Sprintf("读取备份详情失败: HTTP %d", status))
	}
	if detail.State != "" && detail.State != "ready" {
		return fail(StepSelectBackupAndName, RestoreIncompleteBackupText)
	}
	targets, planErr := VolumesToDownload(len(detail.Parts), detail.SizeBytes, detail.SHA256, partsAsRefs(detail.Parts))
	if planErr != "" {
		return fail(StepSelectBackupAndName, planErr)
	}
	res.TargetName = opts.TargetName
	res.Parts = len(targets)
	emit(RestoreProgress{Step: StepSelectBackupAndName, Percent: percentOf(1, RestoreStepCount),
		Detail: fmt.Sprintf("目标 %s(%s),共 %d 卷", opts.TargetName,
			map[bool]string{true: "新建", false: "既有"}[opts.TargetIsNew], len(targets))})

	// ================================================================ 阶段 2
	// 下载全部分卷并逐卷校验(校验通过前目标目录**一个字节都不动**)。
	if ok2 := step(StepDownloadAndVerify); !ok2 {
		return res
	}
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	if err := os.MkdirAll(opts.tempRoot(), 0o755); err != nil {
		return fail(StepDownloadAndVerify, "创建恢复临时目录失败: "+err.Error())
	}
	stageDir, err := os.MkdirTemp(opts.tempRoot(), "restore_"+opts.ID+"_")
	if err != nil {
		return fail(StepDownloadAndVerify, "创建恢复临时目录失败: "+err.Error())
	}
	defer os.RemoveAll(stageDir)
	zips := make([]string, 0, len(targets))
	zipIndexes := make([]int, 0, len(targets))
	for _, t := range targets {
		dest := filepath.Join(stageDir, fmt.Sprintf("part_%03d.zip", maxInt(t.Index, 1)))
		one := DownloadVolume(ctx, DownloadOptions{
			TransferBase: deps.TransferBase,
			Token:        deps.Token,
			ID:           opts.ID,
			Dest:         dest,
			Target:       t,
			Progress: func(phase string, percent int, detail string) {
				emit(RestoreProgress{Step: StepDownloadAndVerify, Percent: percent, Detail: detail})
			},
			Sleep:         opts.Sleep,
			HTTPClient:    opts.HTTPClient,
			MaxAttempts:   opts.MaxAttempts,
			RetryAfterCap: opts.RetryAfterCap,
			Now:           opts.Now,
		})
		if !one.OK {
			if ctx.Err() != nil {
				return cancelled(ctx, &state, &res)
			}
			return fail(StepDownloadAndVerify, one.Error)
		}
		zips = append(zips, one.Path)
		zipIndexes = append(zipIndexes, maxInt(t.Index, 1)) // 单卷退化路径的 Index=0 ⇒ 卷号落成 1
		emit(RestoreProgress{Step: StepDownloadAndVerify, Percent: percentOf(int64(len(zips)), int64(len(targets))),
			Detail: fmt.Sprintf("已下载 %d/%d 卷并通过校验", len(zips), len(targets))})
	}

	// ================================================================ 阶段 3
	// 读包内清单并核对(清单 vs 包内条目:missing / extra / sizeMismatch)。
	if ok2 := step(StepReadManifest); !ok2 {
		return res
	}
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	inputs := make([]RestorePartInput, 0, len(zips))
	entrySizes := map[int]map[string]int64{}
	var pkgEntryPaths []string
	for i, zp := range zips {
		idx := zipIndexes[i] // **真卷号**(不许用循环位置:parts[] 的顺序不是契约)
		m, mErr := ReadZipManifest(zp)
		names, _ := ZipEntryNames(zp)
		sizes, _ := ZipEntrySizes(zp)
		entrySizes[idx] = sizes
		for _, n := range names {
			if n == ManifestEntryName || IsCloudInitEntry(NormalizeZipRelPath(n)) {
				continue
			}
			// 目录条目也参与分类(桌面端"目录自己也占一个条目"):摘掉尾斜杠后归一。
			pkgEntryPaths = append(pkgEntryPaths, NormalizeZipRelPath(n))
		}
		inputs = append(inputs, RestorePartInput{DownloadedIndex: idx, Manifest: m, ManifestErr: mErr, ZipEntryNames: names})
	}
	verification := VerifyRestorePackage(inputs, func(partIndex int, path string) (int64, bool) {
		n, ok3 := entrySizes[partIndex][path]
		return n, ok3
	})
	res.Verification = verification
	if !verification.OK {
		res.Problems = append(res.Problems, verification.Problems...)
		return fail(StepReadManifest, "包内清单核对失败: "+verification.Error)
	}
	state.ManifestVerified = true
	emit(RestoreProgress{Step: StepReadManifest, Percent: percentOf(3, RestoreStepCount),
		Detail: fmt.Sprintf("清单核对通过:%d 卷 / %d 个条目 / %d 字节",
			verification.DownloadedParts, verification.ManifestEntries, verification.ManifestEntriesBytes)})

	// 包内每服配置本体(**不整份覆盖**,走三层合并)。
	packagedConfig, packagedConfigRaw, configBodyErr := readPackagedConfigBody(zips, zipIndexes, entrySizes)
	var recipe *CloudInit
	var recipeErr error
	if opts.EnvironmentChoice {
		recipe, recipeErr = ReadCloudInit(zips, zipIndexes)
		if recipeErr == nil && recipe == nil {
			recipeErr = errors.New("这份备份没有环境清单，只能手动恢复")
		}
		if recipeErr == nil {
			recipeErr = recipe.SmartRuntimeError()
		}
		if recipeErr == nil && deps.PrepareEnvironment == nil {
			recipeErr = errors.New("环境补齐服务不可用")
		}
		if recipeErr == nil && deps.CheckRecipe != nil {
			recipeErr = deps.CheckRecipe(*recipe)
		}
		if recipeErr == nil && deps.CheckEnvironment != nil && targetRegistered {
			recipeErr = deps.CheckEnvironment(opts.TargetName, *recipe)
		}
	}
	if opts.EnvironmentChoice || opts.SafeSettingsOnly {
		// Startup arguments are machine-sensitive and can name programs or paths.
		// Smart uses its typed launch descriptor. Manual leaves these to the user.
		delete(packagedConfig, "args")
		delete(packagedConfig, "jvm_arg")
	}
	if opts.EnvironmentChoice || opts.PreserveAgreement {
		pkgEntryPaths = slices.DeleteFunc(pkgEntryPaths, func(name string) bool {
			return strings.EqualFold(name, "eula.txt")
		})
	}
	if configBodyErr != "" {
		res.Problems = append(res.Problems, configBodyErr)
	}

	// ================================================================ 阶段 4
	// 展示"将要恢复什么"并确认(**可取消**;取消 ⇒ 目标目录零改动)。
	classification := ClassifyRestorePayload(pkgEntryPaths, RestoreTargetFacts{
		ExistingPaths:       existingPaths,
		TargetDirExists:     targetDirExists,
		IsSameMachineAndDir: true,
	}, coreName)
	res.Classification = classification

	facts := opts.LocalFacts
	facts.TargetName = opts.TargetName
	facts.TargetNameExplicit = true
	facts.TargetIsNew = opts.TargetIsNew
	facts.ServerDirExists = targetDirExists
	facts.ServerConfigDirExists = deps.Server.ConfigDir(opts.TargetName) != ""
	if facts.LocalValues == nil {
		facts.LocalValues = deps.Server.LocalConfig(opts.TargetName)
	}
	configPlan := PlanConfigRestore(packagedConfig, facts, opts.ConfigTable)
	if msg := CheckNoSilentDefaultForUserDecisions(configPlan, packagedConfig, facts, opts.ConfigTable); msg != "" {
		res.Problems = append(res.Problems, msg)
	}
	res.ConfigPlan = &configPlan
	handoff := BuildCoreGameFileHandoff(classification.MissingCoreFiles, coreName)
	preview := &RestorePreview{
		BackupID: opts.ID, TargetName: opts.TargetName, TargetIsNew: opts.TargetIsNew,
		Parts: verification.DownloadedParts, Entries: verification.ManifestEntries,
		EntriesBytes: verification.ManifestEntriesBytes,
		Verification: verification, Classification: classification,
		OverwriteWarning: RestoreOverwriteWarning, VisibilityNotice: RestoreVisibilityNotice(),
		ConfigPlan: configPlan, CoreFileHandoff: handoff,
		Checklist: configPlan.ChecklistLines, AuditLines: configPlan.AuditLines,
		RejectedKeys:          configPlan.RejectedKeys,
		CancellableBoundaries: RestoreCancellableBoundaries(),
	}
	preview.ServerName, preview.ServerIDKnown = verification.ServerNameOf(inputs)
	if opts.EnvironmentChoice {
		preview.SmartAvailable = recipeErr == nil
		if recipeErr != nil {
			preview.SmartReason = recipeErr.Error()
		}
	}

	if ok2 := step(StepConfirmBeforeApply); !ok2 {
		return res
	}
	res.Preview = preview
	emit(RestoreProgress{Step: StepConfirmBeforeApply, Percent: percentOf(4, RestoreStepCount),
		Detail: "等待确认(可取消:此时目标目录一个字节都没动)", AwaitingConfirmation: true, Preview: preview})
	decision := ConfirmDecision{OK: true}
	if confirm != nil {
		decision = confirm(ctx, *preview)
	}
	if !decision.OK || ctx.Err() != nil {
		return cancelled(ctx, &state, &res)
	}
	state.UserConfirmed = true
	if opts.EnvironmentChoice {
		res.EnvironmentMode = decision.Mode
		switch decision.Mode {
		case UploadSmart:
			if recipeErr != nil {
				return fail(StepConfirmBeforeApply, recipeErr.Error())
			}
			coreName = recipe.CoreFileName
		case "manual":
		default:
			return fail(StepConfirmBeforeApply, "请选择智能恢复或手动恢复")
		}
	}

	// ================================================================ 阶段 5
	// ★ 硬约束 1:先 createServer 成功 → 再 restore。
	// ★ 硬约束 2:显式登记(建目录 + 写全局列表 + 写每服留档),不指望启动时自动修复。
	if ok2 := step(StepRegisterTargetServer); !ok2 {
		return res
	}
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	registerWrites := ConfigWritesFromPlan(configPlan, decision.Decisions, true)
	existingWrites := ConfigWritesFromPlan(configPlan, decision.Decisions, false)
	if opts.EnvironmentChoice || opts.SafeSettingsOnly {
		delete(registerWrites.NewServerValues, "args")
		delete(existingWrites.ExistingServerValues, "args")
		if opts.EnvironmentChoice && decision.Mode == UploadSmart {
			for _, key := range []string{"server_type", "mc_version", "core_file_name", "java_path",
				"min_memory", "max_memory", "memory_unit", "input_encoding", "output_decoding", "restart_when_crashed"} {
				delete(registerWrites.NewServerValues, key)
				delete(existingWrites.ExistingServerValues, key)
			}
		}
	}
	res.ConfigWrites = registerWrites
	if opts.TargetIsNew {
		state.CreateServerAttempted = true
		rec := map[string]any{}
		for k, v := range opts.NewServerRecord {
			rec[k] = v
		}
		for k, v := range registerWrites.NewServerValues {
			rec[k] = v
		}
		if opts.EnvironmentChoice {
			rec["accept_eula"] = false
			if decision.Mode == UploadSmart {
				rec["server_type"] = CloudRuntimeType(recipe.ServerType)
				rec["mc_version"] = recipe.MinecraftVersion
				delete(rec, "core_file_name")
				delete(rec, "java_path")
			}
		}
		rec["name"] = opts.TargetName
		if err := deps.Server.Create(opts.TargetName, rec); err != nil {
			// createServer 失败 ⇒ **必须中止**:此时目录是干净的,绝不许继续往里恢复。
			res.State = state
			return fail(StepRegisterTargetServer, "新建服务器失败(已中止,目标目录未被恢复): "+err.Error())
		}
		state.CreateServerOK = true
		state.CreatedByThisCall = true
		res.State = state
		if deps.TargetIdentity != nil {
			var err error
			targetIdentity, err = deps.TargetIdentity(opts.TargetName)
			if err != nil || targetIdentity == "" {
				return fail(StepRegisterTargetServer, "目标服务器已登记，但无法确认其身份，请重新预检")
			}
		}
	} else {
		state.CreatedByThisCall = false
		state.CreateServerOK = false
	}
	state.TargetExists = deps.Server.Exists(opts.TargetName)
	state.RegisteredExplicitly = state.TargetExists
	if !state.TargetExists {
		res.State = state
		return fail(StepRegisterTargetServer, "目标服务器没有出现在服务器列表里(显式登记失败)")
	}
	// ★ 硬约束 2 的证据在**登记这一步**就要成立(桌面端 Stage 5 = "登记目标服务器":
	// mkdir + 写全局列表 + 写 serverconfig/<新名>/CCGSLServerConfig.json)。
	// 落地之后再复核一次(见阶段的 6 之后),但**闸门**读的是这里的值 ——
	// 否则"先落地再登记"的顺序会被闸门自己挡住(闸门必须能表达正确顺序)。
	state.TargetInServerListAfterRestore = state.TargetExists
	state.ServerConfigFileWritten = deps.Server.ConfigExists(opts.TargetName) || deps.Server.OnlyGlobalConfig()
	applySettings := func(patch map[string]any) error { return deps.Server.ApplySettings(opts.TargetName, patch) }
	if deps.ReserveTarget != nil {
		dir, apply, release, err := deps.ReserveTarget(opts.TargetName)
		if err != nil {
			return fail(StepRegisterTargetServer, err.Error())
		}
		defer release()
		if deps.TargetIdentity != nil {
			current, err := deps.TargetIdentity(opts.TargetName)
			if err != nil || current == "" || current != targetIdentity {
				return fail(StepRegisterTargetServer, "目标服务器已变化，请重新预检并确认")
			}
		}
		serverDir = dir
		applySettings = apply
		// Older clients can explicitly request startup after restore. Its own
		// startup guard must run after release of our restore reservation.
		if opts.StartAfterRestore && !opts.EnvironmentChoice {
			releaseBeforeStart = release
		}
	}
	if deps.InvalidateEnvironment != nil {
		if err := deps.InvalidateEnvironment(opts.TargetName); err != nil {
			return fail(StepRegisterTargetServer, "无法更新环境补齐记录: "+err.Error())
		}
	}
	res.State = state
	emit(RestoreProgress{Step: StepRegisterTargetServer, Percent: percentOf(5, RestoreStepCount),
		Detail: "已登记目标服务器(先建后恢复:createServer 的回滚不会碰已恢复的数据)"})
	if ctx.Err() != nil {
		return cancelled(ctx, &state, &res)
	}

	// ================================================================ 阶段 6
	// 落地文件:只覆盖同名、**从不删除**;每服配置本体只登记,不在这一步写。
	if ok2 := step(StepApplyFiles); !ok2 {
		return res
	}
	// ApplyStarted 在**第一个字节落地之前**置真:此后取消 ⇒ 不回滚已落地的文件。
	state.ApplyStarted = true
	res.State = state
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	merge, mergeErr := mergeVolumes(ctx, zips, serverDir, cfgDir, func(written int64, current string) {
		emit(RestoreProgress{Step: StepApplyFiles, Percent: percentOf(written, int64Or1(verification.ManifestEntriesBytes)),
			Detail: "写入 " + current})
	}, opts.EnvironmentChoice || opts.PreserveAgreement)
	res.Merge = merge
	if mergeErr != nil {
		// ctx 到期(取消/超时)落在**落地文件的过程中** ⇒ 这是"落地到一半被取消",不是"落地失败":
		// 如实报成取消(Cancelled=true),文件语义一字不改(已落地的**不回滚**、ZeroChanges=false)。
		if errors.Is(mergeErr, context.Canceled) || errors.Is(mergeErr, context.DeadlineExceeded) {
			res.State = state
			return cancelledDuringApply(ctx, &state, &res, mergeErr)
		}
		// 真失败(落点冲突/IO 错)⇒ 已落地的文件**不回滚**(这正是硬约束 1 的反面:
		// 任何 remove_all 都会删掉刚恢复的数据)。
		state.RestoreFailedAfterApplyStarted = true
		res.State = state
		return fail(StepApplyFiles, "落地文件失败(已落地的文件保留,不回滚): "+mergeErr.Error())
	}
	// 包内每服配置本体读不出来(坏 JSON / 读不出)⇒ **原样落地** + 响亮记一行
	// (与打包侧"读不出来 ⇒ 原样进包 + 响亮记一行"同一条纪律:用户的字节不许丢)。
	if !opts.EnvironmentChoice && !opts.SafeSettingsOnly && packagedConfig == nil && strings.TrimSpace(packagedConfigRaw) != "" {
		if _, _, werr := writeRestoreFile(ctx, cfgDir, PerServerConfigFileName, strings.NewReader(packagedConfigRaw)); werr != nil {
			res.Problems = append(res.Problems, "包内每服配置原样落地失败:"+werr.Error())
		} else {
			merge.Written = append(merge.Written, PerServerConfigFileName+"(原样落地,未做三层合并)")
			res.Merge = merge
		}
	}
	state.FilesApplied = true
	res.State = state
	emit(RestoreProgress{Step: StepApplyFiles, Percent: percentOf(6, RestoreStepCount),
		Detail: fmt.Sprintf("已落地 %d 个文件(覆盖 %d 个),目标目录里 %d 个本地特有条目**未被删除**",
			len(merge.Written), len(merge.Overwrote), classification.LocalOnlyCount)})

	// ★ 硬约束 2 的事后证据:恢复完成后目标**仍在列表里**、每服留档按面板设置落地。
	state.TargetInServerListAfterRestore = deps.Server.Exists(opts.TargetName)
	state.ServerConfigFileWritten = deps.Server.ConfigExists(opts.TargetName) || deps.Server.OnlyGlobalConfig()
	if h2 := CheckHardConstraint2ExplicitRegistration(state); !h2.OK {
		res.State = state
		res.Problems = append(res.Problems, "硬约束 2:"+h2.Violation)
		return fail(StepApplyFiles, "硬约束 2(必须显式登记):"+h2.Violation)
	}

	// ================================================================ 阶段 7
	// 应用配置(三层 + 白名单投影)。**绝不整份覆盖**每服配置。
	if ok2 := step(StepApplyConfig); !ok2 {
		return res
	}
	// 取消生效点:阶段边界。这里取消 ⇒ 阶段 6 已落地的文件**不回滚**(ZeroChanges=false)。
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	if opts.TargetIsNew {
		// 新建时已经随 Create 一次写完(层 1 的值 + 用户决定的层 2 值)⇒ 这一步不重复写。
		res.ConfigWrites = registerWrites
	} else {
		res.ConfigWrites = existingWrites
		if len(existingWrites.ExistingServerValues) > 0 {
			if err := applySettings(existingWrites.ExistingServerValues); err != nil {
				res.State = state
				return fail(StepApplyConfig, "应用配置失败(已落地的文件保留,不回滚): "+err.Error())
			}
		}
	}
	state.ConfigApplied = true
	res.State = state
	emit(RestoreProgress{Step: StepApplyConfig, Percent: percentOf(7, RestoreStepCount),
		Detail: fmt.Sprintf("三层配置:自动补齐 %d 项 / 需要你决定 %d 项 / 拒绝落地 %d 个非白名单键",
			len(configPlan.AuditLines), configPlan.UndecidedCount(), len(configPlan.RejectedKeys))})

	// ================================================================ 阶段 8
	// 出恢复记录(三段可见记录)。
	if ok2 := step(StepReport); !ok2 {
		return res
	}
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	report := buildRestoreVisibleRecord(opts, &state, verification, classification, configPlan,
		res.ConfigWrites, merge, handoff, configBodyErr)
	res.Report = report
	res.RecordLines = strings.Split(strings.TrimRight(report, "\n"), "\n")
	res.State = state
	emit(RestoreProgress{Step: StepReport, Percent: percentOf(8, RestoreStepCount), Detail: "已出恢复记录"})

	// ================================================================ 阶段 9
	// 启动前置校验并启动:校验与面板「启动」按钮**同源**(同一个 preflight)。
	if ok2 := step(StepPreStartCheckAndLaunch); !ok2 {
		return res
	}
	if err := ctx.Err(); err != nil {
		return cancelled(ctx, &state, &res)
	}
	pre := PreStartResult{CoreFileHandoffNeeded: handoff.Needed}
	if opts.EnvironmentChoice {
		if decision.Mode == UploadSmart {
			emit(RestoreProgress{Step: StepPreStartCheckAndLaunch, Percent: -1, Detail: "正在核验核心和 Java，补齐启动环境"})
			if err := deps.PrepareEnvironment(ctx, opts.TargetName, serverDir, opts.ID, *recipe, applySettings); err != nil {
				if ctx.Err() != nil {
					return cancelled(ctx, &state, &res)
				}
				return fail(StepPreStartCheckAndLaunch, "存档文件已恢复，环境补齐失败: "+err.Error())
			}
			res.EnvironmentReady = true
			res.PreStart = PreStartResult{OK: true}
			emit(RestoreProgress{Step: StepPreStartCheckAndLaunch, Percent: 100, Detail: "环境已补齐，等待手动启动"})
		} else {
			res.PreStart = pre
			emit(RestoreProgress{Step: StepPreStartCheckAndLaunch, Percent: 100, Detail: "已恢复存档，请手动配置启动环境"})
		}
		res.State, res.OK = state, true
		return res
	}
	if err := deps.Server.Preflight(opts.TargetName); err != nil {
		pre.OK = false
		pre.Reason = err.Error()
	} else {
		pre.OK = true
	}
	if opts.StartAfterRestore && pre.OK {
		if releaseBeforeStart != nil {
			releaseBeforeStart()
		}
		if err := deps.Server.Start(opts.TargetName); err != nil {
			pre.OK = false
			pre.Reason = err.Error()
		} else {
			pre.Started = true
		}
	}
	if !pre.OK && pre.Reason == "" {
		pre.Reason = "启动前置校验未通过"
	}
	res.PreStart = pre
	res.State = state
	stageDetail := "启动前置校验通过"
	if pre.Started {
		stageDetail = "启动前置校验通过,已启动"
	}
	if !pre.OK {
		stageDetail = "启动前置校验未通过: " + pre.Reason
	}
	emit(RestoreProgress{Step: StepPreStartCheckAndLaunch, Percent: 100, Detail: stageDetail})

	res.OK = true
	_ = packagedConfigRaw
	return res
}

// cancelled 归一"取消"结果(**不回滚已落地的文件**)。
//
// Registration and merging are separately visible writes. Cancellation never
// rolls back either operation.
func cancelled(ctx context.Context, st *RestoreRunState, res *RestoreRunResult) RestoreRunResult {
	d := CancelRestoreRun(st)
	res.Cancelled = true
	res.Step, res.StepLabel = st.Step, RestoreStepName(st.Step)
	res.State = *st
	res.Error = ErrDownloadUserCancelled
	res.Problems = append(res.Problems, d.Reason)
	res.ZeroChanges = !st.ApplyStarted && !st.CreatedByThisCall
	res.ErrCancelledBeforeApply = !st.ApplyStarted
	return *res
}

// ErrCancelledDuringApply 是"落地文件进行中被取消"的固定文案前缀。
//
// 与"落地文件失败"必须分开:那种情况下什么都没落完,而这里**已经落了一半** ——
// 用户看到"失败"会以为要重来,看到"取消(已落地的文件保留)"才知道现状。
const ErrCancelledDuringApply = "已在落地文件的过程中取消(已落地的文件保留,不回滚)"

// cancelledDuringApply 把"落地进行中被取消"如实报成**取消**(不是失败):
// ZeroChanges=false / ErrCancelledBeforeApply=false,原因里带上 CancelRestoreRun 的那句
// 文档化警告("已经落地的文件不回滚"),与阶段边界取消同一个口径。
func cancelledDuringApply(ctx context.Context, st *RestoreRunState, res *RestoreRunResult,
	cause error) RestoreRunResult {

	d := CancelRestoreRun(st)
	res.Cancelled = true
	res.Step, res.StepLabel = st.Step, RestoreStepName(st.Step)
	res.State = *st
	msg := ErrCancelledDuringApply
	if cause != nil {
		msg += "(" + cause.Error() + ")"
	}
	res.Error = msg
	res.Problems = append(res.Problems, d.Reason)
	res.ZeroChanges = !st.ApplyStarted
	res.ErrCancelledBeforeApply = !st.ApplyStarted
	return *res
}

// tempRoot 是恢复临时目录的根(默认 <data>/CCGSL/CloudBackupTemp,与上传共用回收白名单)。
func (o RestoreOptions) tempRoot() string {
	if strings.TrimSpace(o.TempRoot) != "" {
		return o.TempRoot
	}
	return CloudBackupTempDir(o.DataDir)
}

// checklistDecisionLabel 如实标注启动前清单上的一行**到底决定了没有**:
//
//	已写下去(用户确认/改写,或用户显式选择"保持默认")⇒ 已决定;
//	仍然缺决定 ⇒ "还没决定 ⇒ 不写" —— 与同一份记录里的
//	「没落地的配置项(响亮)」段(`ConfigWritesFromPlan` 的 Skipped)逐字同口径。
//
// ⚠ 旧实现把**每一行**都硬编码成"(已决定)",而同一份报告的下一段同时写着
// "extra_data.external_dir(还没决定 ⇒ 不写…)" —— 同一件事两处打架:用户看清单会以为
// 已经确认过,启动前的"未决定闸门"却会拦下启动。
func checklistDecisionLabel(line string, plan ConfigRestorePlan, writes ConfigWrites) string {
	key, linuxKey := checklistLineKey(line)
	if it, ok := plan.Find(key); ok && it.LinuxKey != "" {
		linuxKey = it.LinuxKey
	}
	for _, applied := range writes.Applied {
		if applied == linuxKey || applied == key {
			return "(已决定)"
		}
	}
	for _, skipped := range writes.Skipped {
		if !strings.HasPrefix(skipped, key+"(") {
			continue
		}
		switch {
		case strings.Contains(skipped, "还没决定"):
			return "(还没决定 ⇒ 不写)"
		case strings.Contains(skipped, "保持默认"):
			return "(已决定:保持默认,不写)"
		default:
			return "(已决定)"
		}
	}
	// 既没写下去、也没有"没落地"的记录 ⇒ 更不能说已决定。
	return "(还没决定 ⇒ 不写)"
}

// checklistLineKey 从清单行里取出键路径(`java_path:…` ⇒ `java_path`)。
// LinuxKey 默认与键路径同名(调用方再用计划里的映射覆盖)。
func checklistLineKey(line string) (key, linuxKey string) {
	key = line
	if i := strings.IndexByte(line, ':'); i >= 0 {
		key = line[:i]
	}
	return key, key
}

func int64Or1(n int64) int64 {
	if n <= 0 {
		return 1
	}
	return n
}

// partsAsRefs 把详情里的卷视图转成 PartRef(保持数据面签名干净)。
func partsAsRefs(parts []BackupPartRef) []PartRef {
	out := make([]PartRef, 0, len(parts))
	for _, p := range parts {
		out = append(out, p)
	}
	return out
}

// packagedConfigCandidate 是一份"每服配置本体"候选(带**归属卷**与形状,供确定性挑选)。
type packagedConfigCandidate struct {
	zip      string
	volume   int // 真卷号(parts[] 顺序不是契约)
	name     string
	prefixed bool // `serverconfig/<源名>/CCGSLServerConfig.json`(文档化的**单卷**形状)
}

// readPackagedConfigBody 从各卷里找出"每服务器配置本体"并解析成对象。
//
// 形状与挑选口径(**确定性、显式**,B1 §5.3):
//
//	单卷打包写出 `serverconfig/<源名>/CCGSLServerConfig.json`(带前缀)
//	多卷打包写出 `CCGSLServerConfig.json`(只有末段)
//
// 一个包里**同时**出现两种形状时:优先**带前缀**的那份(文档化的单卷形状),并且**响亮**记一行
// (返回的第三个值会进 res.Problems ⇒ 进恢复记录),绝不按 Go map 迭代序随机挑一份
// (旧实现就是这么挑的:12 次恢复里 server_type 取值 10/2 分裂 —— 同一个包两次恢复可能
// 采纳不同的配置本体)。
//
//   - 找不到 ⇒ (nil, "", ""):包内没有这份配置(合法:serverconfig/<name>/ 不存在时打包侧静默跳过);
//   - 找到了但读不出/不是 JSON 对象 ⇒ (nil, 原文, 响亮的问题串):**原样**落地 + 响亮的审计行
//     (与打包侧"读不出来 ⇒ 原样进包 + 响亮记一行"同一条纪律);
//   - 正常 ⇒ (投影前的**原文对象**, 原文, 罕见形状的说明行)。
func readPackagedConfigBody(zips []string, indexes []int, sizes map[int]map[string]int64) (map[string]any, string, string) {
	cands := collectConfigBodyCandidates(zips, indexes, sizes)
	if len(cands) == 0 {
		return nil, "", ""
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].prefixed != cands[j].prefixed {
			return cands[i].prefixed // 带前缀的排前面(= 优先采纳)
		}
		if cands[i].volume != cands[j].volume {
			return cands[i].volume < cands[j].volume
		}
		return cands[i].name < cands[j].name
	})
	chosen := cands[0]
	note := ""
	if len(cands) > 1 && cands[0].prefixed && !cands[1].prefixed {
		others := make([]string, 0, len(cands)-1)
		for _, c := range cands[1:] {
			if !c.prefixed {
				others = append(others, c.name)
			}
		}
		note = "包内有**两份**每服配置本体(" + chosen.name + " 与 " + strings.Join(others, "、") +
			"):按文档化的单卷形状采纳 " + chosen.name + ",其余那份**不参与**三层合并(已忽略)。"
	}
	text, err := ReadZipEntryText(chosen.zip, chosen.name)
	if err != nil {
		return nil, "", "包内每服配置(" + chosen.name + ")读不出来:" + err.Error()
	}
	var obj map[string]any
	if jerr := json.Unmarshal([]byte(text), &obj); jerr != nil {
		return nil, text, "包内每服配置(" + chosen.name + ")不是合法 JSON 对象(" + jerr.Error() +
			"):原文将原样落地,不做三层合并"
	}
	return obj, text, note
}

// collectConfigBodyCandidates 收齐所有"每服配置本体"候选。卷内条目名**排序后**遍历
// (map 迭代序不是决定,挑选更不该依赖它)。
func collectConfigBodyCandidates(zips []string, indexes []int,
	sizes map[int]map[string]int64) []packagedConfigCandidate {

	out := []packagedConfigCandidate{}
	for i, zp := range zips {
		if i >= len(indexes) {
			break
		}
		idx := indexes[i] // **真卷号**(不许用循环位置:parts[] 的顺序不是契约)
		names := make([]string, 0, len(sizes[idx]))
		for name := range sizes[idx] {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			plan := PlanRestoreLanding(name)
			if !plan.PerServerConfigBody {
				continue
			}
			out = append(out, packagedConfigCandidate{
				zip: zp, volume: idx, name: name, prefixed: isPrefixedServerConfigPath(name),
			})
		}
	}
	return out
}

// isPrefixedServerConfigPath 判定一个包内条目是不是"带 serverconfig/<源名>/ 前缀"的形状
// (文档化的单卷形状)。落点判定已经把两种形状都归到每服配置树,这里只分形状。
func isPrefixedServerConfigPath(name string) bool {
	rel := NormalizeZipRelPath(name)
	return strings.Contains(rel, "/") && strings.HasPrefix(rel, ServerConfigTreesPrefixInZips)
}

// ServerNameOf 取各卷清单里一致的那份 server_name / server_id 是否登记(归属判定用)。
func (v RestorePackageVerification) ServerNameOf(parts []RestorePartInput) (string, bool) {
	name := ""
	registered := false
	for _, p := range parts {
		if p.Manifest == nil {
			continue
		}
		if name == "" {
			name = p.Manifest.ServerName
		}
		if p.Manifest.ServerIDRegistered && p.Manifest.ServerID != "" {
			registered = true
		}
	}
	return name, registered
}

// buildRestoreVisibleRecord 是"三段可见记录"(§B10.3):恢复了什么 / 自动补齐了哪几项 /
// 需要你确认什么;外加核对问题、拒绝落地、核心文件交接与范围声明。
func buildRestoreVisibleRecord(opts RestoreOptions, st *RestoreRunState,
	verification RestorePackageVerification, classification RestoreFileClassification,
	plan ConfigRestorePlan, writes ConfigWrites, merge MergeStats, handoff CoreGameFileHandoff,
	configBodyErr string) string {

	var b strings.Builder
	b.WriteString(RestoreMergedNotice + "\n")
	b.WriteString(RestoreClassificationReportText(classification, opts.TargetName))
	fmt.Fprintf(&b, "  · 分卷 %d 卷 / 清单条目 %d 个 / 清单字节 %d\n",
		verification.DownloadedParts, verification.ManifestEntries, verification.ManifestEntriesBytes)
	if len(merge.Skipped) > 0 {
		b.WriteString("\n未落地(拒绝)\n")
		for _, s := range merge.Skipped {
			b.WriteString("  · " + s + "\n")
		}
	}
	b.WriteString("\n自动补齐(第 1 层,留痕)\n")
	if len(plan.AuditLines) == 0 {
		b.WriteString("  ·(无)\n")
	} else {
		for _, l := range plan.AuditLines {
			b.WriteString("  · " + l + "\n")
		}
	}
	b.WriteString("\n需要你确认才能启动(第 2 层)\n")
	if len(plan.ChecklistLines) == 0 {
		b.WriteString("  ·(无)\n")
	} else {
		for _, l := range plan.ChecklistLines {
			b.WriteString("  · " + l + " " + checklistDecisionLabel(l, plan, writes) + "\n")
		}
	}
	if len(writes.Skipped) > 0 {
		b.WriteString("\n没落地的配置项(响亮)\n")
		for _, s := range writes.Skipped {
			b.WriteString("  · " + s + "\n")
		}
	}
	if len(plan.RejectedKeys) > 0 {
		b.WriteString("\n拒绝落地(不在白名单 / 凭据形状)\n")
		for _, k := range plan.RejectedKeys {
			b.WriteString("  · " + k + "(非白名单键,默认拒绝)\n")
		}
	}
	if configBodyErr != "" {
		b.WriteString("\n包内每服配置\n  · " + configBodyErr + "\n")
	}
	if handoff.Needed {
		b.WriteString("\n缺失的核心游戏文件\n  · " + handoff.Headline + "\n  · " + handoff.ActionLabel + "\n  · " +
			handoff.NextStep + "\n")
	}
	if st != nil && st.TargetIsNewServer {
		b.WriteString("\n显式登记\n  · 目标服务器已在服务器列表里,并已写 serverconfig/<名字>/CCGSLServerConfig.json" +
			"(不指望启动时自动补登记)\n")
	}
	b.WriteString("\n" + RestoreRowsUnverifiedScopeText + "\n")
	return b.String()
}

// SortLines 是给测试与 UI 复用的小工具(稳定序)。
func SortLines(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
