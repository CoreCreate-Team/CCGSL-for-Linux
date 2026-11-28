package api

// AI 自主执行的「任务中心投影」。
//
// 把**一轮 run** 投影成任务中心的**一条**任务:逐步展开仍由 AI 页的步骤列表负责,
// 任务中心只回答「AI 现在在干什么、能不能停」。
//
//   - 一轮 run 只出一条(不是每步一条):对用户来说一段自主执行就是"一件事",
//     逐步展开仍然由 AI 页负责,任务中心只回答「AI 现在在干什么、能不能停」;
//   - 运行中:kind=ai、progress=-1(不确定态,前端渲染成跑马灯)、取消走 POST /api/ai/stop;
//   - 终态:进「已执行」列表;**不给 clear_url** —— 能清掉这轮的只有 POST /api/ai/clear,
//     而它会把整个对话历史一起清掉,不能当"清除这一条记录"用;前端拿不到 clear_url
//     就不会渲染「清除记录」按钮(见 TasksPage.vue 的 clearUrl());
//   - 一轮纯聊天(一个工具步骤都没有、且已经结束)不算任务,不产生条目。

import (
	"fmt"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/ai"
)

// aiStopURL 是 AI 轮次的取消接口(POST,见 ai_run_routes.go 的 aiStop)。
const aiStopURL = "/api/ai/stop"

// aiTaskKind 是 AI 轮次在任务中心里的 kind。
const aiTaskKind = "ai"

// aiRunTaskView 把一轮 run 的快照投影成任务中心视图;ok=false 表示不产生条目。
func aiRunTaskView(info ai.RunTaskInfo) (TaskView, bool) {
	if info.ID == "" {
		return TaskView{}, false
	}
	// 没有工具步骤、又已经结束的一轮 = 只是聊了一句,不是"AI 执行的任务"。
	if !info.Busy && info.Steps == 0 {
		return TaskView{}, false
	}
	status := aiRunStatus(info)
	v := TaskView{
		ID: info.ID, Kind: aiTaskKind,
		Title:    aiRunTitle(info, status),
		Progress: aiRunProgress(status),
		Status:   status,
		Detail:   aiRunDetail(info, status),
		Created:  info.Started,
		Finished: info.Finished,
	}
	if status == "running" {
		v.Cancel = true
		v.CancelURL = aiStopURL
	}
	return v, true
}

// aiRunStatus 把 run 快照归一成任务中心的状态词表(running/done/failed/cancelled)。
func aiRunStatus(info ai.RunTaskInfo) string {
	switch {
	case info.Busy:
		return "running"
	case info.Stopped:
		return "cancelled"
	// 一步都没成功、且有失败:这一轮是真没做成,别记成「已完成」。
	case info.Failed > 0 && info.Done == 0:
		return "failed"
	default:
		return "done"
	}
}

// aiRunProgress 返回任务中心进度:运行中是**不确定态**(-1,前端渲染成跑马灯),
// 因为 AI 还要走几步由模型自己决定,编一个假的百分比只会骗人;终态统一 100。
func aiRunProgress(status string) float64 {
	if status == "running" {
		return -1
	}
	return 100
}

// aiRunTitle 生成任务标题:把「第几步」写进标题,让任务中心一眼能看出 AI 还在推进。
// 步骤总数由模型决定(无法预知),所以只报"已产生的步骤数"。
func aiRunTitle(info ai.RunTaskInfo, status string) string {
	switch status {
	case "running":
		return fmt.Sprintf("AI 正在执行(第 %d 步)", info.Steps)
	case "cancelled":
		return fmt.Sprintf("AI 执行已停止(共 %d 步)", info.Steps)
	case "failed":
		return fmt.Sprintf("AI 执行失败(%d 步中 %d 步失败)", info.Steps, info.Failed)
	default:
		return fmt.Sprintf("AI 执行完成(共 %d 步)", info.Steps)
	}
}

// aiRunDetail 生成详情行:用户需求摘要 + 当前/最近一步的中文标题。
func aiRunDetail(info ai.RunTaskInfo, status string) string {
	parts := make([]string, 0, 2)
	if req := strings.TrimSpace(info.Request); req != "" {
		parts = append(parts, "需求: "+req)
	}
	if step := strings.TrimSpace(info.StepTitle); step != "" {
		label := "最近一步: "
		if status == "running" && info.StepStatus == "running" {
			label = "正在执行: "
		}
		parts = append(parts, label+step)
	}
	return strings.Join(parts, " · ")
}

// aiRunTasks 返回 AI 轮次投影出的任务视图(0 或 1 条)。
func (h *Handler) aiRunTasks() []TaskView {
	if h.ai == nil {
		return nil
	}
	info, ok := h.ai.RunTask()
	if !ok {
		return nil
	}
	if v, ok := aiRunTaskView(info); ok {
		return []TaskView{v}
	}
	return nil
}
