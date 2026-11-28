package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/ai"
)

// ---- AI 服务器助手 ----

// writeAIGateErr 把官方通道三段闸门的 `Ready()` 错误写成 **409 + 可执行原因**。
//
// 除了前端唯一读取的 `error` 字段(旧键,逐字不变),**加法式**再带上"为什么被拦"的
// 机器码与模式/池子状态(与 /api/ai/state 的 provider 段同名同义):
//
//   - `code`:ai_quota_exhausted(账号自己的额度用尽)/ anon_pool_exhausted(当日公共额度
//     用尽)/ ai_service_degraded(官方服务侧)/ ai_credential_missing / ai_login_required /
//     ai_terms_required … —— **两档额度用尽的 code 必须不同**(处置相反);
//   - `mode` / `anon_state` / `anonymous` / `blocks_new_chat` / `state` / `pool`:
//     让**状态缓存是冷的**客户端(刚启动、还没读过 /api/ai/state)也能如实渲染 ——
//     池子用尽要"等 00:00 重置或登录升级",账号额度用尽才是"额度用完、可配置自己的 API"。
//
// 全部是**非秘密**状态(ProviderStatus 从不回密钥),也不改变既有字段的含义。
func (h *Handler) writeAIGateErr(w http.ResponseWriter, err error) {
	payload := map[string]any{"error": err.Error()}
	if code := ai.ErrorCode(err); code != "" {
		payload["code"] = code
	}
	// 模式相关字段直接取状态面那一份(同一判据、同一名字):这里**不**另建一套推导,
	// 否则 409 与 /api/ai/state 迟早会说两句话。
	st := h.ai.ProviderStatus()
	for _, k := range []string{"mode", "anon_state", "anonymous", "blocks_new_chat", "state", "pool"} {
		if v, ok := st[k]; ok {
			payload[k] = v
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(payload)
}

// writeAIBusyErr 是「上一轮还在跑」的**如实拒绝**:409 + code=ai_busy。
// 与 writeAIGateErr 同一个 content-type,但**只带** error/code 两个键 —— 这不是三段闸门,
// 不携带模式/额度字段(与 /api/ai/state 的 provider 段无关)。
func (h *Handler) writeAIBusyErr(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": ai.ErrBusy.Error(), "code": "ai_busy"})
}

func (h *Handler) aiState(w http.ResponseWriter, r *http.Request) {
	hist, busy, op, plan := h.ai.SnapshotWithPlan()
	// provider:前端据此显示「未配置 AI 服务 + 前往设置」的可行动引导(不含 Key 本身)。
	writeJSON(w, map[string]any{"history": hist, "busy": busy, "op": op, "plan": plan, "provider": h.ai.ProviderStatus()})
}

// aiPlan 处理 AI 开服方案卡的同意/放弃。
func (h *Handler) aiPlan(w http.ResponseWriter, r *http.Request) {
	var p struct {
		ID      string `json:"id"`
		Approve bool   `json:"approve"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.ID == "" {
		writeErr(w, 400, "缺少 id")
		return
	}
	if p.Approve {
		h.ai.ApprovePlan(p.ID)
	} else {
		h.ai.RejectPlan(p.ID)
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) aiSend(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Message string `json:"message"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.Message == "" {
		writeErr(w, 400, "缺少 message")
		return
	}
	// 官方通道的三段闸门(凭据 → 额度 → 条款)在这里先问一遍:不可用时 409 + 可执行的中文原因
	// (桌面端 startChat 的同一套判据;返回 ok 只会让前端以为已经发出去了)。
	if err := h.ai.Ready(); err != nil {
		h.writeAIGateErr(w, err)
		return
	}
	// 上一轮还在跑时**如实拒绝**(409 + code=ai_busy),而不是回 ok:true 再把消息丢掉。
	// 这一段仍**不排队**:客户端拿着这个码自己决定何时重发。
	switch err := h.ai.Send(p.Message); {
	case err == nil:
		writeJSON(w, map[string]any{"ok": true})
	case errors.Is(err, ai.ErrBusy):
		h.writeAIBusyErr(w)
	case errors.Is(err, ai.ErrEmptyMessage):
		writeErr(w, 400, "缺少 message")
	default:
		// Ready() 之后闸门又变了一次(竞态):与上面同形的 409。
		h.writeAIGateErr(w, err)
	}
}

// aiTerms 记录《CCGSL AI服务条款》已接受(桌面端 AI 开服页「接受并继续」的服务端那一半)。
// 设置页也可以通过 POST /api/settings 写同一个键;这条路由让 AI 页可以原地接受。
func (h *Handler) aiTerms(w http.ResponseWriter, r *http.Request) {
	if err := h.ai.AcceptTerms(); err != nil {
		writeErr(w, 500, "保存条款接受状态失败")
		return
	}
	writeJSON(w, map[string]any{"ok": true, "accepted": true})
}

func (h *Handler) aiAnalyze(w http.ResponseWriter, r *http.Request) {
	var p struct {
		ServerName string `json:"server_name"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.ServerName == "" {
		writeErr(w, 400, "缺少 server_name")
		return
	}
	if _, ok := h.svc.Get(p.ServerName); !ok {
		writeErr(w, 404, "服务器不存在: "+p.ServerName)
		return
	}
	if err := h.ai.Ready(); err != nil {
		h.writeAIGateErr(w, err)
		return
	}
	h.ai.AnalyzeServer(p.ServerName)
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) aiOp(w http.ResponseWriter, r *http.Request) {
	var p struct {
		ID      string `json:"id"`
		Approve bool   `json:"approve"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.ID == "" {
		writeErr(w, 400, "缺少 id")
		return
	}
	if p.Approve {
		h.ai.ApproveOp(p.ID)
	} else {
		h.ai.RejectOp(p.ID)
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) aiClear(w http.ResponseWriter, r *http.Request) {
	h.ai.Clear()
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) aiTest(w http.ResponseWriter, r *http.Request) {
	if err := h.ai.Test(); err != nil {
		// 与 /api/ai/send 的闸门**同一批失败**也要能机器分支:502 与 `error` 正文逐字不变,
		// 只**加法式**补一个 `code`(anon_disabled / ai_unavailable / ai_login_required …)。
		if code := ai.ErrorCode(err); code != "" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "code": code})
			return
		}
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) aiEvents(w http.ResponseWriter, r *http.Request) {
	ch := h.ai.Subscribe(r.Context())
	sseContentHeaders(w)
	flusher, _ := w.(http.Flusher)
	s := sseStream{w: w, flusher: flusher}
	// 先补当前快照
	if hist, busy, op := h.ai.Snapshot(); true {
		snap := map[string]any{"kind": "snapshot", "data": map[string]any{"history": hist, "busy": busy, "op": op}}
		if !s.data(snap) {
			return
		}
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if !s.data(ev) {
				return
			}
		}
	}
}
