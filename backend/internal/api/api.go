// Package api 提供 Web UI 使用的 REST API + SSE 控制台流。
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/ai"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/download"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/modpack"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/monitor"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/sched"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/updater"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

const (
	// serverLogTailBytes 是 GET /api/servers/{name}/log 的尾部字节数上限(256KB):
	// 够看清崩溃栈,又不至于让一次请求把整个日志读进内存。
	serverLogTailBytes = 256 * 1024
	// defaultMinMemMB / defaultMaxMemMB 是自动创建服务器记录时的内存缺省值
	// (仅在调用方没给 min_memory/max_memory 时使用;单位 MB)。
	defaultMinMemMB = 1024
	defaultMaxMemMB = 2048
	// maxUploadFormMemory 是上传接口在内存里保留的表单上限(256MB),超出部分落临时文件。
	maxUploadFormMemory = 256 << 20
	// importDefaultMinMemMB / importDefaultMaxMemMB 是「导入服务器」登记的记录缺省值
	// (比新建服务器宽:导入的整合包/大型服通常要更多内存,单位 MB)。
	importDefaultMinMemMB = 1024
	importDefaultMaxMemMB = 4096
)

type Handler struct {
	cfg     *config.Config
	svc     *server.Manager
	dl      *download.Manager
	ai      *ai.Session
	sched   *sched.Scheduler
	steam   *steam.Manager
	mon     *monitor.Manager
	modpack *modpack.Manager
	// javaInstall 是 Java 一键安装的后台任务状态机(见 java_install.go)。
	javaInstall *javaInstallState
	// tasks 是 API 层长任务(基岩版下载/备份/恢复/模组安装/SteamCMD 安装)的注册表,
	// 见 tasks_async.go;任务中心按它投影,并给出统一的取消/清除入口。
	tasks *taskBus
	// OnMCPToken MCP 令牌变化回调(由 main 注入,同步给鉴权门禁)。
	OnMCPToken func(token string)
}

func New(cfg *config.Config, svc *server.Manager, dl *download.Manager, sess *ai.Session, sch *sched.Scheduler, sm *steam.Manager, mon *monitor.Manager, mp *modpack.Manager) *Handler {
	if svc != nil {
		guard := func(_ string, dir string) (func(), error) {
			_, release, err := svc.AcquireDirectoryPathOperation(dir, "写入服务器文件")
			return release, err
		}
		if dl != nil {
			dl.SetDirectoryGuard(guard)
		}
		if sm != nil {
			sm.SetDirectoryGuard(guard)
			sm.SetDirectInstallGuard(func(name string, game steam.Game) (string, func(), error) {
				dir, release, err := svc.AcquireStoppedDirectory(name, "独立部署")
				if err != nil {
					return "", nil, err
				}
				rec, exists := svc.Get(name)
				if !exists || !steam.MatchesDirectInstallRecord(game, rec.Type, rec.Version, rec.CoreFile) {
					release()
					return "", nil, fmt.Errorf("目标服务器启动方式已变化，请重新选择服务器")
				}
				return dir, release, nil
			})
		}
		if mp != nil {
			mp.SetDirectoryGuard(guard)
		}
	}
	return &Handler{cfg: cfg, svc: svc, dl: dl, ai: sess, sched: sch, steam: sm, mon: mon, modpack: mp,
		javaInstall: newJavaInstallState(), tasks: newTaskBus()}
}

// orEmpty 保证 JSON 输出为空数组而不是 null(前端按数组处理)。
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Register 挂载 /api/* 路由。
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		// os/arch 是本进程实际运行的平台(runtime.GOOS/GOARCH),供系统报告与故障排查使用。
		// update_source 是**内置**更新源的一行展示文字(设置页只读展示用):它由
		// version 里的常量拼出来,所以界面文字与实际请求的地址不可能不一致 ——
		// 前端不自己写死字符串,免得改源时只改了后端。
		//
		// pid/instance_id/started_at 是**进程身份**:重启(re-exec)后 PID 不变,所以
		// 界面判断"真的重启过"只能靠 instance_id(每次启动/每次 execve 都会变,见
		// restart.go);listener_inherited 说明这次启动复用了上一代进程交接的监听 socket
		// (端口没断过),restarted_from 记录上一代 PID —— 三条都是可核对的证据,不是猜测。
		writeJSON(w, map[string]any{
			"ok": true, "name": version.Name, "version": version.Version,
			"os": runtime.GOOS, "arch": runtime.GOARCH,
			"update_source":      updater.BuiltinSourceLabel(),
			"pid":                os.Getpid(),
			"instance_id":        instanceID,
			"started_at":         instanceBootAt.Unix(),
			"listener_inherited": listenerInherited,
			"restarted_from":     restartedFromPID,
		})
	})
	// 关于页:版本更新检查 / 系统报告 / MCP 令牌重置。
	mux.HandleFunc("GET /api/update/check", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, updater.Check(r.Context()))
	})
	mux.HandleFunc("GET /api/system/report", h.systemReport)
	mux.HandleFunc("GET /api/system/logs", h.logsInfo)
	mux.HandleFunc("POST /api/system/startup", h.setStartup)
	mux.HandleFunc("GET /api/system/startup", h.startupStatus)
	// 重启:先回 200,再由应用自己完成(re-exec / systemd / spawn,见 restart.go)。
	mux.HandleFunc("POST /api/system/restart", h.restartSystem)
	mux.HandleFunc("GET /api/system/restart/status", h.restartStatus)
	mux.HandleFunc("POST /api/update/apply", h.applyUpdate)
	mux.HandleFunc("GET /api/update/status", h.updateStatus)
	mux.HandleFunc("POST /api/update/cancel", h.updateCancel)
	mux.HandleFunc("POST /api/update/clear", h.updateClear)
	mux.HandleFunc("POST /api/mcp/token", h.regenerateMCPToken)
	mux.HandleFunc("GET /api/cores", h.listCores)
	mux.HandleFunc("GET /api/cores/{type}/versions", h.listVersions)
	mux.HandleFunc("GET /api/cores/{type}/versions/{ver}/builds", h.listBuilds)
	mux.HandleFunc("GET /api/servers", h.listServers)
	mux.HandleFunc("POST /api/servers", h.createServer)
	mux.HandleFunc("GET /api/servers/detect-folder", h.detectFolder)
	mux.HandleFunc("POST /api/servers/import", h.importServer)
	mux.HandleFunc("POST /api/servers/import-zip", h.importZipServer)
	mux.HandleFunc("DELETE /api/servers/{name}", h.deleteServer)
	mux.HandleFunc("POST /api/servers/{name}/start", h.startServer)
	mux.HandleFunc("POST /api/servers/{name}/stop", h.stopServer)
	mux.HandleFunc("POST /api/servers/{name}/kill", h.killServer)
	mux.HandleFunc("GET /api/servers/{name}/runtime", h.serverRuntime)
	mux.HandleFunc("GET /api/servers/{name}/dir", h.serverDirInfo)
	mux.HandleFunc("POST /api/servers/{name}/command", h.sendCommand)
	mux.HandleFunc("GET /api/servers/events", h.serversEvents)
	mux.HandleFunc("GET /api/servers/{name}/events", h.serverEvents)
	mux.HandleFunc("GET /api/servers/{name}/log", h.serverLog)
	mux.HandleFunc("GET /api/settings", h.getSettings)
	mux.HandleFunc("POST /api/settings", h.setSettings)
	// 下载任务
	mux.HandleFunc("GET /api/downloads", h.listDownloads)
	// 单条 SSE 覆盖全部下载任务(下载页用它,替代每任务一条连接)。
	mux.HandleFunc("GET /api/downloads/events", h.downloadsEvents)
	mux.HandleFunc("GET /api/downloads/records", h.listDownloadRecords)
	mux.HandleFunc("DELETE /api/downloads/records", h.clearDownloadRecords)
	mux.HandleFunc("POST /api/downloads", h.startDownload)
	mux.HandleFunc("DELETE /api/downloads/{id}", h.cancelDownload)
	mux.HandleFunc("POST /api/downloads/{id}/pause", h.pauseDownload)
	mux.HandleFunc("POST /api/downloads/{id}/resume", h.resumeDownload)
	mux.HandleFunc("GET /api/cores/downloaded", h.downloadedCores)
	mux.HandleFunc("GET /api/downloads/{id}/events", h.downloadEvents)
	// Java 检测/安装(POST 只启动后台任务,进度走 GET /api/java/install/status 轮询)
	mux.HandleFunc("GET /api/java", h.detectJava)
	mux.HandleFunc("POST /api/java/install", h.installJava)
	mux.HandleFunc("GET /api/java/install/status", h.javaInstallStatus)
	mux.HandleFunc("POST /api/java/install/cancel", h.javaInstallCancel)
	mux.HandleFunc("POST /api/java/install/clear", h.javaInstallClear)
	mux.HandleFunc("GET /api/java/openlist", h.javaOpenlistVersions)
	mux.HandleFunc("POST /api/java/openlist/install", h.javaOpenlistInstall)
	// AI 服务器助手
	mux.HandleFunc("GET /api/ai/state", h.aiState)
	mux.HandleFunc("POST /api/ai/send", h.aiSend)
	mux.HandleFunc("POST /api/ai/analyze", h.aiAnalyze)
	mux.HandleFunc("POST /api/ai/op", h.aiOp)
	mux.HandleFunc("POST /api/ai/plan", h.aiPlan)
	mux.HandleFunc("POST /api/ai/clear", h.aiClear)
	mux.HandleFunc("GET /api/ai/events", h.aiEvents)
	mux.HandleFunc("GET /api/ai/test", h.aiTest)
	// 模组/插件
	mux.HandleFunc("GET /api/addons/search", h.searchAddons)
	mux.HandleFunc("GET /api/addons/versions", h.addonVersions)
	// 「某个项目的发布版本列表」(模组/插件安装弹窗的「模组发布版本」下拉)。
	mux.HandleFunc("GET /api/addons/{source}/{id}/versions", h.addonProjectVersions)
	mux.HandleFunc("POST /api/addons/install", h.installAddon)
	mux.HandleFunc("GET /api/servers/{name}/addons", h.listInstalledAddons)
	// 计划任务
	mux.HandleFunc("GET /api/scheduler", h.listTasks)
	mux.HandleFunc("POST /api/scheduler", h.addTask)
	mux.HandleFunc("POST /api/scheduler/import", h.importTasks)
	mux.HandleFunc("POST /api/scheduler/{id}/enabled", h.setTaskEnabled)
	mux.HandleFunc("POST /api/scheduler/{id}", h.updateTask)
	mux.HandleFunc("DELETE /api/scheduler/{id}", h.deleteTask)
	// 任务中心(后台任务 + 全部服务器计划任务聚合)
	mux.HandleFunc("GET /api/tasks", h.listTaskCenter)
	// 通用后台任务的取消 / 清除记录(任务视图里的 cancel_url / clear_url 指向这里)
	mux.HandleFunc("POST /api/tasks/{id}/cancel", h.taskCancel)
	mux.HandleFunc("POST /api/tasks/{id}/clear", h.taskClear)
	// 备份
	mux.HandleFunc("POST /api/servers/{name}/backup", h.backupServer)
	mux.HandleFunc("GET /api/backups", h.listBackups)
	mux.HandleFunc("POST /api/backups/{name}/restore", h.restoreBackup)
	mux.HandleFunc("DELETE /api/backups/{name}", h.deleteBackup)
	// 基岩版 BDS(GET versions 同步;POST download 启动后台任务,进度看任务中心)
	mux.HandleFunc("GET /api/bedrock/versions", h.bedrockVersions)
	mux.HandleFunc("POST /api/bedrock/download", h.bedrockDownload)
	// Steam 游戏服务器
	mux.HandleFunc("GET /api/steam/games", h.steamGames)
	mux.HandleFunc("GET /api/steam/game", h.steamGame)
	mux.HandleFunc("GET /api/steam/status", h.steamStatus)
	mux.HandleFunc("GET /api/steam/servers", h.steamServers)
	mux.HandleFunc("GET /api/steam/lookup-appid", h.steamLookupAppID)
	mux.HandleFunc("POST /api/steam/cancel", h.steamCancel)
	mux.HandleFunc("POST /api/steam/install", h.steamInstall)
	mux.HandleFunc("POST /api/steam/deploy", h.steamDeploy)
	// 资源监控
	mux.HandleFunc("GET /api/monitor", h.monitorSnapshot)
	mux.HandleFunc("GET /api/monitor/history", h.monitorHistory)
	// 服务器属性/文件编辑(路径白名单)
	mux.HandleFunc("GET /api/servers/{name}/properties", h.getServerProperties)
	mux.HandleFunc("POST /api/servers/{name}/properties", h.setServerProperties)
	mux.HandleFunc("GET /api/servers/{name}/files", h.listServerFiles)
	mux.HandleFunc("GET /api/servers/{name}/file", h.getServerFile)
	mux.HandleFunc("POST /api/servers/{name}/file", h.setServerFile)
	mux.HandleFunc("POST /api/servers/{name}/file/{op}", h.mutateServerFile)
	// 服务器设置/启动脚本
	mux.HandleFunc("POST /api/servers/{name}/settings", h.setServerSettings)
	mux.HandleFunc("POST /api/servers/{name}/core", h.replaceCore)
	mux.HandleFunc("POST /api/servers/{name}/runscript", h.genRunScript)
	// 整合包转换
	mux.HandleFunc("GET /api/modpack/status", h.modpackStatus)
	mux.HandleFunc("POST /api/modpack/import", h.modpackImport)
	mux.HandleFunc("POST /api/modpack/cancel", h.modpackCancel)
	// 本地文件上传(Web 版没有系统文件选择框:先上传到服务器,再把绝对路径回前端)
	mux.HandleFunc("POST /api/upload", h.uploadFile)
	mux.HandleFunc("POST /api/upload/archive", h.uploadArchive)
	mux.HandleFunc("POST /api/upload/folder", h.uploadFolder)
	mux.HandleFunc("GET /api/uploads", h.listUploads)
	mux.HandleFunc("DELETE /api/uploads/{id}", h.deleteUpload)
	// 特性路由挂载点:新特性在自己的文件里用 init() 注册(见 routes_features.go),
	// 这样新增接口不必再改本文件,多个改动并行时不会互相覆盖。
	h.registerFeatureRoutes(mux)
}
