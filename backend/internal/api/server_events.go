package api

import (
	"net/http"
)

// serverEvents SSE 流:先补历史缓冲,再实时推送;连接断开即取消订阅。
func (h *Handler) serverEvents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ch, history, ok := h.svc.Subscribe(r.Context(), name)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	sseContentHeaders(w)
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		writeErr(w, 500, "SSE 不可用")
		return
	}
	s := sseStream{w: w, flusher: flusher}
	send := func(data []byte) bool {
		if len(data) == 0 {
			return true
		}
		return s.data(string(data))
	}
	if !send(history) {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case chunk, open := <-ch:
			if !open {
				return
			}
			if !send(chunk) {
				return
			}
		}
	}
}

// serversEvents 是「全部服务器控制台」的单条 SSE(GET /api/servers/events)。
//
// 浏览器对同一主机只允许 6 条 HTTP/1.1 连接,每个服务器详情窗口各占一条
// /api/servers/{name}/events 就会打满连接池。有了这条全局流,前端(sharedEvents.ts)
// 可以在同源多窗口之间用 BroadcastChannel 选主,只留**一个**窗口持有 SSE,
// 其余窗口靠广播接收,连接占用与窗口数解耦。
//
// 帧契约(与单服务器流 /api/servers/{name}/events 不同,后者是纯 JSON 字符串):
//
//	data: {"server":"srvA","data":"TICK 1\r\n"}          实时输出块
//	data: {"snapshot":true,"servers":[{"server":"srvA","data":"<整段历史缓冲>"},…]}
//	                                                     连上先补的全部历史(可能为空数组)
//
// 即:第一帧一定是快照帧(snapshot=true),之后都是带 server 标签的增量帧。
// data 字段与单服务器流一致 —— 是 Go 字符串的 JSON 编码,前端 JSON.parse 后即为
// 原始控制台文本(换行是字面量 \r\n),两个流的解码逻辑因此可以完全共用。
func (h *Handler) serversEvents(w http.ResponseWriter, r *http.Request) {
	ch, snap := h.svc.SubscribeAll(r.Context())
	sseContentHeaders(w)
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		writeErr(w, 500, "SSE 不可用")
		return
	}
	s := sseStream{w: w, flusher: flusher}
	type snapItem struct {
		Server string `json:"server"`
		Data   string `json:"data"`
	}
	items := make([]snapItem, 0, len(snap))
	for _, it := range snap {
		if len(it.Data) == 0 {
			continue
		}
		items = append(items, snapItem{Server: it.Server, Data: string(it.Data)})
	}
	if !s.data(map[string]any{"snapshot": true, "servers": items}) {
		return
	}
	// 心跳:长时间没有输出的服务器(空闲)也要保持连接可感知,注释帧不触发 onmessage。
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
		case out, open := <-ch:
			if !open {
				return
			}
			if len(out.Data) == 0 {
				continue
			}
			if !s.data(map[string]any{"server": out.Server, "data": string(out.Data)}) {
				return
			}
		}
	}
}
