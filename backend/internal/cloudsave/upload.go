package cloudsave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

// 上传流水线(单卷 + 多分卷)。
//
// 权威:侦察报告 B2 §4/§6 与桌面端
//
//	core/CCGSLCloudUpload.cpp:1670-2060   ← 单卷(N==1)整条路径 + v2 meta
//	core/CCGSLCloudUpload.cpp:2100-2500   ← 多分卷 beginPartsUpload / uploadOnePart
//	core/CCGSLCloudBackupParts.cpp:318-520 ← 逐卷驱动(drivePartsUpload)+ 首次声明不变式
//
// 不可动摇的几条(这轮验收逐条钉住):
//  1. **域归属写在调用点**:元数据(清单/详情/改名/删除)→ A 域;字节(init/PUT content/complete/
//     parts/**)→ T 域。读续传水位走 A 域(最容易写反的一处)。
//  2. **凭据闸门在所有上传请求之前**:打包后、任何上传请求之前做 fail-closed 扫描;
//     命中 ⇒ 删包 + **一条上传请求都不发**(见下面的"峰值纪律"注释)。
//  3. **片号从 1 起**:第 n 片 = [(n-1)·sliceSize, min(n·sliceSize, total))。
//  4. **Content-Range 里 `bytes` 后是空格**;`X-Chunk-Sha256` 必须是该片字节的小写 hex。
//  5. **取消 = 保留分片元数据**(下一次续传要能接上),文案固定"用户取消"。

// 请求超时(桌面端 core/CCGSLHttpDownload.h:33,35)。
const (
	// JSONRequestTimeout 是小 JSON 请求(auth/me/list/rename/detail/init/complete)的预算。
	JSONRequestTimeout = 30 * time.Second
	// ChunkSendTimeout 是单个分片 PUT 的预算(桌面端 kChunkSendTimeoutMs = 300s)。
	// coreyun.PutChunk / PutPartChunk 内部已按它设超时,这里只用于注释与自证。
	ChunkSendTimeout = 300 * time.Second
)

// 片大小(桌面端 core/CCGSLCloudUpload.h:86-91;服务端回执是权威值)。
const (
	// SliceBytesDefault 是服务端没给 sliceSize 时的兜底(8 MiB)。
	SliceBytesDefault = int64(8) << 20
	// SliceBytesMin / SliceBytesMax 与桌面端同名常量同值(core/CCGSLCloudUpload.h:87-88
	// 的 kMinChunkBytes / kMaxChunkBytes),但**桌面端从未使用它们**:
	// `core/CCGSLCloudUpload.cpp:135-149 resolveSliceBytes` 只做「<=0 ⇒ 8 MiB、
	// > 硬上限 ⇒ 报错、其余**原样使用**」。Linux 端口按"桌面端源码优先"照抄这条口径
	// ⇒ 这两个常量只作为**文档值**保留,不参与判定(超硬上限才是唯一的界)。
	// 侦察文档 B1 §4.3 / §11.1 曾把"下界 64 KiB / 上界 64 MiB"写成客户端强制的界;
	// 该文档已按桌面端实现更正为"逐字照用 + 两条边界"(2026-09 同步)。
	SliceBytesMin = int64(64) << 10
	SliceBytesMax = int64(64) << 20
	// SliceBytesHardLimit 是硬上限:超过 ⇒ 可执行错误,**不静默回退**。
	SliceBytesHardLimit = int64(256) << 20
)

// 重试政策(桌面端 kChunkRetries / kRetryBackoff* / kRetryJitterPercent / kRetryAfterSleepCapSec;
// B2 §6.4)。⚠ coreyun 只导出了**单卷路径**的带重试入口(PutChunkWithRetry),分卷路径没有,
// 而"两条路径各写一套退避"正是桌面端第 16 次构建复盘过的漂移源 ⇒ 本包用**一个**循环同时
// 服务两条路径,并复用 coreyun 导出的判定(PutSucceeded)与响应字段(RetryAfterSec/ErrorCode)。
const (
	// ChunkRetries 是每片最多尝试次数。
	ChunkRetries = 3
	// RetryBackoffBase 是指数退避起点。
	RetryBackoffBase = time.Second
	// RetryBackoffMax 是退避上限。
	RetryBackoffMax = 8 * time.Second
	// RetryJitterPercent 是抖动百分比。
	RetryJitterPercent = 25
	// RetryAfterSleepCapSec 是"服务端让我们等多久"的上限(超过就不睡,交给用户文案)。
	RetryAfterSleepCapSec = 20
)

// 固定文案(桌面端逐字)。
const (
	// ErrUserCancelled 是用户取消的固定文案(B1 §5.1 / B2 §6.4)。
	ErrUserCancelled = "用户取消"
	// ErrUploadBusy 是"同一服务器已有上传在跑"的 UI 原文(B1 §5.1)。
	ErrUploadBusy = "已有云存档任务在执行,请等它结束。"
	// ErrNotLoggedIn 是缺 token 时的短路文案(桌面端 resolvedToken 为空时的串)。
	ErrNotLoggedIn = "not logged in"
	// ErrResumeDetailPrefix 是续传时读详情失败的前缀。
	ErrResumeDetailPrefix = "resume detail failed: "
	// ErrInitFailedPrefix 是初始化失败的前缀(只用于 `POST /api/v1/backups` 那一步,**T 域**)。
	ErrInitFailedPrefix = "init failed: "
	// ErrDetailFailedPrefix 是"整份 init 已经成功、随后读详情(GET /api/v1/backups/{id},**A 域**)
	// 失败"的前缀。**必须与 init 区分**:那一步已经成功(记录已在服务端建出来),
	// 报成 "init failed:" 会把用户引到错误的端点与错误的域上。
	ErrDetailFailedPrefix = "detail failed: "
)

// ServerLocks 是"同一服务器同一时刻只允许一个上传"的进程级闸门(B1 §5.1 / §8 并发/单实例)。
type ServerLocks struct {
	mu   sync.Mutex
	busy map[string]string // server → 持有者描述(诊断用)
}

// NewServerLocks 造一把键控锁。
func NewServerLocks() *ServerLocks { return &ServerLocks{busy: map[string]string{}} }

// TryAcquire 尝试占住某台服务器(非阻塞)。
func (l *ServerLocks) TryAcquire(server, holder string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy == nil {
		l.busy = map[string]string{}
	}
	if _, ok := l.busy[server]; ok {
		return false
	}
	l.busy[server] = holder
	return true
}

// Release 释放某台服务器。
func (l *ServerLocks) Release(server string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.busy, server)
	l.mu.Unlock()
}

// Busy 报告某台服务器是否正被占着(自测/状态接口用)。
func (l *ServerLocks) Busy(server string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.busy[server]
	return ok
}

// processLocks 是进程默认闸门:api 层每次请求造一个 Uploader 也照样互斥。
var processLocks = NewServerLocks()

// ProgressFunc 是进度回调(与桌面端 CloudProgress 同形:阶段 + 0..100 或 -1 + 详情串)。
// 详情串的字节格式:`bytes=<done>/<total>`,多分卷再追加 ` part=<i>/<N>`。
type ProgressFunc func(phase string, percent int, detail string)

// Uploader 是上传流水线(纯传输层:不知道 taskBus / HTTP 路由的存在)。
type Uploader struct {
	client *coreyun.Client
	// Locks 为 nil ⇒ 用进程默认闸门。
	Locks *ServerLocks
}

// NewUploader 造一个上传器。
func NewUploader(c *coreyun.Client) *Uploader { return &Uploader{client: c} }

// UploadConfig 是一次上传的全部输入。
type UploadConfig struct {
	Token       string
	DataDir     string
	ServerName  string
	DisplayName string
	ServerDir   string
	// ServerConfigDir 不存在会被静默跳过(桌面端同形)。
	ServerConfigDir string
	Selection       Selection
	// SelectionSource ∈ SourceBackupContent / SourceLegacyAutoSel / SourceContractDefaults。
	SelectionSource string
	ServerID        string
	UserIncludes    []string
	Content         map[string]any
	CloudInit       func(context.Context) (CloudInit, error)
	cloudInitJSON   string
	ConfigTreeMode  ConfigTreeMode
	// ConfigKeyTable 是每服务器配置的键白名单(面板提供;零值 = 不做投影,向后兼容)。
	ConfigKeyTable    ConfigKeyTable
	Limits            Limits
	LevelNameOverride string
	BypassFilter      bool
	KeepStaging       bool

	// ResumeID 非空 ⇒ 只跑这一个 id(必须有本地续传元数据;v2/v3 都可以)。
	ResumeID string

	// ---- 注入(自测 / 特殊环境;零值 = 生产默认)----
	TempRootOverride   string
	DiskFree           func(path string) (int64, bool)
	HardLinkProbe      func(samplePath, tempRoot string) bool
	Now                func() time.Time
	PID                int
	ProcessStartTimeMS int64
	// Sleep 可注入(自测把等待压成 0);nil ⇒ 可中断的真实等待。
	Sleep func(ctx context.Context, d time.Duration) error
	// MaxAttempts / RetryAfterCap 覆盖重试政策(自测用;0 = 契约默认)。
	MaxAttempts   int
	RetryAfterCap time.Duration
	// SliceSizeOverride 只在"根本没有服务端回执"的极端场景用(自测)。
	SliceSizeOverride int64
}

// UploadResult 是一次上传的结果。
type UploadResult struct {
	OK      bool
	Resumed bool
	// ID 是远端备份 id(**无论成败**,只要成功 init 过就有值;失败时续传要用它)。
	ID string
	// PartCount / PartsReady 是分卷数(单卷恒 1/1)。
	PartCount  int
	PartsReady int
	// SizeBytes 是整份计划大小;UploadedBytes 是已落地字节(服务端水位)。
	SizeBytes     int64
	UploadedBytes int64
	// ZipPaths 是本次用到的卷 zip(失败时仍留在磁盘上供续传;
	// 成功或"凭据闸门命中"时一定已删)。
	ZipPaths []string
	// Error 是失败原因串(空 = 成功)。
	Error string
	// CredentialBlocked=true ⇒ 凭据闸门命中:**一条上传请求都没发**,包已删。
	CredentialBlocked bool

	// ---- 内容校验结论(服务端回执里的 `shaVerified`)----
	//
	// SHAVerified=true ⇒ 服务端**真的**按它收到的字节重算过 sha256(逐卷 AND 到整份)
	// 并与我们的声明一致(server service.go:2191-2210,2226-2240)。
	//
	// SHAVerifySkipped=true ⇒ 服务端**明确回报** `shaVerified:false`:它的增量 sha256 校验器
	// 丢了(服务端重启过)且没开 `-verify`,于是**跳过**了内容校验(service.go:2191-2210 的
	// else 分支 + :2245-2252 的回捞兜底)。
	//
	// ⚠ 两者都可能是 false:**旧服务端不带这个键** ⇒ "不知道",不许当成"没校验"
	// (见 coreyun.CompleteReceipt.SHAVerifiedPresent)。
	//
	// 决策(为什么是**警告**而不是失败):字节确实是按声明传完的(每一片都过了服务端的
	// 逐片 sha256 校验、后端也逐片校验长度),跳过的是**最后一公里的端到端校验**;
	// 我们没有任何"内容不对"的证据。把它报成失败会让用户白重传整份,而把它报成
	// "已验证成功"又是欺骗 ⇒ 结果是成功 + 一条明确的未校验警告(UI 必须显示)。
	SHAVerified      bool
	SHAVerifySkipped bool
}

// Err 让调用方拿到一个 error(成功为 nil)。
func (r UploadResult) Err() error {
	if r.Error == "" {
		return nil
	}
	return errors.New(r.Error)
}

// VerifiedText 是"这次成功是否做过内容校验"的一句人话(UI 直接显示;空串 = 不必多说)。
//
// 只在服务端**明确跳过**校验时说话(那时必须提醒)。真的校验过、或老服务端根本没这个键
// (不知道)都返回空串 —— "不知道"不许被渲染成"未校验",成功本身也不必多嘴。
func (r UploadResult) VerifiedText() string {
	if r.SHAVerifySkipped {
		return "⚠ 服务端**跳过**了整份 sha256 校验(它重启过、增量校验器失效):" +
			"字节已按分片提交完成,但**未做内容级校验** —— 如需完全确认,请对这份存档重新上传一次。"
	}
	return ""
}

// applyWholeVerify 把整份 complete 的回执与"逐卷是否跳过校验"合并进结果。
//
// 服务端口径(server service.go:2226-2240):整份的 `shaVerified` = **每一卷都真的校验过**
// 的 AND。所以:整份回执说 false ⇒ 跳过;逐卷里有任何一卷说 false ⇒ 也跳过。
// 整份回执**没有**这个键(旧服务端)⇒ 只有逐卷的结论算数(逐卷也都没有 ⇒ 不表态)。
func applyWholeVerify(res *UploadResult, rec coreyun.CompleteReceipt, partSkipped bool) {
	if partSkipped {
		// 逐卷里有一卷被跳过 ⇒ 整份就是"未校验"(服务端口径 = 各卷 AND)。
		res.SHAVerified, res.SHAVerifySkipped = false, true
		return
	}
	if rec.SHAVerifiedPresent {
		res.SHAVerified = rec.SHAVerified
		res.SHAVerifySkipped = !rec.SHAVerified
		return
	}
	// 服务端没给这个键(旧服务端)⇒ **不表态**(两个都是 false = "不知道")。
	res.SHAVerified, res.SHAVerifySkipped = false, false
}

// Run 跑一次上传(或续传)。
func (u *Uploader) Run(ctx context.Context, cfg UploadConfig, progress ProgressFunc) UploadResult {
	res := UploadResult{}
	if u == nil || u.client == nil {
		res.Error = "云客户端未初始化"
		return res
	}
	if strings.TrimSpace(cfg.Token) == "" {
		res.Error = ErrNotLoggedIn
		return res
	}
	locks := u.Locks
	if locks == nil {
		locks = processLocks
	}
	holder := cfg.DisplayName
	if strings.TrimSpace(holder) == "" {
		holder = cfg.ResumeID
	}
	if !locks.TryAcquire(cfg.ServerName, holder) {
		res.Error = ErrUploadBusy
		return res
	}
	defer locks.Release(cfg.ServerName)

	if strings.TrimSpace(cfg.ResumeID) != "" {
		return u.runResume(ctx, cfg, progress)
	}
	return u.runFresh(ctx, cfg, progress)
}

// ---------------------------------------------------------------------------
// 新上传
// ---------------------------------------------------------------------------

func (u *Uploader) runFresh(ctx context.Context, cfg UploadConfig, progress ProgressFunc) UploadResult {
	res := UploadResult{}

	if cfg.CloudInit != nil {
		init, err := cfg.CloudInit(ctx)
		if err == nil && cfg.Selection.UploadMode == UploadSmart {
			err = init.SmartRuntimeError()
		}
		if err == nil {
			var data []byte
			data, err = BuildCloudInit(init)
			cfg.cloudInitJSON = string(data)
		}
		if err != nil {
			res.Error = err.Error()
			return res
		}
	}

	// ---- 能力探测(GET /health;**根路径**,无鉴权)----
	health := u.client.FetchHealth(ctx)
	// 429 `ratelimit_health`:这是**限流**(per-IP 桶),不是网络/版本问题 ⇒ 按服务端给的
	// Retry-After 重探**一次**,而不是把整单上传打断(共享出口 IP 下这很常见)。
	if !health.OK && health.RateLimited {
		if wait := u.healthRetryWait(cfg, health.RetryAfterSec); wait > 0 {
			sleep := cfg.Sleep
			if sleep == nil {
				sleep = sleepInterruptible
			}
			if err := sleep(ctx, wait); err == nil {
				health = u.client.FetchHealth(ctx)
			}
		}
	}
	caps := CapsFromHealth(health.OK, health.MaxFileBytes, health.PartBytes, health.MaxParts,
		health.MaxBackupBytes, health.PartsSupported, health.LowSpace)

	// ---- 配额(GET /api/v1/me;失败 ⇒ 未知,不据此拒绝)----
	me := u.client.FetchMe(ctx, cfg.Token)

	partBytes, maxParts, _, limitErr := ResolvePartLimits(caps)
	if limitErr != "" {
		// 预检 ① / ②(fail-closed):连收集都不做。
		// ⚠ 原因必须如实:限流 ≠ 网络不通 ≠ 版本不兼容(见 coreyun.HealthRateLimitText)。
		res.Error = Precheck(PrecheckInput{Caps: caps, TempRoot: u.tempRoot(cfg)}).Error
		if health.RateLimited && health.Error != "" {
			// 限流的**原因**必须单独说(它既不是网络故障也不是版本不兼容);
			// 其余失败保留 storage_caps_unavailable 那句 fail-closed 文案。
			res.Error = health.Error
		}
		return res
	}

	if err := ctx.Err(); err != nil {
		res.Error = ErrUserCancelled // 还没发任何请求
		return res
	}
	// ---- 收集 + 规划(预检要 S / 卷数)----
	stats, err := Collect(CollectOptions{
		ServerName: cfg.ServerName, ServerDir: cfg.ServerDir,
		ServerConfigDir: cfg.ServerConfigDir, Selection: cfg.Selection,
		BypassFilter: cfg.BypassFilter, Limits: cfg.Limits,
		ConfigTreeMode: cfg.ConfigTreeMode, LevelNameOverride: cfg.LevelNameOverride,
	})
	if err != nil {
		res.Error = err.Error()
		return res
	}
	plan := PlanParts(PlanFromEntries(stats.Entries), PlanOptions{
		PartBytes: partBytes, MaxParts: maxParts, ExcludedCount: stats.Excluded,
	})

	// ---- 预检(fail-closed:配额 / 服务端低水位 / 本地磁盘)----
	pre := Precheck(PrecheckInput{
		ServerName: cfg.ServerName, Plan: plan, Caps: caps,
		QuotaBytes: me.QuotaBytes, UsedBytes: me.UsedBytes,
		TempRoot: u.tempRoot(cfg), DiskFree: cfg.DiskFree, HardLinkProbe: cfg.HardLinkProbe,
	})
	if !pre.OK {
		res.Error = pre.Error
		return res
	}

	if err := ctx.Err(); err != nil {
		res.Error = ErrUserCancelled // 预检(纯本地)期间被取消:一个上传请求都没发
		return res
	}

	// ---- 打包 + **凭据闸门**(Pack 内部:打包后、上传前)----
	//
	// ⚠ 峰值纪律(与桌面端的差异,已记入交付报告):桌面端的多分卷路径先 beginPartsUpload
	// (POST /backups)再逐卷打包 + 闸门 ⇒ 闸门命中时**已经发过**一条 POST 与一条 DELETE
	// (core/CCGSLCloudBackupParts.cpp:279-300 的 abandonPartsUpload)。
	// 本端口要求"命中即一条上传请求都不发"⇒ 在这里把**全部卷**先打包并过闸门,
	// 之后才发 POST /backups。代价:峰值磁盘 = Σ 卷 zip(桌面端 = S + 一卷 zip)。
	packRes, perr := Pack(PackOptions{
		ServerName: cfg.ServerName, ServerDir: cfg.ServerDir,
		ServerConfigDir: cfg.ServerConfigDir, DataDir: cfg.DataDir,
		Selection: cfg.Selection, ServerID: cfg.ServerID, Source: cfg.SelectionSource,
		UserIncludes: cfg.UserIncludes, Content: cfg.Content, CloudInitJSON: cfg.cloudInitJSON,
		PartBytes: partBytes, MaxParts: maxParts, ConfigTreeMode: cfg.ConfigTreeMode,
		ConfigKeyTable: cfg.ConfigKeyTable,
		Limits:         cfg.Limits, BypassFilter: cfg.BypassFilter,
		LevelNameOverride: cfg.LevelNameOverride, KeepStaging: cfg.KeepStaging,
		PID: cfg.PID, ProcessStartTimeMs: cfg.ProcessStartTimeMS,
		TempRootOverride: cfg.TempRootOverride,
	})
	if packRes != nil && packRes.Plan != nil {
		plan = packRes.Plan
	}
	// 声明的 sizeBytes:多卷 = Σ 计划(raw 计划值,与桌面端 `sizeBytes(=Σ计划)` 同口径);
	// 单卷 = **打完的 zip 大小**(桌面端 `size = fileSize(zipPath)`)。
	declaredSize := plan.TotalBytes
	if plan.PartCount <= 1 && len(packRes.Parts) == 1 {
		declaredSize = packRes.Parts[0].SizeBytes
	}
	res.SizeBytes = declaredSize
	res.PartCount = plan.PartCount
	if perr != nil {
		var blocked *CredentialBlockedError
		if errors.As(perr, &blocked) {
			res.CredentialBlocked = true
			res.Error = blocked.Message // 包已删;**一个上传请求都没发**
			return res
		}
		res.Error = perr.Error()
		return res
	}
	packed := map[int]PartPackage{}
	for _, p := range packRes.Parts {
		packed[p.Index] = p
		res.ZipPaths = append(res.ZipPaths, p.ZipPath)
	}
	if err := ctx.Err(); err != nil {
		// 打包(纯本地、可能很久)期间被取消:**一个上传请求都不发**,
		// 卷 zip 留在磁盘上,靠续传元数据认领。
		res.Error = ErrUserCancelled
		return res
	}

	// ---- 初始化整份(POST /api/v1/backups,**T 域**)----
	id, sliceSize, derr := u.initBackup(ctx, cfg, plan, packRes.Parts, declaredSize)
	if derr != "" {
		res.Error = derr
		// init 失败:卷 zip 留在磁盘上(续传时重打包;单卷路径靠 v2 meta 认领同一份 zip)。
		return res
	}
	res.ID = id
	res.PartsReady = 0

	if plan.PartCount <= 1 {
		return u.uploadSingleVolume(ctx, cfg, res, packed[1], sliceSize, progress)
	}
	// v3 meta 里存的必须是**本次生效的选择**(含 level-name 缺口补判后的那一份):
	// 续传时凭它逐字节复现同一份包内清单;存"未补判的那一份"会让重打包的卷
	// 少/多一段 selection,大小随之变化 ⇒ 被服务端 409 part_size_conflict 拒掉。
	metaSelection := cfg.Selection
	if packRes.Stats != nil {
		metaSelection = packRes.Stats.EffectiveSelection
	}
	return u.uploadMultiVolume(ctx, cfg, res, plan, sliceSize, packed, metaSelection, progress)
}

// uploadSingleVolume 走 N==1 旧路径(PUT …/content + complete 带 sha256/md5)
// 并写 v2 续传元数据(唯一写点)。
func (u *Uploader) uploadSingleVolume(ctx context.Context, cfg UploadConfig, res UploadResult,
	pkg PartPackage, sliceSize int64, progress ProgressFunc) UploadResult {

	size := pkg.SizeBytes
	sliceCount := sliceCountOf(size, sliceSize)

	// 服务端水位(init 后立刻读一次 A 域的详情:它与续传路径用的是同一条权威口径)。
	uploaded := int64(0)
	var doneSlices []int
	detail, status, errText := u.client.FetchBackupDetail(ctx, cfg.Token, res.ID)
	if status == 200 && errText == "" {
		uploaded, _ = coreyun.TrustedUploadedBytes(detail.UploadedBytes, size)
		if sliceSize2, e := ResolveSliceBytes(detail.SliceSize); e == "" && sliceSize2 > 0 {
			sliceSize = sliceSize2
		}
		doneSlices = MergeSlices(detail.UploadedSlices,
			SlicesFromWatermark(uploaded, sliceSize, sliceCount))
	} else {
		res.Error = ErrDetailFailedPrefix + errText
		_ = RemoveUploadMeta(cfg.DataDir, res.ID)
		return res
	}

	meta := NewV2Meta(res.ID, pkg.ZipPath, cfg.ServerName, cfg.DisplayName, "proxy",
		size, sliceSize, uploaded, pkg.SHA256, pkg.MD5, doneSlices)
	if err := WriteUploadMeta(cfg.DataDir, res.ID, meta.JSON()); err != nil {
		res.Error = "write resume meta failed: " + err.Error()
		return res
	}

	persistV2 := func(uploadedBytes int64, slices []int) {
		meta.UploadedBytes = uploadedBytes
		meta.DoneSlices = slices
		meta.SliceSize = sliceSize
		meta.Mode = "proxy"
		_ = WriteUploadMeta(cfg.DataDir, res.ID, meta.JSON())
	}
	done, errText := u.putSlicesWithConflictRepair(ctx, cfg, putTarget{
		ID: res.ID, Index: 0, ZipPath: pkg.ZipPath, Size: size, SliceSize: sliceSize,
		TotalAll: size, PartCount: 1, Watermark: uploaded,
	}, doneSlices, uploaded, sliceCount, progress, persistV2,
		func(c context.Context) ([]int, int64, bool) {
			return u.replanSingleVolumeAfterConflict(c, cfg, res.ID, size, sliceSize, sliceCount,
				meta.DoneSlices, doneSlices)
		},
		func(fresh []int) { persistV2(uploaded, fresh) })
	res.UploadedBytes = done
	if errText != "" {
		res.Error = errText // 元数据**保留**:下一次续传接着传
		return res
	}

	wrec, cerr := u.client.CompleteBackupVerified(ctx, cfg.Token, res.ID, pkg.SHA256, pkg.MD5, false)
	if cerr != "" {
		res.Error = wholeCompleteFailureText(wrec, cerr)
		return res
	}
	applyWholeVerify(&res, wrec, false)
	// 整份完成 ⇒ 本地元数据与 zip 功成身退。
	_ = RemoveUploadMeta(cfg.DataDir, res.ID)
	_ = os.Remove(pkg.ZipPath)
	res.ZipPaths = nil
	res.OK = true
	res.PartsReady = 1
	reportProgress(progress, "done", 100, fmt.Sprintf("bytes=%d/%d", size, size))
	return res
}

// uploadOnePart 是"把这一卷传完"的**唯一实现**:首次上传(uploadMultiVolume)与续传
// (resumeMultiVolume)共用同一条路径、同一份判据(桌面端 drivePartsUpload 那条纪律的加强版:
// 任何新增路径都不得各自解读"这一卷还缺什么")。
//
// 顺序:
//
//	① 首次声明自检(JudgePartDeclaration):内容漂移 ⇒ 删包停下;
//	② **服务端已经有齐这一卷的字节**(水位 == 服务端声明的该卷大小,且声明与本次这一份一致)
//	   ⇒ 零分片、**连 init 都不做**,直接 parts/{i}/complete(见 partServerComplete);
//	③ 否则 init(闸门①/②/③:echo 大小 / 重置证据 / 采纳声明),拿到该卷的权威水位;
//	④ 按水位规划分片(planSlices 的不变式:绝不把起点排到水位以下),逐片 PUT;
//	   撞 409 chunk_conflict ⇒ 自愈一次(只可能**少发**);跨水位 500 ⇒ 重读水位、裁剪重发一次;
//	⑤ parts/{i}/complete(服务端按它实际收到的字节重算 sha256);若服务端回 409 `incomplete`
//	   而本地记录曾声称这一卷已齐 ⇒ **重读水位、把服务端真正缺的那一段补上**(有界一次),
//	   仍不齐就如实失败(partIncompleteExhaustedText),绝不重复同一个失败请求。
//
// 返回 (本卷已上传字节, 失败原因串, 服务端是否**跳过**了 sha256 校验):原因串非空 ⇒ 失败
// (**meta 与 zip 都保留**供续传);空 ⇒ 成功(meta 记 ready、该卷 zip 已删)。
// 第三个返回值只在服务端明确回报 `shaVerified:false` 时为真(见 coreyun.CompletePartReceipt)。
func (u *Uploader) uploadOnePart(ctx context.Context, cfg UploadConfig, meta *V3Meta,
	plan *BackupPlan, pkg PartPackage, detail coreyun.BackupSummary,
	sessionSliceSize int64, doneTotal int64, progress ProgressFunc) (int64, string, bool) {

	// ---- 首次声明不变式:发任何分片**之前**的自检 ----
	decl := meta.PartDeclOf(pkg.Index)
	verdict := JudgePartDeclaration(PartDeclView{
		DeclaredOnServer: decl.DeclaredOnServer, DeclaredBytes: decl.DeclaredBytes,
		DeclaredSHA: decl.DeclaredSHA, PackBytes: pkg.SizeBytes, PackSHA: pkg.SHA256,
	})
	if verdict == PartDeclContentDrift {
		_ = os.Remove(pkg.ZipPath)
		return 0, partContentDriftText(pkg.Index, decl, pkg), false
	}
	sizeDrift := verdict == PartDeclSizeDrift

	// ---- ① 服务端已经有齐这一卷的字节 ⇒ 零分片、连 init 都不做 ----
	//
	// 这是残余死路的那一格:客户端**没有**本地记录(响应丢了 / meta 没写成 / 记录被清),
	// 但服务端的水位已经到了该卷声明的末尾 —— 此时**没有任何字节要发**。
	// ⚠ 但"服务端说它齐了"与"服务端**手里真有**这些字节"是两件事:服务端重启后记录水位
	// 可能过期(actual 归零而 record 还写着旧值)⇒ 这里的零分片会被 parts/{i}/complete 的
	// 409 `incomplete` 抓出来,由下面的收敛回路重读水位、把缺的字节补上(见 finishPartRepairing)。
	if partServerComplete(pkg, detail, pkg.Index) {
		zeroPlanSlice := sessionSliceSize
		if s2, e := ResolveSliceBytes(detail.SliceSize); e == "" && s2 > 0 {
			zeroPlanSlice = s2
		}
		if zeroPlanSlice <= 0 {
			zeroPlanSlice = SliceBytesDefault
		}
		return u.completePartOnly(ctx, cfg, meta, plan, pkg, zeroPlanSlice, doneTotal, progress)
	}

	// ---- ② 该卷 init(**T 域**;卷号从 1 起)----
	receipt, presp := u.initPart(ctx, cfg.Token, meta.ID, pkg.Index,
		pkg.SizeBytes, pkg.SHA256, pkg.MD5)
	if txt := DispatchErrorText(ParseErrorInfo(presp), pkg.Index, decl, pkg.SizeBytes); txt != "" {
		return 0, txt, false
	}
	if !coreyun.InitSucceeded(presp.Status) {
		return 0, fmt.Sprintf("part %d init: %s", pkg.Index, errTextOf(presp)), false
	}
	rec := ParsePartInitReceipt(receipt, true)
	if rec.SizeEchoPresent && rec.SizeEchoBytes != pkg.SizeBytes {
		// 服务端手上仍是**另一个**声明 ⇒ 停下,一个分片都不发。
		return 0, PartDeclDriftMessage(pkg.Index, plan.PartCount,
			rec.SizeEchoBytes, pkg.SizeBytes, rec.UploadedBytes), false
	}
	adopted := AdoptedDeclaration(rec, pkg.SizeBytes)
	if sizeDrift && !adopted {
		// 回执没有任何"已按本次声明重置"的证据 ⇒ 停下(桌面端"闸门③")。
		return 0, partDeclChangedText(pkg.Index, decl, rec, pkg.SizeBytes, ""), false
	}
	if adopted {
		meta.AdoptDeclaration(pkg.Index, pkg.SizeBytes, pkg.SHA256)
	}
	// 每卷以自己的 init 回执里的 sliceSize 为准(裁决 §7-M9)。
	partSlice := sessionSliceSize
	if s2, e := ResolveSliceBytes(initSliceRaw(receipt, partSlice)); e == "" && s2 > 0 {
		partSlice = s2
	}
	sliceCount := sliceCountOf(pkg.SizeBytes, partSlice)
	// 已做完的片 = **本地 meta 记的**(客户端亲眼看到服务端接受过的那几片)
	// ∪ 线上水位反推(见 partDoneSlices);要不要发由 planSlices 按水位定夺 —— 水位
	// 落在片中间时,它会发一片**从水位起的短片**而不是回退到片首(那是 409)。
	wm := partResumeWatermark(pkg.SizeBytes, rec, detail, pkg.Index)
	localPart, _ := meta.PartByIndex(pkg.Index)
	// 服务端明确说"这一卷现在一个字节都没有"(重置/水位归零/会话已死)⇒ 本地 doneSlices 作废,
	// 否则规划器会发出零个分片、随后在 complete 上拿 409 incomplete 死循环(审计复现的那一格)。
	serverEmpty := partServerEmpty(rec.ResetEvidence, wm, partSessionLost(detail, pkg.Index))
	doneSlices := partDoneSlices(localPart.DoneSlices, partSlice, pkg.SizeBytes, sliceCount, wm, serverEmpty)
	meta.MarkPartMeta(pkg.Index, "uploading", pkg.SizeBytes, wm, doneSlices)
	_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())

	done, serr := u.putSlicesWithConflictRepair(ctx, cfg, putTarget{
		ID: meta.ID, Index: pkg.Index, ZipPath: pkg.ZipPath, Size: pkg.SizeBytes,
		SliceSize: partSlice, TotalAll: plan.TotalBytes, PartCount: plan.PartCount,
		DoneBefore: doneTotal, Watermark: wm,
	}, doneSlices, wm, sliceCount, progress,
		func(uploadedBytes int64, slices []int) {
			meta.MarkPartMeta(pkg.Index, "uploading", pkg.SizeBytes, uploadedBytes, slices)
			_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
		},
		func(c context.Context) ([]int, int64, bool) {
			return u.replanPartAfterConflict(c, cfg, meta, pkg.Index, pkg.SizeBytes, partSlice,
				sliceCount, wm, doneSlices)
		},
		func(fresh []int) {
			meta.MarkPartMeta(pkg.Index, "uploading", pkg.SizeBytes, wm, fresh)
			_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
		})
	if serr != "" {
		return done, serr, false
	}
	// 收尾(+ incomplete 收敛回路):序号在 finishPartRepairing 里。
	return u.finishPartRepairing(ctx, cfg, meta, plan, pkg, putTarget{
		ID: meta.ID, Index: pkg.Index, ZipPath: pkg.ZipPath, Size: pkg.SizeBytes,
		SliceSize: partSlice, TotalAll: plan.TotalBytes, PartCount: plan.PartCount,
		DoneBefore: doneTotal, Watermark: wm,
	}, partSlice, sliceCount, done, doneTotal, progress)
}

// completePartOnly 走"服务端字节已齐、本次一个分片都不发"的收尾:不做 init、直接该卷 complete。
// 服务端在 complete 上按**它实际收到的字节**重算 sha256 ⇒ 那些字节若不是本次这一份,
// 那里会响亮 409 sha_mismatch(绝不静默放过)。
func (u *Uploader) completePartOnly(ctx context.Context, cfg UploadConfig, meta *V3Meta,
	plan *BackupPlan, pkg PartPackage, sliceSize int64, doneTotal int64,
	progress ProgressFunc) (int64, string, bool) {

	reportProgress(progress, "upload", percentOf(doneTotal+pkg.SizeBytes, plan.TotalBytes),
		partDetail(doneTotal+pkg.SizeBytes, plan.TotalBytes, pkg.Index, plan.PartCount,
			"(云端字节已齐)"))
	// ⚠ 走**收敛回路**:服务端记录说"已齐"而实际字节脱钩时,这里的零分片会被 409 `incomplete`
	// 抓出来,回路会重读水位把缺的补上(不许把用户送去点一个不会收敛的按钮)。
	return u.finishPartRepairing(ctx, cfg, meta, plan, pkg, putTarget{
		ID: meta.ID, Index: pkg.Index, ZipPath: pkg.ZipPath, Size: pkg.SizeBytes,
		SliceSize: sliceSize, TotalAll: plan.TotalBytes, PartCount: plan.PartCount,
		DoneBefore: doneTotal, Watermark: pkg.SizeBytes,
	}, sliceSize, sliceCountOf(pkg.SizeBytes, sliceSize), pkg.SizeBytes, doneTotal, progress)
}

// partFinishOutcome 是一次"卷收尾"的结果(给收敛回路读;每个字段都是**机器来源**,
// 不从文案里嗅探):失败时的 Code 直接来自 coreyun 的解析回执。
type partFinishOutcome struct {
	Done          int64
	ErrText       string
	VerifySkipped bool
	Code          string
	Status        int
}

// finishPart 发该卷的 parts/{i}/complete 并把本地 meta 记成 ready(成功则删掉这一卷的 zip)。
//
// VerifySkipped 只在"服务端明确回报 shaVerified:false"时为真(旧服务端不带该键 ⇒ false)。
func (u *Uploader) finishPart(ctx context.Context, cfg UploadConfig, meta *V3Meta,
	plan *BackupPlan, pkg PartPackage, done, doneTotal int64,
	progress ProgressFunc) partFinishOutcome {

	rec, cerr := u.client.CompletePartVerified(ctx, cfg.Token, meta.ID, pkg.Index, pkg.SHA256)
	if cerr != "" {
		return partFinishOutcome{Done: done, ErrText: completePartFailureText(rec, cerr),
			Code: rec.Code, Status: rec.Status}
	}
	meta.MarkPartMeta(pkg.Index, "ready", pkg.SizeBytes, done, nil)
	_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
	_ = os.Remove(pkg.ZipPath) // 峰值纪律:这一卷的 zip 上传完立刻删
	return partFinishOutcome{Done: done, VerifySkipped: rec.SHAVerifiedPresent && !rec.SHAVerified}
}

// finishPartRepairing 是"卷收尾"的**有界收敛回路**(item:服务端记录与实际字节脱钩)。
//
// 场景(独立审计复现的那一格):本地记录/服务端记录都声称这一卷已齐,而服务端实际一个字节
// 都没有(服务端重启后记录水位与对象脱钩)⇒ 规划出零个分片 ⇒ parts/{i}/complete 回
// 409 `incomplete`(service.go:2144-2152)。修复前这里只有一句"请点继续上传",而重复同一个
// 动作永远得到同一个 409 —— 用户被指去点一个不会收敛的按钮。
//
// 现在:最多补发 partCompleteRepairRounds 轮 —— 每一轮都**重读服务端水位**、只发
// [水位,卷尾) 这段(planSlices 保证绝不重发已接受区间),再 complete 一次。
// 仍不齐 ⇒ 如实失败(partIncompleteExhaustedText:说清是服务端记录与字节不一致,
// 重复点击不会有变化),绝不把同一个请求再发一遍。
const partCompleteRepairRounds = 2

func (u *Uploader) finishPartRepairing(ctx context.Context, cfg UploadConfig, meta *V3Meta,
	plan *BackupPlan, pkg PartPackage, t putTarget, partSlice int64, sliceCount int,
	done, doneTotal int64, progress ProgressFunc) (int64, string, bool) {

	skippedOnce := false
	for round := 0; ; round++ {
		out := u.finishPart(ctx, cfg, meta, plan, pkg, done, doneTotal, progress)
		done = out.Done
		skippedOnce = skippedOnce || out.VerifySkipped
		if out.ErrText == "" {
			return done, "", skippedOnce
		}
		// 判据是**机器码**(coreyun 回执里的 code),不是文案嗅探。
		if round >= partCompleteRepairRounds || out.Code != "incomplete" {
			return done, out.ErrText, skippedOnce
		}
		// 服务端说这一卷还缺字节 ⇒ 重读它的水位,把服务端真正缺的那段补上。
		detail, status, dErr := u.client.FetchBackupDetail(ctx, cfg.Token, meta.ID)
		if status != 200 || dErr != "" {
			return done, out.ErrText, skippedOnce // 读不到权威水位 ⇒ 保留原失败
		}
		fresh := trustedWatermarkMax(pkg.SizeBytes, partWatermarkFromDetail(detail, pkg.Index))
		if fresh >= pkg.SizeBytes {
			// 服务端此刻说它齐了(并发完成/水位刚补上)⇒ 直接再 complete 一次。
			continue
		}
		if fresh <= t.Watermark && round > 0 {
			// 水位没有前进 ⇒ 再发也是同一个请求 ⇒ 停下并说实话。
			return done, partIncompleteExhaustedText(pkg.Index, fresh, pkg.SizeBytes), skippedOnce
		}
		t.Watermark = fresh
		localPart, _ := meta.PartByIndex(pkg.Index)
		serverEmpty := partServerEmpty(false, fresh, partSessionLost(detail, pkg.Index))
		freshDone := partDoneSlices(localPart.DoneSlices, partSlice, pkg.SizeBytes, sliceCount, fresh, serverEmpty)
		meta.MarkPartMeta(pkg.Index, "uploading", pkg.SizeBytes, fresh, freshDone)
		_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
		reportProgress(progress, "upload", percentOf(doneTotal+fresh, plan.TotalBytes),
			partDetail(fresh, pkg.SizeBytes, pkg.Index, plan.PartCount, "(按服务端水位补发)"))
		sent, serr := u.putSlicesWithConflictRepair(ctx, cfg, t, freshDone, fresh, sliceCount, progress,
			func(uploadedBytes int64, slices []int) {
				meta.MarkPartMeta(pkg.Index, "uploading", pkg.SizeBytes, uploadedBytes, slices)
				_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
			},
			func(c context.Context) ([]int, int64, bool) {
				return u.replanPartAfterConflict(c, cfg, meta, pkg.Index, pkg.SizeBytes, partSlice,
					sliceCount, fresh, freshDone)
			},
			func(freshList []int) {
				meta.MarkPartMeta(pkg.Index, "uploading", pkg.SizeBytes, fresh, freshList)
				_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
			})
		done = sent
		if serr != "" {
			return done, serr, skippedOnce
		}
	}
}

// completePartFailureText 给 parts/{i}/complete 的失败文案补上**可执行的出路**。
//
// 为什么单独一处:PUT 分片的失败走 ConflictText(按 code 分派);而 complete 只拿到
// coreyun 的通用文案(`HTTP <status> <中文> [<code>]:<message>`),不补的话用户看到的
// 就是一句"HTTP 409 冲突",只能乱猜(实测会去「放弃并删除」,即使那是错的)。
//
// ⚠ code 来自 coreyun 的**解析回执**(CompletePartReceipt.Code;解析层本来就拿得到它,
// 不必从文案里嗅探)。措辞必须比判定保守:
//   - sha_mismatch 家族:服务端**按它实际收到的字节**重算过 sha256 ⇒ 这是"云端手上的字节
//     确实不是本次这一份"的**唯一直接证据**,出路只有整份重传;
//   - incomplete:只是没传完 ⇒ 出路是继续上传(收敛回路会先把缺的补上;不许吓唬用户去删);
//   - session_lost:服务端支持"只重置这一卷"时给那条更便宜的路(见 ConflictText);
//   - 其余 409/413/503:交给按 code 分派的那张表(ServiceUnavailableText / TooLargeText)。
func completePartFailureText(rec coreyun.CompletePartReceipt, errText string) string {
	info := ErrorInfo{Status: rec.Status, Code: rec.Code, Message: rec.Message}
	if rec.Status != 409 {
		if rec.Status == 413 || rec.Status == 503 {
			return ConflictOrDefault(rec.Status, DispatchErrorText(info, rec.PartIndex, PartDeclView{}, 0))
		}
		return ConflictOrDefault(rec.Status, errText)
	}
	out := ConflictOrDefault(rec.Status, ConflictText(info, rec.PartIndex, PartDeclView{}, 0))
	switch rec.Code {
	case "sha_mismatch", "sha256_mismatch", "storage_verify_failed":
		out = ConflictOrDefault(rec.Status, errText) +
			";服务端已按**它实际收到的字节**重算过这一卷的 sha256,与我们声明的不同 ⇒ " +
			"云端这一卷的字节确实不是本次这一份(这是「字节不同」的直接证据,不是猜测)。" +
			"已落的区间客户端无法覆盖:请在备份列表里对这份备份点「放弃并删除」," +
			"然后重新上传整份。"
	case "incomplete":
		out = ConflictOrDefault(rec.Status, errText) +
			";这一卷的字节数还不足(服务端只收到一部分):客户端会按服务端水位把缺的那段补上;" +
			"若补发后仍不齐,会如实报出原因(不会让你反复点同一个按钮)。"
	case "session_lost", "session_expired":
		out = ConflictText(info, rec.PartIndex, PartDeclView{}, 0)
	}
	return out
}

// bracketedCode 从 coreyun 的通用错误文案里读 `[code]`(展示层识别,不参与判定);
// 没有 ⇒ 空串。形状见 coreyun.MapErrorText:`HTTP 409 冲突 [sha_mismatch]:…`。
func bracketedCode(errText string) string {
	i := strings.IndexByte(errText, '[')
	if i < 0 {
		return ""
	}
	rest := errText[i+1:]
	j := strings.IndexByte(rest, ']')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// healthRetryWait 算"健康探测被限流后等多久再探一次":
//
//	· 服务端给了 Retry-After ⇒ **完全以它为准**;
//	· 超过本客户端单次可等待上限(RetryAfterSleepCapSec,与分片重试同一个上限)⇒ 不睡(0);
//	· 没给 ⇒ 用一个保守的默认(RateLimitText 会把"请稍等"说清楚)。
//
// 返回 0 ⇒ 不重试(直接把限流原因与建议等待秒数交给用户)。
func (u *Uploader) healthRetryWait(cfg UploadConfig, retryAfterSec int) time.Duration {
	cap := cfg.RetryAfterCap
	if cap <= 0 {
		cap = RetryAfterSleepCapSec * time.Second
	}
	if retryAfterSec <= 0 {
		return time.Second // 保守默认:1 秒(不猜服务端的分钟级桶)
	}
	wait := time.Duration(retryAfterSec) * time.Second
	if wait > cap {
		return 0
	}
	return wait
}

// uploadMultiVolume 走分卷路径:逐卷 init → 逐片 PUT → 卷 complete → 整份 complete(体 `{}`)。
func (u *Uploader) uploadMultiVolume(ctx context.Context, cfg UploadConfig, res UploadResult,
	plan *BackupPlan, sessionSliceSize int64, packed map[int]PartPackage,
	metaSelection Selection, progress ProgressFunc) UploadResult {

	meta := NewV3MetaFromPlan(res.ID, cfg.ServerName, cfg.DisplayName, cfg.ServerID,
		cfg.SelectionSource, metaSelection, cfg.UserIncludes, cfg.Content, plan)
	meta.CloudInitJSON = cfg.cloudInitJSON
	if err := WriteUploadMeta(cfg.DataDir, res.ID, meta.JSON()); err != nil {
		res.Error = "write resume meta failed: " + err.Error()
		return res
	}

	// 服务端已 ready 的卷直接跳过(不打包、不占磁盘)。
	detail, status, errText := u.client.FetchBackupDetail(ctx, cfg.Token, res.ID)
	if status != 200 || errText != "" {
		res.Error = ErrDetailFailedPrefix + errText
		_ = RemoveUploadMeta(cfg.DataDir, res.ID)
		return res
	}
	readyParts := map[int]bool{}
	for _, p := range detail.Parts {
		if p.State == "ready" {
			readyParts[p.Index] = true
		}
	}
	sliceSize := sessionSliceSize
	if s2, e := ResolveSliceBytes(detail.SliceSize); e == "" && s2 > 0 {
		sliceSize = s2
	}

	var doneTotal int64
	verifySkippedAll := false
	for _, part := range plan.Parts {
		if readyParts[part.Index] {
			meta.MarkPartMeta(part.Index, "ready", part.PlannedZipBytes, part.PlannedZipBytes, nil)
			_ = WriteUploadMeta(cfg.DataDir, res.ID, meta.JSON())
			doneTotal += part.PlannedZipBytes
			res.PartsReady++
			reportProgress(progress, "upload", percentOf(doneTotal, plan.TotalBytes),
				partDetail(doneTotal, plan.TotalBytes, part.Index, plan.PartCount, "(ready)"))
			continue
		}
		if err := ctx.Err(); err != nil {
			res.Error = ErrUserCancelled
			return res
		}

		pkg, ok := packed[part.Index]
		if !ok {
			res.Error = fmt.Sprintf("part %d 未打包", part.Index)
			return res
		}

		_, perr, verifySkipped := u.uploadOnePart(ctx, cfg, meta, plan, pkg, detail, sliceSize,
			doneTotal, progress)
		verifySkippedAll = verifySkippedAll || verifySkipped
		if perr != "" {
			res.Error = perr
			return res
		}
		doneTotal += pkg.SizeBytes
		res.PartsReady++
		res.UploadedBytes = doneTotal
	}

	// ---- 整份完成(**T 域**;体 `{}`,**不声明 sizeBytes**)----
	wrec, cerr := u.client.CompleteBackupVerified(ctx, cfg.Token, res.ID, "", "", true)
	if cerr != "" {
		res.Error = wholeCompleteFailureText(wrec, cerr)
		return res
	}
	applyWholeVerify(&res, wrec, verifySkippedAll)
	_ = RemoveUploadMeta(cfg.DataDir, res.ID)
	res.OK = true
	res.UploadedBytes = plan.TotalBytes
	reportProgress(progress, "done", 100, fmt.Sprintf("bytes=%d/%d", plan.TotalBytes, plan.TotalBytes))
	return res
}

// ---------------------------------------------------------------------------
// 续传
// ---------------------------------------------------------------------------

// runResume 走"只在本地有清单时才续传"的路径(裁决 §7-M3):
// 没有清单 ⇒ `no_local_plan:`;清单不符 ⇒ `bad_local_plan:` —— **绝不假装续传**。
func (u *Uploader) runResume(ctx context.Context, cfg UploadConfig, progress ProgressFunc) UploadResult {
	res := UploadResult{Resumed: true, ID: cfg.ResumeID}

	raw, rerr := ReadUploadMeta(cfg.DataDir, cfg.ResumeID)
	if rerr != nil {
		res.Error = ErrNoLocalPlan
		return res
	}
	version := intFromJSON(raw["version"])
	switch {
	case version >= 3:
		meta, err := ParseV3Meta(raw)
		if err != nil {
			res.Error = ErrBadLocalPlanPrefix + err.Error()
			return res
		}
		plan, err := PlanFromV3Meta(meta)
		if err != nil {
			res.Error = ErrBadLocalPlanPrefix + err.Error()
			return res
		}
		res.SizeBytes = plan.TotalBytes
		res.PartCount = plan.PartCount
		return u.resumeMultiVolume(ctx, cfg, res, meta, plan, progress)
	case version == 2:
		meta, err := ParseV2Meta(raw)
		if err != nil {
			res.Error = ErrBadLocalPlanPrefix + err.Error()
			return res
		}
		return u.resumeSingleVolume(ctx, cfg, res, meta, progress)
	default:
		res.Error = ErrBadLocalPlanPrefix + fmt.Sprintf("版本 %d 不认识", version)
		return res
	}
}

// resumeSingleVolume 续传 N==1:认领 v2 meta 指的那份 zip(必须仍在且大小/内容标识一致)。
func (u *Uploader) resumeSingleVolume(ctx context.Context, cfg UploadConfig, res UploadResult,
	meta *V2Meta, progress ProgressFunc) UploadResult {

	if _, err := os.Stat(meta.Path); err != nil {
		res.Error = ErrBadLocalPlanPrefix + "本地 zip 不在了: " + meta.Path
		return res
	}
	digests, derr := FileDigests(meta.Path)
	if derr != nil {
		res.Error = ErrBadLocalPlanPrefix + "本地 zip 读不出摘要: " + derr.Error()
		return res
	}
	if digests.Size != meta.SizeBytes || digests.SHA256 != meta.SHA256 {
		// 重打包/内容漂移:**一个分片都不发**(服务端已收的前缀字节对不上)。
		res.Error = ErrBadLocalPlanPrefix + "本地 zip 与本地清单不一致(大小或 sha256 变了)"
		return res
	}
	res.SizeBytes = meta.SizeBytes
	res.PartCount = 1

	detail, status, errText := u.client.FetchBackupDetail(ctx, cfg.Token, meta.ID)
	if status != 200 || errText != "" {
		// 记录已不在(过期/被删)⇒ 丢本地元数据;其余失败原样上报。
		if status == 404 {
			_ = RemoveUploadMeta(cfg.DataDir, meta.ID)
		}
		res.Error = ErrResumeDetailPrefix + errText
		return res
	}
	watermark, _ := coreyun.TrustedUploadedBytes(detail.UploadedBytes, meta.SizeBytes)
	sliceSize := meta.SliceSize
	if s2, e := ResolveSliceBytes(detail.SliceSize); e == "" && s2 > 0 {
		sliceSize = s2
	}
	if sliceSize <= 0 {
		sliceSize = SliceBytesDefault
	}
	sliceCount := sliceCountOf(meta.SizeBytes, sliceSize)
	doneSlices := singleVolumeDoneSlices(meta.DoneSlices, sliceSize, meta.SizeBytes, sliceCount, watermark)

	persistV2 := func(uploadedBytes int64, slices []int) {
		meta.UploadedBytes = uploadedBytes
		meta.DoneSlices = slices
		meta.SliceSize = sliceSize
		_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
	}
	done, perr := u.putSlicesWithConflictRepair(ctx, cfg, putTarget{
		ID: meta.ID, Index: 0, ZipPath: meta.Path, Size: meta.SizeBytes,
		SliceSize: sliceSize, TotalAll: meta.SizeBytes, PartCount: 1, Watermark: watermark,
	}, doneSlices, watermark, sliceCount, progress, persistV2,
		func(c context.Context) ([]int, int64, bool) {
			return u.replanSingleVolumeAfterConflict(c, cfg, meta.ID, meta.SizeBytes, sliceSize,
				sliceCount, meta.DoneSlices, doneSlices)
		},
		func(fresh []int) { persistV2(watermark, fresh) })
	res.UploadedBytes = done
	if perr != "" {
		res.Error = perr
		return res
	}
	wrec, cerr := u.client.CompleteBackupVerified(ctx, cfg.Token, meta.ID, meta.SHA256, meta.MD5, false)
	if cerr != "" {
		res.Error = wholeCompleteFailureText(wrec, cerr)
		return res
	}
	applyWholeVerify(&res, wrec, false)
	_ = RemoveUploadMeta(cfg.DataDir, meta.ID)
	_ = os.Remove(meta.Path)
	res.ZipPaths = nil
	res.OK = true
	res.PartsReady = 1
	reportProgress(progress, "done", 100, fmt.Sprintf("bytes=%d/%d", meta.SizeBytes, meta.SizeBytes))
	return res
}

// resumeMultiVolume 续传多卷:按 meta 的计划**只重打缺的那一卷**,已 ready 的卷直接跳过。
func (u *Uploader) resumeMultiVolume(ctx context.Context, cfg UploadConfig, res UploadResult,
	meta *V3Meta, plan *BackupPlan, progress ProgressFunc) UploadResult {

	detail, status, errText := u.client.FetchBackupDetail(ctx, cfg.Token, meta.ID)
	if status != 200 || errText != "" {
		res.Error = ErrResumeDetailPrefix + errText
		return res
	}
	sliceSize := int64(0)
	if s2, e := ResolveSliceBytes(detail.SliceSize); e == "" {
		sliceSize = s2
	}
	if sliceSize <= 0 {
		sliceSize = SliceBytesDefault
	}
	readyParts := map[int]bool{}
	for _, p := range detail.Parts {
		if p.State == "ready" {
			readyParts[p.Index] = true
		}
	}

	// 重打包用的选择:以 meta 里那份"本次生效的选择"为准(逐字节复现同一份清单)。
	selection, source, userIncludes, content := selectionFromV3Meta(meta)
	packOpts := PackOptions{
		ServerName: meta.Server, ServerDir: cfg.ServerDir,
		ServerConfigDir: cfg.ServerConfigDir, DataDir: cfg.DataDir,
		Selection: selection, ServerID: meta.Manifest.ServerID, Source: source,
		UserIncludes: userIncludes, Content: content, CloudInitJSON: meta.CloudInitJSON,
		PartBytes: cfgSliceHint(plan), MaxParts: len(plan.Parts),
		ConfigTreeMode: cfg.ConfigTreeMode, ConfigKeyTable: cfg.ConfigKeyTable,
		Limits:            cfg.Limits,
		LevelNameOverride: cfg.LevelNameOverride, KeepStaging: cfg.KeepStaging,
		PID: cfg.PID, ProcessStartTimeMs: cfg.ProcessStartTimeMS,
		TempRootOverride: cfg.TempRootOverride,
	}

	var doneTotal int64
	verifySkippedAll := false
	for _, part := range plan.Parts {
		if readyParts[part.Index] {
			meta.MarkPartMeta(part.Index, "ready", part.PlannedZipBytes, part.PlannedZipBytes, nil)
			_ = WriteUploadMeta(cfg.DataDir, meta.ID, meta.JSON())
			doneTotal += part.PlannedZipBytes
			res.PartsReady++
			reportProgress(progress, "upload", percentOf(doneTotal, plan.TotalBytes),
				partDetail(doneTotal, plan.TotalBytes, part.Index, plan.PartCount, "(ready)"))
			continue
		}
		if err := ctx.Err(); err != nil {
			res.Error = ErrUserCancelled
			return res
		}

		// 只重打这一卷(桌面端 drivePartsUpload:缺的卷才打包)。
		pkg, perr := PackOnePart(packOpts, plan, part)
		if pkg != nil {
			res.ZipPaths = append(res.ZipPaths, pkg.ZipPath)
		}
		if perr != nil {
			var blocked *CredentialBlockedError
			if errors.As(perr, &blocked) {
				res.CredentialBlocked = true
				res.Error = blocked.Message
				return res
			}
			res.Error = perr.Error()
			return res
		}

		_, serr, verifySkipped := u.uploadOnePart(ctx, cfg, meta, plan, *pkg, detail, sliceSize,
			doneTotal, progress)
		verifySkippedAll = verifySkippedAll || verifySkipped
		if serr != "" {
			res.Error = serr
			return res
		}
		doneTotal += pkg.SizeBytes
		res.PartsReady++
		res.UploadedBytes = doneTotal
	}

	wrec, cerr := u.client.CompleteBackupVerified(ctx, cfg.Token, meta.ID, "", "", true)
	if cerr != "" {
		res.Error = wholeCompleteFailureText(wrec, cerr)
		return res
	}
	applyWholeVerify(&res, wrec, verifySkippedAll)
	_ = RemoveUploadMeta(cfg.DataDir, meta.ID)
	res.OK = true
	res.UploadedBytes = plan.TotalBytes
	reportProgress(progress, "done", 100, fmt.Sprintf("bytes=%d/%d", plan.TotalBytes, plan.TotalBytes))
	return res
}

// putSlicesWithConflictRepair 发一组分片,并在撞上 `409 chunk_conflict` 时**自愈一次**。
//
// 为什么需要自愈:"已做完片" = 本地记录 ∪ 线上水位(见 partDoneSlices),而**规划永远从
// 水位接着发**(见 planSlices 的不变式)—— 于是冲突只剩下两种真实形态:
//   - 本地残留的决策信息比服务端实际接受的少(meta 没写成/丢失);
//   - 服务端的水位在"客户端读详情"与"客户端发分片"之间被**别人/上一次请求**推进了
//     (断链时 PUT 已被接受但客户端没看到)。
//
// 服务端的真实三分支(service.go:1290-1342)是:整段已推出去的**同内容**重放 ⇒ 幂等 200;
// 同一**精确区间**、**不同内容** ⇒ 409 `chunk_conflict`(区间不可覆盖);偏移越过可接续位置
// (有洞)⇒ 409 `chunk_out_of_order`;跨水位 ⇒ 500 internal(见 coreyun.ChunkWatermarkStraddled)。
// 所以"本地记录比服务端少"这一类残留的出路确实是**重发**(幂等 200 收下),而 `chunk_conflict`
// 那一种是**响亮失败**。自愈 = 重读详情水位、重新规划一次(只可能**少发**),
// 并且**把新水位带回**给 putTarget —— 否则新水位若落在片中间,按旧水位排出来的第一片
// 起点仍会低于真实水位(会撞跨水位那个 500)。
//
// 收敛判据(**只可能少发,绝不多发**):新计划的"待发片集合"必须是旧计划的**真子集**才重试
// —— 我们永远不会把一个"原本要发"的片改成别的字节去覆盖已落区间;因此"服务端手上是
// **别的字节**"那种冲突仍然**响亮失败**(不会被静默覆盖),规划不收敛时原文案一字不改。
//
// persist 在重试之前把新计划落盘(续传元数据),可空。
func (u *Uploader) putSlicesWithConflictRepair(ctx context.Context, cfg UploadConfig, t putTarget,
	doneSlices []int, uploadedBefore int64, sliceCount int, progress ProgressFunc,
	onSliceDone func(uploadedBytes int64, doneSlices []int),
	replan func(ctx context.Context) ([]int, int64, bool), persist func(done []int)) (int64, string) {

	done, errText, conflict := u.putSlices(ctx, cfg, t, doneSlices, uploadedBefore, progress, onSliceDone)
	if errText == "" || !conflict {
		return done, errText
	}
	fresh, freshWM, ok := replan(ctx)
	if !ok {
		return done, errText // 不收敛 ⇒ 保留原有的响亮失败
	}
	if freshWM > t.Watermark {
		// 自愈读到的新水位只会**前进**(服务端水位单调)⇒ 收紧不变式下界。
		t.Watermark = freshWM
		if uploadedBefore < freshWM {
			uploadedBefore = freshWM
		}
	}
	if persist != nil {
		persist(fresh)
	}
	done, errText, _ = u.putSlices(ctx, cfg, t, fresh, uploadedBefore, progress, onSliceDone)
	return done, errText
}

// replanAfterConflict 是 chunk_conflict 之后的**一次**重读+重规划:详情(唯一权威水位)重新读、
// 由 plan 算出 (新计划, 新水位),且必须满足 strictlyFewerSends(只少发)。
// 返回 ok=false ⇒ 调用方保留原失败。
func (u *Uploader) replanAfterConflict(ctx context.Context, cfg UploadConfig, id string,
	sliceCount int, oldDone []int,
	plan func(detail coreyun.BackupSummary) ([]int, int64)) ([]int, int64, bool) {

	detail, status, errText := u.client.FetchBackupDetail(ctx, cfg.Token, id)
	if status != 200 || errText != "" {
		return nil, 0, false // 读不到权威水位 ⇒ 不冒险
	}
	fresh, wm := plan(detail)
	if !strictlyFewerSends(oldDone, fresh, sliceCount) {
		return nil, 0, false
	}
	return fresh, wm, true
}

// replanPartAfterConflict 是 v3(分卷)路径的重规划:本地 meta 的 doneSlices ∪ 新读到的
// 卷水位(init 回执算过的那个水位仍然算数)+ 详情里该卷的 uploadedBytes;新水位一并返回
// (putSlicesWithConflictRepair 会用它推进不变式下界)。
func (u *Uploader) replanPartAfterConflict(ctx context.Context, cfg UploadConfig, meta *V3Meta,
	index int, partSize int64, sliceSize int64, sliceCount int, watermark int64,
	oldDone []int) ([]int, int64, bool) {

	return u.replanAfterConflict(ctx, cfg, meta.ID, sliceCount, oldDone,
		func(detail coreyun.BackupSummary) ([]int, int64) {
			localPart, _ := meta.PartByIndex(index)
			wm := trustedWatermarkMax(partSize, watermark, partWatermarkFromDetail(detail, index))
			serverEmpty := partServerEmpty(false, wm, partSessionLost(detail, index))
			return partDoneSlices(localPart.DoneSlices, sliceSize, partSize, sliceCount, wm, serverEmpty), wm
		})
}

// replanSingleVolumeAfterConflict 是 v2(整份)路径的重规划:本地 meta ∪ 新读到的
// uploadedBytes / uploadedSlices(与首次续传规划同一份口径)。
func (u *Uploader) replanSingleVolumeAfterConflict(ctx context.Context, cfg UploadConfig, id string,
	size, sliceSize int64, sliceCount int, localDone []int, oldDone []int) ([]int, int64, bool) {

	return u.replanAfterConflict(ctx, cfg, id, sliceCount, oldDone,
		func(detail coreyun.BackupSummary) ([]int, int64) {
			w, _ := coreyun.TrustedUploadedBytes(detail.UploadedBytes, size)
			return MergeSlices(singleVolumeDoneSlices(localDone, sliceSize, size, sliceCount, w),
				detail.UploadedSlices), w
		})
}

// partDoneSlices 是"这一卷**本地记帐层面**已经做完哪些片"的**唯一算法**(v3 路径):
//
//	本地 meta 记的 doneSlices(客户端**亲眼看到**服务端接受过的那几片)
//	∪ 线上水位反推的片(水位的 floor 反推)
//
// ⚠ 它只回答"哪些片号不用再发";**发哪一段字节**由 planSlices 按水位唯一决定
// (水位落在片中间时那一小段仍然要补发 —— floor 反推出来的片号里没有它)。
//
// ⚠ 为什么不能只用水位反推:水位的 `floor()` 会**丢掉部分尾片**(卷大小不是片大小的整数倍时,
// 最后一片永远反推不出来)。而在"末片 PUT 已被服务端 204 接受、客户端的 parts/{i}/complete
// 还没发"这个窗口里,本地 meta 里**有**那一片(putSlices 在收到 204 后立刻落盘)
// ⇒ 只用水位就会把它重发,真服务端在那条分支上是**幂等 200**(整段已推出去、内容一致;
// 只有同区间不同内容才是 409 chunk_conflict,server service.go:1296-1313)
// ⇒ 白传一遍(单卷 v2 路径一直用 MergeSlices,这里对齐它的口径)。
//
// ⚠ **本地记录不是权威**:`serverEmpty=true`(服务端明确说这一卷一个字节都没有:
// 水位回到 0 / init 回执报 restarted / 详情报 sessionLost)时,本地的 doneSlices 全部作废
// —— 它们描述的是服务端**曾经**收下的字节,而服务端现在一个都没有。继续相信它们会让
// 规划器发出**零个分片**、随后 parts/{i}/complete 拿 409 `incomplete` 死循环
// (独立审计复现:本地记录超过服务端记录 ⇒ 每次「继续上传」都是同一个失败请求)。
// 丢掉本地记录**不会**违反任何保证:服务端手里没有的字节,重发不算"重发已接受区间"。
func partDoneSlices(local []int, sliceSize, partSize int64, sliceCount int, watermark int64,
	serverEmpty bool) []int {

	if serverEmpty {
		return SlicesFromWatermark(watermark, sliceSize, sliceCount)
	}
	trusted, ok := coreyun.TrustedUploadedBytes(watermark, partSize)
	if !ok {
		// 水位越界(负数 / > 卷大小)⇒ 不信任:既不参与反推,也不据它丢掉本地记录。
		return MergeSlices(local)
	}
	return MergeSlices(local, SlicesFromWatermark(trusted, sliceSize, sliceCount))
}

// singleVolumeDoneSlices 是 v2(整份单卷)路径的"已做完片"口径 —— 与 partDoneSlices 同一条纪律:
//
//	本地记录只描述"服务端**曾经**收下的字节";服务端连一个字节的连续前缀都没有(水位 0,
//	详情顶层 `uploadedBytes` 也就 0)时它全部作废。否则规划器会发出零个分片、随后整份 complete
//	拿 409 `incomplete`/`sha_mismatch` 死循环(审计在 v3 上复现的同一族)。
func singleVolumeDoneSlices(local []int, sliceSize, size int64, sliceCount int, watermark int64) []int {
	trusted, ok := coreyun.TrustedUploadedBytes(watermark, size)
	if !ok {
		// 水位越界 ⇒ 不信任:既不据它反推,也不据它丢掉本地记录。
		return MergeSlices(local)
	}
	if trusted <= 0 {
		return SlicesFromWatermark(trusted, sliceSize, sliceCount) // 服务端为空 ⇒ 本地作废
	}
	return MergeSlices(local, SlicesFromWatermark(trusted, sliceSize, sliceCount))
}

// partServerEmpty 判"服务端明确表示这一卷当前**一个字节都没有**"。
//
// 三种证据(任一成立):
//
//	① init 回执带重置证据(restarted / reset / resetBytes>0;ParsePartInitReceipt.ResetEvidence)
//	   —— 服务端 D3 的显式重置分支(parts.go:327-361);
//	② 服务端水位为 0(详情与回执都说没有前缀);
//	③ 详情里该卷 `sessionLost:true`(会话已死、暂存不可用;api/backups.go:46 与我们一直解析
//	   却从未使用的那个字段;service.go:1073-1093 的语义)⇒ 这种卷只能重新 init 重置后从 0 重传。
func partServerEmpty(receiptReset bool, watermark int64, sessionLost bool) bool {
	if receiptReset || sessionLost {
		return true
	}
	return watermark <= 0
}

// partSessionLost 读详情里某一卷的 `sessionLost`(api/backups.go:46)。
func partSessionLost(detail coreyun.BackupSummary, index int) bool {
	for _, p := range detail.Parts {
		if p.Index == index {
			return p.SessionLost
		}
	}
	return false
}

// partWatermarkFromDetail 读详情里某一卷的**可续传字节**水位(缺该卷 ⇒ 0)。
//
// ⚠ 口径 = `uploadedBytes + bufferedBytes`(server store.go:118-121,199-201 的 Part.total();
// service.go:448 的 Progress)。parts[] 把两者**分列**(api/backups.go:49-50)⇒ 只读
// `uploadedBytes` 会把水位读**低**一个缓冲段,于是客户端会去重发服务端已经收下的那段字节。
// 缺失 `bufferedBytes` 的旧服务端 ⇒ 该项 0 ⇒ 与修复前逐字一致(见 BackupPart.ContinuableBytes)。
func partWatermarkFromDetail(detail coreyun.BackupSummary, index int) int64 {
	for _, p := range detail.Parts {
		if p.Index == index {
			return p.ContinuableBytes()
		}
	}
	return 0
}

// partDeclFromDetail 读详情里某一卷的**服务端声明**(sizeBytes / sha256;缺该卷 ⇒ ok=false)。
// 服务端的 parts[] 里带了这两个键(侦察文档 B2 §4 #7;真服务端的 partViewJSON 里有,
// `sha256,omitempty`)—— 它们是"服务端手上这一卷是按哪份声明收的"的直接证据。
func partDeclFromDetail(detail coreyun.BackupSummary, index int) (sizeBytes int64, sha256Hex string, ok bool) {
	for _, p := range detail.Parts {
		if p.Index == index {
			return p.SizeBytes, p.SHA256, true
		}
	}
	return 0, "", false
}

// trustedWatermarkMax 取若干个**服务端水位读数**里的较大者;越界(负数 / > 卷大小)的一律
// 不信任(TrustedUploadedBytes 的口径),不参与取大。空输入 ⇒ 0。
func trustedWatermarkMax(size int64, values ...int64) int64 {
	out := int64(0)
	for _, v := range values {
		if trusted, ok := coreyun.TrustedUploadedBytes(v, size); ok && trusted > out {
			out = trusted
		}
	}
	return out
}

// partResumeWatermark 是"这一卷服务端已有 [0,wm) 连续前缀"的**唯一口径**:
//
//	init 回执的水位 与 详情 parts[].uploadedBytes 都是服务端权威读数,取**较大者**;
//	但回执**明确表示这一卷被重置**(restarted/reset/resetBytes>0)时只认回执 ——
//	详情是重置之前读的,已经作废(拿旧水位去跳片会在重置后的卷上留一个洞)。
//
// 越界(负数 / > 卷大小)的读数一律**不信任**(TrustedUploadedBytes),不参与取大。
func partResumeWatermark(partSize int64, rec PartInitReceipt, detail coreyun.BackupSummary, index int) int64 {
	fromReceipt, okRecv := coreyun.TrustedUploadedBytes(rec.UploadedBytes, partSize)
	if !okRecv {
		fromReceipt = 0
	}
	if rec.ResetEvidence {
		return fromReceipt
	}
	return trustedWatermarkMax(partSize, fromReceipt, partWatermarkFromDetail(detail, index))
}

// partServerComplete 判"服务端已经**有齐**这一卷的字节、本次一个分片都不用发":
//
//	① 详情里这一卷的水位 == 该卷(服务端声明的)大小;
//	② 声明的 sizeBytes/sha256 与本次要传的这一份**一致**(服务端没报 sha 时只看大小;
//	   sha 是"同一份声明"的直接证据,大小相同但 sha 不同的两份声明不能算同一份)。
//
// 命中 ⇒ 调用方**连 init 都不做**(与"服务端已 ready 的卷直接跳过"同一口径:没有字节要发,
// 就不该再去动服务端的声明/会话),直接走 parts/{i}/complete —— 服务端在那一步会按**它实际
// 收到的字节**重算 sha256,若那些字节不是本次这一份,会响亮 409 sha_mismatch(绝不静默放过)。
func partServerComplete(pkg PartPackage, detail coreyun.BackupSummary, index int) bool {
	declSize, declSHA, ok := partDeclFromDetail(detail, index)
	if !ok || declSize <= 0 || declSize != pkg.SizeBytes {
		return false
	}
	if declSHA != "" && !strings.EqualFold(declSHA, pkg.SHA256) {
		return false
	}
	wm, ok := coreyun.TrustedUploadedBytes(partWatermarkFromDetail(detail, index), declSize)
	return ok && wm >= declSize
}

// strictlyFewerSends 判定新计划的"待发片集合"是旧计划的**真子集**:
// 只会**少发**(跳过服务端已经接受的片),绝不可能多发一片 ⇒ 不可能出现"用不同字节
// 覆盖已落区间"的写入。新计划里"原本不打算发"的片重新变成"要发"⇒ 不算收敛(返回 false)。
func strictlyFewerSends(oldDone, newDone []int, sliceCount int) bool {
	inOld := make(map[int]bool, len(oldDone))
	inNew := make(map[int]bool, len(newDone))
	for _, n := range oldDone {
		inOld[n] = true
	}
	for _, n := range newDone {
		inNew[n] = true
	}
	fewer := 0
	for n := 1; n <= sliceCount; n++ {
		if inOld[n] && !inNew[n] {
			return false // 新计划要发一片旧计划**不打算发**的片 ⇒ 不是收敛
		}
		if !inOld[n] && inNew[n] {
			fewer++ // 新计划少发了一片(旧计划以为要发,实际服务端已接受)
		}
	}
	return fewer > 0
}

// selectionFromV3Meta 从 meta 里取回"重打包"需要的那一份选择。
func selectionFromV3Meta(meta *V3Meta) (Selection, string, []string, map[string]any) {
	sel := ContractDefaultSelection()
	if len(meta.Manifest.Effective) > 0 {
		parseSelection(meta.Manifest.Effective, &sel)
	}
	source := SelectionSourceFromOrdinal(meta.Manifest.Source)
	includes := meta.Manifest.UserIncludes
	if includes == nil {
		includes = []string{}
	}
	return sel, source, includes, meta.Manifest.Content
}

// cfgSliceHint 是重打包时的 partBytes 提示(续传路径不需要它做分组,只影响 staging 文件名与
// "单文件上限"的旁路判断;给一个不小于任何卷的保守值)。
func cfgSliceHint(plan *BackupPlan) int64 {
	var largest int64
	for _, p := range plan.Parts {
		if p.PlannedZipBytes > largest {
			largest = p.PlannedZipBytes
		}
		if p.RawBytes > largest {
			largest = p.RawBytes
		}
	}
	// 1.2 倍余量,避免"计划值恰好等于 partBytes 时被判 single_file_too_large"。
	hint := int64(float64(largest) * 1.2)
	if hint <= 0 {
		hint = SliceBytesDefault
	}
	return hint
}

// ---------------------------------------------------------------------------
// 初始化
// ---------------------------------------------------------------------------

// initBackup 发 `POST /api/v1/backups`(**T 域**):
//
//	单卷:`{server,name,sizeBytes,sha256,md5}`   —— 200/201 都算成功
//	多卷:`{server,name,sizeBytes(=Σ计划),parts:[{index,sizeBytes}]}` —— **不带 sha256/md5**
//
// ⚠ 这里用 client.Do 而不是 coreyun.CreateBackup:① 多分卷的 `parts[]` 键那个入口不支持;
// ② 413 要按 `error.code` 分派(part_too_large / parts_too_many / quota_exceeded)并读
// `details.remedy`,那需要**原始响应体**。回到水位/片大小时一律走 A 域的详情。
func (u *Uploader) initBackup(ctx context.Context, cfg UploadConfig, plan *BackupPlan,
	parts []PartPackage, declaredSize int64) (string, int64, string) {

	if declaredSize <= 0 {
		declaredSize = plan.TotalBytes
	}
	body := map[string]any{
		"server": cfg.ServerName, "name": cfg.DisplayName, "sizeBytes": declaredSize,
	}
	if plan.PartCount <= 1 {
		if len(parts) != 1 {
			return "", 0, "打包结果与计划不一致(单卷路径拿不到唯一的分卷)"
		}
		body["sha256"] = parts[0].SHA256
		body["md5"] = parts[0].MD5
	} else {
		list := make([]map[string]any, 0, len(parts))
		for _, p := range parts {
			list = append(list, map[string]any{"index": p.Index, "sizeBytes": p.SizeBytes})
		}
		body["parts"] = list
	}
	payload, _ := json.Marshal(body)
	resp := u.client.Do(ctx, http.MethodPost, coreyun.BaseTransfer, coreyun.PathBackups,
		cfg.Token, payload, nil, "application/json; charset=utf-8", JSONRequestTimeout)
	// ⚠ 文案必须按**真正用的基址**分域(init 走 T 域)⇒ 用 ErrorTextFor 而不是 MapErrorText:
	// 已知端点上的 404 只可能是"配错域/配错基址",报出来要指向传输基址。
	initText := func() string { return coreyun.ErrorTextFor(resp, coreyun.PathBackups, coreyun.BaseTransfer) }
	if resp.Status == 0 {
		return "", 0, ErrInitFailedPrefix + initText()
	}
	if txt := DispatchErrorText(ParseErrorInfo(resp), 0, PartDeclView{}, declaredSize); txt != "" {
		return "", 0, txt
	}
	if !coreyun.InitSucceeded(resp.Status) {
		return "", 0, ErrInitFailedPrefix + initText()
	}
	id := idFromInitBody(resp.Body)
	if !coreyun.ValidCloudID(id) {
		return "", 0, "server returned invalid id"
	}
	rawSlice := int64FromJSON(initField(resp.Body, "sliceSize"))
	if rawSlice <= 0 {
		rawSlice = int64FromJSON(initField(resp.Body, "chunkSize")) // 旧名回退
	}
	if cfg.SliceSizeOverride > 0 {
		rawSlice = cfg.SliceSizeOverride
	}
	sliceSize, sliceErr := ResolveSliceBytes(rawSlice)
	if sliceErr != "" {
		// 荒谬值 ⇒ **可执行错误**,不静默回退(裁决 §7-M7)。
		return "", 0, sliceErr
	}
	return id, sliceSize, ""
}

// initPart 发 `POST /api/v1/backups/{id}/parts/{i}/init`(**T 域**,卷号从 1 起)。
//
// 与 initBackup 同理用 client.Do:该端点要按 `error.code` 分派 409(part_size_conflict)与
// 413(part_too_large),那需要**原始响应体**里的 Details;coreyun.InitPart 的成功路径给了回执 map,
// 但错误路径把响应体换成了文案。
func (u *Uploader) initPart(ctx context.Context, token, id string, index int, sizeBytes int64,
	sha256Hex, md5Hex string) (map[string]any, coreyun.Response) {
	payload := map[string]any{"sizeBytes": sizeBytes, "sha256": sha256Hex}
	if md5Hex != "" {
		payload["md5"] = md5Hex
	}
	body, _ := json.Marshal(payload)
	path := coreyun.PathBackups + "/" + url.PathEscape(id) + "/parts/" +
		strconv.Itoa(index) + "/init"
	resp := u.client.Do(ctx, http.MethodPost, coreyun.BaseTransfer, path, token, body, nil,
		"application/json; charset=utf-8", JSONRequestTimeout)
	if !coreyun.InitSucceeded(resp.Status) {
		return nil, resp
	}
	var m map[string]any
	if err := json.Unmarshal(resp.Body, &m); err != nil {
		return nil, resp
	}
	return m, resp
}

// idFromInitBody 只从初始化回执里取 `id`(其余键一律以 A 域详情为权威)。
func idFromInitBody(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	return stringFromJSON(m["id"])
}

// initField 取一个初始化回执里的键(JSON 数字/整数都收)。
func initField(body []byte, key string) any {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil
	}
	return m[key]
}

// initSliceRaw 逐卷 init 回执里的 sliceSize/chunkSize(缺 ⇒ fallback)。
func initSliceRaw(receipt map[string]any, fallback int64) int64 {
	if receipt == nil {
		return fallback
	}
	if v := int64FromJSON(receipt["sliceSize"]); v > 0 {
		return v
	}
	if v := int64FromJSON(receipt["chunkSize"]); v > 0 {
		return v
	}
	return fallback
}

// ---------------------------------------------------------------------------
// 分片上传(两条路径共用)
// ---------------------------------------------------------------------------

type putTarget struct {
	ID         string
	Index      int // 0 = 整份 /content;>0 = parts/{i}/content
	ZipPath    string
	Size       int64 // 本卷/整份大小
	SliceSize  int64
	TotalAll   int64 // 整份大小(Content-Range 的 T 是本卷大小,TotalAll 只用于进度百分比)
	PartCount  int
	DoneBefore int64 // 本卷之前的已完成字节(进度用)
	// Watermark 是**服务端权威水位**:服务端已有本卷 [0,Watermark) 这一连续前缀。
	// 规划**绝不**把任何要发的分片起点排到它下面(见 planSlices 的不变式);
	// <=0 表示"服务端一片都没有"(全新卷)。
	Watermark int64
}

// sliceRange 是一个**要发**的物理分片:该卷内的字节区间 [First, First+Length)。
//
// No 是它所在的**片号**(从 1 起,按本次会话的 sliceSize 切的网格) —— 只用于本地
// 续传元数据的记帐(meta.doneSlices 一直是片号,不是偏移);真正发出去的区间由
// First/Length 决定:水位落在片中间时 First 会被**裁剪到水位**(见 planSlices)。
type sliceRange struct {
	No     int
	First  int64
	Length int64
}

// planSlices 是"这一卷还要发哪些分片"的**唯一规划算法**(单卷 v2 与多卷 v3 共用)。
//
// 输入:
//
//	size/sliceSize 本卷大小与本次会话的片大小(服务端权威;逐卷可能不同);
//	watermark      服务端权威水位 —— 服务端已有 [0,watermark) 的**连续前缀**;
//	knownDone      本地 meta 记的"客户端**亲眼看到**服务端接受过"的片号(可空)。
//
// 规则(顺序即优先级):
//
//	① 整片都落在水位之下(end <= watermark)⇒ **不发**:服务端已经有这些字节,
//	   重发是白传(真服务端对**同内容**重放回幂等 200;只有"同区间、不同内容"才是
//	   409 `chunk_conflict`,service.go:1296-1313);
//	② 水位落在片中间(first < watermark < end)⇒ 只发 [watermark,end):这一片被裁成
//	   "从水位起的短片"。**绝不**回退到 floor(watermark/sliceSize)*sliceSize ——
//	   那一段服务端早就有了,回退就是跨水位那个 500 internal(残余缺陷的根因);
//	③ 本地记过 knownDone 的整片 ⇒ 不发(本地见过 204;② 的裁剪优先于本条 ——
//	   本地记录与水位冲突时以水位为准,否则会留一个洞);
//	④ 其余 ⇒ 按原片区间发。
//
// 不变式:**任何要发的区间都满足 0 <= First 且 First >= watermark**(服务端只接受
// "偏移衔接水位/水位之后"的分片)。构造上必然成立;一旦被破坏就返回错误,调用方
// 一个字节都不发 —— 宁可响亮失败,也不用错位的分片去撞一个不可重试的 409。
//
// 裁剪后的短片仍然**协议合规**:Content-Range 只要求 `bytes <first>-<last>/<total>`
// 与"偏移衔接水位",从来没有"必须是 sliceSize 的整数倍"这一条(B2 §6.1);
// 服务端自己的写入口只查 ①片长 <= sliceMax ②offset 不越过 limit(见服务端实现
// ccgsl-cloudsave/internal/cloudsave/service.go writeChunkAt)。裁剪片的长度
// **永远不超过一个网格片**(<= sliceSize),所以也不会撞 chunk_too_large。
func planSlices(size, sliceSize, watermark int64, knownDone []int) ([]sliceRange, error) {
	if sliceSize <= 0 {
		return nil, fmt.Errorf("切片大小非法:%d", sliceSize)
	}
	if size < 0 {
		return nil, fmt.Errorf("卷大小非法:%d", size)
	}
	if watermark < 0 {
		return nil, fmt.Errorf("服务端水位为负:%d", watermark)
	}
	if watermark > size {
		return nil, fmt.Errorf("服务端水位 %d 超过卷大小 %d", watermark, size)
	}
	sliceCount := sliceCountOf(size, sliceSize)
	done := map[int]bool{}
	for _, n := range knownDone {
		if n > 0 {
			done[n] = true
		}
	}
	out := make([]sliceRange, 0, sliceCount)
	for n := 1; n <= sliceCount; n++ {
		first := int64(n-1) * sliceSize
		length := sliceSize
		if remaining := size - first; remaining < length {
			length = remaining
		}
		end := first + length
		if end <= watermark {
			continue // ① 整片已在水位之下
		}
		sendFirst, trimmed := first, false
		if watermark > first {
			sendFirst, trimmed = watermark, true // ② 水位落在片中间 ⇒ 从水位起发
		}
		if sendFirst < watermark {
			return nil, fmt.Errorf("规划出的第 %d 片起点 %d 低于服务端水位 %d(拒绝发送)",
				n, sendFirst, watermark)
		}
		if !trimmed && done[n] {
			continue // ③ 本地记过"服务端已接受"
		}
		out = append(out, sliceRange{No: n, First: sendFirst, Length: end - sendFirst})
	}
	return out, nil
}

// sliceEnd 是第 n 片(片号从 1 起)在该卷里的结束偏移(不含),即 min(n*sliceSize, size)。
func sliceEnd(n int, size, sliceSize int64) int64 {
	if n <= 0 || sliceSize <= 0 {
		return 0
	}
	end := int64(n) * sliceSize
	if end > size {
		return size
	}
	return end
}

// putSlices 逐片上传(片号从 1 起)。返回 (已上传字节, 失败原因串, 是否撞上 chunk_conflict)。
//
// ⚠ 第三个返回值只表示"服务端回的是 409 chunk_conflict"(续传路径据此做**一次**自愈重规划);
// 其余 409 码(sha_mismatch / part_state / session_lost / part_size_conflict 等)一律 false
// —— 它们不是"偏移落后于水位",而是**终态**(判据见 coreyun.TerminalConflictCode);
// 唯一保留可重试的 409 是 chunk_out_of_order(服务端的动作是"从 uploadedBytes 继续")。
//
// ⚠ 另有一条**片内**自愈(与上层的 chunk_conflict 自愈无关):服务端在缓冲写入路径上因
// 负偏移 Seek 报 500 internal「定位缓冲写入点失败」(coreyun.ChunkWatermarkStraddled),
// 说明水位在我们读它之后前进了 ⇒ 这一片重读一次水位、只补发水位之后的那一段,然后继续;
// 一片最多一次,不收敛就如实失败(WatermarkRaceText),绝不把同一个偏移重发成风暴。
//
// 发哪些片由 planSlices 唯一决定(t.Watermark 是不变式下界);这里只负责读字节、发、记帐。
//
// onSliceDone 是"重试/落盘"钩子(调用方更新续传元数据)。
func (u *Uploader) putSlices(ctx context.Context, cfg UploadConfig, t putTarget,
	doneSlices []int, uploadedBefore int64, progress ProgressFunc,
	onSliceDone func(uploadedBytes int64, doneSlices []int)) (int64, string, bool) {

	if t.SliceSize <= 0 {
		t.SliceSize = SliceBytesDefault
	}
	sliceCount := sliceCountOf(t.Size, t.SliceSize)
	ranges, planErr := planSlices(t.Size, t.SliceSize, t.Watermark, doneSlices)
	if planErr != nil {
		// 不变式被破坏 ⇒ 一个字节都不发(绝不把起点排到水位以下)。
		return uploadedBefore, "slice plan refused: " + planErr.Error(), false
	}
	doneBytes := uploadedBefore
	if doneBytes < t.Watermark {
		doneBytes = t.Watermark
	}
	for _, n := range doneSlices {
		if n <= 0 || n > sliceCount {
			continue
		}
		if end := sliceEnd(n, t.Size, t.SliceSize); end > doneBytes {
			doneBytes = end
		}
	}
	doneList := append([]int(nil), doneSlices...)

	f, err := os.Open(t.ZipPath)
	if err != nil {
		return doneBytes, "backup file missing: " + err.Error(), false
	}
	defer f.Close()

	reportUpload := func(phase string) {
		percent := percentOf(t.DoneBefore+doneBytes, t.TotalAll)
		detail := fmt.Sprintf("bytes=%d/%d", doneBytes, t.Size)
		if t.PartCount > 0 {
			detail += fmt.Sprintf(" part=%d/%d", maxInt(t.Index, 1), t.PartCount)
		}
		reportProgress(progress, phase, percent, detail)
	}
	reportUpload("upload")

	buf := make([]byte, 0)
	for _, r := range ranges {
		sliceNo := r.No
		sendFirst, length := r.First, r.Length
		// straddleRepaired:这一片是否已经用过"重读水位、裁到水位之后重发"的**唯一一次**机会。
		// 有界:一片最多重读一次(服务端水位若还在动,失败如实报出去,而不是无限重试)。
		straddleRepaired := false
		for {
			if err := ctx.Err(); err != nil {
				return doneBytes, ErrUserCancelled, false
			}
			if sendFirst < t.Watermark {
				// 双保险:规划器已经保证过,这里再钉一次(任何未来改动都不许绕过)。
				return doneBytes, fmt.Sprintf("slice plan refused: 第 %d 片起点 %d 低于服务端水位 %d",
					sliceNo, sendFirst, t.Watermark), false
			}
			if int64(cap(buf)) < length {
				buf = make([]byte, length)
			}
			chunk := buf[:length]
			if _, err := f.ReadAt(chunk, sendFirst); err != nil && err != io.EOF {
				return doneBytes, fmt.Sprintf("read slice %d failed: %v", sliceNo, err), false
			}

			resp, ok, gaveUp := u.putOneSlice(ctx, cfg, t, sendFirst, chunk, progress, func(pct, retryAfterSec int) {
				// 退避期间也把"在等服务端"报给界面(桌面端 phase=retry)。
				detail := fmt.Sprintf("bytes=%d/%d", doneBytes, t.Size)
				if t.PartCount > 0 {
					detail += fmt.Sprintf(" part=%d/%d", maxInt(t.Index, 1), t.PartCount)
				}
				if retryAfterSec > 0 {
					detail += fmt.Sprintf(" retryAfterSec=%d", retryAfterSec)
				}
				reportProgress(progress, "retry", pct, detail)
			})
			if ok {
				break
			}
			if gaveUp {
				return doneBytes, RateLimitText(resp.RetryAfterSec, 0, true), false
			}
			// ---- 跨水位(服务端 500 internal「定位缓冲写入点失败」):重读水位一次、裁剪重发 ----
			//
			// 判据逐字来自服务端源码(见 coreyun.ChunkWatermarkStraddled)。同一个偏移再发一次
			// **必然**再撞(负偏移是确定性的),所以这里既不做盲目重试,也不当网络抖动。
			if coreyun.ChunkWatermarkStraddled(resp.Status, resp.Body) {
				fresh, freshOK := u.refreshServerWatermark(ctx, cfg, t)
				if freshOK && fresh > sendFirst && fresh < sendFirst+length && !straddleRepaired {
					t.Watermark = fresh // 收紧不变式下界(水位单调前进)
					if t.Index <= 0 && doneBytes < fresh {
						doneBytes = fresh
					}
					length = r.First + r.Length - fresh
					sendFirst = fresh
					straddleRepaired = true
					reportUpload("upload") // 界面上的字节数如实前进到新水位
					continue
				}
				return doneBytes, WatermarkRaceText(ParseErrorInfo(resp), t.Index, sendFirst, fresh,
					straddleRepaired), false
			}
			if txt := DispatchErrorText(ParseErrorInfo(resp), t.Index, PartDeclView{}, t.Size); txt != "" {
				info := ParseErrorInfo(resp)
				return doneBytes, txt, info.Code == "chunk_conflict"
			}
			msg := errTextOf(resp)
			return doneBytes, fmt.Sprintf("slice %d upload failed: %s", sliceNo, msg), false
		}
		doneList = append(doneList, sliceNo)
		sort.Ints(doneList)
		if end := sendFirst + length; end > doneBytes {
			doneBytes = end
		}
		if onSliceDone != nil {
			onSliceDone(doneBytes, append([]int(nil), doneList...))
		}
		reportUpload("upload")
	}
	if err := ctx.Err(); err != nil {
		return doneBytes, ErrUserCancelled, false
	}
	return doneBytes, "", false
}

// refreshServerWatermark 重读一次服务端水位(详情是唯一权威)。
// 逐卷路径读 parts[] 里该卷的**可续传字节**(uploaded+buffered);整份路径读顶层 uploadedBytes。
// 越界读数不信任(TrustedUploadedBytes 口径)。读不到 ⇒ ok=false(调用方保留原失败)。
func (u *Uploader) refreshServerWatermark(ctx context.Context, cfg UploadConfig, t putTarget) (int64, bool) {
	if strings.TrimSpace(t.ID) == "" {
		return 0, false
	}
	detail, status, errText := u.client.FetchBackupDetail(ctx, cfg.Token, t.ID)
	if status != 200 || errText != "" {
		return 0, false
	}
	var raw int64
	if t.Index > 0 {
		raw = partWatermarkFromDetail(detail, t.Index)
	} else {
		raw = detail.UploadedBytes
	}
	trusted, ok := coreyun.TrustedUploadedBytes(raw, t.Size)
	return trusted, ok
}

// putOneSlice 发一个分片并应用重试政策。返回 (最后一次响应, 是否成功, 是否"退避超上限直接放弃")。
func (u *Uploader) putOneSlice(ctx context.Context, cfg UploadConfig, t putTarget,
	first int64, chunk []byte, progress ProgressFunc,
	onRetry func(percent, retryAfterSec int)) (coreyun.Response, bool, bool) {

	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = ChunkRetries
	}
	retryCap := cfg.RetryAfterCap
	if retryCap <= 0 {
		retryCap = RetryAfterSleepCapSec * time.Second
	}
	sleep := cfg.Sleep
	if sleep == nil {
		sleep = sleepInterruptible
	}
	attempt := func() coreyun.Response {
		if t.Index > 0 {
			return u.client.PutPartChunk(ctx, cfg.Token, t.ID, t.Index, int(first), t.Size, chunk)
		}
		return u.client.PutChunk(ctx, cfg.Token, t.ID, int(first), t.Size, chunk)
	}
	var last coreyun.Response
	for i := 0; i < maxAttempts; i++ {
		last = attempt()
		if coreyun.PutSucceeded(last.Status) {
			return last, true, false
		}
		if !chunkRetryable(last) {
			return last, false, false
		}
		if i == maxAttempts-1 {
			break
		}
		wait := chunkBackoff(i)
		if last.RetryAfterSec > 0 {
			serverWait := time.Duration(last.RetryAfterSec) * time.Second
			if serverWait > retryCap {
				// >20s ⇒ 不睡,直接放弃(可能是"每日额度重置"的小时级数字)。
				return last, false, true
			}
			wait = serverWait // 完全以服务端为准(不叠抖动)
		}
		if onRetry != nil {
			onRetry(percentOf(t.DoneBefore+first, t.TotalAll), last.RetryAfterSec)
		}
		if err := sleep(ctx, wait); err != nil {
			return last, false, false // ctx 取消 ⇒ 交给上层判"用户取消"
		}
	}
	return last, false, false
}

// chunkRetryable 与 coreyun 的判据**同源**(单一实现 coreyun.ChunkRetryable):
// 401/403 与 413 家族不可重试;409 除 chunk_out_of_order 外全部终态;503 里的终态码
// (磁盘/后端空间不足、单卷上限未配置)不可重试;500 里"跨水位负偏移 Seek"那一格不可重试;
// 429 可重试但必须退避;其余 5xx 与"没拿到响应"(status 0)可重试。
func chunkRetryable(resp coreyun.Response) bool { return coreyun.ChunkRetryable(resp) }

// DispatchErrorText 把一次失败响应按**服务端语义**分派成用户可见文案(单一口径)。
//
// 为什么需要它:分片 PUT、整份 init、逐卷 init、逐卷/整份 complete 的失败都要说话,
// 而 409/413/503/429 各有各的分派表。修复前只有 PUT 那一处做了分派(且 503 与 413 家族
// 各有缺口)⇒ 同一具响应在不同调用点得到完全不同的文案。
// 返回空串 ⇒ 不认识的形态,调用方用通用文案。
func DispatchErrorText(info ErrorInfo, partIndex int, decl PartDeclView, wantBytes int64) string {
	switch info.Status {
	case 409:
		return ConflictText(info, partIndex, decl, wantBytes)
	case 413:
		return TooLargeText(info, partIndex, wantBytes)
	case 503:
		return ServiceUnavailableText(info, partIndex)
	case 429:
		return RateLimitText(0, 0, true)
	}
	return ""
}

// chunkBackoff 是第 i 次(0 起)失败的退避:base×2^i,盖 max,再加 [0, jitter%] 抖动。
func chunkBackoff(i int) time.Duration {
	d := RetryBackoffBase
	for n := 0; n < i; n++ {
		d *= 2
		if d >= RetryBackoffMax {
			break
		}
	}
	if d > RetryBackoffMax {
		d = RetryBackoffMax
	}
	if RetryJitterPercent > 0 {
		jitterMax := int64(d) * int64(RetryJitterPercent) / 100
		if jitterMax > 0 {
			//nolint:gosec // 抖动不是安全用途(桌面端同口径)。
			d += time.Duration(pseudoRandInt63n(jitterMax))
		}
	}
	return d
}

// sleepInterruptible 是可中断等待(100ms 步进;ctx 取消 ⇒ 立刻返回)。
func sleepInterruptible(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return nil
		case <-tick.C:
		}
	}
}

// ---------------------------------------------------------------------------
// 片大小
// ---------------------------------------------------------------------------

// ResolveSliceBytes 复刻 resolveSliceBytes:服务端给的 sliceSize 是**权威值**,
// 解析结果**逐字照用**(唯一的两条边界见下 —— 没有"必须落在文档化的界内"这回事;
// 旧注释曾写"必须落在下界 64 KiB / 上界 64 MiB 之内",与桌面端实现不符,已更正)。
//
// **逐字照抄桌面端**(core/CCGSLCloudUpload.cpp:135-149 resolveSliceBytes,HEAD d77b7d1):
//
//	raw <= 0                ⇒ out = kDefaultChunkBytes(8 MiB)          ← 桌面端 :138-140
//	raw >  kMaxSliceBytesHardLimit(256 MiB) ⇒ 可执行错误 server_slice_too_large ← :142-146
//	其余(**包括 < 64 KiB 与 > 64 MiB**)⇒ out = raw,**原样使用**       ← :148-149
//
// 桌面端**没有**任何夹取:它的 kMinChunkBytes / kMaxChunkBytes(CCGSLCloudUpload.h:87-88)
// 是**死常量**(全仓 grep 只命中定义行),`std::clamp` 也从未用在片大小上。
// 桌面端还明确接受"服务端给超大片"的代价(CCGSLCloudUpload.cpp:53-60:单片整块进内存,
// "裁决 §7-M7 允许原样使用服务端值,这里如实标注这个代价")⇒ 上界同样不夹。
//
// 因此这里不夹取、不拒绝(除了 > 硬上限):服务端声明的片大小是**权威值**,
// 客户端只保证「偏移不小于服务端水位、且不超过卷尾」(B2 §6.1,末片允许不满);
// 真服务端在 offset < 水位时会在缓冲写入路径上因负偏移 Seek 报 500(见 ChunkWatermarkStraddled)。
// 硬上限之上的值连"整片进内存"都做不到 ⇒ 才给可执行错误。
func ResolveSliceBytes(raw int64) (int64, string) {
	if raw <= 0 {
		return SliceBytesDefault, ""
	}
	if raw > SliceBytesHardLimit {
		return 0, fmt.Sprintf(
			"server_slice_too_large: 服务端给的 sliceSize %d 字节超出本客户端上限 %d 字节;"+
				"请升级客户端或联系服务端管理员。", raw, SliceBytesHardLimit)
	}
	return raw, ""
}

func sliceCountOf(size, sliceSize int64) int {
	if size <= 0 || sliceSize <= 0 {
		return 0
	}
	return int((size + sliceSize - 1) / sliceSize)
}

// ---------------------------------------------------------------------------
// 错误分派(纯函数;以 code 为准,Details 只补数字)
// ---------------------------------------------------------------------------

// ErrorInfo 是错误包络里参与分派的字段(未知键一律忽略;缺失键优雅降级)。
type ErrorInfo struct {
	Status         int
	Code           string
	Message        string
	SizeBytes      int64
	PartBytes      int64
	MaxParts       int
	MaxBackupBytes int64
	Remedy         string
	QuotaBytes     int64
	UsedBytes      int64
	ReservedBytes  int64
	FreeBytes      int64
	RequiredBytes  int64
	MinFreeBytes   int64
	MountPath      string
	DeclaredBytes  int64
	ActualBytes    int64
	RequestedBytes int64
	UploadedBytes  int64
	PartIndex      int
	// Unfinished 是**旧假件**形状的 `unfinishedParts []int`(历史遗留,继续容忍)。
	Unfinished []int
	// UnfinishedParts 是服务端 `parts_incomplete` 的**真实**形状:
	// details.parts[] = [{index,state,uploadedBytes,sizeBytes}](server service.go:1991-2004,
	// 其中 uploadedBytes 是 uploaded+buffered)。
	UnfinishedParts []UnfinishedPart
	// ResetSupported / Recoverable 来自 session_lost 与 part_size_conflict 的 details
	// (server service.go:1120-1129,1073-1093)。三态:null(服务端没给)/true/false ——
	// "服务端没给"与"服务端说不能"必须区分开。
	ResetSupported *bool
	Recoverable    *bool
}

// UnfinishedPart 是 parts_incomplete 的 details.parts[] 的一项(server service.go:1991-2004)。
type UnfinishedPart struct {
	Index         int
	State         string
	UploadedBytes int64
	SizeBytes     int64
}

// ParseErrorInfo 解析一次失败响应(B2 §3.2 的包络;Details 平铺在 error 对象里)。
func ParseErrorInfo(resp coreyun.Response) ErrorInfo {
	info := ErrorInfo{Status: resp.Status}
	code, message := coreyun.EnvelopeOf(resp.Body)
	info.Code, info.Message = code, message
	var top map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &top); err != nil {
		return info
	}
	inner := top
	if raw, ok := top["error"]; ok {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err == nil {
			inner = m
		}
	}
	// details 可能是**嵌套**对象,也可能平铺在 error 里(两种都收)。
	fields := map[string]json.RawMessage{}
	for k, v := range inner {
		fields[k] = v
	}
	if raw, ok := inner["details"]; ok {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err == nil {
			for k, v := range m {
				fields[k] = v
			}
		}
	}
	getInt := func(k string) int64 {
		raw, ok := fields[k]
		if !ok {
			return 0
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return 0
		}
		return int64FromJSON(v)
	}
	info.SizeBytes = getInt("sizeBytes")
	info.PartBytes = getInt("partBytes")
	info.MaxParts = int(getInt("maxParts"))
	info.MaxBackupBytes = getInt("maxBackupBytes")
	info.QuotaBytes = getInt("quotaBytes")
	info.UsedBytes = getInt("usedBytes")
	info.ReservedBytes = getInt("reservedBytes")
	info.FreeBytes = getInt("freeBytes")
	info.RequiredBytes = getInt("requiredBytes")
	info.MinFreeBytes = getInt("minFreeBytes")
	info.DeclaredBytes = getInt("declaredBytes")
	info.ActualBytes = getInt("actualBytes")
	info.RequestedBytes = getInt("requestedBytes")
	info.UploadedBytes = getInt("uploadedBytes")
	info.PartIndex = int(getInt("partIndex"))
	if raw, ok := fields["remedy"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			info.Remedy = s
		}
	}
	if raw, ok := fields["mountPath"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			info.MountPath = s
		}
	}
	if raw, ok := fields["unfinishedParts"]; ok {
		var arr []int
		if json.Unmarshal(raw, &arr) == nil {
			info.Unfinished = arr
		}
	}
	// ---- details.parts[]:服务端 parts_incomplete 的真实形状(对象数组)----
	//
	// 为什么单列一个字段:它是"哪几卷还缺、各缺多少"的唯一机器可读来源
	// (server service.go:1991-2004)。我们历史上读的是 `unfinishedParts []int`
	// —— 服务端**从不**发这个键 ⇒ 卷号与状态永远丢失。
	if raw, ok := fields["parts"]; ok {
		var arr []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil {
			for _, item := range arr {
				p := UnfinishedPart{
					Index:     int(int64FromJSON(jsonAny(item["index"]))),
					State:     stringFromJSON(jsonAny(item["state"])),
					SizeBytes: int64FromJSON(jsonAny(item["sizeBytes"])),
				}
				// uploadedBytes 的口径与服务端一致(已推 + 已缓冲)。
				p.UploadedBytes = int64FromJSON(jsonAny(item["uploadedBytes"]))
				if _, hasBuffered := item["bufferedBytes"]; hasBuffered {
					p.UploadedBytes += int64FromJSON(jsonAny(item["bufferedBytes"]))
				}
				if p.Index > 0 {
					info.UnfinishedParts = append(info.UnfinishedParts, p)
				}
			}
		}
	}
	info.ResetSupported = getBoolPtr(fields["resetSupported"])
	info.Recoverable = getBoolPtr(fields["recoverable"])
	return info
}

// jsonAny 把 json.RawMessage 解成 any(解不出 ⇒ nil)。
func jsonAny(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

// getBoolPtr 解析一个三态布尔键:键在 ⇒ 指针(值以 JSON 真假为准);键不在/解不出 ⇒ nil。
func getBoolPtr(raw json.RawMessage) *bool {
	if len(raw) == 0 {
		return nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil
	}
	return &b
}

// TooLargeText 是 413 家族的用户可见文案(按 code 分派;Details 只补数字)。
func TooLargeText(info ErrorInfo, partIndex int, declaredBytes int64) string {
	who := subjectText(partIndex)
	declared := declaredBytes
	if declared <= 0 {
		declared = info.SizeBytes
	}
	sizeText := ""
	if declared > 0 {
		sizeText = fmt.Sprintf(" %d 字节", declared)
	}
	switch info.Code {
	case "part_too_large":
		s := "part_too_large: " + who + sizeText + "超过单卷上限 "
		if info.PartBytes > 0 {
			s += fmt.Sprintf("%d 字节", info.PartBytes)
		} else {
			s += "(服务端未给出具体值)"
		}
		s += ";这一卷/这一份需要缩小勾选范围或拆成多卷:请取消勾选「依赖库(libraries)/版本(versions)/核心 jar」," +
			"或改用「仅存档」模式后重试。"
		if lim := limitsSuffix(info); lim != "" {
			s += " " + lim
		}
		return s
	case "parts_too_many":
		s := "parts_too_many: 需要拆成更多分卷,超过服务端上限"
		if info.MaxParts > 0 {
			s += fmt.Sprintf(" %d 卷", info.MaxParts)
		}
		s += ";请增大单卷大小(取消勾选「依赖库/版本/核心 jar」)后重试。"
		if lim := limitsSuffix(info); lim != "" {
			s += " " + lim
		}
		return s
	case "quota_exceeded":
		s := "quota_exceeded: 云端配额不足"
		if info.RequiredBytes > 0 {
			s += fmt.Sprintf(",本次需要 %d 字节", info.RequiredBytes)
		}
		if info.UsedBytes > 0 {
			s += fmt.Sprintf(",已用 %d 字节", info.UsedBytes)
		}
		if info.ReservedBytes > 0 {
			s += fmt.Sprintf(",其它未完成上传已预留 %d 字节", info.ReservedBytes)
		}
		if info.QuotaBytes > 0 {
			s += fmt.Sprintf(",上限 %d 字节", info.QuotaBytes)
		}
		s += ";请先删除旧备份或清理未完成的备份后重试。"
		return s
	case "chunk_too_large":
		// 服务端:`contentLength > s.sliceMax` ⇒ 413(service.go:1250-1253)。
		// 它不是"配额",而是**单片超过服务端硬上限** —— 终态,重发同一片必再撞。
		s := "chunk_too_large: 本次分片 "
		if declared > 0 {
			s += fmt.Sprintf("%d 字节", declared)
		} else {
			s += "的大小"
		}
		s += " 超过服务端单个分片上限"
		if info.PartBytes > 0 {
			s += fmt.Sprintf(" %d 字节", info.PartBytes)
		}
		s += ";这是服务端自己的配置(硬上限)与它广告的分片大小不一致导致的," +
			"重发同一个分片不会成功 —— 请把服务端的单分片上限调到不小于它广告的 sliceSize," +
			"或升级/回退服务端版本后重试。本次上传已中止,本地分片清单已保留(下次按新上限续传)。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		return s
	case "file_too_large":
		// 服务端:整份声明超过服务端单包上限(Init 阶段,service.go:804-814)。
		s := "file_too_large: 这次要传的备份"
		if declared > 0 {
			s += fmt.Sprintf("约 %d 字节", declared)
		}
		s += " 超过服务端的单个备份包上限"
		if info.MaxBackupBytes > 0 {
			s += fmt.Sprintf(" %d 字节", info.MaxBackupBytes)
		}
		s += ";请缩小备份范围(取消勾选「依赖库(libraries)/版本(versions)/核心 jar」," +
			"或改用「仅存档」模式)后重试。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		return s
	case "too_large":
		// 服务端:请求体超过 64 KiB(httpx.go:155-161 的 DecodeJSON 守卫)。
		// 我们的 JSON 体都在 1 KiB 量级 ⇒ 命中它就是契约不一致(客户端缺陷),终态。
		s := "too_large: 请求体超过服务端上限(64 KiB)—— 这属于客户端与服务端的契约不一致," +
			"重试不会有变化;请更新客户端后重试。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		return s
	}
	return fallbackText(info, "这一步没有写入任何数据;请先把上面那句服务端原因处理掉再重试,"+
		"或点「继续上传」从服务端水位续传。")
}

// ServiceUnavailableText 是 503 家族的用户可见文案(按 code 分派)。
//
// 为什么单列一处:503 在服务端那边**不是一种错**,而是"服务端现在不行"的容器
// (api/backups.go:627-666 的 KindUnavailable),里面既有终态(磁盘/后端空间不足、
// 单卷上限没配置),也有真·暂时(并发闸门、后端网络抖动)。文案必须分开说,
// 并且把"这句话是给谁看的"讲清楚:磁盘满/配置错是**服务端管理员**的事,用户点多少次
// 「继续上传」都不会变(服务端自己的文案就是"请清理旧备份或扩容后再试")。
func ServiceUnavailableText(info ErrorInfo, partIndex int) string {
	who := subjectText(partIndex)
	switch info.Code {
	case "storage_low_space", "storage_quota_exceeded":
		s := info.Code + ": 服务端存储空间不足(" + who + "的字节没能写进存储)"
		if info.FreeBytes > 0 || info.RequiredBytes > 0 {
			s += fmt.Sprintf("(服务端可用 %d 字节,需要 %d 字节", info.FreeBytes, info.RequiredBytes)
			if info.MinFreeBytes > 0 {
				s += fmt.Sprintf(",安全垫 %d 字节", info.MinFreeBytes)
			}
			if info.MountPath != "" {
				s += ",挂载点 " + info.MountPath
			}
			s += ")"
		}
		s += "。**这不是本机的问题**:重试同一个分片不会改变服务端磁盘/后端的占用情况 —— " +
			"需要服务端管理员清理旧备份或扩容后,再点「继续上传」接着传。" +
			"本次上传已中止,本地分片清单已保留。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		return s
	case "part_bytes_unconfigured":
		s := "part_bytes_unconfigured: 服务端的「单分卷上限」没有配置(配置有误)," +
			"它拒绝在未知上限下接收数据;这是管理员要改的配置" +
			"(服务端 `CLOUDSAVE_STORAGE_PART_BYTES`),重试同一个请求不会改变结果。" +
			"请联系服务端管理员修好后,再点「继续上传」。" +
			"本次上传已中止(服务端在接收任何一个字节之前就拒绝了,没有产生任何数据)。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		return s
	case "too_many_uploads":
		return "too_many_uploads: 服务端上**本账号**同时进行的分片上传已达上限 —— " +
			"这是暂时性的(等其它上传结束后就会放行),请稍后点「继续上传」。" +
			"本次上传已中止,本地分片清单已保留。"
	case "storage_unreachable", "storage_error":
		return info.Code + ": 服务端的存储后端暂时不可用(网络/内部错误)—— " +
			"这是暂时性的,请稍后点「继续上传」重试。本次上传已中止,本地分片清单已保留。"
	case "storage_not_found", "storage_conflict", "storage_bad_request", "storage_unsupported",
		"storage_auth_failed":
		s := info.Code + ": 服务端的存储后端**确定性地**拒绝了这次写入" +
			"(对象缺失/同名冲突/参数不合法/后端不支持/后端鉴权失败)—— 重试同一个请求不会改变结果。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		s += "请联系服务端管理员核对存储后端状态后,再点「继续上传」。"
		return s
	case "storage_size_mismatch":
		// 终态判据见 coreyun.TerminalUnavailableCode:服务端在**已经成功的对象**上读出的大小
		// 与它自己的记账不符(server service.go:2442-2445 的"无法校准记账"、
		// :2537-2539 的"回捞的字节数不一致")⇒ 这是确定性结论,不是抖动。
		// 因此本分支**不许**给出"稍后重试"的建议(那会与自动重试判据自相矛盾)。
		s := "storage_size_mismatch: 服务端取回的对象大小/字节数与它自己的记账不一致" +
			"(分卷没有按声明的大小落盘,或远端对象的元数据与内容不符)—— " +
			"这是**确定性的**结论:重试同一个请求只会再读到同一个大小,不是暂时性抖动。"
		if info.Message != "" {
			s += "(服务端:" + info.Message + ")"
		}
		s += "请重新打包该分卷后重传;若反复出现,请联系服务端管理员核对该卷的远端对象。" +
			"本次上传已中止,本地分片清单已保留。"
		return s
	}
	return fallbackText(info, "服务端暂时不可用;请稍后点「继续上传」重试,或联系服务端管理员。")
}

// ConflictText 是 409 家族的用户可见文案(按 code 分派;末尾统一补状态码语义)。
func ConflictText(info ErrorInfo, partIndex int, decl PartDeclView, wantBytes int64) string {
	who := subjectText(partIndex)
	scope := "整份"
	if partIndex > 0 {
		scope = "该卷"
	}
	deleteAdvice := "请在备份列表里对这份备份点「放弃并删除」,然后重新上传" +
		"(云端已落的区间不可覆盖,继续重传同一个区间只会重复被拒)。"

	// part_size_conflict:Details 优先(服务端给了三个数字就用它的)。
	merged := PartDeclView{
		DeclaredOnServer: true,
		DeclaredBytes:    decl.DeclaredBytes,
		DeclaredSHA:      decl.DeclaredSHA,
	}
	if info.DeclaredBytes > 0 {
		merged.DeclaredBytes = info.DeclaredBytes
	}
	if info.RequestedBytes > 0 {
		wantBytes = info.RequestedBytes
	}
	driftRec := PartInitReceipt{UploadedBytes: info.UploadedBytes}

	var out string
	switch info.Code {
	case "part_size_conflict":
		out = partDeclChangedText(partIndex, merged, driftRec, wantBytes, info.Code)
	case "chunk_conflict":
		// ⚠ 这个码在**真服务端**上只有一种含义:同一**精确区间**曾被以**不同内容**接受过
		// (服务端 `writeChunkAt` 的幂等分支里用 `findChunk` 比对**首次声明**的 sha256,
		// 见 server internal/cloudsave/service.go:1303-1308,3403-3410)。
		// 相同内容重放走的是**幂等 200**,永远不会到这里。
		//
		// 所以这里的文案必须说"**别的字节 / 不可覆盖**",并给出唯一可执行的出路:
		// 放弃并删除这一份、重新上传整份。**不许**再写"云端已经收过了,点继续上传就行"
		// —— 那样说会把用户送进一条必然绕回来的路(区间不可覆盖,重传同一区间只会再被拒)。
		// 「水位已推进、同偏移重发」那一族属于 chunk_out_of_order(见下面那一支),
		// 两条文案不许互相串味。
		out = "chunk_conflict: 云端**这一段已经用别的字节收下了**" +
			"(同一个字节区间曾被以**不同内容**接受过,服务端记着它首次声明的 sha256)," +
			"而已落地的区间**不可覆盖** —— 服务端拒绝这次写入正是为了不污染已上传的数据。" +
			"这不是「水位没对齐」,也不是「云端已经收过同样的字节」:" +
			"同样的字节重发会被**幂等接受**,只有**内容不同**才会回这个码。"
		if info.Message != "" {
			out += "(服务端:" + info.Message + ")"
		}
		out += "。" + deleteAdvice +
			"也就是先「放弃并删除」这一份,再**重新上传整份**(或至少重传这一卷);" +
			"点「继续上传」不会解决它 —— 已落区间的字节改不了,重传同一区间只会再被拒一次。"
	case "parts_incomplete":
		// 服务端:details.parts[] 是**对象数组**,每项 {index,state,uploadedBytes,sizeBytes}
		// (server service.go:1991-2004)。文案必须点名卷号 + 各卷还差多少。
		extra := describeUnfinished(info)
		out = "parts_incomplete: 还有分卷未完成"
		if extra != "" {
			out += ":" + extra
		}
		out += ";请点「继续上传」把这些分卷传完,再试整份完成(本地分片清单已保留,会从服务端水位续传)。"
	case "completed_size_mismatch":
		out = fmt.Sprintf("completed_size_mismatch: 声明的总量 %d 字节与各分卷权威大小之和 %d 字节不一致;"+
			"这是客户端账目问题,请更新客户端后重试(或联系管理员)。",
			info.DeclaredBytes, info.ActualBytes) + deleteAdvice
	case "incomplete":
		out = "incomplete: " + who + "还没传完"
		if info.Message != "" {
			out += "(" + info.Message + ")"
		}
		out += ";请继续上传后重试(本地分片元数据已保留,下次从服务端水位续传)。"
	case "sha_mismatch", "sha256_mismatch", "storage_verify_failed":
		out = info.Code + ": " + scope + "校验与云端按实际收到字节算出的不一致"
		if info.Message != "" {
			out += "(服务端:" + info.Message + ")"
		}
		out += "。" + deleteAdvice
	case "chunk_out_of_order", "gap":
		// 真服务端:这个码是「偏移**越过**了当前可接续位置(uploadedBytes + buffered),
		// 中间有洞」(server service.go:1316-1319)。服务端的水位是**单调前进**的
		// ⇒ 出现它说明**水位已经推进到客户端这次起点之前**,客户端手上的 offset 已经过期。
		// 出路只有一条:从服务端的 `uploadedBytes` 接着传 —— 这正是「继续上传」会做的事。
		out = info.Code + ": 分片之间有缺口 —— 本次分片的起点**越过**了服务端当前可接续的位置" +
			"(服务端的水位 = `uploadedBytes`+`bufferedBytes`,它已经推进到这次起点之前了)"
		if info.Message != "" {
			out += "(服务端:" + info.Message + ")"
		}
		out += ";请点「继续上传」:客户端会先读服务端的 `uploadedBytes` 水位," +
			"再**从水位接着传**(水位落在片中间时只补发水位之后的那一小段)," +
			"不要求这次的分片起点;本地分片元数据已保留,不需要放弃重传。"
	case "chunk_sha_mismatch":
		out = "chunk_sha_mismatch: 某个分片的 sha256 与请求头声明不一致(客户端算错或传输被改);" +
			"已中止本次上传,本地分片元数据保留,可重试。"
	case "part_state", "invalid_state", "not_ready":
		out = info.Code + ": 云端状态机拒绝了这次操作"
		if info.Message != "" {
			out += "(" + info.Message + ")"
		}
		out += ";请刷新备份详情后重试;若这份备份已「就绪」说明它已经完成,不需要再传。"
	case "session_lost", "session_expired":
		// 服务端**故意**支持"重新 init 这一卷":会话已死 + 该卷还没有平台对象时,
		// `POST …/parts/{i}/init` 会**显式重置**这一卷(restarted:true、uploadedBytes:0),
		// 于是客户端从 0 重传**这一卷**即可,不必丢掉已经传完的其它卷
		// (server service.go:1073-1093 的 details.resetSupported;parts.go:327-361 的 D3 分支)。
		out = info.Code + ": 上传会话已在服务端失效(服务端重启/超时会丢掉未完成的上传会话)"
		if info.Message != "" {
			out += "(服务端:" + info.Message + ")"
		}
		switch {
		case info.ResetSupported != nil && *info.ResetSupported:
			out += ";服务端支持**只重置这一卷**(details.resetSupported=true):点「继续上传」即可 —— " +
				"客户端会重新 init 这一卷,服务端丢弃死会话的暂存并把水位归 0," +
				"随后从 0 重传**这一卷**,**不必放弃整份备份**(已经传完的其它卷都还在)。"
		case info.ResetSupported != nil && !*info.ResetSupported:
			out += ";服务端**不会**替客户端重置这一卷(details.resetSupported=false:该卷已经有云端对象," +
				"重置会丢掉唯一的对象引用)。" + deleteAdvice
		default:
			out += ";可行动作:① 先点「继续上传」—— 若服务端能重置这一卷(该卷还没有云端对象)," +
				"客户端会从 0 重传这一卷,其它已完成的卷不受影响;" +
				"② 若点了仍然失败,说明服务端不打算重置它(该卷已有云端对象)," + deleteAdvice
		}
	case "quota_exceeded":
		out = TooLargeText(info, partIndex, 0)
	case "ambiguous_part":
		out = "ambiguous_part: 多分卷备份整份下载不会被接受(只能逐卷下载)。"
	default:
		out = fallbackText(info, "云端拒绝了这次完成;可稍后重试,或对该备份点「放弃并删除」后重新上传。")
	}
	// 用户可见文案必须保留 HTTP 状态语义(既有断言靠 `err.find("409")`)。
	if info.Status > 0 && !strings.Contains(out, fmt.Sprintf("HTTP %d", info.Status)) {
		out += fmt.Sprintf("(服务端 %d)", info.Status)
	}
	return out
}

// ConflictOrDefault 在返回文案里补上"HTTP 状态"语义(调用点只拿到字符串时用)。
func ConflictOrDefault(status int, text string) string {
	if text == "" {
		return text
	}
	if status > 0 && !strings.Contains(text, fmt.Sprintf("HTTP %d", status)) &&
		!strings.Contains(text, fmt.Sprintf("(服务端 %d)", status)) {
		return text + fmt.Sprintf("(服务端 %d)", status)
	}
	return text
}

// wholeCompleteFailureText 是"整份 complete 失败"的用户可见文案(按 code 分派)。
//
// 为什么要分派:整份 complete 的失败里有 parts_incomplete(它带 details.parts[],
// 能点名哪几卷没传完)、completed_size_mismatch、quota_exceeded(命中即按删除处理并释放配额,
// service.go:2018-2026)等**各不相同的出路** —— 只给一句"HTTP 409 冲突"等于什么都没说。
func wholeCompleteFailureText(rec coreyun.CompleteReceipt, errText string) string {
	if txt := DispatchErrorText(ParseErrorInfo(coreyun.Response{Status: rec.Status, Body: rec.Body}),
		0, PartDeclView{}, 0); txt != "" {
		return txt
	}
	return ConflictOrDefault(rec.Status, errText)
}

// describeUnfinished 把 parts_incomplete 的 details 折成"第 2 卷(uploading,512/1024 字节)"
// 这样的人话。两种形状都认:服务端的对象数组(权威)与历史假件的 []int。
func describeUnfinished(info ErrorInfo) string {
	if len(info.UnfinishedParts) > 0 {
		parts := make([]string, 0, len(info.UnfinishedParts))
		for _, p := range info.UnfinishedParts {
			s := fmt.Sprintf("第 %d 卷", p.Index)
			detail := []string{}
			if p.State != "" {
				detail = append(detail, p.State)
			}
			if p.SizeBytes > 0 {
				detail = append(detail, fmt.Sprintf("%d/%d 字节", p.UploadedBytes, p.SizeBytes))
			}
			if len(detail) > 0 {
				s += "(" + strings.Join(detail, ",") + ")"
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, "、")
	}
	if len(info.Unfinished) > 0 {
		parts := make([]string, 0, len(info.Unfinished))
		for _, i := range info.Unfinished {
			parts = append(parts, fmt.Sprintf("第 %d 卷", i))
		}
		return strings.Join(parts, "、")
	}
	return ""
}

// partIncompleteExhaustedText 是"客户端按服务端水位补发过了、服务端仍说这一卷不齐"
// 的**真话**(修复前这里只有一句"请点继续上传",而重复同一个请求永远得到同一个 409)。
//
// 它明确三件事:① 已经补发过(不是没试);② 这是服务端记录与实际字节不一致(通常是服务端
// 重启/存储异常),重试同一个动作不会有变化;③ 可行动作是稍后重试(服务端恢复后)或放弃重传。
func partIncompleteExhaustedText(partIndex int, serverTotal, wantBytes int64) string {
	who := subjectText(partIndex)
	s := "incomplete: " + who + "在服务端仍不齐"
	if wantBytes > 0 {
		s += fmt.Sprintf("(服务端只认下 %d/%d 字节)", serverTotal, wantBytes)
	} else if serverTotal > 0 {
		s += fmt.Sprintf("(服务端只认下 %d 字节)", serverTotal)
	}
	s += ";客户端已经按服务端的水位补发过一次,但仍未收敛 —— " +
		"这通常说明**服务端的记录与实际字节不一致**(服务端重启/存储异常后水位与对象脱钩)," +
		"重复点「继续上传」不会有变化。请稍后(等服务端恢复)再试;" +
		"若持续如此,只能对这份备份点「放弃并删除」后重新上传。本地分片清单已保留。"
	return s
}

// WatermarkRaceText 是"服务端在本次上传期间反复推进同一卷的水位、我们按新水位补发仍被拒"
// 的文案(命中条件 = 服务端 500 internal「定位缓冲写入点失败」,见
// coreyun.ChunkWatermarkStraddled)。
//
// 机理必须说清:服务端在写缓冲时用 `offset - uploadedBytes` 定位,offset 落在水位**之下**
// 时它是负数 ⇒ Seek 报错 ⇒ 500(server service.go:1480-1490,3414-3432)。也就是说
// "客户端手上的 offset 已经过期",唯一有意义的动作是重读水位后从新水位接着发。
func WatermarkRaceText(info ErrorInfo, partIndex int, sliceFirst, newWatermark int64,
	replanned bool) string {

	s := fmt.Sprintf("%s%s(HTTP %d 服务端内部错误 [%s]):这一片的起点 %d 已经**低于**服务端当前可接续位置",
		subjectText(partIndex), "分片跨水位", info.Status, info.Code, sliceFirst)
	if newWatermark > 0 {
		s += fmt.Sprintf(" %d", newWatermark)
	}
	s += "(服务端在缓冲写入路径上因负偏移定位失败 —— 这是它那条分支的固有形状)。" +
		"含义:在客户端读水位与发这一片之间,**水位被推进了**(同一台服务器上还有另一次上传," +
		"或上一次请求的迟到响应)。"
	if replanned {
		s += "客户端已重读水位并只补发水位之后的那一段,仍被服务端拒绝 ⇒ 已停止重试(不会把同一个偏移再发一遍)。"
	} else {
		s += "客户端已尝试重读水位,但没能收敛(详情读不到,或水位仍在反复前进)⇒ 已停止重试。"
	}
	s += "请稍后点「继续上传」:它会先读服务端的最新水位再从那里接着传;" +
		"若同一台服务器上还有另一台机器/另一次上传在传同一份备份,请先停掉它。"
	if info.Message != "" {
		s += "(服务端:" + info.Message + ")"
	}
	return s
}

// RateLimitText 复刻 cloudRateLimitText(429 的用户可见文案)。
func RateLimitText(retryAfterSec, waitedMs int, gaveUp bool) string {
	s := "rate_limited: 服务端请求过于频繁(429)"
	if retryAfterSec > 0 {
		s += fmt.Sprintf(",服务端建议等待 %d 秒", retryAfterSec)
	}
	if waitedMs > 0 {
		s += fmt.Sprintf(";本客户端已等待 %d 秒后重试", waitedMs/1000)
	}
	if gaveUp {
		if retryAfterSec > RetryAfterSleepCapSec {
			s += fmt.Sprintf(";这个等待时间过长(超过本客户端单次可等待的 %d 秒上限),"+
				"已停止自动重试 —— 请稍后手动重试(点「继续上传」)。", RetryAfterSleepCapSec)
		} else {
			s += ";重试后仍被限流,已停止自动重试 —— 请稍后再试(点「继续上传」)。"
		}
	} else {
		s += ";正在等待后重试。"
	}
	return s
}

func limitsSuffix(info ErrorInfo) string {
	parts := []string{}
	if info.MaxParts > 0 {
		parts = append(parts, fmt.Sprintf("服务端最多 %d 卷", info.MaxParts))
	}
	if info.MaxBackupBytes > 0 {
		parts = append(parts, fmt.Sprintf("单份上限 %d 字节", info.MaxBackupBytes))
	}
	if info.Remedy != "" {
		parts = append(parts, "服务端建议 "+info.Remedy)
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, ";") + ")"
}

func fallbackText(info ErrorInfo, advice string) string {
	out := fmt.Sprintf("HTTP %d %s", info.Status, coreyun.StatusText(info.Status))
	if info.Status == 0 {
		out = "网络不可达"
	}
	if info.Code != "" {
		out += " [" + info.Code + "]"
	}
	if info.Message != "" {
		out += ":" + info.Message
	}
	return out + ";" + advice
}

func subjectText(partIndex int) string {
	if partIndex > 0 {
		return fmt.Sprintf("第 %d 卷", partIndex)
	}
	return "这一份"
}

// partDeclChangedText 是"重新打包的卷 ≠ 首次声明"的用户可见文案(桌面端第 12 次构建的
// cloudPartDeclChangedText)。code 非空 ⇒ 文案以它开头(服务端 409 那条路);
// 空 ⇒ 前缀 `part_declared_size_changed:`(客户端自己停下、init 回了 200 那条路)。
func partDeclChangedText(partIndex int, decl PartDeclView, rec PartInitReceipt,
	wantBytes int64, code string) string {
	who := subjectText(partIndex)
	s := "part_declared_size_changed: "
	if code != "" {
		s = code + ": "
	}
	s += who + "的声明大小与服务端已记下的不一致"
	if decl.DeclaredBytes > 0 || wantBytes > 0 {
		s += "(服务端 "
		if decl.DeclaredBytes > 0 {
			s += fmt.Sprintf("%d", decl.DeclaredBytes)
		} else {
			s += "(未给出)"
		}
		s += " 字节,本次重新打包 "
		if wantBytes > 0 {
			s += fmt.Sprintf("%d", wantBytes)
		} else {
			s += "(未知)"
		}
		s += " 字节"
		if rec.UploadedBytes > 0 {
			s += fmt.Sprintf(",该卷已上传 %d 字节", rec.UploadedBytes)
		}
		s += ")"
	}
	s += ";本次 init 回执的状态:restarted="
	if rec.ResetEvidence {
		s += "true"
	} else {
		s += "false"
	}
	s += fmt.Sprintf("、uploadedBytes=%d", rec.UploadedBytes)
	if rec.SizeEchoPresent {
		s += fmt.Sprintf("、sizeBytes=%d", rec.SizeEchoBytes)
		if rec.SizeEchoBytes != wantBytes {
			s += "(与本次声明不同)"
		}
	} else {
		s += "、回执里没有 sizeBytes"
	}
	if rec.SessionExisted {
		s += "、sessionExisted=true"
	}
	s += "(即:服务端没有按本次声明重置这一卷)"
	s += " ⇒ 这一卷不能续传,本次**一个分片都没发**。"
	s += "这一卷的内容已变化,需要放弃该备份后重新上传:请在备份列表里对这份备份点「放弃并删除」,然后重新上传。"
	return s
}

// partContentDriftText 是"大小相同、内容标识不同"这条路上的文案(只能明确失败,不许发)。
func partContentDriftText(partIndex int, decl PartDeclView, pkg PartPackage) string {
	short := func(s string) string {
		if len(s) > 12 {
			return s[:12]
		}
		if s == "" {
			return "?"
		}
		return s
	}
	return fmt.Sprintf("part_content_changed: 第 %d 卷重新打包出来的内容标识(sha256 前 12 位 %s)"+
		"与**首次声明**时的内容标识(%s)不一致,而两次打包的字节数相同(%d 字节)—— "+
		"服务端按大小看不出任何异常,同一区间却会用不同字节覆盖(会被服务端 409 chunk_conflict 拒掉)。"+
		"请先「放弃并删除」这份备份,再重新上传。",
		partIndex, short(pkg.SHA256), short(decl.DeclaredSHA), pkg.SizeBytes)
}

// errTextOf 是 coreyun.Response 的一行可读文案(网络不可达与服务端拒绝必须可区分)。
func errTextOf(resp coreyun.Response) string {
	if resp.Status == 0 {
		if resp.Err != nil {
			return "网络请求失败: " + resp.Err.Error()
		}
		return "网络请求失败"
	}
	return coreyun.MapErrorText(resp.Status, resp.Body)
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func (u *Uploader) tempRoot(cfg UploadConfig) string {
	if cfg.TempRootOverride != "" {
		return cfg.TempRootOverride
	}
	return CloudBackupTempDir(cfg.DataDir)
}

func reportProgress(fn ProgressFunc, phase string, percent int, detail string) {
	if fn == nil {
		return
	}
	defer func() { _ = recover() }() // 界面侧的小毛病不许打断上传
	if percent > 100 {
		percent = 100
	}
	if percent < -1 {
		percent = -1
	}
	fn(phase, percent, detail)
}

func percentOf(done, total int64) int {
	if total <= 0 {
		return 0
	}
	p := int(done * 100 / total)
	if p > 100 {
		p = 100
	}
	if p < 0 {
		p = 0
	}
	return p
}

func partDetail(done, total int64, index, partCount int, suffix string) string {
	detail := fmt.Sprintf("bytes=%d/%d", done, total)
	if partCount > 0 {
		detail += fmt.Sprintf(" part=%d/%d", index, partCount)
	}
	if suffix != "" {
		detail += " " + suffix
	}
	return detail
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// pseudoRandInt63n 是 [0,n) 的**非安全**随机数(抖动专用;桌面端同口径:
// 种子 = 时间 ^ attempt×2654435761u ^ sliceNo×40503u)。
func pseudoRandInt63n(n int64) int64 {
	if n <= 0 {
		return 0
	}
	x := uint64(time.Now().UnixNano())
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	v := int64(x % uint64(n))
	if v < 0 {
		v = -v
	}
	return v
}
