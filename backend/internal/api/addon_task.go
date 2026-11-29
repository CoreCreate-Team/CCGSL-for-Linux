package api

// 模组/插件安装与 SteamCMD 安装走后台任务(任务中心 kind=install,可取消):
//   - POST /api/addons/install → id=addon-<服务器名>
//   - POST /api/steam/install  → id=steam-install
//
// 接口行为变更(同步 → 异步):
//   - /api/addons/install:仍返回 {"ok":true,"file":"<文件名>","dest":"<目标路径>"},
//     但「下载」在后台继续;新增 started/async/task_id 字段。ModsPage 的提示仍然正确,
//     只是完成时间点从「响应返回」变成「任务中心里该任务变已完成」。
//   - /api/steam/install:已有 SteamCMD 时保持老语义直接返回 installed=true;
//     否则返回 {"ok":true,"started":true,"steamcmd_installed":false,...},
//     前端每秒轮询的 /api/steam/status 会在装完后自动把状态改回已安装。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
)

// installAddon 启动「模组/插件下载安装」后台任务。
// 解析下载地址(Modrinth/Hangar 元数据,很快)仍在请求里同步做:
// 解析失败必须让前端立刻看到原因,而且前端要用返回的文件名显示安装结果。
//
// 请求体两个可选字段(缺省时行为不变):
//   - loader:fabric/forge/neoforge/paper/spigot/purpur/velocity… 决定上游按哪个
//     加载器过滤文件,并决定落到 mods/ 还是 plugins/。前端没传时按服务器类型推断。
//   - version_key:指定发布版本(Modrinth release id / Hangar 版本名 / CurseForge file id),
//     空 = 自动选该组合下最新的一版。
//
// source 拆成独立分支:CurseForge 与 Modrinth/Hangar 的项目 ID 与文件接口完全不同,
// 不能落到同一个分支里。
func (h *Handler) installAddon(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Source     string `json:"source"`
		ID         string `json:"id"`
		MCVersion  string `json:"mc_version"`
		Server     string `json:"server_name"`
		MCIM       bool   `json:"mcim"`        // 与搜索页「MCIM 翻译/加速」一致:优先走国内镜像
		Loader     string `json:"loader"`      // 加载器(fabric/forge/paper/…);空 = 按服务器类型推断
		VersionKey string `json:"version_key"` // 指定发布版本;空 = 该组合下最新
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.ID == "" || p.Server == "" {
		writeErr(w, 400, "参数缺失")
		return
	}
	rec, ok := h.svc.Get(p.Server)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+p.Server)
		return
	}
	prefer := mods.PreferAuto
	if p.MCIM {
		prefer = mods.PreferMirror
	}
	// 加载器:前端显式选择的优先;没传时按服务器类型推断 —— 这样旧前端与
	// MCP 调用方也不会再把 Fabric 模组装进 Paper 服的 plugins/ 里。
	loader := mods.NormalizeLoader(p.Loader)
	if loader == "" {
		loader = mods.LoaderForServerType(rec.Type)
	}
	dirName := mods.DirForLoader(loader, rec.Type)
	mcVersion := strings.TrimSpace(p.MCVersion)
	if mcVersion == "" {
		mcVersion = rec.Version
	}
	source := strings.ToLower(strings.TrimSpace(p.Source))
	if source == "" {
		source = "modrinth"
	}
	if source == "hangar" && dirName != "plugins" {
		writeErr(w, 400, "Hangar 资源需要兼容的插件加载器，请选择支持插件的服务器或插件加载器。")
		return
	}
	var fileURL, fileName string
	var err error
	var modInstall mods.ModInstall
	withDependencies := dirName == "mods" && (source == "modrinth" || source == "curseforge")
	apiKey := ""
	if source == "curseforge" {
		apiKey = h.curseForgeKey()
	}
	switch {
	case withDependencies:
		modInstall, err = mods.ResolveModInstall(r.Context(), mods.ModInstallRequest{
			Source: source, ProjectID: p.ID, MCVersion: mcVersion, Loader: loader,
			VersionKey: p.VersionKey, Prefer: prefer, CurseForgeKey: apiKey,
		})
		fileName = modInstall.FileName()
	case source == "hangar":
		fileURL, fileName, err = mods.HangarFileFor(r.Context(), p.ID, mcVersion, loader, p.VersionKey)
	case source == "curseforge":
		fileURL, fileName, err = mods.CurseForgeFile(r.Context(), p.ID, mcVersion, loader, p.VersionKey, apiKey)
	case source == "modrinth":
		fileURL, fileName, err = mods.ModrinthFileFor(r.Context(), p.ID, mcVersion, loader, p.VersionKey, prefer)
	default:
		writeErr(w, 400, fmt.Sprintf("暂不支持的资源来源 %q:目前支持 modrinth / hangar / curseforge。", p.Source))
		return
	}
	if err == nil {
		fileName, err = mods.SafeAddonFileName(fileName)
	}
	if err != nil {
		writeErr(w, 502, "解析文件失败: "+err.Error())
		return
	}
	serverDir := h.svc.Dir(p.Server)
	// 目标路径可以提前算出来(与 mods.InstallTo 完全一致),让老前端立刻拿到 dest。
	dest := filepath.Join(serverDir, dirName, fileName)
	id := taskKey("addon", p.Server)
	title := "安装模组 " + fileName
	if dirName == "plugins" {
		title = "安装插件 " + fileName
	}
	task, err := h.startAsyncTask(id, "install", title, p.Server, "正在连接下载源…",
		func(ctx context.Context, t *asyncTask) (string, error) {
			result := mods.ModInstallResult{File: fileName}
			var installErr error
			if withDependencies {
				t.setDetail("正在检查必需前置…")
				result, installErr = modInstall.Install(ctx, serverDir,
					func(file string, received, total int64) {
						t.setBytes("正在下载 "+file, received, total)
					},
					func() bool { return t.beginNonCancellablePhase(ctx) })
			} else {
				_, installErr = mods.InstallTo(ctx, serverDir, dirName, fileURL, fileName,
					func(received, total int64) { t.setBytes("正在下载…", received, total) })
			}
			if installErr != nil {
				if ctx.Err() != nil {
					return "", errTaskCancelled
				}
				return "", installErr
			}
			detail := "已安装: " + result.File
			if result.AlreadyInstalled {
				detail = "已存在: " + result.File
			}
			if added := result.Dependencies; len(added) > 0 {
				detail += fmt.Sprintf("(已补齐 %d 个前置: %s；重启服务器生效)", len(added), strings.Join(added, "、"))
			} else if !result.AlreadyInstalled {
				detail += "(重启服务器生效)"
			}
			return detail, nil
		})
	if err != nil {
		if errors.Is(err, errTaskBusy) {
			writeErr(w, 400, "该服务器有安装任务正在进行中,请到任务中心查看进度。")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": id, "run_id": task.runID(),
		"dest": dest, "file": fileName, "loader": loader, "dir": dirName,
		"version_key": p.VersionKey,
	})
}

// steamInstall 启动「SteamCMD 安装」后台任务。
func (h *Handler) steamInstall(w http.ResponseWriter, r *http.Request) {
	// 已装好:保持老语义直接返回(不占任务中心)。
	if h.steam.Ready() {
		writeJSON(w, map[string]any{"ok": true, "steamcmd_installed": true})
		return
	}
	if _, err := h.startAsyncTask("steam-install", "install", "安装 SteamCMD", "",
		"正在连接 Steam 官方 CDN…",
		func(ctx context.Context, t *asyncTask) (string, error) {
			e := h.steam.InstallWithProgress(ctx, func(received, total int64) {
				t.setBytes("正在下载…", received, total)
			})
			if e != nil {
				if ctx.Err() != nil {
					return "", errTaskCancelled
				}
				return "", e
			}
			t.setDetail("正在校验…")
			if !h.steam.Ready() {
				return "", errors.New("SteamCMD 自更新完成后未能确认就绪")
			}
			return "SteamCMD 安装完成: " + h.steam.SteamCmdDir(), nil
		}); err != nil {
		if errors.Is(err, errTaskBusy) {
			writeErr(w, 400, "SteamCMD 正在安装中,请到任务中心查看进度。")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": "steam-install",
		"steamcmd_installed": false, "steamcmd_dir": h.steam.SteamCmdDir(),
	})
}
