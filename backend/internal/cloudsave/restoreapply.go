package cloudsave

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 恢复流程的**执行层**:解压合并(只覆盖、从不删除)、显式登记、三层配置落地、
// 出恢复记录、启动前置校验。
//
// 本文件里的函数**只碰文件系统**,不做任何网络(网络在 download.go 与调用点的
// account 域元数据读取里)。九阶段状态机的推进全部走 EnterRestoreStep。

// ---------------------------------------------------------------------------
// zip 读取助手
// ---------------------------------------------------------------------------

// ReadZipEntryText 读一个 zip 条目的文本(找不到/不是文件 ⇒ error)。
func ReadZipEntryText(zipPath, entryName string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if f.Name != entryName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer func() { _ = rc.Close() }()
		// 清单很小(几 MB 上限足够);超上限 ⇒ 报错,不静默截断。
		const textLimit = 16 << 20
		buf, err := io.ReadAll(io.LimitReader(rc, textLimit+1))
		if err != nil {
			return "", err
		}
		if len(buf) > textLimit {
			return "", fmt.Errorf("zip 文本条目过大")
		}
		return string(buf), nil
	}
	return "", fmt.Errorf("zip 里没有条目 %s", entryName)
}

// ReadZipManifest 读一卷的包内清单(**必须**是 zip 根级的 CCGSLBackupManifest.json)。
func ReadZipManifest(zipPath string) (*BackupManifest, string) {
	text, err := ReadZipEntryText(zipPath, ManifestEntryName)
	if err != nil {
		return nil, "包内清单读不出来:" + err.Error()
	}
	m, perr := ParseManifest(text)
	if perr != nil {
		return nil, perr.Error()
	}
	return m, ""
}

// ZipEntrySizes 读一个 zip 里**文件条目**的未压缩大小(目录条目不带,清单自己不带)。
func ZipEntrySizes(zipPath string) (map[string]int64, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	out := map[string]int64{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if f.Name == ManifestEntryName {
			continue
		}
		out[f.Name] = int64(f.UncompressedSize64)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 合并落地(只覆盖同名,**从不删除**)
// ---------------------------------------------------------------------------

// PackagedConfigBody 是包内那份"每服务器配置本体"(不整份覆盖 ⇒ 交给三层合并)。
type PackagedConfigBody struct {
	ZipPath   string
	EntryName string
	// Landing 是落点判定(Area == AreaPerServerConfigDir)。
	Landing RestoreLandingPlan
	// Text 是包内原文(读不出来 ⇒ 空 + Err 非空)。
	Text string
	Err  string
}

// MergeStats 是合并落地的统计(可见记录与判据共用)。
type MergeStats struct {
	// Written 是落盘的文件相对路径(带落点前缀,便于人读)。
	Written []string
	// Overwrote 是**覆盖**了既有同名文件的那些(= 同名覆盖)。
	Overwrote []string
	// DirsCreated 是新建的目录数。
	DirsCreated int
	// Skipped 是被拒绝落地的条目(原因串;**响亮**)。
	Skipped []string
	// LocalOnlyKept 是目标目录里已有、包里没有的**未被删除**的条目数
	// (合并语义的直接证据)。
	LocalOnlyKept int
	// Bytes 是写出的字节数。
	Bytes int64
	// ConfigBodies 是分离出来的每服配置本体(阶段 7 处理)。
	ConfigBodies []PackagedConfigBody
}

// MergeVolumes 把多卷 zip **合并**进目标目录。
//
// 合并语义(桌面端 mergeUnpackedDir / mergeTree 逐条一致):
//   - 只"建目录 + 覆盖写文件";
//   - **从不删除**目标目录里已有的东西(所以本地特有的文件原样留着);
//   - 落点由 PlanRestoreLanding 判定(单卷带前缀 / 多卷只有末段 —— 两种形状都吃);
//   - 每服配置本体**不整份覆盖**,只登记进 ConfigBodies 交给三层合并(阶段 7)。
//
// ctx 取消 ⇒ 立刻返回(调用方据此判定"落了一半";已落地的文件不回滚)。
func MergeVolumes(ctx context.Context, zips []string, serverDir, perServerConfigDir, coreFileName string,
	progress func(written int64, current string)) (MergeStats, error) {
	return mergeVolumes(ctx, zips, serverDir, perServerConfigDir, progress, false)
}

func mergeVolumes(ctx context.Context, zips []string, serverDir, perServerConfigDir string,
	progress func(written int64, current string), preserveAgreement bool) (MergeStats, error) {

	var st MergeStats
	if len(zips) == 0 {
		return st, fmt.Errorf("没有可解压的分卷")
	}
	serverRoot, err := filepath.Abs(serverDir)
	if err != nil {
		return st, err
	}
	cfgRoot, err := filepath.Abs(perServerConfigDir)
	if err != nil {
		return st, err
	}
	for _, zipPath := range zips {
		zr, err := zip.OpenReader(zipPath)
		if err != nil {
			return st, fmt.Errorf("打开分卷失败 %s: %w", filepath.Base(zipPath), err)
		}
		err = func() error {
			defer func() { _ = zr.Close() }()
			// 条目顺序稳定(同一份包两次恢复写出同样的顺序;目录条目先建)。
			files := append([]*zip.File(nil), zr.File...)
			sort.SliceStable(files, func(i, j int) bool {
				di, dj := files[i].FileInfo().IsDir(), files[j].FileInfo().IsDir()
				if di != dj {
					return di // 目录条目排在文件前面
				}
				return files[i].Name < files[j].Name
			})
			for _, f := range files {
				if err := ctx.Err(); err != nil {
					return err
				}
				rel := NormalizeZipRelPath(f.Name)
				if rel == "" {
					continue
				}
				if rel == ManifestEntryName || IsCloudInitEntry(rel) {
					st.Skipped = append(st.Skipped, rel+"(包内清单:zip 根级保留条目,不是负载)")
					continue
				}
				isDirEntry := f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/")
				if isDirEntry && rel == restoreLandingServerConfigRoot {
					// `serverconfig/` 是**每服配置树的父目录**(单卷打包路径会带出这条目录条目):
					// 它自己不是负载 —— 配置本体按**目标名**映射到 serverconfig/<目标名>/,
					// 绝不能把 `serverconfig/` 这层建进用户服务器目录(CCGSL 的零写入区)。
					st.Skipped = append(st.Skipped,
						rel+"(每服配置树的父目录,不落地:配置本体按目标名映射)")
					continue
				}
				plan := PlanRestoreLanding(rel)
				if preserveAgreement && plan.Area == AreaServerDir && strings.EqualFold(plan.Rel, "eula.txt") {
					st.Skipped = append(st.Skipped, rel+"(保留本机的许可状态)")
					continue
				}
				if reject, why := IsRestoreFileRejected(plan, rel); reject {
					st.Skipped = append(st.Skipped, rel+"("+why+")")
					continue
				}
				if plan.PerServerConfigBody {
					// 每服配置本体:绝不整份覆盖 ⇒ 只登记,阶段 7 走三层合并。
					body := PackagedConfigBody{ZipPath: zipPath, EntryName: f.Name, Landing: plan}
					text, rerr := ReadZipEntryText(zipPath, f.Name)
					if rerr != nil {
						body.Err = rerr.Error()
					} else {
						body.Text = text
					}
					st.ConfigBodies = append(st.ConfigBodies, body)
					continue
				}
				rootDir := serverRoot
				if plan.Area == AreaPerServerConfigDir {
					rootDir = cfgRoot
				}
				if rel != "" && !analyzePath(rel).safe {
					return fmt.Errorf("落点越界(拒绝写入)")
				}
				if isDirEntry {
					created, err := makeRestoreDirectory(rootDir, plan.Rel)
					if err != nil {
						// A later member of this directory will report the
						// conflict in the ordinary deterministic file order.
						if errors.Is(err, errRestoreDirectoryConflict) {
							continue
						}
						return fmt.Errorf("建目录失败 %s: %w", rel, err)
					}
					if created {
						st.DirsCreated++
					}
					continue
				}
				if !f.Mode().IsRegular() {
					return fmt.Errorf("拒绝恢复非普通文件 %s", rel)
				}
				rc, err := f.Open()
				if err != nil {
					return err
				}
				n, existed, werr := writeRestoreFile(ctx, rootDir, plan.Rel, rc)
				_ = rc.Close()
				if werr != nil {
					return fmt.Errorf("写文件失败 %s: %w", rel, werr)
				}
				if existed {
					st.Overwrote = append(st.Overwrote, rel)
				}
				st.Bytes += n
				st.Written = append(st.Written, rel)
				if progress != nil {
					progress(st.Bytes, rel)
				}
			}
			return nil
		}()
		if err != nil {
			sort.Strings(st.Written)
			sort.Strings(st.Overwrote)
			sort.Strings(st.Skipped)
			return st, err
		}
	}
	sort.Strings(st.Written)
	sort.Strings(st.Overwrote)
	sort.Strings(st.Skipped)
	return st, nil
}

// guardLanding 是 zip-slip / 越界闸:落点必须在两棵树之一底下。
func openRestoreRoot(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("恢复根目录不是普通目录")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	anchored, err := root.Stat(".")
	if err != nil || !os.SameFile(st, anchored) {
		_ = root.Close()
		return nil, fmt.Errorf("恢复根目录已变化")
	}
	return root, nil
}

func restoreMkdirAll(root *os.Root, rel string) (bool, error) {
	if rel == "" || rel == "." {
		return false, nil
	}
	if !filepath.IsLocal(filepath.FromSlash(rel)) || !analyzePath(rel).safe {
		return false, fmt.Errorf("落点越界(拒绝写入)")
	}
	dir := ""
	created := false
	for _, part := range strings.Split(rel, "/") {
		dir = filepath.Join(dir, part)
		err := root.Mkdir(dir, 0o755)
		if err != nil {
			st, lerr := root.Lstat(dir)
			if os.IsExist(err) && lerr == nil && st.Mode().IsRegular() {
				return false, fmt.Errorf("%w: %s", errRestoreDirectoryConflict, rel)
			}
			if !os.IsExist(err) || lerr != nil || !st.IsDir() {
				return false, fmt.Errorf("落点冲突: %s 不是普通目录: %w", rel, err)
			}
		} else {
			created = true
		}
	}
	return created, nil
}

var errRestoreDirectoryConflict = errors.New("落点冲突: 目录名被文件占用")

func makeRestoreDirectory(dir, rel string) (bool, error) {
	root, err := openRestoreRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	return restoreMkdirAll(root, rel)
}

// WriteRestoreFile publishes one complete file, without following the final
// entry or truncating an existing file when copying or validation fails.
func writeRestoreFile(ctx context.Context, dir, rel string, input io.Reader) (int64, bool, error) {
	if !analyzePath(rel).safe || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return 0, false, fmt.Errorf("落点越界(拒绝写入)")
	}
	root, err := openRestoreRoot(dir)
	if err != nil {
		return 0, false, err
	}
	defer root.Close()
	parentRel := filepath.Dir(filepath.FromSlash(rel))
	if _, err := restoreMkdirAll(root, filepath.ToSlash(parentRel)); err != nil {
		return 0, false, err
	}
	parent, err := root.OpenRoot(parentRel)
	if err != nil {
		return 0, false, err
	}
	defer parent.Close()
	target := filepath.Base(filepath.FromSlash(rel))
	existing, err := parent.Lstat(target)
	existed := err == nil
	if existed && !existing.Mode().IsRegular() {
		return 0, false, fmt.Errorf("落点冲突:%s 在目标里不是普通文件", rel)
	}
	if err != nil && !os.IsNotExist(err) {
		return 0, false, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return 0, false, err
	}
	tmp := fmt.Sprintf(".ccgsl-cloud-%x", nonce)
	out, err := parent.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return 0, false, err
	}
	defer parent.Remove(tmp)
	n, err := io.Copy(out, restoreContextReader{ctx: ctx, reader: input})
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, existed, err
	}
	if err := ctx.Err(); err != nil {
		return n, existed, err
	}
	return n, existed, renameRestoreFile(parent, tmp, target)
}

func WritePreparedCloudFile(ctx context.Context, dir, rel string, input io.Reader) error {
	_, _, err := writeRestoreFile(ctx, dir, rel, input)
	return err
}

type restoreContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r restoreContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// ---------------------------------------------------------------------------
// 面板侧能力的窄接口(由 internal/api 适配 *server.Manager)
// ---------------------------------------------------------------------------

// RestoreServerControl 是恢复流程需要的**面板侧**能力。
//
// 全部用 map[string]any(面板每服配置的 JSON 键)传递,**不**依赖 server 包的具体类型
// ⇒ 数据面与面板实现解耦,自测里可以用一个内存假实现。
type RestoreServerControl interface {
	// ValidateName 是面板的服务器名校验(恢复为新服务器时必须过它)。
	ValidateName(name string) error
	// Exists 目标是否已登记(在服务器列表里)。
	Exists(name string) bool
	// Dir 目标服务器目录(外部目录导入的返回它自己的目录)。
	Dir(name string) string
	// ConfigDir 目标的每服配置目录(<data>/serverconfig/<name>)。
	ConfigDir(name string) string
	// ConfigExists 每服配置留档在不在。
	ConfigExists(name string) bool
	// OnlyGlobalConfig 面板是不是"只保存全局服务器配置"(开了就不写每服留档)。
	OnlyGlobalConfig() bool
	// Create **新建并显式登记**(建目录 + 写全局列表 + 写每服留档);成功 = nil。
	Create(name string, rec map[string]any) error
	// LocalConfig 读本机这台服务器**已有的**每服配置(键 → 值);不存在 ⇒ nil。
	LocalConfig(name string) map[string]any
	// ApplySettings 把三层配置落地(改记录 + 更新留档)。
	ApplySettings(name string, patch map[string]any) error
	// Running 是否运行中。
	Running(name string) bool
	// Start 启动(与面板「启动」按钮同源;返回的 error 文本就是启动前置校验的原因)。
	Start(name string) error
	// Preflight 只做启动前置校验、**不启动**(与 Start 同源)。
	Preflight(name string) error
}

// ---------------------------------------------------------------------------
// 请求 / 结果
// ---------------------------------------------------------------------------

// RestoreDeps 是恢复流程的外部依赖(网络与面板)。
type RestoreDeps struct {
	// MetadataBase 是**账号域**基址(只用于文档化归属;元数据读取走 coreyun.Client)。
	MetadataBase string
	// Client 是账号域的 JSON 客户端(读备份详情:`GET /api/v1/backups/{id}`)。
	Client MetadataReader
	// TransferBase 是**传输域**基址(字节读只走它)。
	TransferBase string
	// Token 只在同一进程内传递(**绝不**写日志/响应)。
	Token string
	// Server 是面板侧能力。
	Server RestoreServerControl
	// ReserveTarget excludes competing writes and starts through merge and
	// configuration. The callback may update settings under its own lease.
	ReserveTarget         func(name string) (dir string, apply func(map[string]any) error, release func(), err error)
	TargetIdentity        func(name string) (string, error)
	CheckRecipe           func(recipe CloudInit) error
	CheckEnvironment      func(name string, recipe CloudInit) error
	PrepareEnvironment    func(ctx context.Context, name, dir, backupID string, recipe CloudInit, apply func(map[string]any) error) error
	InvalidateEnvironment func(name string) error
}

// MetadataReader 是账号域元数据读取的窄接口(由 api 层用 coreyun.Client 适配:
// `GET /api/v1/backups/{id}` 是 **account 域**的读,写在调用点)。
type MetadataReader func(ctx context.Context, token, id string) (BackupDetail, int, string)

// BackupDetail 是恢复流程需要的详情视图(大小 / sha / 卷清单 / 状态)。
type BackupDetail struct {
	ID        string
	State     string
	SizeBytes int64
	SHA256    string
	Parts     []BackupPartRef
}

// RestoreOptions 是一次恢复的输入。
type RestoreOptions struct {
	// ID 是备份 id(必须过 cloudSafeID 白名单)。
	ID string
	// TargetName 是目标服务器名。
	TargetName string
	// TargetIsNew 表示"恢复为新服务器"(否则恢复进已有服务器)。
	TargetIsNew bool
	// NewServerRecord 是新建时的记录起点(面板默认值;三层计划会覆盖它)。
	NewServerRecord map[string]any
	// StartAfterRestore = 阶段 9 校验通过后**启动**服务器(默认 false:只做校验并报告)。
	StartAfterRestore bool
	// EnvironmentChoice enables explicit smart/manual selection after package
	// verification. Legacy callers retain their existing restore semantics.
	EnvironmentChoice bool
	// PreserveAgreement prevents imported files from granting local consent.
	PreserveAgreement bool
	// SafeSettingsOnly restricts HTTP restores to declarative settings even
	// when an older client doesn't send the new environment-choice flag.
	SafeSettingsOnly bool

	// DataDir 是面板数据根(临时分卷落在它下面)。
	DataDir string
	// TempRoot 覆盖恢复临时目录(自测注入)。
	TempRoot string
	// CoreFileName 是核心文件名(缺核心文件判定与启动前置校验用;空 = server.jar)。
	CoreFileName string
	// ConfigTable 是每服配置的键白名单(面板提供)。
	ConfigTable ConfigKeyTable
	// LocalFacts 是本机既有事实(三层配置用;Server* / TargetName 由流程补齐)。
	LocalFacts ConfigLocalFacts

	// HTTPClient / Sleep / Now / MaxAttempts / RetryAfterCap 透传给下载状态机。
	HTTPClient    *http.Client
	Sleep         func(ctx context.Context, d time.Duration) error
	Now           func() time.Time
	MaxAttempts   int
	RetryAfterCap time.Duration
}

// RestoreProgress 是一次阶段推进的进度上报(UI 的 taskBus 读它)。
type RestoreProgress struct {
	Step    RestoreStep `json:"step"`
	Label   string      `json:"label"`
	Detail  string      `json:"detail,omitempty"`
	Percent int         `json:"percent"`
	// AwaitingConfirmation = 停在阶段 4 等用户确认(此时 Preview 非空)。
	AwaitingConfirmation bool            `json:"awaiting_confirmation,omitempty"`
	Preview              *RestorePreview `json:"preview,omitempty"`
}

// RestorePreview 是阶段 4 展示"将要恢复什么"的内容(确认页).
type RestorePreview struct {
	SmartAvailable bool   `json:"smart_available"`
	SmartReason    string `json:"smart_reason,omitempty"`
	BackupID       string `json:"backup_id"`
	TargetName     string `json:"target_name"`
	TargetIsNew    bool   `json:"target_is_new"`
	Parts          int    `json:"parts"`
	Entries        int64  `json:"entries"`
	EntriesBytes   int64  `json:"entries_bytes"`
	ServerName     string `json:"server_name"` // 包内记录的名字
	ServerIDKnown  bool   `json:"server_id_known"`

	Verification   RestorePackageVerification `json:"verification"`
	Classification RestoreFileClassification  `json:"classification"`

	// 两段**逐字**的用户可见原文(UI 直接显示,不许改写)。
	OverwriteWarning string `json:"overwrite_warning"`
	VisibilityNotice string `json:"visibility_notice"`

	ConfigPlan      ConfigRestorePlan   `json:"config_plan"`
	CoreFileHandoff CoreGameFileHandoff `json:"core_file_handoff"`
	Checklist       []string            `json:"checklist"`
	AuditLines      []string            `json:"audit_lines"`
	RejectedKeys    []string            `json:"rejected_keys"`
	// 预览里**故意没有** Report:三段可见记录要等阶段 8(落地/合并/配置写入都有终态了)
	// 才生成得出来,而预览是阶段 4 的快照 —— 这一时点没有可报的记录。
	// 记录的唯一出口是 RestoreRunResult.Report(restoreflow.go 阶段 8),
	// 由 GET /api/cloudsave/restore/status 的顶层 `report` / `record_lines` 回显。
	// (2026-09 清理:这里原有一个从未被赋值的 `Report string` 死字段,已删除。)
	// CancellableBoundaries 是"哪些阶段边界可取消"(口径单一来源)。
	CancellableBoundaries []string `json:"cancellable_boundaries"`
}

// ConfirmDecision 是用户在阶段 4 的确认结果(可取消 + 逐项改写)。
type ConfirmDecision struct {
	// OK=false ⇒ 取消(阶段 6 之前 ⇒ 目标目录零改动)。
	OK   bool   `json:"ok"`
	Mode string `json:"mode,omitempty"`
	// Decisions 是启动前清单上逐项确认/改写的值(键路径 → 值文本);
	// 空串 = 用户明确选择"保持默认"(不写)。
	Decisions map[string]string `json:"decisions,omitempty"`
}

// PreStartResult 是阶段 9 的结果。
type PreStartResult struct {
	OK      bool   `json:"ok"`
	Started bool   `json:"started"`
	Reason  string `json:"reason,omitempty"`
	// CoreFileHandoffNeeded 表示缺核心文件 ⇒ 交给既有安装/修复流程(用户显式触发)。
	CoreFileHandoffNeeded bool `json:"core_file_handoff_needed"`
}

// RestoreRunResult 是一次恢复运行的汇总。
type RestoreRunResult struct {
	OK               bool   `json:"ok"`
	EnvironmentMode  string `json:"environment_mode,omitempty"`
	EnvironmentReady bool   `json:"environment_ready"`
	Cancelled        bool   `json:"cancelled"`
	// ErrCancelledBeforeApply 表示"取消发生在落地文件之前 ⇒ 目标目录零改动"。
	ErrCancelledBeforeApply bool `json:"cancelled_before_apply"`
	// ZeroChanges 表示**目标目录一个字节都没动**(判据与 UI 共用这一条)。
	ZeroChanges bool        `json:"zero_changes"`
	Step        RestoreStep `json:"step"`
	StepLabel   string      `json:"step_label"`

	State      RestoreRunState `json:"state"`
	TargetName string          `json:"target_name,omitempty"`
	Parts      int             `json:"parts,omitempty"`

	Verification   RestorePackageVerification `json:"verification"`
	Classification RestoreFileClassification  `json:"classification"`
	ConfigPlan     *ConfigRestorePlan         `json:"config_plan,omitempty"`
	ConfigWrites   ConfigWrites               `json:"config_writes"`
	Merge          MergeStats                 `json:"merge"`
	Preview        *RestorePreview            `json:"preview,omitempty"`

	// Report 是"三段可见记录"(§B10.3)。
	Report string `json:"report,omitempty"`
	// RecordLines 是恢复记录里逐条的行(便于前端直接渲染)。
	RecordLines []string `json:"record_lines,omitempty"`

	PreStart PreStartResult `json:"prestart"`

	// Problems 是所有响亮的问题(不许静默)。
	Problems []string `json:"problems,omitempty"`
	Error    string   `json:"error,omitempty"`
}
