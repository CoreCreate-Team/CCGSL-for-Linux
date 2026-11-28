package api

import (
	"net/http"
	"strings"
)

// 本文件实现 GET /api/mcp/live:报告**当前进程**里 /mcp 到底有没有挂上。
//
// MCP.enabled / MCP.port 只在 main.go 启动时读一次(见 main.go 的 mcpSrv.Register(mux)
// 与独立端口监听),用户改配置之后运行中的进程**不会**改变 —— 界面却只显示配置值,
// 界面只显示配置值,可能与进程实际状态不一致(例如设置里显示已关闭、/mcp 却仍然 200)。
//
// 热重载监听要动 internal/mcp 与 main.go,所以这里改为**把真实状态如实显示出来**:
// 前端拿本接口的 live 与配置值对比,不一致就提示「配置已改,当前进程仍是旧的监听状态,
// 需重启生效」。
// 需重启生效」。
//
// 注册方式遵循本仓约定(见 routes_features.go):新路由写在自己的文件里,由
// featureRoutes() 显式登记,不改 api.go。
func mcpLiveRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/mcp/live", func(w http.ResponseWriter, r *http.Request) {
		// 用 mux 自己的路由表判断 /mcp 是否注册:与 main.go hasRoute 同一招
		// (未注册时会命中 SPA 兜底的 "/" 模式)。
		req, err := http.NewRequest(http.MethodGet, "/mcp", nil)
		pattern := "/"
		if err == nil {
			_, pattern = mux.Handler(req)
		}
		live := strings.EqualFold(strings.TrimSpace(pattern), "/mcp")
		writeJSON(w, map[string]any{
			"live":    live,
			"pattern": pattern,
			"note": "live 是**当前进程**的真实状态(启动时读取 MCP.enabled)," +
				"与设置里的值不一致时说明改动尚未生效,需重启 CCGSL。",
		})
	})
}
