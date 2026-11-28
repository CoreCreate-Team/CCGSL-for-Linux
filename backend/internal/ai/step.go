package ai

import (
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcp"
)

func (s *Session) RunStatus() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{"busy": s.busy, "stopped": s.stopped}
	if s.run != nil {
		out["run_id"] = s.run.id
		out["steps"] = append([]StepEvent(nil), s.run.steps...)
		if s.run.total > 0 {
			out["step_total"] = s.run.total
		}
	}
	if s.lastRun != nil {
		if _, ok := out["run_id"]; !ok {
			out["run_id"] = s.lastRun.ID
		}
		if _, ok := out["steps"]; !ok {
			out["steps"] = s.lastRun.Steps
		}
		out["step_total"] = s.lastRun.Total
		out["failed_steps"] = failedStepsView(s.lastRun)
		out["can_resume"] = len(s.lastRun.Failed) > 0
		out["resume_run_id"] = s.lastRun.ID
	}
	if s.grant != nil && time.Now().Before(s.grant.ExpiresAt) {
		out["grant"] = map[string]any{"id": s.grant.ID, "title": s.grant.Title, "until": s.grant.ExpiresAt.Unix()}
	}
	return out
}

func failedStepsView(run *runSnapshot) []map[string]any {
	if run == nil || len(run.Failed) == 0 {
		return []map[string]any{}
	}
	titleOf := map[string]string{}
	for i, op := range run.Failed {
		if i < len(run.FailedI) {
			idx := run.FailedI[i]
			if idx >= 0 && idx < len(run.Steps) {
				if t := run.Steps[idx].Title; t != "" && t != op.Name {
					titleOf[op.Name] = t
					continue
				}
			}
		}
		if _, ok := titleOf[op.Name]; !ok {
			titleOf[op.Name] = toolAction(op.Name)
		}
	}
	out := make([]map[string]any, 0, len(run.Failed))
	for i, op := range run.Failed {
		item := map[string]any{"name": op.Name, "tool": op.Name, "title": titleOf[op.Name], "args": op.Args}
		if i < len(run.FailedI) {
			item["index"] = run.FailedI[i] + 1
		} else {
			item["index"] = i + 1
		}
		out = append(out, item)
	}
	return out
}

// ---- 自主执行的运行时辅助 ----

func (s *Session) rememberRunMsgs(run *runState, msgs []openaiMsg) {
	if run == nil {
		return
	}
	s.mu.Lock()
	run.msgs = append([]openaiMsg(nil), msgs...)
	s.mu.Unlock()
}

func (s *Session) beginStep(run *runState, tool string, tier mcp.TrustTier) int {
	ev := StepEvent{
		RunID:  runID(run),
		Tool:   tool,
		Title:  toolAction(tool),
		Status: "running",
		Tier:   tierName(tier),
	}
	s.mu.Lock()
	if run != nil {
		run.steps = append(run.steps, ev)
		ev.Index = len(run.steps)
		run.steps[ev.Index-1].Index = ev.Index
	} else {
		ev.Index = 1
	}
	s.mu.Unlock()
	s.publish(Event{Kind: "step", Data: ev})
	s.publish(Event{Kind: "status", Text: "正在" + ev.Title + "…"})
	if run == nil {
		return -1
	}
	return ev.Index - 1
}

// setStepTitle 覆盖某一步的标题(方案流水线用桌面端的五个字面标签,操作卡用
// 「正在执行第 N/M 步…」)。标题会随下一条 step 事件推给界面。
func (s *Session) setStepTitle(run *runState, idx int, title string) {
	if run == nil || idx < 0 || title == "" {
		return
	}
	s.mu.Lock()
	if idx < len(run.steps) {
		run.steps[idx].Title = title
	}
	var ev StepEvent
	has := idx < len(run.steps)
	if has {
		ev = run.steps[idx]
	}
	s.mu.Unlock()
	if has {
		s.publish(Event{Kind: "step", Data: ev})
	}
}

func (s *Session) endStep(run *runState, idx int, detail string, failed bool) {
	ev := StepEvent{Tool: "", Status: "ok", Detail: stepDetail(detail)}
	if failed {
		ev.Status = "failed"
	}
	s.mu.Lock()
	if run != nil && idx >= 0 && idx < len(run.steps) {
		run.steps[idx].Status = ev.Status
		run.steps[idx].Detail = ev.Detail
		ev = run.steps[idx]
	}
	ev.RunID = runID(run)
	s.mu.Unlock()
	s.publish(Event{Kind: "step", Data: ev})
}

func (s *Session) recordFailed(run *runState, tool string, args map[string]any) {
	if run == nil {
		return
	}
	s.mu.Lock()
	run.failedOps = append(run.failedOps, OpTool{Name: tool, Args: args})
	s.mu.Unlock()
}

func runID(run *runState) string {
	if run == nil {
		return ""
	}
	return run.id
}

func tierName(t mcp.TrustTier) string {
	switch t {
	case mcp.TrustRead:
		return "read"
	case mcp.TrustConstructive:
		return "constructive"
	default:
		return "confirm"
	}
}

func runSummaryData(run *runState, steps []StepEvent) map[string]any {
	id := runID(run)
	var failedSteps []map[string]any
	for _, st := range steps {
		if st.Status == "failed" {
			failedSteps = append(failedSteps, map[string]any{
				"index": st.Index, "tool": st.Tool, "title": st.Title, "detail": st.Detail,
			})
		}
	}
	return map[string]any{
		"run_id":       id,
		"steps":        steps,
		"step_total":   run.total,
		"failed_steps": failedSteps,
		"has_failure":  len(failedSteps) > 0,
	}
}
