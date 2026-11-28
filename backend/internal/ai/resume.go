package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

//	mode = "retry"    用原参数原样重放失败的步骤,再把结果交给模型继续;
//	mode = "continue" 不重放,直接让模型带着已有结果继续处理剩下的部分;
//
// 授权范围 = **这次点击明确点到的那几个失败步骤**(一次性):用户点的是"重试失败的 N 个
// 步骤",所以只有这些步骤算被再次批准;⛔ **不再**回落到 writeAllow()(那等于"点一下
// 就放开整轮写操作",是移植引入的扩大授权)。没有失败步骤时授权为空 —— 后续写操作照常出卡。
// 返回 false 表示当前没有可续跑的一轮(前端据此隐藏按钮)。
func (s *Session) Resume(id, mode string) bool {
	s.mu.Lock()
	snap := s.lastRun
	if snap == nil || s.busy || (id != "" && snap.ID != id) {
		s.mu.Unlock()
		return false
	}
	msgs := append([]openaiMsg(nil), snap.Msgs...)
	failed := append([]OpTool(nil), snap.Failed...)
	s.busy = true
	s.lastRun = nil
	s.mu.Unlock()

	if mode != "retry" {
		mode = "continue"
	}
	allow := map[string]bool{}
	for _, op := range failed {
		allow[op.Name] = true
	}
	g := &grant{
		ID:        "grant-resume-" + snap.ID,
		Title:     "继续处理上一轮的失败步骤",
		Allow:     allow,
		ExpiresAt: time.Now().Add(grantTTL),
	}
	s.setGrant(g)
	title := "继续执行剩余部分"
	if mode == "retry" {
		title = fmt.Sprintf("重试失败的 %d 个步骤", len(failed))
	}
	s.publishAll(
		Event{Kind: "busy", Text: "true"},
		Event{Kind: "run", Data: map[string]any{"run_id": snap.ID, "steps": snap.Steps, "resumed": true}},
		Event{Kind: "status", Text: title + "…"},
	)

	go func() {
		ctx, run := s.startRun()
		// 续跑时沿用上一轮的 run id,前端可以把新步骤接在同一张步骤列表上。
		s.mu.Lock()
		run.id = snap.ID
		s.mu.Unlock()
		if mode == "retry" && len(failed) > 0 {
			var sb strings.Builder
			sb.WriteString("用户选择了「重试失败的步骤」。以下是原样重放的结果:\n")
			for _, op := range failed {
				if ctx.Err() != nil {
					break
				}
				idx := s.beginStep(run, op.Name, s.mcp.ToolTier(op.Name))
				res, err := s.mcp.CallTool(ctx, op.Name, op.Args)
				text := ""
				if err != nil {
					text = fmt.Sprintf(`{"error":%q}`, err.Error())
				} else {
					b, _ := json.Marshal(res)
					text = string(b)
				}
				bad := err != nil || toolResultFailed(text)
				s.endStep(run, idx, text, bad)
				if bad {
					s.recordFailed(run, op.Name, op.Args)
				}
				fmt.Fprintf(&sb, "- %s(%s): %s\n", op.Name, canonArgs(op.Args), stepDetail(text))
			}
			msgs = append(msgs, openaiMsg{Role: "user", Content: sb.String() +
				"\n请根据上面的结果继续:成功就接着完成剩余步骤,仍然失败就按「失败自救」换工具或换参数重试一次," +
				"确实做不到再停手并给出可执行的下一步。"})
		} else {
			msgs = append(msgs, openaiMsg{Role: "user",
				Content: "用户选择了「继续执行剩余部分」。请根据上面的执行结果继续:能补救的先补救(换工具/补参数重试一次)," +
					"然后把用户原始需求里还没做完的部分做完;确实做不到再停手并给出可执行的下一步。"})
		}
		// 🚨 这次点击要重放的步骤已经执行完 ⇒ 授权作废:交回模型时它提出的写操作
		// (包括"同一个工具换参数再试")都要重新出卡等用户点。
		s.consumeGrant()
		s.loop(ctx, msgs, run)
	}()
	return true
}

// 关键:"执行完这一批 → 回填 → **继续 agent 循环**",而不是就地收工。
//
// 🚨 但**批准的范围到此为止**:卡里这几步跑完就 consumeGrant,模型接下来提出的任何写
// 操作都要重新出卡等用户点(桌面端 runOpTask 执行完 tools[] 就结束、没有后续回合;
// Linux 的循环会继续,所以必须在交回模型之前把授权收掉)。
//
// 步骤粒度与标题:一张操作卡里**每个工具一步**,标题是桌面端逐字的
// 「正在执行第 N/M 步…」(ui/AiTaskRunner.cpp:421-424,total = tools.size());
// 取消粒度 = 步骤边界(在飞的那一次工具调用会跑完,之后不再启动下一步)。
func (s *Session) runApproved(ctx context.Context, run *runState, p *pendingOp) {
	card := p.card
	s.setRunTotal(run, len(card.Tools))
	executed := make([]executedOp, 0, len(card.Tools))
	toolMsgs := append([]openaiMsg(nil), p.toolRes...)
	wire := wireToolCalls(p.asst.ToolCalls)
	attempts := map[string]int{}
	for i, t := range card.Tools {
		if ctx.Err() != nil {
			s.publish(Event{Kind: "status", Text: "已停止,剩余步骤不再执行。"})
			break
		}
		stepIdx := s.beginStep(run, t.Name, s.mcp.ToolTier(t.Name))
		// 桌面端任务记录里的步骤标题就是「正在执行第 N/M 步…」,动作名走状态条。
		s.setStepTitle(run, stepIdx, fmt.Sprintf("正在执行第 %d/%d 步…", i+1, len(card.Tools)))
		s.progress(progressKindTool, t.Name)
		var text string
		res, err := s.mcp.CallTool(ctx, t.Name, t.Args)
		if err != nil {
			text = fmt.Sprintf(`{"error":%q}`, err.Error())
		} else {
			b, _ := json.Marshal(res)
			text = string(b)
		}
		failed := err != nil || toolResultFailed(text)
		s.endStep(run, stepIdx, text, failed)
		if failed {
			s.recordFailed(run, t.Name, t.Args)
		}
		executed = append(executed, executedOp{tool: t.Name, args: t.Args, ok: !failed, detail: text})
		sig := t.Name + "|" + canonArgs(t.Args)
		attempts[sig]++
		text += s.selfHealHint(t.Name, t.Args, text, err, attempts[sig])
		s.rememberOp(opRecord{
			OpID: card.ID, Tool: t.Name, Args: canonArgs(t.Args), Result: text, At: time.Now(),
		})
		// 这个写工具在 assistant 消息里的 tool_call_id:直接用它自己那条
		// (同一批里可能有同名工具,按名字找会串)。
		callID := ""
		if i < len(p.ids) {
			callID = p.ids[i]
		}
		if callID == "" {
			for _, tc := range wire {
				if wireToolName(tc.Function.Name) == wireToolName(t.Name) {
					callID = tc.ID
					break
				}
			}
		}
		if callID == "" {
			callID = fmt.Sprintf("call-%d-%d", time.Now().UnixNano(), i)
		}
		toolMsgs = append(toolMsgs, openaiMsg{Role: "tool", Content: text, ToolCallID: callID})
	}

	s.mu.Lock()
	if s.op != nil && s.op.card != nil && s.op.card.ID == card.ID {
		s.op = nil
	}
	s.mu.Unlock()

	// 先把"续跑上下文"组好(此时历史末尾还是那条工具调用前的说明文字,会被 continuedContext
	// 合并进 assistant 消息),再往历史里写人话总结,避免出现两条内容重复的相邻 assistant 消息。
	msgs := s.continuedContext(p, toolMsgs)

	// 历史里留一句人话总结(界面/persisted 记录用):中文动作 + 对象 + 结果,
	// 不再把工具返回的 JSON 贴给用户(N3)。
	s.appendAssistant(executedOpsText(executed))
	s.publish(Event{Kind: "op", Data: nil})

	if ctx.Err() != nil {
		s.finishStopped(run)
		return
	}
	// 🚨 授权**在批准的那几步执行完之后立刻作废**:循环继续(Linux 行为),但后续
	// 模型回合里的任何写操作都要重新出卡等用户点(见 consumeGrant 的注释)。
	s.consumeGrant()
	// 把 assistant(tool_calls) + tool 结果一起回填,再继续循环。
	// 模型因此知道写操作已经执行过(以及执行结果),不会再提一次同样的写操作;
	// 但它接下来提出的任何写操作都**不在**这张卡的范围里,会重新出卡等用户确认。
	s.loop(ctx, msgs, run)
}

// 若历史末尾已有一条内容相同的"工具调用前的说明文字"assistant 消息,则从上下文里去掉,
// 避免出现两条内容重复、相邻的 assistant 消息。
//
// 来自 [CCGSL_OP] 文本块的卡片**没有 tool_call_id**:那种情况下不能回填
// "assistant(tool_calls) + role:tool"(消息序列非法,严格的服务商直接 400),
// 改为把各步真实结果作为一条 user 消息交回模型。
func (s *Session) continuedContext(p *pendingOp, toolMsgs []openaiMsg) []openaiMsg {
	h := s.histCopy()
	if n := len(h); n > 0 && strings.TrimSpace(p.asst.Content) != "" &&
		h[n-1].Role == "assistant" && strings.TrimSpace(h[n-1].Content) == strings.TrimSpace(p.asst.Content) {
		h = h[:n-1]
	}
	msgs := []openaiMsg{{Role: "system", Content: s.buildSystemPrompt()}}
	msgs = append(msgs, histMsgs(h)...)
	if p.block {
		var sb strings.Builder
		sb.WriteString("用户已同意操作卡,以下是你请求的写操作的真实执行结果:\n")
		for i, t := range p.card.Tools {
			detail := ""
			if i < len(toolMsgs) {
				detail = stepDetail(toolMsgs[i].Content)
			}
			fmt.Fprintf(&sb, "- %s: %s\n", t.Name, detail)
		}
		sb.WriteString("请基于以上结果继续:需要补充的步骤直接调用工具;全部完成后给出简短总结。")
		msgs = append(msgs, openaiMsg{Role: "user", Content: sb.String()})
		return msgs
	}
	msgs = append(msgs, p.asst)
	msgs = append(msgs, toolMsgs...)
	return msgs
}
