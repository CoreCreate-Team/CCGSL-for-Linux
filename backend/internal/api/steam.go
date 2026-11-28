package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

// ---- Steam 游戏服务器 ----

func (h *Handler) steamGames(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	games, total := steam.SearchGames(q, page, size)
	// 附带 Steam 官方头图地址(卡片图片区;Windows 用本地 steam_<appid>.jpg 图标)。
	list := make([]map[string]any, 0, len(games))
	for _, g := range games {
		item := map[string]any{
			"key": g.Key, "name_cn": g.NameCN, "name_en": g.NameEN,
			"appid": g.AppID, "client_appid": g.ClientAppID, "anonymous": g.Anonymous,
			"direct_install": g.DirectInstall,
			"ports":          orEmptyInts(g.Ports), "tip": g.Tip, "author": g.Author,
			"program": g.Program, "args": orEmpty(g.Args), "stop_command": g.StopCommand,
			"startup_done": g.StartupDone, "variables": orEmptyVars(g.Variables),
		}
		if isNumeric(g.AppID) {
			item["icon"] = "https://cdn.cloudflare.steamstatic.com/steam/apps/" + g.AppID + "/header.jpg"
		}
		list = append(list, item)
	}
	writeJSON(w, map[string]any{
		"games": list, "total": total, "page": max(1, page),
		"size": func() int {
			if size <= 0 {
				return 24
			}
			return size
		}(),
		"steamcmd_installed": h.steam.Ready(),
		"steamcmd_dir":       h.steam.SteamCmdDir(),
	})
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func orEmptyInts(v []int) []int {
	if v == nil {
		return []int{}
	}
	return v
}

func orEmptyVars(v []steam.EggVariable) []steam.EggVariable {
	if v == nil {
		return []steam.EggVariable{}
	}
	return v
}

// steamLookupAppID 查询 AppID 对应的游戏名(Steam 商店 API)。
func (h *Handler) steamLookupAppID(w http.ResponseWriter, r *http.Request) {
	appid := strings.TrimSpace(r.URL.Query().Get("appid"))
	if appid == "" {
		writeErr(w, 400, "缺少 appid")
		return
	}
	if g, ok := steam.GameByAppID(appid); ok {
		writeJSON(w, map[string]any{"ok": true, "appid": appid, "name": g.NameCN, "known": true})
		return
	}
	name, err := steam.LookupAppName(r.Context(), appid)
	if err != nil {
		writeErr(w, 502, "查询失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "appid": appid, "name": name, "known": false})
}

func (h *Handler) steamStatus(w http.ResponseWriter, r *http.Request) {
	out := h.steam.Status()
	if out == nil {
		out = map[string]any{}
	}
	// SteamCMD 安装目录与就绪状态(设置/前端展示「已安装: <dir>」与「打开目录」)。
	out["steamcmd_dir"] = h.steam.SteamCmdDir()
	out["installed"] = h.steam.Ready()
	writeJSON(w, out)
}

// steamCancel 取消进行中的部署。
func (h *Handler) steamCancel(w http.ResponseWriter, r *http.Request) {
	if !h.steam.Cancel() {
		writeErr(w, http.StatusConflict, "安装文件正在提交，请稍候查看结果")
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// steamServers 列出已部署的 Steam 服务器。
func (h *Handler) steamServers(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, rec := range h.svc.List() {
		if !strings.EqualFold(rec.Type, "steam") {
			continue
		}
		name := rec.Name
		if g, ok := steam.GameByAppID(rec.Version); ok {
			name = g.NameCN
		}
		out = append(out, map[string]any{
			"name": rec.Name, "game": name, "appid": rec.Version,
			"running": rec.Running, "program": rec.CoreFile,
		})
	}
	writeJSON(w, map[string]any{"servers": out})
}

// steamInstall 见 addon_task.go(已改为后台任务 + 任务中心)。

func (h *Handler) steamDeploy(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Game      string            `json:"game"`
		Name      string            `json:"name"`
		AppID     string            `json:"appid"`
		Branch    string            `json:"branch"`
		Anonymous *bool             `json:"anonymous"`
		Variables map[string]string `json:"variables"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || strings.TrimSpace(p.Name) == "" {
		writeErr(w, 400, "缺少 name")
		return
	}
	p.Name = strings.TrimSpace(p.Name)
	game, ok := steam.GameByKey(p.Game)
	if !ok && p.AppID != "" {
		game, ok = steam.GameByAppID(p.AppID)
	}
	if !ok {
		writeErr(w, 400, "未知游戏: "+p.Game+p.AppID)
		return
	}
	if game.DirectInstall {
		if err := steam.ValidateDirectInstall(game, p.Branch, p.Variables); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	if rec, exists := h.svc.Get(p.Name); exists && game.DirectInstall && !steam.MatchesDirectInstallRecord(game, rec.Type, rec.Version, rec.CoreFile) {
		writeErr(w, http.StatusConflict, "已有同名服务器使用其他启动方式，请选择新名称")
		return
	}
	// 变量替换:启动参数里的 {{VAR}} 用用户填写值(缺省用 egg 默认值)。
	args := steam.ResolveArgs(game, p.Variables)
	dir := h.svc.Dir(p.Name)
	rec := server.Record{
		Name: p.Name, Type: "steam", Version: game.AppID,
		CoreFile: game.Program, Args: args,
		StopCommands: []string{game.StopCommand},
		OutputDecode: "utf-8", InputEncode: "follow",
		AppID: game.AppID, Ports: game.Ports,
	}
	if err := h.svc.Create(rec); err != nil {
		if !strings.Contains(err.Error(), "已存在") {
			writeErr(w, 400, err.Error())
			return
		}
	}
	anon := game.Anonymous
	if p.Anonymous != nil {
		anon = *p.Anonymous
	}
	opt := steam.DeployOptions{Anonymous: anon, Branch: p.Branch, Variables: p.Variables}
	if err := h.steam.DeployWith(r.Context(), p.Name, game.Key, dir, opt, nil); err != nil {
		writeErr(w, 502, "部署启动失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "name": p.Name, "game": game.Key, "appid": game.AppID})
}

// setServerSettings 更新服务器设置(内存/Java/编码/崩溃重启/停止命令/参数)。
// steamGame 按 AppID 返回单个游戏定义(服务器设置页的「启动变量」卡片用)。
func (h *Handler) steamGame(w http.ResponseWriter, r *http.Request) {
	appid := r.URL.Query().Get("appid")
	g, ok := steam.GameByAppID(appid)
	if !ok {
		writeErr(w, 404, "未找到 AppID "+appid+" 的游戏定义")
		return
	}
	writeJSON(w, map[string]any{"game": g})
}
