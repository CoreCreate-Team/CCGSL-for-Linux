package api

import (
	"errors"
	"net/http"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/backup"
)

// ---- 备份(见 backup_task.go:备份/恢复已改为后台任务) ----

func (h *Handler) listBackups(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"backups": orEmpty(backup.List(h.cfg.Dir))})
}

func (h *Handler) deleteBackup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := backup.Delete(h.cfg.Dir, name)
	switch {
	case err == nil:
		writeJSON(w, map[string]any{"ok": true})
	case errors.Is(err, backup.ErrBackupNotFound):
		writeErr(w, 404, "备份不存在: "+name)
	case errors.Is(err, backup.ErrInvalidPath):
		writeErr(w, 400, "路径非法")
	default:
		writeErr(w, 500, "删除备份失败")
	}
}
