package api

import (
	"net/http"
	"strconv"
)

func (h *Handler) monitorSnapshot(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.mon.Get())
}

// monitorHistory 返回最近 N 秒的历史采样(整机 + 各服务器进程)。
func (h *Handler) monitorHistory(w http.ResponseWriter, r *http.Request) {
	seconds, _ := strconv.Atoi(r.URL.Query().Get("seconds"))
	sys, procs := h.mon.History(seconds)
	writeJSON(w, map[string]any{"system": sys, "servers": procs})
}
