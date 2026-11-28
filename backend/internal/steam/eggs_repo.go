// 本文件实现「egg 清单来自 Gitee 资源仓库、按平台取、每次打开 Steam 页实时抓取」。
//
// 仓库结构:<repo>/eggs/<platform>/ 下的 egg-*.json 即该平台的可用集合(平台划分就是
// 目录层级);eggs-full-bundle.json 是平台整包,形如 {"files": {文件名: egg JSON}};
// PLATFORM-MANIFEST.csv 是权威平台表(file_name + linux/windows/macos = yes|no,每行一个
// egg)。egg 文件内部**没有** platform 字段。
//
// Gitee 访问要点:
//   - raw 直链对单文件返回 302 到签名直链 raw.giteeusercontent.com,必须跟随重定向;
//   - `raw.gitee.com` 这个主机**不解析**,能用的只有 gitee.com/<owner>/<repo>/raw/<ref>/<path>;
//   - 平台整包(raw)会被内容审查拦成 **451**(macos 整包仍 200):Gitee 侧 WAF/风控的行为,
//     不是仓库结构问题;
//   - gitee API(/api/v5/repos/…/contents/)**匿名一律 403**(全面风控),只能当最后手段,
//     并且要短超时 + 熔断。
//
// 抓取顺序:raw 整包 → 逐文件 raw(主兜底,文件名由 PLATFORM-MANIFEST.csv 给出)→ API 整包 →
// 上次成功结果(内存/落盘缓存)→ 内嵌兜底(//go:embed all:eggs 的旧结构快照,见 eggs.go)。
// 缓存优先:启动时先用落盘缓存出列表;后台刷新时 manifest 未变化且距上次逐文件校验不到
// eggFullSweepInterval,只花一个条件请求就认账(见 tryReuseIfUnchanged)。
// 任何一步失败都**不改变已有列表**,只记录 error 供前端给可读提示;覆盖率与时延写进
// EggStatus(前端「清单:…」那一行)与日志。
package steam

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// eggRepoRawBase / eggRepoAPIBase 是仓库基址。
//
// 是 var 而不是 const,只为单测能把「真实 giteeFetcher」指向 httptest 假源
// (见 eggs_repo_fallback_test.go);生产路径从不改写它们。
var (
	eggRepoRawBase = "https://gitee.com/shanghai-xinchuang-and-network/ccgsl-egg/raw/master/"
	eggRepoAPIBase = "https://gitee.com/api/v5/repos/shanghai-xinchuang-and-network/ccgsl-egg/contents/"
)

const (
	// eggRepoBranch 是 raw/API 使用的分支名(仓库默认分支)。
	eggRepoBranch = "master"

	// eggBundleFile 是平台整包文件名。
	eggBundleFile = "eggs-full-bundle.json"
	// eggManifestFile 是权威平台表(平台划分的交叉校验来源)。
	eggManifestFile = "PLATFORM-MANIFEST.csv"
	// eggSupplementFile 是补充的 wine/proton egg 落盘文件名(见 supplementWindowsEggs)。
	eggSupplementFile = "eggs-windows-supplement.json"
	// eggCacheMetaFile 是缓存元信息文件名。
	eggCacheMetaFile = "meta.json"

	// eggFetchTimeout 单次抓取(含整包 base64 下载)的总超时。
	eggFetchTimeout = 25 * time.Second
	// eggSupplementTimeout 是「wine/proton 补充」抓取自己的预算(与主清单并行,
	// 失败不影响主清单)。
	eggSupplementTimeout = 18 * time.Second
	// eggBundleAPITimeout 是「整包走 API」这一步的独立短超时:API 匿名 403 是常态,
	// 而它只是最后手段。
	eggBundleAPITimeout = 6 * time.Second
	// eggListDirAPITimeout 是「API 目录清单」这一步的独立短超时(同上,最后手段)。
	eggListDirAPITimeout = 4 * time.Second
	// eggBundleMaxBytes 整包体积上限(linux 整包 723KB;API base64 后约 965KB)。
	eggBundleMaxBytes = 16 << 20
	// eggHTTPMaxRedirects 限制重定向跳数(gitee → raw.giteeusercontent.com 是 1 跳)。
	eggHTTPMaxRedirects = 5

	// eggMinSyncInterval 是两次成功同步之间的最小间隔(15 秒;同一页面内的并发触发
	// 由单飞 r.syncing 合并)。
	eggMinSyncInterval = 15 * time.Second
	// eggMinFailureInterval 是失败后的重试节流(60 秒)。
	eggMinFailureInterval = 60 * time.Second

	// eggPerFileLimit 逐个 raw 回退时最多拉多少个文件(防目录异常膨胀打爆请求)。
	eggPerFileLimit = 200
	// eggPerFileConcurrency 是逐个 raw 回退的并发上限(主清单与 wine/proton 补充
	// **共用**同一个闸门,故这也是对 gitee 的总并发);再高有被 gitee 限流的风险,故定在 8。
	eggPerFileConcurrency = 8
	// eggPerFileTimeout 单个 egg 文件的下载超时(含重试)。
	eggPerFileTimeout = 10 * time.Second
	// eggPerFileMaxRetries 是单文件**瞬时**失败的额外重试次数(451/404 不重试:
	// 那是确定性拦截,重试只会更慢还更容易被风控)。
	eggPerFileMaxRetries = 2
	// eggRetryBaseDelay 是重试退避基数(指数递增 + 抖动)。
	eggRetryBaseDelay = 150 * time.Millisecond
	// eggPerFileMinCoverage 逐个回退至少要拿到「预期文件数」的这个比例,否则判定失败。
	eggPerFileMinCoverage = 0.8
	// eggSupplementMinCoverage 是「wine/proton 补充」的覆盖度阈值(见 supplementWindowsEggs)。
	eggSupplementMinCoverage = 0.6
	// eggMinExpectedFiles 预期文件数的下限(低于它说明目录清单本身不可信)。
	eggMinExpectedFiles = 3
	// eggRawBundleBlockTTL 是「raw 整包被内容审查(451/404)拦住」后的短期免试窗口:
	// 窗口内不再重复试这条路(同一 URL 重试只会更慢)。
	eggRawBundleBlockTTL = 10 * time.Minute
	// eggFileBlockTTL 是「单个 egg 文件被 451/404 拦住」后的免试窗口(按 平台/文件名 记)。
	eggFileBlockTTL = 30 * time.Minute
	// eggAPIBreakTTL 是「API 匿名 403(风控)」后的熔断窗口:窗口内**已有可用清单**时
	// 连最后手段那一次 API 请求也跳过(冷启动仍然试一次,短超时)。
	eggAPIBreakTTL = 30 * time.Minute

	// eggFreshSkipWindow 是「manifest 未变化就不用逐文件扫」的最短间隔:缓存优先 +
	// 增量刷新的核心(见 tryReuseIfUnchanged)。
	eggFreshSkipWindow = 2 * time.Minute
	// eggFullSweepInterval 是「不管 manifest 有没有变,最多隔多久做一次逐文件增量校验」的上限。
	// 防止仓库只改 egg 内容、不改 PLATFORM-MANIFEST.csv 时清单永远陈旧。
	eggFullSweepInterval = 10 * time.Minute
	// eggManifestCacheTTL 是 manifest 在同一次同步内的共享窗口(主清单与补充抓取并行,
	// 不该各拉一遍 CSV)。
	eggManifestCacheTTL = 10 * time.Second

	// eggCacheDirName 是数据目录下的缓存子目录。
	eggCacheDirName = "SteamEggs"
	// eggMaxErrText 是给用户看的失败原因长度上限(逐文件失败时原始 err 是上百条 URL)。
	eggMaxErrText = 400
)

// eggRepoUserAgent 与 icon.go 的取图 UA 保持一致(部分 CDN/WAF 对空 UA 不友好)。
const eggRepoUserAgent = "Mozilla/5.0 CCGSL-Linux/1.0 (Steam)"

// errEggStructureChanged 表示仓库结构变了(能拉到文件,但内容不是预期结构)。
// 调用方必须保留旧清单并给出可读提示,不能静默兜底。
var errEggStructureChanged = errors.New("仓库结构已变化")

// errEggNetwork 表示「请求本身失败」(连不上/超时/走了不通的代理…)。
// 单独分类是为了让调用方只探测一个文件就能判定整条链路不通,直接放弃逐个回退。
var errEggNetwork = errors.New("网络不可用")

// errEggNotModified 表示「整包与上次成功抓的完全一样」(HTTP 304)。
// 调用方据此跳过整包下载与解析(仓库没变时最省的一次同步)。
var errEggNotModified = errors.New("整包未变化(304)")

// errEggHTTPStatus 承载非 200 的 HTTP 状态码(451 内容审查 / 403 限流 / 404 …)。
type errEggHTTPStatus struct {
	Code int
	Msg  string
}

func (e errEggHTTPStatus) Error() string { return e.Msg }

func classifyFetchErr(err error) error {
	if err == nil {
		return nil
	}
	var st errEggHTTPStatus
	if errors.As(err, &st) {
		return err // 有真实 HTTP 状态码:交给调用方按码判断
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errEggNetwork) {
		return fmt.Errorf("%w: %v", errEggNetwork, err)
	}
	low := strings.ToLower(err.Error())
	for _, kw := range []string{"dial tcp", "connection refused", "i/o timeout", "no such host",
		"proxyconnect", "tls handshake", "eof", "connection reset", "network is unreachable"} {
		if strings.Contains(low, kw) {
			return fmt.Errorf("%w: %v", errEggNetwork, err)
		}
	}
	return err
}

// fetchErrUnrecoverable 判断「整包这一步的失败」是否意味着后续逐个回退也没戏。
//
// 451/403/404/429 只针对那个大文件,单文件仍可能拿到,必须继续回退;网络不可达 / 5xx
// 则是整条链路的问题,回退只会白等。
func fetchErrUnrecoverable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errEggNetwork) {
		return true
	}
	var st errEggHTTPStatus
	if errors.As(err, &st) {
		switch st.Code {
		case http.StatusUnavailableForLegalReasons, http.StatusForbidden,
			http.StatusNotFound, http.StatusTooManyRequests:
			return false
		}
		return st.Code >= 500
	}
	return false
}

// eggRepoPlatform 返回当前运行平台在仓库里的目录名。
// linux/windows 与 runtime.GOOS 同名;darwin 对应仓库的 macos 目录。
//
// 环境变量 CCGSL_EGG_PLATFORM 可覆盖(开发/测试用:例如在 macOS 上开发时想看
// Linux 的清单)。取值含路径分隔符/空格时忽略,避免被当成路径穿越。
func eggRepoPlatform(goos string) string {
	if override := strings.ToLower(strings.TrimSpace(os.Getenv("CCGSL_EGG_PLATFORM"))); override != "" {
		if !strings.ContainsAny(override, "/\\ .") {
			return override
		}
	}
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "darwin":
		return "macos"
	default:
		return strings.ToLower(strings.TrimSpace(goos))
	}
}

// EggStatus 是清单来源与新鲜度(供前端展示「清单:仓库(刚刚同步)」这类文案)。
type EggStatus struct {
	Platform string `json:"platform"` // 当前平台目录(linux)
	Source   string `json:"source"`   // repo=本次从仓库拉到 / cache=上次成功结果 / embedded=内嵌兜底
	// UpdatedAt 是这份清单的数据时间(成功抓取时刻;内嵌兜底为零值)。
	UpdatedAt time.Time `json:"updated_at"`
	SyncedAt  time.Time `json:"synced_at"` // 最近一次同步尝试结束的时刻
	Stale     bool      `json:"stale"`     // 数据不是本次抓取的最新结果
	Syncing   bool      `json:"syncing"`   // 后台正在抓取
	Count     int       `json:"count"`     // 该平台的 egg 文件数
	Games     int       `json:"games"`     // 解析出的游戏条数(去重后,含补充条目)
	Manifest  bool      `json:"manifest"`  // 是否用 PLATFORM-MANIFEST.csv 交叉校验过
	// Note 是给用户看的一句话(正常时是来源说明,失败时是完整可读原因)。
	Note string `json:"note"`
	// Error 是最近一次抓取失败的原因(可读中文,空表示没有失败)。
	Error string `json:"error"`
	// Rev 每次**接受**一份新清单时自增,前端据此判断是否需要重新拉列表。
	Rev uint64 `json:"rev"`
	// SHA 是整包/清单的内容标识(Gitee blob sha),便于核对「仓库是不是又变了」。
	SHA string `json:"sha"`

	// ---- 可观测性:这一次同步到底走了哪条路、覆盖率多少、花了多久 ----
	//
	// CoverageGot/CoverageWant 是「拿到/预期」的 egg 文件数(整包成功时两者相等);
	// 整包被 451 拦、按单文件回退时用户能一眼看出有没有缺条。
	CoverageGot  int `json:"coverage_got"`
	CoverageWant int `json:"coverage_want"`
	// Reused 是**沿用上次缓存内容**的文件数(304 未变化,或被 451/404 拦住但本地有旧副本)。
	Reused int `json:"reused"`
	// ElapsedMs 是最近一次同步的耗时(含补充抓取)。
	ElapsedMs int64 `json:"elapsed_ms"`
	// Path 是本次清单实际走的抓取路径:raw-bundle | raw-per-file | api-bundle |
	// unchanged(manifest 未变,沿用缓存) | cache | embedded。
	Path string `json:"path"`
	// Degraded 是降级说明(例如「整包 HTTP 451(内容审查) → 已按单文件回退」);空表示没降级。
	Degraded string `json:"degraded"`
}

// eggRegistryData 是一份清单快照(不可变;替换用 atomic.Pointer)。
type eggRegistryData struct {
	platform string
	source   string // repo | cache | embedded
	files    map[string]json.RawMessage
	games    []Game // 解析 + 平台过滤(+ wine/proton 补充)后的 egg 游戏
	updated  time.Time
	manifest bool
	sha      string
	rev      uint64
	// windowsFiles 是补充进来的 wine/proton egg 数(不计入 count)。
	windowsFiles int

	// ---- 增量刷新与可观测性(与 eggCacheMeta 一一对应,落盘后重启仍可显示) ----
	coverageGot  int
	coverageWant int
	reused       int
	elapsedMs    int64
	path         string
	degraded     string
	// etags 是「文件名 → 单文件 raw 的弱 ETag」:下次同步带 If-None-Match,
	// 仓库没变的文件直接 304(不重下正文)。
	etags map[string]string
	// manifestETag/manifestSHA 是 PLATFORM-MANIFEST.csv 的 ETag 与内容指纹:
	// 未变化时本轮不必逐文件校验(见 tryReuseIfUnchanged)。
	manifestETag string
	manifestSHA  string
	// manifestBytes 是落盘缓存下来的 manifest 正文:重启后条件请求拿到 304 时
	// 不必再下一次 57KB(见 manifestForSync)。
	manifestBytes []byte
	// fullSweepAt 是最近一次「覆盖全平台的抓取」(整包或逐文件扫)的时刻。
	fullSweepAt time.Time
}

// eggCacheMeta 是落盘缓存的元信息(与整包同目录的 meta.json)。
type eggCacheMeta struct {
	Platform     string    `json:"platform"`
	FetchedAt    time.Time `json:"fetched_at"`
	Source       string    `json:"source"`
	SHA          string    `json:"sha"`
	Files        int       `json:"files"`
	ManifestUsed bool      `json:"manifest_used"`
	FileNames    []string  `json:"file_names"`
	// Supplemental 是补充进来的 wine/proton egg 名(见 supplementWindowsEggs)。
	Supplemental []string `json:"supplemental,omitempty"`

	// 增量刷新所需的状态(全部可缺省:老缓存读回来就是空,不影响正确性)。
	ETags        map[string]string `json:"etags,omitempty"`
	ManifestETag string            `json:"manifest_etag,omitempty"`
	ManifestSHA  string            `json:"manifest_sha,omitempty"`
	FullSweepAt  time.Time         `json:"full_sweep_at,omitempty"`
	// 可观测性(重启后仍能显示「上一轮覆盖率/时延」)。
	CoverageGot  int    `json:"coverage_got,omitempty"`
	CoverageWant int    `json:"coverage_want,omitempty"`
	Reused       int    `json:"reused,omitempty"`
	ElapsedMs    int64  `json:"elapsed_ms,omitempty"`
	Path         string `json:"path,omitempty"`
	Degraded     string `json:"degraded,omitempty"`
}

// eggLimiter 是「带上限的并发闸门」:主清单与 wine/proton 补充**共用**同一个实例,
// 保证对 gitee 的总并发不超过 eggPerFileConcurrency(单平台并发再叠加会把自己打成限流)。
type eggLimiter struct{ sem chan struct{} }

// newEggLimiter 建一个并发上限为 n 的闸门(n < 1 时按 1 处理)。
func newEggLimiter(n int) *eggLimiter {
	if n < 1 {
		n = 1
	}
	return &eggLimiter{sem: make(chan struct{}, n)}
}

// acquire 取一个名额(ctx 取消时立即返回,不占着名额干等)。
func (l *eggLimiter) acquire(ctx context.Context) error {
	if l == nil {
		return nil
	}
	select {
	case l.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release 归还名额(多余的归还会被丢弃,不会把闸门放大)。
func (l *eggLimiter) release() {
	if l == nil {
		return
	}
	select {
	case <-l.sem:
	default:
	}
}

// eggRegistry 是全局单例:egg 游戏的读取路径(SearchGames/GameByAppID/Games)全部经过它。
type eggRegistry struct {
	dir      string
	platform string

	// limiter 是逐个 raw 抓取的共享并发闸门(见 eggLimiter)。
	limiter *eggLimiter

	mu      sync.Mutex // 保护 syncing / lastTry
	syncing bool
	// syncingFlag 与 syncing 同步维护,供无锁的状态读取(见 syncingAtomic)。
	syncingFlag atomic.Bool
	lastTry     time.Time

	state atomic.Pointer[eggRegistryData]
	rev   atomic.Uint64
	// lastNames 是上次成功同步时**逐文件回退用过的**文件清单(按平台;目录清单/CSV
	// 都拉不到时的首选回退)。
	nameMu    sync.Mutex
	lastNames map[string][]string
	// bundleSHA 是上次整包的 blob sha:下次抓取带 If-None-Match,仓库没变就是 304,
	// 不必重下 700KB。
	bundleSHA string
	// rawBundleBlocked 记录「raw 整包被 451/404 拦住」的平台与时间(见 eggRawBundleBlockTTL)。
	rawBundleBlocked map[string]eggBlockInfo
	// fileBlocked 记录「单个 egg 文件被 451/404 拦住」的 平台/文件名 → 免试窗口
	// (确定性的拦截,重试只是浪费请求)。
	fileBlocked map[string]eggBlockInfo
	// apiBlockedAt 是 API 匿名 403(风控)的熔断截止时间(见 eggAPIBreakTTL)。
	apiBlockedAt time.Time
	// manifestCache 是一次同步内共享的 manifest(主清单与补充抓取并发,不该各拉一遍)。
	manifestCache eggManifestCache

	// freshSkipWindow / fullSweepInterval 是增量刷新窗口(零值取包级常量;测试可缩短)。
	freshSkipWindow   time.Duration
	fullSweepInterval time.Duration

	// statusErr / statusNote / statusSynced 是最近一次抓取的结局(成功时 err 为空)。
	statusMu     sync.Mutex
	statusErr    string
	statusNote   string
	statusSynced time.Time

	// onChange 在**接受**新清单后被调用(测试用来等待后台抓取结束)。
	onChange func()
	// stopped 关闭后抓取不再落盘(测试收尾,避免后台 goroutine 往已删除的 TempDir 写)。
	stopped chan struct{}
}

// eggBlockInfo 是「这条路/这个文件被拦住了」的记录(免试截止时间 + 原因)。
type eggBlockInfo struct {
	until  time.Time
	reason string
	// allowReuse 表示「可以沿用本地旧副本」:451 是**内容审查**(文件还在,只是不让取),
	// 沿用旧副本能让列表不缺条;404 是文件真没了,沿用会把已删除的条目留在列表里,
	// 所以不允许。
	allowReuse bool
}

// eggManifestCache 缓存一次同步内的 manifest(短 TTL:主清单要文件名与交叉校验,
// wine/proton 补充要 runs_windows_binary_via 列,两条线并行)。
type eggManifestCache struct {
	mu   sync.Mutex
	man  []byte
	etag string
	sha  string
	at   time.Time
}

// eggDefaultLimiter 是注册表没设 limiter 时的兜底闸门(生产路径由 newEggRegistry 设置)。
var eggDefaultLimiter = newEggLimiter(eggPerFileConcurrency)

// newEggRegistry 建一个注册表(并发闸门与窗口在这里统一初始化)。
func newEggRegistry(dir, platform string) *eggRegistry {
	return &eggRegistry{
		dir:      dir,
		platform: platform,
		limiter:  newEggLimiter(eggPerFileConcurrency),
	}
}

// EggFetcher 抽象「从资源仓库按路径取文件」,便于单测注入可控失败/结构变化。
type EggFetcher interface {
	// RawText 走 raw 直链(必须跟随重定向:gitee raw 对单文件返回 302)。
	RawText(ctx context.Context, path string) ([]byte, error)
	// APIContents 走 gitee API contents(返回内容与 blob sha;大文件是 base64)。
	APIContents(ctx context.Context, path string) ([]byte, string, error)
	// ListDir 列出某目录下的文件名(type=file)。
	ListDir(ctx context.Context, dir string) ([]string, error)
}

// eggConditionalFetcher 是**可选**能力:带 If-None-Match 的 raw 请求,并把响应的
// ETag 一起返回(增量刷新靠它把没变的文件认成 304)。
//
// 单独抽一个接口而不是加进 EggFetcher:老替身/老实现不必改就能继续用,
// 不实现时退化成无条件请求(只是省不了流量)。
type eggConditionalFetcher interface {
	RawTextConditional(ctx context.Context, path, etag string) ([]byte, string, error)
}

// EggFetcherFuncs 是 EggFetcher 的函数式实现(测试注入用;nil 字段表示该路径总是失败)。
type EggFetcherFuncs struct {
	RawTextFunc     func(ctx context.Context, path string) ([]byte, error)
	APIContentsFunc func(ctx context.Context, path string) ([]byte, string, error)
	ListDirFunc     func(ctx context.Context, dir string) ([]string, error)
	// RawTextConditionalFunc 是可选的条件请求实现(不设时退化为 RawTextFunc)。
	RawTextConditionalFunc func(ctx context.Context, path, etag string) ([]byte, string, error)
}

func (f EggFetcherFuncs) RawText(ctx context.Context, path string) ([]byte, error) {
	if f.RawTextFunc == nil {
		return nil, errors.New("未注入 RawText")
	}
	return f.RawTextFunc(ctx, path)
}

// RawTextConditional 实现可选接口 eggConditionalFetcher;没注入条件实现时退化为
// 无条件请求(ETag 返回空串,调用方就不会写进缓存)。
func (f EggFetcherFuncs) RawTextConditional(ctx context.Context, path, etag string) ([]byte, string, error) {
	if f.RawTextConditionalFunc != nil {
		return f.RawTextConditionalFunc(ctx, path, etag)
	}
	b, err := f.RawText(ctx, path)
	return b, "", err
}

func (f EggFetcherFuncs) APIContents(ctx context.Context, path string) ([]byte, string, error) {
	if f.APIContentsFunc == nil {
		return nil, "", errors.New("未注入 APIContents")
	}
	return f.APIContentsFunc(ctx, path)
}

func (f EggFetcherFuncs) ListDir(ctx context.Context, dir string) ([]string, error) {
	if f.ListDirFunc == nil {
		return nil, errors.New("未注入 ListDir")
	}
	return f.ListDirFunc(ctx, dir)
}

var (
	// eggRegistryInited 保证只有首次 InitEggRegistry 生效(用 atomic.Bool 以便测试重置)。
	eggRegistryInited atomic.Bool
	eggRegistryPtr    atomic.Pointer[eggRegistry]
	// eggFetcherOverride 是测试注入的抓取实现(生产为 nil)。
	// 用 atomic.Pointer[EggFetcher] 而不是 atomic.Value:nil 可以原样存回,
	// 不必整体改写这个变量(整体赋值与并发 Load 之间是数据竞态)。
	eggFetcherOverride atomic.Pointer[EggFetcher]
)

func fetcher() EggFetcher {
	if p := eggFetcherOverride.Load(); p != nil && *p != nil {
		return *p
	}
	return giteeFetcher{}
}

// InitEggRegistry 用数据目录初始化注册表(幂等;首次调用生效)。
// 由 steam.New(dataDir) 调用,因此用到 Manager 的场景(HTTP/MCP)都会走上仓库抓取。
func InitEggRegistry(dataDir string) {
	if !eggRegistryInited.CompareAndSwap(false, true) {
		return
	}
	initEggRegistry(dataDir)
}

// initEggRegistry 立即创建注册表并从落盘缓存恢复上次成功结果(未命中则内嵌兜底)。
// 不做网络请求:首个页面请求不会被远端拖慢。
func initEggRegistry(dataDir string) *eggRegistry {
	reg := newEggRegistry(dataDir, eggRepoPlatform(runtime.GOOS))
	reg.state.Store(loadEggCache(dataDir, reg.platform))
	eggRegistryPtr.Store(reg)
	return reg
}

// eggRegistryInstance 返回全局注册表(未初始化时为 nil,调用方走内嵌兜底)。
func eggRegistryInstance() *eggRegistry { return eggRegistryPtr.Load() }

// eggGamesFromRegistry 返回当前清单里的 egg 游戏(注册表为空时走内嵌兜底)。
func eggGamesFromRegistry() []Game {
	if d := eggRegistryInstance().snapshot(); d != nil {
		return d.games
	}
	return eggGamesEmbedded()
}

func EggStatusNow() EggStatus {
	reg := eggRegistryInstance()
	if reg == nil {
		return EggStatus{Platform: eggRepoPlatform(runtime.GOOS), Source: "embedded", Stale: true,
			Note: "清单:内嵌兜底(尚未初始化)"}
	}
	// 锁序约定:只允许「先 statusMu 再 mu」。statusSnapshot 里先取 statusMu,快照是 atomic,无需加锁。
	return reg.statusSnapshot()
}

// statusSnapshot 返回一份状态快照(自己加锁:statusErr/statusNote/statusSynced 由
// runRefresh 在 statusMu 下写,读取必须持同一把锁,否则是数据竞态)。
func (r *eggRegistry) statusSnapshot() EggStatus {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	return r.statusLocked()
}

// statusLocked 组装状态(调用方持有 statusMu)。
func (r *eggRegistry) statusLocked() EggStatus {
	d := r.snapshot()
	st := EggStatus{Platform: r.platform, Syncing: r.syncingAtomic()}
	if d != nil {
		st.Source = d.source
		st.UpdatedAt = d.updated
		st.Count = len(d.files)
		st.Games = len(d.games)
		st.Manifest = d.manifest
		st.SHA = d.sha
		st.Rev = d.rev
		st.CoverageGot = d.coverageGot
		st.CoverageWant = d.coverageWant
		st.Reused = d.reused
		st.ElapsedMs = d.elapsedMs
		st.Path = d.path
		st.Degraded = d.degraded
	}
	st.Stale = st.Source != "repo"
	st.Error = r.statusErr
	st.SyncedAt = r.statusSynced
	st.Note = r.statusNote
	if st.Note == "" {
		st.Note = defaultEggNote(st)
	}
	return st
}

// defaultEggNote 给出「清单:仓库(刚刚同步)/ 缓存(时间)/ 内嵌兜底」这一句来源说明,
// 成功后**顺带**带上覆盖率与时延(以及降级原因):用户看这一行就知道「整包被 451、
// 已按单文件回退、拿到 87/89、花了 6.2 秒」。
func defaultEggNote(st EggStatus) string {
	switch st.Source {
	case "repo":
		base := "清单:仓库(" + eggRelativeTime(st.UpdatedAt) + ")"
		if detail := eggDetailText(st); detail != "" {
			return base + " · " + detail
		}
		return base
	case "cache":
		return "清单:缓存(" + eggWhenText(st.UpdatedAt) + ")"
	default:
		return "清单:内嵌兜底(未从仓库同步)"
	}
}

// eggDetailText 拼「覆盖率 + 时延 + 降级原因」(都缺省时返回空串)。
func eggDetailText(st EggStatus) string {
	parts := []string{}
	if st.CoverageWant > 0 {
		parts = append(parts, fmt.Sprintf("覆盖 %d/%d", st.CoverageGot, st.CoverageWant))
	}
	if st.ElapsedMs > 0 {
		parts = append(parts, eggElapsedText(st.ElapsedMs))
	}
	if st.Degraded != "" {
		parts = append(parts, st.Degraded)
	}
	return strings.Join(parts, " · ")
}

// eggElapsedText 把毫秒格式化(<1s 用毫秒,否则用秒)。
func eggElapsedText(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1f 秒", float64(ms)/1000)
}

// refreshNote 生成失败提示里那句「当前显示的是缓存版本(时间)」。
func (r *eggRegistry) refreshNote(err error) string {
	if err == nil {
		return ""
	}
	d := r.snapshot()
	src := "内嵌版本"
	when := eggWhenText(time.Time{})
	if d != nil {
		when = eggWhenText(d.updated)
		switch d.source {
		case "repo":
			src = "仓库版本"
		case "cache":
			src = "缓存版本"
		}
	}
	return "egg 清单刷新失败:" + err.Error() + ",当前显示的是" + src + "(" + when + ")"
}

// eggRelativeTime 把时间格式化(刚刚/xx 分钟前/具体时间)。
func eggRelativeTime(t time.Time) string {
	if t.IsZero() {
		return "未知时间"
	}
	d := time.Since(t)
	switch {
	case d < 90*time.Second:
		return "刚刚同步"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前同步", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前同步", int(d.Hours()))
	default:
		return t.Local().Format("2006-01-02 15:04") + " 同步"
	}
}

// eggWhenText 把时间写成「2026-09-18 00:21」;零值返回「未知时间」。
func eggWhenText(t time.Time) string {
	if t.IsZero() {
		return "未知时间"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// EnsureEggRefresh 按需启动一次后台抓取(去抖 + 单飞合并)。
// 返回 true 表示本次真的启动了抓取。
func EnsureEggRefresh(reason string) bool {
	reg := eggRegistryInstance()
	if reg == nil {
		// 未初始化(纯包级调用):用当前目录兜底初始化一次。
		InitEggRegistry(".")
		if reg = eggRegistryInstance(); reg == nil {
			return false
		}
	}
	return reg.TriggerRefresh(reason)
}

// TriggerRefresh 按节流策略启动一次后台抓取。
func (r *eggRegistry) TriggerRefresh(reason string) bool {
	r.mu.Lock()
	if r.syncing {
		r.mu.Unlock()
		return false // 已在抓取:合并掉(同一页面重复刷新不会打出第二次请求)
	}
	now := time.Now()
	r.statusMu.Lock()
	failed := r.statusErr != ""
	r.statusMu.Unlock()
	interval := eggMinSyncInterval
	if failed {
		interval = eggMinFailureInterval
	}
	if !r.lastTry.IsZero() && now.Sub(r.lastTry) < interval {
		r.mu.Unlock()
		return false
	}
	r.syncing = true
	r.syncingFlag.Store(true)
	r.lastTry = now
	r.mu.Unlock()

	r.statusMu.Lock()
	r.statusSynced = now
	r.statusMu.Unlock()

	go r.runRefresh(reason)
	return true
}

// runRefresh 执行一次抓取:成功则整体替换清单并落盘;失败则保留旧清单。
func (r *eggRegistry) runRefresh(reason string) {
	defer func() {
		r.mu.Lock()
		r.syncing = false
		r.mu.Unlock()
		r.syncingFlag.Store(false)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), eggFetchTimeout)
	defer cancel()

	start := time.Now()

	// 缓存优先:已有可用清单、且 manifest 未变化、且距上次逐文件校验不到上限时,
	// 本轮只花一个条件请求就认账(页面早就有列表,不必再空转十几秒)。
	if ok, detail := r.tryReuseIfUnchanged(ctx); ok {
		elapsed := time.Since(start).Milliseconds()
		r.finishStatus(nil, elapsed)
		log.Printf("steam: egg 清单未变化(%s)(%s, 平台 %s, %s, 耗时 %dms)",
			detail, reason, r.platform, r.coverageText(), elapsed)
		return
	}

	// 主清单与「wine/proton 补充」并行抓:各自有独立预算,失败互不牵连。
	var meta eggCacheMeta
	var extra []Game
	var rawExtra map[string]json.RawMessage
	var suppNames []string
	var files map[string]json.RawMessage
	var err error

	var sMeta eggCacheMeta
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sctx, scancel := context.WithTimeout(context.Background(), eggSupplementTimeout)
		defer scancel()
		// 补充抓取写**自己的** meta(不能与主线程写的主 meta 竞争),
		// 拿到补充文件名/ETag 后由主线程合并。
		extra, rawExtra = r.supplementWindowsEggs(sctx, &sMeta)
		suppNames = sMeta.Supplemental
	}()

	files, meta, err = r.fetchPlatformEggs(ctx)
	wg.Wait()
	meta.Supplemental = suppNames
	// windows 文件的 ETag 也落进主 meta(否则每次同步都要把 27 个候选重下一遍正文)。
	if len(sMeta.ETags) > 0 {
		if meta.ETags == nil {
			meta.ETags = map[string]string{}
		}
		for k, v := range sMeta.ETags {
			meta.ETags[k] = v
		}
	}

	var notModified bool
	switch {
	case errors.Is(err, errEggNotModified):
		// 仓库内容与上次完全相同:清单已经是这个版本,把来源标成 repo 即可。
		notModified = true
		err = r.markFresh()
	case err == nil:
		err = r.applyFetched(files, meta, extra, rawExtra)
		// 补充失败(但主清单没问题)只在日志里说明,不影响本次同步成功。
		if err == nil && len(extra) == 0 && meta.Supplemental == nil {
			log.Printf("steam: 本轮没拿到 wine/proton 补充(列表里不含这些游戏),主清单已更新")
		}
	}
	elapsed := time.Since(start)
	// 整包 304 这条路不改内容,但「本轮耗时」必须刷新:否则页面上会一直显示上一轮的秒数。
	if notModified && err == nil {
		r.setSnapshotElapsed(elapsed.Milliseconds())
	}

	r.statusMu.Lock()
	r.statusSynced = time.Now()
	note := r.refreshNote(err)
	if err != nil {
		// 给用户看的原因**限长**:逐文件失败时 err 可能是上百条 URL 的流水账。
		r.statusErr = capText(err.Error(), eggMaxErrText)
	} else {
		r.statusErr = ""
	}
	r.statusNote = note
	r.statusMu.Unlock()

	if err != nil {
		log.Printf("steam: egg 清单刷新失败(%s, 平台 %s, 耗时 %dms): %v —— 保留上次成功的清单",
			reason, r.platform, elapsed.Milliseconds(), err)
		return
	}
	if notModified {
		log.Printf("steam: egg 清单未变化(整包 304)(%s, 平台 %s, %s, 耗时 %dms)",
			reason, r.platform, r.coverageText(), elapsed.Milliseconds())
		return
	}
	log.Printf("steam: egg 清单已刷新(%s, 平台 %s, %s + 补充 %d 个, 路径 %s, 耗时 %dms%s)",
		reason, r.platform, r.coverageText(), len(meta.Supplemental), eggPathText(meta.Path),
		elapsed.Milliseconds(), eggDegradedLog(meta))
}

// finishStatus 把「本轮成功」的结局写进状态(失败路径另有分支)。
func (r *eggRegistry) finishStatus(err error, elapsedMs int64) {
	r.statusMu.Lock()
	r.statusSynced = time.Now()
	r.statusErr = ""
	if err != nil {
		r.statusErr = capText(err.Error(), eggMaxErrText)
	}
	r.statusNote = r.refreshNote(err)
	r.statusMu.Unlock()
	// 数据时间与耗时:把本轮「确认过」的事实写进快照(内容不变)。
	if d := r.snapshot(); d != nil && elapsedMs > 0 {
		next := *d
		next.updated = time.Now()
		next.source = "repo"
		next.elapsedMs = elapsedMs
		r.state.Store(&next)
	}
}

// setSnapshotElapsed 只刷新「本轮耗时」(不动内容、不动 rev):
// 整包 304 / manifest 未变这类「内容没变」的轮次也要让页面上的秒数跟着更新。
func (r *eggRegistry) setSnapshotElapsed(ms int64) {
	d := r.snapshot()
	if d == nil || ms <= 0 {
		return
	}
	next := *d
	next.elapsedMs = ms
	r.state.Store(&next)
}

// coverageText 拼「覆盖 87/89」这样的短文案(供日志)。
func (r *eggRegistry) coverageText() string {
	d := r.snapshot()
	if d == nil || d.coverageWant == 0 {
		return "覆盖率未知"
	}
	reuse := ""
	if d.reused > 0 {
		reuse = fmt.Sprintf(", 沿用缓存 %d 个", d.reused)
	}
	return fmt.Sprintf("覆盖 %d/%d(%.1f%%%s)", d.coverageGot, d.coverageWant,
		float64(d.coverageGot)*100/float64(d.coverageWant), reuse)
}

func eggPathText(path string) string {
	switch path {
	case "":
		return "未知"
	case "raw-bundle":
		return "整包(raw)"
	case "raw-per-file":
		return "单文件(raw)"
	case "api-bundle":
		return "整包(API,最后手段)"
	case "unchanged":
		return "未变化(manifest 未变)"
	default:
		return path
	}
}

// eggDegradedLog 拼日志里的降级后缀(没降级就是空串)。
func eggDegradedLog(meta eggCacheMeta) string {
	if meta.Degraded == "" {
		return ""
	}
	return ", 降级: " + meta.Degraded
}

// tryReuseIfUnchanged 是「缓存优先 + 增量刷新」的闸门:手上已有可用清单时,
// 只要 PLATFORM-MANIFEST.csv 没变(条件请求 304,或内容指纹一致)、且距上次逐文件校验
// 不到 fullSweepInterval,就直接把现有清单认成「仓库最新」,不再逐文件扫一遍。
//
// 返回 (true, 说明) 表示本轮已认账;false 表示要继续走真实抓取。
func (r *eggRegistry) tryReuseIfUnchanged(ctx context.Context) (bool, string) {
	d := r.snapshot()
	if d == nil || len(d.games) == 0 || len(d.files) == 0 {
		return false, "" // 没有可用的清单:必须真抓
	}
	if d.source == "embedded" {
		return false, "" // 内嵌兜底不是仓库内容
	}
	if age := time.Since(d.updated); age > r.skipWindow() {
		return false, "" // 太久没同步:老老实实抓一轮
	}
	// 逐文件校验的上限:仓库可能只改 egg 内容、不改 manifest,超过上限必须扫一遍。
	if !d.fullSweepAt.IsZero() && time.Since(d.fullSweepAt) > r.sweepInterval() {
		return false, ""
	}
	if d.manifestSHA == "" {
		return false, "" // 没有 manifest 指纹就没法证明「没变」
	}
	man, _, err := r.manifestForSync(ctx)
	if err != nil {
		return false, ""
	}
	if eggSHA256(man) != d.manifestSHA {
		return false, "" // manifest 变了:走真实抓取(逐文件带 ETag 增量)
	}
	next := *d
	next.updated = time.Now()
	next.path = "unchanged"
	next.elapsedMs = 0
	next.source = "repo"
	next.rev = r.rev.Add(1)
	r.state.Store(&next)
	if r.onChange != nil {
		r.onChange()
	}
	return true, fmt.Sprintf("manifest 未变, 距上次逐文件校验 %s",
		durationText(time.Since(d.fullSweepAt)))
}

// skipWindow 返回「manifest 未变就不用逐文件扫」的窗口(测试可缩短)。
func (r *eggRegistry) skipWindow() time.Duration {
	if r.freshSkipWindow > 0 {
		return r.freshSkipWindow
	}
	return eggFreshSkipWindow
}

// sweepInterval 返回「逐文件校验」的最长间隔(测试可缩短)。
func (r *eggRegistry) sweepInterval() time.Duration {
	if r.fullSweepInterval > 0 {
		return r.fullSweepInterval
	}
	return eggFullSweepInterval
}

// durationText 把时长说成「42s / 3m12s」。
func durationText(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
}

// markFresh 在「整包 304 未变化」时把现有清单重新标记为本次从仓库确认过的最新版本:
// 不改动内容,只更新数据时间与来源,并推进 rev。
func (r *eggRegistry) markFresh() error {
	d := r.snapshot()
	if d == nil || len(d.games) == 0 {
		return errors.New("整包未变化,但没有可用的现有清单")
	}
	next := *d
	next.source = "repo"
	next.updated = time.Now()
	next.rev = r.rev.Add(1)
	next.path = "unchanged"
	r.state.Store(&next)
	if r.onChange != nil {
		r.onChange()
	}
	return nil
}

// applyFetched 把抓取结果解析成游戏并原子替换清单;同时把整包与元信息落盘。
func (r *eggRegistry) applyFetched(files map[string]json.RawMessage, meta eggCacheMeta,
	extra []Game, rawExtra map[string]json.RawMessage) error {
	games, count, err := parseEggFilesForPlatform(r.platform, files, meta.ManifestUsed)
	if err != nil {
		return err
	}
	games = mergeSupplemental(games, extra)

	rev := r.rev.Add(1)
	updated := meta.FetchedAt
	if updated.IsZero() {
		updated = time.Now()
	}
	data := &eggRegistryData{
		platform: r.platform, source: "repo", files: files, games: games,
		updated: updated, manifest: meta.ManifestUsed, sha: meta.SHA, rev: rev,
		windowsFiles: len(meta.Supplemental),
		coverageGot:  meta.CoverageGot, coverageWant: meta.CoverageWant,
		reused: meta.Reused, elapsedMs: meta.ElapsedMs, path: meta.Path,
		degraded: meta.Degraded, etags: meta.ETags,
		manifestETag: meta.ManifestETag, manifestSHA: meta.ManifestSHA,
		fullSweepAt: meta.FullSweepAt,
	}
	r.state.Store(data)
	if r.isStopped() {
		return nil // 测试已收尾:不往被清理的目录里写
	}
	r.saveCache(files, meta, count, rawExtra)
	if r.onChange != nil {
		r.onChange()
	}
	return nil
}

// saveCache 把整包(与补充清单)写到 <data>/SteamEggs/<platform>/(原子写;失败只记日志)。
func (r *eggRegistry) saveCache(files map[string]json.RawMessage, meta eggCacheMeta, count int,
	rawExtra map[string]json.RawMessage) {
	dir := r.cacheDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("steam: egg 清单缓存目录创建失败(%s): %v", dir, err)
		return
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	bundle, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		log.Printf("steam: egg 清单序列化失败: %v", err)
		return
	}
	if err := eggWriteAtomic(filepath.Join(dir, eggBundleFile), bundle); err != nil {
		log.Printf("steam: egg 清单写入失败(%s): %v", filepath.Join(dir, eggBundleFile), err)
		return
	}
	if len(rawExtra) > 0 {
		// 补充的 wine/proton egg 单独一个小文件:重启后不必再拉 windows 平台。
		if sb, err := json.Marshal(map[string]any{"files": rawExtra}); err == nil {
			_ = eggWriteAtomic(filepath.Join(dir, eggSupplementFile), sb)
		}
	}
	// manifest 正文也落盘:重启后条件请求拿到 304 时不必再下 57KB。
	if man, _, ok := r.cachedManifestBytes(); ok && len(man) > 0 {
		_ = eggWriteAtomic(filepath.Join(dir, eggManifestFile), man)
	}
	r.nameMu.Lock()
	if r.lastNames == nil {
		r.lastNames = map[string][]string{}
	}
	r.lastNames[r.platform] = append([]string(nil), names...)
	r.bundleSHA = meta.SHA
	r.nameMu.Unlock()
	meta.Platform = r.platform
	meta.Files = count
	meta.FileNames = names
	// 兜底:整包成功(或 API 整包)时覆盖度就是全量,调用方没填就按文件数补齐。
	if meta.CoverageWant == 0 {
		meta.CoverageWant = count
		meta.CoverageGot = count
	}
	if meta.FullSweepAt.IsZero() {
		meta.FullSweepAt = time.Now()
	}
	if mb, err := json.MarshalIndent(meta, "", "  "); err == nil {
		_ = eggWriteAtomic(filepath.Join(dir, eggCacheMetaFile), mb)
	}
}

func (r *eggRegistry) cacheDir() string {
	if r == nil || strings.TrimSpace(r.dir) == "" {
		return filepath.Join(".", eggCacheDirName, r.platform)
	}
	return filepath.Join(r.dir, eggCacheDirName, r.platform)
}

// rawBundleBlockedRecently 判断该平台的 raw 整包是否在免试窗口内,并给出当时的原因。
func (r *eggRegistry) rawBundleBlockedRecently(platform string) (bool, string) {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	info, ok := r.rawBundleBlocked[platform]
	if !ok || !time.Now().Before(info.until) {
		return false, ""
	}
	reason := info.reason
	if reason == "" {
		reason = "整包被 451/404 拦住"
	}
	return true, reason
}

// noteRawBundleBlocked 记下「raw 整包被拦」(含原因),窗口期内不再重复试同一个 URL。
func (r *eggRegistry) noteRawBundleBlocked(platform, reason string) {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	if r.rawBundleBlocked == nil {
		r.rawBundleBlocked = map[string]eggBlockInfo{}
	}
	r.rawBundleBlocked[platform] = eggBlockInfo{until: time.Now().Add(eggRawBundleBlockTTL), reason: reason}
}

// cachedFileNames 返回**该平台**上次成功同步的文件清单(manifest/目录清单都拉不到时
// 的首选回退)。按平台分开存:linux 主清单的文件名不能拿来当 windows 补充的候选。
func (r *eggRegistry) cachedFileNames(platform string) []string {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	return append([]string(nil), r.lastNames[platform]...)
}

// noteFileBlocked 记下「某个 egg 文件被 451/404 拦住」,窗口期内不再重复试同一 URL
// (确定性拦截,重试只会更慢还更容易被风控)。allowReuse 见 eggBlockInfo。
func (r *eggRegistry) noteFileBlocked(platform, name string, allowReuse bool, reason string) {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	if r.fileBlocked == nil {
		r.fileBlocked = map[string]eggBlockInfo{}
	}
	r.fileBlocked[platform+"/"+name] = eggBlockInfo{
		until: time.Now().Add(eggFileBlockTTL), reason: reason, allowReuse: allowReuse,
	}
}

// fileBlockedRecently 判断该文件是否在免试窗口内,以及能不能沿用旧副本。
func (r *eggRegistry) fileBlockedRecently(platform, name string) (eggBlockInfo, bool) {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	info, ok := r.fileBlocked[platform+"/"+name]
	if !ok || !time.Now().Before(info.until) {
		return eggBlockInfo{}, false
	}
	return info, true
}

// noteAPIBlocked 记下「API 匿名 403/429」,窗口内跳过最后手段那一次 API 请求。
func (r *eggRegistry) noteAPIBlocked() {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	r.apiBlockedAt = time.Now().Add(eggAPIBreakTTL)
}

// apiBlockedRecently 判断 API 是否在熔断窗口内。
func (r *eggRegistry) apiBlockedRecently() bool {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	return !r.apiBlockedAt.IsZero() && time.Now().Before(r.apiBlockedAt)
}

// cachedFiles 返回上次成功清单的**文件内容**(增量刷新时 304/被拦文件直接沿用)。
//
// 内嵌兜底不算「缓存」:那是旧扁平结构快照,把它混进仓库清单会让覆盖率虚高、
// 甚至用陈旧内容顶替被审的内容,所以只在 source=repo/cache 时沿用。
func (r *eggRegistry) cachedFiles() map[string]json.RawMessage {
	d := r.snapshot()
	if d == nil || d.source == "embedded" || len(d.files) == 0 {
		return nil
	}
	return d.files
}

// cachedETagsFor 返回上次成功同步里**该平台**每个文件的弱 ETag(键是裸文件名)。
//
// 落盘时键带平台前缀(linux/egg-1.json):linux 与 windows 目录里同名文件的内容不同,
// 混在一起会让 If-None-Match 打空(只损失 304 命中,不会拿错内容,但还是分清楚更好)。
func (r *eggRegistry) cachedETagsFor(platform string) map[string]string {
	d := r.snapshot()
	if d == nil || len(d.etags) == 0 {
		return nil
	}
	prefix := platform + "/"
	out := map[string]string{}
	for k, v := range d.etags {
		if strings.HasPrefix(k, prefix) {
			out[strings.TrimPrefix(k, prefix)] = v
		}
	}
	return out
}

// snapshotFileNames 返回手上这份清单里的文件名(仅当前平台:补充抓取是另一个平台,
// 拿本平台的文件名去 windows 目录只会打出一串 404)。
func (r *eggRegistry) snapshotFileNames(platform string) []string {
	if platform != r.platform {
		return nil
	}
	d := r.snapshot()
	if d == nil || len(d.files) == 0 {
		return nil
	}
	out := make([]string, 0, len(d.files))
	for n := range d.files {
		if strings.HasSuffix(n, ".json") && n != eggBundleFile {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// knownBundleSHA 返回上次整包的 blob sha(条件请求用;空串表示没有)。
func (r *eggRegistry) knownBundleSHA() string {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	return r.bundleSHA
}

func (r *eggRegistry) snapshot() *eggRegistryData {
	if r == nil {
		return nil
	}
	return r.state.Load()
}

func (r *eggRegistry) isSyncing() bool { return r.syncingAtomic() }

// syncingAtomic 无锁读取「抓取中」标志(供持有 statusMu 的状态读取使用)。
func (r *eggRegistry) syncingAtomic() bool { return r.syncingFlag.Load() }

// stop 关闭注册表:已启动但还没结束的抓取不再落盘(测试用)。
func (r *eggRegistry) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped == nil {
		r.stopped = make(chan struct{})
	}
	select {
	case <-r.stopped:
	default:
		close(r.stopped)
	}
}

func (r *eggRegistry) isStopped() bool {
	r.mu.Lock()
	ch := r.stopped
	r.mu.Unlock()
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// loadEggCache 读上次成功结果;没有缓存(或缓存不可用)时退回内嵌兜底。
func loadEggCache(dataDir, platform string) *eggRegistryData {
	dir := filepath.Join(dataDir, eggCacheDirName, platform)
	data, err := eggReadBundleFile(filepath.Join(dir, eggBundleFile))
	if err != nil || len(data) == 0 {
		return embeddedEggData(platform)
	}
	var meta eggCacheMeta
	if mb, err := os.ReadFile(filepath.Join(dir, eggCacheMetaFile)); err == nil {
		_ = json.Unmarshal(mb, &meta)
	}
	games, _, perr := parseEggFilesForPlatform(platform, data, meta.ManifestUsed)
	if perr != nil {
		log.Printf("steam: egg 清单缓存解析失败(%s): %v —— 改用内嵌兜底", dir, perr)
		return embeddedEggData(platform)
	}
	windowsFiles := 0
	if len(meta.Supplemental) > 0 {
		// 补充的 wine/proton egg 单独落盘:读回来继续参与清单(不必再联网)。
		if wdata, werr := eggReadBundleFile(filepath.Join(dir, eggSupplementFile)); werr == nil {
			if wgames, _, werr := parseEggFilesForPlatform("windows", wdata, false); werr == nil {
				kept := make([]Game, 0, len(wgames))
				for _, g := range wgames {
					if wrappedOnLinux(g) {
						kept = append(kept, g)
					}
				}
				games = mergeSupplemental(games, kept)
				windowsFiles = len(kept)
			}
		}
	}
	updated := meta.FetchedAt
	if updated.IsZero() {
		if st, serr := os.Stat(filepath.Join(dir, eggBundleFile)); serr == nil {
			updated = st.ModTime()
		}
	}
	// manifest 正文(可选):条件请求 304 时直接用它,不必再下 57KB。
	var manBytes []byte
	if meta.ManifestSHA != "" || meta.ManifestETag != "" {
		if mb, merr := os.ReadFile(filepath.Join(dir, eggManifestFile)); merr == nil {
			manBytes = mb
		}
	}
	return &eggRegistryData{
		platform: platform, source: "cache", files: data, games: games,
		updated: updated, manifest: meta.ManifestUsed, sha: meta.SHA,
		windowsFiles: windowsFiles,
		coverageGot:  meta.CoverageGot, coverageWant: meta.CoverageWant,
		reused: meta.Reused, elapsedMs: meta.ElapsedMs, path: meta.Path,
		degraded: meta.Degraded, etags: meta.ETags,
		manifestETag: meta.ManifestETag, manifestSHA: meta.ManifestSHA,
		manifestBytes: manBytes,
		fullSweepAt:   meta.FullSweepAt,
	}
}

// embeddedEggData 用 //go:embed all:eggs 的旧结构快照兜底(标 source=embedded)。
func embeddedEggData(platform string) *eggRegistryData {
	files, err := eggEmbeddedFiles()
	if err != nil {
		files = nil
	}
	return &eggRegistryData{
		platform: platform, source: "embedded", files: files,
		games: eggGamesEmbedded(),
	}
}

// parseEggFilesForPlatform 把 egg 集合解析成游戏列表(按 AppID 去重)。
//
// 语义与 eggs.go 的解析一致:appid 解析 → 变量默认值 → eggCommandInfo →
// 停止命令规范化 → WINDOWS_INSTALL 判定,只是数据来源换成仓库。
func parseEggFilesForPlatform(platform string, files map[string]json.RawMessage, manifest bool) ([]Game, int, error) {
	if len(files) == 0 {
		return nil, 0, fmt.Errorf("%w: 平台 %s 的 egg 列表为空", errEggStructureChanged, platform)
	}
	names := make([]string, 0, len(files))
	for n := range files {
		if !strings.HasSuffix(n, ".json") || n == eggBundleFile {
			continue
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return nil, 0, fmt.Errorf("%w: 平台 %s 目录里没有 egg-*.json", errEggStructureChanged, platform)
	}
	sort.Strings(names)

	out := make([]Game, 0, len(names))
	seen := map[string]bool{}
	bad := 0
	for _, fn := range names {
		egg, ok := parseEggFile(files[fn])
		if !ok {
			bad++
			continue
		}
		appid := eggAppID(&egg)
		if appid == "" || seen[appid] {
			continue
		}
		seen[appid] = true
		out = append(out, eggGameFromFile(fn, egg, platform))
	}
	if len(out) == 0 {
		return nil, len(names), fmt.Errorf("%w: 平台 %s 的 %d 个 egg 里没有解析出任何 AppID",
			errEggStructureChanged, platform, len(names))
	}
	if bad > 0 {
		log.Printf("steam: egg 清单里有 %d/%d 个文件解析失败(已跳过,不影响其余游戏)", bad, len(names))
	}
	return out, len(names), nil
}

func eggGameFromFile(fn string, egg eggFile, platform string) Game {
	defaults := map[string]string{}
	for _, v := range egg.Variables {
		defaults[v.EnvVariable] = v.DefaultValue
	}
	// 启动**程序**要在替换 {{VAR}} 默认值之后再解析:程序名本身也可能是变量
	// (如 `./{{SERVER_BINARY}}`、`wine {{SERVER_EXECUTABLE}}`)。
	// 启动**参数**相反:必须**保留** {{VAR}} 占位符,把默认值替换推迟到部署时的
	// ResolveArgs —— 否则用户在变量弹窗里填的值永远进不了启动参数。
	substituted := substituteVars(egg.Startup, defaults)
	program, subArgs, linfo := eggCommandInfo(substituted, defaults)
	_, args, _ := eggCommandInfo(egg.Startup, defaults)
	if len(args) == 0 && len(subArgs) > 0 {
		// 极少数 egg 的 startup 只有变量替换后才成形:保留占位符的解析拿不到参数时,
		// 退回替换后的结果。
		args = subArgs
	}
	stop := strings.TrimSpace(egg.Config.Stop)
	// Pterodactyl 用 `^C` 表示**控制字符**(Ctrl-C → SIGINT),`^^C` 是它的转义写法:
	// 去掉前导 "^" 只压缩成单个 "^",保留控制字符语义。
	if strings.HasPrefix(stop, "^") {
		stop = "^" + strings.TrimLeft(stop, "^")
	}
	if stop == "" {
		stop = "quit"
	}
	winInstall := eggWindowsInstall(egg.Variables)
	// 启动目标是 Windows 可执行文件时,**一定**要下 Windows depot;
	// 解析出的是 Linux 原生产物(非包装器、非 .exe)时以启动命令为准关掉强制平台。
	switch {
	case linfo.Target != "":
		winInstall = true
	case linfo.Launcher == "" && strings.TrimSpace(program) != "":
		winInstall = false
	}
	appid := eggAppID(&egg)
	defaultBranch := ""
	if fn == "egg-rising-world-java.json" && appid == "339010" {
		// Steam's java branch serves the Java Legacy edition. Public serves Unity.
		defaultBranch = "java"
	}
	ports := eggPorts(egg.Variables)
	if appid == deadMatterAppID {
		target := deadMatterProtonTarget(program, args)
		if target == deadMatterOldPath {
			// The Linux catalog can load this command from the Windows supplement.
			// The public depot has its launcher at the install root.
			args[1] = "./" + deadMatterExecutable
		}
		if (target == deadMatterOldPath || target == deadMatterExecutable) &&
			len(ports) == 1 && ports[0] == 7002 &&
			slices.Contains(args, "-port={{SERVER_PORT}}") &&
			slices.Contains(args, "-queryport={{QUERY_PORT}}") {
			// The default egg only declares the query port. Keep the game port
			// first so SERVER_PORT expands to 7001 rather than the query port.
			ports = []int{7001, 7002}
		}
	}
	return Game{
		Key:         strings.TrimSuffix(fn, ".json"),
		NameCN:      egg.Name,
		NameEN:      egg.Name,
		AppID:       appid,
		Anonymous:   true,
		Ports:       ports,
		Tip:         strings.TrimSpace(egg.Description),
		Author:      strings.TrimSpace(egg.Author),
		Program:     program,
		Args:        args,
		StopCommand: stop,
		Variables:   egg.Variables,
		EggFile:     fn,
		// 该 egg 声明了 WINDOWS_INSTALL=1(proton/wine 跑 Windows 服务端):
		// 部署时要带 +@sSteamCmdForcePlatformType windows,否则 SteamCMD
		// 下的 Linux depot 和启动程序对不上。
		WindowsInstall: winInstall,
		Launcher:       linfo.Launcher,
		NeedsXvfb:      linfo.NeedsXvfb,
		WindowsServer:  linfo.Target != "",
		Platform:       platform,
		DefaultBranch:  defaultBranch,
	}
}

// eggEmbeddedFiles 把内嵌 egg 读成同一份集合(map[文件名]原始 JSON)。
func eggEmbeddedFiles() (map[string]json.RawMessage, error) {
	entries, err := fs.ReadDir(eggFS, "eggs")
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := fs.ReadFile(eggFS, "eggs/"+e.Name())
		if err != nil {
			continue
		}
		out[e.Name()] = raw
	}
	return out, nil
}

// wrappedOnLinux 判断这条 egg 定义是不是「用 wine/proton/mono 跑 Windows 服务端」。
//
// 判据来自启动命令解析(eggs_command.go),与部署时的 WindowsInstall 判定同源:
// 有包装器,或启动目标是 .exe/.bat/.cmd。
func wrappedOnLinux(g Game) bool {
	return strings.TrimSpace(g.Launcher) != "" || g.WindowsServer
}

// mergeSupplemental 把补充解析出的游戏并进主清单(按 AppID 去重,**主清单优先**)。
func mergeSupplemental(games []Game, extra []Game) []Game {
	seen := make(map[string]bool, len(games))
	for _, g := range games {
		seen[g.AppID] = true
	}
	for _, g := range extra {
		if g.AppID == "" || seen[g.AppID] {
			continue
		}
		seen[g.AppID] = true
		games = append(games, g)
	}
	return games
}

// supplementWindowsEggs 把仓库 windows 平台里「跑 Windows 服务端(wine/proton/mono)」
// 的 egg 补充进 linux 清单:PLATFORM-MANIFEST.csv 把这类 egg 标成 linux=no,只取
// eggs/linux/ 会让它们从列表消失,已部署服务器的启动自愈也会退化成「AppID 不在注册表里」。
//
// 只补充**启动命令里确实带 wine/proton/mono 或 .exe 目标**的条目(数据判据,不硬编码
// 游戏名单);补充不进来也不算失败(网络/结构问题只是少几条,主清单仍可用)。
func (r *eggRegistry) supplementWindowsEggs(ctx context.Context, meta *eggCacheMeta) ([]Game, map[string]json.RawMessage) {
	if r.platform == "windows" {
		return nil, nil // 本身就是 windows:主清单已包含全部
	}
	// 补充抓取的候选文件名取自 PLATFORM-MANIFEST.csv 的 runs_windows_binary_via 列
	// (raw 清单在 API 403 期间仍可用),再按启动命令内容判定(不硬编码游戏名单)。
	//
	// 语义不变(仍是**数据判据**):清单列只是候选集,最终是否补充仍由启动命令
	// (wrappedOnLinux)决定;列不存在/为空时回退到「整个 windows 目录」,不会漏条。
	suppNames := []string{}
	if man, _, merr := r.manifestForSync(ctx); merr == nil {
		suppNames = eggManifestWineNames(man, "windows")
	}
	if len(suppNames) == 0 {
		// manifest 用不上(结构变化/拿不到):退回 windows 目录全量候选。
		if names, derr := fetcher().ListDir(ctx, "eggs/windows"); derr == nil {
			suppNames = filterEggFileNames(names)
		} else if man, merr := r.fetchManifest(ctx); merr == nil {
			if n, merr := eggManifestNames(man, "windows"); merr == nil {
				suppNames = n
			}
		}
	}
	// 补充清单只在主清单之外**追加**条目(绝不删改),所以覆盖度阈值放宽到
	// eggSupplementMinCoverage。
	wf, wmeta, err := r.fetchPlatformEggsForNamed(ctx, "windows", false, suppNames, eggSupplementMinCoverage)
	if err != nil {
		log.Printf("steam: 仓库 windows 平台不可用,跳过 wine/proton egg 补充:%v", err)
		return nil, nil
	}
	extra, _, perr := parseEggFilesForPlatform("windows", wf, false)
	if perr != nil {
		log.Printf("steam: windows egg 解析失败,跳过补充:%v", perr)
		return nil, nil
	}
	kept := make([]Game, 0, len(extra))
	rawKept := map[string]json.RawMessage{}
	names := make([]string, 0, len(extra))
	for _, g := range extra {
		if !wrappedOnLinux(g) {
			continue
		}
		kept = append(kept, g)
		names = append(names, g.EggFile)
		if raw, ok := wf[g.EggFile]; ok {
			rawKept[g.EggFile] = raw
		}
	}
	if len(kept) == 0 {
		return nil, nil
	}
	sort.Strings(names)
	meta.Supplemental = names
	log.Printf("steam: 补充 %d 个 wine/proton egg(来源 eggs/windows/%s,启动方式见 launcher)",
		len(kept), wmeta.Source)
	return kept, rawKept
}

// eggManifestNames 从 PLATFORM-MANIFEST.csv 里取该平台的文件名清单(排序后)。
// 这是「目录清单拿不到」时的替代来源:一个请求就换来完整的文件名集合,且 raw 清单
// 在 API 目录接口被限流(403 Rate Limit Exceeded)时仍然可用。
func eggManifestNames(csvBytes []byte, platform string) ([]string, error) {
	allow, err := eggManifestCheck(csvBytes, platform)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(allow))
	for n := range allow {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// eggManifestCheck 解析 PLATFORM-MANIFEST.csv,返回该平台的 egg 文件集合。
//
// 结构变化(缺列/缺平台列/全空)一律返回 error 且**不改变任何东西**:
// 调用方据此跳过交叉校验继续用目录清单,绝不静默当成空列表。
func eggManifestCheck(csvBytes []byte, platform string) (map[string]bool, error) {
	if len(csvBytes) == 0 {
		return nil, fmt.Errorf("%w: %s 为空", errEggStructureChanged, eggManifestFile)
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(csvBytes), "\ufeff")))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%w: %s 解析失败: %v", errEggStructureChanged, eggManifestFile, err)
	}
	if len(rows) < 2 {
		return nil, fmt.Errorf("%w: %s 只有 %d 行", errEggStructureChanged, eggManifestFile, len(rows))
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	fileCol, ok := col["file_name"]
	if !ok {
		return nil, fmt.Errorf("%w: %s 缺少 file_name 列", errEggStructureChanged, eggManifestFile)
	}
	platCol, ok := col[strings.ToLower(platform)]
	if !ok {
		return nil, fmt.Errorf("%w: %s 没有 %s 列(平台划分方式可能又变了)",
			errEggStructureChanged, eggManifestFile, platform)
	}
	out := map[string]bool{}
	for _, row := range rows[1:] {
		if len(row) <= fileCol || len(row) <= platCol {
			continue
		}
		name := strings.TrimSpace(row[fileCol])
		if name == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(row[platCol]), "yes") {
			out[name] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: %s 里 %s=yes 的行为 0(平台划分方式可能又变了)",
			errEggStructureChanged, eggManifestFile, platform)
	}
	return out, nil
}

// crossCheckManifest 用 PLATFORM-MANIFEST.csv 校验平台目录清单。
//
// 不一致时:以「平台目录」为准(它才是本次真正抓到的内容),但把差异写进日志。
// manifest 结构变化时不报错、只标记 manifest_used=false —— 目录清单本身仍然权威。
func (r *eggRegistry) crossCheckManifest(files map[string]json.RawMessage, man []byte) bool {
	if len(man) == 0 {
		return false
	}
	allow, err := eggManifestCheck(man, r.platform)
	if err != nil {
		log.Printf("steam: 平台清单交叉校验跳过(平台 %s):%v", r.platform, err)
		return false
	}
	extra := []string{}
	for n := range files {
		if strings.HasSuffix(n, ".json") && n != eggBundleFile && !allow[n] {
			extra = append(extra, n)
		}
	}
	absent := []string{}
	for n := range allow {
		if _, ok := files[n]; !ok {
			absent = append(absent, n)
		}
	}
	sort.Strings(extra)
	sort.Strings(absent)
	if len(extra) > 0 || len(absent) > 0 {
		log.Printf("steam: 平台清单与目录清单不一致(平台 %s):目录多出 %d 个 %v;清单里目录缺失 %d 个 %v",
			r.platform, len(extra), truncList(extra), len(absent), truncList(absent))
	}
	return true
}

// eggHTTPClient 抓清单用的客户端:**必须**跟随重定向:gitee raw 对单文件返回 302,
// 重定向目标才是签名直链(raw.giteeusercontent.com),不跟随只会拿到 302 的 HTML。
var eggHTTPClient = &http.Client{
	Timeout: eggFetchTimeout,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= eggHTTPMaxRedirects {
			return fmt.Errorf("重定向次数超过 %d", eggHTTPMaxRedirects)
		}
		return nil
	},
}

// giteeFetcher 是真实实现(测试用 EggFetcherFuncs 替换)。
type giteeFetcher struct{}

func eggRepoRawURL(path string) string { return eggRepoRawBase + path }
func eggRepoAPIURL(path string) string { return eggRepoAPIBase + path }

// RawText 走 raw 直链(跟随重定向)。
func (giteeFetcher) RawText(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, eggRepoRawURL(path), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", eggRepoUserAgent)
	req.Header.Set("Accept", "application/json,text/plain,*/*")
	resp, err := eggHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 451 = 内容审查,403 = 限流/风控。
		return nil, errEggHTTPStatus{Code: resp.StatusCode,
			Msg: fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(resp.Status))}
	}
	return eggReadLimited(resp.Body, eggBundleMaxBytes)
}

// RawTextConditional 与 RawText 相同,但带 If-None-Match:仓库没变时返回 304,
// 此时返回 errEggNotModified(调用方据此保留现有清单)。
//
// 返回值里的 ETag 是**响应头里的弱 ETag**(W/"<40 位 sha1>"):Gitee 的 302 与最终 200
// 带的是同一个值,存下来下次就能把它当 If-None-Match 用。
func (g giteeFetcher) RawTextConditional(ctx context.Context, path, etag string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, eggRepoRawURL(path), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", eggRepoUserAgent)
	req.Header.Set("Accept", "application/json,text/plain,*/*")
	if strings.TrimSpace(etag) != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := eggHTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return nil, newETag, errEggNotModified
	}
	if resp.StatusCode != http.StatusOK {
		return nil, newETag, errEggHTTPStatus{Code: resp.StatusCode,
			Msg: fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(resp.Status))}
	}
	b, err := eggReadLimited(resp.Body, eggBundleMaxBytes)
	return b, newETag, err
}

// APIContents 走 gitee API contents(带 ?ref=<branch>),返回 (内容, blob sha, error)。
//
// 大文件返回 encoding:"base64" 的 content,需要 base64 解码;raw 被 451 拦住时
// 这条路仍可用。
func (giteeFetcher) APIContents(ctx context.Context, path string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		eggRepoAPIURL(path)+"?ref="+url.QueryEscape(eggRepoBranch), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", eggRepoUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := eggHTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := eggReadLimited(resp.Body, eggBundleMaxBytes*2)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, "", errEggHTTPStatus{Code: resp.StatusCode,
			Msg: fmt.Sprintf("Gitee API 限流/拒绝(HTTP %d,剩余配额 %s)",
				resp.StatusCode, resp.Header.Get("X-RateLimit-Remaining"))}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", errEggHTTPStatus{Code: resp.StatusCode,
			Msg: fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(resp.Status))}
	}
	var doc struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		SHA      string `json:"sha"`
		Size     int64  `json:"size"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, "", fmt.Errorf("API 响应不是 JSON: %v", err)
	}
	if strings.ToLower(doc.Encoding) == "base64" {
		dec, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(doc.Content, "\n", ""))
		if err != nil {
			return nil, "", fmt.Errorf("base64 解码失败: %v", err)
		}
		return dec, doc.SHA, nil
	}
	if doc.Content != "" {
		return []byte(doc.Content), doc.SHA, nil
	}
	return nil, doc.SHA, errors.New("API 响应里没有 content")
}

// ListDir 列出目录下的文件名(gitee API contents 返回数组)。
// 与 Gitee 目录清单语义一致:只收 type=file。
func (giteeFetcher) ListDir(ctx context.Context, dir string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		eggRepoAPIURL(dir)+"?ref="+url.QueryEscape(eggRepoBranch), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", eggRepoUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := eggHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := eggReadLimited(resp.Body, eggBundleMaxBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errEggHTTPStatus{Code: resp.StatusCode,
			Msg: fmt.Sprintf("HTTP %d %s(剩余配额 %s)", resp.StatusCode,
				strings.TrimSpace(resp.Status), resp.Header.Get("X-RateLimit-Remaining"))}
	}
	var arr []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &arr); err != nil {
		return nil, fmt.Errorf("目录清单不是 JSON 数组: %v", err)
	}
	names := make([]string, 0, len(arr))
	for _, e := range arr {
		if e.Type == "file" && strings.TrimSpace(e.Name) != "" {
			names = append(names, e.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// fetchRawText / fetchAPIContents 是抓取包装:统一做错误分类(见 classifyFetchErr)。
func (r *eggRegistry) fetchRawText(ctx context.Context, path string) ([]byte, error) {
	b, err := fetcher().RawText(ctx, path)
	return b, classifyFetchErr(err)
}

// fetchRawTextConditional 带 If-None-Match 的 raw 请求;304 时返回 errEggNotModified。
// 第二个返回值是响应里的 ETag(没有条件请求能力时是空串)。
func (r *eggRegistry) fetchRawTextConditional(ctx context.Context, path, etag string) ([]byte, string, error) {
	if cf, ok := fetcher().(eggConditionalFetcher); ok {
		b, newETag, err := cf.RawTextConditional(ctx, path, etag)
		return b, newETag, classifyFetchErr(err)
	}
	b, err := r.fetchRawText(ctx, path)
	return b, "", err
}

func (r *eggRegistry) fetchAPIContents(ctx context.Context, path string) ([]byte, string, error) {
	b, sha, err := fetcher().APIContents(ctx, path)
	return b, sha, classifyFetchErr(err)
}

// fetchPlatformEggs 抓取当前平台的 egg 集合(带 manifest 交叉校验)。
func (r *eggRegistry) fetchPlatformEggs(ctx context.Context) (map[string]json.RawMessage, eggCacheMeta, error) {
	return r.fetchPlatformEggsForNamed(ctx, r.platform, true, nil, eggPerFileMinCoverage)
}

// fetchPlatformEggsFor 抓取指定平台的 egg 集合(平台目录 → 整包 → 逐个回退)。
//
// checkManifest=false 用于**补充抓取**(windows 平台):那批文件的平台归属由本平台
// (linux)的 manifest 判定,拿 linux 清单去校验 windows 目录必然「不一致」,
// 只会刷出误导性的日志。
func (r *eggRegistry) fetchPlatformEggsFor(ctx context.Context, platform string, checkManifest bool) (map[string]json.RawMessage, eggCacheMeta, error) {
	return r.fetchPlatformEggsForNamed(ctx, platform, checkManifest, nil, eggPerFileMinCoverage)
}

type eggNameResolution struct {
	names []string
	// manifest 是用过的 PLATFORM-MANIFEST.csv(给交叉校验复用:同一个同步里不重复拉)。
	manifest []byte
	etag     string
	errs     []string
}

// resolveEggNames 决定本轮逐个抓取的文件名。顺序(越靠前越权威、越省请求):
//
//  1. presetNames:调用方已知候选(wine/proton 补充按 manifest 的 runs_windows_binary_via
//     列筛出来的那批)—— 有值就直接用,不再去要目录清单;
//  2. eggs/PLATFORM-MANIFEST.csv 走 **raw**(一个请求;API 被匿名风控期间这条仍然可用):
//     这是仓库自己维护的权威平台表,文件名与平台归属一次拿全;
//  3. API 目录清单(短超时 + 熔断;匿名 403 期间基本必失败,只当补充);
//  4. 上次成功同步用过的文件名(内存,零请求);
//  5. 手上这份清单的文件名(仅当前平台);
//  6. 都没有就只能空手 → 调用方转「整包 API」这最后一条路。
//
// manifest 优先于 API 目录清单:API 匿名 403 时每次同步都会先白等一次。
func (r *eggRegistry) resolveEggNames(ctx context.Context, platform string, preset, cached []string) eggNameResolution {
	res := eggNameResolution{}
	if len(preset) > 0 {
		res.names = filterEggFileNames(preset)
		return res
	}
	if man, etag, err := r.manifestForSync(ctx); err == nil {
		res.manifest, res.etag = man, etag
		if names, merr := eggManifestNames(man, platform); merr == nil {
			res.names = names
			return res
		} else {
			res.errs = append(res.errs, "manifest 文件名不可用: "+merr.Error())
		}
	} else {
		res.errs = append(res.errs, "manifest: "+err.Error())
	}
	if r.apiBlockedRecently() {
		res.errs = append(res.errs, "API 目录清单: 匿名 403 风控, 熔断窗口内跳过")
	} else {
		lctx, lcancel := context.WithTimeout(ctx, eggListDirAPITimeout)
		names, lerr := fetcher().ListDir(lctx, "eggs/"+platform)
		lcancel()
		if lerr == nil {
			res.names = filterEggFileNames(names)
			return res
		}
		res.errs = append(res.errs, "API 目录清单: "+lerr.Error())
		if code, ok := eggTypedStatus(lerr); ok && (code == http.StatusForbidden || code == http.StatusTooManyRequests) {
			r.noteAPIBlocked()
		}
	}
	if len(cached) > 0 {
		res.names = filterEggFileNames(cached)
		res.errs = append(res.errs, fmt.Sprintf("已改用上次成功的文件清单(%d 个)", len(res.names)))
		return res
	}
	if names := r.snapshotFileNames(platform); len(names) > 0 {
		res.names = names
		res.errs = append(res.errs, fmt.Sprintf("已改用手上清单的文件名(%d 个)", len(names)))
		return res
	}
	res.errs = append(res.errs, "没有可用的文件名清单")
	return res
}

// filterEggFileNames 只留 egg-*.json(整包文件、README、CSV 都不算 egg)。
func filterEggFileNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if strings.HasSuffix(n, ".json") && n != eggBundleFile {
			out = append(out, n)
		}
	}
	return out
}

type eggFileResult struct {
	name string
	raw  json.RawMessage
	etag string
	// reused 表示这份内容**沿用上次缓存**(304 未变化,或 451 被拦但本地有旧副本)。
	reused bool
	// verified 表示这一轮**真的和仓库核对过**这个文件(2xx 拿到正文,或 304 证明没变)。
	// 全平台一个都没 verified 时不能把「缓存副本」当成本轮同步成功(见 fetchPlatformEggsForNamed)。
	verified bool
	// blocked 表示被 451/404 确定性拦截(且本地没有旧副本)。
	blocked bool
	err     error
}

type eggPerFileOutcome struct {
	files    map[string]json.RawMessage
	etags    map[string]string
	reused   int
	verified int
	blocked  int
	failed   []string
}

// fetchEggsPerFileRaw 并发逐个 raw 抓取(主兜底路径)。
//
// 并发上限由 r.limiter 统一把关:主清单与 wine/proton 补充用的是**同一个闸门**,
// 所以对 gitee 的总并发就是 eggPerFileConcurrency,不会因为两条线并行把自己打成限流。
func (r *eggRegistry) fetchEggsPerFileRaw(ctx context.Context, platform string, names []string,
	cached map[string]json.RawMessage, prevETags map[string]string) eggPerFileOutcome {
	out := eggPerFileOutcome{files: map[string]json.RawMessage{}, etags: map[string]string{}}
	count := len(names)
	if count > eggPerFileLimit {
		count = eggPerFileLimit // 目录异常膨胀时不要打爆请求
	}
	if count == 0 {
		return out
	}
	lim := r.limiter
	if lim == nil {
		lim = eggDefaultLimiter
	}
	results := make(chan eggFileResult, count)
	var wg sync.WaitGroup
	for _, name := range names[:count] {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			if err := lim.acquire(ctx); err != nil {
				results <- eggFileResult{name: name, err: err}
				return
			}
			defer lim.release()
			var prev json.RawMessage
			if cached != nil {
				prev = cached[name]
			}
			results <- r.fetchOneEggFile(ctx, platform, name, prev, prevETags[name])
		}(name)
	}
	go func() { wg.Wait(); close(results) }()
	for res := range results {
		switch {
		case res.err != nil:
			if res.blocked {
				out.blocked++
			}
			out.failed = append(out.failed, res.name+"("+capText(res.err.Error(), 60)+")")
		default:
			out.files[res.name] = res.raw
			if res.etag != "" {
				out.etags[res.name] = res.etag
			}
			if res.reused {
				out.reused++
			}
			if res.verified {
				out.verified++
			}
		}
	}
	return out
}

// fetchOneEggFile 拉单个 egg 文件。
//
// 语义要点:
//   - 带 If-None-Match:仓库没变就是 304,直接沿用缓存正文(增量刷新,不重下 8KB 正文);
//   - 451/404 是**确定性**拦截:不重试,进免试窗口,并尽量沿用缓存里的旧副本
//     (内容审查只会拦「取」,不会让已拿到的清单失效;沿用能让覆盖率不掉);
//   - 网络/429/5xx 才退避重试(见 fetchRawTextRetry),仍失败时同样优先沿用旧副本。
func (r *eggRegistry) fetchOneEggFile(ctx context.Context, platform, name string,
	cached json.RawMessage, etag string) eggFileResult {
	res := eggFileResult{name: name}
	path := "eggs/" + platform + "/" + name
	reuse := func() eggFileResult {
		res.raw, res.reused = cached, true
		return res
	}
	// 免试窗口:同一个 URL 刚被 451/404 拦过,本轮不再打它。
	if info, blocked := r.fileBlockedRecently(platform, name); blocked {
		if info.allowReuse && len(cached) > 0 {
			return reuse()
		}
		res.blocked = true
		res.err = errors.New("此前被拦住(" + info.reason + "),免试窗口内不重复请求")
		return res
	}
	fctx, cancel := context.WithTimeout(ctx, eggPerFileTimeout)
	defer cancel()
	b, newETag, err := r.fetchRawTextRetry(fctx, path, etag)
	if errors.Is(err, errEggNotModified) {
		if len(cached) > 0 {
			res.raw, res.reused, res.verified = cached, true, true // 304 = 与仓库核对过
			return res
		}
		// 有 ETag 却没有本地正文(缓存被清过):无条件再拉一次。
		b, newETag, err = r.fetchRawTextRetry(fctx, path, "")
	}
	if err != nil {
		if code, ok := eggErrStatus(err); ok && (code == http.StatusUnavailableForLegalReasons || code == http.StatusNotFound) {
			// 451 = 内容审查(文件还在,只是不让取)→ 允许沿用旧副本,列表因此不缺条;
			// 404 = 文件真没了 → 不许沿用(否则会把已删除的条目一直留在列表里)。
			allow := code == http.StatusUnavailableForLegalReasons
			if _, typed := eggTypedStatus(err); typed {
				r.noteFileBlocked(platform, name, allow, fmt.Sprintf("HTTP %d", code))
			}
			if allow && len(cached) > 0 {
				return reuse()
			}
			res.blocked = true
			res.err = err
			return res
		}
		// 瞬时失败(网络/429/5xx)与结构问题**如实报失败**:由覆盖度阈值决定这一轮要不要采用,
		// 不能让「其实没抓到」被静默标成「刚刚同步」。
		res.err = err
		return res
	}
	if !json.Valid(b) {
		res.err = errors.New("不是合法 JSON")
		return res
	}
	res.raw, res.etag, res.verified = json.RawMessage(b), newETag, true
	return res
}

// fetchRawTextRetry 带退避重试的 raw 请求(只重试**瞬时**失败:网络/429/5xx)。
func (r *eggRegistry) fetchRawTextRetry(ctx context.Context, path, etag string) ([]byte, string, error) {
	for attempt := 0; ; attempt++ {
		b, newETag, err := r.fetchRawTextConditional(ctx, path, etag)
		if err == nil || errors.Is(err, errEggNotModified) {
			return b, newETag, err
		}
		if attempt >= eggPerFileMaxRetries || !eggRetryableFetchErr(err) {
			return nil, "", err
		}
		// 退避 + 抖动(所有 goroutine 同时重试会把风控再招来一次)。
		if !sleepCtx(ctx, eggRetryDelay(attempt)) {
			return nil, "", err
		}
	}
}

func eggRetryableFetchErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, errEggNetwork) {
		return true
	}
	if code, ok := eggErrStatus(err); ok {
		return code == http.StatusTooManyRequests || code >= 500
	}
	return false
}

// eggRetryDelay 指数退避 + 抖动。
func eggRetryDelay(attempt int) time.Duration {
	d := eggRetryBaseDelay << attempt
	return d + time.Duration(rand.Int63n(int64(eggRetryBaseDelay))) //nolint:gosec // 抖动不需要密码学随机
}

// sleepCtx 睡一小会儿;ctx 已结束就立刻返回 false(不占着名额干等)。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// eggTypedStatus 只认**带状态码的错误**(真实 giteeFetcher 给出的 errEggHTTPStatus)。
//
// 记「免试窗口/熔断」这种跨轮次的状态时用它:文字里带 "HTTP 451" 的错误可能是被包装过的
// 别的东西,不足以断言「这就是内容审查」;判断「要不要重试/能不能沿用」则是另一回事
// (见 eggErrStatus,那里连文字一起认,免得漏掉真实的拦截)。
func eggTypedStatus(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var st errEggHTTPStatus
	if errors.As(err, &st) {
		return st.Code, true
	}
	return 0, false
}

// eggErrStatus 取错误的 HTTP 状态码:既认 errEggHTTPStatus,也认「HTTP 451 …」这种
// 只剩文字的错误(替身/包装过的错误常常只有文字)。
func eggErrStatus(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var st errEggHTTPStatus
	if errors.As(err, &st) {
		return st.Code, true
	}
	msg := err.Error()
	for _, code := range []int{http.StatusUnavailableForLegalReasons, http.StatusNotFound,
		http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		if strings.Contains(msg, fmt.Sprintf("HTTP %d", code)) ||
			strings.Contains(msg, fmt.Sprintf("%d ", code)) {
			return code, true
		}
	}
	return 0, false
}

// eggBundleBlockedReason 把「整包这一步为什么没成」说成人话(写进日志与状态)。
func eggBundleBlockedReason(err error) string {
	code, ok := eggErrStatus(err)
	if !ok {
		if errors.Is(err, errEggNetwork) {
			return "整包请求失败(网络不可达)"
		}
		return ""
	}
	switch code {
	case http.StatusUnavailableForLegalReasons:
		return "整包 HTTP 451(内容审查)"
	case http.StatusNotFound:
		return "整包 HTTP 404(该路径不存在)"
	case http.StatusForbidden, http.StatusTooManyRequests:
		return fmt.Sprintf("整包 HTTP %d(被拒绝/限流)", code)
	default:
		return fmt.Sprintf("整包 HTTP %d", code)
	}
}

// fetchPlatformEggsForNamed 抓一个平台的 egg 集合。
//
// 抓取顺序(见文件头注释):
//  1. 整包 raw(条件请求,304 即认账);
//  2. 逐个 raw(主兜底:并发 + 条件请求 + 退避重试 + 缓存沿用,覆盖度须达 minCoverage);
//  3. 整包 API(最后手段:短超时 + 熔断);
//  4. 失败即保留上一份清单(调用方处理)。
//
// presetNames 非空时表示调用方已经知道候选文件名(例如 wine/proton 补充按 manifest 的
// runs_windows_binary_via 列筛出来的那批):此时不再去要目录清单,直接按这份名单逐个拉。
func (r *eggRegistry) fetchPlatformEggsForNamed(ctx context.Context, platform string,
	checkManifest bool, presetNames []string, minCoverage float64) (map[string]json.RawMessage, eggCacheMeta, error) {
	start := time.Now()
	meta := eggCacheMeta{FetchedAt: time.Now()}
	bundlePath := "eggs/" + platform + "/" + eggBundleFile
	var errs []string
	// hardFail 记录「链路级别」的失败(网络不可达等),用于决定要不要继续逐个回退。
	var hardFail error
	noteHardFail := func(err error) {
		if err != nil && fetchErrUnrecoverable(classifyFetchErr(err)) {
			hardFail = err
		}
	}
	// bundleReason 是「整包为什么没用上」的一句话(降级说明的素材)。
	bundleReason := ""
	cached := r.cachedFiles()
	prevETags := r.cachedETagsFor(platform)
	manBytes, manETag := []byte(nil), ""

	// finish 收尾:把覆盖率/路径/时延/降级原因与 manifest 指纹一起写进 meta。
	finish := func(files map[string]json.RawMessage, path, sha string, want int, degraded string) (map[string]json.RawMessage, eggCacheMeta, error) {
		meta.Source = path
		meta.Path = path
		meta.Degraded = degraded
		if sha != "" {
			// 整包路径记的是响应 ETag(不是内容 sha256):下次 If-None-Match 才能真的换到 304。
			meta.SHA = sha
		}
		meta.CoverageGot = len(files)
		meta.CoverageWant = want
		meta.ElapsedMs = time.Since(start).Milliseconds()
		meta.FullSweepAt = time.Now() // 这一轮覆盖了全平台:下次可以先只查 manifest
		if len(manBytes) == 0 && checkManifest {
			if man, etag, merr := r.manifestForSync(ctx); merr == nil {
				manBytes, manETag = man, etag
			}
		}
		meta.ManifestETag = manETag
		if len(manBytes) > 0 {
			meta.ManifestSHA = eggSHA256(manBytes)
			if checkManifest {
				meta.ManifestUsed = r.crossCheckManifest(files, manBytes)
			}
		}
		return files, meta, nil
	}

	// 1) 整包 raw:带 If-None-Match,仓库没变时 Gitee 直接回 304,不必重下 700KB。
	//    451/404 只记原因并进免试窗口 —— 绝不重试同一个 URL(浪费 + 更慢),
	//    立刻转逐个 raw 这条主兜底。
	if blocked, reason := r.rawBundleBlockedRecently(platform); blocked {
		bundleReason = reason + "(免试窗口内)"
		errs = append(errs, "raw 整包: "+reason+",窗口内跳过(直接走单文件)")
	} else if b, etag, err := r.fetchRawTextConditional(ctx, bundlePath, r.knownBundleSHA()); err == nil {
		files, perr := parseEggBundle(b)
		if perr == nil {
			sha := etag
			if sha == "" {
				sha = eggSHA256(b) // 拿不到 ETag 时退化成内容指纹(只影响展示/核对)
			}
			return finish(files, "raw-bundle", sha, len(files), "")
		}
		errs = append(errs, "raw 整包解析失败: "+perr.Error())
	} else if errors.Is(err, errEggNotModified) {
		// 仓库内容与上次完全相同:直接认账,不必重下也不必重解析。
		return nil, meta, errEggNotModified
	} else {
		errs = append(errs, "raw 整包: "+err.Error())
		bundleReason = eggBundleBlockedReason(err)
		if code, ok := eggTypedStatus(err); ok && (code == http.StatusUnavailableForLegalReasons || code == http.StatusNotFound) {
			r.noteRawBundleBlocked(platform, bundleReason)
		}
		noteHardFail(err)
	}

	// 2) 逐个 raw(主兜底)。文件名来源见 resolveEggNames(manifest raw 优先)。
	res := r.resolveEggNames(ctx, platform, presetNames, r.cachedFileNames(platform))
	errs = append(errs, res.errs...)
	if len(res.manifest) > 0 {
		manBytes, manETag = res.manifest, res.etag
	}
	names := res.names
	want := len(names)
	if want > eggPerFileLimit {
		want = eggPerFileLimit
	}

	var files map[string]json.RawMessage
	var perFileFailed []string
	coverageErr := ""
	// roundErr 记「这一轮整体不可信」的原因(覆盖率不足 / 一个文件都没核对上)。
	roundErr := ""
	if len(names) > 0 {
		// 链路级失败时先用一个文件探测:不通就别打上百个注定失败的请求。
		if hardFail != nil {
			probe := names[0]
			pctx, pcancel := context.WithTimeout(ctx, eggPerFileTimeout)
			_, perr := r.fetchRawText(pctx, "eggs/"+platform+"/"+probe)
			pcancel()
			if perr != nil {
				if c := classifyFetchErr(perr); fetchErrUnrecoverable(c) {
					return nil, meta, fmt.Errorf("%w: 资源仓库不可达(%v)", errEggNetwork, c)
				}
			}
		}
		out := r.fetchEggsPerFileRaw(ctx, platform, names, cached, prevETags)
		files, perFileFailed = out.files, out.failed
		// ETag 带平台前缀落盘(见 cachedETagsFor)。
		meta.ETags = map[string]string{}
		for n, tag := range out.etags {
			meta.ETags[platform+"/"+n] = tag
		}
		meta.Reused = out.reused
		if out.blocked > 0 {
			log.Printf("steam: 平台 %s 有 %d 个 egg 被 451/404 拦住(本地无旧副本,已跳过)", platform, out.blocked)
		}
		switch {
		case len(files) == 0:
			errs = append(errs, "逐个 raw 也没成功: "+capText(strings.Join(truncList(perFileFailed), ", "), 200))
		case out.verified == 0:
			// 一个文件都没和仓库核对上(全是「沿用被拦的旧副本」):这一轮其实什么都没验证,
			// 不能标成「刚刚同步」—— 宁可报失败保留上一份清单。
			roundErr = fmt.Sprintf("逐个回退只拿到本地旧副本(%d 个文件都没核对成功:整包与单文件都被 451 内容审查/不可达拦住),本轮不当作已同步",
				out.reused)
		case want >= eggMinExpectedFiles && len(files) < int(float64(want)*minCoverage):
			coverageErr = fmt.Sprintf("逐个拉取只拿到 %d/%d 个 egg(低于 %d%% 覆盖度),不采用这份残缺清单:%s",
				len(files), want, int(minCoverage*100),
				capText(strings.Join(truncList(perFileFailed), ", "), 200))
		case len(perFileFailed) > 0 || out.reused > 0:
			log.Printf("steam: 平台 %s 逐个回退拿到 %d/%d 个 egg(沿用缓存 %d 个,失败 %d 个,已按覆盖度阈值 %d%% 接受)",
				platform, len(files), want, out.reused, len(perFileFailed), int(minCoverage*100))
		}
	}

	// 覆盖度达标且确实核对过仓库 → 收工(整包被 451 拦并不等于平台失败,这是本轮的正常路径)。
	if coverageErr == "" && roundErr == "" && len(files) > 0 {
		degraded := ""
		if bundleReason != "" {
			degraded = bundleReason + " → 已按单文件回退"
		}
		return finish(files, "raw-per-file", "", want, degraded)
	}

	// 3) 整包 API(base64):**最后手段**。匿名 403 是常态,所以给短超时;
	//    熔断窗口内且手上已有可用清单时直接跳过(反正要保留旧清单,没必要再打一次)。
	if !r.apiBlockedRecently() || len(cached) == 0 {
		actx, acancel := context.WithTimeout(ctx, eggBundleAPITimeout)
		b, sha, err := r.fetchAPIContents(actx, bundlePath)
		acancel()
		if err == nil {
			if parsed, perr := parseEggBundle(b); perr == nil {
				degraded := ""
				if bundleReason != "" {
					degraded = bundleReason + " → 已按 API 整包回退"
				}
				return finish(parsed, "api-bundle", sha, len(parsed), degraded)
			} else {
				errs = append(errs, "API 整包解析失败: "+perr.Error())
			}
		} else {
			errs = append(errs, "API 整包(最后手段): "+err.Error())
			if code, ok := eggTypedStatus(err); ok &&
				(code == http.StatusForbidden || code == http.StatusTooManyRequests || code >= 500) {
				r.noteAPIBlocked()
			}
			noteHardFail(err)
		}
	} else {
		errs = append(errs, "API 整包(最后手段): 匿名 403 风控,熔断窗口内跳过")
	}

	if roundErr != "" {
		return nil, meta, fmt.Errorf("%s; 其它原因:%s", roundErr, joinCapped(errs, 2))
	}
	if coverageErr != "" {
		return nil, meta, fmt.Errorf("%s; 其它原因:%s", coverageErr, joinCapped(errs, 2))
	}
	if len(files) == 0 {
		if len(names) == 0 {
			return nil, meta, fmt.Errorf("没有拿到平台 %s 的 egg 清单:%s", platform, joinCapped(errs, 2))
		}
		return nil, meta, fmt.Errorf("逐个拉取也没成功:%s", joinCapped(errs, 3))
	}
	return nil, meta, fmt.Errorf("平台 %s 的 egg 清单不可用:%s", platform, joinCapped(errs, 3))
}

// fetchManifest 拉平台清单 CSV(失败只记日志:manifest 只是交叉校验,不是唯一来源)。
// 内部走 manifestForSync(条件请求 + 一次同步内共享 + 失败才退 API 最后手段)。
func (r *eggRegistry) fetchManifest(ctx context.Context) ([]byte, error) {
	man, _, err := r.manifestForSync(ctx)
	return man, err
}

// manifestForSync 取 PLATFORM-MANIFEST.csv:一个请求换「文件名 + 平台归属 + wine 标记」,
// 且是 API 匿名 403 期间**仍然可用**的那条 raw 路径。
//
//   - 带 If-None-Match:仓库没变就是 304(连 57KB 正文都不用下);
//   - 一次同步内共享(主清单要文件名/交叉校验,wine/proton 补充要 runs_windows_binary_via
//     列,两条线并行,不该各拉一遍);
//   - raw 拿不到才退 API contents(base64),而且给短超时 —— API 只是最后手段。
func (r *eggRegistry) manifestForSync(ctx context.Context) ([]byte, string, error) {
	c := &r.manifestCache
	c.mu.Lock()
	if len(c.man) > 0 && time.Since(c.at) < eggManifestCacheTTL {
		man, etag := c.man, c.etag
		c.mu.Unlock()
		return man, etag, nil
	}
	etag := c.etag
	c.mu.Unlock()
	if etag == "" {
		if d := r.snapshot(); d != nil {
			etag = d.manifestETag
		}
	}
	path := "eggs/" + eggManifestFile
	b, newETag, err := r.fetchRawTextConditional(ctx, path, etag)
	if errors.Is(err, errEggNotModified) {
		// 304:手上那份就是最新。内存里没有正文(刚重启)时,读落盘的那一份。
		if man, tag, ok := r.cachedManifestBytes(); ok {
			return man, tag, nil
		}
		b, newETag, err = r.fetchRawTextConditional(ctx, path, "")
	}
	if err != nil {
		// raw 拿不到(极少见):退 API,但**只给短超时**。
		actx, acancel := context.WithTimeout(ctx, eggListDirAPITimeout)
		ab, _, aerr := r.fetchAPIContents(actx, path)
		acancel()
		if aerr != nil {
			return nil, "", fmt.Errorf("manifest 不可用(raw: %v; API: %v)", err, aerr)
		}
		b, newETag, err = ab, "", nil
	}
	if len(b) == 0 {
		return nil, "", errors.New("manifest 响应为空")
	}
	c.mu.Lock()
	c.man, c.etag, c.sha, c.at = b, newETag, eggSHA256(b), time.Now()
	c.mu.Unlock()
	return b, newETag, nil
}

// cachedManifestBytes 返回当前手上那份 manifest 的正文(内存优先,其次落盘缓存),
// 以及它的 ETag。
func (r *eggRegistry) cachedManifestBytes() ([]byte, string, bool) {
	c := &r.manifestCache
	c.mu.Lock()
	man, etag := c.man, c.etag
	c.mu.Unlock()
	if len(man) > 0 {
		return man, etag, true
	}
	d := r.snapshot()
	if d == nil || len(d.manifestBytes) == 0 {
		return nil, "", false
	}
	return d.manifestBytes, d.manifestETag, true
}

// eggManifestWineNames 从 PLATFORM-MANIFEST.csv 里取「需要 wine/proton/mono 才能跑」的
// 文件名(runs_windows_binary_via 列非空)。
//
// 这是 wine/proton 补充的**候选名单**。列不存在/为空时返回
// nil,调用方回退到「整个 windows 目录」,不改变语义(见 supplementWindowsEggs)。
func eggManifestWineNames(csvBytes []byte, platform string) []string {
	if len(csvBytes) == 0 {
		return nil
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(csvBytes), "\ufeff")))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 2 {
		return nil
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	fileCol, ok := col["file_name"]
	if !ok {
		return nil
	}
	platCol, ok := col[strings.ToLower(platform)]
	if !ok {
		return nil
	}
	viaCol, ok := col["runs_windows_binary_via"]
	if !ok {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows[1:] {
		if len(row) <= fileCol || len(row) <= platCol || len(row) <= viaCol {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(row[platCol]), "yes") {
			continue
		}
		if strings.TrimSpace(row[viaCol]) == "" {
			continue
		}
		if name := strings.TrimSpace(row[fileCol]); name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// parseEggBundle 解析整包:支持
//
//	{"files": {"egg-1.json": {...} 或 "…json 文本…"}}    ← 对象形式
//	{"files": [{"name":"egg-1.json", ...}]}              ← 数组形式(兼容)
func parseEggBundle(b []byte) (map[string]json.RawMessage, error) {
	if !json.Valid(b) {
		return nil, fmt.Errorf("%w: 整包不是合法 JSON(前 120 字节:%s)", errEggStructureChanged, headText(b, 120))
	}
	var probe struct {
		Files json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(b, &probe); err != nil || len(probe.Files) == 0 {
		return nil, fmt.Errorf("%w: 整包缺少 files 字段(顶层键见 %s)", errEggStructureChanged, topKeysText(b))
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(probe.Files, &obj); err == nil {
		if len(obj) == 0 {
			return nil, fmt.Errorf("%w: 整包 files 为空", errEggStructureChanged)
		}
		return obj, nil
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(probe.Files, &arr); err != nil {
		return nil, fmt.Errorf("%w: 整包 files 既不是对象也不是数组", errEggStructureChanged)
	}
	out := map[string]json.RawMessage{}
	for _, item := range arr {
		var e struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(item, &e) != nil || e.Name == "" {
			continue
		}
		out[e.Name] = item
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: 整包 files 数组里没有可用的 name", errEggStructureChanged)
	}
	return out, nil
}

// eggReadBundleFile 读缓存里的整包(对象形式)。
func eggReadBundleFile(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseEggBundle(b)
}

// eggWriteAtomic 原子写文件(先写临时文件再 rename)。
func eggWriteAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// eggSHA256 给整包做一个内容指纹(缓存元信息里记录,便于核对仓库是否又变了)。
func eggSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// eggReadLimited 读取但不超过 maxBytes(超限视为异常,不静默截断)。
func eggReadLimited(r io.Reader, maxBytes int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, fmt.Errorf("响应体超过 %d 字节上限", maxBytes)
	}
	return b, nil
}

func truncList(v []string) []string {
	const maxN = 8
	if len(v) <= maxN {
		return v
	}
	return append(append([]string{}, v[:maxN]...), fmt.Sprintf("…(共 %d 个)", len(v)))
}

func headText(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// topKeysText 列出 JSON 顶层键(结构变化时的排查线索)。
func topKeysText(b []byte) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return "无法解析顶层键"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// joinCapped 拼接错误摘要并限制条数与长度(提示要给人看,不能是上百条 URL 的流水账)。
func joinCapped(parts []string, maxItems int) string {
	if len(parts) > maxItems {
		parts = append(append([]string{}, parts[:maxItems]...),
			fmt.Sprintf("…(共 %d 条原因)", len(parts)))
	}
	return capText(strings.Join(parts, "; "), eggMaxErrText)
}

// capText 截断过长文本。
func capText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// UseEggFetcherForTest 把抓取实现换成注入版,并返回还原函数:在不联网的前提下
// 复现「网络失败/限流/结构变化」,验证降级行为(保留上次成功清单 + 可读提示)。
func UseEggFetcherForTest(f EggFetcher) func() {
	prev := eggFetcherOverride.Load()
	if f == nil {
		eggFetcherOverride.Store(nil)
	} else {
		eggFetcherOverride.Store(&f)
	}
	return func() {
		eggFetcherOverride.Store(prev)
	}
}

// InitEggRegistryForTest 用指定数据目录与平台建注册表(返回还原函数)。
func InitEggRegistryForTest(dataDir, platform string) func() {
	prev := eggRegistryPtr.Load()
	prevInited := eggRegistryInited.Load()
	reg := newEggRegistry(dataDir, platform)
	reg.state.Store(loadEggCache(dataDir, platform))
	eggRegistryPtr.Store(reg)
	eggRegistryInited.Store(true)
	return func() {
		reg.stop()
		eggRegistryPtr.Store(prev)
		eggRegistryInited.Store(prevInited)
	}
}

// FetchEggsNowForTest 同步执行一次抓取并返回错误(绕过去抖与后台 goroutine)。
func FetchEggsNowForTest() error {
	reg := eggRegistryInstance()
	if reg == nil {
		return errors.New("egg 注册表未初始化")
	}
	ctx, cancel := context.WithTimeout(context.Background(), eggFetchTimeout)
	defer cancel()
	files, meta, err := reg.fetchPlatformEggs(ctx)
	if err != nil {
		reg.statusMu.Lock()
		reg.statusErr = capText(err.Error(), eggMaxErrText)
		reg.statusNote = reg.refreshNote(err)
		reg.statusMu.Unlock()
		return err
	}
	extra, rawExtra := reg.supplementWindowsEggs(ctx, &meta)
	return reg.applyFetched(files, meta, extra, rawExtra)
}
