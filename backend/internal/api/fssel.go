package api

// fssel.go 实现 Web 版真正需要的「服务器侧路径」能力。
//
// 后端跑在服务器上、前端跑在用户浏览器里,界面上任何一个「路径」只有两层含义:
//   1. 服务器主机上的路径(用户手输,或由「浏览服务器…」在服务器侧挑选);
//   2. 用户本机文件/文件夹上传到服务器(已有的 POST /api/upload*)。
// 浏览器既不能弹出服务器的文件管理器,也拿不到 <input type=file> 的真实本地路径,
// 所以「服务器侧路径」只能由后端提供目录列举与校验:
//	GET  /api/fssel/list      列出一个服务器侧目录(目录选择器的数据源)
//	GET  /api/fssel/check     校验服务器侧路径是否存在、类型是否匹配(中文原因)
//	GET  /api/fssel/serverdir 读取「开服目录」配置值 + 实际生效位置
//	POST /api/fssel/serverdir 写入「开服目录」(支持绝对路径,见下)
//
// 「开服目录」的语义对齐桌面版 core/CCGSLCommon.cpp 的 serverRootDir():绝对路径
// 原样使用,相对路径锚定到数据目录。config.go 的 ServerRoot() 会把绝对路径当相对段
// 拼在数据目录后面,所以这里把用户输入的绝对路径换算成相对数据目录的相对路径
// (filepath.Rel),使 filepath.Join(数据目录, 存储值) 正好等于用户要的绝对路径。
//
// 注意:这几个接口挂在 auth 门禁之后;写操作再做同源校验(CSRF),未登录一律先 401。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
)

// fsSelMaxEntries 是单次列举返回的条目上限(目录选择器只需要能翻,不需要一次吐完)。
const fsSelMaxEntries = 2000

func fsSelRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/fssel/list", h.fsSelList)
	mux.HandleFunc("GET /api/fssel/check", h.fsSelCheck)
	mux.HandleFunc("GET /api/fssel/serverdir", h.serverDirGet)
	mux.HandleFunc("POST /api/fssel/serverdir", h.serverDirSet)
}

type fsSelEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

type fsSelRoot struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

// expandUserPath 把 "~" / "~/x" 展开成主目录,并去掉首尾空白。
func expandUserPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// fsSelRoots 给出目录选择器的**完整**快捷入口(数据目录 / 开服目录 / 上传目录 /
// 主目录 / 根目录)。只有管理员看得到这一份 —— 见 fsSelRootsFor。
func (h *Handler) fsSelRoots() []fsSelRoot {
	out := make([]fsSelRoot, 0, 5)
	add := func(label, p string) {
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		for _, e := range out {
			if e.Path == p {
				return
			}
		}
		out = append(out, fsSelRoot{Label: label, Path: p})
	}
	add("数据目录", h.cfg.Dir)
	add("开服目录", h.cfg.ServerRoot())
	add("上传目录", filepath.Join(h.cfg.Dir, uploadsDirName))
	if home, err := os.UserHomeDir(); err == nil {
		add("用户主目录", home)
	}
	add("根目录", string(filepath.Separator))
	return out
}

// fsSelRootsFor 按调用者决定快捷入口:
//   - 管理员:完整列表(含 $HOME 与 /),他本来就有主机路径权限,也需要靠它选目录;
//   - 其他人(引导窗口里的匿名调用,或登录的 role=user):只给数据目录/开服目录/上传目录。
//
// 理由:这份 roots 会出现在**未登录**的引导页响应里(实测曾把 / 与真实 $HOME 直接
// 交给匿名调用者),而政策规定非管理员对本面板只读、不能创建服务器或改服务器根目录,
// 根本用不到这两个主机级入口。列表本身不必拦(它只是快捷方式),但主机根路径没必要给。
func (h *Handler) fsSelRootsFor(r *http.Request) []fsSelRoot {
	if u, ok := auth.UserFrom(r); ok && u.Role == auth.RoleAdmin {
		return h.fsSelRoots()
	}
	return h.fsSelRootsDataOnly()
}

// fsSelRootsDataOnly 是收窄后的快捷入口:只含数据目录、开服目录与上传目录。
func (h *Handler) fsSelRootsDataOnly() []fsSelRoot {
	home, _ := os.UserHomeDir()
	out := make([]fsSelRoot, 0, 3)
	for _, e := range h.fsSelRoots() {
		// 数据目录本身永远保留:它可能恰好就是 $HOME(开发机上很常见)。
		if e.Label == "数据目录" {
			out = append(out, e)
			continue
		}
		if e.Path == string(filepath.Separator) {
			continue // 根目录:主机级
		}
		if home != "" && e.Path == home {
			continue // 用户主目录:主机级
		}
		out = append(out, e)
	}
	return out
}

// fsSelList 处理 GET /api/fssel/list?path=<服务器绝对路径>:
// 列出该目录下的子目录与文件,供「浏览服务器…」使用。目录不存在/无权限时
// 不返回 404/500,而是带着可读原因回 200,让选择器把用户留在原处并提示原因。
func (h *Handler) fsSelList(w http.ResponseWriter, r *http.Request) {
	// 首次使用引导(还没有任何账户)时,「选择数据目录」页要用「浏览服务器…」:这个
	// 只读列举在引导窗口内也放行,未登录时**只返回目录**,不暴露服务器上的文件名。
	// 写入类接口(fssel/check、fssel/serverdir)一律仍要登录。
	loggedIn := false
	if _, ok := auth.UserFrom(r); ok {
		loggedIn = true
	} else if !h.bootstrapWindow() {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	raw := expandUserPath(r.URL.Query().Get("path"))
	if raw == "" {
		raw = h.cfg.ServerRoot()
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "path": raw, "message": "路径不合法: " + raw,
			"roots": h.fsSelRootsFor(r)})
		return
	}
	resp := map[string]any{"ok": true, "path": abs, "roots": h.fsSelRootsFor(r)}
	if parent := filepath.Dir(abs); parent != abs {
		resp["parent"] = parent
	}
	st, err := os.Stat(abs)
	if err != nil {
		resp["ok"] = false
		resp["exists"] = false
		resp["message"] = "目录不存在: " + abs
		writeJSON(w, resp)
		return
	}
	if !st.IsDir() {
		// 传进来的是文件:列出它所在的目录,并把该文件标出来,避免用户卡住。
		resp["ok"] = false
		resp["is_dir"] = false
		resp["message"] = "这是一个文件,不是目录: " + abs
		abs = filepath.Dir(abs)
		resp["path"] = abs
		if parent := filepath.Dir(abs); parent != abs {
			resp["parent"] = parent
		}
	}
	items, err := os.ReadDir(abs)
	if err != nil {
		resp["ok"] = false
		resp["message"] = "没有权限读取该目录: " + abs
		writeJSON(w, resp)
		return
	}
	dirs := make([]fsSelEntry, 0, len(items))
	files := make([]fsSelEntry, 0, len(items))
	truncated := false
	for _, it := range items {
		name := it.Name()
		child := filepath.Join(abs, name)
		isDir := it.IsDir()
		size := int64(0)
		if info, e := it.Info(); e == nil {
			size = info.Size()
			if info.Mode()&os.ModeSymlink != 0 {
				// 符号链接按目标类型展示(选择器要能顺着链接进去)。
				if t, e2 := filepath.EvalSymlinks(child); e2 == nil {
					if ts, e3 := os.Stat(t); e3 == nil {
						isDir = ts.IsDir()
						size = ts.Size()
					}
				}
			}
		}
		if isDir {
			dirs = append(dirs, fsSelEntry{Name: name, Path: child, IsDir: true})
		} else {
			files = append(files, fsSelEntry{Name: name, Path: child, Size: size})
		}
		if len(dirs)+len(files) >= fsSelMaxEntries {
			truncated = true
			break
		}
	}
	byName := func(a, b fsSelEntry) bool { return strings.ToLower(a.Name) < strings.ToLower(b.Name) }
	sort.Slice(dirs, func(i, j int) bool { return byName(dirs[i], dirs[j]) })
	sort.Slice(files, func(i, j int) bool { return byName(files[i], files[j]) })
	if !loggedIn {
		// 引导窗口内的匿名列举:只给目录,不给文件名。
		files = nil
		resp["bootstrap"] = true
	}
	resp["dirs"] = orEmpty(dirs)
	resp["files"] = orEmpty(files)
	resp["truncated"] = truncated
	writeJSON(w, resp)
}

// fsSelCheck 处理 GET /api/fssel/check?path=<服务器路径>&mode=dir|file:
// 校验存在性与类型,并把「实际使用的绝对路径」一并回给前端(相对路径按数据目录解析)。
func (h *Handler) fsSelCheck(w http.ResponseWriter, r *http.Request) {
	if !requireLogin(w, r) {
		return
	}
	raw := expandUserPath(r.URL.Query().Get("path"))
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode != "file" {
		mode = "dir"
	}
	if raw == "" {
		writeJSON(w, map[string]any{"ok": false, "exists": false, "message": "请先填写路径"})
		return
	}
	abs := raw
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(h.cfg.Dir, abs)
	}
	abs, err := filepath.Abs(abs)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "exists": false, "message": "路径不合法: " + raw})
		return
	}
	resp := map[string]any{"path": raw, "resolved": abs, "exists": false}
	st, err := os.Stat(abs)
	if err != nil {
		resp["message"] = "路径不存在: " + abs
		writeJSON(w, resp)
		return
	}
	resp["exists"] = true
	resp["is_dir"] = st.IsDir()
	resp["is_file"] = st.Mode().IsRegular()
	resp["size"] = st.Size()

	if mode == "dir" {
		if !st.IsDir() {
			// 显式回 ok:false,让"只看 JSON 里的 ok"的调用方也能明确判断。
			resp["ok"] = false
			resp["message"] = "这是一个文件,不是目录: " + abs
			writeJSON(w, resp)
			return
		}
		if _, err := os.ReadDir(abs); err != nil {
			resp["ok"] = false
			resp["message"] = "目录存在但没有读取权限: " + abs
			writeJSON(w, resp)
			return
		}
		resp["ok"] = true
		resp["writable"] = st.Mode().Perm()&0o222 != 0 || os.Geteuid() == 0
		if ok, _ := resp["writable"].(bool); ok {
			resp["message"] = "目录存在且可用: " + abs
		} else {
			resp["message"] = "目录存在但没有写权限(服务器进程可能无法在里面创建文件): " + abs
		}
		writeJSON(w, resp)
		return
	}

	if st.IsDir() {
		resp["ok"] = false
		resp["message"] = "这是一个目录,请填写文件路径: " + abs
		writeJSON(w, resp)
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		resp["ok"] = false
		resp["message"] = "文件存在但没有读取权限: " + abs
		writeJSON(w, resp)
		return
	}
	_ = f.Close()
	resp["ok"] = true
	resp["message"] = "文件存在且可读: " + abs
	writeJSON(w, resp)
}

type serverDirView struct {
	Value    string `json:"value"`    // 配置里真实存的值(可能是相对数据目录的相对路径)
	Resolved string `json:"resolved"` // 实际生效的绝对路径(= 服务器文件真正存放的位置)
	DataDir  string `json:"data_dir"` // 数据目录(相对值按它解析)
	Exists   bool   `json:"exists"`   // 实际生效目录当前是否存在
	Writable bool   `json:"writable"` // 服务器进程是否可以往里写
	IsAbs    bool   `json:"is_abs"`   // 用户输入的是绝对路径(显示上要还原成绝对路径)
	Mismatch bool   `json:"mismatch"` // 配置里存着绝对路径 → 会被拼到数据目录后面(需要重存)
	Message  string `json:"message"`
}

// serverDirSnapshot 组装「开服目录」的读模型。
func (h *Handler) serverDirSnapshot() serverDirView {
	dataDir := h.cfg.Dir
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	raw := strings.TrimSpace(h.cfg.Str("Server", "serverDirectory", "Servers"))
	if raw == "" {
		raw = "Servers"
	}
	resolved := h.cfg.ServerRoot()
	if abs, err := filepath.Abs(resolved); err == nil {
		resolved = abs
	}
	v := serverDirView{Value: raw, Resolved: resolved, DataDir: dataDir}
	if rel, err := filepath.Rel(dataDir, resolved); err == nil && rel == "." {
		v.Message = "开服目录就是数据目录本身: " + resolved
	} else if err == nil && !strings.HasPrefix(rel, "..") {
		// 落在数据目录里:显示相对值就够清楚
		v.Message = "开服目录(相对数据目录): " + rel + ",实际位置 " + resolved
	} else {
		v.IsAbs = true
		v.Message = "开服目录(绝对路径): " + resolved
	}
	if filepath.IsAbs(raw) {
		// 配置里是绝对路径:会被拼到数据目录后面,与用户意图不符 —— 提示重新保存一次。
		v.Mismatch = true
		v.Message = "配置里保存的是绝对路径 " + raw + ",当前实际会被拼到数据目录后(" + resolved + ");请重新填写并保存一次以按绝对路径生效。"
	}
	if st, err := os.Stat(resolved); err == nil && st.IsDir() {
		v.Exists = true
		v.Writable = st.Mode().Perm()&0o222 != 0 || os.Geteuid() == 0
	}
	return v
}

// serverDirGet 处理 GET /api/fssel/serverdir:返回配置值与真实生效位置。
func (h *Handler) serverDirGet(w http.ResponseWriter, r *http.Request) {
	if !requireLogin(w, r) {
		return
	}
	writeJSON(w, h.serverDirSnapshot())
}

// serverDirSet 处理 POST /api/fssel/serverdir {"path": "..."}:
// 校验并写入「开服目录」:绝对路径按绝对路径生效(存成相对数据目录的可回退相对路径,
// 见文件头注释);目录不存在则创建,创建后做一次真实写测试,失败即回中文原因。
//
// 缺 path 字段(例如误写成 {"value": "/x"})、空值与非法值一律 400 + 可读中文,
// 绝不静默把开服目录重置回 "Servers"。
func (h *Handler) serverDirSet(w http.ResponseWriter, r *http.Request) {
	if !uploadGuard(w, r) {
		return
	}
	var p struct {
		// 指针才能区分「字段缺失」与「显式传空串」:前者是请求写错了,后者是界面清空输入框。
		Path *string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, 400, `请求体解析失败:应为 JSON,例如 {"path":"/srv/minecraft"}`)
		return
	}
	if p.Path == nil {
		writeErr(w, 400, `缺少 path 字段:请用 {"path":"<开服目录>"} 提交(例如 {"path":"/srv/minecraft"})。`+
			`为避免误操作,本接口不会把开服目录重置为默认值;确实要恢复默认请显式传 {"path":"Servers"}`)
		return
	}
	raw := expandUserPath(*p.Path)
	if raw == "" {
		writeErr(w, 400, `开服目录不能为空:请填写服务器上的目录(如 /srv/minecraft)或相对数据目录的相对路径(如 Servers)。`+
			`本接口不会用空值覆盖已有配置`)
		return
	}
	if strings.ContainsRune(raw, 0) || strings.ContainsAny(raw, "\r\n") {
		writeErr(w, 400, "开服目录非法:路径里不能包含控制字符或换行")
		return
	}
	dataDir := h.cfg.Dir
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(dataDir, target)
	}
	target = filepath.Clean(target)
	if h.svc != nil {
		_, release, err := h.svc.AcquireDirectoryPathOperation(target, "设置开服目录")
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		defer release()
	}
	if st, err := os.Stat(target); err == nil && !st.IsDir() {
		writeErr(w, 400, `开服目录非法:`+target+` 是一个文件,不是目录。请填写目录路径(如 /srv/minecraft)`)
		return
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		writeJSON(w, map[string]any{"ok": false, "resolved": target,
			"message": "无法创建目录 " + target + ": " + err.Error() + "(请检查路径与权限,或用相对数据目录的相对路径)"})
		return
	}
	st, err := os.Stat(target)
	if err != nil || !st.IsDir() {
		writeJSON(w, map[string]any{"ok": false, "resolved": target,
			"message": "路径不是目录: " + target})
		return
	}
	// 真实写测试:能建目录不等于能写文件(只读挂载、ACL、SELinux 都可能挡住)。
	f, err := os.CreateTemp(target, ".ccgsl-writetest-")
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "resolved": target,
			"message": "目录不可写 " + target + ": " + err.Error()})
		return
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)

	stored := raw
	if abs, err := filepath.Rel(dataDir, target); err == nil && abs != "." {
		stored = abs
	} else if err != nil {
		// 不同卷等极端情况:只能存绝对值,并如实告知它会被拼到数据目录后面。
		if err := h.cfg.Set("Server", "serverDirectory", target); err != nil {
			writeErr(w, 500, "保存服务器目录失败")
			return
		}
		writeJSON(w, map[string]any{"ok": true, "stored": target, "resolved": target,
			"message": "已保存,但当前版本会把它拼到数据目录后面: " + filepath.Join(dataDir, target)})
		return
	}
	if stored == "." {
		stored = "" // 正好是数据目录本身
	}
	if err := h.cfg.Set("Server", "serverDirectory", stored); err != nil {
		writeErr(w, 500, "保存服务器目录失败")
		return
	}
	v := h.serverDirSnapshot()
	writeJSON(w, map[string]any{"ok": true, "stored": stored,
		"resolved": v.Resolved, "view": v, "message": "已保存:" + v.Message})
}
