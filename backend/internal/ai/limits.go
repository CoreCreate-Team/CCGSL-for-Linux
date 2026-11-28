package ai

import "time"

// 本文件是**桌面端 Agent 循环的数值契约**(只读权威:Windows 桌面 ccgsl @ d77b7d1
// core/CCGSLLocalAgent.cpp:35-50 与 .h:170-171、core/CCGSLAiSession.cpp:373-375)。
// 每一条都逐字对应桌面端的 constexpr;注释里给出对面文件:行,便于对账。
//
// ⚠ 改这里的任何数字都等于改与桌面端的契约:桌面端换值时这里必须跟着换,
// 否则同一条分支在两个平台上表现不同(用户会认为"AI 有时卡 30 分钟、有时卡 3 分钟")。
const (
	// maxRounds 总模型轮数(工具轮 + 思考续写轮)。桌面 kMaxRounds = 60。
	// Linux 原值 24(maxToolIterations),本次对齐到 60。
	maxRounds = 60

	// exactRepeatForceAnswer 同一工具+同一参数执行 6 次 ⇒ 下一轮不再提供工具。
	exactRepeatForceAnswer = 6
	// repeatCallWarnThreshold 同一调用重复 5 次 ⇒ 注入一次"结果不会变"系统提示。
	repeatCallWarnThreshold = 5

	// toolResultTruncateBytes 工具结果回填给模型的字节上限;截断处追加字面后缀。
	toolResultTruncateBytes = 3072
	// toolResultTruncateSuffix 是桌面端逐字的后缀(utf8Truncate 之后拼接)。
	toolResultTruncateSuffix = "(截断)"

	// httpResponseCapBytes 单次响应读取上限(32 MiB)。
	httpResponseCapBytes = 32 << 20

	// maxContextChars 单轮请求 messages 的字符上限,超出按轮次裁最旧。
	maxContextChars = 64000
	// oldReasoningKeepChars 旧轮次思考只保留前缀(最新一轮保留全文)+ 这个后缀。
	oldReasoningKeepChars  = 400
	oldReasoningTrimSuffix = "(旧思考已截断)"

	// maxReasoningContinuations 连续「只输出思考」续写轮上限,超出强制直接回答。
	maxReasoningContinuations = 4
	// manyToolCalls 工具调用总数达到该值后附加强收尾提示。
	manyToolCalls = 12
	// maxIntentNudges / maxContentNudges 两类自动推进提示的次数上限。
	maxIntentNudges  = 3
	maxContentNudges = 2

	// httpConnectTimeoutSeconds / httpReceiveTimeoutSeconds 桌面端 WinHTTP 超时:
	// 解析/连接/发送 30 s,接收 max(30, 300) s。
	httpConnectTimeoutSeconds = 30
	httpReceiveTimeoutSeconds = 300

	// officialMaxTokens / customMaxTokens 两条通道的 max_tokens(桌面端都是 1024)。
	officialMaxTokens = 1024
	customMaxTokens   = 1024

	// agentWaitTickSec 等待期间的状态刷新间隔(桌面 core/CCGSLHttpDownload.h:43)。
	agentWaitTickSec = 5

	// backendUnavailableTries / backendUnavailableBudgetMs
	// "5xx 且错误体里没有机器码"(网关刻意掩码的 500 + code:null)这种**确定性**故障的
	// 有限重试预算:**首次 + 2 次重试 / 硬上限 90 秒**,与整段的 30 分钟预算**无关**
	// (桌面 core/CCGSLLocalAgent.h:170-171)。
	backendUnavailableTries          = 3
	backendUnavailableBudgetMs int64 = 90000

	// aiQueuedRetries / aiQueuedRetryWaitSec 是 **429 + concurrency_limit_exceeded**
	// (网关并发闸门:公共池 2 个席位占满,且已经替我们等过 proxy.queue_wait_ms)的排队预算
	// —— 首次 + 2 次重试、间隔**固定** 5 秒(桌面 core/CCGSLLocalAgent.h:222-223)。
	//
	// 为什么是这么小的数、而且必须是**固定**间隔:
	//   · 网关已经替我们真等过一轮(运维正在把 queue_wait_ms 抬到 30 秒)⇒ 客户端再叠一个
	//     大循环,用户看到的是"卡住很久 + 还是失败";
	//   · 429 包络里的 `Retry-After: 1` 是网关**写死的常量**
	//     (deepseek-gateway/internal/api/httpx.go:138-143,与真实队列窗口无关)
	//     ⇒ 照字面遵守就是每秒一次的请求风暴 ⇒ **忽略它**,用自己的固定间隔;
	//   · 排队是**临时**状态(别人那一次用完就放出席位)⇒ 2 次 × 5 秒是"给队列一个机会",
	//     不是"替网关排队"。
	aiQueuedRetries      = 2
	aiQueuedRetryWaitSec = 5

	// historyMaxMessages / historyOverflowDrop 会话历史上限与每次溢出的丢弃条数
	// (桌面 core/CCGSLAiSession.cpp:373-375:>40 时 erase(begin, begin+2),无摘要)。
	historyMaxMessages  = 40
	historyOverflowDrop = 2

	// firstUserPlaceholder 历史被裁空时补的占位用户消息(桌面 :636-643)。
	firstUserPlaceholder = "请开始。"
)

// 下面两个是**单测接缝**:桌面端是 constexpr,30 分钟的预算不可能在单测里等出来。
// 生产路径只读不改;测试在自己进程里临时调小、跑完还原(见 limits_test.go)。
var (
	// localAgentMaxDuration 单段请求的总时长安全网(桌面 kMaxDurationMs = 30 min)。
	localAgentMaxDuration = 30 * time.Minute

	// backendUnavailableBudget 掩码 500 的硬预算(桌面 90000 ms)。
	backendUnavailableBudget = time.Duration(backendUnavailableBudgetMs) * time.Millisecond

	// agentWaitTick 等待状态的刷新间隔(桌面 5 s)。
	agentWaitTick = agentWaitTickSec * time.Second

	// backoffBase 重试退避基数:桌面 sleepBackoff 是 5→10→20→30(封顶 30 s);
	// 掩码 500 的那条有界重试只用前两档(5→10)。
	backoffBase = 5 * time.Second

	// backoffCap 退避封顶(桌面 30 s)。
	backoffCap = 30 * time.Second

	// aiQueuedRetryWait 排队重试的间隔(桌面 kAiQueuedRetryBackoffSec = 5 s)。
	// ⚠ 与 backoffBase/backoffCap 是**不同**的东西:它**不翻倍**(不是指数退避:队短),
	// 也**不读** Retry-After(见上面 aiQueuedRetries 的三条理由)。
	aiQueuedRetryWait = aiQueuedRetryWaitSec * time.Second
)

// sleepQueuedRetry 睡一个**固定**的排队间隔(不翻倍、不看服务端的 Retry-After)。
// 单一实现:排队分支只许从这里睡,这样"忽略 Retry-After: 1"这件事只有一个出口。
func sleepQueuedRetry() {
	time.Sleep(aiQueuedRetryWait)
}

// sleepBackoff 是桌面端 sleepBackoff 的 Go 形态:睡 backoff 秒后翻倍,封顶 backoffCap。
// 返回下一次的退避值(退避值是值传递语义,与桌面端的 int& 等价)。
func sleepBackoff(backoff time.Duration) time.Duration {
	time.Sleep(backoff)
	next := backoff * 2
	if next > backoffCap {
		next = backoffCap
	}
	return next
}
