package coreyun

import (
	"math"
	"strings"
	"unicode"
)

// 「官方 AI 通道」的纯判定函数(桌面端 core/CCGSLAiAccount.h:121-190 的 Go 形态)。
//
// 这些函数是 AI 批次(下一个 worker)的**消费面**:它们不碰网络、不读盘、只看入参,
// 因此可以被逐条低成本测完(桌面端把同样的判据写成 header 里的 inline 纯函数,
// 为的就是在没构建机的机器上也能单编单跑)。
//
// 2026-09-24 补齐:服务端在 2026-09-23 的 5d15c85 里把响应从 9 键扩到 **14 键**
// (`ccgsl-account-web/server/utils/ai/credential.ts:86-118` 的 `AiCredentialPayload`
// 才是真相;`credential.post.ts:8-10` 的注释漏写了 `pool`/`blocked`)。
// 扩展的 5 个键是 `state` / `pool` / `blocked` / `notice` / `noticeText`,其中
// `blocked` 是服务端自己写明的「唯一分支字段」:`TRUE when the client must not send an
// AI call at all.`(`credential.ts:112-113`)。本文件把它的判据与文案钉在这里。因为
// 桌面端与我们的旧客户端都只认 9 键,所以这些键目前只有本客户端在读。

// AiLoginNeed 是「官方通道要不要引导用户去登录」的**唯一判据**结果。
//
// 需求原话:「登录页面在 AI 开服页也可以弹窗提示登录,不用去云存档(且一次登录,
// 云存档/AI 公用)」+「用户可以不登陆 CCGSL 通行证即可享受 ai」。第二条把本枚举从
// **3 态改成 4 态**:未登录不再等于"被挡住",公共池凭据就绪时它是个**工作状态**。
type AiLoginNeed int

const (
	// AiLoginNone 没有什么要引导的:走自有服务商,或**账号**凭据已就绪(含**额度用尽** ——
	// 额度用尽是另一个独立状态,判据是 AiQuotaExhausted,而它要求 virtualKey 非空
	// ⇒ 永远不会掉进登录引导里)。
	AiLoginNone AiLoginNeed = iota
	// AiLoginAnonymous 未登录但**公共池凭据已就绪**:这是一个**工作状态**(能用!),
	// 不该拦任何东西,只在界面上给一个"升级为账号额度"的**可选**入口。
	//
	// ⚠ 值 1 原本是 NotLoggedIn("挡住"的意思),现在被本状态取代:这一行就是
	// 「不登录即可享受 AI」在客户端判据里的落点(桌面 AiLoginNeed::Anonymous = 1 同序)。
	AiLoginAnonymous
	// AiLoginCredentialMissing **已登录**但账号凭据没取到(账号层不可达 / 服务退化 /
	// 首次下发失败):再登录一次解决不了它 ⇒ 给「重试获取」,**不是**登录。
	AiLoginCredentialMissing
	// AiLoginUpgrade 未登录**且**连公共池凭据都还没拿到:给登录入口 ——
	// 它同时是升级路径(池子凭据的获取由 EnsureOfficialAiCredentialNow 负责,
	// 界面**不把**这条说成"必须先登录")。
	AiLoginUpgrade
)

// AiLoginNeedOf 是四个状态的判定(纯函数;与桌面端 aiLoginNeedOf 的 16 种组合逐条一致)。
//
// accountCredentialReady / anonymousCredentialReady **必须分开传**:判据要能区分
// "账号凭据在(不必引导)"、"只有池子凭据(Anonymous,工作状态)"、"两份都没有(升级入口)"。
func AiLoginNeedOf(usingOfficialServer, accountCredentialReady, anonymousCredentialReady, passportLoggedIn bool) AiLoginNeed {
	if !usingOfficialServer {
		return AiLoginNone // 自有服务商:官方登录与它无关
	}
	if accountCredentialReady {
		return AiLoginNone // 账号凭据已就绪(额度是否用尽是另一条判据)
	}
	if passportLoggedIn {
		return AiLoginCredentialMissing // 已登录:要的是重取凭据,不是再登录一次
	}
	if anonymousCredentialReady {
		return AiLoginAnonymous
	}
	return AiLoginUpgrade
}

// AiLoginNeedIsWorkingState 报告"这个状态是不是**已经能用**"。
//
// 能用 ⇒ 发送路径**不许**拦、不许弹"需要登录"窗。None(自有服务商 / 账号凭据就绪)与
// Anonymous(公共池可用)都是能用的状态(桌面 aiLoginNeedIsWorkingState 同一行判据)。
func AiLoginNeedIsWorkingState(need AiLoginNeed) bool {
	return need == AiLoginNone || need == AiLoginAnonymous
}

// ---------------------------------------------------------------------------
// 免登录公共池:状态派生 + 用户可见文案(桌面 CCGSLAiAccount.h:160-590 的 Go 形态)
//
// 需求原话「未登陆的用户共用未登陆用户池额度(每天10元),且设置最高两个人同时使用,
// 别的要排队,登陆后即可不受限制」。"共用"这个词有两个直接后果,文案必须说出来:
//   ① 额度**可能被别人用掉** ⇒ 用尽时不许暗示"是你花的";
//   ② 上游干涸时**所有人都用不了**,登录也一样 ⇒ 不许把"去登录"说成能解决。
// ---------------------------------------------------------------------------

// AiAnonState 是"手上这份凭据在免登录通道上处于什么状态"的 6 态。
//
// **全部由机器码派生**(anonymous / state / pool / blocked / notice),不接受任何散文输入
// (noticeText 永不参与判定)。带 kAiAnon 前缀的文案常量与之一一对应。
type AiAnonState int

const (
	// AiAnonNotAnonymous 手上不是公共池凭据(账号凭据 / 自有服务商 / 还没有凭据),
	// 或者**根本没拿到响应**(网络不通 ⇒ 别假装知道服务端那侧的状态)。
	AiAnonNotAnonymous AiAnonState = iota
	// AiAnonReady 公共池可用(`pool:low` 也落在这一档 —— 契约:low 对匿名用户不产生
	// notice,**不许**为它编一条消息)。
	AiAnonReady
	// AiAnonPoolExhausted 今天的公共额度用完(**可能是别人用完的**)。
	AiAnonPoolExhausted
	// AiAnonPoolDegraded 上游干涸:所有人都用不了,与这个用户的用量无关。
	AiAnonPoolDegraded
	// AiAnonDisabled 免登录入口**没开**(`anon_disabled`;服务端 NUXT_AI_ANON_ENABLED
	// 默认 false ⇒ **生产上大概率就是这一种**):重试再多次也一样,话要这么说。
	AiAnonDisabled
	// AiAnonUnavailable 服务**暂时不可用**(`ai_unavailable` / `ai_secret_drift` /
	// `ai_key_revoked` / 未知 ≥400):过一会儿会好,话要这么说。
	AiAnonUnavailable
	// AiAnonThrottled 拿公共池凭据**太频繁**(`rate_limited`):等一会儿再来。
	AiAnonThrottled
)

// 公共池的用户可见文案(**全局唯一一份定义**;中文原文就是词条 key,
// 前端词典里 zh 用原文、en 用译文 —— 与 kAiQuotaExhaustedText 同一套办法)。
//
// 三条纪律:
//   - 每句全局只有一份定义,代码里不许再抄字符串;
//   - 额度条铁律「只画条、不显示任何数字」:提到 ¥10 的只有**升级引导**那一句
//     (登录后能领多少是产品事实),额度条与"用尽"句里**不出现任何金额**;
//   - 对没有账号的人**绝不**说「请自行配置api以继续使用Agent」(既不是事实,
//     也不是他最该做的一件事)。
const (
	// AiAnonPoolBarLabel 是公共池额度条的标签:必须说出"多人共享"与"最多 2 人同时用"。
	AiAnonPoolBarLabel = "公共体验额度(多人共享):所有人共用同一份额度,别人在用时会变少;" +
		"最多 2 人同时使用,其他人排队。"
	// AiAnonUpgradeButton 是**升级入口**的按钮文案(登录是升级,不是门)。
	AiAnonUpgradeButton = "登录后每天领 ¥10,且不限并发"

	// kAiAnonPoolExhaustedText 今天的公共额度用完(**说法里必须含"多人共享/可能被别人用完"**)。
	kAiAnonPoolExhaustedText = "今天的公共体验额度已用完(多人共享,可能被别人用完)。" +
		"登录 CCGSL 通行证后,每个账号每天有自己的额度,且不受并发限制;" +
		"公共额度每天 00:00 重置。"
	// kAiAnonPoolDegradedText 上游干涸:所有人都一样 ⇒ 不许把"去登录"说成能解决。
	kAiAnonPoolDegradedText = "官方 AI 服务当前额度不足,暂时无法使用(与您本人无关,所有人都一样)。" +
		"请稍后重试,或登录使用属于你自己的额度。"
	// kAiAnonUnavailableText 服务暂时不可用(过一会儿会好 —— 与"没开"必须分开)。
	kAiAnonUnavailableText = "官方 AI 服务暂时不可用(服务端暂时出了问题),请稍后重试;" +
		"也可以登录 CCGSL 通行证或改用自己配置的 OpenAI 兼容服务。"
	// kAiAnonThrottledText 拿凭据太频繁(等一会儿,不是"没开")。
	kAiAnonThrottledText = "获取免登录体验凭据太频繁了,请稍等一会儿再试。"
	// kAiAnonPreparingText 还没有任何失败码时的"正在获取"(断网/超时/服务端换了码 ⇒ 说
	// "正在获取",**不编状态**)。
	kAiAnonPreparingText = "正在获取官方 AI 服务的免登录体验凭据,请稍候再发送一次。"

	// AiAnonDisabledText 免登录入口**没开**时的完整说明。
	//
	// ⚠ 这一句同时被 aierrors.go 的 aiCredentialFailureText(anon_disabled 那一支)与
	// 状态面的 anon_state 文案复用 ⇒ 定义只留这一处。
	// 生产上这是**最常**遇到的一句(服务端 NUXT_AI_ANON_ENABLED 默认关闭),
	// 所以它必须:① 说清是"这个入口当前没开"(不是用户做错了什么,也不是服务挂了);
	// ② 给出**能立刻解决**的动作(登录);③ 保留自配 API 的逃生口。
	AiAnonDisabledText = "官方 AI 服务的免登录体验当前未开放,请登录 CCGSL 通行证后使用;" +
		"也可以在「设置 → AI 服务器助手」里填写自己的 OpenAI 兼容服务。"
)

// AiAnonFailureTextForState 把匿名通道的**失败态**翻成文案;没有失败文案时返回空串。
//
// 空串是"这话不存在",调用方不该把它当文案显示(绝不用 nil:那会逼出第二份判空)。
// Ready / NotAnonymous 都返回空串(它们不是失败态)。
func AiAnonFailureTextForState(state AiAnonState) string {
	switch state {
	case AiAnonPoolExhausted:
		return kAiAnonPoolExhaustedText
	case AiAnonPoolDegraded:
		return kAiAnonPoolDegradedText
	case AiAnonDisabled:
		return AiAnonDisabledText
	case AiAnonUnavailable:
		return kAiAnonUnavailableText
	case AiAnonThrottled:
		return kAiAnonThrottledText
	}
	return ""
}

// AiAnonPreparingText 是"还没有任何失败码"时的进度句(唯一一份定义)。
func AiAnonPreparingText() string { return kAiAnonPreparingText }

// AiTextIsAnonymousNotice 报告一段文本(可能是 agent 循环发来的失败文案)是不是
// **匿名通道的**文案。用途:失败弹窗据此走"不劝他自己配 API"的那一支 ——
// 匿名用户没有账号,那条建议对他不成立(桌面 aiTextIsAnonymousNotice 同形)。
func AiTextIsAnonymousNotice(text string) bool {
	switch text {
	case kAiAnonPoolExhaustedText, kAiAnonPoolDegradedText, AiAnonDisabledText,
		kAiAnonUnavailableText, kAiAnonThrottledText:
		return true
	}
	return false
}

// AiAnonStateForCredentialErrorCode 从"拉取凭据失败"的服务端机器码派生状态。
//
// HTTP 状态码**只用来区分"没拿到响应"**(0 ⇒ NotAnonymous:网络不通,别假装知道);
// 拿到了响应但机器码不认识 ⇒ **Unavailable**(服务端那一侧出了问题)——
// 既不许猜成"未开放",更不许猜成"你的额度用完了"(桌面同一条,`CCGSLAiAccount.h:180-203`)。
//
// ⚠ 与桌面端的**故意分歧**:`ai_key_revoked`(Linux 比桌面认识得更细,是不重试的
// "需要运营"状态)在这里也归 Unavailable 一类 —— 对**免登录**的调用方,运营侧要重新
// 发放与他无关,他能做的只有"稍后重试 / 登录";把 Linux 更细的 7 码处置留给**账号**
// 通道(aierrors.go 的 aiCredentialFailureText),这里不把它降级成"重试就有用"的假话。
func AiAnonStateForCredentialErrorCode(code string, httpStatus int) AiAnonState {
	switch code {
	case AiErrAnonDisabled:
		return AiAnonDisabled // 入口没开(服务端默认就是这个状态)
	case AiErrUnavailable, AiErrSecretDrift, AiErrUnauthorized, AiErrKeyRevoked, AiErrProvisionFailed:
		return AiAnonUnavailable
	case AiErrRateLimited:
		return AiAnonThrottled
	case AiCodeAnonPoolDegraded:
		return AiAnonPoolDegraded
	case AiCodeAnonPoolExhausted:
		return AiAnonPoolExhausted
	}
	if httpStatus == 0 {
		return AiAnonNotAnonymous // 没拿到响应:不是匿名通道的状态
	}
	if httpStatus >= 400 {
		return AiAnonUnavailable // 有响应但不认识 ⇒ 服务端那侧的问题
	}
	return AiAnonNotAnonymous
}

// aiAnonStateForCredentialErrorCode 是包内别名(与既有的小写调用风一致)。
func aiAnonStateForCredentialErrorCode(code string, httpStatus int) AiAnonState {
	return AiAnonStateForCredentialErrorCode(code, httpStatus)
}

// AiAnonStateOf 从**已落盘/刚拉到**的凭据派生匿名通道状态(纯函数、不抛异常)。
//
// 优先级(桌面 aiAnonStateOf 的注释把顺序的理由钉死了,**不许重排**):
//
//  1. 上游干涸(`pool==dry` / `state==service_degraded` / `notice==anon_pool_degraded`)
//     ⇒ PoolDegraded —— 干涸时"去登录"也解决不了,文案必须说得出这一点;
//  2. 当日用尽(`exhausted` / `state==exhausted` / `notice==anon_pool_exhausted` /
//     `granted>0 && remaining<=0`)⇒ PoolExhausted;
//  3. **只在这之后**才看 `blocked` ⇒ PoolDegraded;
//  4. 其余 ⇒ Ready(于是 `pool==low` 天然静默)。
//
// ★ 为什么 `blocked` 必须**排最后**(这是桌面 commit 9767235 修的 bug 类,Linux 侧必须
// 一并修掉):服务端 `blocked = state !== 'ready'`(`credential.ts:249`)⇒
// **"今天公共额度用完了"时 blocked 也是 true**(实测包络:blocked=true, state=exhausted,
// notice=anon_pool_exhausted)。把 blocked 与 state/pool/notice 并列在"干涸"那一支里,
// 就会把"额度用完"读成"上游干了":额度条换错文案(「所有人都一样,请稍后重试」——
// 而实际要等到明天 00:00),而且新对话的拦截判据(AiCredentialBlocksNewChat)不再触发,
// 把用户直接送去网关吃 402。
func AiAnonStateOf(a AiCredential) AiAnonState {
	// 手上不是池子凭据 ⇒ 匿名维度不适用。`Anonymous` 由**文件/请求路径**定死
	// (store.go 的 aiCredentialFile 与 client.go 的 aiCredentialModeFor),不信服务端载荷。
	if !a.Anonymous {
		return AiAnonNotAnonymous
	}
	if a.Pool == AiPoolDry || a.State == AiStateServiceDegraded || a.Notice == AiCodeAnonPoolDegraded {
		return AiAnonPoolDegraded
	}
	if a.Exhausted || a.State == AiStateExhausted || a.Notice == AiCodeAnonPoolExhausted ||
		(a.GrantedYuan > 0 && a.RemainingYuan <= 0) {
		return AiAnonPoolExhausted
	}
	// 服务端说"现在不能用"(`blocked`)但**没有给出任何已知理由**:保守地说"现在用不了"。
	// 这一支排在两个已知理由**之后**,所以永远不会再把它们遮掉。
	if a.Blocked {
		return AiAnonPoolDegraded
	}
	// ⚠ `pool == low` 落到这里 = **静默**(契约:low 对匿名用户不产生 notice)⇒ Ready。
	return AiAnonReady
}

// AiCredentialShowsExhausted 报告"这条额度条现在该画成用尽吗"。
//
// 匿名条与账号条**口径不同,必须分开问**:
//   - 匿名条:只认机器码/字段派生的 PoolExhausted,**不看** percentRemaining ——
//     契约里 remainingYuan 缺失时它会算成 0%,把"没有信息"画成"用完了"是把用户吓跑的
//     最快办法(公共池用尽是他最该被告知、也最不该被误报的一件事);
//   - 账号条:**保持原样**(服务端 exhausted,或旧 9 键部署下取整 0%),逐字节不动 ——
//     这条线上已有产品定稿。
func AiCredentialShowsExhausted(a AiCredential) bool {
	if strings.TrimSpace(a.VirtualKey) == "" {
		return false
	}
	if a.Anonymous {
		return AiAnonStateOf(a) == AiAnonPoolExhausted
	}
	if a.State != "" {
		return a.State == AiStateExhausted
	}
	// 旧 9 键部署:桌面端逐字口径(exhausted 或 percentRemaining <= 0)。
	return a.Exhausted || a.PercentRemaining <= 0
}

// AiCredentialBlocksNewChat 报告"换来的这份凭据该不该**拦住新对话**"。
//
// 两种模式各用各自的判据:**匿名 = 当日公共额度用尽**;**账号 = 自己的额度用尽**
// (AiQuotaExhausted)。**上游干涸(PoolDegraded / service_degraded)故意不拦**:
// 那是上游侧、可能随时恢复,拦了会让用户连"再试一次"都做不到,而它本来就有准确的
// 失败文案(网关那条 5xx 路径 / 服务端 notice 文案)。
//
// ★ 这一行**故意**改掉了 Linux 2026-09-24 复核的"任何 blocked 都硬拦"决定:
//
//	桌面侧的判据(`aiCredentialBlocksNewChat`)与本次移植的**同一状态机**必须一致,
//	否则面板会在上游干涸时拒绝一个本来能发出去的请求(而桌面端会发,并且拿到准确文案)。
//	保留的部分:masked-500 的有界重试(limits.go 的 3 次 / 90 s)仍然在那条路径上兜底。
//
// 旧 9 键部署(State 为空、Pool 为空、Blocked 为 false)不受影响:走的还是
// AiQuotaExhausted 的旧判据。证据不足(只剩 `blocked:true`、state/pool 都没说)时也仍然
// **拦住** —— 那时无法排除"上游干了"(桌面把这一档也拦下,Linux 的诚实文案见
// AiServiceUnavailableUnknownText)。
func AiCredentialBlocksNewChat(a AiCredential) bool {
	if strings.TrimSpace(a.VirtualKey) == "" {
		return false
	}
	if a.Anonymous {
		return AiAnonStateOf(a) == AiAnonPoolExhausted
	}
	// ① 有**明确证据**说"上游干了"(`state=service_degraded` / `pool=dry` / 池干那个 notice)
	//    ⇒ **不拦**:上游侧、可能随时恢复。
	// ② 但**额度用尽**也是"state != ready"的一种,必须先认出来 —— `state=exhausted`
	//    (服务端 14 键契约的 0 余额形态)与旧 9 键部署的"余额归零"都落在这里。
	//    这一条的顺序反了就会把"你的额度用完了"读成"上游干了"(文案错 + 新对话不拦)。
	// ③ 服务端说不能用(`blocked`)、但没有已知理由 ⇒ 保守拦住
	//    (不许把"不知道为什么不能用"当成"可以用";诚实文案见 AiServiceUnavailableUnknownText)。
	quotaExhausted := AiQuotaExhausted(a)
	if (a.State == AiStateServiceDegraded || a.Pool == AiPoolDry ||
		a.Notice == AiNoticeUpstreamPoolDry || a.Notice == AiNoticeUpstreamPoolLow) && !quotaExhausted {
		return false
	}
	if quotaExhausted {
		return true
	}
	return a.Blocked
}

// AiAnonStateName 是 aiAnonStateName 的导出别名:前端可分支的 6 态字符串
// (`not_anonymous | ready | pool_exhausted | pool_degraded | disabled | unavailable | throttled`)。
func AiAnonStateName(s AiAnonState) string { return aiAnonStateName(s) }

// AiCredentialModeName 是"生效凭据的模式"的导出别名:`account` | `anonymous`。
func AiCredentialModeName(anonymous bool) string { return aiCredentialModeName(anonymous) }

// aiAnonStateName 把状态折成前端可分支的字符串(与 aiGate.ts / 桌面词表同名同义)。
func aiAnonStateName(s AiAnonState) string {
	switch s {
	case AiAnonReady:
		return "ready"
	case AiAnonPoolExhausted:
		return "pool_exhausted"
	case AiAnonPoolDegraded:
		return "pool_degraded"
	case AiAnonDisabled:
		return "disabled"
	case AiAnonUnavailable:
		return "unavailable"
	case AiAnonThrottled:
		return "throttled"
	default:
		return "not_anonymous"
	}
}

// aiCredentialModeName 把"生效凭据的模式"折成前端可分支的字符串。
func aiCredentialModeName(anonymous bool) string {
	if anonymous {
		return "anonymous"
	}
	return "account"
}

// logSafeAnonState 与 logSafeState 同口径:只把**已知词表**里的值写进日志,
// 未知一律 "?"(本函数的输入是内部枚举,理论上永远在词表内 —— 这一层是防御性的)。
func logSafeAnonState(s AiAnonState) string {
	switch s {
	case AiAnonNotAnonymous, AiAnonReady, AiAnonPoolExhausted, AiAnonPoolDegraded,
		AiAnonDisabled, AiAnonUnavailable, AiAnonThrottled:
		return aiAnonStateName(s)
	}
	return "?"
}

// logSafeDay 只允许 `YYYY-MM-DD` 形状的服务端 day 进日志(其余一律 "?"/"-")。
//
// 理由与 logSafeState 相同:服务端下发的任意字符串绝不原样抄进日志(日志注入 +
// "顺手带出服务端原文"两个风险都从源头掐掉)。
func logSafeDay(v string) string {
	if v == "" {
		return "-"
	}
	if len(v) != 10 {
		return "?"
	}
	for i, r := range v {
		if i == 4 || i == 7 {
			if r != '-' {
				return "?"
			}
			continue
		}
		if r < '0' || r > '9' {
			return "?"
		}
	}
	return v
}

// ---------------------------------------------------------------------------
// 14 键 / 16 键契约的取值词表与归因(既有口径,原样保留)
// ---------------------------------------------------------------------------

// AiQuotaExhaustedForBar 是**兼容别名**:额度条口径请用 AiCredentialShowsExhausted。
//
// 保留它是因为状态面(StatusAI.Exhausted)历史上有过"条的口径",将来若前端直接读
// status.ai.exhausted 走条,语义不会因为改名而漂。
func AiQuotaExhaustedForBar(a AiCredential) bool { return AiCredentialShowsExhausted(a) }

// state 三态(`credential.ts:84`的 `AiAccountState`)。
const (
	AiStateReady           = "ready"
	AiStateExhausted       = "exhausted"
	AiStateServiceDegraded = "service_degraded"
)

// pool 四级(`pool.ts:34-42` 的 `PoolLevel`;`classifyPool` 在 `pool.ts:90-99`)。
const (
	AiPoolOK      = "ok"
	AiPoolLow     = "low"     // 预警:仍可用,但下一次可能就没了
	AiPoolDry     = "dry"     // 不可用 ⇒ blocked:true;但**用户的额度还在**,不是他的问题
	AiPoolUnknown = "unknown" // 探针失败;**故意**不等于 dry ⇒ 照常使用
)

// notice 机读码(`credential.ts:55-58`)。
const (
	AiNoticeTrialQuotaExhausted = "trial_quota_exhausted"
	AiNoticeUpstreamPoolLow     = "upstream_pool_low"
	AiNoticeUpstreamPoolDry     = "upstream_pool_dry"
)

// 服务端逐字文案(`credential.ts:42, 66-70`)。**只在服务端没给 noticeText 时**当兜底;
// 服务端给了就逐字用它的(见 AiNoticeTextFor)。
const (
	// AiTrialQuotaExhaustedText 产品定稿,含小写 `api`,不许改写标点。
	AiTrialQuotaExhaustedText = "您的试用额度用完，请自行配置api以继续使用Agent"
	// AiUpstreamPoolLowText 池子偏低(**仍然可用**)的预警句。
	AiUpstreamPoolLowText = "官方 AI 服务当前余额偏低，可能很快无法使用；您的试用额度仍然有效"
	// AiUpstreamPoolDryText 池子干涸:官方服务暂时没人能被服务,但**用户的试用额度仍然保留**。
	// ⚠ 这句里刻意没有"请自行配置 api" —— 用户的额度没花完,把他赶去配自己的 API 是错误引导。
	AiUpstreamPoolDryText = "官方 AI 服务当前额度不足，暂时无法使用；您的试用额度仍然保留"
	// AiServiceUnavailableUnknownText 是"**证据不足**"时的中性兜底(2026-09-24 独立复核 item 4)。
	//
	// 唯一会用到它的形态:`blocked:true` 在场,但 `state` / `pool` / `notice` / `noticeText`
	// 一个都没有(只可能来自把键剥掉的中间层;14 键服务端永远发满 state 与 pool)。
	// 此时能诚实说的只有"暂时不可用 + 稍后重试":
	//   · 不许说"您的试用额度用完,请自行配置api" —— 证据只有一个布尔值,用户的额度可能分文未动,
	//     把他赶去自配 API 正是上一轮修复消掉的错误归因;
	//   · 也不许改口说"池子干涸" —— 那同样是一种我们手里没有证据的断言(池干有它自己的
	//     state/pool/noticeText 三件证据,见 AiUpstreamPoolDryText)。
	AiServiceUnavailableUnknownText = "官方 AI 服务暂时不可用，请稍后重试。"
)

// 前端可分支的两个 code(与 ai 包的 NotConfiguredError.Code 同名同义)。
const (
	// AiCodeQuotaExhausted 用户的试用额度花完了(池子本身是好的)。
	AiCodeQuotaExhausted = "ai_quota_exhausted"
	// AiCodeServiceDegraded 官方上游池子暂时无法服务,**与用户额度无关**(不许说成额度用完)。
	AiCodeServiceDegraded = "ai_service_degraded"
)

// AiQuotaExhausted 是「额度用尽」的**唯一判据**(纯函数)。
//
//   - 未开通(没有凭据)**不是**用尽 ⇒ 引导去登录,而不是说"额度用完";
//   - **公共池凭据永远不是"这个用户的额度用尽"**:那条产品定稿文案
//     (「…请自行配置api以继续使用Agent」)对**没有账号**的人既不是事实(他没有试用额度),
//     也不是他做不到的事里最该做的一件 ⇒ 第一行就早退(桌面 aiQuotaExhausted 的
//     `if (a.anonymous) return false;` 同一行)。公共池的用尽由 AiAnonStateOf ==
//     AiAnonPoolExhausted 单独表达,文案另有五组(见下面的 kAiAnon* 常量);
//   - 服务端下发了 `state`(14 键契约)⇒ **state 是权威**:
//     `exhausted ≡ state == 'exhausted'`(`credential.ts:169`),而 `pool=="dry"` 时
//     服务端**故意**把 `exhausted` 置为 false 并把 state 写成 `service_degraded`
//     (理由写在 `credential.ts:77-83`:不能让进度条说用户花了没花的钱)⇒ 池干绝不能被
//     判成"额度用尽";
//   - 只有旧部署的 9 键响应(没有 `state`)才允许退回"服务端 exhausted / 金额归零"的旧判据;
//   - **绝不**用 percentRemaining(那是展示量:取整 0% ≠ 真的用尽)。
func AiQuotaExhausted(a AiCredential) bool {
	if a.VirtualKey == "" {
		return false
	}
	if a.Anonymous {
		return false // 公共池:额度不是"这个用户的"(见上)
	}
	if a.State != "" {
		return a.State == AiStateExhausted
	}
	// —— 以下为旧 9 键部署的兼容路径(state 未下发到就说明是老版本服务端)——
	if a.Exhausted {
		return true
	}
	return a.GrantedYuan > 0 && a.RemainingYuan <= 0
}

// AiCredentialBlocked 是"这条凭据到底该不该拦"的判据(纯函数)。
//
// 服务端原文(`credential.ts:112-113`):"TRUE when the client must not send an AI call
// at all. The single branch field." 它的定义就是 `blocked = (state != 'ready')`
// (`credential.ts:170`),所以这里把 `state` 当作 `blocked` 的**交叉校验**:中间层/旧代理
// 万一丢掉 `blocked` 这一个键,只要 `state` 在场,闸门也不许放空。
//
// 旧 9 键响应两个键都没有(State 为空串、Blocked 为 false)⇒ 恒 false:老部署行为不变,
// 额度用尽仍然由 AiQuotaExhausted 的旧兜底在 Ready() ②里拦。
func AiCredentialBlocked(a AiCredential) bool {
	if a.VirtualKey == "" {
		return false
	}
	if a.Blocked {
		return true
	}
	return a.State == AiStateServiceDegraded || a.State == AiStateExhausted
}

// AiCredentialGate 是"这条凭据允不允许发请求 + 拦下来说什么"的判定结果。
type AiCredentialGate struct {
	// Blocked=true ⇒ **一个 AI 字节都不许发**。
	Blocked bool
	// Code 供前端分支:AiCodeServiceDegraded / AiCodeQuotaExhausted;不拦时为空串。
	// 两者**必须分开**:池干不是用户的额度问题,处置方式完全不同(等运营 vs 自配 API)。
	Code string
	// Reason 是可直接展示的中文:服务端 noticeText **逐字优先**,没有才用本地兜底。
	Reason string
}

// aiBlockedAttribution 是"blocked:true 该归因给谁"的证据分档。
type aiBlockedAttribution int

const (
	// aiAttrQuota 证据指向**用户自己的试用额度**用尽。
	aiAttrQuota aiBlockedAttribution = iota
	// aiAttrService 证据指向**官方服务侧**(池子/服务退化):用户额度没花完。
	aiAttrService
	// aiAttrUnknown 证据不足(或只有互相矛盾的键):只许给中性文案,不许归因。
	aiAttrUnknown
)

// aiBlockedAttributionOf 从**证据**推归因(纯函数;顺序与前端 aiGateOf 的判据一致,
// `frontend/src/components/ai/aiGate.ts:90-102`)。
//
// 优先级 state > pool > notice(服务端自己的权威顺序:state 是 blocked 的推导来源,
// pool 是同一份派生里的健康等级,notice 是给客户端看的机读码):
//   - state == exhausted ⇒ ① 用户额度;state == service_degraded ⇒ ② 官方服务侧;
//   - state 没说话(exhausted/service_degraded 之外,含 state=ready 这种与 blocked 矛盾的值)
//     再看 pool:dry ⇒ ②(池子没人能被服务);ok/low/unknown ⇒ 解释不了 blocked,不算证据;
//   - 再看 notice:trial_quota_exhausted ⇒ ①;upstream_pool_dry/low ⇒ ②;
//   - 三个都没有(或都不说话)⇒ ③ **证据不足**。
//
// ⚠ 第三档就是"中间层把 state 与 pool 一起剥掉、只剩 blocked:true"的形态:
// 硬闸门照拦(行为不变),但归因必须是中性的(2026-09-24 独立复核 item 4)。
func aiBlockedAttributionOf(a AiCredential) aiBlockedAttribution {
	switch a.State {
	case AiStateExhausted:
		return aiAttrQuota
	case AiStateServiceDegraded:
		return aiAttrService
	}
	if a.Pool == AiPoolDry {
		return aiAttrService
	}
	switch strings.TrimSpace(a.Notice) {
	case AiNoticeTrialQuotaExhausted:
		return aiAttrQuota
	case AiNoticeUpstreamPoolDry, AiNoticeUpstreamPoolLow:
		return aiAttrService
	}
	return aiAttrUnknown
}

// AiCredentialGateOf 把 `blocked` 翻成"该说的话"(归因 + 文案)。
//
// ⚠ **2026-09-26 起它不再是"发不发请求"的判据**:闸门口径搬到了
// AiCredentialBlocksNewChat(上游干涸不拦、额度用尽才拦)。本函数保留下来,理由是它给出的是
// **归因**那一半 —— "blocked 但没有已知理由"这一档(中间层剥掉 state/pool 的形态)仍然要用它
// 产生那句中性文案,而且**账号通道的旧 9 键部署**同样走它。
//
// 为什么"证据不足"必须中性(而不是"发出去看看"):`pool=="dry"` 时网关读上游 402 后
// **掩码成 500 + code:null**(`deepseek-gateway/internal/api/proxy.go:296-300`、
// `httpx.go:146-155`),客户端据此只会得到"服务端内部错误"并被有界重试烧掉 3 次 / 90 秒,
// 真实原因永远看不到。
//
// 文案优先级不变:服务端 `noticeText` **逐字**优先(前端也用同一句),没有才用本地兜底;
// 兜底按**归因**取(见 aiBlockedAttributionOf):
//   - ① 用户额度用尽 ⇒ AiTrialQuotaExhaustedText(产品定稿那句,含"请自行配置api");
//   - ② 官方服务侧   ⇒ AiUpstreamPoolDryText(刻意不含自配引导:额度还在);
//   - ③ 证据不足     ⇒ AiServiceUnavailableUnknownText(中性,两种归因都不许替服务端下)。
func AiCredentialGateOf(a AiCredential) AiCredentialGate {
	if !AiCredentialBlocked(a) {
		return AiCredentialGate{}
	}
	attr := aiBlockedAttributionOf(a)
	code := AiCodeServiceDegraded
	if attr == aiAttrQuota {
		code = AiCodeQuotaExhausted
	}
	reason := AiNoticeTextFor(a)
	if reason == "" {
		switch attr {
		case aiAttrQuota:
			reason = AiTrialQuotaExhaustedText
		case aiAttrService:
			reason = AiUpstreamPoolDryText
		default:
			// 证据不足:只有 blocked:true(或 state=ready 这类矛盾载荷)⇒ 中性文案。
			reason = AiServiceUnavailableUnknownText
		}
	}
	return AiCredentialGate{Blocked: true, Code: code, Reason: reason}
}

// aiNoticeBlank 判断服务端下发的文案是不是"只有空白"。
//
// 除了 strings.TrimSpace 还显式吃掉 BOM(U+FEFF):前端 aiGate.ts:143-147 的 aiNoticeText
// 用的是 JS 的 `String.prototype.trim`,它连 BOM 一起 trim,而 Go 的 unicode.IsSpace
// **不含** U+FEFF ⇒ 不补这一条,两端对"这算不算有内容"就会答得不一样。
func aiNoticeBlank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }) == ""
}

// aiNoticeSentence 是服务端那句话的规范形态:去掉首尾的**偶然空白**(含 NBSP/全角空格/BOM),
// 句子内部的字符一个不动。
func aiNoticeSentence(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
}

// AiNoticeTextFor 返回这条凭据"该显示的那句话"(没有提示时给空串)。
//
// 优先级:服务端 `noticeText` **逐字** > 服务端 `notice` 机读码的本地兜底 > 按 state/pool 推。
// 本地兜底逐字抄自服务端(`credential.ts:66-70`),所以两条路径的文案是一样的 —— 差别只在
// "服务端改了措辞我们能立刻跟着显示"。
//
// ⚠ 判空必须用"去掉空白后还有没有内容"(aiNoticeBlank),不能只判 `!= ""`:
// 修复前全是空白(spaces/tabs/newlines/NBSP)的 noticeText 被当成"服务端给了话",
// 于是用户可见的闸门 Reason 与 provider.reason 变成一串空白,而前端自己 trim 后会兜底
// ⇒ 两端说法不一致(2026-09-24 独立复核 item 2)。空白一律当**缺席**,走下面的本地兜底。
func AiNoticeTextFor(a AiCredential) string {
	if !aiNoticeBlank(a.NoticeText) {
		// 只去首尾的偶然空白:服务端那句话(含全角标点、大小写)逐字保留。
		return aiNoticeSentence(a.NoticeText)
	}
	switch strings.TrimSpace(a.Notice) {
	case AiNoticeTrialQuotaExhausted:
		return AiTrialQuotaExhaustedText
	case AiNoticeUpstreamPoolLow:
		return AiUpstreamPoolLowText
	case AiNoticeUpstreamPoolDry:
		return AiUpstreamPoolDryText
	case AiCodeAnonPoolExhausted:
		return kAiAnonPoolExhaustedText
	case AiCodeAnonPoolDegraded:
		return kAiAnonPoolDegradedText
	}
	// 免登录公共池:**同状态同句**,复用匿名状态机(唯一的派生口)——
	// 只在这里另抄一份判据,两条路径迟早会漂(桌面 :455-517 的派生同样只有一份)。
	if a.Anonymous {
		return AiAnonFailureTextForState(AiAnonStateOf(a))
	}
	switch {
	case a.State == AiStateExhausted:
		return AiTrialQuotaExhaustedText
	case a.State == AiStateServiceDegraded || a.Pool == AiPoolDry:
		return AiUpstreamPoolDryText
	}
	return ""
}

// AiPercentRemaining 是"服务端没下发百分比"时的**本地兜底**口径。
//
// ⚠ 取整方向与**服务端**对齐(`credential.ts:132-139` 用 `Math.round(ratio*100)`,并把
// 结果 clamp 到 [0,100]),**不是**与 Windows 桌面端对齐(桌面 `CCGSLAiAccount.h:189`
// 是 `static_cast<int>` 截断)。这是一处**故意的三方分歧**:
//   - `percentRemaining` 是**服务端权威下发**的展示量,服务端怎么取整我们就怎么取整,
//     否则同一个余额在网页端和面板上会差 1%;
//   - 边界规则与服务端逐条一致:`granted <= 0 ⇒ 0`(不除零)、`remaining <= 0 ⇒ 0`、
//     `remaining >= granted ⇒ 100`(手工充值不许把进度条顶出 100)。
//
// 真实取数路径见 AiPercentRemainingFor(服务端给了**且落在域内**就用服务端那个数)。
func AiPercentRemaining(grantedYuan, remainingYuan float64) int {
	if !(grantedYuan > 0) {
		return 0 // 没有额度信息(含 NaN):0 —— 既不假装满格,也不除零
	}
	if !(remainingYuan > 0) {
		return 0 // 花完(含 NaN 与负数)
	}
	if remainingYuan >= grantedYuan {
		return 100
	}
	// math.Round 是"四舍五入、远离零"(JS `Math.round(0.5) == 1` 也是这个方向)。
	// 运算顺序**与服务端逐字一致**(先 ratio = remaining/granted,再 ratio*100):IEEE-754 下
	// 换顺序会在小数末位差一个 ulp,正好可能把 0.5 的边界推过/推不过取整阈值。
	ratio := remainingYuan / grantedYuan
	return int(math.Round(ratio * 100))
}

// AiPercentRemainingFor 是进度条**真正的取数口径**:服务端下发过 `percentRemaining`
// **且它在契约域 [0,100] 内**就用它(服务端权威,原样透出,不重算);否则当它没下发
// (旧 9 键部署,或越域值),本地按同口径兜底。
//
// ⚠ 越域值为什么必须丢掉(2026-09-24 独立复核 item 3):
//   - [0,100] 是**服务端自己的产出函数**保证的域(`credential.ts:132-139` 把结果 clamp 在
//     [0,100])⇒ 越域值(-20 / 150 / 999)不可能是服务端算出来的,只可能是坏服务端或
//     中间层改写过的数;把它当"权威值"透出,等于让后端替这条坏数据背书
//     (修复前形态:后端原样透出,前端自己夹 ⇒ 两端各说各话,日志里也是假数);
//   - 为什么是"当它没下发、退回本地兜底"而不是"夹到 0/100":夹到 100 会断言"额度还剩满格"
//     这个**同样不成立**的结论(999 夹成 100 = 告诉用户一分没花);而本地兜底用的是
//     **服务端自己那条公式**(Math.round(remaining/granted*100),112 个样本逐值一致)、
//     喂的是同一份载荷里的 granted/remaining ⇒ 是对服务端意图最忠实的重建;
//   - 金额也缺失时兜底给 0,与旧 9 键路径逐字一致(不假装满格);
//   - 不新增"原始越域值"字段:`/api/coreyun/status` 与 provider 载荷的键集合是前端契约,
//     多一个键没人读、还会被误当成可用值;越域这个事实由日志与响应里的 domain 内值即可诊断。
//
// 后置条件:本函数**永远**返回 [0,100](AiPercentRemaining 的四条分支天然如此,
// 这里再夹一次把不变量写死)。
func AiPercentRemainingFor(a AiCredential) int {
	if a.PercentFromServer && aiPercentFromServerUsable(a.PercentRemaining) {
		return a.PercentRemaining
	}
	return aiPercentClamp(AiPercentRemaining(a.GrantedYuan, a.RemainingYuan))
}

// aiPercentFromServerUsable 报告服务端下发的百分比是不是契约域 [0,100] 内的值。
func aiPercentFromServerUsable(p int) bool { return p >= 0 && p <= 100 }

// aiPercentClamp 把任何整数夹进契约域(只是把不变量显式写出来,正常路径用不到它)。
func aiPercentClamp(p int) int {
	if p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}

// aiPercentNormalized 是**入口**折算:服务端下发的百分比越域时,就地把它折成
// "没下发"形态(PercentFromServer=false + 本地同口径兜底填上)。
//
// 为什么要在入口折(而不是只在读取处夹):同一份凭据会被四处消费 —— 落盘缓存、
// `/api/coreyun/status`(service.go:Status)、provider 载荷(ai/official.go)、以及 api 层
// "刷新凭据"那条**直接读 acct.PercentRemaining** 的路由。入口折一次,下游到处都只可能
// 看到域内的值(2026-09-24 独立复核 item 3 的"不许把越域值灌进状态面")。
func aiPercentNormalized(a AiCredential) AiCredential {
	if a.PercentFromServer && !aiPercentFromServerUsable(a.PercentRemaining) {
		a.PercentFromServer = false
		a.PercentRemaining = AiPercentRemaining(a.GrantedYuan, a.RemainingYuan)
	}
	return a
}

// logSafeState / logSafePool 只把**已知词表**里的值写进日志(排障要看 state/pool),
// 未知值一律写成 "?"、缺席写成 "-":绝不把服务端下发的任意字符串抄进日志
// (日志注入与"顺手带出服务端原文"两个风险都从源头掐掉,与 coreyun 既有的
// "日志只写固定的粗信息"口径一致)。
func logSafeState(v string) string {
	switch v {
	case AiStateReady, AiStateExhausted, AiStateServiceDegraded:
		return v
	case "":
		return "-"
	}
	return "?"
}

func logSafePool(v string) string {
	switch v {
	case AiPoolOK, AiPoolLow, AiPoolDry, AiPoolUnknown:
		return v
	case "":
		return "-"
	}
	return "?"
}
