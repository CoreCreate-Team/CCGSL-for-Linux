package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

// 本文件是**HTTP 失败分类与用户可见文案**的唯一实现。
//
// 权威来源(只读):Windows 桌面 ccgsl @ d77b7d1 core/CCGSLLocalAgent.h:180-285。
// 变更来由(commit 64b03af,2026-09-23):旧实现把 `status >= 500` 一律当"瞬时抖动",
// 于是网关刻意掩码的 500(上游 401/402 ⇒ HTTP 500 + error.code:null + 128 字节 JSON)
// 会被重试到 30 分钟预算耗尽;而 `error.code` 是 JSON null 时取值又抛异常、catch 里把
// **整段原始 JSON** 当成了用户文案(redteam H4)。⇒ 两条硬规则:
//  1. 掩码 500(code:null)是**确定性**故障 ⇒ 有限重试(3 次 / 90 s)后停止整段循环;
//  2. 服务端原文**只进日志**,用户可见文案一律来自本地表。

// AiHttpFailure 是六态失败分类(桌面端 enum class AiHttpFailure,含 Ok)。
type AiHttpFailure int

const (
	// AiFailureOk 2xx。
	AiFailureOk AiHttpFailure = iota
	// AiFailureNetworkUnreachable 没拿到响应(连接失败/超时)⇒ 网络抖动,保留长期预算重试。
	AiFailureNetworkUnreachable
	// AiFailureBackendUnavailable 5xx 且错误体里**没有**可识别机器码 ⇒ 服务端自身后端不可用。
	AiFailureBackendUnavailable
	// AiFailureRetryableFail 5xx 且带可识别机器码(如上游限流)⇒ 保留长期预算重试。
	AiFailureRetryableFail
	// AiFailureQuotaExhausted 402 / error.code == insufficient_balance ⇒ **不重试**。
	AiFailureQuotaExhausted
	// AiFailureClientError 其余 4xx ⇒ 不重试,映射成本地化文案。
	AiFailureClientError
	// AiFailureQueued 429 且 error.code == "concurrency_limit_exceeded":网关的**并发闸门**
	// 拒绝了这次请求(公共池只有 2 个席位,占满了、且已经替我们等过 proxy.queue_wait_ms)。
	// 这是**进度状态**,不是"请求过于频繁":它有自己的重试预算(limits.go 的
	// aiQueuedRetries / aiQueuedRetryWait),走完预算仍排不进去才报排队文案。
	//
	// ⚠ 加在**末尾**是照桌面端的纪律做的(桌面 core/CCGSLLocalAgent.h:203-209 把
	// Queued 追加在 enum 末尾,"数值一旦变,任何按值比较/落盘的地方都会静默错位")。
	// 它**绝不能**被读成 AiFailureBackendUnavailable:后者有自己独立的 3 次 / 90 秒
	// 预算,而且会停掉整段循环(把"排队"说成"服务端后端不可用"是两重错误)。
	AiFailureQueued
)

func (k AiHttpFailure) String() string {
	switch k {
	case AiFailureOk:
		return "ok"
	case AiFailureNetworkUnreachable:
		return "network_unreachable"
	case AiFailureBackendUnavailable:
		return "backend_unavailable"
	case AiFailureRetryableFail:
		return "retryable_fail"
	case AiFailureQuotaExhausted:
		return "quota_exhausted"
	case AiFailureQueued:
		return "queued"
	default:
		return "client_error"
	}
}

// ---- 带分类的 HTTP 失败 ----

// httpFailureError 把"一次失败"的**分类依据**(状态码 + 原始体)与**用户可见文案**
// 一起带上去,让循环的重试预算能按 kind 分支,同时保证原文只进日志。
type httpFailureError struct {
	// Status 0 表示没拿到响应(连接失败/超时)。
	Status int
	Kind   AiHttpFailure
	// Body 是服务端原始响应体(**只允许进日志**)。
	Body []byte
	// Err 是已本地化、可直接展示的错误。
	Err error
}

func (e *httpFailureError) Error() string { return e.Err.Error() }
func (e *httpFailureError) Unwrap() error { return e.Err }

// asHTTPFailure 取出分类失败(用 errors.As,支持被包装的错误)。
func asHTTPFailure(err error, target **httpFailureError) bool {
	return errors.As(err, target)
}

// ---- 用户可见文案(桌面端逐字) ----

const (
	// kAiQuotaExhaustedText 是**产品定稿、逐字照写**、全局唯一一份的额度文案。
	// 桌面端在四处共用同一常量(失败文案 / 拦截新对话 / 额度条 / 失败弹窗)。
	// ⚠ 需求原话前半句「余额不足显示」是**触发条件**,不是要显示的文字 —— 把它并进
	// 文案是回归(桌面端 CCGSLLocalAgent.h 的「需求溯源」注释块把这条钉死了)。
	kAiQuotaExhaustedText = "您的试用额度用完，请自行配置api以继续使用Agent"

	// kAiBackendUnavailableText 服务端**自身后端不可用**(掩码 500)且重试预算用尽。
	// 与下面那句网络文案**必须分得开**:前者重试网络没有意义,后者才是"检查网络"。
	kAiBackendUnavailableText = "官方 AI 服务后端当前不可用(服务端内部错误),已停止自动重试;请稍后重试。"
	// kAiNetworkUnreachableText 预算耗尽且一次响应都没拿到(网络不可达/连接被中断)。
	kAiNetworkUnreachableText = "无法连接官方 AI 服务(网络不可达或连接被中断),请检查网络后重试。"

	// 重试中的进度文案(只进状态条,不进对话)。
	kAiBackendUnavailableRetryProgress = "官方 AI 服务后端暂时不可用,自动重试中…"
	kOfficialBusyRetryProgress         = "官方 AI 服务繁忙,自动重试中…"
	kSelfHostedNoResponseProgress      = "AI 服务无响应,自动重试中…"
	kModelLoadRetryProgress            = "官方 AI 服务暂时不可用,自动重试中…"

	// kAiObsoleteAddressText 自备通道命中了"已下线的自家部署地址"时的拒绝文案。
	//
	// ⚠ 这一句会**逐字**显示给用户(ProviderStatus 的 `reason` / 「测试连接」的错误),
	// 所以措辞必须与今天的现实一致:**官方通道不再需要登录**(免登录公共池),
	// 登录只是**升级**(拿自己的额度)。旧版那句"官方 AI 服务请登录 CCGSL 通行证后直接使用"
	// 把登录说成了准入门槛 —— 对已经能免登录使用的用户是误导(2026-09-26 修正)。
	// 保留下来的意思是"**无需填写地址**"(这才是本句要告诉用户的可执行动作)。
	kAiObsoleteAddressText = "「API 地址」里填的是已下线的官方旧地址,该地址已被拒绝使用。官方 AI 服务" +
		"无需填写地址、直接就能用(登录 CCGSL 通行证还能获得你账号自己的额度);要使用自己的服务商," +
		"请把地址改成服务商地址(例如 https://api.deepseek.com)。"

	// kAiQueuedText 是**排队中**(HTTP 429 + error.code == "concurrency_limit_exceeded")
	// 的用户可见文案 —— 桌面 core/CCGSLLocalAgent.h:93 **逐字**照写,一个字都不许改。
	//
	// 需求原话「…最多两个人同时使用,别的要排队…」:**排队不是失败**。网关的并发闸门
	// (公共池 2 个席位)会先按 proxy.queue_wait_ms 真等一轮,等不到才回 429 ⇒ 客户端看到
	// 429 时正确的说法是"正在排队",而不是「请求过于频繁(已被限流)」—— 后者会让一个只发了
	// 一次请求的用户以为自己在刷接口。
	//
	// ⚠ 429 包络里的 `Retry-After: 1` 是网关**写死的常量**
	// (deepseek-gateway/internal/api/httpx.go:138-143:它与真实队列窗口无关),
	// 照字面遵守就变成每秒一次的请求风暴 ⇒ **忽略它**,用自己的固定间隔
	// (limits.go 的 aiQueuedRetryWait;桌面同一条纪律:"Retry-After is a lie")。
	kAiQueuedText = "前方还有人在使用公共额度,正在排队,请稍候…"
)

// 官方通道的三段准入文案(桌面端 core/CCGSLAiSession.cpp:470-507 逐字)。
const (
	// kAiNeedUpgradeText 是"免登录体验当前不可用"时的**升级**引导。
	//
	// ⚠ 它**取代**了旧的那句「官方 AI 服务需要先登录 CCGSL 通行证:…」(kAiNeedLoginText):
	// 那句话把登录说成**准入门槛**,而免登录公共池已经回答了"能不能用"这个问题
	// (需求「用户可以不登陆 CCGSL 通行证即可享受 ai」)⇒ 现在登录只是**升级**
	// (拿到自己的额度、不受并发限制)。旧常量已删除:留着它会是一句话术的第二份定义,
	// 迟早有人再把它接回某条分支。
	//
	// 触发这一句的形态:官方通道 + **两份凭据都没有** + 未登录;常见原因是服务端把
	// 免登录开关关着(`NUXT_AI_ANON_ENABLED` 默认 false ⇒ 生产上大概率就是它)。
	kAiNeedUpgradeText = "官方 AI 服务的免登录体验当前不可用,请登录 CCGSL 通行证后使用" +
		"(登录后即可获得你账号自己的额度,且不受并发限制,详见「AI 开服」页);" +
		"也可以在设置 → AI 服务器助手填写自己的 OpenAI 兼容服务信息。"
	// kAiCredentialMissingText 已登录但凭据没取到 ⇒ 引导「重试获取」,不是再登录一次。
	kAiCredentialMissingText = "已登录 CCGSL 通行证,但官方 AI 凭据还没取到(账号服务可能暂时不可达)。" +
		"请在「AI 开服」页点「重试获取」再试一次;" +
		"也可以改为在设置 → AI 服务器助手填写自己的 OpenAI 兼容服务信息。"
	// kAiTermsRequiredText 条款未接受(桌面端是硬编码字面量,不是 i18n key)。
	kAiTermsRequiredText = "使用官方 AI 服务需先接受《CCGSL AI服务条款》。" +
		"请在 AI 开服页重新发送并点击「接受并继续」," +
		"或在设置 → AI 服务器助手中填写自己的 OpenAI 兼容服务信息。"

	// ---- 402 的进度与终态(桌面 CCGSLLocalAgent.cpp:730-990)----

	// kAiCredentialRefetchProgressText 是**账号**凭据 402 重取时的进度句。
	// 桌面端逐字:"正在重新获取官方 AI 凭据…"(那边是复用的既有词条,不另造一句)。
	kAiCredentialRefetchProgressText = "正在重新获取官方 AI 凭据…"
)

// aiQuotaRecovery 是"402 之后该做什么"的两态(桌面 AiQuotaRecovery 的 Go 形态)。
type aiQuotaRecovery int

const (
	// aiQuotaTerminal 不重试:按匿名/账号给各自的终态文案。
	aiQuotaTerminal aiQuotaRecovery = iota
	// aiQuotaRefetchAndRetry 重取凭据 + 原样再发一次(**恰好一次**)。
	aiQuotaRefetchAndRetry
)

// aiQuotaRecoveryFor 是**402 恢复判据**(纯函数;桌面 aiQuotaRecoveryFor)。
//
// 为什么要有这条判据:公共池的 Key 是**每天轮换**的 ⇒ 客户端手里那份昨天的 Key 今天第一次
// 请求会拿到 402 `insufficient_balance`。把 402 一律当**终态**("你的额度用完了"),
// "跨天"在用户眼里就变成了"额度用完了"(而那个文案对没有账号的人根本不成立)。
// 新语义:**官方通道 + 这次对话还没重取过 ⇒ 重取一次再发一次**;此外一律终态。
//
//   - 上限是**每次对话一次**(不是每轮一次):把"重取"放在轮次里会让一个长对话反复重取
//     (那是我方账号服务的请求风暴),而轮换一天只发生一次;
//   - 写成纯函数是为了能把"恰好一次、绝不循环"这件事**跑**出来(写在 if 里就只能靠读代码)。
func aiQuotaRecoveryFor(officialChannel, alreadyRefetched bool) aiQuotaRecovery {
	if !officialChannel {
		return aiQuotaTerminal // 自有服务商的 402 = 他自己的账号没钱,替他重试没意义
	}
	if alreadyRefetched {
		return aiQuotaTerminal
	}
	return aiQuotaRefetchAndRetry
}

// aiQuotaTerminalTextFor 是 402 走到终态时的文案(**唯一一份选择**;桌面
// aiQuotaTerminalTextFor 的 Go 形态):
//
//   - 有账号(账号凭据)⇒ 产品定稿那一句,**逐字节不变**(连前后缀都不加:这条路径今天
//     就是原样发这句中文,本轮不动它 —— 有测试逐字钉住它);
//   - 匿名(公共池凭据)⇒ 公共池那句(「今天的公共体验额度已用完(多人共享…)」),
//     **绝不**对没有账号的人说「请自行配置api以继续使用Agent」(R19)。
func aiQuotaTerminalTextFor(anonymousCredential bool) string {
	if anonymousCredential {
		return coreyun.AiAnonFailureTextForState(coreyun.AiAnonPoolExhausted)
	}
	return kAiQuotaExhaustedText
}

// aiQuotaTerminalTextAfterFailedRefetch 是"匿名 + 重取**失败**"时的终态文案。
//
// 关键纪律:**重取失败 ⇒ 我们没有任何证据说"今天的公共额度用完了"**(池子可能还有钱,
// 只是我们没换成今天那把 Key)。此时优先用服务端给的**暂时性**机器码派生的话
// (太频繁 / 服务暂时不可用 / 入口没开 / 网络不通);一个已知码都没有时,退回
// "正在获取凭据"那句进度话,**也不**断言池子空了(桌面 loop 的终态分支同一条:
// `if (anonNow && credentialRefetchFailed)` + `aiAnonFailureKeyForState`)。
func aiQuotaTerminalTextAfterFailedRefetch() string {
	if txt := coreyun.AiAnonFailureTextForState(coreyun.AiLastAnonFetchState()); txt != "" {
		return txt
	}
	return coreyun.AiAnonPreparingText()
}

// writeToolRefusalText 是"写操作没有同意"时回填给模型的**工具结果**(桌面端 :1047-1052)。
//
// 桌面端把它当普通 tool 消息回填,让模型改成输出 [CCGSL_OP] 操作卡;Linux 侧同时
// 直接把这次调用收进操作卡(用户点同意即是同意),两条路都不执行原调用。
func writeToolRefusalText(name string) string {
	return "该操作(" + name + ")是写操作,不能直接执行。请先输出 " +
		"[CCGSL_OP]…[/CCGSL_OP] 操作卡(含 title/summary/tools " +
		"完整参数)让用户点击同意,由软件代为执行;如需补充信息可先" +
		"调用只读工具查询。"
}

// ---- 机器码 / 原文提取 ----

// aiErrorCodeFromBody 取 `error.code`(**只认字符串**)。
//
// JSON null / 缺失 / error 不是对象 / 非字符串一律给空串 —— 旧实现正是被 null 触发的
// 类型异常推进了 catch,把整段 JSON 当成了用户文案。全函数不抛异常。
func aiErrorCodeFromBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var env struct {
		Error *struct {
			Code json.RawMessage `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil || env.Error == nil || len(env.Error.Code) == 0 {
		return ""
	}
	var code string
	if json.Unmarshal(env.Error.Code, &code) != nil {
		return "" // null / 数字 / 对象 ⇒ 服务端没给机器码
	}
	return strings.TrimSpace(code)
}

// aiBodySaysQuotaExhausted 体里是否**明确**带着"额度用完"。
// 机器码之外还扫裸文本:有些中间层会把 JSON 包络换成纯文本透传。
func aiBodySaysQuotaExhausted(body []byte) bool {
	if aiErrorCodeFromBody(body) == "insufficient_balance" {
		return true
	}
	return strings.Contains(string(body), "insufficient_balance")
}

// aiCodeConcurrencyLimitExceeded 是网关并发闸门的**机器码**(桌面
// core/CCGSLLocalAgent.h:213 kAiCodeConcurrencyLimitExceeded)。放这里而不是散在判断里:
// 它是服务端契约的一部分(`{"error":{…,"code":"concurrency_limit_exceeded"}}` +
// 写死的 `Retry-After: 1`)。
//
// ⚠ 它**不是** credential 端点(`/api/ai/credential`)的错误码 —— 那边 429 的码是
// `rate_limited`(coreyun/aierrors.go),两套词表不许混:前者说"公共池席位满了,你在排队",
// 后者说"你在刷凭据接口"。混起来会让排队去吃账号端点的进程级冷却闸。
const aiCodeConcurrencyLimitExceeded = "concurrency_limit_exceeded"

// aiQueuedError 是"排队预算用尽、始终没排进去"的终态错误。
//
// 刻意返回**不带分类**的普通错误:用户已经排到队尾了,没有任何"再重试一次"的语义;
// 更不许任何调用方(现在或将来)用 errors.As 把它读成 AiFailureBackendUnavailable
// —— 那条类有自己的 3 次 / 90 秒预算,而且会停掉整段循环。文案就是那一句本地常量。
func aiQueuedError() error {
	return errors.New(kAiQueuedText)
}

// classifyAIHTTPFailure 是**失败分类的唯一实现**(纯函数)。
// httpStatus == 0 表示"没拿到响应"。分支顺序与桌面端逐条一致:
// 额度判定在 2xx/5xx 分支**之前**(402 与 insufficient_balance 都是确定状态)。
func classifyAIHTTPFailure(httpStatus int, body []byte) AiHttpFailure {
	if httpStatus == 0 {
		return AiFailureNetworkUnreachable
	}
	if httpStatus == 402 {
		return AiFailureQuotaExhausted
	}
	if aiBodySaysQuotaExhausted(body) {
		return AiFailureQuotaExhausted
	}
	if httpStatus >= 200 && httpStatus < 300 {
		return AiFailureOk
	}
	if httpStatus >= 500 {
		// 关键分支:掩码 500(code:null)必须落到 BackendUnavailable ——
		// 它**不是**可以重试到 30 分钟的抖动。
		if aiErrorCodeFromBody(body) == "" {
			return AiFailureBackendUnavailable
		}
		return AiFailureRetryableFail
	}
	// ★ 429 **先看机器码**(必须在下面的 4xx 兜底之前):同一个状态码下的两种东西天差地别
	//   —— 带 concurrency_limit_exceeded 的是"公共池席位满了,你在排队"(进度状态),
	//   其余 429(裸 HTML 错误页 / 别家的限流 / `rate_limit_exceeded`)仍旧是
	//   ClientError(失败,文案「请求过于频繁(已被限流)」)。缺了这条,排队会被渲染成
	//   「请求过于频繁」并把一次正常请求说成用户在刷接口(桌面 CCGSLLocalAgent.h:297-304 同一条)。
	if httpStatus == 429 && aiErrorCodeFromBody(body) == aiCodeConcurrencyLimitExceeded {
		return AiFailureQueued
	}
	return AiFailureClientError
}

// aiUserMessageKeyForAPICode 是机器码 → 本地化文案的映射表(桌面端 aiUserMessageKeyForApiCode)。
// 返回值一律是可直接展示的中文;**绝不**返回服务端原文。
func aiUserMessageKeyForAPICode(code string) string {
	switch code {
	case "invalid_request_error", "invalid_request":
		return "AI 请求被服务端拒绝(请求参数不被接受),请重试或换一种问法。"
	// ★ 排队(公共池席位满了)是**进度状态**,不是"请求过于频繁"。它与
	// rate_limit_exceeded 是**两个**机器码,不靠分支顺序区分(桌面端同一条注释):
	// 网关并发闸门给的就是 concurrency_limit_exceeded。
	case aiCodeConcurrencyLimitExceeded:
		return kAiQueuedText
	case "rate_limit_exceeded", "rate_limit":
		return "AI 服务请求过于频繁(已被限流),请稍后重试。"
	case "authentication_error", "invalid_api_key":
		// ⚠ 这一句走的是**网关**的 401/403(官方通道与自备通道共用本表),所以**不许**说成
		// "请重新登录 CCGSL 通行证后重试"(旧版就是那句):免登录公共池的用户根本没有登录可
		// 重新登录,自备服务商的用户登录通行证也修不好他自己的 Key。两条通道各给各的可执行动作。
		return "AI 服务凭据无效(可能已过期或被撤销),请重试;官方 AI 服务可在「AI 开服」页点" +
			"「重试获取」重新领取凭据,自备服务商请到「设置 → AI 服务器助手」检查 API Key。"
	case "insufficient_balance":
		return kAiQuotaExhaustedText // 与 402 分支同一个常量(不另抄一份)
	case "model_not_found":
		return "AI 服务当前的模型不可用,请稍后重试。"
	default:
		return "AI 服务返回了无法识别的错误(详细原因已写入日志),请稍后重试。"
	}
}

// Only a bounded, sanitized machine code is useful for diagnosis. Provider
// messages may include request URLs, credentials or other echoed input.
func logServerDetail(where string, status int, code string, body []byte) {
	if code == "" {
		code = aiErrorCodeFromBody(body)
	}
	if code != "" && aiUserMessageKeyForAPICode(code) == aiUserMessageKeyForAPICode("") {
		code = "unknown"
	}
	log.Printf("ai: %s status=%d code=%q", where, status, code)
}

// describeHTTPError 把非 2xx 响应变成**可直接展示、且不含服务端原文**的错误。
//
// 文案优先级:
//  1. 机器码存在 ⇒ 走映射表(桌面端契约);
//  2. 机器码缺失 ⇒ 用本地的、按状态码给出的可执行指引(Linux 原有的可读文案,
//     仍然是本地字符串,不含服务端原文)。
func describeHTTPError(status int, body []byte, _ string, official bool) error {
	code := aiErrorCodeFromBody(body)
	logServerDetail("http error", status, code, body)

	switch classifyAIHTTPFailure(status, body) {
	case AiFailureQuotaExhausted:
		return errors.New(kAiQuotaExhaustedText)
	case AiFailureBackendUnavailable:
		if official {
			return errors.New(kAiBackendUnavailableText)
		}
		return fmt.Errorf("上游 AI 服务故障(HTTP %d):这是服务商侧的问题,请稍后重试;"+
			"若持续失败,请到「设置 → AI 服务器助手」点「测试连接」确认配置。", status)
	case AiFailureRetryableFail:
		if code != "" {
			return errors.New(aiUserMessageKeyForAPICode(code))
		}
		return fmt.Errorf("上游 AI 服务故障(HTTP %d):这是服务商侧的问题,请稍后重试。", status)
	}

	if code != "" {
		return errors.New(aiUserMessageKeyForAPICode(code))
	}
	switch {
	case status == 401 || status == 403:
		return fmt.Errorf("AI 服务鉴权失败(HTTP %d):API Key 无效、已过期或没有该模型的权限。"+
			"请到「设置 → AI 服务器助手」重新填写 API Key(注意首尾不要有多余空格),再点「测试连接」。", status)
	case status == 404:
		return fmt.Errorf("AI 接口地址或模型不存在(HTTP %d)。"+
			"请检查「设置 → AI 服务器助手」的 API 地址与模型名。", status)
	case status == 429:
		return fmt.Errorf("AI 服务请求过于频繁或已超额度(HTTP %d):请稍后重试,或到服务商控制台确认额度。", status)
	default:
		return fmt.Errorf("AI 服务返回错误(HTTP %d)。请稍后重试;若持续失败,请到「设置 → AI 服务器助手」点「测试连接」确认配置。", status)
	}
}

// describeTransportError 把传输层错误变成可读文案(不含服务端原文,本来也没有)。
func describeTransportError(err error, _ string, official bool) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return errors.New("无法解析 AI 服务地址，请检查网络和 API 地址。")
	}
	var nerr interface{ Timeout() bool }
	if errors.As(err, &nerr) && nerr.Timeout() {
		return errors.New("连接 AI 服务超时，请检查网络后重试。")
	}
	if official {
		return errors.New(kAiNetworkUnreachableText)
	}
	return errors.New("无法连接 AI 服务，请检查网络、代理和 API 地址。")
}
