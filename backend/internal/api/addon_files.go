package api

// addon_files.go —— 服务器「模组/插件」资源的禁用/启用(桌面端 .lock 语义)与
// 已安装资源清单。
//
// api.go 里既有的 `GET /api/servers/{name}/addons` 只回文件名数组、且只扫「加载器目录」
// 一个位置(见 mods.ListInstalled),既看不到 plugins/ 下的资源、也没有「禁用」概念。
// 新接口挂在这里(按仓库约定不动 api.go):
//
//	GET  /api/servers/{name}/addons/installed   已安装资源(含 disabled 标记)
//	POST /api/servers/{name}/addons/disabled    禁用/启用一个资源(改名 jar <-> jar.lock)
//
// 桌面端对标:core/CCGSLModInfo.cpp 的 enumerateServerResources / setResourceDisabled
// (禁用 = 追加 .lock,启用 = 去掉 .lock;已禁用的排在最后;失败给可读原因)。
// UI 侧参考 ui/Pages/ServerOverviewPageStats.cpp 的「禁用/启用」按钮 +「已禁用」徽标。

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
)

// 白名单补充:除桌面端 ServerFilesPage.xaml.cpp 的 kExtensions 之外,常见源码/文本也
// 应当是可在线编辑的;只加文本类扩展名,二进制(.jar/.zip/.png...)绝不加入 ——
// safeTextPath 用它同时把关读与写。
func init() {
	for _, ext := range []string{
		".java", ".kt", ".kts", ".groovy", ".gradle", ".js", ".mjs", ".cjs",
		".ts", ".tsx", ".jsx", ".py", ".rb", ".php", ".lua", ".rs", ".c",
		".h", ".cpp", ".hpp", ".cs", ".sql", ".csv", ".tsv", ".json5", ".jsonc",
		".editorconfig", ".gitignore", ".dockerignore", ".zs", ".sk",
	} {
		textExts[ext] = true
	}
}

func addonFilesRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/servers/{name}/addons/installed", h.installedAddons)
	mux.HandleFunc("POST /api/servers/{name}/addons/disabled", h.setAddonDisabled)
}

// installedAddons 返回服务器 mods/ 与 plugins/ 下的资源清单。
// 与 api.go 的旧接口区别:同时扫两个目录(模组+插件)、带 disabled 标记、
// 展示名已剥掉 .lock、已禁用的排在最后。
func (h *Handler) installedAddons(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	list := orEmpty(mods.ListResources(dir))
	disabled := 0
	for _, it := range list {
		if it.Disabled {
			disabled++
		}
	}
	writeJSON(w, map[string]any{
		"server_name":    name,
		"addons":         list,
		"total":          len(list),
		"disabled_count": disabled,
	})
}

// setAddonDisabled 禁用/启用一个模组或插件。
//
// 请求体(两种等价写法,任选其一):
//
//	{"path": "mods/lithium.jar", "disabled": true}
//	{"file": "lithium.jar",      "disabled": true}
//
// disabled=true 时把 x.jar 改名为 x.jar.lock;false 时改回来。
// 只允许在服务器目录的 mods/ 或 plugins/ 根目录内改名(拒绝路径穿越)。
func (h *Handler) setAddonDisabled(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	var p struct {
		Path     string `json:"path"`
		File     string `json:"file"`
		Addon    string `json:"addon"`
		Disabled *bool  `json:"disabled"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	target := strings.TrimSpace(p.Path)
	if target == "" {
		target = strings.TrimSpace(p.File)
	}
	if target == "" {
		target = strings.TrimSpace(p.Addon)
	}
	if target == "" {
		writeErr(w, 400, "参数缺失:请提供 path 或 file")
		return
	}
	dir, release, ok := h.serverDirectoryOperation(w, name, "启停服务器模组或插件")
	if !ok {
		return
	}
	defer release()
	disabled := true
	if p.Disabled != nil {
		disabled = *p.Disabled
	}
	res, err := mods.SetResourceDisabled(dir, target, disabled)
	action := "禁用"
	if !disabled {
		action = "启用"
	}
	if err != nil {
		if errors.Is(err, mods.ErrLockAlready) {
			// 已经是目标状态:按成功返回,并附一句说明,避免前端弹「操作失败」。
			writeJSON(w, map[string]any{
				"ok": true, "already": true,
				"message": "该资源已经是" + map[bool]string{true: "禁用", false: "启用"}[disabled] + "状态",
				"addon":   res, "addons": orEmpty(mods.ListResources(dir)),
			})
			return
		}
		// 底层原因(占用/权限/只读文件系统/重名)已在 mods 里翻译成中文,这里补上
		// 「哪个文件、哪个操作」,让提示能直接展示给用户。
		writeErr(w, 400, action+"失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "addon": res, "addons": orEmpty(mods.ListResources(dir)),
	})
}
