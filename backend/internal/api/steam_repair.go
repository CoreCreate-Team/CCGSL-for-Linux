// 特性路由:Steam 服务器启动程序自检 / 一次性修复。
//
// core_file_name / args 只在创建/部署时写一次,内置游戏定义被修正后旧记录不会跟着变,
// 于是出现「部署成功也起不来」的既有服务器(幸福工厂写死 Unreal 模板名、ARK:SA 的旧
// egg 解析把 shell 片段当程序名)。
//
// 启动流程已经会自动自愈(见 internal/server/steamheal.go),这里再给两个显式入口:
//
//	GET  /api/steam/servers/{name}/launch   只读自检:按当前定义解析会得到什么、缺哪些依赖
//	POST /api/steam/servers/{name}/repair   一次性修复:立即修正 core_file_name/args 并落盘
//
// 路由注册走 routes_features.go 的挂载点,不修改 api.go(避免与并行开发冲突)。
// pattern 已 grep 确认未在 api.go 注册过。
package api

import (
	"encoding/json"
	"net/http"
	"strings"
)

func steamRepairRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/steam/servers/{name}/launch", h.steamLaunchCheck)
	mux.HandleFunc("POST /api/steam/servers/{name}/repair", h.steamRepair)
}

// steamLaunchCheck 只读地报告这台 Steam 服务器的启动程序解析结果与依赖缺口。
//
//	GET /api/steam/servers/{name}/launch
//
// 不修改任何记录:用于排查「为什么起不来」以及修复前的预览。
func (h *Handler) steamLaunchCheck(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeErr(w, 400, "缺少服务器名")
		return
	}
	plan, err := h.svc.SteamLaunchPlan(name)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok":             !plan.NeedRedeploy,
		"name":           name,
		"appid":          plan.AppID,
		"game":           plan.GameName,
		"program":        plan.Program,
		"args":           plan.Args,
		"launcher":       plan.Launcher,
		"needs_xvfb":     plan.NeedsXvfb,
		"windows_server": plan.WindowsServer,
		"missing_deps":   orEmpty(plan.MissingDeps),
		"deps_hint":      plan.DepsHint,
		"need_redeploy":  plan.NeedRedeploy,
		"reason":         plan.Reason,
		"notes":          orEmpty(plan.Notes),
	})
}

// steamRepair 一次性修正这台 Steam 服务器的启动程序/参数(自愈 + 落盘)。
//
//	POST /api/steam/servers/{name}/repair
//
// 解析不到可执行产物时返回 409 + need_redeploy=true 的可读原因(提示重新部署)。
func (h *Handler) steamRepair(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeErr(w, 400, "缺少服务器名")
		return
	}
	res, err := h.svc.HealSteamServer(name)
	body := map[string]any{
		"name":          res.Name,
		"appid":         res.AppID,
		"game":          res.GameName,
		"changed":       res.Changed,
		"before":        res.Before,
		"after":         res.After,
		"notes":         orEmpty(res.Notes),
		"missing_deps":  orEmpty(res.MissingDeps),
		"deps_hint":     res.DepsHint,
		"need_redeploy": res.NeedRedeploy,
		"reason":        res.Reason,
	}
	if err != nil {
		body["ok"] = false
		body["error"] = err.Error()
		if res.NeedRedeploy {
			writeJSONStatus(w, http.StatusConflict, body)
			return
		}
		writeJSONStatus(w, http.StatusNotFound, body)
		return
	}
	body["ok"] = true
	writeJSON(w, body)
}

// writeJSONStatus 按指定状态码输出 JSON(区别于 api.go 里固定 200 的 writeJSON)。
func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
