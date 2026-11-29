package api

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/download"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/modpack"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

type TaskView struct {
	ID    string `json:"id"`
	RunID string `json:"run_id,omitempty"`
	Kind  string `json:"kind"` // download / deploy / convert / install / update / backup / sched
	Title string `json:"title"`
	// Server 是任务所属服务器;ServerName 是同一值的兼容别名 —— 任务中心(TasksPage)
	// 读 server,「管理服务器」页的后台任务徽标读 server_name,两个字段都给,前端都不用改。
	Server     string  `json:"server,omitempty"`
	ServerName string  `json:"server_name,omitempty"`
	Progress   float64 `json:"progress"` // 0-100,-1 表示未知
	Status     string  `json:"status"`   // queued / running / done / failed / cancelled
	Detail     string  `json:"detail,omitempty"`
	Created    int64   `json:"created_at"`
	Finished   int64   `json:"finished_at,omitempty"`
	Cancel     bool    `json:"cancel"` // 是否可取消
	// CancelURL / ClearURL 是前端按钮应该调的接口(cancel 为真时才有值)。
	// 前端可以完全按这两个字段渲染按钮,不必再维护 ID→端点的映射表。
	CancelURL string `json:"cancel_url,omitempty"`
	ClearURL  string `json:"clear_url,omitempty"`
}

// ScheduledView 是计划任务视图(含触发/动作文案与下次执行时间)。
type ScheduledView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Server     string `json:"server_name"`
	Type       string `json:"type"`
	Cron       string `json:"cron,omitempty"`
	Pattern    string `json:"pattern,omitempty"`
	Action     string `json:"action"`
	Value      string `json:"value,omitempty"`
	Enabled    bool   `json:"enabled"`
	Trigger    string `json:"trigger_text"`
	ActionText string `json:"action_text"`
	NextRun    string `json:"next_run,omitempty"`
	Executed   bool   `json:"executed,omitempty"`
}

// listTaskCenter 聚合后台任务(下载/Steam 部署/整合包转换/Java 安装/自更新/
// 基岩版下载与开服/备份与恢复/模组安装/SteamCMD 安装)与全部服务器的计划任务。
func (h *Handler) listTaskCenter(w http.ResponseWriter, r *http.Request) {
	active := []TaskView{}
	done := []TaskView{}

	// appendView 按状态把任务分派到「运行中」或「已执行」列表,
	// 并补齐 server_name 兼容别名(管理服务器页的「部署中/转换中」徽标按它匹配)。
	appendView := func(v TaskView) {
		v.ServerName = v.Server
		if v.Status == "done" || v.Status == "failed" || v.Status == "cancelled" {
			done = append(done, v)
		} else {
			active = append(active, v)
		}
	}

	for _, t := range h.dl.List() {
		progress := -1.0
		if t.Size > 0 {
			progress = float64(t.Received) * 100.0 / float64(t.Size)
			if progress > 100 {
				progress = 100
			}
		}
		detail := ""
		if t.Speed > 0 && t.Status == download.StatusDownloading {
			detail = humanRate(t.Speed)
		}
		// 下载任务的取消与清除是同一个接口(DELETE /api/downloads/{id}:
		// 先取消运行中的任务,再把任务从列表移除)。
		dlURL := "/api/downloads/" + url.PathEscape(t.ID)
		// paused 也要给「取消任务」:paused 是**非终态**任务,取消入口由后端
		// DELETE /api/downloads/{id} 处理(关掉暂停闸门 + 取消 ctx → goroutine 退出并清掉
		// .part 半成品);但**不给**「清除记录」—— paused 不是终态记录,清掉会让用户
		// 以为任务已结束。
		cancellable := t.Status == download.StatusDownloading || t.Status == download.StatusQueued ||
			t.Status == download.StatusPaused
		v := TaskView{
			ID: t.ID, Kind: "download", Title: downloadTaskTitle(t), Server: t.Server,
			Progress: progress, Status: mapDownloadStatus(t.Status), Detail: detail,
			Created: t.CreatedAt, Finished: t.FinishedAt,
			Cancel:   cancellable,
			ClearURL: dlURL,
		}
		if v.Cancel {
			v.CancelURL = dlURL
		}
		appendView(v)
	}

	// Steam 部署 / SteamCMD 安装。
	// 注意:h.steam.Status()["deploy"] 里放的是**命名类型** steam.DeployState,
	// 必须按该类型断言(按匿名结构体断言恒为 false,部署任务就进不了「运行中」列表)。
	if st := h.steam.Status(); st != nil {
		if dep, ok := steamDeployState(st["deploy"]); ok && dep.Status != "" && dep.Status != "idle" {
			v := TaskView{
				ID: "steam-deploy", Kind: "deploy", Server: dep.Server,
				Title: "Steam 部署 " + dep.Game, Progress: dep.Progress,
				Status: mapGenericStatus(dep.Status), Detail: deployDetail(dep),
				Created: dep.StartedAt,
			}
			// 运行中 → 取消:POST /api/steam/cancel 会杀掉整个 SteamCMD 进程组,
			// 并把状态立刻置为 cancelled。
			// 终态 → 清除记录:同一个端点在没有运行中部署时会把状态机复位为 idle
			// (见 steam.Manager.Cancel)。
			if v.Status == "running" || v.Status == "queued" {
				v.Cancel = true
				v.CancelURL = "/api/steam/cancel"
			} else {
				v.ClearURL = "/api/steam/cancel"
			}
			appendView(v)
		}
	}

	// 整合包转换(同样是命名类型 modpack.State,见 steamDeployState 的注释)。
	if st := h.modpack.Status(); st != nil {
		if cv, ok := modpackState(st["convert"]); ok && cv.Status != "" && cv.Status != "idle" {
			v := TaskView{
				ID: "modpack-convert", Kind: "convert", Server: cv.Server,
				Title: "整合包转换", Progress: -1,
				Status: mapGenericStatus(cv.Status), Detail: convertDetail(cv),
			}
			// 同 steam-deploy:运行中给取消入口,终态给清除记录入口
			// (POST /api/modpack/cancel 在无运行中转换时会把状态机复位为 idle,
			// 见 modpack.Manager.Cancel)。
			if v.Status == "running" || v.Status == "queued" {
				v.Cancel = true
				v.CancelURL = "/api/modpack/cancel"
			} else {
				v.ClearURL = "/api/modpack/cancel"
			}
			appendView(v)
		}
	}

	// Java 一键安装(下载 → 解压 → 注册 PATH):状态机见 java_install.go。
	// 取消 POST /api/java/install/cancel,清除记录 POST /api/java/install/clear。
	if v, ok := h.javaInstall.taskView(); ok {
		h.javaInstall.listURLs(&v)
		appendView(v)
	}

	// 客户端自更新(设置页「立即更新」,状态机 updateState 见 api.go):
	// 带创建/结束时间与取消入口(替换可执行文件阶段不可取消,见 updateCancel)。
	if uv, ok := currentUpdateTaskView(); ok {
		appendView(uv)
	}

	// API 层长任务(基岩版 BDS 下载/开服、备份、恢复、模组安装、SteamCMD 安装):
	// 由 tasks_async.go 的注册表托管,取消/清除走 /api/tasks/{id}/cancel|clear。
	for _, v := range h.tasks.views() {
		appendView(v)
	}

	// AI 助手自己执行的任务:一轮 run 投影成一条(kind=ai,见 tasks_ai.go)。
	// 放在最后:同一时刻只有一条,顺序上永远排在其它后台任务之后,不抢它们的位次。
	for _, v := range h.aiRunTasks() {
		appendView(v)
	}

	scheduled := []ScheduledView{}
	for _, t := range h.sched.Views("") {
		sv := ScheduledView{
			ID: t.ID, Name: t.Name, Server: t.Server, Type: t.Type, Cron: t.Cron,
			Pattern: t.Pattern, Action: t.Action, Value: t.Value, Enabled: t.Enabled,
			Trigger: t.Trigger, ActionText: t.ActionTx, Executed: t.Extra.Executed,
		}
		if t.NextRun > 0 && t.Enabled {
			sv.NextRun = time.Unix(t.NextRun, 0).Format("2006-01-02 15:04:05")
		}
		scheduled = append(scheduled, sv)

		// 计划任务的「执行过程」投影:后端把最近一次执行记在 LastRun /
		// Extra.ExecutedAt 上(一次性任务另记 Executed),这里把它投影成
		// 任务中心的已执行条目(kind=sched)。注意这是「最近一次执行的结果」,
		// 不是执行中的实时进度(计划任务动作本身是秒级操作,没有中间态)。
		ts := t.LastRun
		if t.Extra.ExecutedAt > 0 {
			ts = t.Extra.ExecutedAt
		}
		if ts <= 0 {
			continue
		}
		appendView(TaskView{
			ID: "sched-" + t.ID, Kind: "sched", Server: t.Server,
			Title: "计划任务 " + t.Name, Progress: 100, Status: "done",
			Detail: "已执行: " + t.ActionTx, Created: ts, Finished: ts,
		})
	}

	writeJSON(w, map[string]any{
		"active":    active,
		"done":      done,
		"scheduled": scheduled,
	})
}

// downloadTaskTitle 是下载任务在任务中心里的标题:有 Label 用 Label(发起方挂的
// 说明性名字,如 AI 的「Java 21 安装」),否则用文件名(默认行为,逐字节不变)。
func downloadTaskTitle(t download.Task) string {
	if t.Label != "" {
		return t.Label
	}
	return t.File
}

// steamDeployState 读 h.steam.Status()["deploy"] 的部署状态。
// steamDeployState 读 h.steam.Status()["deploy"] 的部署状态(命名类型
// steam.DeployState,见 steam.go 的 Status)。
func steamDeployState(v any) (steam.DeployState, bool) {
	d, ok := v.(steam.DeployState)
	return d, ok
}

// modpackState 读 h.modpack.Status()["convert"] 的转换状态。
// 同样是命名类型 modpack.State(见 modpack.go 的 Status),不能按匿名结构体断言。
func modpackState(v any) (modpack.State, bool) {
	s, ok := v.(modpack.State)
	return s, ok
}

// deployDetail 给任务中心的任务详情:优先报错,其次日志最后一行(通常是进度行)。
func deployDetail(d steam.DeployState) string {
	if d.Error != "" {
		return d.Error
	}
	return lastLogLine(d.LogTail)
}

func convertDetail(s modpack.State) string {
	if s.Error != "" {
		return s.Error
	}
	return lastLogLine(s.LogTail)
}

// lastLogLine 取日志尾部最后一条非空行(截断到 120 字符,保留行尾的进度信息)。
func lastLogLine(tail string) string {
	lines := strings.Split(strings.TrimRight(tail, "\r\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(strings.TrimRight(lines[i], "\r"))
		if line == "" {
			continue
		}
		if len(line) > 120 {
			line = "…" + line[len(line)-120:]
		}
		return line
	}
	return ""
}

// currentUpdateTaskView 把 api.go 里的自更新状态机投影成任务中心视图。
// Started/Finished 提供创建/结束时间;Cancel 在「更新进行中且还没进入替换可执行
// 文件阶段」时为真(与 updateCancel 一致)。
func currentUpdateTaskView() (TaskView, bool) {
	updateState.Lock()
	status, pct, msg, errMsg := updateState.Status, updateState.Pct, updateState.Msg, updateState.Err
	started, finished := updateState.Started, updateState.Finished
	cancellable := updateState.Cancel != nil
	updateState.Unlock()
	if status == "" || status == "idle" {
		return TaskView{}, false
	}
	detail := msg
	if detail == "" {
		detail = errMsg
	}
	v := TaskView{
		ID: "self-update", Kind: "update", Title: "客户端自更新",
		Progress: float64(pct), Status: mapGenericStatus(status), Detail: detail,
	}
	if !started.IsZero() {
		v.Created = started.Unix()
	}
	if !finished.IsZero() {
		v.Finished = finished.Unix()
	}
	switch {
	case status == "running" && cancellable && pct < 95:
		v.Cancel = true
		v.CancelURL = "/api/update/cancel"
	case status != "running":
		v.ClearURL = "/api/update/clear"
	}
	return v, true
}

func mapGenericStatus(s string) string {
	switch s {
	case "installing", "deploying", "converting", "running":
		return "running"
	case "done":
		return "done"
	case "failed":
		return "failed"
	case "cancelled":
		return "cancelled"
	default:
		return s
	}
}

// mapDownloadStatus 把下载任务的状态(download.TaskStatus)映射成任务中心
// TaskView.Status 的取值:任务中心用 "running" 表示「进行中」,与下载侧的
// "downloading" 不同名(两边是不同词表,不能互相替换)。
func mapDownloadStatus(s download.TaskStatus) string {
	switch s {
	case download.StatusQueued:
		return "queued"
	case download.StatusDownloading:
		return "running"
	case download.StatusDone:
		return "done"
	case download.StatusFailed:
		return "failed"
	case download.StatusCancelled:
		return "cancelled"
	default:
		return string(s)
	}
}

func humanRate(bps int64) string {
	switch {
	case bps >= 1<<20:
		return trimZero(float64(bps)/(1<<20)) + " MB/s"
	case bps >= 1<<10:
		return trimZero(float64(bps)/(1<<10)) + " KB/s"
	default:
		return trimZero(float64(bps)) + " B/s"
	}
}

func trimZero(v float64) string {
	if v >= 10 {
		return strconv.Itoa(int(v + 0.5))
	}
	whole := int(v)
	frac := int((v-float64(whole))*10 + 0.5)
	if frac == 10 {
		whole++
		frac = 0
	}
	return strconv.Itoa(whole) + "." + strconv.Itoa(frac)
}
