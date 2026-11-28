package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/cloudsave"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
)

// 云存档的 HTTP 入口(上传 / 续传 / 清单 / 改名 / 删除 / 放弃 / **恢复九阶段**)。
//
// 由 routes_features.go 的 featureRoutes() 显式登记(api.go 是并行开发的公共文件,
// 新路由不往里加)。这一组 pattern(`/api/cloudsave/*`)与 api.go 里既有的
// `/api/coreyun/*`、`/api/ai/*`、`/api/servers/*` 都不相交,不会触发 ServeMux 的重复注册 panic。
//
// # 认证与响应约定
//
// 门禁由 auth.Store.Gate 统一负责(main.go 把它包在最外层):本文件的**所有**路由天然要求
// 面板会话;写操作(POST)另需 CSRF 头 `X-CCGSL-Client`(面板既有约定)。成功 writeJSON,
// 失败 writeErr(HTTP 状态 + `{"error":"中文原因"}`)。
//
// # 秘密纪律
//
// token 只在**同一进程内**从 coreyun.Service.Token() 取,绝不进任何响应/日志。
// 本文件只回非秘密状态:进度、字节数、备份记录、配额数字、服务端 note 原话。
//
// # 进度 / 取消 / SSE
//
// 上传走 taskBus(startAsyncTask,kind = "cloudsave"):`GET /api/tasks` 会把它投影成
// TaskView,前端按 `cancel_url` / `clear_url` 渲染按钮 —— 与下载/备份/安装等长任务同一套约定,
// **不新开 SSE 连接**(浏览器对同主机只有 6 条 HTTP/1.1 长连接;现有 /api/events/mux
// 已经承载控制台/下载/AI 三路,云存档的进度是**内存任务**,按面板既有做法用 /api/tasks 轮询)。
//
// # 恢复(九阶段)
//
// 恢复也是 taskBus 任务(id = `cloudsave-restore-<server>`):九个阶段的推进、两条硬约束与
// 合并语义都在 cloudsave 包里(RunRestore / EnterRestoreStep),本文件只做三件事:
//
//  1. 把面板侧能力(server.Manager)适配成 cloudsave.RestoreServerControl
//     —— 新建/显式登记、每服配置读写、启动前置校验都在那一层;
//  2. 把"下载后、应用前"的确认闸门接到 /restore/confirm(阻塞等待,可取消、可超时);
//  3. 把进度(+阶段序列)、预览(含两段逐字文案)与结果投影给 /restore/status。
//
// 阶段标签是**单一来源**:cloudsave.RestoreStepName(UI 直接显示这九句)。

const (
	// cloudSaveTaskKind 是任务中心的 kind(前端不白名单化这个字段,按 cancel_url/clear_url 渲染)。
	cloudSaveTaskKind = "cloudsave"
	// cloudSaveUploadTaskPrefix 是上传任务 id 的前缀(按服务器区分:cloudsave-upload-<server>)。
	cloudSaveUploadTaskPrefix = "cloudsave-upload"
	// cloudSaveUploadTitle 是任务标题。
	cloudSaveUploadTitle = "云存档上传"
)

// cloudsaveRoutes 登记云存档的全部路由。
func cloudsaveRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("POST /api/cloudsave/upload/start", h.cloudSaveUploadStart)
	mux.HandleFunc("POST /api/cloudsave/upload/cancel", h.cloudSaveUploadCancel)
	mux.HandleFunc("GET /api/cloudsave/upload/status", h.cloudSaveUploadStatus)
	mux.HandleFunc("GET /api/cloudsave/list", h.cloudSaveList)
	// 每服务器「备份内容选择」:读一次判定结果 / 写一份选择(都走每服配置那条路)。
	mux.HandleFunc("GET /api/cloudsave/selection", h.cloudSaveSelectionGet)
	mux.HandleFunc("POST /api/cloudsave/selection", h.cloudSaveSelectionSet)
	mux.HandleFunc("POST /api/cloudsave/backups/{id}/rename", h.cloudSaveRename)
	mux.HandleFunc("POST /api/cloudsave/backups/{id}/delete", h.cloudSaveDelete)
	mux.HandleFunc("POST /api/cloudsave/backups/{id}/abandon", h.cloudSaveAbandon)
	mux.HandleFunc("POST /api/cloudsave/backups/{id}/resume", h.cloudSaveResume)
	// ---- 恢复(九阶段状态机 + 两条硬约束 + merge 语义)----
	//
	// 命名空间与上传/生命周期同源(`/api/cloudsave/*`),全部登记在**本文件**里
	// (routes_features.go 只登记一次 cloudsaveRoutes,不新增注册行)。
	//
	// 一条恢复 = 一条 taskBus 任务(id = cloudsave-restore-<server>),进度按九阶段报;
	// "下载后、应用前"的确认走 /restore/confirm,取消走 /restore/cancel。
	mux.HandleFunc("POST /api/cloudsave/restore/preview", h.cloudSaveRestorePreview)
	mux.HandleFunc("POST /api/cloudsave/restore/start", h.cloudSaveRestoreStart)
	mux.HandleFunc("POST /api/cloudsave/restore/confirm", h.cloudSaveRestoreConfirm)
	mux.HandleFunc("POST /api/cloudsave/restore/cancel", h.cloudSaveRestoreCancel)
	mux.HandleFunc("GET /api/cloudsave/restore/status", h.cloudSaveRestoreStatus)
	mux.HandleFunc("GET /api/cloudsave/restore/environment", h.cloudSaveRestoreEnvironmentStatus)
	mux.HandleFunc("POST /api/cloudsave/restore/environment", h.cloudSaveRestoreEnvironmentRetry)
	// 自动备份定时器:**路由装配 = 进程启动**(main.go 的 apiH.Register(mux) 会走到这里)。
	// 面板其余部分不需要知道它;手动触发路径(立即上传)不受影响。
	h.startAutoBackupScheduler()
}

// ---------------------------------------------------------------------------
// 前置:登录态 / 客户端 / 配置
// ---------------------------------------------------------------------------

// cloudSaveDeps 是一次请求要用到的非秘密依赖。
type cloudSaveDeps struct {
	svc    *coreyun.Service
	token  string
	client *coreyun.Client
	data   string
}

// cloudSaveOrErr 统一前置:服务不可用(500)或未登录(400)时直接写响应并返回 false。
//
// 未登录时**一个字节都不发**(桌面端同口径:缺 token 的请求直接短路)。
func (h *Handler) cloudSaveOrErr(w http.ResponseWriter) (cloudSaveDeps, bool) {
	deps, status, errText := h.cloudSaveDepsOrErrText()
	if errText != "" {
		writeErr(w, status, errText)
		return cloudSaveDeps{}, false
	}
	return deps, true
}

// cloudSaveDepsOrErrText 是 cloudSaveOrErr 的**无响应体**形态(自动备份定时器那条路要用):
// 返回 (deps, HTTP 状态, 原因)。原因非空 ⇒ 调用方按自己的方式落地(定时器写进 lastRunText)。
//
// 判定只有这一处:两个调用方不可能给出不同的登录态/客户端。
func (h *Handler) cloudSaveDepsOrErrText() (cloudSaveDeps, int, string) {
	if h.cfg == nil {
		return cloudSaveDeps{}, http.StatusInternalServerError, "配置未就绪"
	}
	svc, err := h.Coreyun()
	if err != nil {
		return cloudSaveDeps{}, http.StatusInternalServerError, "通行证服务不可用:" + err.Error()
	}
	token := svc.Token()
	if strings.TrimSpace(token) == "" {
		return cloudSaveDeps{}, http.StatusBadRequest,
			"未登录云存档账号:请先在「云存档」页点「登录 / 注册」。"
	}
	if !svc.IsLoggedIn() {
		return cloudSaveDeps{}, http.StatusBadRequest,
			"云存档登录已失效:请重新点「登录 / 注册」。"
	}
	// 云存档是长时间后台动作:顺手跑一次崩溃残留回收(进程内只跑一次,不阻塞)。
	cloudsave.SweepCloudBackupTempAsync(h.cfg.Dir)
	return cloudSaveDeps{svc: svc, token: token, client: svc.Client(), data: h.cfg.Dir}, 0, ""
}

// decodeJSONBody 读一个小 JSON 体(上限 64 KiB;空体返回 false 但不报错)。
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "读取请求体失败")
		return false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return true
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON 对象")
		return false
	}
	return true
}

// cloudSaveUploadConfig 把"面板配置 + 请求参数"折成流水线输入。
//
// 选择来源**如实标注**(权威排序的唯一实现在 cloudsave.ResolveSelection):
//
//	① 该服务器的每服配置 `extra_data.backup_content`(权威)⇒ backup_content
//	② 面板的旧全局选择(`Cloud` 组开关 / 旧 `cloud_backups.json` 的 auto.sel)⇒ legacy_auto_sel
//	③ 契约默认值 ⇒ contract_defaults
//
// 请求体显式带了 `selection` 时:那次选择**就是**该服务器自己的意见 —— 先按同一条
// 每服配置路径落盘(cloudsave.BackupContentToJSON → server.Manager.SetBackupContent),
// 成功则本次上报 backup_content;落盘失败(如面板开着「仅保存全局服务器配置」)
// **不静默**:仍按请求的选择上传,但来源如实沿用判定结果。
//
// 每服务器配置的**键白名单投影**(17 条)已在本切片落地:表在 internal/server
// (面板存每服配置的地方),投影与三层合并的实现在 internal/cloudsave
// (configwhitelist.go / configapply.go),这里只做类型搬运与调用。
func (h *Handler) cloudSaveUploadConfig(serverName, displayName, resumeID string,
	selection *cloudsave.Selection) (cloudsave.UploadConfig, string) {
	if strings.TrimSpace(serverName) == "" {
		return cloudsave.UploadConfig{}, "服务器名不能为空"
	}
	if err := server.ValidateName(serverName); err != nil {
		return cloudsave.UploadConfig{}, err.Error()
	}
	resolved := h.resolveCloudSaveSelection(serverName)
	sel := resolved.Resolution.Selection
	source := resolved.Resolution.Source
	content := resolved.Resolution.Content
	if selection != nil {
		sel = *selection
		if written, werr := h.persistServerSelection(serverName, sel); werr != nil {
			// 写不进去 ≠ 不能用:本次仍按用户显式给的选择上传,但**不改口**来源。
			// 也**不静默**:留一行日志,并且 GET /api/cloudsave/selection 会如实报 writable=false。
			log.Printf("[CCGSL] 云存档:每服务器备份内容选择写入失败(本次仍按请求的选择上传): %v", werr)
		} else {
			content = written
			source = cloudsave.SourceBackupContent
		}
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = serverName
	}
	return cloudsave.UploadConfig{
		// Token 由调用方(handler)填 —— 秘密只在同一进程内传递。
		DataDir:         h.cfg.Dir,
		ServerName:      serverName,
		DisplayName:     displayName,
		ServerDir:       filepath.Join(h.cfg.ServerRoot(), serverName),
		ServerConfigDir: h.cfg.Path("serverconfig", serverName),
		Selection:       sel,
		// 选择来源**如实标注**(见函数头;判定只有一处实现)。
		SelectionSource: source,
		// 用户自己的 include 清单:包内清单的 explicit 依据(桌面端 = backup_content.include)。
		UserIncludes:   append([]string(nil), sel.ExtraIncludes...),
		Content:        content,
		Limits:         cloudsave.DefaultLimits(),
		ResumeID:       resumeID,
		ConfigKeyTable: csConfigKeyTable(),
	}, ""
}

// cloudSaveSelectionState 是一次"该用哪份选择"判定的面板侧结果。
type cloudSaveSelectionState struct {
	Resolution cloudsave.SelectionResolution
	// LegacyFrom 说明兜底那一层从哪儿读到(cloud-group / cloud_backups.json.auto.sel / "")。
	LegacyFrom string
	// ServerRegistered = 面板登记过这台服务器(每服配置路径才成立)。
	ServerRegistered bool
}

// resolveCloudSaveSelection 是面板侧的**唯一判定入口**(读每服配置 + 旧全局选择)。
//
// 逐层:
//  1. 每服配置原文(`server.Manager.ServerConfigRawOf`,读不出来 ⇒ 第 ① 层视为"没有这一项");
//  2. 旧全局选择:
//     a. `Cloud` 组的 8 开关 + 额外清单 —— **与契约默认值不同**才算"用户真给过选择"
//     (applyDefaults 会把契约值 materialise 进配置,所以"键存在"说明不了任何事);
//     b. 旧文件 `<data>/CCGSL/cloud_backups.json` 的 auto.sel(桌面端字面位置;面板不写它,
//     但跨设备/旧安装带过来的文件里有 ⇒ 仍然认,且坏文件**响亮**而不是静默清空)。
func (h *Handler) resolveCloudSaveSelection(serverName string) cloudSaveSelectionState {
	out := cloudSaveSelectionState{}
	legacy, legacyFrom, legacyState := h.legacyGlobalSelection(h.cfg.Dir)
	in := cloudsave.SelectionInputs{
		Legacy: legacy, LegacyState: legacyState,
		// level-name 家族:迁出的 content 里那一串世界目录(只影响可读投影与清单记录)。
		WorldDirs: cloudsave.WorldDirNames(
			cloudsave.ReadLevelName(filepath.Join(h.cfg.ServerRoot(), serverName))),
	}
	if legacy != nil {
		in.LegacyState = cloudsave.LegacySelReadable
	}
	if h.svc != nil {
		if raw, ok := h.svc.ServerConfigRawOf(serverName); ok {
			in.ServerConfig = raw
		}
		_, registered := h.svc.Get(serverName)
		out.ServerRegistered = registered
	}
	out.Resolution = cloudsave.ResolveSelection(in)
	out.LegacyFrom = legacyFrom
	return out
}

// legacyGlobalSelection 返回面板的"旧全局选择"(桌面端 auto.sel 在 Linux 侧的对应物)。
//
// 返回的 sel 为 nil 表示"这一层不存在" —— 调用方必须落到契约默认值那一路(不是"全不选");
// 第三个返回值把读取状态**如实带出去**(坏文件要响亮,绝不静默清空用户选择)。
func (h *Handler) legacyGlobalSelection(dataDir string) (*cloudsave.Selection, string,
	cloudsave.LegacySelectionState) {
	if h.cfg != nil {
		global := cloudsave.SelectionFromConfig(h.cfg)
		if !cloudsave.SameSelection(global, cloudsave.ContractDefaultSelection()) {
			return &global, "cloud-group", cloudsave.LegacySelReadable
		}
	}
	sel, state, _ := cloudsave.LegacyAutoSelectionOf(cloudsave.LoadHistory(dataDir))
	if state == cloudsave.LegacySelReadable {
		return &sel, "cloud_backups.json.auto.sel", state
	}
	return nil, "", state
}

// persistServerSelection 把一份选择写进该服务器的每服配置(与其它每服设置同一条落盘路径)。
// 返回写进去的 backup_content 投影(用于本次清单)与错误原因。
func (h *Handler) persistServerSelection(serverName string, sel cloudsave.Selection) (map[string]any, error) {
	if h.svc == nil {
		return nil, errors.New("服务器管理不可用:无法写每服务器配置")
	}
	worldDirs := cloudsave.WorldDirNames(
		cloudsave.ReadLevelName(filepath.Join(h.cfg.ServerRoot(), serverName)))
	content := cloudsave.BackupContentFromSelection(sel, worldDirs, "")
	if err := h.svc.SetBackupContent(serverName, content); err != nil {
		return nil, err
	}
	return content, nil
}

// selectionToJSON 把一份选择折成对外形状(键名与清单里的 selection 段一致:
// include / exclude / switches)。
func selectionToJSON(sel cloudsave.Selection) map[string]any {
	return map[string]any{
		"include":  append([]string{}, sel.ExtraIncludes...),
		"exclude":  append([]string{}, sel.ExtraExcludes...),
		"switches": cloudsave.SwitchSnapshot(sel),
	}
}

// ---------------------------------------------------------------------------
// 上传 / 取消 / 状态
// ---------------------------------------------------------------------------

// cloudSaveUploadStartBody 是 POST /api/cloudsave/upload/start 的请求体。
type cloudSaveUploadStartBody struct {
	Server string `json:"server"`
	Name   string `json:"name"`
	Mode   string `json:"mode,omitempty"`
	// Selection 可选:显式给一份选择(不带 ⇒ 用 Cloud 组的 8 开关)。
	Selection *cloudSaveSelectionBody `json:"selection,omitempty"`
	// ResumeID 非空 ⇒ 这是「继续上传」(与 resume 端点等价,便于前端一个按钮走两条路)。
	ResumeID string `json:"resume_id,omitempty"`
}

// cloudSaveSelectionBody 是选择的 JSON 形态(键名与清单里的 selection 段一致)。
type cloudSaveSelectionBody struct {
	IncludeWorlds      *bool    `json:"includeWorlds,omitempty"`
	IncludeMods        *bool    `json:"includeMods,omitempty"`
	IncludePlugins     *bool    `json:"includePlugins,omitempty"`
	IncludeConfig      *bool    `json:"includeConfig,omitempty"`
	IncludeLibraries   *bool    `json:"includeLibraries,omitempty"`
	IncludeVersions    *bool    `json:"includeVersions,omitempty"`
	IncludeCoreJar     *bool    `json:"includeCoreJar,omitempty"`
	IncludeRunningData *bool    `json:"includeRunningData,omitempty"`
	ExtraIncludes      []string `json:"include,omitempty"`
	ExtraExcludes      []string `json:"exclude,omitempty"`
}

func (b *cloudSaveSelectionBody) toSelection(base cloudsave.Selection) cloudsave.Selection {
	sel := base
	set := func(dst *bool, src *bool) {
		if src != nil {
			*dst = *src
		}
	}
	set(&sel.IncludeWorlds, b.IncludeWorlds)
	set(&sel.IncludeMods, b.IncludeMods)
	set(&sel.IncludePlugins, b.IncludePlugins)
	set(&sel.IncludeConfig, b.IncludeConfig)
	set(&sel.IncludeLibraries, b.IncludeLibraries)
	set(&sel.IncludeVersions, b.IncludeVersions)
	set(&sel.IncludeCoreJar, b.IncludeCoreJar)
	set(&sel.IncludeRunningData, b.IncludeRunningData)
	if b.ExtraIncludes != nil {
		sel.ExtraIncludes = b.ExtraIncludes
	}
	if b.ExtraExcludes != nil {
		sel.ExtraExcludes = b.ExtraExcludes
	}
	return sel
}

// cloudSaveUploadStart 启动一次云存档上传(立即返回,进度进任务中心)。
func (h *Handler) cloudSaveUploadStart(w http.ResponseWriter, r *http.Request) {
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	var body cloudSaveUploadStartBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if body.Mode != "" && (!cloudsave.ValidUploadMode(body.Mode) || body.ResumeID != "" ||
		(body.Mode != cloudsave.UploadCustom && body.Selection != nil)) {
		writeErr(w, http.StatusBadRequest, "上传模式与选择不匹配")
		return
	}
	var selPtr *cloudsave.Selection
	if body.Mode == "" && body.Selection != nil {
		sel := body.Selection.toSelection(cloudsave.SelectionFromConfig(h.cfg))
		selPtr = &sel
	}
	cfg, errText := h.cloudSaveUploadConfig(body.Server, body.Name, body.ResumeID, selPtr)
	if errText != "" {
		writeErr(w, http.StatusBadRequest, errText)
		return
	}
	if body.Mode != "" {
		rec, ok := h.svc.Get(cfg.ServerName)
		if !ok {
			writeErr(w, http.StatusBadRequest, "服务器不存在")
			return
		}
		cfg.ServerDir = h.svc.Dir(rec.Name)
		if body.Mode == cloudsave.UploadCustom && body.Selection != nil {
			cfg.Selection = body.Selection.toSelection(cfg.Selection)
		}
		cfg.Selection = cloudsave.SelectionForUploadMode(body.Mode, cfg.Selection)
		cfg.UserIncludes = append([]string(nil), cfg.Selection.ExtraIncludes...)
		cfg.CloudInit = func(ctx context.Context) (cloudsave.CloudInit, error) {
			return h.captureCloudInit(ctx, rec, cfg.ServerDir, body.Mode)
		}
	}
	if _, statErr := os.Stat(cfg.ServerDir); statErr != nil {
		writeErr(w, http.StatusBadRequest, "服务器目录不存在: "+cfg.ServerDir)
		return
	}
	// 续传:先把"没有本地清单/清单不符"这两条路径**同步**回给用户(绝不假装能续传)。
	if cfg.ResumeID != "" {
		if msg := cloudSaveResumePrecheck(cfg.DataDir, cfg.ResumeID); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	}
	taskID := taskKey(cloudSaveUploadTaskPrefix, cfg.ServerName)
	t, err := h.startAsyncTask(taskID, cloudSaveTaskKind, cloudSaveUploadTitle, cfg.ServerName,
		cfg.DisplayName, func(ctx context.Context, task *asyncTask) (string, error) {
			return h.runCloudSaveUpload(ctx, task, deps, cfg)
		})
	if err != nil {
		if errors.Is(err, errTaskBusy) {
			writeErr(w, http.StatusConflict, cloudsave.ErrUploadBusy)
			return
		}
		writeErr(w, http.StatusInternalServerError, "启动上传任务失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": t.id,
		"server": cfg.ServerName, "resumed": cfg.ResumeID != "",
	})
}

// runCloudSaveUpload 是任务体:跑流水线并把进度/取消后果接到 taskBus。
func (h *Handler) runCloudSaveUpload(ctx context.Context, task *asyncTask,
	deps cloudSaveDeps, cfg cloudsave.UploadConfig) (string, error) {

	cfg.Token = deps.token
	if cfg.CloudInit != nil {
		// startAsyncTask holds the shared directory reservation for this worker.
		// Resolve again under that reservation to avoid stale upload targets.
		if dir := h.svc.Dir(cfg.ServerName); dir != cfg.ServerDir {
			return "", errors.New("服务器目录已变化，请重新选择备份")
		}
	}
	uploader := cloudsave.NewUploader(deps.client)
	lastPart := ""
	res := uploader.Run(ctx, cfg, func(phase string, percent int, detail string) {
		// 任务中心按"字节推进 + 百分比"显示(setBytes 与下载/备份任务同一套)。
		if done, total, ok := parseBytesProgress(detail); ok {
			task.setBytes(cloudSaveUploadTitle, done, total)
		}
		if part := parsePartProgress(detail); part != "" && part != lastPart {
			lastPart = part
			task.setDetail(cloudSaveUploadTitle + " · 第 " + part + " 卷")
		}
		if phase == "retry" {
			task.setDetail(cloudSaveUploadTitle + " · 正在等服务端(限流退避)")
		}
	})
	task.setCancelNote("已取消;本地分片清单已保留,可对这份备份点「继续上传」续传。")

	if res.Error != "" {
		if errors.Is(ctx.Err(), context.Canceled) || res.Error == cloudsave.ErrUserCancelled {
			return "", errTaskCancelled
		}
		if res.CredentialBlocked {
			// 闸门命中:**一条上传请求都没发**,包已删。
			return "", errors.New(res.Error)
		}
		return "", errors.New(res.Error)
	}
	msg := "云存档上传完成:" + res.ID
	if res.PartCount > 1 {
		msg += "(" + itoaInt(res.PartCount) + " 卷)"
	}
	// 内容校验结论必须如实透出:服务端重启会让它的增量 sha256 校验器失效,此时它**跳过**
	// 校验并在回执里给 `shaVerified:false`(server service.go:2191-2210)⇒ 这是"已完成但
	// 未做内容级校验",不是"已验证成功"。旧实现把任何 2xx 都当校验通过,用户无从得知。
	if warn := res.VerifiedText(); warn != "" {
		msg += ";" + warn
	}
	return msg, nil
}

// cloudSaveUploadCancel 取消上传(等价任务中心的 cancel_url)。
func (h *Handler) cloudSaveUploadCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaskID string `json:"task_id"`
		Server string `json:"server"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	taskID := strings.TrimSpace(body.TaskID)
	if taskID == "" {
		if strings.TrimSpace(body.Server) == "" {
			writeErr(w, http.StatusBadRequest, "缺少 task_id 或 server")
			return
		}
		taskID = taskKey(cloudSaveUploadTaskPrefix, body.Server)
	}
	if !h.tasks.cancel(taskID) {
		writeErr(w, http.StatusBadRequest, "没有正在运行的云存档上传任务: "+taskID)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "cancelling": true, "task_id": taskID})
}

// cloudSaveUploadStatus 报告上传任务状态 + 本地可续传清单(「继续上传」按钮的依据)。
//
// ⚠ `resumable` 的**唯一计算**在数据面:`cloudsave.ListResumableUploads`
// (本接口与 GET /api/cloudsave/list 都从那一处取;两边各算一份会让同一个本地状态
// 在两个接口上给出不同的数)。带 `?server=` 时另附该服务器的选择判定(纯本地读取)。
func (h *Handler) cloudSaveUploadStatus(w http.ResponseWriter, r *http.Request) {
	if h.cfg == nil {
		writeErr(w, http.StatusInternalServerError, "配置未就绪")
		return
	}
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	out := map[string]any{"ok": true, "resumable": cloudsave.ListResumableUploads(h.cfg.Dir)}
	taskID := strings.TrimSpace(r.URL.Query().Get("task_id"))
	if taskID == "" && server != "" {
		taskID = taskKey(cloudSaveUploadTaskPrefix, server)
	}
	if taskID != "" {
		if view, found := h.tasks.view(taskID); found {
			out["task"] = view
		}
	}
	svc, err := h.Coreyun()
	if err == nil {
		// 登录态是**非秘密**状态(前端据此决定「立即上传」是否可用)。
		out["logged_in"] = svc.IsLoggedIn()
	}
	if server != "" {
		out["selection"] = h.cloudSaveSelectionPayload(server)
	}
	writeJSON(w, out)
}

// ---------------------------------------------------------------------------
// 每服务器「备份内容选择」(extra_data.backup_content)
// ---------------------------------------------------------------------------

// cloudSaveSelectionPayload 是选择判定的**对外形状**(GET /api/cloudsave/selection 与
// upload/status 的 `selection` 段同形 —— 一处组装,两个入口不漂)。
func (h *Handler) cloudSaveSelectionPayload(serverName string) map[string]any {
	st := h.resolveCloudSaveSelection(serverName)
	res := st.Resolution
	out := map[string]any{
		"server":           serverName,
		"selection_source": res.Source,
		"selection":        selectionToJSON(res.Selection),
		// content 只在"这一项在"时有值(清单里不写 content 键同口径)。
		"content_present":     res.ContentPresent,
		"content_well_formed": res.ContentPresent && !res.ContentCorrupt,
		"content_corrupt":     res.ContentCorrupt,
		"needs_persist":       res.NeedsPersist,
		"legacy_from":         st.LegacyFrom,
		"server_registered":   st.ServerRegistered,
		"writable":            h.svc != nil && st.ServerRegistered,
	}
	if res.Content != nil {
		out["content"] = res.Content
	}
	if res.Detail != "" {
		out["detail"] = res.Detail
	}
	return out
}

// cloudSaveSelectionGet 报告"这台服务器该用哪份选择"(纯本地读取,不打网络)。
func (h *Handler) cloudSaveSelectionGet(w http.ResponseWriter, r *http.Request) {
	if h.cfg == nil {
		writeErr(w, http.StatusInternalServerError, "配置未就绪")
		return
	}
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	if server == "" {
		writeErr(w, http.StatusBadRequest, "缺少 server")
		return
	}
	out := h.cloudSaveSelectionPayload(server)
	out["ok"] = true
	writeJSON(w, out)
}

// cloudSaveSelectionSet 把一份选择写进该服务器的每服配置
// (`serverconfig/<名>/CCGSLServerConfig.json` 的 `extra_data.backup_content` —— 与其它
// 每服设置同一条落盘路径)。`{"clear":true}` ⇒ 删掉这一项(回到兜底)。
func (h *Handler) cloudSaveSelectionSet(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.cloudSaveOrErr(w); !ok {
		return
	}
	var body struct {
		Server    string                  `json:"server"`
		Selection *cloudSaveSelectionBody `json:"selection,omitempty"`
		Clear     bool                    `json:"clear,omitempty"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	server := strings.TrimSpace(body.Server)
	if server == "" {
		writeErr(w, http.StatusBadRequest, "缺少 server")
		return
	}
	if h.svc == nil {
		writeErr(w, http.StatusInternalServerError, "服务器管理不可用:无法写每服务器配置")
		return
	}
	if body.Clear {
		if err := h.svc.ClearBackupContent(server); err != nil {
			writeErr(w, http.StatusBadRequest, "清除每服务器备份内容选择失败: "+err.Error())
			return
		}
		out := h.cloudSaveSelectionPayload(server)
		out["ok"] = true
		out["cleared"] = true
		writeJSON(w, out)
		return
	}
	if body.Selection == nil {
		writeErr(w, http.StatusBadRequest, "缺少 selection(或用 clear:true 清除)")
		return
	}
	sel := body.Selection.toSelection(cloudsave.SelectionFromConfig(h.cfg))
	if _, err := h.persistServerSelection(server, sel); err != nil {
		writeErr(w, http.StatusBadRequest, "写入每服务器备份内容选择失败: "+err.Error())
		return
	}
	out := h.cloudSaveSelectionPayload(server)
	out["ok"] = true
	out["written"] = true
	writeJSON(w, out)
}

// cloudSaveResumePrecheck 是续传的**同步**前置:没有本地清单 ⇒ `no_local_plan:`;
// 清单不符 ⇒ `bad_local_plan:`(文案与桌面端逐字一致)。
func cloudSaveResumePrecheck(dataDir, id string) string {
	raw, err := cloudsave.ReadUploadMeta(dataDir, id)
	if err != nil {
		return cloudsave.ErrNoLocalPlan
	}
	if rawInt(raw["version"]) >= 3 {
		meta, err := cloudsave.ParseV3Meta(raw)
		if err != nil {
			return cloudsave.ErrBadLocalPlanPrefix + err.Error()
		}
		if _, err := cloudsave.PlanFromV3Meta(meta); err != nil {
			return cloudsave.ErrBadLocalPlanPrefix + err.Error()
		}
		return ""
	}
	if _, err := cloudsave.ParseV2Meta(raw); err != nil {
		return cloudsave.ErrBadLocalPlanPrefix + err.Error()
	}
	return ""
}

// cloudSaveResume 继续上传一份未完成的备份(等价桌面端的「继续上传」)。
func (h *Handler) cloudSaveResume(w http.ResponseWriter, r *http.Request) {
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !coreyun.ValidCloudID(id) {
		writeErr(w, http.StatusBadRequest, "备份 id 不合法")
		return
	}
	if msg := cloudSaveResumePrecheck(deps.data, id); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	serverName, displayName := "", ""
	if raw, err := cloudsave.ReadUploadMeta(deps.data, id); err == nil {
		serverName = rawStr(raw["server"])
		displayName = rawStr(raw["name"])
	}
	cfg, errText := h.cloudSaveUploadConfig(serverName, displayName, id, nil)
	if errText != "" {
		writeErr(w, http.StatusBadRequest, errText)
		return
	}
	if _, statErr := os.Stat(cfg.ServerDir); statErr != nil {
		writeErr(w, http.StatusBadRequest, "服务器目录不存在: "+cfg.ServerDir)
		return
	}
	taskID := taskKey(cloudSaveUploadTaskPrefix, cfg.ServerName)
	t, err := h.startAsyncTask(taskID, cloudSaveTaskKind, cloudSaveUploadTitle, cfg.ServerName,
		"继续上传 "+id, func(ctx context.Context, task *asyncTask) (string, error) {
			return h.runCloudSaveUpload(ctx, task, deps, cfg)
		})
	if err != nil {
		if errors.Is(err, errTaskBusy) {
			writeErr(w, http.StatusConflict, cloudsave.ErrUploadBusy)
			return
		}
		writeErr(w, http.StatusInternalServerError, "启动续传任务失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": t.id,
		"server": cfg.ServerName, "resumed": true, "backup_id": id,
	})
}

// ---------------------------------------------------------------------------
// 清单 / 改名 / 删除 / 放弃
// ---------------------------------------------------------------------------

// cloudSaveList 拉一次完整清单(跟随 next 游标)+ 配额数字。
//
// ⚠ 缺 `items` / 分页超限 ⇒ **报错**,并且**绝不用空数组覆盖本地历史**(本地历史由
// cloudsave.RefreshHistory 保证:只有一次完整成功的列举才落盘)。
func (h *Handler) cloudSaveList(w http.ResponseWriter, r *http.Request) {
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	records, pages, errText := cloudsave.RefreshHistory(r.Context(), deps.client, deps.token, deps.data)
	if errText != "" {
		writeErr(w, http.StatusBadGateway, "读取云端备份列表失败: "+errText+"(本地历史未被清空)")
		return
	}
	me := deps.client.FetchMe(r.Context(), deps.token)
	out := map[string]any{
		"ok": true, "items": records, "pages": pages,
		"quota":       cloudsave.NewQuotaView(me.QuotaBytes, me.UsedBytes, me.TrashedBytes, me.BackupCount),
		"auto_backup": cloudsave.AutoBackupFromConfig(h.cfg),
		// 自动备份的运行记录(上次跑了什么/为什么没跑/下次什么时候跑;纯本地读)。
		"auto_backup_status": h.cloudSaveAutoBackupStatus(),
		// 本地可续传清单(UI 的「继续上传」按钮直接用)。
		// **唯一计算**:cloudsave.ListResumableUploads(与 upload/status 同一处)。
		"resumable": cloudsave.ListResumableUploads(deps.data),
	}
	writeJSON(w, out)
}

// ---------------------------------------------------------------------------
// 自动备份定时器(面板侧接线)
// ---------------------------------------------------------------------------

// 自动备份定时器的算账("什么时候该跑")在 internal/cloudsave/autobackup.go;
// 这里只做接线:配置读口、登录态、跑一台服务器、成功后按 keepCount 轮转。
//
// 生命周期:路由装配(= main.go 的 apiH.Register(mux))**就是进程启动**,所以
// 定时器在这里起步 —— 不依赖用户打开页面,也不需要在 main.go 里加一行。
// 每个 Handler 一个实例(测试各自独立,不跨环境串状态);重复调用幂等。
var (
	autoBackupMu       sync.Mutex
	autoBackupPerPanel = map[*Handler]*cloudsave.AutoBackupScheduler{}
)

// autoBackupJobName 是登记在面板调度器上的应用级任务名(幂等:同名覆盖)。
const autoBackupJobName = "cloudsave-auto-backup"

// startAutoBackupScheduler 起这个 Handler 的自动备份定时器(幂等)。
func (h *Handler) startAutoBackupScheduler() *cloudsave.AutoBackupScheduler {
	if h.cfg == nil {
		return nil
	}
	autoBackupMu.Lock()
	defer autoBackupMu.Unlock()
	if s, ok := autoBackupPerPanel[h]; ok {
		return s
	}
	s := cloudsave.NewAutoBackupScheduler(cloudsave.AutoBackupDeps{
		DataDir: h.cfg.Dir,
		Config:  func() cloudsave.AutoBackupConfig { return cloudsave.AutoBackupFromConfig(h.cfg) },
		LoggedIn: func() bool {
			svc, err := h.Coreyun()
			return err == nil && svc != nil && svc.IsLoggedIn() && strings.TrimSpace(svc.Token()) != ""
		},
		Run:    h.runAutoBackupForServer,
		Rotate: h.rotateAutoBackupsAfterSuccess,
	})
	autoBackupPerPanel[h] = s
	// 有面板调度器(生产)⇒ 挂进它那条既有 tick:定时器随进程启动、随 sch.Close() 收尾,
	// 不另起一套调度生命周期。没有(自测/独立使用)⇒ 自带 tick goroutine。
	if h.sched != nil {
		h.sched.RegisterAppJob(autoBackupJobName, cloudsave.AutoBackupTickInterval,
			func(now time.Time) { s.Tick(now) })
		s.AttachTo()
	} else {
		s.Start()
	}
	return s
}

// autoBackupScheduler 取当前 Handler 的定时器(nil ⇒ 还没起步;状态接口照常给出空状态)。
func (h *Handler) autoBackupScheduler() *cloudsave.AutoBackupScheduler {
	autoBackupMu.Lock()
	defer autoBackupMu.Unlock()
	return autoBackupPerPanel[h]
}

// cloudSaveAutoBackupStatus 是自动备份的**可见状态**(纯本地读):上次跑了什么、
// 为什么没跑(skipped(...) 那句原话)、下次什么时候跑。
func (h *Handler) cloudSaveAutoBackupStatus() map[string]any {
	if h.cfg == nil {
		return map[string]any{}
	}
	out := map[string]any{"enabled": cloudsave.AutoBackupFromConfig(h.cfg).Enabled}
	var st cloudsave.AutoBackupState
	s := h.autoBackupScheduler()
	if s == nil {
		st = cloudsave.LoadAutoBackupState(h.cfg.Dir)
		out["started"] = false
		out["running"] = false
	} else {
		st = s.State()
		out["started"] = s.Started()
		out["running"] = s.Running()
		out["next_run_text"] = s.NextRunText()
	}
	out["last_run_at_ms"] = st.LastRunAtMs
	out["last_run_text"] = st.LastRunText
	out["last_run_daily_date"] = st.LastRunDailyDate
	return out
}

// runAutoBackupForServer 是定时器的一次单机执行:走**与手动上传完全同一条**流水线
// (buildUploadConfig → taskBus 任务 → cloudsave.Uploader),只是没有 HTTP 请求体。
//
// 注册成任务中心的一条任务 ⇒ 用户看得见自动备份在跑、能取消,也与手动上传按服务器互斥
// (同 ID 任务已在跑 ⇒ 这一台记 failed(<忙>),绝不同时跑两份)。
func (h *Handler) runAutoBackupForServer(ctx context.Context, server, reason string) cloudsave.AutoBackupRunResult {
	deps, _, errText := h.cloudSaveDepsOrErrText()
	if errText != "" {
		return cloudsave.AutoBackupRunResult{OK: false, Error: errText}
	}
	displayName := "auto " + time.Now().Format(cloudsave.AutoTimeLayout)
	cfg, cfgErr := h.cloudSaveUploadConfig(server, displayName, "", nil)
	if cfgErr != "" {
		return cloudsave.AutoBackupRunResult{OK: false, Error: cfgErr}
	}
	if _, statErr := os.Stat(cfg.ServerDir); statErr != nil {
		return cloudsave.AutoBackupRunResult{OK: false, Error: "服务器目录不存在: " + cfg.ServerDir}
	}
	taskID := taskKey(cloudSaveUploadTaskPrefix, cfg.ServerName)
	t, err := h.startAsyncTask(taskID, cloudSaveTaskKind, cloudSaveUploadTitle, cfg.ServerName,
		"自动备份("+reason+") "+displayName, func(tctx context.Context, task *asyncTask) (string, error) {
			return h.runCloudSaveUpload(tctx, task, deps, cfg)
		})
	if err != nil {
		if errors.Is(err, errTaskBusy) {
			return cloudsave.AutoBackupRunResult{OK: false, Error: cloudsave.ErrUploadBusy}
		}
		return cloudsave.AutoBackupRunResult{OK: false, Error: err.Error()}
	}
	t.wait()
	status, _, detail, errMsg, _, _, _ := t.snapshot()
	if status == "done" {
		return cloudsave.AutoBackupRunResult{OK: true, Notes: []string{detail}}
	}
	if errMsg == "" {
		errMsg = status
	}
	return cloudsave.AutoBackupRunResult{OK: false, Error: errMsg}
}

// rotateAutoBackupsAfterSuccess 在**成功**之后按 keepCount 轮转:
// 走本仓既有的 cloudsave.EnforceKeepCount(不另写一份删除逻辑),
// 并把本地历史里被删掉的记录一并去掉(本地缓存不保留已经不存在的备份)。
func (h *Handler) rotateAutoBackupsAfterSuccess(ctx context.Context, server string, keepCount int) []string {
	if keepCount <= 0 {
		return nil
	}
	deps, _, errText := h.cloudSaveDepsOrErrText()
	if errText != "" {
		return []string{"prune-failed(list:" + errText + ")"}
	}
	records, _, listErr := cloudsave.RefreshHistory(ctx, deps.client, deps.token, deps.data)
	if listErr != "" {
		return []string{"prune-failed(list:" + listErr + ")"}
	}
	mine := cloudsave.ListByServer(records, server)
	if len(mine) <= keepCount {
		return nil
	}
	// 会被轮转掉的那一批(新→旧排序里从第 keepCount 条起);EnforceKeepCount 逐条给出一条记录,
	// **顺序一一对应** ⇒ 按位置回填完整 id 才稳(notes 里的短 id 在"mockbk0001/mockbk0002"
	// 这类前缀相同的 id 上会重名,拿它当删除依据会误删)。
	targets := mine[keepCount:]
	notes := cloudsave.EnforceKeepCount(ctx, deps.client, deps.token, keepCount, mine)
	pruned := map[string]bool{}
	for i, n := range notes {
		if i >= len(targets) || !strings.HasPrefix(n, "pruned=") {
			continue
		}
		pruned[targets[i].ID] = true
	}
	if len(pruned) > 0 {
		h.patchLocalHistory(func(recs []cloudsave.BackupRecord) []cloudsave.BackupRecord {
			out := recs[:0]
			for _, rec := range recs {
				if pruned[rec.ID] { // 按**完整 id** 比对(短 id 只用于 notes 的显示形态)
					continue
				}
				out = append(out, rec)
			}
			return out
		})
	}
	return notes
}

// cloudSaveRename 改名(1..80 字符;不许控制字符)。
func (h *Handler) cloudSaveRename(w http.ResponseWriter, r *http.Request) {
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Name string `json:"name"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if msg := cloudsave.ValidateBackupName(body.Name); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if errText := cloudsave.Rename(r.Context(), deps.client, deps.token, id, body.Name); errText != "" {
		writeErr(w, http.StatusBadGateway, "重命名失败: "+errText)
		return
	}
	h.patchLocalHistory(func(recs []cloudsave.BackupRecord) []cloudsave.BackupRecord {
		for i := range recs {
			if recs[i].ID == id {
				recs[i].Name = body.Name
			}
		}
		return recs
	})
	writeJSON(w, map[string]any{"ok": true, "id": id, "name": body.Name})
}

// cloudSaveDelete 删除一份备份(**404 也算成功**);`note` 原话直接给用户。
func (h *Handler) cloudSaveDelete(w http.ResponseWriter, r *http.Request) {
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	res := cloudsave.Delete(r.Context(), deps.client, deps.token, id)
	if !res.OK {
		writeErr(w, http.StatusBadGateway, "删除失败: "+res.Error)
		return
	}
	// 顺带清本地残留(元数据 + staging):删掉的备份不该还留着"继续上传"的入口。
	cloudsave.ClearLocalResidue(deps.data, id, "", nil, "")
	h.patchLocalHistory(func(recs []cloudsave.BackupRecord) []cloudsave.BackupRecord {
		out := recs[:0]
		for _, rec := range recs {
			if rec.ID != id {
				out = append(out, rec)
			}
		}
		return out
	})
	out := map[string]any{"ok": true, "id": id, "status": res.Status}
	if res.Note != "" {
		out["note"] = res.Note
	}
	writeJSON(w, out)
}

// cloudSaveAbandon 放弃一份**未完成**的备份(「放弃并删除」)。
func (h *Handler) cloudSaveAbandon(w http.ResponseWriter, r *http.Request) {
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	serverName, tempRoot := "", ""
	indexes := []int{}
	if raw, err := cloudsave.ReadUploadMeta(deps.data, id); err == nil {
		serverName = rawStr(raw["server"])
		if rawInt(raw["version"]) >= 3 {
			if meta, perr := cloudsave.ParseV3Meta(raw); perr == nil {
				for _, p := range meta.Parts {
					indexes = append(indexes, p.Index)
				}
				serverName = meta.Server
			}
		}
	}
	res := cloudsave.Abandon(r.Context(), deps.client, deps.token, deps.data, id, tempRoot,
		indexes, serverName)
	if !res.OK {
		writeErr(w, http.StatusBadGateway, res.Error)
		return
	}
	h.patchLocalHistory(func(recs []cloudsave.BackupRecord) []cloudsave.BackupRecord {
		out := recs[:0]
		for _, rec := range recs {
			if rec.ID != id {
				out = append(out, rec)
			}
		}
		return out
	})
	out := map[string]any{
		"ok": true, "id": id,
		"message": "已放弃这个未完成的备份,已上传的分卷不会保留;我们自己的配额账本已释放。",
	}
	if res.Note != "" {
		out["note"] = res.Note
	}
	writeJSON(w, out)
}

// patchLocalHistory 就地改本地历史(读→改→原子写)。文件不存在时不动它。
func (h *Handler) patchLocalHistory(fn func([]cloudsave.BackupRecord) []cloudsave.BackupRecord) {
	if h.cfg == nil {
		return
	}
	path := cloudsave.HistoryPath(h.cfg.Dir)
	if _, err := os.Stat(path); err != nil {
		return
	}
	hist := cloudsave.LoadHistory(h.cfg.Dir)
	hist.Backups = fn(hist.Backups)
	_ = hist.Save(h.cfg.Dir)
}

// ---------------------------------------------------------------------------
// 小工具(只在本文件用;不引入新依赖)
// ---------------------------------------------------------------------------

// parseBytesProgress 从 `bytes=<done>/<total> …` 里取字节数。
func parseBytesProgress(detail string) (int64, int64, bool) {
	i := strings.Index(detail, "bytes=")
	if i < 0 {
		return 0, 0, false
	}
	rest := detail[i+len("bytes="):]
	j := strings.Index(rest, "/")
	if j <= 0 {
		return 0, 0, false
	}
	done, err1 := parseInt64(rest[:j])
	if err1 != nil {
		return 0, 0, false
	}
	tail := rest[j+1:]
	if k := strings.IndexAny(tail, " "); k >= 0 {
		tail = tail[:k]
	}
	total, err2 := parseInt64(tail)
	if err2 != nil {
		return 0, 0, false
	}
	return done, total, true
}

// parsePartProgress 从 `part=<i>/<N>` 里取 `i/N`(只认这一种形状)。
func parsePartProgress(detail string) string {
	i := strings.Index(detail, "part=")
	if i < 0 {
		return ""
	}
	rest := detail[i+len("part="):]
	if k := strings.IndexAny(rest, " "); k >= 0 {
		rest = rest[:k]
	}
	// 只认 `i/N`;`part=3` 缺 /N 视为缺失(桌面端解析器同口径)。
	if !strings.Contains(rest, "/") {
		return ""
	}
	return rest
}

func parseInt64(s string) (int64, error) {
	var n int64
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("空数字")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("非数字")
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, nil
}

func itoaInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func rawInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
}

func rawStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ---------------------------------------------------------------------------
// 恢复:九阶段状态机(cloudsave.RunRestore)+ 面板侧适配
// ---------------------------------------------------------------------------
//
// 九阶段(单一来源 = cloudsave.RestoreStepName;UI 直接显示这九个标签):
//
//	1 选定备份并定名 → 2 下载全部分卷并逐卷校验 → 3 读包内清单并核对 →
//	4 展示将要恢复什么并确认(**可取消**) → 5 登记目标服务器 →
//	6 落地文件 → 7 应用配置(三层) → 8 出恢复记录 → 9 启动前置校验并启动
//
// 两条硬约束由 cloudsave.EnterRestoreStep 的闸门强制(阶段 5/6 之间):
//   · 先 createServer 成功 → 再 restore(否则 createServer 的失败回滚会删掉刚恢复的目录);
//   · 恢复完成后**显式登记**(面板的 loadRecords 只读列表文件,不扫 Servers/ 目录)。
//
// 取消语义(cloudsave.RestoreCancellableBoundaries 是单一来源):
//   · 阶段 1-5(含阶段 4 的等待确认):取消 ⇒ 目标目录**零改动**;
//   · 阶段 6 落地开始之后:取消 ⇒ **不回滚**已落地的文件。

const (
	// cloudSaveRestoreTaskPrefix 是恢复任务 id 的前缀(按服务器区分)。
	cloudSaveRestoreTaskPrefix = "cloudsave-restore"
	// cloudSaveRestoreTitle 是任务标题。
	cloudSaveRestoreTitle = "云存档恢复"
	// cloudSaveRestoreConfirmTimeout 是阶段 4 等待确认的默认上限(超过 ⇒ 按取消处理,
	// 此时目标目录**零改动** —— 安全方向)。
	cloudSaveRestoreConfirmTimeout = 10 * time.Minute
)

// csEffectiveConfirmTimeout 把请求里的 confirm_timeout_sec 折成**实际生效**的等待上限:
// 夹取 5..3600 秒;未给 / 非正 ⇒ 默认 10 分钟。
//
// 启动与状态回显**共用这一处**:UI 刷新或重开面板后从 /restore/status 读到的
// confirm_timeout_sec 就是闸门真正用的那个值(不是请求里那串数字)。
func csEffectiveConfirmTimeout(sec int) time.Duration {
	if sec <= 0 {
		return cloudSaveRestoreConfirmTimeout
	}
	if sec < 5 {
		sec = 5
	}
	if sec > 3600 {
		sec = 3600
	}
	return time.Duration(sec) * time.Second
}

// ---------------------------------------------------------------------------
// 会话注册表(阶段 4 的确认闸门 + 九阶段进度;key = task_id)
// ---------------------------------------------------------------------------

// csRestoreSession 是一次恢复运行的可观察状态(HTTP 侧读它)。
type csRestoreSession struct {
	environmentChoice bool
	targetIsNew       bool
	mu                sync.Mutex
	taskID            string
	server            string
	backupID          string
	stage             int
	label             string
	detail            string
	percent           int
	// awaiting 表示停在阶段 4 等用户确认(此时 preview 非空)。
	awaiting bool
	preview  *cloudsave.RestorePreview
	// stageLog 是**按序**记录到的阶段标签(判据断言"九个一条不少、按序")。
	stageLog []string
	// confirmCh 是确认闸门的投递口(缓冲 1 ⇒ 投递方不阻塞)。
	confirmCh chan cloudsave.ConfirmDecision
	// confirmTimeout 是这次恢复**实际生效**的阶段 4 等待上限(启动时按请求夹取;
	// 请求未给 ⇒ 默认)。供 /restore/status 回显 —— UI 不必再猜启动参数。
	confirmTimeout time.Duration
	// confirmDeadline 是阶段 4 闸门**真正**的截止时刻(取自等待用 context 的 deadline;
	// 零值 = 还没进闸门,例如一键恢复或已确认过)。只在等待期间回显。
	confirmDeadline time.Time
	// result 是终态结果(未结束时为 nil)。
	result    *cloudsave.RestoreRunResult
	failed    string
	cancelled bool
	startedAt time.Time
	updatedAt time.Time
}

// csRestoreRegistry 是按 task_id 索引的会话表。
//
// 为什么是包级:Handler 的字段属于 api.go(本切片不改那个公共文件)。
// 生命周期与 taskBus 一致(任务结束即从表里摘掉),不会跨测试泄漏。
type csRestoreRegistry struct {
	mu    sync.Mutex
	items map[string]*csRestoreSession
}

var csRestores = &csRestoreRegistry{items: map[string]*csRestoreSession{}}

func (r *csRestoreRegistry) put(s *csRestoreSession) {
	r.mu.Lock()
	r.items[s.taskID] = s
	r.pruneLocked()
	r.mu.Unlock()
}

// pruneLocked 在会话表过多时淘汰最早创建的终态会话(仍在跑的一律保留)。
// 上限与 taskBus 的终态记录数一致(内存态,进程重启即清空)。
func (r *csRestoreRegistry) pruneLocked() {
	const maxSessions = 64
	if len(r.items) <= maxSessions {
		return
	}
	type entry struct {
		id      string
		started time.Time
	}
	done := make([]entry, 0, len(r.items))
	for id, s := range r.items {
		s.mu.Lock()
		finished := s.result != nil
		at := s.startedAt
		s.mu.Unlock()
		if finished {
			done = append(done, entry{id: id, started: at})
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].started.Before(done[j].started) })
	for len(r.items) > maxSessions && len(done) > 0 {
		delete(r.items, done[0].id)
		done = done[1:]
	}
}

func (r *csRestoreRegistry) get(taskID string) (*csRestoreSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.items[taskID]
	return s, ok
}

func (r *csRestoreRegistry) remove(taskID string) {
	r.mu.Lock()
	delete(r.items, taskID)
	r.mu.Unlock()
}

// note 记一次阶段推进(九阶段按序进 stageLog;同阶段重复上报只更新 detail)。
func (s *csRestoreSession) note(p cloudsave.RestoreProgress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stage, s.label, s.detail, s.percent = int(p.Step), p.Label, p.Detail, p.Percent
	s.updatedAt = time.Now()
	if p.AwaitingConfirmation && p.Preview != nil {
		cp := *p.Preview
		s.preview = &cp
		s.awaiting = true
	}
	if p.Step > cloudsave.StepConfirmBeforeApply {
		// 确认过之后(阶段 5 起)不再是"等待确认"。
		s.awaiting = false
	}
	// 阶段序列:每一个阶段进入时记一行(阶段 4 的"等待确认"也是阶段 4 本身,
	// 不能因为它是停留态就不记 —— 判据要求九条一条不少)。
	if len(s.stageLog) == 0 || s.stageLog[len(s.stageLog)-1] != p.Label {
		s.stageLog = append(s.stageLog, p.Label)
	}
	if p.Step > cloudsave.StepConfirmBeforeApply {
		s.awaiting = false
	}
}

// clearAwaiting 在确认/取消后清掉等待态。
func (s *csRestoreSession) clearAwaiting() {
	s.mu.Lock()
	s.awaiting = false
	s.mu.Unlock()
}

// setConfirmDeadline 记下闸门**真正**用的截止时刻(等待 context 的 deadline),
// 供 /restore/status 回显"还剩多少秒";与回显同一把锁。
func (s *csRestoreSession) setConfirmDeadline(dl time.Time) {
	s.mu.Lock()
	s.confirmDeadline = dl
	s.mu.Unlock()
}

func (s *csRestoreSession) setResult(res cloudsave.RestoreRunResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := res
	s.result = &cp
	s.cancelled = res.Cancelled
	if res.Error != "" && !res.Cancelled {
		s.failed = res.Error
	}
	s.awaiting = false
	s.updatedAt = time.Now()
	if res.OK {
		s.percent = 100
	}
}

// view 是给 HTTP 的非秘密视图(阶段序列 / 预览 / 报告 / 结果)。
func (s *csRestoreSession) view() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{
		"task_id": s.taskID, "server": s.server, "backup_id": s.backupID,
		"stage": s.stage, "stage_label": s.label, "detail": s.detail, "percent": s.percent,
		"awaiting_confirmation": s.awaiting,
		"stages":                cloudsave.RestoreStepMap(),
		"stage_log":             append([]string(nil), s.stageLog...),
		"cancellable":           cloudsave.RestoreCancellableBoundaries(),
		"cancelled":             s.cancelled,
	}
	// 生效的确认闸门参数(与请求同名同单位):面板重启 / UI 刷新后,
	// "现在到底等多久"只能从这里读 —— 启动参数已经不在手里了。
	if s.confirmTimeout > 0 {
		out["confirm_timeout_sec"] = int(s.confirmTimeout / time.Second)
		// 截止时刻与剩余秒数只在**真的停在闸门**时给:过闸门之后它们已经过期,
		// 回显一个负的"剩余"只会误导 UI(字段缺省 = 现在没有等待中的闸门)。
		if s.awaiting && !s.confirmDeadline.IsZero() {
			out["confirm_deadline_at"] = s.confirmDeadline.UTC().Format(time.RFC3339)
			rem := int(math.Ceil(time.Until(s.confirmDeadline).Seconds()))
			if rem < 0 {
				rem = 0
			}
			out["confirm_remaining_sec"] = rem
		}
	}
	if s.preview != nil {
		out["preview"] = s.preview
	}
	if s.failed != "" {
		out["error"] = s.failed
	}
	if s.result != nil {
		out["result"] = s.result
		out["report"] = s.result.Report
		out["record_lines"] = s.result.RecordLines
		out["zero_changes"] = s.result.ZeroChanges
		out["prestart"] = s.result.PreStart
		// 「落地到一半被取消」的**稳定机器判据**(UI 不必解析中文文案):
		// 取消发生在落地文件之后 ⇒ 已经落地的文件保留(不回滚),任务终态是 cancelled 而不是 failed。
		// 与之配套的字段:`cancelled`(恒真)、`zero_changes`(恒假)、
		// `landed_files`(已落地的文件数)、`result.error`(固定前缀见 cloudsave.ErrCancelledDuringApply)、
		// `result.problems`(CancelRestoreRun 的那句警告)。
		out["cancelled_after_partial_apply"] = s.result.Cancelled && !s.result.ErrCancelledBeforeApply && !s.result.ZeroChanges
		out["cancelled_after_registration"] = s.result.Cancelled && s.result.ErrCancelledBeforeApply && s.result.State.CreatedByThisCall
		out["landed_files"] = len(s.result.Merge.Written)
	}
	return out
}

// ---------------------------------------------------------------------------
// 面板侧适配(*server.Manager → cloudsave.RestoreServerControl)
// ---------------------------------------------------------------------------

// csServerControl 把面板的服务器管理折成恢复流程要的窄接口。
type csServerControl struct{ h *Handler }

func (c csServerControl) ValidateName(name string) error { return server.ValidateName(name) }

func (c csServerControl) Exists(name string) bool {
	_, ok := c.h.svc.Get(name)
	return ok
}

func (c csServerControl) Dir(name string) string { return c.h.svc.Dir(name) }

func (c csServerControl) ConfigDir(name string) string { return c.h.svc.ConfigDirOf(name) }

func (c csServerControl) ConfigExists(name string) bool { return c.h.svc.ConfigExists(name) }

func (c csServerControl) OnlyGlobalConfig() bool { return c.h.svc.OnlyGlobalConfig() }

func (c csServerControl) Create(name string, rec map[string]any) error {
	r := csRecordFromMap(name, rec)
	accept := false
	r.AcceptEULA = &accept
	root := c.h.cfg.ServerRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(root, ".ccgsl-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	switch strings.ToLower(r.Type) {
	case "bedrock", "steam", "external":
	default:
		if err := os.WriteFile(filepath.Join(stage, "eula.txt"), []byte("eula=false\n"), 0o644); err != nil {
			return err
		}
		props := []byte("server-port=25565\nmotd=CCGSL Linux Server\nonline-mode=true\n")
		if err := os.WriteFile(filepath.Join(stage, "server.properties"), props, 0o644); err != nil {
			return err
		}
	}
	return c.h.svc.CreateFromStaged(r, stage)
}

func (c csServerControl) LocalConfig(name string) map[string]any {
	m, _ := c.h.svc.LocalConfigOf(name)
	return m
}

func (c csServerControl) ApplySettings(name string, patch map[string]any) error {
	return c.h.svc.UpdateSettings(name, csSettingsPatchFromMap(patch))
}

func (c csServerControl) Running(name string) bool { return c.h.svc.IsRunning(name) }

func (c csServerControl) Start(name string) error { return c.h.svc.Start(name) }

func (c csServerControl) Preflight(name string) error { return c.h.svc.Preflight(name) }

// csRecordFromMap 把"面板键 → 值"的 map 折成 server.Record(键名与每服配置一致)。
func csRecordFromMap(name string, rec map[string]any) server.Record {
	out := server.Record{Name: name}
	for k, v := range rec {
		switch k {
		case "server_type":
			out.Type = csStringOf(v)
		case "mc_version":
			out.Version = csStringOf(v)
		case "core_file_name":
			out.CoreFile = csStringOf(v)
		case "java_path":
			out.JavaPath = csStringOf(v)
		case "min_memory":
			out.MinMemMB = csIntOf(v)
		case "max_memory":
			out.MaxMemMB = csIntOf(v)
		case "memory_unit":
			out.MemoryUnit = csStringOf(v)
		case "args":
			if args, ok := v.([]string); ok {
				out.Args = args
			} else {
				out.Args = csStringSliceOf(v)
			}
		case "stop_commands":
			out.StopCommands = csStringSliceOf(v)
		case "output_decoding":
			out.OutputDecode = csStringOf(v)
		case "input_encoding":
			out.InputEncode = csStringOf(v)
		case "restart_when_crashed":
			out.AutoRestart = csBoolOf(v)
		case "accept_eula":
			if b, ok := csBoolPtrOf(v); ok {
				out.AcceptEULA = b
			}
		case "external_dir":
			out.ExternalDir = csStringOf(v)
		}
	}
	return out
}

// csSettingsPatchFromMap 把"面板键 → 值"的 map 折成 server.SettingsPatch。
func csSettingsPatchFromMap(patch map[string]any) server.SettingsPatch {
	var out server.SettingsPatch
	for k, v := range patch {
		switch k {
		case "java_path":
			out.JavaPath = csStringOf(v)
		case "min_memory":
			n := csIntOf(v)
			out.MinMemMB = &n
		case "max_memory":
			n := csIntOf(v)
			out.MaxMemMB = &n
		case "memory_unit":
			out.MemoryUnit = csStringOf(v)
		case "args":
			if args, ok := v.([]string); ok {
				out.Args = args
			} else {
				out.Args = csStringSliceOf(v)
			}
		case "cloud_environment_source":
			out.CloudEnvironmentSource, _ = v.(map[string]any)
		case "stop_commands":
			out.StopCommands = csStringSliceOf(v)
		case "output_decoding":
			out.OutputDecode = csStringOf(v)
		case "input_encoding":
			out.InputEncode = csStringOf(v)
		case "core_file_name":
			out.CoreFile = csStringOf(v)
		case "server_type":
			out.Type = csStringOf(v)
		case "mc_version":
			out.Version = csStringOf(v)
		case "restart_when_crashed":
			b := csBoolOf(v)
			out.AutoRestart = &b
		}
	}
	return out
}

// csStringOf / csIntOf / csBoolOf / csStringSliceOf 是 JSON 值的宽容取值
// (包内配置的数字是 float64,用户手写的清单值是字符串 ⇒ 两种都要认)。
func csStringOf(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == float64(int64(t)) {
			return itoaInt(int(t))
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			parts = append(parts, csStringOf(item))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func csIntOf(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0
		}
		return n
	case bool:
		if t {
			return 1
		}
	}
	return 0
}

func csBoolOf(v any) bool {
	b, _ := csBoolPtrOf(v)
	return b != nil && *b
}

func csBoolPtrOf(v any) (*bool, bool) {
	switch t := v.(type) {
	case bool:
		return &t, true
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		if s == "true" || s == "1" || s == "yes" {
			b := true
			return &b, true
		}
		if s == "false" || s == "0" || s == "no" {
			b := false
			return &b, true
		}
	}
	return nil, false
}

func csStringSliceOf(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s := csStringOf(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if t == "" {
			return nil
		}
		return strings.Fields(t)
	}
	return nil
}

// csConfigKeyTable 把 internal/server 的 17 行白名单折成数据面的规则表。
//
// 表住在 internal/server(`Record` 的落点),判定/投影/三层计划住在 internal/cloudsave
// —— 这一层只做类型搬运,不复制任何键名(键名的唯一来源是 server.ServerConfigKeyTable)。
func csConfigKeyTable() cloudsave.ConfigKeyTable {
	rules := server.ServerConfigKeyTable()
	out := make([]cloudsave.ConfigKeyRule, 0, len(rules))
	for _, r := range rules {
		decision := cloudsave.ConfigKeyNeverBackUp
		if r.Decision == server.ConfigKeyBackUp {
			decision = cloudsave.ConfigKeyBackUp
		}
		out = append(out, cloudsave.ConfigKeyRule{
			KeyPath: r.KeyPath, LinuxKey: r.LinuxKey, Decision: decision,
			Reason: r.Reason, Source: r.Source,
		})
	}
	return cloudsave.NewConfigKeyTable(out)
}

// csMetadataReader 把 coreyun 客户端折成恢复流程的元数据读取口。
//
// ⚠ **域归属写在调用点**:`GET /api/v1/backups/{id}` 是 **account 域**的读
// (coreyun.FetchBackupDetail 内部走 BaseAccount);字节读走 transfer 域
// (RestoreDeps.TransferBase)。域归属**不许**用 URL 前缀猜(B2 §12 #2)。
func csMetadataReader(c *coreyun.Client) cloudsave.MetadataReader {
	return func(ctx context.Context, token, id string) (cloudsave.BackupDetail, int, string) {
		sum, status, errText := c.FetchBackupDetail(ctx, token, id)
		if errText != "" {
			return cloudsave.BackupDetail{}, status, errText
		}
		parts := make([]cloudsave.BackupPartRef, 0, len(sum.Parts))
		for _, p := range sum.Parts {
			parts = append(parts, cloudsave.BackupPartRef{PartIndex: p.Index,
				PartSize: p.SizeBytes, PartSHA: p.SHA256})
		}
		return cloudsave.BackupDetail{ID: sum.ID, State: sum.State, SizeBytes: sum.SizeBytes,
			SHA256: sum.SHA256, Parts: parts}, status, ""
	}
}

// ---------------------------------------------------------------------------
// 恢复端点
// ---------------------------------------------------------------------------

// cloudSaveRestoreBody 是恢复相关端点的请求体(三个端点共用一个形状)。
type cloudSaveRestoreBody struct {
	// Id 是云端备份 id。
	Id string `json:"id"`
	// Server 是目标服务器名(恢复为新服务器时是**新名**)。
	Server string `json:"server"`
	// NewServer = true 表示「恢复为新服务器」。
	NewServer bool `json:"new_server,omitempty"`
	// Start = 阶段 9 校验通过后启动(默认 false:只校验并报告,绝不静默启动)。
	Start bool `json:"start,omitempty"`
	// AutoConfirm = 跳过阶段 4 的人工确认(自测/一键恢复用;UI 默认不传)。
	AutoConfirm       bool   `json:"auto_confirm,omitempty"`
	EnvironmentChoice bool   `json:"environment_choice,omitempty"`
	Mode              string `json:"mode,omitempty"`
	// ConfirmTimeoutSec 覆盖阶段 4 的等待上限(夹取 5..3600 秒)。
	ConfirmTimeoutSec int `json:"confirm_timeout_sec,omitempty"`
	// Decisions 是启动前清单上逐项确认/改写的值(桌面端点分键路径 → 值文本)。
	Decisions map[string]string `json:"decisions,omitempty"`
	// ServerType / CoreFileName / JavaPath 是"恢复为新服务器"时的本机事实
	// (面板侧取值;**不是**包内值 —— java_path 是机器相关路径,白名单从不带它)。
	ServerType   string `json:"server_type,omitempty"`
	CoreFileName string `json:"core_file_name,omitempty"`
	JavaPath     string `json:"java_path,omitempty"`
	// TaskID 供 confirm/cancel/status 定位正在跑的那次恢复。
	TaskID string `json:"task_id,omitempty"`
}

// cloudSaveRestorePreview 是"恢复预检"(**零写入、不下载字节**):
// 走阶段 1 的校验(名字/目标/备份状态),并把九阶段、两段逐字文案、可取消边界
// 与云端每日下载额度一次性给 UI。
func (h *Handler) cloudSaveRestorePreview(w http.ResponseWriter, r *http.Request) {
	var body cloudSaveRestoreBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	out := map[string]any{
		"ok": true,
		// 九阶段与它们的**用户可见标签**(单一来源:cloudsave.RestoreStepMap)。
		"stages": cloudsave.RestoreStepMap(),
		// 两段**逐字**文案(UI 直接显示,不许改写)。
		"overwrite_warning": cloudsave.RestoreOverwriteWarning,
		"visibility_notice": cloudsave.RestoreVisibilityNotice(),
		"cancellable":       cloudsave.RestoreCancellableBoundaries(),
		"scope_notice":      cloudsave.RestoreRowsUnverifiedScopeText,
	}
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(body.Id)
	serverName := strings.TrimSpace(body.Server)
	blocked := ""
	if !coreyun.ValidCloudID(id) {
		blocked = "备份 id 不合法"
	}
	if blocked == "" && serverName == "" {
		blocked = "目标服务器名不能为空"
	}
	if blocked == "" {
		if err := server.ValidateName(serverName); err != nil {
			blocked = err.Error()
		}
	}
	if blocked == "" && body.NewServer {
		if _, exists := h.svc.Get(serverName); exists {
			blocked = "服务器已存在: " + serverName
		} else if _, err := os.Lstat(h.svc.Dir(serverName)); !os.IsNotExist(err) {
			blocked = "目标目录已存在或不可检查，请使用其他服务器名称"
		}
	}
	if blocked == "" && !body.NewServer {
		_, exists := h.svc.Get(serverName)
		dir := h.svc.Dir(serverName)
		if !exists && !cloudsave.PathExistsOnDisk(dir) {
			blocked = "目标服务器不存在: " + serverName
		}
	}
	var detail cloudsave.BackupDetail
	if blocked == "" {
		// 元数据读 **account 域**(域归属写在调用点)。
		var errText string
		detail, _, errText = csMetadataReader(deps.client)(r.Context(), deps.token, id)
		if errText != "" {
			blocked = "读取备份详情失败: " + errText
		} else if detail.State != "" && detail.State != "ready" {
			blocked = cloudsave.RestoreIncompleteBackupText
		} else {
			out["parts"] = len(detail.Parts)
			out["size_bytes"] = detail.SizeBytes
			out["state"] = detail.State
		}
	}
	// 每日下载额度(免费额度启用时 /me 才有这 4 个键;限额关闭 ⇒ 不显示)。
	//
	// daily_quota.reset_at **有意保持不透明的原样字符串**:它的值就是服务端 /me 的
	// `downloadsResetAt` 逐字转发(coreyun/client.go:668 用 rawString 取值 —— 不是 JSON 字符串就当没有),
	// 而**服务端这个字段的格式与时区都没有任何验证**(本地 mock 用 RFC3339 UTC,coreyun/mock.go:811,
	// 那是我们自己造的样例,不构成服务端契约的证据)。没有证据就不做假设:不当它是 RFC3339、
	// 不解析、不据此做倒计时;面板侧同样只当 string 原样渲染
	// (frontend/src/pages/CloudSavePage.vue:547 的类型就是 `reset_at?: string`)。
	me := deps.client.FetchMe(r.Context(), deps.token)
	if me.DownloadsRemaining != nil || me.DownloadDailyLimit != nil {
		quota := map[string]any{"remaining": 0, "limit": 0, "used": 0, "reset_at": me.DownloadsResetAt}
		if me.DownloadsRemaining != nil {
			quota["remaining"] = *me.DownloadsRemaining
		}
		if me.DownloadDailyLimit != nil {
			quota["limit"] = *me.DownloadDailyLimit
		}
		if me.DownloadsToday != nil {
			quota["used"] = *me.DownloadsToday
		}
		out["daily_quota"] = quota
		if me.DownloadsRemaining != nil && *me.DownloadsRemaining <= 0 {
			blocked = cloudsave.DailyQuotaText(&cloudsave.DailyQuotaView{
				Limit: csIntDeref(me.DownloadDailyLimit), Used: csIntDeref(me.DownloadsToday),
				Remaining: *me.DownloadsRemaining, ResetAt: me.DownloadsResetAt})
		}
	}
	out["backup_id"] = id
	out["target"] = serverName
	out["target_is_new"] = body.NewServer
	out["can_restore"] = blocked == ""
	if blocked != "" {
		out["blocked_reason"] = blocked
	}
	writeJSON(w, out)
}

func csIntDeref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// cloudSaveRestoreStart 启动九阶段恢复(异步任务;进度进任务中心)。
func (h *Handler) cloudSaveRestoreStart(w http.ResponseWriter, r *http.Request) {
	var body cloudSaveRestoreBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if body.Start || (body.EnvironmentChoice && body.AutoConfirm) {
		writeErr(w, http.StatusBadRequest, "请选择恢复方式并确认，恢复期间不会启动服务器")
		return
	}
	deps, ok := h.cloudSaveOrErr(w)
	if !ok {
		return
	}
	serverName := strings.TrimSpace(body.Server)
	id := strings.TrimSpace(body.Id)
	if serverName == "" {
		writeErr(w, http.StatusBadRequest, "目标服务器名不能为空")
		return
	}
	if !coreyun.ValidCloudID(id) {
		writeErr(w, http.StatusBadRequest, "备份 id 不合法")
		return
	}
	if err := server.ValidateName(serverName); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// 同一目标同时只允许一次恢复(与上传同一套闸门语义)。
	taskID := taskKey(cloudSaveRestoreTaskPrefix, serverName)
	if _, found := h.tasks.view(taskID); found {
		if v, _ := h.tasks.view(taskID); v.Status == "running" {
			writeErr(w, http.StatusConflict, "这台服务器已有云存档恢复在执行,请等它结束。")
			return
		}
	}
	opts := cloudsave.RestoreOptions{
		ID:                id,
		TargetName:        serverName,
		TargetIsNew:       body.NewServer,
		StartAfterRestore: body.Start,
		EnvironmentChoice: body.EnvironmentChoice,
		PreserveAgreement: true,
		SafeSettingsOnly:  true,
		DataDir:           deps.data,
		CoreFileName:      strings.TrimSpace(body.CoreFileName),
		ConfigTable:       csConfigKeyTable(),
		LocalFacts: cloudsave.ConfigLocalFacts{
			RegisteredJavaPath: strings.TrimSpace(body.JavaPath),
			ExistingPaths:      h.csExistingPathFacts(body.JavaPath),
		},
		NewServerRecord: map[string]any{},
	}
	if body.ServerType != "" {
		opts.NewServerRecord["server_type"] = body.ServerType
	}
	if body.CoreFileName != "" {
		opts.NewServerRecord["core_file_name"] = body.CoreFileName
	}
	if body.JavaPath != "" {
		opts.NewServerRecord["java_path"] = body.JavaPath
	}
	confirmTimeout := csEffectiveConfirmTimeout(body.ConfirmTimeoutSec)
	sess := &csRestoreSession{
		taskID: taskID, server: serverName, backupID: id,
		environmentChoice: body.EnvironmentChoice,
		targetIsNew:       body.NewServer,
		stage:             int(cloudsave.StepSelectBackupAndName),
		label:             cloudsave.RestoreStepName(cloudsave.StepSelectBackupAndName),
		confirmCh:         make(chan cloudsave.ConfirmDecision, 1),
		// 生效值随会话走:/restore/status 回显的就是它(夹取后的,不是请求里的原值)。
		confirmTimeout: confirmTimeout,
		startedAt:      time.Now(), updatedAt: time.Now(),
	}
	csRestores.put(sess)
	t, err := h.startAsyncTaskReserved(taskID, cloudSaveTaskKind, cloudSaveRestoreTitle, serverName,
		cloudsave.RestoreStepName(cloudsave.StepSelectBackupAndName),
		func(ctx context.Context, task *asyncTask) (string, error) {
			// 会话**不**在任务结束时删除:恢复完成之后 UI 还要从 /restore/status 读
			// 九阶段序列、可见记录与结果(taskBus 的终态记录同样保留在内存里)。
			// 注册表按容量淘汰(s.put 里 pruneLocked)。
			return h.runCloudSaveRestore(ctx, task, sess, deps, opts, body, confirmTimeout)
		})
	if err != nil {
		csRestores.remove(taskID)
		if errors.Is(err, errTaskBusy) {
			writeErr(w, http.StatusConflict, "这台服务器已有云存档恢复在执行,请等它结束。")
			return
		}
		writeErr(w, http.StatusInternalServerError, "启动恢复任务失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "started": true, "async": true, "task_id": t.id,
		"server": serverName, "backup_id": id, "target_is_new": body.NewServer,
		// 生效的等待上限(夹取后):与 /restore/status 的 confirm_timeout_sec 同值同单位。
		"confirm_timeout_sec": int(confirmTimeout / time.Second),
		"overwrite_warning":   cloudsave.RestoreOverwriteWarning,
		"visibility_notice":   cloudsave.RestoreVisibilityNotice(),
		"cancellable":         cloudsave.RestoreCancellableBoundaries(),
	})
}

// runCloudSaveRestore 是任务体:把九阶段、进度、确认闸门与取消接到 taskBus。
func (h *Handler) runCloudSaveRestore(ctx context.Context, task *asyncTask, sess *csRestoreSession,
	deps cloudSaveDeps, opts cloudsave.RestoreOptions, body cloudSaveRestoreBody,
	confirmTimeout time.Duration) (string, error) {

	opts.LocalFacts.ExistingPaths = h.csExistingPathFacts(body.JavaPath)
	confirm := func(cctx context.Context, preview cloudsave.RestorePreview) cloudsave.ConfirmDecision {
		if body.AutoConfirm {
			// 一键恢复:记一条"已按请求自动确认"(不是静默:它在响应与记录里都可见)。
			return cloudsave.ConfirmDecision{OK: true, Decisions: body.Decisions}
		}
		waitCtx, cancel := context.WithTimeout(cctx, confirmTimeout)
		defer cancel()
		// 记下**真正**用的截止时刻(取自等待 context)⇒ /restore/status 能回显
		// "还剩多少秒",而不是让 UI 自己从启动参数倒计时。
		if dl, ok := waitCtx.Deadline(); ok {
			sess.setConfirmDeadline(dl)
		}
		select {
		case d := <-sess.confirmCh:
			if d.Decisions == nil {
				d.Decisions = body.Decisions
			}
			return d
		case <-waitCtx.Done():
			sess.mu.Lock()
			sess.detail = "等待确认超时:目标目录一个字节都没动"
			sess.mu.Unlock()
			return cloudsave.ConfirmDecision{OK: false}
		}
	}
	res := cloudsave.RunRestore(ctx, opts,
		cloudsave.RestoreDeps{
			Client: csMetadataReader(deps.client),
			// 字节读走 **transfer 域**(端点在服务里解析一次;这里只是取它的当前值)。
			TransferBase:          deps.svc.Endpoints().Transfer,
			Token:                 deps.token,
			Server:                csServerControl{h},
			ReserveTarget:         h.reserveCloudRestoreTarget,
			TargetIdentity:        h.cloudRestoreTargetIdentity,
			CheckRecipe:           checkLinuxCloudRecipe,
			CheckEnvironment:      h.checkCloudEnvironment,
			PrepareEnvironment:    h.prepareCloudEnvironment,
			InvalidateEnvironment: h.invalidateCloudEnvironment,
		}, confirm, func(p cloudsave.RestoreProgress) {
			sess.note(p)
			if p.Detail != "" {
				task.setDetail(cloudSaveRestoreTitle + " · " + p.Label + " · " + p.Detail)
			} else {
				task.setDetail(cloudSaveRestoreTitle + " · " + p.Label)
			}
			if p.Percent >= 0 {
				task.setProgress(float64(p.Percent))
			}
			if p.AwaitingConfirmation {
				task.setCancelNote("已取消;此时还没落地任何文件,目标目录一个字节都没动。")
			} else {
				task.setCancelNote("已取消;已经落地的文件**不回滚**(不会删你刚恢复的数据)。")
			}
		})
	sess.setResult(res)
	if res.Cancelled {
		if res.ZeroChanges {
			return "", errTaskCancelled
		}
		if !res.State.ApplyStarted && res.State.CreatedByThisCall {
			task.setCancelNote("存档尚未写入，已登记的新服务器和初始文件保留。")
			return "", errTaskCancelled
		}
		// 落地之后取消:不是失败,但任务仍是"已取消"(文件保留)。
		return "已取消;已经落地的文件保留(" + itoaInt(len(res.Merge.Written)) + " 个),不回滚。", errTaskCancelled
	}
	if !res.OK {
		return "", errors.New(res.Error)
	}
	msg := "云存档恢复完成:" + opts.TargetName
	if res.Parts > 1 {
		msg += "(" + itoaInt(res.Parts) + " 卷)"
	}
	if res.EnvironmentMode == "manual" {
		msg += " · 请手动配置启动环境"
	} else if res.EnvironmentReady {
		msg += " · 已补齐启动环境"
	} else if !res.PreStart.OK {
		msg += " · 启动前置校验未通过:" + res.PreStart.Reason
	}
	if res.PreStart.Started {
		msg += " · 已启动"
	}
	return msg, nil
}

// csExistingPathFacts 汇总"本机已存在的路径"(三层配置里判"本机能不能用这个路径")。
func (h *Handler) csExistingPathFacts(javaPath string) []string {
	out := []string{}
	if strings.TrimSpace(javaPath) != "" && cloudsave.PathExistsOnDisk(javaPath) {
		out = append(out, javaPath)
	}
	return out
}

// cloudSaveRestoreConfirm 确认继续(阶段 4 → 5):
// 只有停在"展示将要恢复什么并确认"的那次恢复才接受确认。
func (h *Handler) cloudSaveRestoreConfirm(w http.ResponseWriter, r *http.Request) {
	var body cloudSaveRestoreBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	sess, ok := h.csRestoreSessionOf(body)
	if !ok {
		writeErr(w, http.StatusBadRequest, "没有正在等待确认的云存档恢复任务")
		return
	}
	sess.mu.Lock()
	awaiting := sess.awaiting
	preview := sess.preview
	environmentChoice := sess.environmentChoice
	sess.mu.Unlock()
	if !awaiting {
		writeErr(w, http.StatusConflict, "这次恢复当前不在等待确认(阶段 4 已过或已结束)")
		return
	}
	if body.Mode != "" && body.Mode != "manual" && body.Mode != cloudsave.UploadSmart {
		writeErr(w, http.StatusBadRequest, "请选择智能恢复或手动恢复")
		return
	}
	if environmentChoice && body.Mode == "" {
		writeErr(w, http.StatusBadRequest, "请选择智能恢复或手动恢复")
		return
	}
	if body.Mode == cloudsave.UploadSmart && (preview == nil || !preview.SmartAvailable) {
		writeErr(w, http.StatusBadRequest, "此备份暂不能智能恢复，请检查恢复确认信息")
		return
	}
	select {
	case sess.confirmCh <- cloudsave.ConfirmDecision{OK: true, Mode: body.Mode, Decisions: body.Decisions}:
	default:
		// 已经投过一次(重复点确认)⇒ 幂等返回。
	}
	sess.clearAwaiting()
	writeJSON(w, map[string]any{"ok": true, "confirmed": true, "task_id": sess.taskID,
		"stage": cloudsave.RestoreStepName(cloudsave.StepRegisterTargetServer)})
}

// cloudSaveRestoreCancel 取消一次恢复。
//
// 两条路径:
//   - 还在阶段 4 等确认 ⇒ 投"取消"给确认闸门(此时**零改动**);
//   - 其余情况 ⇒ 取消任务 ctx(阶段 6 之后取消**不回滚**已落地的文件)。
func (h *Handler) cloudSaveRestoreCancel(w http.ResponseWriter, r *http.Request) {
	var body cloudSaveRestoreBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	sess, ok := h.csRestoreSessionOf(body)
	if !ok {
		if server.ValidateName(body.Server) == nil &&
			body.TaskID == taskKey("cloudsave-environment-", body.Server) && h.tasks.cancel(body.TaskID) {
			writeJSON(w, map[string]any{"ok": true, "cancelling": true, "task_id": body.TaskID,
				"note": "已取消补齐环境，已恢复的存档保留。"})
			return
		}
		writeErr(w, http.StatusBadRequest, "没有正在运行的云存档恢复任务")
		return
	}
	sess.mu.Lock()
	awaiting := sess.awaiting
	stage := sess.stage
	applied := stage >= int(cloudsave.StepApplyFiles) || sess.result != nil && sess.result.State.ApplyStarted
	registering := sess.targetIsNew && !awaiting && stage >= int(cloudsave.StepConfirmBeforeApply)
	sess.mu.Unlock()
	if awaiting {
		select {
		case sess.confirmCh <- cloudsave.ConfirmDecision{OK: false}:
		default:
		}
	}
	h.tasks.cancel(sess.taskID)
	note := "取消已受理:此时还没落地任何文件,目标目录**零改动**。"
	if applied {
		note = "取消已受理:已经落地的文件**不回滚**(不会删你刚恢复的数据)。"
	} else if registering {
		note = "取消已受理，已经登记的服务器和初始文件将保留。"
	}
	writeJSON(w, map[string]any{"ok": true, "cancelling": true, "task_id": sess.taskID,
		"stage": stage, "zero_changes": !applied && !registering, "note": note,
		"cancellable": cloudsave.RestoreCancellableBoundaries()})
}

// cloudSaveRestoreStatus 报告一次恢复的阶段/预览/记录(以及任务中心的视图)。
func (h *Handler) cloudSaveRestoreStatus(w http.ResponseWriter, r *http.Request) {
	if h.cfg == nil {
		writeErr(w, http.StatusInternalServerError, "配置未就绪")
		return
	}
	serverName := strings.TrimSpace(r.URL.Query().Get("server"))
	taskID := strings.TrimSpace(r.URL.Query().Get("task_id"))
	if taskID == "" && serverName != "" {
		taskID = taskKey(cloudSaveRestoreTaskPrefix, serverName)
	}
	out := map[string]any{"ok": true, "task_id": taskID,
		"stages":      cloudsave.RestoreStepMap(),
		"cancellable": cloudsave.RestoreCancellableBoundaries()}
	if taskID == "" {
		writeJSON(w, out)
		return
	}
	if view, found := h.tasks.view(taskID); found {
		out["task"] = view
	}
	if sess, found := csRestores.get(taskID); found {
		for k, v := range sess.view() {
			if k == "task_id" || k == "stages" || k == "cancellable" {
				continue
			}
			out[k] = v
		}
		out["found"] = true
	} else {
		out["found"] = false
	}
	writeJSON(w, out)
}

// csRestoreSessionOf 按 task_id(或 server)定位会话。
func (h *Handler) csRestoreSessionOf(body cloudSaveRestoreBody) (*csRestoreSession, bool) {
	taskID := strings.TrimSpace(body.TaskID)
	if taskID == "" {
		taskID = taskKey(cloudSaveRestoreTaskPrefix, strings.TrimSpace(body.Server))
	}
	return csRestores.get(taskID)
}
