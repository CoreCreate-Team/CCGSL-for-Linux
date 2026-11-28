package api

// datadir.go 实现「首次使用 → 选择数据目录」。
//
// 取舍:
//   - 数据目录是**进程启动参数**(--data),进程起来之后无法给自己换目录,所以界面上的
//     选择只能是「记进引导文件,下次启动时生效」:写 $XDG_CONFIG_HOME/ccgsl/data-dir
//     (缺省 ~/.config/ccgsl/data-dir),启动时若没有显式 --data 就用它。
//     细节见 internal/datadir 包注释。
//   - 界面必须**明确告知需要重启**,并给出可复制的重启命令;重启后前端重新检测
//     「生效目录 == 保存目录」。
//   - 安全硬要求:这个入口**只在尚未创建任何账户时**可用(否则任何能访问端口的人都能
//     把数据目录指到别处)。初始化之后:Gate 把它收回(需要登录)、处理器再拒绝一次
//     (403 + 可读原因)。路径校验:绝对路径 / 无控制字符 / 无 .. 穿越 / 非系统目录 /
//     存在或可创建 / 真写测试通过,任一失败都回中文原因。
//
// 残余风险:在「还没有管理员账户」的窗口里,任何能访问该端口的人都能改写引导文件。
// 缓解:生效必须由运维重启服务;仍要求 X-CCGSL-Client 头与同源校验;一旦创建账户
// 入口立刻关闭。公网部署建议在防火墙/反代上限制来源。

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/datadir"
)

func dataDirRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET "+auth.BootstrapDataDirPath, h.dataDirGet)
	mux.HandleFunc("POST "+auth.BootstrapDataDirPath, h.dataDirSet)
}

// authInitializedFn 由 main 注入(见 SetAuthInitialized):账户系统的权威判定。
// 页面处理器拿不到 auth.Store(api.Handler 的字段在 api.go 里,不许改),所以用
// 包级注入点。
var authInitializedFn func() bool

// SetAuthInitialized 注入「是否已创建账户」。main 里传 authStore.Initialized。
func SetAuthInitialized(f func() bool) { authInitializedFn = f }

// dataDirSource/dataDirSourceNote 由 main 注入(见 SetDataDirSource):说明当前生效的
// 数据目录是从哪来的(命令行 --data / 引导文件 / 默认值)。
var (
	dataDirSource     = string(datadir.SourceDefault)
	dataDirSourceNote string
)

// SetDataDirSource 注入本次启动的数据目录来源(datadir.Resolve 的返回值)。
func SetDataDirSource(source datadir.Source, note string) {
	dataDirSource = string(source)
	dataDirSourceNote = note
}

// bootstrapWindow 表示当前还在「尚未创建任何账户」的首次使用窗口。
// 只有在这个窗口里,引导页需要的只读接口才允许未登录访问(见 auth.Gate)。
func (h *Handler) bootstrapWindow() bool { return !h.accountsExist() }

// accountsExist 判断是否已经存在账户(权威来源优先,兜底直接读 users.json)。
func (h *Handler) accountsExist() bool {
	if authInitializedFn != nil {
		return authInitializedFn()
	}
	raw, err := os.ReadFile(filepath.Join(h.cfg.Dir, "users.json"))
	if err != nil {
		return false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	return len(m) > 0
}

type dataDirView struct {
	OK            bool   `json:"ok"`
	Current       string `json:"current"` // 本次进程实际使用的数据目录(绝对路径)
	Source        string `json:"source"`  // flag | bootstrap | default
	SourceNote    string `json:"source_note,omitempty"`
	BootstrapPath string `json:"bootstrap_path"` // 引导文件路径(空=取不到配置目录)
	Saved         string `json:"saved,omitempty"`
	HasSaved      bool   `json:"has_saved"`    // 引导文件里是否已有选择
	Pending       bool   `json:"pending"`      // 已保存但需要重启才生效
	SavedActive   bool   `json:"saved_active"` // 保存值就是当前生效目录
	Initialized   bool   `json:"initialized"`
	CanChange     bool   `json:"can_change"` // 仅未初始化时可改
	LockedReason  string `json:"locked_reason,omitempty"`
	DefaultDir    string `json:"default_dir"`
	RestartCmd    string `json:"restart_command,omitempty"`
	RestartHint   string `json:"restart_hint"`
	GuideNeeded   bool   `json:"guide_needed"` // 首次使用且还没选过 → 前端显示引导
	Roots         any    `json:"roots,omitempty"`
	Message       string `json:"message"`
}

// absOrSelf 尽量返回绝对路径(取不到就原样返回)。
func absOrSelf(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// dataDirSnapshot 组装读模型。r 用于判断调用者角色:非管理员(含引导窗口里的匿名
// 调用)拿到的 roots 会被收窄,不再包含 / 与 $HOME 这两个主机级入口。
func (h *Handler) dataDirSnapshot(r *http.Request) dataDirView {
	current := absOrSelf(h.cfg.Dir)
	saved, hasSaved, savedErr := datadir.Read()
	v := dataDirView{
		OK:            true,
		Current:       current,
		Source:        dataDirSource,
		SourceNote:    dataDirSourceNote,
		BootstrapPath: datadir.BootstrapPath(),
		Saved:         saved,
		HasSaved:      hasSaved && savedErr == nil,
		DefaultDir:    absOrSelf(datadir.DefaultDir),
		Roots:         h.fsSelRootsFor(r),
	}
	v.Initialized = h.accountsExist()
	v.CanChange = !v.Initialized
	if v.Initialized {
		v.LockedReason = "已存在管理员账户:为防止未授权接管,数据目录选择入口已永久关闭;" +
			"需要更换请用启动参数 --data <目录> 或修改引导文件 " + v.BootstrapPath + " 后重启服务。"
	}
	if savedErr != nil {
		v.Message = "引导文件有问题:" + savedErr.Error()
	}
	if v.HasSaved {
		// 用 SameDir(解析符号链接)而不是字符串比较:数据目录路径可能是软链接写法。
		v.SavedActive = datadir.SameDir(saved, current)
		v.Pending = !v.SavedActive
	}
	v.GuideNeeded = !v.Initialized && !v.HasSaved
	v.RestartCmd, v.RestartHint = h.restartAdvice(v)
	if v.Message == "" {
		switch {
		case v.SavedActive && v.HasSaved:
			v.Message = "当前生效的数据目录就是已保存的选择:" + current
		case v.Pending:
			v.Message = "已保存新的数据目录 " + saved + "(需要重启服务生效;当前仍在用 " + current + ")"
		default:
			v.Message = "当前生效的数据目录:" + current + "(来自" + sourceText(v.Source) + ")"
		}
	}
	return v
}

func sourceText(s string) string {
	switch s {
	case string(datadir.SourceFlag):
		return "启动参数 --data"
	case string(datadir.SourceBootstrap):
		return "引导文件里的选择"
	}
	return "默认值 ./data"
}

// argvWithoutData 返回「去掉 --data / --data=… 之后」的原始启动命令,
// 供换了数据目录之后手工重启时照抄(引导文件此时会生效)。
func argvWithoutData() string {
	args := os.Args
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--data" || a == "-data":
			i++ // 连同它的值一起丢掉
			continue
		case strings.HasPrefix(a, "--data=") || strings.HasPrefix(a, "-data="):
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// restartAdvice 给出「怎么让新数据目录生效」的可执行命令与说明。
func (h *Handler) restartAdvice(v dataDirView) (string, string) {
	hasDataFlag := false
	for _, a := range os.Args[1:] {
		if a == "--data" || a == "-data" || strings.HasPrefix(a, "--data=") || strings.HasPrefix(a, "-data=") {
			hasDataFlag = true
			break
		}
	}
	noteFlag := ""
	if hasDataFlag || v.Source == string(datadir.SourceFlag) {
		noteFlag = "注意:当前进程是用参数 --data 启动的,而这个参数**优先于**引导文件;" +
			"要让界面上的选择生效,重启时必须去掉 --data(改 unit 的 ExecStart,或改用手工命令)。"
	}

	self := detectSelfUnit()
	switch {
	case self.Managed && self.Scope == scopeSystem:
		cmd := "systemctl restart " + self.Unit
		if !isRoot() {
			cmd = "sudo " + cmd
		}
		hint := "已保存。请重启系统服务让新数据目录生效:" + cmd + "。重启后刷新本页面。"
		if noteFlag != "" {
			hint += noteFlag + "(单元 " + self.Unit + " 的 ExecStart 里若写了 --data,请一并改掉或删掉)"
		}
		return cmd, hint
	case self.Managed && self.Scope == scopeUser:
		cmd := "systemctl --user restart " + self.Unit
		return cmd, "已保存。请重启用户服务让新数据目录生效:" + cmd + "。重启后刷新本页面。" + noteFlag
	case systemdRunning():
		// 非 systemd 托管(手工启动):返回"去掉 --data 的原始启动命令" —— 它正是引导文件
		// 生效所需的那条命令;有 systemd 时再附一条 systemd-run 的等价写法。
		cmd := argvWithoutData()
		hint := "已保存,需要重启服务才会生效。当前程序不是由 systemd 托管,请先停止它,再用下面的命令重启" +
			"(已经去掉 --data,引导文件会生效):" + cmd + "。" + noteFlag
		if run := systemdRunForm(); run != "" {
			hint += "如果想让它像服务一样常驻,也可以用:" + run
		}
		return cmd, hint
	default:
		cmd := argvWithoutData()
		return cmd, "已保存,需要重启服务才会生效。这台机器没有运行 systemd,请先停止当前进程," +
			"再用下面的命令重启(已经去掉 --data,引导文件会生效):" + cmd + "。" + noteFlag
	}
}

// systemdRunForm 给出「用 systemd-run 起一个临时服务」的等价命令(可选方案)。
//
// systemd-run 把同一条命令交给 systemd 托管(--collect 让进程退出后自动回收 unit),
// 关终端也不受影响;取不到 systemd-run 时返回空串(那一条提示就不显示)。
func systemdRunForm() string {
	if !systemdRunning() {
		return ""
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return ""
	}
	args := strings.Fields(argvWithoutData())
	if len(args) == 0 {
		return ""
	}
	// 只取可执行文件 + 参数(不含 shell 引号);unit 名固定,便于运维 restart/stop。
	return "systemd-run --unit=ccgsl-linux --collect " + shellQuote(args[0]) +
		(func() string {
			if len(args) == 1 {
				return ""
			}
			return " " + strings.Join(args[1:], " ")
		})()
}

// shellQuote 给可能有空格/特殊字符的路径加单引号(命令是给人复制到终端执行的)。
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\r\n'\"$&;|<>()*?[]#~`\\") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// dataDirGet 处理 GET /api/system/datadir:返回当前生效目录、已保存的选择与引导状态。
func (h *Handler) dataDirGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.dataDirSnapshot(r))
}

// dataDirSet 处理 POST /api/system/datadir {"path": "<服务器绝对路径>"}:
// 校验并写入引导文件。**只在未创建账户时可用**,否则 403 + 可读原因。
func (h *Handler) dataDirSet(w http.ResponseWriter, r *http.Request) {
	if !sameOriginRequest(r) {
		writeErr(w, http.StatusForbidden, "跨源请求被拒绝")
		return
	}
	if r.Header.Get(auth.ClientHeader) == "" {
		writeErr(w, http.StatusForbidden, "缺少客户端标识头:请从 CCGSL 界面上提交这个选择")
		return
	}
	if h.accountsExist() {
		writeErr(w, http.StatusForbidden,
			"数据目录选择入口只在首次使用(尚未创建管理员账户)时可用:已存在账户,为防止未授权接管该入口已关闭。"+
				"需要更换数据目录请在服务器上改启动参数 --data <目录>(或修改引导文件 "+datadir.BootstrapPath()+")后重启服务。")
		return
	}
	var p struct {
		// 指针才能区分「字段缺失」与「显式传空串」;两者都要拒绝,不清空已有选择。
		Path *string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, `请求体解析失败:应为 JSON,例如 {"path":"/srv/ccgsl-data"}`)
		return
	}
	if p.Path == nil {
		writeErr(w, http.StatusBadRequest, `缺少 path 字段:请用 {"path":"<服务器上的绝对路径>"} 提交`)
		return
	}
	target, err := datadir.Validate(*p.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	file, err := datadir.Write(target)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存数据目录选择失败:"+err.Error())
		return
	}
	view := h.dataDirSnapshot(r)
	view.Saved = target
	view.HasSaved = true
	view.SavedActive = datadir.SameDir(target, view.Current)
	view.Pending = !view.SavedActive
	view.GuideNeeded = false
	view.RestartCmd, view.RestartHint = h.restartAdvice(view)

	restartRequired := view.Pending
	switch {
	case restartRequired:
		view.Message = "已保存数据目录 " + target + "。它要等重启服务后才生效(当前仍在用 " + view.Current + ")。"
	case view.Source == string(datadir.SourceFlag):
		view.Message = "已保存数据目录 " + target + "(与当前生效目录相同,无需重启)。"
	default:
		view.Message = "已保存数据目录 " + target + "(与当前生效目录相同,无需重启)。"
	}
	writeJSON(w, map[string]any{
		"ok": true, "path": target, "saved_to": file,
		"restart_required": restartRequired, "view": view,
		"command": view.RestartCmd, "hint": view.RestartHint, "message": view.Message,
	})
}
