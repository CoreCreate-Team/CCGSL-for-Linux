package api

import (
	"net/http"
)

// featureRoute 是「特性路由」的注册函数。
//
// 新特性写在自己的文件里,导出**一个具名函数**,再由本文件的 featureRoutes() 显式登记:
//
//	// 自己的文件里:
//	func addonFilesRoutes(mux *http.ServeMux, h *Handler) {
//	    mux.HandleFunc("POST /api/servers/{name}/addons/disabled", h.setAddonDisabled)
//	}
//
//	// routes_features.go 的 featureRoutes() 里追加一行:
//	{addonFilesRoutes},
//
// 装配顺序写成显式清单:init() 的追加顺序由「文件名 + 文件内行号」决定,是跨文件的
// 隐式契约,而顺序决定中间件的包裹层级。显式清单让顺序、集合与归属都在同一处可读可测。
//
// 注意:Go 1.22 起的 ServeMux 按「最具体者胜」匹配,注册顺序不影响匹配;
// 但重复注册**同一个 pattern** 会在启动时 panic,所以新增路由前先 grep api.go 确认没有同名路由。
type featureRoute func(mux *http.ServeMux, h *Handler)

// featureRoutes 返回全部特性路由,顺序即装配顺序:
// addon_files → ai_run_routes → cloudsave_routes → coreyun_routes → datadir → fssel → mcp_live →
// routes_features → server_properties_overview → steam_eggs → steam_extra → steam_repair。
//
// 测试(TestFeatureRoutesOrderIsStable)钉住这个顺序:改动顺序必须是有意的。
func featureRoutes() []featureRoute {
	return []featureRoute{
		addonFilesRoutes,
		aiRunRoutes,
		cloudsaveRoutes,
		coreyunRoutes,
		dataDirRoutes,
		fsSelRoutes,
		mcpLiveRoutes,
		eventsMuxRoutes,
		serverPropertiesRoutes,
		steamEggsRoutes,
		steamExtraRoutes,
		steamRepairRoutes,
	}
}

// eventsMuxRoutes 挂多路复用事件流(P1):一条 SSE 携带控制台/下载/AI 三路事件。
// 旧的三条流(/api/servers/events、/api/downloads/events、/api/ai/events)不动,
// 这条是叠加的 —— 旧前端和老二进制各自照旧。
func eventsMuxRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/events/mux", h.eventsMux)
}

// registerFeatureRoutes 由 Register() 末尾调用,把特性路由按显式清单挂到 mux 上。
func (h *Handler) registerFeatureRoutes(mux *http.ServeMux) {
	for _, r := range featureRoutes() {
		r(mux, h)
	}
}

// featureWrapper 是「特性中间件」:包在 mux **外层**,用于给 api.go 里既有的路由补
// 服务端强约束(例如 GET/POST /api/servers/{name}/file 的大文件防护,见 file_guard.go)。
//
// 既有 handler 在 api.go 里,且同一 pattern 不能注册两次(Go 1.22 ServeMux 会 panic),
// 中间件因此是"不改既有 handler 又能改既有接口行为"的挂载方式,由 main.go 在启动时串上:
//
//	http.ListenAndServe(addr, authStore.Gate(devRequestLog(api.WrapFeatures(apiH, mux))))
//
// 中间件运行在 auth 门禁之内(未登录仍然是 401/403),只处理自己关心的请求,
// 其余一律原样透传给 mux。
type featureWrapper func(h *Handler, next http.Handler) http.Handler

// featureWrappers 返回全部特性中间件,顺序即登记顺序(与改造前 init() 的登记顺序一致:
// file_guard → modpack_import_json → steam_eggs)。三条中间件各管一条互不相交的路径,
// 但顺序仍是显式契约:WrapFeatures 逆序包裹,清单里最后一条在最内层。
func featureWrappers() []featureWrapper {
	return []featureWrapper{
		fileGuardWrapper,
		modpackImportJSONAlias,
		wrapSteamGamesEggStatus,
	}
}

// WrapFeatures 由 main.go 在 ListenAndServe 前调用:把特性中间件串到 mux 外层
// (清单里靠前的在最外层)。h 为 nil 时原样返回,方便测试与 MCP stdio 等场景。
func WrapFeatures(h *Handler, next http.Handler) http.Handler {
	if h == nil {
		return next
	}
	ws := featureWrappers()
	for i := len(ws) - 1; i >= 0; i-- {
		next = ws[i](h, next)
	}
	return next
}

// ------------------------------------------------------------------
// 多路复用事件流:GET /api/events/mux
// ------------------------------------------------------------------
//
// 浏览器对同一主机只允许 6 条 HTTP/1.1 连接,而前端有三条 SSE(控制台/下载/AI);
// 每条流各选各的 leader 时,两个标签页就可能同时持有 3+3 条长连接,把 6 条额度吃光,
// 之后普通 fetch 请求不报错、只是一直排队。
// 这条流把三路事件**合并到一条连接**上:整个浏览器(所有标签页/窗口)只由
// BroadcastChannel 选出的 leader 窗口持有它,连接数与标签页数、流数都解耦 ——
// 全浏览器恒为 1 条;前端在 sharedEvents.ts 里按帧的 stream 字段分发,
// 旧后端(没有这条路由)时自动退回"每条流一条连接"或轮询。
//
// 帧契约(每一帧都是 JSON,data 字段即下面这些对象):
//
//	{"stream":"servers","snapshot":true,"servers":[{"server":"s1","data":"<整段历史>"}]}
//	{"stream":"servers","server":"s1","data":"TICK\r\n"}        实时输出块
//	{"stream":"downloads","task":{…Task…}}                      下载任务(连上先补发全部)
//	{"stream":"ai","snapshot":true,"state":{"history":[…],"busy":false,"op":null,"plan":null}}
//	{"stream":"ai","event":{…Event…}}                           AI 事件
//
// 与三条旧流的关系:旧路由原样保留(旧前端/旧二进制互不影响),这条是叠加的。

// muxFrame 是 /api/events/mux 的一帧:stream 决定前端往哪个订阅者分发。
type muxFrame struct {
	Stream   string `json:"stream"`
	Snapshot bool   `json:"snapshot,omitempty"`
	// servers 快照:
	Servers []muxServerFrame `json:"servers,omitempty"`
	// servers 增量:
	Server string `json:"server,omitempty"`
	Data   string `json:"data,omitempty"`
	// downloads(每个任务一帧,与 /api/downloads/events 的帧同构):
	Task any `json:"task,omitempty"`
	// ai:
	Event any `json:"event,omitempty"`
	State any `json:"state,omitempty"`
}

type muxServerFrame struct {
	Server string `json:"server"`
	Data   string `json:"data"`
}

// eventsMux 是「一条连接携带全部事件流」(GET /api/events/mux)。
//
// 订阅顺序很重要:先把三路都订阅上再写响应头,避免"刚连上就丢事件"的窗口。
func (h *Handler) eventsMux(w http.ResponseWriter, r *http.Request) {
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		writeErr(w, 500, "SSE 不可用")
		return
	}
	if h.svc == nil || h.dl == nil || h.ai == nil {
		writeErr(w, 503, "服务未就绪")
		return
	}
	srvCh, srvSnap := h.svc.SubscribeAll(r.Context())
	dlCh, dlSnap := h.dl.SubscribeAll(r.Context())
	aiCh := h.ai.Subscribe(r.Context())

	sseContentHeaders(w)
	w.Header().Set("X-Accel-Buffering", "no")
	s := sseStream{w: w, flusher: flusher}
	// 三路快照:前端连上后立刻拿到完整状态,不必再各拉一次列表接口。
	items := make([]muxServerFrame, 0, len(srvSnap))
	for _, it := range srvSnap {
		if len(it.Data) == 0 {
			continue
		}
		items = append(items, muxServerFrame{Server: it.Server, Data: string(it.Data)})
	}
	if !s.data(muxFrame{Stream: "servers", Snapshot: true, Servers: items}) {
		return
	}
	for _, t := range dlSnap {
		if !s.data(muxFrame{Stream: "downloads", Task: t}) {
			return
		}
	}
	hist, busy, op, plan := h.ai.SnapshotWithPlan()
	if !s.data(muxFrame{Stream: "ai", Snapshot: true, State: map[string]any{
		"history": hist, "busy": busy, "op": op, "plan": plan,
	}}) {
		return
	}
	// 心跳:空闲时保持连接可感知(注释帧不触发 EventSource 的 onmessage)。
	tick := s.heartbeat()
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if !s.ping() {
				return
			}
		case out, open := <-srvCh:
			if !open {
				srvCh = nil
				continue
			}
			if len(out.Data) == 0 {
				continue
			}
			if !s.data(muxFrame{Stream: "servers", Server: out.Server, Data: string(out.Data)}) {
				return
			}
		case t, open := <-dlCh:
			if !open {
				dlCh = nil
				continue
			}
			if !s.data(muxFrame{Stream: "downloads", Task: t}) {
				return
			}
		case ev, open := <-aiCh:
			if !open {
				aiCh = nil
				continue
			}
			if !s.data(muxFrame{Stream: "ai", Event: ev}) {
				return
			}
		}
	}
}
