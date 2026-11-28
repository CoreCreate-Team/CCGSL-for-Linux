package coreyun

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// 本文件是 `POST /api/ai/credential` 的**错误词表 + 用户可见中文 + 429 冷却闸**的唯一实现。
//
// 权威来源(只读)与逐条出处:
//   - 错误体 `{"ok":false,"error":"<code>"}` —— `error` 是**字符串**(不是对象):
//     ccgsl-account-web/server/api/ai/credential.post.ts:64-88;
//   - 7 个 code 与它们的 HTTP 状态:server/utils/ai/errors.ts:24-32 与 :43-51;
//   - 429 的 `Retry-After` 头 + 体里 `retryAfterSeconds`:credential.post.ts:68-77;
//   - 每进程每分钟按 bearer 哈希分桶限流(默认 30/min):server/utils/ai/limits.ts:21-28。

// 服务端错误码词表(`errors.ts:24-43`,逐字)。四个 503 是**四种不同的处置路径**,
// 绝不许塌缩成同一句"服务端错误"(这正是修复前 503 全塌缩成 generic 的那个 bug)。
const (
	// AiErrUnauthorized 401:bearer 缺失/不被接受(在限流器**之前**判;免登录路径上
	// 无 bearer 已不再是 401 —— 那条路走的是公共池,见 AiErrAnonDisabled)。
	AiErrUnauthorized = "unauthorized"
	// AiErrUnavailable 503:AI 功能未配置/未开启,或身份面不可达 —— **瞬时**,可以重试。
	AiErrUnavailable = "ai_unavailable"
	// AiErrProvisionFailed 503:网关可达但拒绝建 Key —— **瞬时**,可以重试。
	AiErrProvisionFailed = "ai_provision_failed"
	// AiErrKeyRevoked 503:台账说已发放、网关没有这把 Key;服务端**拒绝再送一次 ¥10**,
	// 必须运营跑 scripts/ai-regrant.mjs ⇒ 重试无用。
	AiErrKeyRevoked = "ai_key_revoked"
	// AiErrSecretDrift 503:派生密钥变了,服务端默认拒绝重建 ⇒ 要人先决定,重试无用。
	AiErrSecretDrift = "ai_secret_drift"
	// AiErrRateLimited 429:限流器命中;带 Retry-After 与 retryAfterSeconds。
	AiErrRateLimited = "rate_limited"
	// AiErrAnonDisabled 503:免登录公共池**当前没开**(服务端 `NUXT_AI_ANON_ENABLED`
	// 默认 false ⇒ 生产上大概率就是它)。与 ai_unavailable **必须分开**:
	// 前者"重试再多次也一样,请登录",后者"过一会儿会好"(`errors.ts:22-31` 的 doc 同口径)。
	AiErrAnonDisabled = "anon_disabled"
	// AiErrServerError 500:其余自身故障(含 fail-closed 不一致)—— 瞬时,可以重试。
	AiErrServerError = "server_error"
)

// 公共池的 notice 机读码(200 包络里,不是错误体;`credential.ts:73-80`)。
// 与账号侧的 trial_quota_exhausted / upstream_pool_dry **是同一批状态的两套词**:
// 服务端对匿名调用方故意换词,因为它们要说的是"这份共享额度"而不是"你的试用额度"。
const (
	// AiCodeAnonPoolExhausted 今天的公共体验额度已用完(**可能是别人用掉的**)。
	AiCodeAnonPoolExhausted = "anon_pool_exhausted"
	// AiCodeAnonPoolDegraded 上游干涸:所有人都用不了,与这个用户的用量无关。
	AiCodeAnonPoolDegraded = "anon_pool_degraded"
)

// AiCredentialError 是凭据端点的一次失败:机器码 + 可直接展示的中文 + 等待秒数。
//
// 与 `errors.New(...)` 相比多两件事:前端可分支的 Code,和 429 才有的 RetryAfterSec
// (429 时**可以**重试,但必须先等这么久 —— 这条纪律就是修复前的缺失项)。
type AiCredentialError struct {
	// Status 是 HTTP 状态码;0 表示没拿到响应(网络层失败)。
	Status int
	// Code 是服务端下发的 7 个稳定 code 之一;服务端没给就是空串。
	Code string
	// RetryAfterSec 是**本机实际执行**的等待秒数(429 才有):它由
	// AiCredentialEnforcedWaitSec 折算过 —— 服务端没给/给负数/给垃圾值 ⇒ 60 秒,
	// 超过 aiCredentialCooldownCap ⇒ 300 秒。
	//
	// 本字段与冷却闸(noteAiCredentialRateLimit)、与用户可见的 Reason 报的是**同一个数**,
	// 所以"按本字段排期"不会等错(再折一次也幂等:60/300 这类已折算值过一遍不会变)。
	//
	// 服务端的**原始值**(429 的 `Retry-After` 头,头缺失时退回体里的 `retryAfterSeconds`)
	// **不进本字段**:它可能是 99999 这种本机根本不执行的数(修复前本字段就放着这个原始值,
	// 任何按它排期的调用方都会等到天荒地老)。需要原始值的场景请直接看响应层
	// `Response.RetryAfterSec`。
	RetryAfterSec int
	// Reason 是可直接展示的中文(不含任何服务端原文/秘密)。
	Reason string
}

func (e *AiCredentialError) Error() string { return e.Reason }

// Retryable 表示"过一会儿重发同一个请求是有意义的"。
//
// true:网络层失败 / 429(等 RetryAfterSec)/ ai_unavailable / ai_provision_failed /
// server_error —— 都是瞬时态。
// false:unauthorized(要重新登录)、ai_key_revoked(要运营重新发放)、ai_secret_drift
// (要人先决定)、**anon_disabled**(入口没开:重试再多次也一样,该给的是"登录"而不是
// "重试")—— 此时给用户一个「重试获取」按钮等于骗他点。
func (e *AiCredentialError) Retryable() bool {
	switch e.Code {
	case AiErrUnauthorized, AiErrKeyRevoked, AiErrSecretDrift, AiErrAnonDisabled:
		return false
	case AiErrUnavailable, AiErrProvisionFailed, AiErrServerError, AiErrRateLimited:
		return true
	}
	switch {
	case e.Status == 0:
		return true // 网络层
	case e.Status == 429:
		return true
	case e.Status >= 500:
		return true
	default:
		return false // 其余 4xx:重发解决不了
	}
}

// AiCredentialErrorOf 取出 *AiCredentialError(err)(errors.As 语义,允许被 %w 包一层)。
func AiCredentialErrorOf(err error) *AiCredentialError {
	var target *AiCredentialError
	if errors.As(err, &target) {
		return target
	}
	return nil
}

// aiCredentialFailureText 把一次失败翻成**逐码不同的**中文;第二个返回值表示"这个词认识"。
//
// 文案纪律:全部是本地字符串、可直接展示、不含服务端原文;每个 code 必须能区分开
// (尤其四个 503:功能没开 / 建 Key 失败 / Key 被撤 / 密钥漂移是四件事)。
func aiCredentialFailureText(status int, code string, waitSec int) (string, bool) {
	switch code {
	case AiErrUnauthorized:
		// ⚠ 这条是**账号**凭据入口的 401(免登录池那条路另有措辞,见 client.go 的
		// aiAnonCredentialFailure)⇒ 说的是"你那张通行证失效了",**不是**"AI 需要登录":
		// 尾句不许写成"再使用官方 AI 服务"(那会把登录说成官方 AI 的准入门槛;
		// 用户未登录也可以走免登录公共体验额度)。
		return "CCGSL 通行证登录状态已失效,请重新登录通行证后再试" + aiCodeSuffix(code), true
	case AiErrRateLimited:
		// 报**本机实际执行**的秒数,而不是服务端要求的原始值:修复前 Retry-After: 99999 时
		// 文案让用户等 99999 秒,而冷却只挡 300 秒(2026-09-24 独立复核 item 1)。
		return fmt.Sprintf("获取官方 AI 凭据过于频繁(已被服务端限流),请等待 %d 秒后再试。",
			AiCredentialEnforcedWaitSec(waitSec)) + aiCodeSuffix(code), true
	case AiErrUnavailable:
		return "官方 AI 服务当前未开通或账号服务临时不可达,请稍后重试;" +
			"期间也可以改用自己配置的 OpenAI 兼容服务(设置 → AI 服务器助手)。" + aiCodeSuffix(code), true
	case AiErrProvisionFailed:
		return "官方 AI 服务开通失败(服务端拒绝创建密钥),请稍后重试;若持续失败,请联系客服。" +
			aiCodeSuffix(code), true
	case AiErrKeyRevoked:
		return "你的官方 AI 凭据已被撤销(服务端已不再持有这把密钥),需要管理员重新发放后才能继续使用" +
			"官方 AI 服务,重复重试无法恢复;期间可以改用自己配置的 OpenAI 兼容服务。" + aiCodeSuffix(code), true
	case AiErrSecretDrift:
		return "官方 AI 服务的密钥派生配置已变更,出于安全考虑已暂停自动发放,请联系客服处理," +
			"重复重试无法恢复;期间可以改用自己配置的 OpenAI 兼容服务。" + aiCodeSuffix(code), true
	case AiErrAnonDisabled:
		// ⚠ 生产上**最常**遇到的一支(NUXT_AI_ANON_ENABLED 默认 false)。
		// 措辞三条纪律:① 说清是"免登录体验没开"(不是他做错了什么,也不是服务挂了);
		// ② 给出**能立刻解决**的动作(登录 ⇒ 用自己的额度),而不是"请稍后重试"
		// (重试再多次也一样);③ 仍保留自配 API 这条逃生口。
		return AiAnonDisabledText + aiCodeSuffix(code), true
	case AiErrServerError:
		return "官方 AI 服务暂时故障(服务端内部错误),请稍后重试。" + aiCodeSuffix(code), true
	}
	if status == 401 {
		return "CCGSL 通行证登录状态已失效,请重新登录通行证后再试" + aiCodeSuffix(AiErrUnauthorized), true
	}
	return "", false
}

// aiCodeSuffix 把机器码附在文案尾部。带码是为了让客服/日志和用户截图能对上,
// 与仓内既有风格一致(` [invalid_grant]`、` [ratelimit_token]`)。
func aiCodeSuffix(code string) string {
	if code == "" {
		return ""
	}
	return " [" + code + "]"
}

// ---------------------------------------------------------------------------
// 429 冷却闸(客户端侧的"别再马上重试")
// ---------------------------------------------------------------------------

const (
	// aiCredentialCooldownFallback 服务端**没给** Retry-After/retryAfterSeconds 时的默认冷却。
	// 服务端限流窗口是 1 分钟(每分钟分桶),所以默认按一分钟挡。
	aiCredentialCooldownFallback = time.Minute
	// aiCredentialCooldownCap 服务端给得再离谱也不会把用户锁超过这个时长。
	// 它同时是**文案的上限**:报给用户的秒数不许超过本机真正会挡的时长(见
	// AiCredentialEnforcedWaitSec;修复前文案不截断,能报出 99999 秒)。
	aiCredentialCooldownCap = 5 * time.Minute
	// aiCredentialDefaultRetryAfterSec 无 Retry-After 时告诉用户等多久(与 fallback 同值)。
	aiCredentialDefaultRetryAfterSec = int(aiCredentialCooldownFallback / time.Second)
)

// AiCredentialEnforcedWaitSec 是"服务端要求的等待秒数"→"本机真正执行多少秒"的**唯一折算口**:
//
//	≤ 0(没给 / 负数 / 垃圾值) ⇒ aiCredentialDefaultRetryAfterSec(60 秒)
//	> aiCredentialCooldownCap   ⇒ aiCredentialCooldownCap(300 秒)
//
// 冷却闸(noteAiCredentialRateLimit)与用户可见文案(aiCredentialFailureText)**必须**走
// 同一个函数:修复前两处各算各的 —— 冷却截断在 300 秒,文案却照抄服务端的 99999,
// 用户被告知等 99999 秒而本机 300 秒后就放行(2026-09-24 独立复核 item 1)。
// 两处再分叉一次就会重现同一个"端到端说谎"的形态,所以折算逻辑只留这一份。
func AiCredentialEnforcedWaitSec(waitSec int) int {
	if waitSec <= 0 {
		return aiCredentialDefaultRetryAfterSec
	}
	if max := int(aiCredentialCooldownCap / time.Second); waitSec > max {
		return max
	}
	return waitSec
}

// aiCredentialCooldowns 是**进程级**冷却表:键是账号域基址。
//
// 为什么必须是进程级(而不是挂在 *Client 上):面板 api 层每次请求都会新建
// Service/Client(见 ai/official.go 的 credentialSource),冷却若放在 Client 里等于没有。
// 面板是单进程后端,进程级语义正好是"这个面板别再打这个账号域了"。
var aiCredentialCooldowns = struct {
	mu    sync.Mutex
	until map[string]time.Time
}{until: map[string]time.Time{}}

// aiCredentialCooldown 返回"还要等多久"与"是否正在冷却";冷却期内的调用**一个字节都不发**。
func (c *Client) aiCredentialCooldown() (time.Duration, bool) {
	key := strings.TrimSpace(c.ep.Account)
	aiCredentialCooldowns.mu.Lock()
	defer aiCredentialCooldowns.mu.Unlock()
	until, ok := aiCredentialCooldowns.until[key]
	if !ok {
		return 0, false
	}
	now := c.now()
	if !now.Before(until) {
		delete(aiCredentialCooldowns.until, key) // 冷却结束,自动解除
		return 0, false
	}
	return until.Sub(now), true
}

// noteAiCredentialRateLimit 记下"服务端要我们等到什么时候"(取更晚的那个)。
//
// 等多久**只**由 AiCredentialEnforcedWaitSec 折算:文案报的秒数也必须来自同一个函数,
// 否则就会出现"提示 99999 秒、实际 300 秒"这种两端不一致的说法。
func (c *Client) noteAiCredentialRateLimit(waitSec int) {
	wait := time.Duration(AiCredentialEnforcedWaitSec(waitSec)) * time.Second
	key := strings.TrimSpace(c.ep.Account)
	until := c.now().Add(wait)
	aiCredentialCooldowns.mu.Lock()
	if cur, ok := aiCredentialCooldowns.until[key]; !ok || until.After(cur) {
		aiCredentialCooldowns.until[key] = until
	}
	aiCredentialCooldowns.mu.Unlock()
}

// ResetAiCredentialCooldownForTest 清空进程级冷却表。**仅供自测**:
// 冷却表是跨 Client 的进程状态,测试之间必须能隔离(生产代码不调用)。
func ResetAiCredentialCooldownForTest() {
	aiCredentialCooldowns.mu.Lock()
	aiCredentialCooldowns.until = map[string]time.Time{}
	aiCredentialCooldowns.mu.Unlock()
}
