package ai

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type runState struct {
	id    string
	steps []StepEvent
	// total 是本轮**预期**步骤数(0 = 未知)。桌面端的任务记录里有 step_total:
	// 方案流水线是 4 + (hasAddons?1:0),操作卡是卡里工具数,agent 循环由模型决定(0)。
	total     int
	msgs      []openaiMsg // 循环中断/结束时的消息序列(供"重试失败步骤/继续剩余"续跑)
	closed    bool
	failedOps []OpTool
	// started/finished 是本轮的起止时间(任务中心按它显示「开始于 / 结束于」);
	// finished 为零值表示这一轮还没结束。两者都在 s.mu 保护下读写(见 startRun/finishRun)。
	started  time.Time
	finished time.Time
	request  string
}

type runSnapshot struct {
	ID      string
	Total   int
	Steps   []StepEvent // 全部步骤(含成功/失败)
	Failed  []OpTool    // 失败的步骤(原始工具名 + 参数,用于"重试这一步")
	FailedI []int       // Failed 在 Steps 中的下标
	Msgs    []openaiMsg // 续跑上下文
	Allow   map[string]bool
	Title   string
}

func (s *Session) runLoop(ctx context.Context, run *runState) {
	s.loop(ctx, nil, run)
}

func (s *Session) startRun() (context.Context, *runState) {
	ctx, cancel := context.WithCancel(context.Background())
	run := &runState{id: fmt.Sprintf("run-%d", time.Now().UnixNano())}
	s.mu.Lock()
	run.started = time.Now()
	run.request = lastUserRequestLocked(s.history)
	s.run = run
	s.runCancel = cancel
	s.stopped = false
	s.lastRun = nil
	s.mu.Unlock()
	s.publish(Event{Kind: "run", Data: map[string]any{"run_id": run.id, "steps": []StepEvent{}}})
	return ctx, run
}

// lastUserRequestLocked 取最后一条用户消息并压成一行摘要(调用方须持有 s.mu)。
// 换行/空白折叠成单空格并截断:它是任务中心卡片上的一行详情,不是完整对话。
func lastUserRequestLocked(history []Msg) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != "user" {
			continue
		}
		text := strings.Join(strings.Fields(history[i].Content), " ")
		if text == "" {
			continue
		}
		r := []rune(text)
		if len(r) > runRequestMaxRunes {
			return string(r[:runRequestMaxRunes]) + "…"
		}
		return text
	}
	return ""
}

const runRequestMaxRunes = 40

// RunTaskInfo 是「一轮自主执行」投影到任务中心(/api/tasks)所需的只读快照。
// 一轮 run 对应任务中心里的**一条**任务(不是每步一条),见 api 侧 tasks_ai.go。
type RunTaskInfo struct {
	ID       string // 本轮 run id(如 run-1758260000000000000)
	Busy     bool
	Stopped  bool  // 是否被用户停止(终态时用于区分「已完成」与「已取消」)
	Started  int64 // 本轮开始时间(Unix 秒,0 表示未知)
	Finished int64 // 本轮结束时间(Unix 秒,0 表示还没结束)
	Steps    int
	// StepTotal 是本轮预期的步骤总数(0 = 未知,由模型决定)。
	StepTotal  int
	Done       int // 已完成的步骤数(status=ok)
	Failed     int // 失败的步骤数(status=failed)
	StepTitle  string
	StepStatus string
	Request    string
}

// 只读快照:调用方(api 层)拿它把 AI 的执行投影成任务中心的一条任务,
// 从而「AI 所执行的任务」也能在任务中心看到进度与取消入口。
func (s *Session) RunTask() (RunTaskInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.run
	if run == nil {
		return RunTaskInfo{}, false
	}
	info := RunTaskInfo{
		ID: run.id, Busy: s.busy, Stopped: s.stopped,
		Steps: len(run.steps), StepTotal: run.total, Request: run.request,
	}
	if !run.started.IsZero() {
		info.Started = run.started.Unix()
	}
	if !run.finished.IsZero() {
		info.Finished = run.finished.Unix()
	}
	for _, st := range run.steps {
		switch st.Status {
		case "ok":
			info.Done++
		case "failed":
			info.Failed++
		}
	}
	if n := len(run.steps); n > 0 {
		info.StepTitle = run.steps[n-1].Title
		info.StepStatus = run.steps[n-1].Status
	}
	return info, true
}

// Stop 停止当前这一轮自主执行:取消进行中的模型请求与工具调用,循环在下一步开始前退出;
// **已完成的步骤不回滚**,未开始的步骤不再执行;返回 false 表示当前没有正在执行的轮次。
func (s *Session) Stop() bool {
	s.mu.Lock()
	running := s.busy && s.runCancel != nil
	if running {
		s.stopped = true
	}
	cancel := s.runCancel
	s.mu.Unlock()
	if !running {
		return false
	}
	s.publish(Event{Kind: "status", Text: "正在停止:已完成的步骤会保留,未开始的步骤不再执行…"})
	cancel()
	return true
}

// setRunTotal 记录本轮预期步骤总数(方案流水线 / 操作卡在执行前调用)。
func (s *Session) setRunTotal(run *runState, total int) {
	if run == nil || total <= 0 {
		return
	}
	s.mu.Lock()
	run.total = total
	s.mu.Unlock()
	s.publish(Event{Kind: "run", Data: map[string]any{
		"run_id": run.id, "steps": []StepEvent{}, "step_total": total,
	}})
}

func (s *Session) Stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}
