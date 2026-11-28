package ai

import (
	"sort"
	"time"
)

// 按 OpenAI 兼容协议,同意后必须回填 "assistant(tool_calls)" 与每个 tool_call 对应的
// "role":"tool" 结果消息,否则模型会重复提出同一批写操作。
type pendingOp struct {
	card    *OpCard
	asst    openaiMsg   // 提出这批 tool_calls 的 assistant 消息(content 为工具调用前的说明文字)
	toolRes []openaiMsg // 同一轮里已经执行完的工具结果(只读 + 已授权自动执行的写操作)
	ids     []string    // 与 card.Tools 一一对应的 tool_call id(回填 tool 结果时必须用它)
	// block=true 表示这张卡来自模型输出的 [CCGSL_OP] 文本块(桌面端协议),
	// 而不是 tool_calls 通道 —— 此时**没有** tool_call_id 可回填,同意后走
	// "把执行结果作为 user 消息交回模型"的续跑上下文(见 runApproved/continuedContext)。
	block bool
}

// grant 是「一次批准带来的用户授权」—— 自主编排的边界所在。
//
// 两条边界(缺一不可):
//  1. **范围**:只覆盖桌面端 parity 的写工具;高风险名单永远不进授权范围
//     (见 alwaysConfirmToolNames),它们每次都要一张单独点过的操作卡。
//  2. **时长**:点卡/点方案带来的授权是**一次性**的(oneShot)—— 批准的那几步跑完
//     立刻作废(见 consumeGrant),不会顺延给后续模型回合。桌面端 runOpTask 执行完
//     `tools[]` 就结束、没有后续回合;Linux 的循环会继续,所以必须在这里把授权收掉。
//
// 另有 TTL 兜底与"新消息即失效"(见 Send/finishRun)。
type grant struct {
	ID        string
	Title     string
	Allow     map[string]bool
	ExpiresAt time.Time
}

type opRecord struct {
	OpID   string
	Tool   string
	Args   string // 规范化 JSON 参数(用于比对"同一批操作")
	Result string // 工具返回的 JSON 文本(或错误文本)
	At     time.Time
}

// opReplayWindow 内、参数完全相同的写操作视为「模型重放」(不是用户真的又要做一次)。
//
// 重复请求的来源:模型未拿到 tool 结果而重提,或前端/网络重发 POST /api/ai/op
// (同 opId 由 ApproveOp 的幂等表挡住)。新对话轮次会清空最近记录(见 Send)。
const opReplayWindow = 3 * time.Minute

// maxRecentOps 是最近执行记录的上限(防止长时间运行无限增长)。
const maxRecentOps = 32

func (s *Session) grantActive() *grant {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grant == nil {
		return nil
	}
	if time.Now().After(s.grant.ExpiresAt) {
		s.grant = nil
		return nil
	}
	return s.grant
}

func (s *Session) setGrant(g *grant) {
	if g != nil && len(g.Allow) > 0 {
		// 🚨 单一收口:授权范围**永远不含**高风险名单。
		// 卡片、方案和重试的授权都从这里过一遍,
		// 所以"点了一张卡就顺手放行 delete_server/start_server"这类扩大授权不可能发生,
		// 即使调用方传进来的是一张宽名单。
		clean := make(map[string]bool, len(g.Allow))
		for n, ok := range g.Allow {
			if !ok {
				continue
			}
			n = internalToolName(n)
			if isAlwaysConfirmTool(n) {
				continue
			}
			clean[n] = true
		}
		g.Allow = clean
	}
	s.mu.Lock()
	s.grant = g
	s.mu.Unlock()
	if g == nil {
		s.publish(Event{Kind: "grant", Data: nil})
		return
	}
	names := make([]string, 0, len(g.Allow))
	for n := range g.Allow {
		names = append(names, toolAction(n))
	}
	sort.Strings(names)
	s.publish(Event{Kind: "grant", Data: map[string]any{
		"id": g.ID, "title": g.Title, "until": g.ExpiresAt.Unix(), "actions": names,
	}})
}

// consumeGrant 在**一次被批准的执行**跑完之后立刻作废那张卡/方案带来的授权。
//
// 为什么必须收:桌面端 `runOpTask` 执行完 `tools[]` 就结束了,没有后续模型回合;
// Linux 的 agent 循环会继续,如果不收,"点一次卡"就等于给后续模型回合发了一张
// 空白支票(审计里最危险的一条)。收掉之后:循环照旧继续,但模型接下来提出的任何
// 写操作都要重新出卡等用户点。
func (s *Session) consumeGrant() {
	s.setGrant(nil)
}

// 幂等:同一个 opId 只会被执行一次 —— 前端重复点击、网络重发、SSE 重连后再点一次
// 都会被这里挡掉,不会真的执行第二遍。
func (s *Session) ApproveOp(id string) {
	s.mu.Lock()
	p := s.op
	if p == nil || p.card == nil || p.card.ID != id {
		s.mu.Unlock()
		return
	}
	if _, done := s.handledOps[id]; done {
		s.mu.Unlock()
		s.publish(Event{Kind: "status", Text: "这张操作卡已经处理过了,不会重复执行。"})
		return
	}
	s.op = nil
	s.busy = true
	s.handledOps[id] = time.Now()
	s.mu.Unlock()

	// 授权范围 = **这张卡里列出的这几步**(用户只点了这几步):
	//
	//	· runApproved 会**逐条执行卡里的工具**(点击就是明确同意,不再过门禁);
	//	· Allow 只用来表示"这次批准覆盖了什么",是一次性的 —— 卡里那几步
	//	  跑完后立刻作废(见 runApproved 末尾的 consumeGrant)。
	//
	// ⚠ 这里**不再**按 kind 放行整轮写名单:桌面端点一次卡执行完 `tools[]` 就结束,
	// Linux 却会继续 agent 循环 —— 若把"整轮写工具"授权留着,一次点击就能被后续回合
	// 用来做用户没点过的操作(审计结论)。高风险工具另有 setGrant 的硬过滤兜底。
	allow := map[string]bool{}
	for _, t := range p.card.Tools {
		allow[t.Name] = true
	}
	if len(allow) > 0 {
		s.setGrant(&grant{
			ID:        "grant-" + p.card.ID,
			Title:     p.card.Title,
			Allow:     allow,
			ExpiresAt: time.Now().Add(grantTTL),
		})
	}

	s.publishAll(
		Event{Kind: "op", Data: nil},
		Event{Kind: "busy", Text: "true"},
		Event{Kind: "status", Text: "已授权,开始执行…"},
	)
	go func() {
		ctx, run := s.startRun()
		s.runApproved(ctx, run, p)
	}()
}

func (s *Session) RejectOp(id string) {
	s.mu.Lock()
	if s.op == nil || s.op.card == nil || s.op.card.ID != id {
		s.mu.Unlock()
		return
	}
	s.op = nil
	// 被拒绝的 opId 也记进幂等表:重发/重放不会让同一张卡又被执行。
	s.handledOps[id] = time.Now()
	s.mu.Unlock()
	// 拒绝 = 明确不授权:清掉授权与失败快照,不留下可以"顺带执行"的口子。
	s.setGrant(nil)
	s.appendAssistant("操作已被你拒绝,已取消。你可以调整要求后让我重新规划。")
	s.publish(Event{Kind: "op", Data: nil})
}

func (s *Session) rememberOp(rec opRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recentOps = append(s.recentOps, rec)
	if len(s.recentOps) > maxRecentOps {
		s.recentOps = s.recentOps[len(s.recentOps)-maxRecentOps:]
	}
}

// replayRecords 判断这批写操作是不是"刚刚执行过的那一批"。
//
// 只有**每一个**写工具都能在窗口内找到同名同参数的执行记录时才判定为重放;
// 返回的记录与 writeOps 一一对应,"另建一个参数不同的服务器"之类的新需求不会被误判为重放。
func (s *Session) replayRecords(ops []OpTool) ([]*opRecord, bool) {
	if len(ops) == 0 {
		return nil, false
	}
	s.mu.Lock()
	recent := append([]opRecord(nil), s.recentOps...)
	s.mu.Unlock()
	out := make([]*opRecord, len(ops))
	for i, o := range ops {
		var hit *opRecord
		for j := range recent {
			r := &recent[j]
			if r.Tool == o.Name && r.Args == canonArgs(o.Args) && time.Since(r.At) < opReplayWindow {
				hit = r
				break
			}
		}
		if hit == nil {
			return nil, false
		}
		out[i] = hit
	}
	return out, true
}
