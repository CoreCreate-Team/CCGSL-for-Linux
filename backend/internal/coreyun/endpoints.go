package coreyun

import (
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// 官方域名(部署级常量;与桌面端 core/CCGSLCloudConfig.h:49-50 逐字一致)。
//
// ⚠ 公网 DNS 里这两个名字是 NXDOMAIN(B2 §10.3)。它们**只是兜底终值**,
// 绝不是唯一来源:见包注释的取值优先级。测试/联调请用 CCGSL_CLOUD_BASE_URL 或
// WithEndpoints() 指到本地 mock。
const (
	OfficialAccountBaseURL  = "https://account.coreyun.net"
	OfficialTransferBaseURL = "https://saves.coreyun.net"
)

// DefaultClientID 是三方共用的身份常量(站点 NUXT_LOGIN_CLIENT_ID × 服务端绑定的授权码 ×
// 客户端兑换请求,三处必须逐字节相同)。与桌面端 core/CCGSLCloudConfig.h:57 一致。
// 空 clientId 必然 invalid_grant(见 B2 §2.1),所以配置里的空值一律回退到它。
const DefaultClientID = "ccgsl-desktop"

// 时间常量(桌面端单一来源:core/CCGSLHttpDownload.h:33,35 与 CCGSLLoopbackAuth.h:24)。
const (
	// DefaultRequestTimeout 小 JSON 请求(auth/me/list/rename/detail/init/complete)超时。
	DefaultRequestTimeoutSec = 30
	// DefaultReadTimeoutSec 读响应体超时。
	DefaultReadTimeoutSec = 60
	// ChunkSendTimeoutSec 单个分片 PUT 超时(5 分钟/片)。
	ChunkSendTimeoutSec = 300
	// DefaultLoginTimeoutSec 浏览器登录整体等待上限。
	//
	// 180s 的取值依据(B2 §5.5 末段):站点短信验证码 TTL 默认 300s ⇒ 必须 < 300,
	// 否则出现"应用还在等、页面上的码已过期"的必然失败窗口;一次性授权码 TTL ≤ 60s
	// 只需覆盖"回调到达 → 发起兑换"(毫秒级);剩下约 2 分钟留给"找手机→读短信→回浏览器"。
	DefaultLoginTimeoutSec = 180
	// minLoginTimeoutSec / maxLoginTimeoutSec 是配置值的安全夹取范围
	// (下界保证测试可注入短超时,上界保证不会比浏览器会话长得离谱)。
	minLoginTimeoutSec = 1
	maxLoginTimeoutSec = 900
	// DefaultPasteTimeoutSec 是「粘贴回调地址」窗口的长度(秒):回环等待**超时之后**
	// 单独再给的一段(方案 C,见 paste.go 的文件头)。
	//
	// 取值依据:
	//   - 服务端一次性授权码 TTL **≤ 60s**(ccgsl-cloudsave/internal/passport/authorization.go:36
	//     AuthCodeTTL = 60 * time.Second;:91-93 硬夹上限)⇒ 界面必须明确告诉用户
	//     "授权码有效期很短(约 60 秒),请尽快粘贴",窗口开得长**不代表**码能等那么久;
	//   - 窗口要覆盖"回环超时(默认 180s)之后,用户回到站点重新走一遍短信/验证 → 抄地址 →
	//     粘回来"这条人工链路 ⇒ 300s 足够,并且把 PKCE verifier 的内存驻留上限钉在
	//     LoginTimeout + PasteTimeout(默认 180+300 = 480s;配置夹取的最坏组合是
	//     900+1800 = 2700s ≈ 45 分钟,见下方 min/max 两个夹取范围)。
	DefaultPasteTimeoutSec = 300
	// minPasteTimeoutSec / maxPasteTimeoutSec 是粘贴窗口的夹取范围
	// (下界保证"至少让人来得及粘一次",上界保证秘密不会无限期留在内存里)。
	minPasteTimeoutSec = 30
	maxPasteTimeoutSec = 1800
)

// 环境变量名(仓库既有约定 CCGSL_*;见 internal/steam/eggs_repo.go:208)。
//
// 优先级说明:环境变量**高于**配置文件 —— 运维/测试做一次性的
// `CCGSL_CLOUD_BASE_URL=http://127.0.0.1:8080 ./bin/ccgsl-linux` 时不必改配置文件。
const (
	EnvBaseURL           = "CCGSL_CLOUD_BASE_URL"            // account 域基址
	EnvTransferBaseURL   = "CCGSL_CLOUD_TRANSFER_BASE_URL"   // transfer 域基址
	EnvClientID          = "CCGSL_CLOUD_CLIENT_ID"           // clientId(默认 ccgsl-desktop)
	EnvLoginTimeoutSec   = "CCGSL_CLOUD_LOGIN_TIMEOUT_SEC"   // 登录等待上限(秒,默认 180)
	EnvRequestTimeoutSec = "CCGSL_CLOUD_REQUEST_TIMEOUT_SEC" // 小 JSON 请求超时(秒,默认 30)
	EnvAllowInsecureHTTP = "CCGSL_CLOUD_ALLOW_INSECURE_HTTP" // "1" ⇒ 允许非回环的 http:// 基址
	EnvPasteTimeoutSec   = "CCGSL_CLOUD_PASTE_TIMEOUT_SEC"   // 粘贴窗口长度(秒,默认 300)
)

// 配置键名(组 Cloud;与桌面端 CCGSLConfigDefaults.cpp:104-127 同名)。
//
//	Cloud.baseUrl           account 域基址(桌面端同键名;桌面端已不再读它,Linux 端口读)
//	Cloud.transferBaseUrl   transfer 域基址(同上)
//	Cloud.clientId          三方共用身份常量(默认 ccgsl-desktop)
//	Cloud.appKey            桌面端保留键:**云存档所有请求都不发它**(B2 §2.1),这里只维护键名
//	Cloud.loginTimeoutSec   Linux 附加:登录等待上限(秒)
//	Cloud.pasteLoginTimeoutSec Linux 附加:粘贴窗口长度(秒)
//	Cloud.requestTimeoutSec Linux 附加:小 JSON 请求超时(秒)
//	Cloud.allowInsecureHTTP Linux 附加:允许非回环 http:// 基址(默认 false)
const (
	cfgGroup = "Cloud"

	CfgBaseURL           = "baseUrl"
	CfgTransferBaseURL   = "transferBaseUrl"
	CfgClientID          = "clientId"
	CfgAppKey            = "appKey"
	CfgLoginTimeoutSec   = "loginTimeoutSec"
	CfgPasteTimeoutSec   = "pasteLoginTimeoutSec"
	CfgRequestTimeoutSec = "requestTimeoutSec"
	CfgAllowInsecureHTTP = "allowInsecureHTTP"
)

// Endpoints 是一次求值后的两个域基址与相关旋钮(桌面端 CloudEndpoints 的 Go 形态)。
//
// Account  / Transfer 规范化后形如 "https://host:port",**不含**结尾 '/'。
type Endpoints struct {
	Account  string
	Transfer string
	ClientID string
	// AppKey 只做配置键名的镜像;**云存档的任何请求都不发它**(B2 §2.1 全仓 grep 结论)。
	// 保留字段是为了让"桌面版读同一份配置"的假设成立,以及将来若服务端启用 AppKey 时有位置可放。
	AppKey string
	// LoginTimeout 浏览器登录整体等待上限(B10)。
	LoginTimeout time.Duration
	// PasteTimeout 是"回环等待超时之后"的粘贴窗口长度(方案 C,默认 300s)。
	// 与 LoginTimeout 相互独立:前者是"回环回调等多久",后者是"等你把地址粘回来等多久"。
	PasteTimeout time.Duration
	// RequestTimeout 小 JSON 请求超时(auth/me/backup 元数据)。
	RequestTimeout time.Duration
	// ReadTimeout 读响应体超时。
	ReadTimeout time.Duration
	// AllowInsecureHTTP 允许基址用 http:// 指向**非回环**主机。
	// 回环地址(127.0.0.0/8、localhost、[::1])上的 http:// 永远允许 —— 本地 mock 与
	// 自测就是这个形态。默认 false 意味着"非回环必须 https",凭据不会明文过网。
	AllowInsecureHTTP bool
}

// OfficialEndpoints 返回官方兜底的端点(不含任何覆盖)。
func OfficialEndpoints() Endpoints {
	return Endpoints{
		Account:        OfficialAccountBaseURL,
		Transfer:       OfficialTransferBaseURL,
		ClientID:       DefaultClientID,
		LoginTimeout:   DefaultLoginTimeoutSec * time.Second,
		PasteTimeout:   DefaultPasteTimeoutSec * time.Second,
		RequestTimeout: DefaultRequestTimeoutSec * time.Second,
		ReadTimeout:    DefaultReadTimeoutSec * time.Second,
	}
}

// ---------------------------------------------------------------------------
// 进程内覆盖(仅测试/本地联调):桌面端的 setTestEndpointOverride 同形。
// 生产进程不调用它 ⇒ override 恒为 nil。原子换指针,读侧无锁。
// ---------------------------------------------------------------------------

var (
	overrideMu  sync.RWMutex
	overridePtr *Endpoints
)

// SetInProcessOverride 装上一个进程内端点覆盖,返回恢复函数(务必 defer 调用)。
//
// **仅自测/本地联调**:它是把两个域指向本地 mock 最直接的方式,生产代码不得调用。
func SetInProcessOverride(ep Endpoints) (restore func()) {
	overrideMu.Lock()
	prev := overridePtr
	cp := ep
	overridePtr = &cp
	overrideMu.Unlock()
	return func() {
		overrideMu.Lock()
		overridePtr = prev
		overrideMu.Unlock()
	}
}

func inProcessOverride() *Endpoints {
	overrideMu.RLock()
	defer overrideMu.RUnlock()
	return overridePtr
}

// Resolve 求值端点。cfg 可为 nil(纯环境变量 / 常量)。
//
// 每一步的取值都用 firstNonEmpty 逐层兜:空串 = "走下一层",与桌面端
// "Cloud.baseUrl 为空 = 用官方默认" 的语义一致。
// 非法值**不会**被采用(记一行只含 host 的日志后继续兜底),免得一个手滑的地址把登录打成
// "请求发到了奇怪的地方"。
func Resolve(cfg *config.Config) Endpoints {
	// ① 官方常量兜底。
	ep := OfficialEndpoints()

	// ③ 配置文件(桌面端同键名)。
	if cfg != nil {
		ep.Account = firstNonEmpty(cfg.Str(cfgGroup, CfgBaseURL, ""), ep.Account)
		ep.Transfer = firstNonEmpty(cfg.Str(cfgGroup, CfgTransferBaseURL, ""), ep.Transfer)
		ep.ClientID = firstNonEmpty(cfg.Str(cfgGroup, CfgClientID, ""), ep.ClientID)
		ep.AppKey = cfg.Str(cfgGroup, CfgAppKey, "")
		ep.LoginTimeout = secondsToDuration(clampInt(cfg.Num(cfgGroup, CfgLoginTimeoutSec,
			DefaultLoginTimeoutSec), minLoginTimeoutSec, maxLoginTimeoutSec))
		ep.PasteTimeout = secondsToDuration(clampInt(cfg.Num(cfgGroup, CfgPasteTimeoutSec,
			DefaultPasteTimeoutSec), minPasteTimeoutSec, maxPasteTimeoutSec))
		ep.RequestTimeout = secondsToDuration(
			clampInt(cfg.Num(cfgGroup, CfgRequestTimeoutSec, DefaultRequestTimeoutSec), 1, 600))
		ep.AllowInsecureHTTP = cfg.Bool(cfgGroup, CfgAllowInsecureHTTP, false)
	}

	// ② 环境变量(高于配置文件)。
	ep.Account = firstNonEmpty(os.Getenv(EnvBaseURL), ep.Account)
	ep.Transfer = firstNonEmpty(os.Getenv(EnvTransferBaseURL), ep.Transfer)
	ep.ClientID = firstNonEmpty(os.Getenv(EnvClientID), ep.ClientID)
	if n, ok := envSeconds(EnvLoginTimeoutSec); ok {
		ep.LoginTimeout = secondsToDuration(clampInt(n, minLoginTimeoutSec, maxLoginTimeoutSec))
	}
	if n, ok := envSeconds(EnvPasteTimeoutSec); ok {
		ep.PasteTimeout = secondsToDuration(clampInt(n, minPasteTimeoutSec, maxPasteTimeoutSec))
	}
	if n, ok := envSeconds(EnvRequestTimeoutSec); ok {
		ep.RequestTimeout = secondsToDuration(clampInt(n, 1, 600))
	}
	if v := strings.TrimSpace(os.Getenv(EnvAllowInsecureHTTP)); v == "1" || strings.EqualFold(v, "true") {
		ep.AllowInsecureHTTP = true
	}

	// ⓪ 进程内覆盖(测试/联调)优先级最高。
	if ov := inProcessOverride(); ov != nil {
		o := *ov
		// 只覆盖显式给了值的字段:空字段沿用下层结果(便于"只改 account 域"。
		if strings.TrimSpace(o.Account) != "" {
			ep.Account = o.Account
		}
		if strings.TrimSpace(o.Transfer) != "" {
			ep.Transfer = o.Transfer
		}
		if strings.TrimSpace(o.ClientID) != "" {
			ep.ClientID = o.ClientID
		}
		if o.LoginTimeout > 0 {
			ep.LoginTimeout = o.LoginTimeout
		}
		if o.PasteTimeout > 0 {
			ep.PasteTimeout = o.PasteTimeout
		}
		if o.RequestTimeout > 0 {
			ep.RequestTimeout = o.RequestTimeout
		}
		if o.ReadTimeout > 0 {
			ep.ReadTimeout = o.ReadTimeout
		}
		if o.AllowInsecureHTTP {
			ep.AllowInsecureHTTP = true
		}
	}

	// 规范化 + 兜底。
	ep.Account = normalizeBase(ep.Account, ep.AllowInsecureHTTP, "Cloud."+CfgBaseURL)
	ep.Transfer = normalizeBase(ep.Transfer, ep.AllowInsecureHTTP, "Cloud."+CfgTransferBaseURL)
	if ep.Account == "" {
		ep.Account = OfficialAccountBaseURL // 常量本身不可能非法;真被改坏时宁可用官方域
	}
	if ep.Transfer == "" {
		// 末层保险:**不跟随** account 域(桌面端 CCGSLCloudConfig.cpp:100-110 同口径:
		// transfer 空 ⇒ 官方传输域;只有官方传输域常量本身被改成空串才轮到回退 A)。
		ep.Transfer = OfficialTransferBaseURL
	}
	if strings.TrimSpace(ep.ClientID) == "" {
		ep.ClientID = DefaultClientID
	}
	if ep.LoginTimeout <= 0 {
		ep.LoginTimeout = DefaultLoginTimeoutSec * time.Second
	}
	if ep.PasteTimeout <= 0 {
		ep.PasteTimeout = DefaultPasteTimeoutSec * time.Second
	}
	if ep.RequestTimeout <= 0 {
		ep.RequestTimeout = DefaultRequestTimeoutSec * time.Second
	}
	if ep.ReadTimeout <= 0 {
		ep.ReadTimeout = DefaultReadTimeoutSec * time.Second
	}
	return ep
}

// normalizeBase 规范化基址:去空白、去结尾 '/'、校验形状。
// 形状不合法(解析不出 host / scheme 不是 http(s) / 非回环却用 http 且未显式放行)
// ⇒ 返回空串(调用方兜底),并记一行**只含 host 脱敏结果**的日志。
func normalizeBase(raw string, allowInsecureHTTP bool, keyForLog string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for strings.HasSuffix(s, "/") {
		s = strings.TrimSuffix(s, "/")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		log.Printf("coreyun: %s 不是合法基址(host 解析为空),已忽略并使用兜底值 host=%s",
			keyForLog, HostForLog(raw))
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		log.Printf("coreyun: %s 的 scheme 不是 http(s),已忽略并使用兜底值 host=%s",
			keyForLog, HostForLog(raw))
		return ""
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		// 基址必须恰好是 `scheme://host[:port]`:
		//   · userinfo/query/fragment 会把请求(含 Bearer 头)送到不受控的位置;
		//   · 带路径前缀会让"`/health` 是根路径例外""纯字符串拼接"两条契约变得含糊
		//     (拼出来是 `https://host/prefix/health` 还是 `/health`,没有唯一答案)。
		// 一律拒绝 + **只记 host 脱敏结果**,然后兜底。
		log.Printf("coreyun: %s 不是纯 `scheme://host[:port]` 形态(含 userinfo/query/fragment/路径),"+
			"已忽略并使用兜底值 host=%s", keyForLog, HostForLog(raw))
		return ""
	}
	if scheme == "http" && !allowInsecureHTTP && !hostIsLoopback(u.Hostname()) {
		// 非回环 http ⇒ 凭据会明文过网。这是"显式放行才允许"的闸门。
		log.Printf("coreyun: %s 是非回环的 http 地址(凭据会明文过网),已忽略并使用兜底值 host=%s"+
			";确需如此请设 Cloud.%s=true", keyForLog, HostForLog(raw), CfgAllowInsecureHTTP)
		return ""
	}
	return scheme + "://" + u.Host
}

// HostForLog 把一条地址裁成只含 host 的字符串(桌面端 addressHostForLog 的 Go 形态,
// 规则见 core/CCGSLCloudConfig.h:88-100):
//
//	丢 scheme → 丢 userinfo(按**最后一个** '@' 切)→ 丢 path/query/fragment → 丢端口 →
//	白名单校验(只允许字母数字 . - _ : [ ]),否则固定占位符。
//
// 为什么必须有它:基址是**用户手填的自由文本**,原样进日志等于把 userinfo / 查询串抄进
// 日志文件(日志会被贴进工单/报告)。诊断只需要"哪个域"。
func HostForLog(address string) string {
	s := address
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	// 丢端口:IPv6 字面量 [::1]:8080 ⇒ 留 [::1];裸 IPv6 无端口可切 ⇒ 原样。
	if strings.HasPrefix(s, "[") {
		if i := strings.LastIndex(s, "]"); i >= 0 {
			s = s[:i+1]
		}
	} else if i := strings.LastIndex(s, ":"); i >= 0 && strings.Count(s, ":") == 1 && isAllDigits(s[i+1:]) {
		// 只有"最后一个 ':' 后面全是数字"才当作端口切掉 —— 否则会把裸 IPv6(`::1`)
		// 从中间切开(桌面端 addressHostForLog 的同一取舍:"裸 IPv6 没有端口可切 ⇒ 原样")。
		s = s[:i]
	}
	if s == "" {
		return "<无法解析的地址>"
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '-' || r == '_' || r == ':' || r == '[' || r == ']'
		if !ok {
			return "<无法解析的地址>"
		}
	}
	return s
}

// hostIsLoopback 判断 host 是否是回环名字/地址(127.0.0.0/8、::1、localhost)。
//
// ⚠ 只用于"要不要强制 https"这个闸门;真正的安全边界在回环回调服务器里(B4),
// 那里**只认 127.0.0.0/8 字面量,不做任何名字解析**(名字可被 hosts 改写)。
func hostIsLoopback(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// isAllDigits 判断 s 非空且全是 ASCII 数字。
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func secondsToDuration(sec int) time.Duration {
	return time.Duration(sec) * time.Second
}

func envSeconds(key string) (int, bool) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
