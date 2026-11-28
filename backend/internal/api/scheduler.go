package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/sched"
)

// ---- 计划任务 ----

func (h *Handler) listTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"tasks": orEmpty(h.sched.Views(r.URL.Query().Get("server")))})
}

func (h *Handler) addTask(w http.ResponseWriter, r *http.Request) {
	var t sched.Task
	if json.NewDecoder(r.Body).Decode(&t) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	created, err := h.sched.Add(t)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": created.ID, "tasks": h.sched.Views("")})
}

func (h *Handler) updateTask(w http.ResponseWriter, r *http.Request) {
	var t sched.Task
	if json.NewDecoder(r.Body).Decode(&t) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	if err := h.sched.Update(r.PathValue("id"), t); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "tasks": h.sched.Views("")})
}

func (h *Handler) deleteTask(w http.ResponseWriter, r *http.Request) {
	if err := h.sched.Delete(r.PathValue("id")); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "tasks": h.sched.Views("")})
}

func (h *Handler) setTaskEnabled(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Enabled *bool `json:"enabled"`
	}
	decoder := json.NewDecoder(r.Body)
	if decoder.Decode(&p) != nil || p.Enabled == nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	// 必须是一个完整 JSON 文档,合法对象后追加内容也不能改变任务状态。
	if decoder.Decode(&struct{}{}) != io.EOF {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	if err := h.sched.SetEnabled(r.PathValue("id"), *p.Enabled); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "tasks": h.sched.Views("")})
}

// importTasks 导入计划任务(导出为 GET /api/scheduler?server=xxx 的 tasks 数组)。
func (h *Handler) importTasks(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Server  string       `json:"server_name"`
		Replace bool         `json:"replace"`
		Tasks   []sched.Task `json:"tasks"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	n, err := h.sched.Import(p.Server, p.Tasks, p.Replace)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "imported": n, "tasks": h.sched.Views("")})
}
