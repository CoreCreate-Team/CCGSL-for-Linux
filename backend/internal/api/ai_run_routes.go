package api

import (
	"encoding/json"
	"net/http"
)

// AI 自主执行的三个新端点(停止 / 续跑 / 步骤状态)。
//
// 由 routes_features.go 的 featureRoutes() 显式登记(见那里的说明):api.go 是并行
// 开发中的公共文件,新路由不往里加。这三个 pattern 与 api.go 里既有的 /api/ai/* 不重复,
// 不会触发 ServeMux 的重复注册 panic。
func aiRunRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("POST /api/ai/stop", h.aiStop)
	mux.HandleFunc("POST /api/ai/resume", h.aiResume)
	mux.HandleFunc("GET /api/ai/run", h.aiRun)
	// 条款接受(桌面端 AI 开服页「接受并继续」)。加在**本文件**而不是
	// routes_features.go:那是并行开发中的公共登记表,新 AI 路由一律加在这里。
	mux.HandleFunc("POST /api/ai/terms", h.aiTerms)
}

// aiStop 停止当前这一轮自主执行。
//
// 语义:取消进行中的模型请求与工具调用;已完成的步骤保留、未开始的步骤不再执行。
// 返回 stopped=false 表示当前没有正在执行的轮次 —— 前端据此把「停止」按钮收起来,
// 而不是留一个点了没反应的死按钮。
func (h *Handler) aiStop(w http.ResponseWriter, r *http.Request) {
	stopped := h.ai.Stop()
	writeJSON(w, map[string]any{"ok": true, "stopped": stopped})
}

// aiResume 处理「重试失败的步骤 / 继续剩余 / 放弃」里的前两项。
//
//	mode=retry    原样重放上次失败的步骤,再把结果交给模型继续
//	mode=continue 直接让模型带着已有结果继续
//
// approve=false(放弃)不走这里:前端只是把失败处理条收起来,后端无需状态变更。
func (h *Handler) aiResume(w http.ResponseWriter, r *http.Request) {
	var p struct {
		RunID string `json:"run_id"`
		Mode  string `json:"mode"`
	}
	_ = json.NewDecoder(r.Body).Decode(&p)
	if !h.ai.Resume(p.RunID, p.Mode) {
		writeErr(w, 409, "当前没有可续跑的执行(可能已经结束或正在执行中)。")
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// aiRun 返回当前/最近一轮的步骤快照(前端刷新或切页后恢复进度显示)。
func (h *Handler) aiRun(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.ai.RunStatus())
}
