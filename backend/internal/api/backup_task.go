package api

// 备份/恢复走后台任务并登记进任务中心(kind=backup),可取消(context 取消):
// 接口行为变更(同步 → 异步):
//   - POST /api/servers/{name}/backup:仍返回 {"ok":true,"backup":"<最终文件名>"},
//     但「backup」是后端已经算好的文件名,打包在后台继续;此外新增
//     started/async/task_id 三个字段。老前端的「已备份: <文件名>」提示依然正确。
//   - POST /api/backups/{name}/restore:校验完备份文件存在后立即返回
//     {"ok":true,"started":true,"task_id":...}。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/backup"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
)

// backupServer 启动「整包备份 / 备份存档」后台任务(任务中心 id=backup-<服务器名>)。
func (h *Handler) backupServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := h.svc.Get(name); !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	// saves=true 时只备份世界存档(对齐 Windows「备份存档」)。
	var p struct {
		Saves bool `json:"saves"`
	}
	_ = json.NewDecoder(r.Body).Decode(&p)

	serverDir := h.svc.Dir(name)
	at := time.Now()
	// 文件名在这里就定下来:异步之后前端仍然能立刻显示「已备份: <名字>」。
	fileName := backup.BackupName(name, p.Saves, at)
	title := "备份服务器 " + name
	if p.Saves {
		title = "备份存档 " + name
	}
	id := taskKey("backup", name)
	_, err := h.startAsyncTask(id, "backup", title, name, "正在扫描服务器目录…",
		func(ctx context.Context, t *asyncTask) (string, error) {
			prog := func(done, total int64, current string) {
				if total > 0 {
					t.setProgress(float64(done) * 100 / float64(total))
					t.setDetail(fmt.Sprintf("正在打包 %s / %s", humanMB(done), humanMB(total)))
					return
				}
				t.setDetail(fmt.Sprintf("正在打包 %s", humanMB(done)))
			}
			var dest string
			var e error
			if p.Saves {
				dest, e = backup.CreateSavesAt(ctx, serverDir, h.cfg.Dir, name,
					backup.LevelName(serverDir), at, prog)
			} else {
				dest, e = backup.CreateAt(ctx, serverDir, h.cfg.Dir, name, at, prog)
			}
			if e != nil {
				if ctx.Err() != nil {
					return "", errTaskCancelled
				}
				return "", e
			}
			return "已备份: " + filepath.Base(dest), nil
		})
	if err != nil {
		if errors.Is(err, server.ErrDirectoryBusy) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeErr(w, 400, "该服务器的备份任务正在进行中,请到任务中心查看进度。")
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": id,
		"backup": fileName, "saves_only": p.Saves,
	})
}

// restoreBackup 启动「恢复备份」后台任务(任务中心 id=restore-<服务器名>)。
// 备份文件不存在等可立即判定的错误仍然同步返回,避免异步之后前端拿不到失败原因。
func (h *Handler) restoreBackup(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Server string `json:"server_name"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := decoder.Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体解析失败")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeErr(w, http.StatusBadRequest, "请求体只能包含一个 JSON 对象")
		return
	}
	if p.Server == "" {
		writeErr(w, 400, "缺少 server_name")
		return
	}
	if _, ok := h.svc.Get(p.Server); !ok {
		writeErr(w, 404, "服务器不存在: "+p.Server)
		return
	}
	name := r.PathValue("name")
	src, pathErr := backup.BackupPath(h.cfg.Dir, name)
	if pathErr != nil {
		writeErr(w, 400, "路径非法")
		return
	}
	if st, err := os.Stat(src); err != nil || st.IsDir() {
		writeErr(w, 404, "备份不存在: "+name)
		return
	}
	// Reserve before returning/starting the worker. A handler-only IsRunning
	// check would race with Start and queued automatic restarts.
	serverDir, release, reserveErr := h.svc.AcquireStoppedDirectory(p.Server, "恢复备份")
	if reserveErr != nil {
		writeErr(w, http.StatusConflict, reserveErr.Error())
		return
	}
	id := taskKey("restore", p.Server)
	_, err := h.startAsyncTaskReserved(id, "backup", "恢复备份到 "+p.Server, p.Server,
		"正在准备恢复…",
		func(ctx context.Context, t *asyncTask) (string, error) {
			defer release()
			e := backup.RestoreCtx(ctx, serverDir, h.cfg.Dir, name,
				func(done, total int64, current string) {
					if current == backup.RestoreCommitPhase {
						if t.beginNonCancellablePhase(ctx) {
							t.setDetail("正在提交恢复…")
						}
						return
					}
					if total > 0 {
						t.setProgress(float64(done) * 100 / float64(total))
						t.setDetail(fmt.Sprintf("正在恢复 %s / %s", humanMB(done), humanMB(total)))
						return
					}
					t.setDetail(fmt.Sprintf("正在恢复 %s", humanMB(done)))
				})
			if e != nil {
				return "", localRestoreTaskError(t, e)
			}
			return "已恢复备份: " + name, nil
		})
	if err != nil {
		release()
		writeErr(w, 400, "该服务器的恢复任务正在进行中,请到任务中心查看进度。")
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": id,
		"backup": name, "server_name": p.Server,
	})
}

func localRestoreTaskError(t *asyncTask, err error) error {
	if backup.RestoreOriginalPreserved(err) &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		t.setCancelNote("原世界已完整保留")
		return errTaskCancelled
	}
	// Do not use ctx.Err or wrap a rollback failure with a cancellation cause:
	// the original directory may require manual recovery and must remain failed.
	return fmt.Errorf("%s", err)
}
