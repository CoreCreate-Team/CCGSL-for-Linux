package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

// serverListItem 服务器列表项 = 记录 + 运行阶段(前端据此区分已停止 / 启动中 /
// 运行中 / 启动失败,并直接展示失败原因)。
type serverListItem struct {
	server.Record
	RuntimeState  string `json:"runtime_state"`
	RuntimeReason string `json:"runtime_reason,omitempty"`
	RuntimePID    int    `json:"runtime_pid,omitempty"`
}

func (h *Handler) listServers(w http.ResponseWriter, r *http.Request) {
	recs := h.svc.List()
	out := make([]serverListItem, 0, len(recs))
	for _, rec := range recs {
		item := serverListItem{Record: rec, RuntimeState: "stopped"}
		if st, ok := h.svc.StatusOf(rec.Name); ok {
			item.RuntimeState = st.State
			item.RuntimeReason = st.Reason
			item.RuntimePID = st.PID
		}
		out = append(out, item)
	}
	writeJSON(w, map[string]any{"servers": out})
}

// serverRuntime 单台服务器运行阶段:已停止 / 启动中 / 运行中 / 启动失败
// (+原因/退出码/控制台尾部);前端在点击启动/停止后轮询该接口。
func (h *Handler) serverRuntime(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	st, ok := h.svc.StatusOf(name)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	st.ConsoleTail = h.svc.ConsoleTail(name, 4096)
	writeJSON(w, st)
}

func (h *Handler) createServer(w http.ResponseWriter, r *http.Request) {
	var p struct {
		server.Record
		// 新建页/下载页用 type 传核心类型,而记录字段是 server_type;
		// 两者都接受,避免落库后 server_type 变成空字符串(界面无类型徽标)。
		Type           string `json:"type"`
		BedrockVersion string `json:"bedrock_version"`
		BedrockSource  string `json:"bedrock_download_source"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	if p.Record.Type == "" {
		p.Record.Type = p.Type
	} else if p.Type == "" {
		p.Type = p.Record.Type
	}
	// 基岩版:BDS zip 下载解压 + server.properties 模板,无需 Java/核心。
	if strings.EqualFold(p.Type, "bedrock") {
		res := h.createBedrockServer(r.Context(), p.Name, p.BedrockVersion, p.BedrockSource)
		if ok, _ := res["ok"].(bool); !ok {
			writeErr(w, 502, fmt.Sprint(res["error"]))
			return
		}
		writeJSON(w, res)
		return
	}
	if err := h.svc.Create(p.Record); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "name": p.Name})
}

// detectFolder 扫描一个已存在的服务端文件夹(导入前预览)。
func (h *Handler) detectFolder(w http.ResponseWriter, r *http.Request) {
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dir == "" {
		writeErr(w, 400, "缺少 dir")
		return
	}
	writeJSON(w, server.DetectFolder(dir))
}

// importServer 导入外部服务端文件夹(不复制文件):
// launch=command 用 CCGSL 命令托管(自动识别核心);launch=script 用文件夹内脚本启动。
func (h *Handler) importServer(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Name      string `json:"name"`
		Dir       string `json:"dir"`
		Launch    string `json:"launch"`
		Script    string `json:"script"`
		JavaPath  string `json:"java_path"`
		MinMemory int    `json:"min_memory"`
		MaxMemory int    `json:"max_memory"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	if strings.TrimSpace(p.Dir) == "" || strings.TrimSpace(p.Name) == "" {
		writeErr(w, 400, "缺少 name 或 dir")
		return
	}
	det := server.DetectFolder(p.Dir)
	if ok, _ := det["exists"].(bool); !ok {
		writeErr(w, 400, "文件夹不存在: "+p.Dir)
		return
	}
	if _, exists := h.svc.Get(p.Name); exists {
		writeErr(w, 400, "服务器已存在: "+p.Name)
		return
	}
	javaPath := p.JavaPath
	if javaPath == "" {
		javaPath = h.cfg.Str("Software", "javaPath", "java")
	}
	minMem, maxMem := p.MinMemory, p.MaxMemory
	if minMem <= 0 {
		minMem = defaultMinMemMB
	}
	if maxMem <= 0 {
		maxMem = defaultMaxMemMB
	}
	rec := server.Record{
		Name: p.Name, ExternalDir: p.Dir, JavaPath: javaPath,
		MinMemMB: minMem, MaxMemMB: maxMem,
		OutputDecode: "utf-8", InputEncode: "follow",
		// 导入时就把"这是不是 MC 服务端"定下来(DetectFolder 已算好):
		// 脚本启动方式(external)不天然等于"不是 MC",前端据此决定要不要显示
		// 编辑配置文件/计划任务/错误分析/服务器设置 四个标签页与概览页信息面板。
		McServer: boolPtr(server.IsMcServerFolder(det)),
	}
	if strings.EqualFold(p.Launch, "script") {
		script := strings.TrimSpace(p.Script)
		if script == "" {
			script, _ = det["script"].(string)
		}
		if script == "" {
			writeErr(w, 400, "该文件夹内未找到启动脚本,请指定脚本路径")
			return
		}
		rec.Type = "external"
		rec.CoreFile = script
		rec.StopCommands = []string{"stop"}
	} else {
		core, _ := det["core_file"].(string)
		bedrock, _ := det["bedrock"].(bool)
		switch {
		case bedrock:
			rec.Type = "bedrock"
			rec.CoreFile = "bedrock_server"
			rec.MinMemMB, rec.MaxMemMB = 0, 0
		case core != "":
			rec.Type = "java"
			rec.CoreFile = core
			rec.Args = []string{"nogui"}
		default:
			writeErr(w, 400, "未在文件夹内识别到服务端核心(.jar),请改用脚本启动方式")
			return
		}
	}
	if err := h.svc.Create(rec); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "name": rec.Name, "type": rec.Type,
		"core_file": rec.CoreFile, "detected": det})
}

// importZipServer 服务端压缩包开服:解压已有服务端 zip 到开服目录并识别核心。
func (h *Handler) importZipServer(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Name       string `json:"name"`
		Path       string `json:"path"`
		JavaPath   string `json:"java_path"`
		MinMemory  int    `json:"min_memory"`
		MaxMemory  int    `json:"max_memory"`
		AcceptEULA *bool  `json:"accept_eula"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	name := strings.TrimSpace(p.Name)
	path := strings.TrimSpace(p.Path)
	if err := server.ValidateName(name); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if name == "" || path == "" {
		writeErr(w, 400, "缺少 name 或 path")
		return
	}
	if _, exists := h.svc.Get(name); exists {
		writeErr(w, 400, "服务器已存在: "+name)
		return
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		writeErr(w, 400, "压缩包不存在: "+path)
		return
	}
	javaPath := p.JavaPath
	if javaPath == "" {
		javaPath = h.cfg.Str("Software", "javaPath", "java")
	}
	minMem, maxMem := p.MinMemory, p.MaxMemory
	if minMem <= 0 {
		minMem = defaultMinMemMB
	}
	if maxMem <= 0 {
		maxMem = defaultMaxMemMB
	}
	dir := filepath.Join(h.cfg.ServerRoot(), name)
	if err := os.MkdirAll(h.cfg.ServerRoot(), 0o755); err != nil {
		writeErr(w, 500, "无法准备开服目录")
		return
	}
	if _, err := os.Lstat(dir); err == nil {
		writeErr(w, 409, "目标目录已存在，请使用其他服务器名称")
		return
	} else if !os.IsNotExist(err) {
		writeErr(w, 500, "无法检查目标目录")
		return
	}
	stage, err := os.MkdirTemp(h.cfg.ServerRoot(), ".ccgsl-import-")
	if err != nil {
		writeErr(w, 500, "无法准备导入暂存目录")
		return
	}
	stageInfo, err := os.Lstat(stage)
	if err != nil {
		writeErr(w, 500, "无法检查导入暂存目录")
		return
	}
	defer func() {
		if current, err := os.Lstat(stage); err == nil && os.SameFile(stageInfo, current) {
			_ = os.RemoveAll(stage)
		}
	}()
	rec := server.Record{
		Name: name, Type: "java", JavaPath: javaPath, MinMemMB: minMem, MaxMemMB: maxMem,
		OutputDecode: "utf-8", InputEncode: "follow", AcceptEULA: p.AcceptEULA,
	}
	mc, build, quilt, inspectErr := source.InspectQuiltArchive(path)
	if inspectErr != nil {
		writeErr(w, 400, "无法识别服务端压缩包: "+inspectErr.Error())
		return
	}
	if quilt {
		rec.JavaPath = p.JavaPath
		if err := h.prepareQuiltServer(r.Context(), &rec, mc, build, path, stage); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	} else if err := server.UnzipInto(path, stage); err != nil {
		writeErr(w, 400, "解压失败: "+err.Error())
		return
	}
	det := server.DetectFolder(stage)
	switch {
	case quilt:
		// The verified Quilt launcher is server.jar; minecraft.jar is a dependency.
	case det["bedrock"] == true:
		rec.Type = "bedrock"
		rec.CoreFile = "bedrock_server"
		rec.MinMemMB, rec.MaxMemMB = 0, 0
	case fmt.Sprint(det["core_file"]) != "" && fmt.Sprint(det["core_file"]) != "<nil>":
		rec.CoreFile = fmt.Sprint(det["core_file"])
		rec.Args = []string{"nogui"}
	default:
		if s := fmt.Sprint(det["script"]); s != "" && s != "<nil>" {
			rec.Type = "external"
			rec.CoreFile = s
			rec.StopCommands = []string{"stop"}
		} else {
			writeErr(w, 400, "解压后未识别到服务端核心(.jar)或启动脚本")
			return
		}
	}
	if err := h.svc.CreateFromStaged(rec, stage); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrExist) {
			status = http.StatusConflict
		}
		writeErr(w, status, err.Error())
		return
	}
	det["dir"] = dir
	det["folder_name"] = name
	writeJSON(w, map[string]any{"ok": true, "name": rec.Name, "type": rec.Type,
		"core_file": rec.CoreFile, "dir": dir, "detected": det})
}

func (h *Handler) deleteServer(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Delete(r.PathValue("name")); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) startServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// 启动失败(核心缺失 / Java 不可用 / 目录不存在 / 已在运行)返回明确中文原因,
	// 前端据此弹框提示,不出现「ok:true 但服务器其实没起来」的静默失败。
	if err := h.svc.Start(name); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	state, running := "starting", true
	if st, ok := h.svc.StatusOf(name); ok {
		state, running = st.State, st.Running
	}
	writeJSON(w, map[string]any{"ok": true, "name": name, "state": state, "running": running})
}

func (h *Handler) stopServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := h.svc.Stop(name); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	state := "stopped"
	if st, ok := h.svc.StatusOf(name); ok {
		state = st.State
	}
	writeJSON(w, map[string]any{"ok": true, "name": name, "state": state})
}

func (h *Handler) serverLog(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := h.svc.Get(name); !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	writeJSON(w, map[string]any{"server_name": name, "log_tail": h.svc.LogTail(name, serverLogTailBytes)})
}

// replaceCore 更换服务器核心:把主机上的新核心文件复制进服务器目录,可选删除旧核心。
func (h *Handler) replaceCore(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rec, ok := h.svc.Get(name)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	var p struct {
		Path      string `json:"path"`
		DeleteOld bool   `json:"delete_old"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	src := strings.TrimSpace(p.Path)
	if src == "" {
		writeErr(w, 400, "请选择新的核心文件")
		return
	}
	st, err := os.Stat(src)
	if err != nil || st.IsDir() {
		writeErr(w, 400, "文件不存在: "+src)
		return
	}
	base := filepath.Base(src)
	if !strings.HasSuffix(strings.ToLower(base), ".jar") {
		writeErr(w, 400, "核心文件必须是 .jar")
		return
	}
	dir, release, ok := h.serverDirectoryOperation(w, name, "更换服务器核心")
	if !ok {
		return
	}
	defer release()
	_, releaseSource, err := h.svc.AcquireDirectoryPathOperation(filepath.Dir(src), "读取服务器核心")
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	defer releaseSource()
	dst := filepath.Join(dir, base)
	if src != dst {
		in, err := os.Open(src)
		if err != nil {
			writeErr(w, 500, "读取核心失败: "+err.Error())
			return
		}
		defer in.Close()
		out, err := os.Create(dst)
		if err != nil {
			writeErr(w, 500, "写入核心失败: "+err.Error())
			return
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			writeErr(w, 500, "写入核心失败: "+err.Error())
			return
		}
		out.Close()
	}
	old := rec.CoreFile
	if err := h.svc.UpdateSettings(name, server.SettingsPatch{CoreFile: base}); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	deleted := false
	if p.DeleteOld && old != "" && old != base {
		oldPath := filepath.Join(dir, old)
		if err := os.Remove(oldPath); err == nil {
			deleted = true
		}
	}
	writeJSON(w, map[string]any{"ok": true, "core_file": base, "old_deleted": deleted})
}

func (h *Handler) setServerSettings(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var p struct {
		Name         string   `json:"name"`
		JavaPath     string   `json:"java_path"`
		MinMemory    *int     `json:"min_memory"`
		MaxMemory    *int     `json:"max_memory"`
		OutputDecode string   `json:"output_decoding"`
		InputEncode  string   `json:"input_encoding"`
		AutoRestart  *bool    `json:"restart_when_crashed"`
		CoreFile     string   `json:"core_file_name"`
		StopCommands []string `json:"stop_commands"`
		Args         []string `json:"args"`
		MemoryUnit   string   `json:"memory_unit"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	if err := h.svc.UpdateSettings(name, server.SettingsPatch{
		JavaPath: p.JavaPath, MinMemMB: p.MinMemory, MaxMemMB: p.MaxMemory,
		OutputDecode: p.OutputDecode, InputEncode: p.InputEncode,
		AutoRestart: p.AutoRestart, CoreFile: p.CoreFile,
		StopCommands: p.StopCommands, Args: p.Args, MemoryUnit: p.MemoryUnit,
	}); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, server.ErrDirectoryBusy) {
			status = http.StatusConflict
		}
		writeErr(w, status, err.Error())
		return
	}
	finalName := name
	// 名称变更(重命名目录 + 记录)。
	if nn := strings.TrimSpace(p.Name); nn != "" && nn != name {
		if err := h.svc.Rename(name, nn); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		finalName = nn
	}
	writeJSON(w, map[string]any{"ok": true, "name": finalName})
}

// serverDirInfo 返回服务器目录的绝对路径(Web 版无法打开资源管理器,改为展示路径)。
func (h *Handler) serverDirInfo(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := h.svc.Get(name); !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	dir := h.svc.Dir(name)
	writeJSON(w, map[string]any{"server_name": name, "dir": dir})
}

// killServer 强制终止进程(不等优雅退出)。
func (h *Handler) killServer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := h.svc.Kill(name); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	state := "stopped"
	if st, ok := h.svc.StatusOf(name); ok {
		state = st.State
	}
	writeJSON(w, map[string]any{"ok": true, "name": name, "state": state})
}

// boolPtr 取布尔值的地址:Record.McServer 用 *bool 区分"没判过(null)"与
// "明确判为不是 MC(false)",JSON 里前者省略、后者写出 false。
func boolPtr(v bool) *bool { return &v }
