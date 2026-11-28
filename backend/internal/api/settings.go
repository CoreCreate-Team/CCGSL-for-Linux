package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
)

// getSettings keeps the theme and language settings available to every logged-in
// user. Only an administrator can read the complete configuration.
func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFrom(r); ok && u.Role == auth.RoleAdmin {
		writeJSON(w, h.cfg.Snapshot())
		return
	}
	writeJSON(w, h.cfg.RedactedSnapshot())
}

func (h *Handler) setSettings(w http.ResponseWriter, r *http.Request) {
	var patch map[string]map[string]any
	if json.NewDecoder(r.Body).Decode(&patch) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	normalized := make(map[string]map[string]any, len(patch))
	for group, keys := range patch {
		group = strings.TrimSpace(group)
		for key, value := range keys {
			if normalized[group] == nil {
				normalized[group] = make(map[string]any, len(keys))
			}
			normalized[group][strings.TrimSpace(key)] = value
		}
	}
	if err := h.cfg.Apply(normalized); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法保存配置，请检查数据目录和配置文件。")
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
