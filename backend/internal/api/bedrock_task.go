package api

// 基岩版 BDS 的下载/开服走「后台任务 + 任务中心」:
//   - POST /api/bedrock/download  → 立即返回 started,进度看任务中心(id=bedrock-download);
//   - POST /api/servers(bedrock)  → 仍然等下载完成才返回(前端「下载并创建!」依赖
//     「返回即已就绪」),但下载过程同样登记进任务中心(id=bedrock-create-<名字>),
//     并且在任务中心取消后请求会立刻失败返回 —— 接口形状没变,只是多了可见/可取消。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/bedrock"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
)

// bedrockTaskID 是基岩版 BDS 下载任务的固定 ID(同时只允许一个下载任务)。
const bedrockTaskID = "bedrock-download"

// bedrockDownload 启动「BDS 服务端压缩包下载」后台任务。
//
// 立即返回 {"ok":true,"started":true,"task_id":"bedrock-download",...},进度/结果在
// 任务中心;本地已有压缩包时直接返回 {"ok":true,"existed":true,"file":...,"path":...}。
func (h *Handler) bedrockDownload(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Version string `json:"version"`
		Source  string `json:"source"`
	}
	_ = json.NewDecoder(r.Body).Decode(&p)
	version := strings.TrimSpace(p.Version)
	if version == "" {
		writeErr(w, 400, "缺少 bedrock_version")
		return
	}
	// 已有本地压缩包:秒回(老行为),不必占用任务中心。
	if path, ok := bedrock.Cached(h.cfg.Dir, version); ok {
		writeJSON(w, map[string]any{"ok": true, "existed": true,
			"file": "bedrock-server-" + version + ".zip", "path": path})
		return
	}
	source := p.Source
	task, err := h.startAsyncTask(bedrockTaskID, "install",
		"下载基岩版 BDS "+version, "", "正在准备下载…",
		func(ctx context.Context, t *asyncTask) (string, error) {
			res := bedrock.DownloadWithReporter(ctx, h.cfg.Dir, version, source,
				func(received, total int64) { t.setBytes("正在下载…", received, total) },
				func(msg string) { t.setDetail(msg) })
			if ok, _ := res["ok"].(bool); ok {
				detail := fmt.Sprintf("已下载 %v", res["file"])
				if src, _ := res["source_used"].(string); src != "" {
					detail += "(来源: " + src + ")"
				}
				if existed, _ := res["existed"].(bool); existed {
					detail = fmt.Sprintf("压缩包已存在,直接复用 %v", res["file"])
				}
				return detail, nil
			}
			if ctx.Err() != nil {
				return "", errTaskCancelled
			}
			return "", fmt.Errorf("%v", res["error"])
		})
	if err != nil {
		if errors.Is(err, errTaskBusy) {
			writeErr(w, 400, "已有基岩版服务端正在下载,请先在任务中心取消或等待完成。")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true,
		"task_id": task.id, "version": version,
		"file": "bedrock-server-" + version + ".zip",
	})
}

// createBedrockServer 下载 BDS 并解压成服务器目录(POST /api/servers 的 bedrock 分支)。
// 保持「返回即已就绪」的老语义:内部等待后台任务完成,但过程在任务中心可见、可取消。
func (h *Handler) createBedrockServer(ctx context.Context, name, version, source string) map[string]any {
	if name == "" {
		return map[string]any{"ok": false, "error": "缺少 name"}
	}
	if _, exists := h.svc.Get(name); exists {
		return map[string]any{"ok": false, "error": "已存在同名服务器"}
	}
	dir := h.svc.Dir(name)
	id := taskKey("bedrock-create", name)

	var (
		mu  sync.Mutex
		res map[string]any
		err error
	)
	task, serr := h.startAsyncTask(id, "install", "创建基岩版服务器 "+name, name,
		"正在准备基岩版服务端…",
		func(tctx context.Context, t *asyncTask) (string, error) {
			out, e := bedrock.PrepareServerDirWithProgress(tctx, h.cfg.Dir, dir, version, source,
				func(received, total int64) { t.setBytes("正在下载…", received, total) },
				func(msg string) { t.setDetail(msg) })
			mu.Lock()
			res, err = out, e
			mu.Unlock()
			if e != nil {
				if tctx.Err() != nil {
					return "", errTaskCancelled
				}
				return "", e
			}
			return fmt.Sprintf("基岩版服务端已就绪(%v)", out["bedrock_version"]), nil
		})
	if serr != nil {
		if errors.Is(serr, errTaskBusy) {
			// 上一次同名创建还在跑(或已被取消但尚未收尾):如实报错而不是并发写同一个目录。
			return map[string]any{"ok": false, "error": "该服务器的基岩版服务端正在下载中,请在任务中心查看进度。"}
		}
		return map[string]any{"ok": false, "error": serr.Error()}
	}
	task.wait()
	mu.Lock()
	out, e := res, err
	mu.Unlock()
	if e != nil {
		return map[string]any{"ok": false, "error": e.Error()}
	}
	rec := server.Record{
		Name: name, Type: "bedrock",
		Version:  fmt.Sprint(out["bedrock_version"]),
		CoreFile: "bedrock_server",
		JavaPath: "",
		MinMemMB: 0, MaxMemMB: 0,
		OutputDecode: "utf-8", InputEncode: "follow",
	}
	if err := h.svc.Create(rec); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "name": name, "server_type": "bedrock",
		"bedrock_version": out["bedrock_version"], "download_source": out["download_source"]}
}
