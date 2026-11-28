package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcp"
)

// 本文件是 Agent 循环。桌面权威(只读):Windows ccgsl @ d77b7d1
// core/CCGSLLocalAgent.cpp:705-1162。数值契约见 limits.go,工具名/门禁见 naming.go,
// 失败分类与重试见 failure.go + 本文件的 askModelWithRetry。

// 运行期注入的各种提示语(桌面端逐字字面量)。
const (
	repeatWarnText = "系统提示:你已多次以相同参数调用工具,其结果不会变化,请不要重复该调用;" +
		"若还需要其他信息,可以换不同参数或调用其他工具;信息足够时请直接给出最终回答。"
	reasoningContinuationText = "请基于以上思考直接输出最终回答,不要再输出思考过程。"
	intentNudgeText           = "请继续:直接调用工具执行上述步骤,不要只做计划;全部完成后直接给出最终回答。"
	contentNudgeText          = "以上回答使用了训练记忆:请先调用 ccgsl.mc_search 实时查询相关内容" +
		"(MC百科/Modrinth/wiki 聚合),或先用 ccgsl.read_skill 加载对应技能,再重新回答;" +
		"实时查询结果优先于训练记忆。"
	resultDedupText = "(工具执行结果与上一轮完全相同:请不要重复该调用;" +
		"如需其他信息请更换参数或调用其他工具,信息已足够请直接给出最终回答。)"
	forcedAnswerTail   = "\n(该调用已重复多次;下一轮将不再提供工具,请直接给出最终回答。)"
	manyCallsTail      = "\n(已执行大量工具调用;请综合已有结果直接给出最终回答,不要再调用工具。)"
	executedTail       = "\n(工具已执行完毕;若信息已足够请直接给出最终回答,不要再重复调用工具。)"
	budgetFinalUserMsg = "对话轮次已达上限。请基于已有信息直接输出最终回答,不得再调用任何工具。"
	budgetExhaustedErr = "对话轮次已达上限(任务较复杂,已执行多轮工具调用),请简化问题或稍后重试。"
	modelNoContentErr  = "模型未返回内容"
	reasoningOnlyErr   = "模型持续输出思考过程但未给出正文,请稍后重试或更换模型。"
	noContentReply     = "AI 服务没有返回任何内容(上游响应为空)。请稍后重试;若持续出现," +
		"请到「设置 → AI 服务器助手」点「测试连接」确认 API 地址、模型与 Key 是否正确。"
	forcedNoTextReply = "(已停止工具调用,模型未给出正文)"
	// planFixText 是"方案块/操作卡格式错误"的**唯一一次**纠错提示(桌面 CCGSLAiSession.cpp:618-632)。
	planFixTextTpl = "你刚才输出的%s格式错误,客户端无法解析。请重新输出完整的 " +
		"[CCGSL_PLAN]…[/CCGSL_PLAN] 方案块(含 server_name/mc_version/loader)" +
		"或 [CCGSL_OP]…[/CCGSL_OP] 操作卡(含 title/summary/tools),JSON 必须合法。"
)

// 桌面端的三个 nudge 判据正则(逐字)。
var (
	intentToActRe     = regexp.MustCompile(`我来|让我|首先|接下来|马上|即将|需要先`)
	actionRequestRe   = regexp.MustCompile(`创建|安装|下载|启动|停止|配置|修改|删除|开服|查询|检查|列出|读取|备份|更新|部署|设置|帮我|执行`)
	contentQuestionRe = regexp.MustCompile(`模组|插件|整合包|百科|光影|材质|数据包|命令|红石|合成|附魔|村民|群系|版本更新|快照|方块|生物|玩法`)
)

// progress 事件的四种 kind(桌面端 LocalAgentProgress 的 kind 字面量)。
const (
	progressKindProgress = "progress"
	progressKindThinking = "thinking"
	progressKindTool     = "tool"
	progressKindDelta    = "delta"
)

// agentRun 是一轮自主执行的循环内状态(桌面端 runLocalAgentLoopInner 的局部变量)。
type agentRun struct {
	ep    providerConfig
	start time.Time

	callCount  map[string]int
	lastResult map[string]string
	totalCalls int

	repeatWarned           bool
	forcedAnswer           bool
	reasoningContinuations int
	intentNudges           int
	contentNudges          int
	anyExecuted            bool
	// replayHits 是本轮"重放已执行过的写操作"的次数上限(第二次就收尾)。
	replayHits int
	// planRetry 保证"方案块/操作卡格式错误"只纠错**一轮**。
	planRetry bool
}

// loop 是 Agent 循环主体。
//
// base 为 nil 表示新一轮(从 system + 会话历史开始);非 nil 表示**延续**上一轮
// ——用户同意某张操作卡/方案卡后,把 "assistant(tool_calls)" 与对应的
// "role":"tool" 结果消息接在后面继续对话(见 continuedContext)。
func (s *Session) loop(ctx context.Context, base []openaiMsg, run *runState) {
	msgs := s.loopStartMsgs(base)
	s.rememberRunMsgs(run, msgs)

	ep, perr := s.resolveProvider()
	if perr != nil {
		s.failRun(run, perr.Error())
		return
	}
	st := &agentRun{
		ep:         ep,
		start:      time.Now(),
		callCount:  map[string]int{},
		lastResult: map[string]string{},
	}
	// 402 的跨天恢复**整个对话只允许一次**(判据是纯函数 aiQuotaRecoveryFor):
	// 放在轮次里改成"每轮一次"会让一个长对话反复重取凭据 = 打我们自己账号服务的
	// 请求风暴,而 Key 轮换一天只发生一次。
	//
	// credentialRefetchFailed 记录"402 恢复里的那次重取**成没成**":它决定终态能不能说
	// "今天的公共额度用完了" —— 重取失败(太频繁 / 服务暂时不可用 / 网络)时我们
	// **没有证据**证明池子空了(桌面 CCGSLLocalAgent.cpp:730-733 的两个标志)。
	credentialsRefetched := false
	credentialRefetchFailed := false
	// d 里跨迭代累计的是"本轮写操作次数"与"同一调用的重试次数";
	// cardOps/batchResults/plan 只描述本次分发(每次 collectToolCalls 先清空)。
	d := &toolDispatch{callAttempts: map[string]int{}}

	for iter := 0; iter < maxRounds; iter++ {
		if ctx.Err() != nil {
			s.finishStopped(run)
			return
		}
		if !st.repeatWarned {
			for _, n := range st.callCount {
				if n >= repeatCallWarnThreshold {
					st.repeatWarned = true
					msgs = append(msgs, openaiMsg{Role: "user", Content: repeatWarnText})
					break
				}
			}
		}
		s.progress(progressKindProgress, "AI 思考中(服务器助手)…")

		// 预算兜底:接近总轮数上限或超总时长时(iter >= kMaxRounds-2),强制模型直接文本回答
		// (不提供工具,防止无限循环)。同一判定也用来决定 payload 里带不带 tools。
		overBudget := iter >= maxRounds-2 || time.Since(st.start) > localAgentMaxDuration
		offerTools := !st.forcedAnswer && !overBudget
		msgs = governContext(msgs)

		res, restart, err := s.askModelWithRetry(ctx, st, msgs, offerTools, run, &credentialsRefetched, &credentialRefetchFailed)
		if err != nil {
			if ctx.Err() != nil {
				s.finishStopped(run)
				return
			}
			s.failRun(run, err.Error())
			return
		}
		if restart {
			break // 长期预算耗尽:交给末尾的强制文本收尾轮
		}
		if res.Reasoning != "" {
			s.progress(progressKindThinking, res.Reasoning)
		}

		wantsTools := len(res.ToolCalls) > 0 &&
			(res.Finish == "tool_calls" || res.Finish == "stop" || res.Finish == "")
		if !wantsTools {
			nextMsgs, again := s.finishNoTools(run, st, res, msgs, offerTools)
			if again {
				msgs = nextMsgs
				continue
			}
			return
		}
		if !offerTools {
			// 强制回答模式下模型不该再有工具调用(无工具可调):有正文就交付,否则安全收尾。
			text := res.Content
			if strings.TrimSpace(text) == "" {
				text = forcedNoTextReply
			}
			s.appendAssistantFull(text, res.Reasoning)
			s.finishRun(run)
			return
		}

		// assistant 消息回填:content + **本轮全部** tool_calls(名字统一消毒成模型侧安全名)。
		asst := openaiMsg{Role: "assistant", Content: res.Content, ToolCalls: wireToolCalls(res.ToolCalls)}
		if res.Reasoning != "" {
			asst.ReasoningContent = res.Reasoning
		}
		if strings.TrimSpace(res.Content) != "" || res.Reasoning != "" {
			s.appendAssistantFull(res.Content, res.Reasoning)
		}

		s.collectToolCalls(ctx, run, st, d, res.ToolCalls)

		if d.plan != nil {
			s.emitPlanCard(run, d.plan)
			return
		}
		if len(d.cardOps) > 0 {
			next, more := s.handleCardOps(run, asst, d, msgs, &st.replayHits)
			if more {
				msgs = next
				continue
			}
			return
		}

		msgs = append(msgs, asst)
		msgs = append(msgs, d.batchResults...)
		s.publish(Event{Kind: "status", Text: "工具调用完成,继续思考…"})
	}

	// 总轮数/时长预算用尽:最后尝试**一轮强制文本回答**(无工具、流式)。
	msgs = governContext(msgs)
	msgs = append(msgs, openaiMsg{Role: "user", Content: budgetFinalUserMsg})
	res, _, err := s.askModelWithRetry(ctx, st, msgs, false, run, &credentialsRefetched, &credentialRefetchFailed)
	if err == nil && strings.TrimSpace(res.Content) != "" {
		s.appendAssistantFull(res.Content, res.Reasoning)
		s.finishRun(run)
		return
	}
	if err != nil && ctx.Err() != nil {
		s.finishStopped(run)
		return
	}
	s.failRun(run, budgetExhaustedErr)
}

func (s *Session) failRun(run *runState, text string) {
	s.appendAssistant("请求失败:" + text)
	s.finishRun(run)
}

// progress 发一条 Agent 进度。四类 kind 与桌面端**同名**(progress/thinking/tool/delta),
// 并同时保留 Linux 前端既有的三个事件名(status / reasoning_delta / reply_delta),
// 因此界面不需要任何改动。
//
// ⚠ 唯一一处**载荷**差异(已写入报告):桌面端的 "tool" 事件载荷是中文动作名
// (toolAction(name)),而 Linux 前端的角标模板是「调用 <text> 工具中…」,
// 所以这里的 "tool" 载荷保持**工具名**(与移植前一致);中文动作名走步骤标题
// (StepEvent.Title)与状态条(status)。等待/重试文案走 statusText 而不是 tool,
// 否则会渲染成「调用 官方 AI 服务繁忙,自动重试中… 工具中…」。
func (s *Session) progress(kind, text string) {
	if text == "" {
		return
	}
	switch kind {
	case progressKindProgress:
		s.publish(Event{Kind: progressKindProgress, Text: text})
		s.publish(Event{Kind: "status", Text: text})
	case progressKindThinking:
		s.publish(Event{Kind: progressKindThinking, Text: text})
		s.publish(Event{Kind: "reasoning_delta", Text: text})
	case progressKindDelta:
		s.publish(Event{Kind: progressKindDelta, Text: text})
		s.publish(Event{Kind: "reply_delta", Text: text})
	default: // progressKindTool:就是既有的工具角标事件
		s.publish(Event{Kind: progressKindTool, Text: text})
	}
}

// statusText 是"等待/重试"这一类状态文案的通道(前端状态条),与工具角标互不干扰。
func (s *Session) statusText(text string) {
	if text == "" {
		return
	}
	s.publish(Event{Kind: "status", Text: text})
}

func (s *Session) loopStartMsgs(base []openaiMsg) []openaiMsg {
	if base != nil {
		return base
	}
	msgs := []openaiMsg{{Role: "system", Content: s.buildSystemPrompt()}}
	msgs = append(msgs, histMsgs(s.histCopy())...)
	return msgs
}

// ---- 一次模型请求(含桌面端的两套重试预算) ----

// askModelWithRetry 调一次模型,内含桌面端的失败分类与两套独立预算:
//
//   - 掩码 500(error.code:null)⇒ BackendUnavailable ⇒ **有限**重试(3 次 / 90 s,
//     退避 5→10)后停止整段循环(确定性故障,不是网络抖动);
//   - 没拿到响应(网络)或带机器码的 5xx ⇒ 保留长期预算(30 min,退避 5→10→20→30);
//   - 402 / insufficient_balance ⇒ **重取一次凭据再原样发一次**(官方通道,**整个对话
//     至多一次**:见 aiQuotaRecoveryFor);这一次重试要是也失败,它的**分类重新走本阶梯**
//     (排队有自己的有界等待、掩码 500 走 3 次 / 90 秒、又一次 402 因为旗标已置位立刻终态),
//     而不是被直接当成"额度用完了";
//   - 其余错误 ⇒ 映射成本地化文案后结束;
//   - 官方通道的「模型加载中」瞬时态 ⇒ 保留长期预算重试。
//
// 返回 restart=true 表示"预算耗尽,应走末尾的强制文本收尾轮"。
//
// credentialsRefetched / credentialRefetchFailed 是**跨轮**状态(由 loop 持有并传进来):
// 前者钉死"恰好一次",后者让终态在"重取自己失败了"时不说出没有证据的话。
func (s *Session) askModelWithRetry(ctx context.Context, st *agentRun, msgs []openaiMsg,
	offerTools bool, run *runState,
	credentialsRefetched *bool, credentialRefetchFailed *bool) (modelResult, bool, error) {
	doOnce := func() (modelResult, error) {
		return s.withWaitTicker(ctx, st.ep.Official, func() (modelResult, error) {
			return s.chat(ctx, st.ep, offerTools, msgs, s.streamDeltas())
		})
	}

	first, err := doOnce()
	if err == nil {
		return first, false, nil
	}
	if ctx.Err() != nil {
		return modelResult{}, false, err
	}
	var hf *httpFailureError
	if !asHTTPFailure(err, &hf) {
		// 不是 HTTP 层失败(例如流式错误帧/本地错误):文案已本地化,直接结束。
		return modelResult{}, false, err
	}
	return s.dispatchHTTPFailure(ctx, st, msgs, offerTools, doOnce, hf,
		credentialsRefetched, credentialRefetchFailed)
}

// dispatchHTTPFailure 按**失败分类**分派(桌面 CCGSLLocalAgent.cpp:840-990 的同一条阶梯)。
//
// 为什么单独成函数(而不是留在 askModelWithRetry 的 switch 里):两条分支都要求
// "处理完手上的分类之后**接着走同一条阶梯**"——
//
//	① 429 排队那一条要在**同一次迭代**里重发若干次,重发之后如果状态变成了别的东西
//	   (402 / 掩码 500 / 网络),必须接着走下面的判定;
//	② 402 那一条在"重取凭据 + 原样重试"之后,那次重试的**分类**同样必须回到同一条阶梯
//	   (排队 429 吃它自己的有界重试、掩码 500 走 3 次 / 90 秒、又一次 402 立刻终态)。
//
// 桌面端的分支结束后正是落到同一个迭代的后续处理(它改的是 `sr`,然后继续往下判);
// 抽成"处理**一次**失败"的函数之后,这条"继续往下走"就是一次普通调用,而不必把整段阶梯抄第二遍。
//
// 递归深度**有界(≤ 3)**,不成环:只有 Queued 与 Quota 两条会调用它;Queued 传入的必定是
// **非** Queued 的分类;Quota 只在官方通道且"这次对话还没重取过"时才走到重试,重试之后
// 旗标已经置位 ⇒ 再进来必定是终态分支(绝不重取第二遍)。
//
// doOnce 是"再发一次同一个请求"的接缝(由 askModelWithRetry 提供;**不含**任何凭据重取;
// 它每次都读 `st.ep`,所以凭据一旦被 adoptFreshCredential 换掉,后续每一次重发都用新的)。
func (s *Session) dispatchHTTPFailure(ctx context.Context, st *agentRun, msgs []openaiMsg,
	offerTools bool, doOnce func() (modelResult, error), hf *httpFailureError,
	credentialsRefetched *bool, credentialRefetchFailed *bool) (modelResult, bool, error) {
	var out modelResult
	switch hf.Kind {
	case AiFailureQueued:
		// ---- 429 + concurrency_limit_exceeded:**排队中**(进度状态,不是失败)--------
		//
		// 需求「…最多两个人同时使用,别的要排队…」(桌面 CCGSLLocalAgent.cpp:870-901):
		// 网关的并发闸门会先按 proxy.queue_wait_ms 真等一轮,等不到才回 429 ⇒ 这里要说的
		// 是"在排队",**不是**「请求过于频繁(已被限流)」—— 后者会让一个只发了一次请求的
		// 用户以为自己在刷接口。
		//
		// ⚠ 本分支**不碰凭据**:重取凭据是 402 的事(排队不是"我们手里这把 Key 不对"),
		// 去重取只会白吃 coreyun 的**进程级** 429 冷却闸(aiCredentialCooldowns),
		// 把一个与凭据无关的队列状态污染成"账号端点被限流"。
		res, next, retryErr := s.drainQueuedRetries(ctx, doOnce, hf)
		if retryErr != nil {
			return out, false, retryErr
		}
		if next == nil {
			return res, false, nil
		}
		// 排到队了,但这一次是**别的**失败(402 / 掩码 500 / 网络不通…)⇒ 接着走同一条阶梯。
		return s.dispatchHTTPFailure(ctx, st, msgs, offerTools, doOnce, next,
			credentialsRefetched, credentialRefetchFailed)

	case AiFailureQuotaExhausted:
		// ---- 402:跨天轮换恢复(重取凭据一次 + 原样再发一次)------------------
		//
		// 公共池的 Key 每天轮换 ⇒ 手里那份昨天的 Key 今天第一次请求会拿到 402
		// insufficient_balance。旧实现把 402 当**终态**且从不重试,于是"跨天"在用户
		// 眼里就是"你的额度用完了"。判据是纯函数(aiQuotaRecoveryFor):
		// 官方通道 + 这次对话还没重取过 ⇒ 重取一次;其余一律终态。
		//
		// ★ `*credentialsRefetched = true` **先置位**:下面这条路径**绝不可能**走第二遍
		// (这是"恰好一次"的机制保证,不是靠读代码)。
		if credentialsRefetched != nil && credentialRefetchFailed != nil &&
			aiQuotaRecoveryFor(st.ep.Official, *credentialsRefetched) == aiQuotaRefetchAndRetry {
			*credentialsRefetched = true
			anonNow := s.credentialIsAnonymous()
			logServerDetail("quota exhausted -> refetch credential once", hf.Status, "", hf.Body)
			// 账号那条沿用**已有的**词条(不另造一句);匿名那条说要"正在获取免登录凭据"
			// ——对没有账号的人,"重新获取凭据"这句话不成立。
			if anonNow {
				s.statusText(coreyun.AiAnonPreparingText())
			} else {
				s.statusText(kAiCredentialRefetchProgressText)
			}
			fresh, refetchErr := s.refetchOfficialCredential()
			newKey := strings.TrimSpace(fresh.VirtualKey)
			*credentialRefetchFailed = refetchErr != nil || newKey == ""
			if !*credentialRefetchFailed {
				// ★ **把新凭据写回本轮的端点快照**(`st.ep`)—— 不是放进一个局部副本:
				// doOnce() 每一次都读 st.ep,所以这一次重试与**本对话后续每一轮**都用新凭据。
				// 桌面端的等价动作是把新 Key 写回它外层的 apiKey
				// (CCGSLLocalAgent.cpp:935 `apiKey = fresh.account.virtualKey;`),之后每一轮的
				// httpPostStream 都读那一个变量 ⇒ 修复前"只换局部副本"在长对话里等于没换:
				// 下一轮又带旧 Key 拿 402,而"每对话一次"的旗标已置位 ⇒ 直接说额度用完。
				// 载荷(msgs/offerTools)一个字节都不动 —— 重试的是**同一个 payload**。
				adoptFreshCredential(&st.ep, fresh)
				res, rerr := doOnce()
				if rerr == nil {
					return res, false, nil
				}
				var hf2 *httpFailureError
				if !asHTTPFailure(rerr, &hf2) {
					return out, false, rerr
				}
				// ★ 重试的失败**回到同一条阶梯**重新分派(桌面端 queued 分支结束后也是落到
				// 同一个迭代的后续统一处理):重试拿到「排队 429」就去吃它自己的有界重试、
				// 拿到「掩码 500」就走 3 次 / 90 秒、又拿到 402 则因为旗标已置位而立刻终态
				// (`aiQuotaRecoveryFor` 的 `alreadyRefetched` ⇒ Terminal,**绝不循环**)。
				// 修复前这里只是 `hf = hf2` 然后落到下面的终态分支 ⇒ 排队被说成额度用完、
				// 掩码 500 直接被当成额度问题。
				return s.dispatchHTTPFailure(ctx, st, msgs, offerTools, doOnce, hf2,
					credentialsRefetched, credentialRefetchFailed)
			}
			// 重取没成:一律终态(**不循环**)。
		}
		anonNow := s.credentialIsAnonymous()
		logServerDetail("quota exhausted (no retry)", hf.Status, "", hf.Body)
		text := aiQuotaTerminalTextFor(anonNow)
		if anonNow && credentialRefetchFailed != nil && *credentialRefetchFailed {
			// 重取本身失败 ⇒ 我们**没有证据**说"今天的公共额度用完了"
			// (池子可能还有钱,只是我们没换成今天那把 Key)⇒ 说服务端给的那句话。
			text = aiQuotaTerminalTextAfterFailedRefetch()
		}
		return out, false, fmt.Errorf("%s", text)

	case AiFailureBackendUnavailable:
		// 服务端**自身后端不可用**:3 次尝试 / 90 秒硬上限,与整段预算无关。
		budgetStart := time.Now()
		backoff := backoffBase
		cur := hf
		for attempt := 2; attempt <= backendUnavailableTries; attempt++ {
			if time.Since(budgetStart) >= backendUnavailableBudget {
				break
			}
			s.statusText(retryProgressText(st.ep.Official, true))
			backoff = sleepBackoff(backoff)
			res, rerr := doOnce()
			if rerr == nil {
				return res, false, nil
			}
			// 429 排队不参与"掩码 500"的 3 次 / 90 秒预算(它是**另一类**,不是确定性故障):
			// 先按排队的有界预算重发,再按拿到的分类继续(桌面端同样先结束 500 循环、
			// 再去排队分支)。
			var q *httpFailureError
			if asHTTPFailure(rerr, &q) && q.Kind == AiFailureQueued {
				rq, next, qerr := s.drainQueuedRetries(ctx, doOnce, q)
				if qerr != nil {
					return out, false, qerr
				}
				if next == nil {
					return rq, false, nil
				}
				cur = next // 排到队了却换了别的失败:按**这条**继续(下面的判定会 break 出去)
			}
			if !asHTTPFailure(rerr, &cur) || cur.Kind != AiFailureBackendUnavailable {
				break // 状态变了(例如变成 402):交给下面的统一处理
			}
		}
		if cur.Kind == AiFailureBackendUnavailable {
			logServerDetail("backend unavailable until bounded budget end", cur.Status, "", cur.Body)
			// **绝不**把原始 JSON 交给用户。
			return out, false, fmt.Errorf("%s", kAiBackendUnavailableText)
		}
		return out, false, cur.Err

	case AiFailureNetworkUnreachable:
		// 没拿到响应:维持长期预算重试;整段预算耗尽且**一次响应都没拿到** ⇒ 网络文案。
		backoff := backoffBase
		for time.Since(st.start) < localAgentMaxDuration {
			if ctx.Err() != nil {
				return out, false, ctx.Err()
			}
			s.statusText(retryProgressText(st.ep.Official, false))
			backoff = sleepBackoff(backoff)
			res, rerr := doOnce()
			if rerr == nil {
				return res, false, nil
			}
			var nxt *httpFailureError
			if !asHTTPFailure(rerr, &nxt) {
				return out, false, rerr
			}
			// 429 排队是**独立的一类**,不参与本循环的"抖动 / 长期预算"判定:网关回了
			// 并发闸门的 429 就说明连接已经通了(桌面端在这两个循环里遇到 <500 的响应也
			// 会**结束**循环、落到同一条排队分支)。先按排队的**有界**预算重发;重发成功就
			// 交付,仍在排队就如实说"正在排队",排到队却换了别的失败 ⇒ nxt 换成那一条,
			// 交给下面的判定(402 / 掩码 500 各自走各自那条)。
			if nxt.Kind == AiFailureQueued {
				res, q, qerr := s.drainQueuedRetries(ctx, doOnce, nxt)
				if qerr != nil {
					return out, false, qerr
				}
				if q == nil {
					return res, false, nil
				}
				nxt = q
			}
			switch nxt.Kind {
			case AiFailureNetworkUnreachable, AiFailureRetryableFail:
				continue // 仍是抖动:继续吃长期预算
			case AiFailureQuotaExhausted:
				return out, false, fmt.Errorf("%s", aiQuotaTerminalTextFor(s.credentialIsAnonymous()))
			case AiFailureBackendUnavailable:
				return out, false, fmt.Errorf("%s", kAiBackendUnavailableText)
			default:
				return out, false, nxt.Err
			}
		}
		logServerDetail("network unreachable until budget end", 0, "", nil)
		return out, false, fmt.Errorf("%s", kAiNetworkUnreachableText)

	case AiFailureRetryableFail:
		// 带机器码的 5xx:长期预算内重试,耗尽后交给末尾强制文本轮。
		backoff := backoffBase
		for time.Since(st.start) < localAgentMaxDuration {
			if ctx.Err() != nil {
				return out, false, ctx.Err()
			}
			s.statusText(retryProgressText(st.ep.Official, false))
			backoff = sleepBackoff(backoff)
			res, rerr := doOnce()
			if rerr == nil {
				return res, false, nil
			}
			var nxt *httpFailureError
			if !asHTTPFailure(rerr, &nxt) {
				return out, false, rerr
			}
			// 429 排队是**独立的一类**,不参与本循环的"抖动 / 长期预算"判定:网关回了
			// 并发闸门的 429 就说明连接已经通了(桌面端在这两个循环里遇到 <500 的响应也
			// 会**结束**循环、落到同一条排队分支)。先按排队的**有界**预算重发;重发成功就
			// 交付,仍在排队就如实说"正在排队",排到队却换了别的失败 ⇒ nxt 换成那一条,
			// 交给下面的判定(402 / 掩码 500 各自走各自那条)。
			if nxt.Kind == AiFailureQueued {
				res, q, qerr := s.drainQueuedRetries(ctx, doOnce, nxt)
				if qerr != nil {
					return out, false, qerr
				}
				if q == nil {
					return res, false, nil
				}
				nxt = q
			}
			switch nxt.Kind {
			case AiFailureNetworkUnreachable, AiFailureRetryableFail:
				continue // 仍是抖动:继续吃长期预算
			case AiFailureQuotaExhausted:
				return out, false, fmt.Errorf("%s", aiQuotaTerminalTextFor(s.credentialIsAnonymous()))
			case AiFailureBackendUnavailable:
				return out, false, fmt.Errorf("%s", kAiBackendUnavailableText)
			default:
				return out, false, nxt.Err
			}
		}
		return out, true, nil

	default: // ClientError(4xx)以及任何带机器码的确定性失败
		// 官方通道的「模型加载失败/加载中」是瞬时态(模型切换、内存紧张):
		// **不退场**,持续重试直到总时长预算耗尽。额度相关失败已在上面被单独拦住。
		detail := string(hf.Body)
		if !modelLoadTransient(st.ep.Official, detail) {
			return out, false, hf.Err
		}
		backoff := backoffBase
		cur := hf
		for time.Since(st.start) < localAgentMaxDuration {
			if ctx.Err() != nil {
				return out, false, ctx.Err()
			}
			s.statusText(kModelLoadRetryProgress)
			backoff = sleepBackoff(backoff)
			res, rerr := doOnce()
			if rerr == nil {
				return res, false, nil
			}
			var nxt *httpFailureError
			if !asHTTPFailure(rerr, &nxt) {
				return out, false, rerr
			}
			// 排队(公共池席位满了)是**独立的一类**,既不是"模型加载中"也不是抖动:
			// 先按排队的**有界**预算重发,再按拿到的分类继续。
			if nxt.Kind == AiFailureQueued {
				rq, q, qerr := s.drainQueuedRetries(ctx, doOnce, nxt)
				if qerr != nil {
					return out, false, qerr
				}
				if q == nil {
					return rq, false, nil
				}
				nxt = q
			}
			if nxt.Kind == AiFailureQuotaExhausted {
				return out, false, fmt.Errorf("%s", aiQuotaTerminalTextFor(s.credentialIsAnonymous()))
			}
			cur = nxt
			if !modelLoadTransient(st.ep.Official, string(cur.Body)) {
				return out, false, cur.Err
			}
		}
		return out, true, nil
	}
}

// drainQueuedRetries 是"429 + concurrency_limit_exceeded(网关并发闸门拒绝)"的**唯一**实现:
// 按**固定**间隔重发最多 aiQueuedRetries 次,直到这一次请求不再被判成 Queued。
//
// 为什么必须有上限,而且是这么小的数(桌面 core/CCGSLLocalAgent.h:215-223 的三条理由):
//
//	· 网关已经替我们等过 proxy.queue_wait_ms ⇒ 客户端再叠一个大循环,用户看到的是
//	  "卡住很久 + 还是失败";
//	· 429 包络里的 `Retry-After: 1` 是网关写死的常量(deepseek-gateway/internal/api/httpx.go:138-143),
//	  与真实队列窗口无关 ⇒ **忽略它**(照字面遵守 = 每秒一次的请求风暴),用自己的固定间隔;
//	· 排队是**临时**状态(别人那一次用完就放出席位)⇒ 2 次 × 5 秒是"给队列一个机会",
//	  不是"替网关排队"。
//
// 返回三选一(调用方按它继续,本函数不替调用方决定业务分支):
//   - (res, nil, nil)        ⇒ 排进去了,且这一次成功;
//   - (zero, next, nil)      ⇒ 排进去了,但这一次是**别的**失败(402 / 掩码 500 / 网络不通…):
//     调用方按 next 走它自己那条阶梯 —— 桌面端 queued 分支结束后也是落到后续统一处理;
//   - (zero, nil, err)       ⇒ 没有别的结局:要么"预算用尽仍在排队"(err 就是那一句排队文案),
//     要么这次重发连分类都做不到(ctx 取消 / 流式错误),原文照抛。
//
// ⚠ 本函数**不碰凭据**(不重取、不清冷却):重取凭据是 402 的事 —— 排队不是"我们手里
// 这把 Key 不对",去重取只会白吃 coreyun 的**进程级** 429 冷却闸(aiCredentialCooldowns),
// 把"公共池席位满了"污染成"账号端点被限流",还会顺带延后真正需要重取的 402 恢复。
func (s *Session) drainQueuedRetries(ctx context.Context, doOnce func() (modelResult, error),
	first *httpFailureError) (modelResult, *httpFailureError, error) {
	cur := first
	for attempt := 1; attempt <= aiQueuedRetries; attempt++ {
		if ctx.Err() != nil {
			return modelResult{}, nil, ctx.Err()
		}
		// 进度:让用户看见"在排队",而不是一个静默挂住的请求(桌面端在这里发
		// onProgress("tool", kAiQueuedText))。
		// ⚠ 平台差异:桌面端的 "tool" 进度是**角落角标**,载荷直接显示;Linux 的 "tool"
		// 载荷会被前端渲染成「调用 X 工具中…」,所以等待类文案一律走 status 通道
		// (与 retryProgressText / withWaitTicker 同一条渠道,见本文件 progress() 的说明)。
		s.statusText(kAiQueuedText)
		sleepQueuedRetry()
		res, err := doOnce()
		if err == nil {
			return res, nil, nil
		}
		var nxt *httpFailureError
		if !asHTTPFailure(err, &nxt) {
			return modelResult{}, nil, err
		}
		cur = nxt
		if nxt.Kind != AiFailureQueued {
			return modelResult{}, nxt, nil
		}
	}
	// 排不进队列:如实说"前方还有人在使用公共额度,正在排队,请稍候…"。
	// **不是**「服务端错误」,也**绝不能**被读成 BackendUnavailable(那条类有自己的
	// 3 次 / 90 秒预算,而且会停掉整段循环):aiQueuedError() 刻意返回不带分类的错误。
	logServerDetail("queued (concurrency gate) until bounded retry budget end", cur.Status, "", cur.Body)
	return modelResult{}, nil, aiQueuedError()
}

// modelLoadTransient 判定"官方通道的模型加载"这一类瞬时失败(桌面端 :889-921 的
// transientLoad 判据:官方通道 + 原文里出现 Failed to load model 或 loading)。
func modelLoadTransient(official bool, detail string) bool {
	if !official || detail == "" {
		return false
	}
	return strings.Contains(detail, "Failed to load model") || strings.Contains(detail, "loading")
}

func retryProgressText(official, backendUnavailable bool) string {
	if backendUnavailable {
		if official {
			return kAiBackendUnavailableRetryProgress
		}
		return kSelfHostedNoResponseProgress
	}
	if official {
		return kOfficialBusyRetryProgress
	}
	return kSelfHostedNoResponseProgress
}

// withWaitTicker 在请求进行期间按 agentWaitTick 刷新"排队/生成中(已等待 N 秒)…"。
func (s *Session) withWaitTicker(ctx context.Context, official bool,
	fn func() (modelResult, error)) (modelResult, error) {
	done := make(chan struct{})
	started := time.Now()
	// ⚠ 在**本 goroutine**里读 agentWaitTick(单测接缝),再交给心跳 goroutine:
	// 心跳可能在本轮结束之后才被调度起来,那时测试已经还原了这个包级变量。
	tick := agentWaitTick
	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				waited := int(time.Since(started).Seconds())
				if official {
					s.statusText(fmt.Sprintf("官方 AI 服务排队/生成中(已等待 %d 秒)…", waited))
				} else {
					s.statusText(fmt.Sprintf("AI 服务响应中(已等待 %d 秒)…", waited))
				}
			}
		}
	}()
	res, err := fn()
	close(done)
	return res, err
}

func (s *Session) streamDeltas() func(content, reasoning string) {
	return func(content, reason string) {
		if content != "" {
			s.progress(progressKindDelta, content)
		}
		if reason != "" {
			s.progress(progressKindThinking, reason)
		}
	}
}

// ---- 文本收尾(含方案块/操作卡解析与一次纠错) ----

// finishNoTools 处理"本轮没有 tool_calls"的收尾。
// 返回 again=true 表示调用方应 continue(已把一次纠错提示压进消息序列)。
func (s *Session) finishNoTools(run *runState, st *agentRun, res modelResult,
	msgs []openaiMsg, offerTools bool) ([]openaiMsg, bool) {
	content := res.Content
	if strings.TrimSpace(content) == "" {
		// 推理模型:本轮只输出了思考(finish_reason=length)。
		if res.Reasoning != "" && res.Finish == "length" {
			if st.forcedAnswer {
				s.failRun(run, reasoningOnlyErr)
				return nil, false
			}
			st.reasoningContinuations++
			next := append(append([]openaiMsg{}, msgs...),
				openaiMsg{Role: "assistant", Content: "", ReasoningContent: res.Reasoning},
				openaiMsg{Role: "user", Content: reasoningContinuationText})
			if st.reasoningContinuations > maxReasoningContinuations {
				st.forcedAnswer = true // 连续思考续写过多:下一轮不再提供工具
			}
			return next, true
		}
		s.failRun(run, modelNoContentErr)
		return nil, false
	}

	lastUser := lastUserText(msgs)
	// 「宣布意图但没调工具」自动推进(仅当最后一条用户消息是动作请求)。
	if offerTools && actionRequestRe.MatchString(lastUser) &&
		st.intentNudges < maxIntentNudges && intentToActRe.MatchString(content) {
		st.intentNudges++
		next := append(append([]openaiMsg{}, msgs...),
			openaiMsg{Role: "assistant", Content: content},
			openaiMsg{Role: "user", Content: intentNudgeText})
		return next, true
	}
	// 「内容问题凭训练记忆作答」自动检索提示(本轮全程没调用过任何工具)。
	if offerTools && st.totalCalls == 0 && st.contentNudges < maxContentNudges &&
		contentQuestionRe.MatchString(lastUser) {
		st.contentNudges++
		next := append(append([]openaiMsg{}, msgs...),
			openaiMsg{Role: "assistant", Content: content},
			openaiMsg{Role: "user", Content: contentNudgeText})
		return next, true
	}

	// 方案块 / 操作卡:桌面端先试方案块,再试操作卡;都解析不出来但**有标签**时纠错一轮。
	display, planJSON := parsePlanBlock(content)
	if planJSON != "" {
		s.appendAssistantFull(display, res.Reasoning)
		s.emitPlanBlock(planJSON)
		s.finishRun(run)
		return nil, false
	}
	displayOp, opJSON := parseOpBlock(content)
	if opJSON != "" {
		s.appendAssistantFull(displayOp, res.Reasoning)
		s.emitOpBlock(opJSON)
		s.finishRun(run)
		return nil, false
	}
	if tag, ok := malformedTag(content); ok && !st.planRetry {
		st.planRetry = true
		next := append(append([]openaiMsg{}, msgs...),
			openaiMsg{Role: "assistant", Content: content},
			openaiMsg{Role: "user", Content: fmt.Sprintf(planFixTextTpl, tag)})
		return next, true
	}

	s.appendAssistantFull(content, res.Reasoning)
	s.finishRun(run)
	return nil, false
}

// lastUserText 取消息序列里最后一条 user 消息的内容。
func lastUserText(msgs []openaiMsg) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}

// ---- 工具分发 ----

// cardOps/cardIDs/batchResults/plan 只描述**本次**分发(每次 collectToolCalls 先清空);
// callAttempts tracks retries across model rounds.
type toolDispatch struct {
	cardOps      []OpTool
	cardIDs      []string // 与 cardOps 一一对应(混合读/写时按 id 对,不能按名字对)
	batchResults []openaiMsg
	plan         *Plan

	callAttempts map[string]int
}

// collectToolCalls runs reads and presents model-requested writes for explicit approval.
func (s *Session) collectToolCalls(ctx context.Context, run *runState, st *agentRun,
	d *toolDispatch, toolCalls []openaiToolCall) {
	d.cardOps, d.cardIDs, d.batchResults, d.plan = nil, nil, nil, nil
	for _, tc := range toolCalls {
		// 入站还原在**门禁与分发之前**:模型可能回下划线名(系统提示里的形式)。
		name := internalToolName(tc.Function.Name)
		args := map[string]any{}
		if tc.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
		}
		if name == proposePlanToolName || name == "ccgsl.propose_plan" {
			d.plan = planFromArgs(args)
			continue
		}
		sig := name + "||" + canonArgs(args)
		st.callCount[sig]++
		st.totalCalls++
		// 同一工具+同一参数重复执行 6 次(结果必然相同)⇒ 下一轮不再提供工具。
		if st.callCount[sig] >= exactRepeatForceAnswer {
			st.forcedAnswer = true
		}
		tier := s.mcp.ToolTier(name)
		if !aiToolAllowList[name] {
			d.batchResults = append(d.batchResults, openaiMsg{Role: "tool", ToolCallID: tc.ID,
				Content: `{"error":"此工具未向 AI 会话开放"}`})
			continue
		}
		if toolGateOf(name) != gateFree || tier != mcp.TrustRead {
			d.cardOps = append(d.cardOps, OpTool{Name: name, Args: args})
			d.cardIDs = append(d.cardIDs, tc.ID)
			continue
		}
		if ctx.Err() != nil {
			d.batchResults = append(d.batchResults, openaiMsg{Role: "tool", ToolCallID: tc.ID,
				Content: `{"error":"用户已停止执行,该步骤未执行"}`})
			continue
		}
		// 工具执行角标(载荷 = 工具名,前端渲染成「调用 X 工具中…」)。
		s.progress(progressKindTool, name)
		stepIdx := 0
		if tier != mcp.TrustRead {
			stepIdx = s.beginStep(run, name, tier)
		}
		res, cerr := s.mcp.CallTool(ctx, name, args)
		if cerr != nil {
			res = map[string]any{"error": cerr.Error()}
		}
		b, _ := json.Marshal(res)
		text := string(b)
		hint := ""
		if tier != mcp.TrustRead {
			failedStep := cerr != nil || toolResultFailed(text)
			s.endStep(run, stepIdx, text, failedStep)
			if failedStep {
				s.recordFailed(run, name, args)
			}
			s.rememberOp(opRecord{OpID: runID(run), Tool: name,
				Args: canonArgs(args), Result: text, At: time.Now()})
			d.callAttempts[sig]++
			// 自救提示用**原始**结果判定(去重替换后就看不到错误原文了),
			// 但拼接放在截断/去重**之后** —— 否则 3072 字节的上限会把提示吃掉。
			hint = s.selfHealHint(name, args, text, cerr, d.callAttempts[sig])
		}
		st.anyExecuted = true
		text = truncateToolResult(text, st, sig)
		if hint != "" {
			text += hint
		}
		d.batchResults = append(d.batchResults, openaiMsg{Role: "tool", Content: text, ToolCallID: tc.ID})
		s.publish(Event{Kind: "status", Text: "已完成 " + toolAction(name) + ",继续下一步…"})
	}
}

// truncateToolResult 是桌面端「工具结果回填」的完整链路(:1083-1128):
// 先按字节上限截断并追加字面后缀,再做"与上一轮完全相同"的去重替换,最后按需追加收尾提示。
func truncateToolResult(text string, st *agentRun, sig string) string {
	if len(text) > toolResultTruncateBytes {
		text = utf8TruncateBytes(text, toolResultTruncateBytes) + toolResultTruncateSuffix
	}
	if prev, ok := st.lastResult[sig]; ok && prev == text {
		text = resultDedupText
	} else {
		st.lastResult[sig] = text
	}
	switch {
	case st.forcedAnswer:
		text += forcedAnswerTail
	case st.anyExecuted && st.totalCalls >= manyToolCalls:
		text += manyCallsTail
	case st.anyExecuted && len(st.callCount) >= 2:
		text += executedTail
	}
	return text
}

// utf8TruncateBytes 按**字节**上限截断,但绝不把一个多字节字符切成两半
// (桌面端 ccgsl::utf8Truncate 的语义;切半会让下一轮 dump 抛 type_error.316)。
func utf8TruncateBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8StartByte(s[cut]) {
		cut--
	}
	return s[:cut]
}

func utf8StartByte(b byte) bool { return b&0xC0 != 0x80 }

// ---- 上下文治理(桌面端 governContext) ----

// governContext 每次请求前调用:1) 旧轮次思考只保留前缀;2) 超长时按**轮次**裁最旧。
func governContext(msgs []openaiMsg) []openaiMsg {
	trimOldReasoning(msgs)
	return compactContext(msgs)
}

// trimOldReasoning 旧轮次思考截到 oldReasoningKeepChars **字节**并追加后缀;
// **最新一条**思考保留全文(续写要用)。截断按字符边界,绝不切出半个字。
func trimOldReasoning(msgs []openaiMsg) {
	idx := make([]int, 0, 4)
	for i := range msgs {
		if msgs[i].Role == "assistant" && msgs[i].ReasoningContent != "" {
			idx = append(idx, i)
		}
	}
	for k := 0; k+1 < len(idx); k++ {
		r := msgs[idx[k]].ReasoningContent
		if len(r) > oldReasoningKeepChars {
			msgs[idx[k]].ReasoningContent = utf8TruncateBytes(r, oldReasoningKeepChars) + oldReasoningTrimSuffix
		}
	}
}

// compactContext 超长历史按「轮次」整体裁掉最旧(assistant + 其工具结果 + 紧随的
// 用户续写提示),系统提示与首条用户消息永不被裁。
func compactContext(msgs []openaiMsg) []openaiMsg {
	for marshalLen(msgs) > maxContextChars && len(msgs) > 3 {
		start := 2
		for start < len(msgs) && msgs[start].Role != "assistant" {
			start++
		}
		if start >= len(msgs) {
			break // 没有可裁的 assistant 轮次
		}
		end := start + 1
		for end < len(msgs) && msgs[end].Role == "tool" {
			end++
		}
		if end < len(msgs) && msgs[end].Role == "user" {
			end++ // 该轮的续写提示一并裁掉
		}
		next := make([]openaiMsg, 0, len(msgs)-(end-start))
		next = append(next, msgs[:start]...)
		next = append(next, msgs[end:]...)
		msgs = next
	}
	return msgs
}

func marshalLen(msgs []openaiMsg) int {
	b, err := json.Marshal(msgs)
	if err != nil {
		return 0
	}
	return len(b)
}

// ---- 卡片 ----

func (s *Session) emitPlanCard(run *runState, plan *Plan) {
	plan.ID = fmt.Sprintf("plan-%d", time.Now().UnixNano())
	if plan.Steps == nil {
		plan.Steps = planSteps(plan)
	}
	s.mu.Lock()
	s.plan = plan
	s.op = nil
	s.mu.Unlock()
	s.publishAll(
		Event{Kind: "plan", Data: plan},
		Event{Kind: "status", Text: "已生成开服方案,等待你确认…"},
	)
	s.finishRun(run)
}

// emitPlanBlock 把模型输出的 [CCGSL_PLAN] 方案块渲染成方案卡(桌面端 parsePlanBlock 路径)。
func (s *Session) emitPlanBlock(planJSON string) {
	plan := planFromJSON(planJSON)
	if plan == nil {
		return
	}
	plan.ID = fmt.Sprintf("plan-%d", time.Now().UnixNano())
	plan.Steps = planSteps(plan)
	s.mu.Lock()
	s.plan = plan
	s.op = nil
	s.mu.Unlock()
	s.publishAll(
		Event{Kind: "plan", Data: plan},
		Event{Kind: "status", Text: "已生成开服方案,等待你确认…"},
	)
}

// emitOpBlock 把模型输出的 [CCGSL_OP] 操作卡渲染成待确认卡片(桌面端 parseOpBlock 路径)。
// 这张卡的工具**不经过** tool_calls 通道,因此 pendingOp.block=true:用户点击同意后
// 走"没有 tool_call_id 的续跑上下文"(见 runApproved)。
func (s *Session) emitOpBlock(opJSON string) {
	block := opBlockFromJSON(opJSON)
	if block == nil {
		return
	}
	for _, tool := range block.Tools {
		if !aiToolAllowList[tool.Name] {
			s.appendAssistant("操作卡包含未向 AI 会话开放的工具。")
			return
		}
	}
	card := &OpCard{
		ID:      fmt.Sprintf("op-%d", time.Now().UnixNano()),
		Title:   firstNonEmptyStr(block.Title, "AI 请求执行写操作"),
		Summary: block.Summary,
		Kind:    "confirm",
		Tools:   block.Tools,
	}
	for _, t := range block.Tools {
		card.Scope = append(card.Scope, toolAction(t.Name))
	}
	s.mu.Lock()
	s.op = &pendingOp{card: card, block: true}
	s.mu.Unlock()
	s.publishAll(
		Event{Kind: "op", Data: card},
		Event{Kind: "status", Text: "等待你确认这次写操作…"},
	)
}

// handleCardOps 处理"这一轮收进卡片的写操作":
//
//	· 这批写操作刚刚已执行过(模型重放)→ 把**上次的真实结果**回填给模型继续循环;
//	· 否则生成操作卡(task/confirm)等用户同意,并结束本轮。
//
// 返回 (续跑消息, true) 表示调用方应 continue;返回 (nil, false) 表示本轮已收尾。
func (s *Session) handleCardOps(run *runState, asst openaiMsg, d *toolDispatch, msgs []openaiMsg,
	replayHits *int) ([]openaiMsg, bool) {
	if recs, ok := s.replayRecords(d.cardOps); ok {
		if *replayHits++; *replayHits > 1 {
			// 回填了真实结果后模型仍坚持提同一个写操作(极少见):直接收尾,不让用户为同一个操作再点一次。
			s.appendAssistant("这项操作刚刚已经执行过了,为避免重复执行已停止本轮;" +
				"如果确实需要再做一次,请重新说明要求。")
			s.finishRun(run)
			return nil, false
		}
		msgs = append(msgs, asst)
		msgs = append(msgs, d.batchResults...)
		for i := range d.cardOps {
			if recs[i] == nil {
				continue
			}
			id := ""
			if i < len(d.cardIDs) {
				id = d.cardIDs[i]
			}
			msgs = append(msgs, openaiMsg{Role: "tool", ToolCallID: id, Content: recs[i].Result})
		}
		s.rememberRunMsgs(run, msgs)
		s.progress(progressKindTool, d.cardOps[0].Name)
		s.publish(Event{Kind: "status", Text: "该操作刚刚已经执行过,已把执行结果回填给 AI(不会重复执行)…"})
		return msgs, true
	}
	kind, scope, scopeTools := s.cardKind(d.cardOps)
	card := &OpCard{
		ID:         fmt.Sprintf("op-%d", time.Now().UnixNano()),
		Title:      cardTitle(kind, d.cardOps),
		Summary:    summarizeOps(d.cardOps),
		Kind:       kind,
		Scope:      scope,
		ScopeTools: scopeTools,
		Tools:      d.cardOps,
	}
	s.mu.Lock()
	// 同一时刻只挂一张卡:清掉上一张(它已经不可能再被同意,见 ApproveOp 的幂等表)。
	s.op = &pendingOp{card: card, asst: asst, toolRes: d.batchResults, ids: d.cardIDs}
	s.mu.Unlock()
	s.publish(Event{Kind: "op", Data: card})
	if kind == "task" {
		s.publish(Event{Kind: "status", Text: fmt.Sprintf(
			"等待你授权:同意后执行这张卡里的 %d 步操作(后续步骤会再次出卡确认)…", len(d.cardOps))})
	} else {
		s.publish(Event{Kind: "status", Text: "等待你确认这次高风险操作…"})
	}
	s.finishRun(run)
	return nil, false
}
