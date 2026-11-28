// 官方通道的部署常量与**每用户凭据**取数面。
//
// 变更来由(commit 241b266 / bfe0337,2026-09-23):官方 AI 从"编译期共享 Key +
// 客户端钉死的 omnicoder-9b"换成"deepseek-gateway + 通行证登录后按用户下发的虚拟 Key"。
//
//	· 旧的编译期共享 Key 常量(kOfficialAiApiKey)**整行删除** —— 桌面端还用一个
//	  同名的不完整类型把它占住,让"加回来"变成编译错误(Go 没有等价物;这里的负对照是:
//	  本文件不含任何凭据字面量,且全包**没有任何周期性 AI 出站**);
//	· 旧的 4.5 分钟 keep-alive 线程**不移植**:把探活指向新域 = 每 4.5 分钟烧一次
//	  每个用户的额度。现在只有用户真的发消息时才发一次请求。
//
// 地址与模型**正常情况下都由服务端下发**(coreyun.AiCredential.BaseURL / .Model);
// 下面两个常量只是"服务端没给这一项"时的兜底。⚠ 客户端**不得**把官方模型钉死。
package ai

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

const (
	// officialBaseURL 是**真实部署域**的兜底基址(桌面 kOfficialAiBaseUrl,那边用
	// static_assert 把常量与字面量钉死)。⚠ 不带 /v1:chat 路径由 completionEndpoint
	// 统一追加 "/v1/chat/completions"(桌面 CCGSLLocalAgent.cpp:552-556)。
	officialBaseURL = "https://deepseekv4.coreyun.net"
	// officialModel 是服务端没下发 model 时的兜底(桌面 kOfficialAiModel)。
	// 2026-09-08 曾把官方模型**客户端钉死**为 omnicoder-9b;2026-09-23 的 241b266
	// 明确撤销:模型随服务端下发,换模型不需要发版。**不要**再钉死模型名。
	officialModel = "deepseek-flash"

	// selfHostedDefaultBaseURL / selfHostedDefaultModel 是自备通道的兜底
	// (桌面 kSelfHostedDefaultBaseUrl 与 AiDirect.model 的默认值)。
	selfHostedDefaultBaseURL = "https://api.deepseek.com"
	selfHostedDefaultModel   = "deepseek-chat"

	// officialTermsConfigGroup / Key 是条款接受状态的落盘位置
	// (与桌面 AiDirect.officialTermsAccepted 键名逐字一致)。
	officialTermsConfigGroup = "AiDirect"
	officialTermsConfigKey   = "officialTermsAccepted"
)

// CredentialSource 是「官方 AI 凭据 + 通行证登录状态」的读取面。
//
// 生产实现就是已合并的 internal/coreyun 服务(*coreyun.Service 天然满足本接口:
// AiCredential() 返回**生效**凭据 —— 账号优先、没有账号才用公共池,**16 键**里的
// anonymous/day/state/pool/blocked/notice/noticeText 随凭据一起落盘,见 coreyun/client.go
// 的 AiAccount;IsLoggedIn() 是纯本地判定)。留成接口只为让 AI 包单测能注入假凭据,
// **不改变生产取数路径**。
type CredentialSource interface {
	// AiCredential 返回**生效**凭据(账号优先,其次公共池);没有凭据时 ok=false。
	AiCredential() (coreyun.AiCredential, bool)
	// IsLoggedIn 本机有没有可用通行证 token(纯本地,不打网络)。
	IsLoggedIn() bool
	// AiAccountCredentialReady / AiAnonCredentialReady 是**两个文件各自的**存在性:
	// 登录引导的判据要区分"账号凭据在"/"只有池子凭据(工作状态)"/"两份都没有"。
	AiAccountCredentialReady() bool
	AiAnonCredentialReady() bool
}

// CredentialEnsurer 是「尽力弄到一份能用的凭据 / 402 之后强制重取一次」的可选能力。
//
// 为什么拆成**可选**接口(而不是塞进 CredentialSource):旧的测试替身只实现了"读"
// 也有意义(它们要验的是闸门,不是取数)。生产实现(*coreyun.Service)两条都有;
// 没实现的替身 ⇒ 代码退化成"不尝试获取",既不 panic 也不假装成功。
type CredentialEnsurer interface {
	// EnsureOfficialCredential 尽力弄到一份凭据;`refreshPoolAlways` 只在"生效的是池子
	// 凭据"时有意义(池子 Key 每天轮换,页面入口要保鲜)。
	EnsureOfficialCredential(refreshPoolAlways bool) (coreyun.AiCredential, error)
	// RefetchOfficialCredential 是 402 之后的强制重取(模式跟随**当前生效的那一份**)。
	RefetchOfficialCredential() (coreyun.AiCredential, error)
}

// SetCredentialSource 注入凭据读取面(测试用;生产走默认的 coreyun 仓库)。
func (s *Session) SetCredentialSource(src CredentialSource) {
	s.mu.Lock()
	s.creds = src
	s.mu.Unlock()
}

// credentialSource 惰性构造默认凭据读取面。
//
// coreyun.New(cfg) 只做"端点解析 + 构造仓库句柄":不登录、不联网、不发任何请求。
// 面板 api 层那个 Service 实例持有的是**内存里的登录会话**;凭据本身落在
// <dataDir>/coreyun/ai_account.json,同一进程里任何实例读到的都是同一份
// (见 coreyun/store.go 的落点说明)。
func (s *Session) credentialSource() CredentialSource {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.creds != nil {
		return s.creds
	}
	svc, err := coreyun.New(s.cfg)
	if err != nil {
		return nil
	}
	// ★ 必须包一层签名适配:见 coreyunCredentialSource 的说明(裸 *coreyun.Service
	// **永远不满足** CredentialEnsurer,这正是缺陷 1)。
	s.creds = &coreyunCredentialSource{Service: svc, timeout: credentialFetchTimeout}
	return s.creds
}

// credentialFetchTimeout 是 AI 循环内一次凭据取数的**上界**。
//
// 取值与 api 层「刷新/尽力获取凭据」两条路由同一个量级(coreyunRefreshTimeout = 45s):
// 一次小 JSON 请求,超过它再等没有意义;而且这条路径跑在**模型请求的重试阶梯里**,
// 不许把整段对话挂在一个不可达的账号服务上(接口本身不带 ctx,所以只能由本层自设上限)。
const credentialFetchTimeout = 45 * time.Second

// coreyunCredentialSource 是**生产**凭据来源:让 *coreyun.Service 直接满足本包的两个接口。
//
// 为什么需要这一层(缺陷 1:生产接线坏了):
//   - `CredentialSource` / `CredentialEnsurer` 是**不带 ctx** 的两个小接口(AI 包只在这里
//     读凭据、重取凭据);
//   - `*coreyun.Service` 的取数入口**带 ctx**(`EnsureOfficialAiCredentialNow(ctx, bool)` /
//     `RefetchOfficialAiCredentialNow(ctx)`)—— 它们与 coreyun 的 store / 登录态 / 429 冷却
//     闸共用一个实例,签名不能为 AI 包单独削掉;
//   - Go 的接口满足是**签名级**的 ⇒ `svc.(CredentialEnsurer)` 在生产上**恒为假**。表现:
//     402 之后的重取永远失败("当前凭据来源不支持重新获取官方 AI 凭据"),首用自动取公共池
//     凭据也一个字节都不发(`resolveProvider` 的 bootstrap 静默落空)。
//
// 本层只做**签名适配**:把调用转发到**同一个** Service 实例的同名方法,不复制任何取数逻辑
// ("有账号用账号、否则用公共池"、"已有生效凭据 ⇒ 零请求"、"池子每天轮换要保鲜"、
// "账号成功即作废池子"、"429 冷却"全部在 coreyun 那一侧,唯一一份)⇒ 免登录公共池那条路
// 的行为与 api 层 `POST /api/coreyun/ai/credential/ensure` 走的是**同一个函数**,不会漂。
//
// 方法提升(嵌入 *coreyun.Service)提供另一半:`AiCredential` / `IsLoggedIn` /
// `AiAccountCredentialReady` / `AiAnonCredentialReady` 原样转发,所以 CredentialSource
// 也由本层满足 —— 生产只注入这一个对象,不存在"读走一个、写走另一个"的分裂。
type coreyunCredentialSource struct {
	*coreyun.Service
	timeout time.Duration
}

// EnsureOfficialCredential 尽力弄到一份凭据(refreshPoolAlways 只在生效的是池子凭据时有意义)。
func (c *coreyunCredentialSource) EnsureOfficialCredential(refreshPoolAlways bool) (coreyun.AiCredential, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	return c.Service.EnsureOfficialAiCredentialNow(ctx, refreshPoolAlways)
}

// RefetchOfficialCredential 是 402 之后的强制重取(模式跟随**当前生效的那一份**)。
func (c *coreyunCredentialSource) RefetchOfficialCredential() (coreyun.AiCredential, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	return c.Service.RefetchOfficialAiCredentialNow(ctx)
}

// credential 返回本机**生效**的官方 AI 凭据(账号优先,其次公共池);
// 第二返回值为 false 表示"两个文件都没有可用凭据"。
func (s *Session) credential() (coreyun.AiCredential, bool) {
	src := s.credentialSource()
	if src == nil {
		return coreyun.AiCredential{}, false
	}
	return src.AiCredential()
}

// accountCredentialReady / anonCredentialReady 是两个凭据文件各自的存在性
// (登录引导的输入;替身没实现对应方法时按"没有"处理)。
func (s *Session) accountCredentialReady() bool {
	src := s.credentialSource()
	if src == nil {
		return false
	}
	if r, ok := src.(interface{ AiAccountCredentialReady() bool }); ok {
		return r.AiAccountCredentialReady()
	}
	cred, ok := src.AiCredential()
	return ok && !cred.Anonymous // 退化成"生效凭据就是账号凭据"
}

func (s *Session) anonCredentialReady() bool {
	src := s.credentialSource()
	if src == nil {
		return false
	}
	if r, ok := src.(interface{ AiAnonCredentialReady() bool }); ok {
		return r.AiAnonCredentialReady()
	}
	cred, ok := src.AiCredential()
	return ok && cred.Anonymous // 退化成"生效凭据就是池子凭据"
}

// ensureOfficialCredential 尽力弄到一份能用的凭据(桌面 ensureOfficialAiCredentialNow)。
//
// 替身没实现 CredentialEnsurer ⇒ 返回 notSupported=true,调用方**不许**据此断言任何
// "服务端说了什么"(那只是"这个替身不会取数")。生产实现是 *coreyun.Service。
func (s *Session) ensureOfficialCredential(refreshPoolAlways bool) (coreyun.AiCredential, error, bool) {
	src := s.credentialSource()
	if src == nil {
		return coreyun.AiCredential{}, errors.New("通行证服务不可用,无法获取官方 AI 凭据"), false
	}
	e, ok := src.(CredentialEnsurer)
	if !ok {
		return coreyun.AiCredential{}, nil, true
	}
	c, err := e.EnsureOfficialCredential(refreshPoolAlways)
	return c, err, false
}

// refetchOfficialCredential 是 402 之后的强制重取(桌面 refetchOfficialAiCredentialNow)。
// 替身没实现时返回 (零值, err, false):调用方据此走"重取失败"那一支 —— 它给的终态文案
// 是"我们没换到新凭据",而不是"额度用完了"(诚实性优先)。
func (s *Session) refetchOfficialCredential() (coreyun.AiCredential, error) {
	src := s.credentialSource()
	if src == nil {
		return coreyun.AiCredential{}, errors.New("通行证服务不可用,无法刷新官方 AI 凭据")
	}
	e, ok := src.(CredentialEnsurer)
	if !ok {
		return coreyun.AiCredential{}, errors.New("当前凭据来源不支持重新获取官方 AI 凭据")
	}
	return e.RefetchOfficialCredential()
}

// credentialIsAnonymous 报告"当前**生效**凭据是不是公共池那一份"。
//
// 它是 402 终态文案与进度文案的**唯一**模式判据(桌面 loop 里那句
// `ai::loadEffectiveAiAccount().anonymous` 同一处):
// 有账号的人要读产品定稿那句,没有账号的人要读公共池那句 —— 两者逐字不同。
func (s *Session) credentialIsAnonymous() bool {
	cred, ok := s.credential()
	return ok && cred.Anonymous
}

// passportLoggedIn 是纯本地判定:本机有没有可用通行证 token(不打网络)。
func (s *Session) passportLoggedIn() bool {
	src := s.credentialSource()
	if src == nil {
		return false
	}
	return src.IsLoggedIn()
}

// officialQuotaExhausted 走 coreyun 的**唯一判据**(而不是"百分比取整成 0"):
// 要求 virtualKey 非空,再看服务端下发的 state(14 键契约时 state 权威:
// state=='exhausted';池干时服务端**故意**给 service_degraded ⇒ 绝不算额度用尽),
// 旧 9 键部署才退回 exhausted / granted & remaining。
// ⇒ 未开通(没有凭据)永远不会被判成"额度用完",而是走登录引导。
func (s *Session) officialQuotaExhausted() bool {
	cred, ok := s.credential()
	if !ok {
		return false
	}
	return coreyun.AiQuotaExhausted(cred)
}

// QuotaPercentRemaining 是额度条的百分比(**剩余**口径,0..100)。
//
// 取数口径见 coreyun.AiPercentRemainingFor:**服务端下发的 percentRemaining 优先**
// (服务端权威;修复前我们丢掉它、本地用 int() 截断重算,与服务端 Math.round 差 1%),
// 只有旧 9 键部署才本地兜底,且兜底与服务端同口径。
func (s *Session) QuotaPercentRemaining() int {
	cred, ok := s.credential()
	if !ok {
		return 0
	}
	return coreyun.AiPercentRemainingFor(cred)
}

// LoginNeed 是"该不该在 AI 页给登录入口"的**四态**判据(纯函数在 coreyun):
//   - 走自备服务商 / **账号**凭据已就绪 ⇒ none;
//   - 未登录但**公共池**凭据就绪 ⇒ anonymous —— **这是一个工作状态**(能用!):
//     不拦发送、不弹"需要登录"窗,只在界面顶部给一个"升级为账号额度"的可选入口;
//   - 已登录但账号凭据没取到 ⇒ credential_missing(给「重试获取」,不是再登录一次);
//   - 未登录且两份凭据都没有 ⇒ upgrade(登录入口 = 升级路径,**不是**准入门槛)。
//
// 额度用尽**不会**掉进登录引导:账号凭据就绪 ⇒ 第一分支直接 none(桌面同序)。
func (s *Session) LoginNeed(usingOfficialServer bool) coreyun.AiLoginNeed {
	return coreyun.AiLoginNeedOf(usingOfficialServer,
		s.accountCredentialReady(), s.anonCredentialReady(), s.passportLoggedIn())
}

// LoginNeedIsWorking 报告当前登录需要状态是不是"已经能用"(发送路径据此**不拦**)。
func (s *Session) LoginNeedIsWorking(usingOfficialServer bool) bool {
	return coreyun.AiLoginNeedIsWorkingState(s.LoginNeed(usingOfficialServer))
}

// termsAccepted 读条款接受状态(桌面 aiTermsAccepted)。
func (s *Session) termsAccepted() bool {
	return s.cfg.Bool(officialTermsConfigGroup, officialTermsConfigKey, false)
}

// AcceptTerms 记录条款接受(桌面 acceptAiTerms)。前端也可以直接写
// AiDirect.officialTermsAccepted(设置页走 POST /api/settings)。
func (s *Session) AcceptTerms() error {
	return s.cfg.Set(officialTermsConfigGroup, officialTermsConfigKey, true)
}

// ---- 官方域名形态判据(纯函数;与桌面 aiHostOfUrl / aiHostIsOwnDeployment /
// aiAddressIsObsoleteOwnDeployment 同口径)----

// aiHostOfURL 从 URL 取 host:小写、去 scheme/userinfo/路径/端口;取不出来给空串。
func aiHostOfURL(raw string) string {
	rest := strings.TrimSpace(raw)
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	if strings.HasPrefix(rest, "[") { // IPv6 字面量
		j := strings.Index(rest, "]")
		if j < 0 {
			return ""
		}
		rest = rest[:j+1]
	} else if i := strings.Index(rest, ":"); i >= 0 && i == strings.LastIndex(rest, ":") {
		rest = rest[:i]
	}
	return strings.ToLower(rest)
}

// aiOfficialDomainTail 是官方域名的**后缀尾**(去掉第一个标签),从部署常量推导。
func aiOfficialDomainTail() string {
	host := aiHostOfURL(officialBaseURL)
	if i := strings.Index(host, "."); i >= 0 {
		return host[i:]
	}
	return ""
}

// aiHostIsOwnDeployment "是不是我们自己的域名"(与官方基址同尾)。
func aiHostIsOwnDeployment(host string) bool {
	tail := aiOfficialDomainTail()
	if host == "" || tail == "" || len(host) <= len(tail) {
		return false
	}
	return strings.HasSuffix(host, tail)
}

// aiAddressIsObsoleteOwnDeployment "这是一个**已下线的自家部署地址**吗":
// 自家域名 且 不是当前官方地址。用户自己的第三方服务商(api.deepseek.com 等)
// 不落在自家域名尾上 ⇒ 不受影响,所以"额度用尽后自己配一个 API"的逃生口完好。
func aiAddressIsObsoleteOwnDeployment(rawURL, currentOfficialURL string) bool {
	host := aiHostOfURL(rawURL)
	if !aiHostIsOwnDeployment(host) {
		return false
	}
	cur := aiHostOfURL(currentOfficialURL)
	return cur == "" || host != cur
}
