package cloudsave

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PackOptions 是"打一份云存档(单卷或多卷)"的全部输入。
type PackOptions struct {
	// ServerName 是服务器显示名(进包内清单;也为 staging 目录名提供前 40 字符)。
	ServerName string
	// ServerDir = <data>/Servers/<name>;不存在 ⇒ 硬失败。
	ServerDir string
	// ServerConfigDir = <data>/serverconfig/<name>;不存在 ⇒ 静默跳过。
	ServerConfigDir string
	// DataDir = 数据根(staging 落在 <DataDir>/CCGSL/CloudBackupTemp)。
	DataDir string
	// Selection 是用户选择(未补 level-name 缺口的那一份)。
	Selection Selection
	// ServerID 是既有 server_id(空 = 未登记;**绝不新造 id**)。
	ServerID string
	// Source ∈ SourceBackupContent / SourceLegacyAutoSel / SourceContractDefaults。
	Source string
	// UserIncludes 是用户自己的 include 清单(清单的 explicit 依据)。
	UserIncludes []string
	// Content 是 extra_data.backup_content 的原文投影(nil = 清单里不写 content 键)。
	Content map[string]any
	// CloudInitJSON is frozen metadata included in volume 1 only.
	CloudInitJSON string
	// PartBytes / MaxParts 是服务端能力(权威值来自 /health;<=0 ⇒ 拒绝规划)。
	PartBytes int64
	MaxParts  int
	// ConfigTreeMode 决定 serverconfig 树在包内是否带 `serverconfig/<name>/` 前缀。
	ConfigTreeMode ConfigTreeMode
	// ConfigKeyTable 是每服务器配置的**键白名单**(面板提供;零值 = 不做投影)。
	//
	// 非空时:包内那份每服务器配置本体先按白名单投影再进包 ——
	// `java_path` / `external_dir` / 本机记账 / 未登记键**一律不进包**
	// (桌面端 projectServerConfigTextForBackup;键名级一致)。
	// 读不出来/不是对象 ⇒ **原样进包** + 响亮记一行(不因它坏掉而拒绝整个备份)。
	ConfigKeyTable ConfigKeyTable
	// Limits 是扫描上限(零值 = 契约默认)。
	Limits            Limits
	BypassFilter      bool
	LevelNameOverride string
	// EpochMs 是分卷 zip 文件名里的时间戳(0 = 用当前时间)。**只进文件名**。
	EpochMs int64
	// PID 是 staging 目录名与 owner.json 里的进程号(0 = 本进程)。
	PID                int
	ProcessStartTimeMs int64
	// KeepStaging=true 时保留 staging(自测看 payload/owner.json 布局用)。
	KeepStaging bool
	// TempRootOverride 非空时用它替代 <DataDir>/CCGSL/CloudBackupTemp(自测注入)。
	TempRootOverride string
}

// PartPackage 是一卷打好的结果(自包含 zip + 两个摘要 + 这份包的清单文本)。
type PartPackage struct {
	Index        int
	ZipPath      string
	SizeBytes    int64
	SHA256       string
	MD5          string
	ManifestText string
	Files        int
	RawBytes     int64
}

// PackResult 是一次打包的结果(失败时也会带回 Plan/Stats,便于 UI 说清原因)。
type PackResult struct {
	Plan            *BackupPlan
	Stats           *CollectStats
	Parts           []PartPackage
	PlanFingerprint string
	Degraded        bool
	DegradedReasons []string
	RedactedCount   int64
	RedactNotes     []string
}

// CredentialBlockedError 是 fail-closed 闸门命中时的错误。
// 调用方拿到它必须:① 删掉刚打好的包;② **一个上传请求都不发**;③ 只显示 Message
// (它只含条目名 + 命中形状,不含凭据原文)。
type CredentialBlockedError struct {
	Hits    []CredentialHit
	Message string
}

func (e *CredentialBlockedError) Error() string { return e.Message }

// ErrManifestSecretsPrefix 是清单凭据审计命中时的原因串前缀(桌面端逐字)。
const ErrManifestSecretsPrefix = "包内清单命中凭据形状,已拒绝打包(不许把令牌放进包):"

// Pack 打一份云存档:收集两棵树 → 分卷规划 → 逐卷 staging(payload/ + owner.json)
// → 写确定性 zip(含包内清单)→ sha256+md5 → **fail-closed 凭据闸门**。
//
// 顺序即桌面的顺序(core/CCGSLCloudParts.cpp:494-981),两条纪律照抄:
//   - staging 的 owner.json 在**根**、被 zip 的是 payload/ ⇒ 包内字节与"打包时刻"无关;
//   - 闸门在**打包后**(解压后字节上扫形状),命中就删包、返回 CredentialBlockedError。
func Pack(opts PackOptions) (*PackResult, error) {
	stats, err := Collect(CollectOptions{
		ServerName:        opts.ServerName,
		ServerDir:         opts.ServerDir,
		ServerConfigDir:   opts.ServerConfigDir,
		Selection:         opts.Selection,
		BypassFilter:      opts.BypassFilter,
		Limits:            opts.Limits,
		ConfigTreeMode:    opts.ConfigTreeMode,
		LevelNameOverride: opts.LevelNameOverride,
	})
	res := &PackResult{Degraded: false}
	if stats != nil {
		res.Stats = stats
		res.Degraded = stats.Degraded
		res.DegradedReasons = stats.DegradedReasons
		res.RedactedCount = stats.Redacted
		res.RedactNotes = stats.RedactNotes
	}
	if err != nil {
		return res, err
	}

	plan := PlanParts(PlanFromEntries(stats.Entries), PlanOptions{
		PartBytes:     opts.PartBytes,
		MaxParts:      opts.MaxParts,
		ExcludedCount: stats.Excluded,
	})
	res.Plan = plan
	if !plan.OK {
		return res, errors.New(plan.Error)
	}
	res.PlanFingerprint = PlanFingerprint(opts.ServerName, plan)

	epochMs := opts.EpochMs
	if epochMs == 0 {
		epochMs = NowMs()
	}
	pid := opts.PID
	if pid == 0 {
		pid = os.Getpid()
	}
	tempRoot := opts.TempRootOverride
	if tempRoot == "" {
		tempRoot = CloudBackupTempDir(opts.DataDir)
	}
	if err := os.MkdirAll(tempRoot, 0o755); err != nil {
		return res, err
	}

	for _, part := range plan.Parts {
		pkg, notes, perr := packPart(opts, stats, plan, part, tempRoot, epochMs, pid)
		res.RedactNotes = notes
		if perr != nil {
			// **整份放弃**:一卷失败就没有"半份备份"可言(桌面端的裁定也是整份放弃并删除)。
			// 把已经打好的卷也删掉,免得调用方拿到"看起来能上传"的半份包。
			for _, built := range res.Parts {
				_ = os.Remove(built.ZipPath)
			}
			res.Parts = nil
			return res, perr
		}
		res.Parts = append(res.Parts, pkg)
	}
	return res, nil
}

func packPart(opts PackOptions, stats *CollectStats, plan *BackupPlan, part PlannedPart,
	tempRoot string, epochMs int64, pid int) (PartPackage, []string, error) {
	var pkg PartPackage
	layout := NewStageLayout(tempRoot, opts.ServerName, part.Index, pid)
	_ = os.RemoveAll(layout.Root)
	if err := os.MkdirAll(layout.Payload, 0o755); err != nil {
		return pkg, nil, err
	}
	cleanup := func() {
		if !opts.KeepStaging {
			_ = os.RemoveAll(layout.Root)
		}
	}
	// owner.json 写在 staging **根** —— 它在被 zip 的子树之外(第 12 次构建的根因修复)。
	if err := WriteOwnerMarker(layout, pid, opts.ProcessStartTimeMs, epochMs); err != nil {
		cleanup()
		return pkg, nil, err
	}

	var notes []string
	stagedSizes := make(map[string]int64, len(part.Files))
	for _, f := range part.Files {
		name := f.ArchiveName()
		dst := filepath.Join(layout.Payload, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			cleanup()
			return pkg, notes, err
		}
		// ---- 每服务器配置的**白名单投影**(进包前;桌面端 projectServerConfigTextForBackup)----
		//
		// 为什么必须在这里做:配置本体是"可携带配置"的载体,而 `java_path` /
		// `external_dir` / 本机记账 / 未登记键**绝不能**跟着包走到别的机器上
		// (桌面端 d63d26a 的 17 条白名单)。读不出来 ⇒ 原样进包 + 响亮记一行。
		if opts.ConfigKeyTable.Len() > 0 {
			if plan := PlanRestoreLanding(name); plan.PerServerConfigBody {
				raw, rerr := os.ReadFile(f.srcPath())
				if rerr == nil && len(raw) > 0 {
					text, changed, note := projectConfigBodyForBackup(raw, opts.ConfigKeyTable)
					if changed {
						if werr := os.WriteFile(dst, []byte(text), 0o644); werr != nil {
							cleanup()
							return pkg, notes, fmt.Errorf("staging config projection write failed: %s", f.Rel)
						}
						stagedSizes[name] = int64(len(text))
						if note != "" {
							notes = append(notes, note)
						}
						continue
					}
					if note != "" {
						notes = append(notes, note)
					}
				}
			}
		}
		// ---- 凭据剥离("改写副本"):必须**写新文件**,不许硬链接 ----
		// 硬链接 + 就地改写会改掉用户的原始文件(§C-10 点名的技术难点)。
		if IsCredentialBearingFile(f.Rel) {
			raw, rerr := os.ReadFile(f.srcPath())
			if rerr == nil && len(raw) > 0 {
				redacted, changed, outNotes := RedactCredentialsInText(f.Rel, raw, notes)
				if changed {
					if werr := os.WriteFile(dst, redacted, 0o644); werr != nil {
						cleanup()
						return pkg, outNotes, fmt.Errorf("staging redacted write failed: %s", f.Rel)
					}
					stagedSizes[name] = int64(len(redacted))
					notes = outNotes
					continue
				}
			}
		}
		// 硬链接优先(大目录零拷贝),失败(跨卷/权限/非同一文件系统)回退整份复制
		// —— 与桌面端 create_hard_link → copyPath 同语义。
		if err := os.Link(f.srcPath(), dst); err != nil {
			if err := copyFile(f.srcPath(), dst); err != nil {
				cleanup()
				return pkg, notes, fmt.Errorf("staging copy failed: %s", f.Rel)
			}
		}
		if st, serr := os.Stat(dst); serr == nil {
			stagedSizes[name] = st.Size()
		} else {
			stagedSizes[name] = f.Size
		}
	}

	// 包内清单:写**包里真实大小**(被剥离/投影改写过的大小与磁盘不同)。
	manifestText := ""
	var extra []ExtraEntry
	if opts.ServerName != "" {
		entries := make([]ManifestEntry, 0, len(part.Files))
		for _, f := range part.Files {
			size := f.Size
			if v, ok := stagedSizes[f.ArchiveName()]; ok {
				size = v
			}
			entries = append(entries, ManifestEntry{Path: f.ArchiveName(), Size: size, Tree: f.Tree})
		}
		if part.Index == 1 && opts.CloudInitJSON != "" {
			if _, err := ParseCloudInit([]byte(opts.CloudInitJSON)); err != nil {
				cleanup()
				return pkg, notes, err
			}
			entries = append(entries, ManifestEntry{Path: CloudInitEntryName, Size: int64(len(opts.CloudInitJSON)), Tree: TreeServer})
			extra = append(extra, ExtraEntry{Name: CloudInitEntryName, Data: []byte(opts.CloudInitJSON)})
		}
		text, merr := BuildManifestJSON(ManifestInput{
			ServerName:    opts.ServerName,
			ServerID:      opts.ServerID,
			Content:       opts.Content,
			Effective:     stats.EffectiveSelection,
			Source:        opts.Source,
			UserIncludes:  opts.UserIncludes,
			PartIndex:     part.Index,
			PartCount:     plan.PartCount,
			ExcludedCount: plan.ExcludedCount,
			Entries:       entries,
		})
		if merr != nil {
			cleanup()
			return pkg, notes, merr
		}
		if audit := AuditManifestForSecrets(text); !audit.OK {
			cleanup()
			detail := "(未知)"
			if len(audit.Violations) > 0 {
				detail = audit.Violations[0]
			}
			return pkg, notes, fmt.Errorf("%s%s", ErrManifestSecretsPrefix, detail)
		}
		manifestText = text
		extra = append(extra, ExtraEntry{Name: ManifestEntryName, Data: []byte(text)})
	}

	zipPath := filepath.Join(tempRoot, PartZipName(part.Index, epochMs))
	if err := WriteZip(layout.Payload, zipPath, extra); err != nil {
		cleanup()
		_ = os.Remove(zipPath)
		return pkg, notes, fmt.Errorf("zip failed (part %d): %w", part.Index, err)
	}
	digests, derr := FileDigests(zipPath)
	if derr != nil || digests.SHA256 == "" {
		cleanup()
		_ = os.Remove(zipPath)
		return pkg, notes, fmt.Errorf("sha256 failed (part %d)", part.Index)
	}

	// ---- fail-closed 闸门:打包后、上传前 ----
	hits, gerr := AssertNoCredentialsInPackage(zipPath)
	if len(hits) > 0 {
		cleanup()
		_ = os.Remove(zipPath) // 命中即删包;一个上传请求都不发
		msg := CredentialBlockedMessage(hits)
		if gerr != nil && !HasReadableCredentialHits(hits) {
			msg += "(" + gerr.Error() + ")"
		}
		return pkg, notes, &CredentialBlockedError{Hits: hits, Message: msg}
	}

	pkg = PartPackage{
		Index:        part.Index,
		ZipPath:      zipPath,
		SizeBytes:    digests.Size,
		SHA256:       digests.SHA256,
		MD5:          digests.MD5,
		ManifestText: manifestText,
		Files:        len(part.Files),
		RawBytes:     part.RawBytes,
	}
	cleanup()
	return pkg, notes, nil
}

// PackOnePart 只打**一卷**(续传路径:桌面端 drivePartsUpload"缺的卷才打包",
// 峰值 = S + 一个卷 zip)。
//
// ⚠ 与首次声明逐字节对齐的前提是 opts 里的**清单输入**必须来自续传元数据
// (ServerName / ServerID / Source / UserIncludes / Content / Selection =
// meta.manifest.effective)—— 少任何一项,重打包出来的卷就会比首次声明少/多一份清单,
// 续传自检直接判 part_declared_size_changed。调用方见 upload.go 的 selectionFromV3Meta。
//
// 凭据闸门照旧在**打包后、上传前**跑(与 Pack 共用 packPart 的同一份实现)。
func PackOnePart(opts PackOptions, plan *BackupPlan, part PlannedPart) (*PartPackage, error) {
	if plan == nil {
		return nil, errors.New("计划为空")
	}
	epochMs := opts.EpochMs
	if epochMs == 0 {
		epochMs = NowMs()
	}
	pid := opts.PID
	if pid == 0 {
		pid = os.Getpid()
	}
	tempRoot := opts.TempRootOverride
	if tempRoot == "" {
		tempRoot = CloudBackupTempDir(opts.DataDir)
	}
	if err := os.MkdirAll(tempRoot, 0o755); err != nil {
		return nil, err
	}
	// packPart 只用到 stats.EffectiveSelection(清单的 selection 段)⇒ 用最小骨架即可;
	// 选择来自续传元数据里的那一份"本次生效的选择"。
	stats := &CollectStats{EffectiveSelection: opts.Selection}
	pkg, _, err := packPart(opts, stats, plan, part, tempRoot, epochMs, pid)
	if err != nil {
		return nil, err
	}
	return &pkg, nil
}

// srcPath 是条目的磁盘路径(srcRoot + "/" + rel)。
func (e PlanEntry) srcPath() string {
	if e.Rel == "" {
		return e.SrcRoot
	}
	return filepath.Join(e.SrcRoot, filepath.FromSlash(e.Rel))
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	buf := make([]byte, 256*1024)
	if _, err := io.CopyBuffer(out, in, buf); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// RedactNotesLine 把剥离记录拼成一行日志(不含凭据原文)。
func RedactNotesLine(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	return strings.Join(notes, "; ")
}

// projectConfigBodyForBackup 把每服务器配置原文按白名单投影。
//
// 返回 (text, changed, note):
//   - changed=true ⇒ text 是投影后的 JSON(dump(2)、键序确定),调用方**必须**写新文件;
//   - changed=false + note 非空 ⇒ 读不出来/不是对象,**原样进包**并响亮记一行
//     (与桌面端同一条:不因它坏掉而拒绝整个备份);
//   - changed=false + note 空 ⇒ 没变化(理论上不会发生:投影会把注释性的键都去掉)。
func projectConfigBodyForBackup(raw []byte, table ConfigKeyTable) (string, bool, string) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return string(raw), false, PerServerConfigFileName + ":读不出来(" + err.Error() +
			"),原样进包(未做白名单投影)"
	}
	p := ProjectConfigForBackup(obj, table)
	text, err := marshalDeterministicJSON(p.Projected)
	if err != nil {
		return string(raw), false, PerServerConfigFileName + ":投影后序列化失败(" + err.Error() + "),原样进包"
	}
	note := PerServerConfigFileName + ":白名单投影 进包 " + strconv.Itoa(len(p.BackedUpKeys)) +
		" 键 / 挡下 " + strconv.Itoa(len(p.DroppedKeys)) + " 键"
	if len(p.DroppedReasons) > 0 {
		note += "(" + strings.Join(p.DroppedReasons, ";") + ")"
	}
	if len(p.SecretKeys) > 0 {
		note += ";⚠ 凭据形状的键已挡下:" + strings.Join(p.SecretKeys, ",")
	}
	return text, true, note
}

// marshalDeterministicJSON 是"确定性 JSON 文本"的唯一实现:
// 2 空格缩进、**不转义** < > &(中文与配置值原样输出)、map 键由 encoding/json 排序。
func marshalDeterministicJSON(v any) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
