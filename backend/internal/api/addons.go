package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcsearch"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
)

func (h *Handler) searchAddons(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	mc := r.URL.Query().Get("mc")
	src := r.URL.Query().Get("source")
	kind := r.URL.Query().Get("kind") // mod / plugin(决定 CurseForge 分类)
	// 关键词允许为空:空关键词=浏览模式,按相关性返回热门资源。
	// 界面首屏没有搜索词,空 q 不能直接 400,否则模组页一进去就是空列表。
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	if size <= 0 || size > 50 {
		size = 24
	}
	offset := (page - 1) * size
	serverOnly := r.URL.Query().Get("server_only") == "1" ||
		strings.EqualFold(r.URL.Query().Get("server_only"), "true")
	// 「MCIM 翻译/加速」开关:勾选时优先走国内镜像;不勾选时官方优先,失败仍自动回退镜像。
	prefer := mods.PreferAuto
	if r.URL.Query().Get("mcim") == "1" {
		prefer = mods.PreferMirror
	}
	var (
		list  []mods.Addon
		total int
		via   string
		err   error
	)
	switch src {
	case "mcmod":
		var results []mcsearch.Result
		results, total, err = mcsearch.SearchMCModMods(r.Context(), q, page)
		size, via = mcsearch.MCModPageSize, "upstream"
		for _, result := range results {
			list = append(list, mods.Addon{
				ID: result.URL, Title: result.Name, Description: result.Description,
				Source: result.Source, ProjectType: result.Type, ProjectURL: result.URL,
			})
		}
	case "hangar":
		list, total, err = mods.SearchHangar(r.Context(), q, mc, size, offset)
	case "curseforge":
		list, total, err = mods.SearchCurseForge(r.Context(), q, mc,
			h.curseForgeKey(), size, offset, kind == "plugin")
	default:
		list, total, via, err = mods.SearchModrinthVia(r.Context(), q, mc, size, offset, serverOnly, kind, prefer)
	}
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"addons": orEmpty(list), "total": total, "page": page, "size": size,
		"server_side": src != "mcmod", "via": via,
	})
}

// curseForgeKey 读取 CurseForge API Key(键名与 Windows 配置一致:
// ModpackConverter.CurseForgeApiKey,兼容旧的 Modpack.curseForgeApiKey)。
func (h *Handler) curseForgeKey() string {
	if v := h.cfg.Str("ModpackConverter", "CurseForgeApiKey", ""); v != "" {
		return v
	}
	return h.cfg.Str("Modpack", "curseForgeApiKey", "")
}

func (h *Handler) addonVersions(w http.ResponseWriter, r *http.Request) {
	src := r.URL.Query().Get("source")
	if src == "mcmod" {
		writeJSON(w, map[string]any{"versions": []string{}})
		return
	}
	prefer := mods.PreferAuto
	if r.URL.Query().Get("mcim") == "1" {
		prefer = mods.PreferMirror
	}
	vs, err := mods.GameVersionsVia(r.Context(), src, h.curseForgeKey(), prefer)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, map[string]any{"versions": orEmpty(vs)})
}

// installAddon 见 addon_task.go(已改为后台任务 + 任务中心)。

// addonProjectVersions 返回「某个模组/插件项目的发布版本列表」:
//
//	GET /api/addons/{source}/{id}/versions?mc=<游戏版本>&loader=<加载器>&mcim=0|1
//
// 这是 ModsPage「模组发布版本」下拉的数据源。返回里每一项的 key 就是安装时
// 回传给 POST /api/addons/install 的 version_key:
//   - modrinth:release id;
//   - hangar:版本名;
//   - curseforge:file id(需要设置页里的 CurseForge API Key)。
//
// mc / loader 为空表示不过滤(前端在没选时传空)。source 不认识时按 Modrinth 处理
// (与搜索页一致:source=modrinth 是默认来源)。
func (h *Handler) addonProjectVersions(w http.ResponseWriter, r *http.Request) {
	source := strings.ToLower(strings.TrimSpace(r.PathValue("source")))
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, 400, "缺少项目 id")
		return
	}
	q := r.URL.Query()
	mc := strings.TrimSpace(q.Get("mc"))
	loader := strings.TrimSpace(q.Get("loader"))
	prefer := mods.PreferAuto
	if q.Get("mcim") == "1" {
		prefer = mods.PreferMirror
	}
	var (
		list []mods.AddonVersion
		via  string
		err  error
	)
	switch source {
	case "mcmod":
		writeErr(w, 400, "MC 百科提供模组资料,请前往详情页查看发布版本。")
		return
	case "hangar":
		list, err = mods.HangarVersions(r.Context(), id, mc, loader)
	case "curseforge":
		list, err = mods.CurseForgeVersions(r.Context(), id, mc, loader, h.curseForgeKey())
	default: // modrinth
		list, via, err = mods.ModrinthVersions(r.Context(), id, mc, loader, prefer)
	}
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"source": source, "id": id, "mc_version": mc, "loader": loader,
		"versions": orEmpty(list), "via": via,
	})
}

func (h *Handler) listInstalledAddons(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rec, ok := h.svc.Get(name)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	writeJSON(w, map[string]any{"server_name": name, "addons": mods.ListInstalled(h.svc.Dir(name), rec.Type)})
}
