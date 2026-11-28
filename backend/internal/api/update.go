package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/updater"
)

// ---------- 自更新(设置页「立即更新」) ----------

// updateState 是自更新任务的状态机(任务中心 id=self-update)。
// Started/Finished 供任务中心的创建/结束时间使用;Cancel 为真表示可取消
// (updater.Apply 全程走 ctx,取消后不会替换可执行文件)。
var updateState = struct {
	sync.Mutex
	Status   string `json:"status"` // idle / running / done / failed / cancelled
	Pct      int    `json:"pct"`
	Msg      string `json:"message"`
	Err      string `json:"error,omitempty"`
	Started  time.Time
	Finished time.Time
	Cancel   context.CancelFunc
}{Status: "idle"}

// applyUpdate 下载并替换可执行文件(需重启生效)。
// 同步阶段只做「有没有服务器在跑」的前置校验,下载/替换在后台任务里进行,
// 进度走 GET /api/update/status,取消走 POST /api/update/cancel。
func (h *Handler) applyUpdate(w http.ResponseWriter, r *http.Request) {
	for _, s := range h.svc.List() {
		if s.Running {
			writeErr(w, 400, "有服务器正在运行,请先停止所有服务器再更新。")
			return
		}
	}
	updateState.Lock()
	if updateState.Status == "running" {
		updateState.Unlock()
		writeErr(w, 400, "正在更新中,请稍候")
		return
	}
	// 20 分钟上限;cancel 同时作为用户取消入口(超时/取消都走 ctx)。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	updateState.Status, updateState.Pct, updateState.Msg, updateState.Err = "running", 0, "正在检查更新…", ""
	updateState.Started, updateState.Finished = time.Now(), time.Time{}
	updateState.Cancel = cancel
	updateState.Unlock()

	go func() {
		defer cancel()
		_, err := updater.Apply(ctx, func(pct int, msg string) {
			updateState.Lock()
			updateState.Pct, updateState.Msg = pct, msg
			updateState.Unlock()
		})
		updateState.Lock()
		defer updateState.Unlock()
		updateState.Cancel = nil
		updateState.Finished = time.Now()
		if err != nil {
			if ctx.Err() != nil {
				// 取消(下载/校验阶段)后不会替换可执行文件:明确标成 cancelled。
				updateState.Status, updateState.Err = "cancelled", ""
				updateState.Msg = "已取消更新"
				return
			}
			updateState.Status, updateState.Err = "failed", err.Error()
			updateState.Msg = "更新失败: " + err.Error()
			return
		}
		updateState.Status = "done"
	}()
	writeJSON(w, map[string]any{"ok": true, "started": true, "task_id": "self-update"})
}

// updateCancel 取消正在进行的自更新。
// updateCancel 取消正在进行的自更新。
// 已进入「替换可执行文件」阶段(pct>=95)时拒绝:此时文件已经改名完成,
// 强行取消只会让客户端处于半更新状态。
func (h *Handler) updateCancel(w http.ResponseWriter, r *http.Request) {
	updateState.Lock()
	if updateState.Status != "running" {
		updateState.Unlock()
		writeErr(w, 400, "当前没有正在进行的更新")
		return
	}
	if updateState.Pct >= 95 {
		updateState.Unlock()
		writeErr(w, 400, "更新已进入替换阶段,无法取消")
		return
	}
	c := updateState.Cancel
	updateState.Msg = "正在取消…"
	updateState.Unlock()
	if c == nil {
		writeErr(w, 400, "当前没有正在进行的更新")
		return
	}
	c()
	writeJSON(w, map[string]any{"ok": true, "cancelling": true})
}

// updateClear 清除自更新记录(仅在没有更新任务在跑时允许)。
func (h *Handler) updateClear(w http.ResponseWriter, r *http.Request) {
	updateState.Lock()
	defer updateState.Unlock()
	if updateState.Status == "running" {
		writeErr(w, 400, "更新正在进行中,无法清除记录")
		return
	}
	updateState.Status, updateState.Pct, updateState.Msg, updateState.Err = "idle", 0, "", ""
	updateState.Started, updateState.Finished, updateState.Cancel = time.Time{}, time.Time{}, nil
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) updateStatus(w http.ResponseWriter, r *http.Request) {
	updateState.Lock()
	defer updateState.Unlock()
	out := map[string]any{
		"status": updateState.Status, "pct": updateState.Pct,
		"message": updateState.Msg, "error": updateState.Err,
	}
	if !updateState.Started.IsZero() {
		out["started_at"] = updateState.Started.Unix()
	}
	if !updateState.Finished.IsZero() {
		out["finished_at"] = updateState.Finished.Unix()
	}
	out["cancel"] = updateState.Status == "running" && updateState.Cancel != nil && updateState.Pct < 95
	writeJSON(w, out)
}
