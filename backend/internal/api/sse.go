package api

// sse.go —— 事件流(SSE)的**唯一**实现:帧格式、刷新与心跳策略。
//
// 全仓有 6 条 text/event-stream:单服务器控制台(GET /api/servers/{name}/events)、
// 全部服务器控制台(/api/servers/events)、单任务下载(/api/downloads/{id}/events)、
// 全部下载任务(/api/downloads/events)、AI 助手(/api/ai/events)、以及把三路合一
// 的 /api/events/mux。它们的线格式本来是逐份复制的(尤其是「25s ticker + `: ping`
// 注释帧」的心跳),改一处就要追着改所有副本(smell-check F-65)。这里收敛成一份:
//
//	data: <json>\n\n      每一帧(注释帧之外只有这一种帧)
//	: ping\n\n            心跳:空闲时保持连接可感知,注释行不触发 EventSource.onmessage
//
// 帧契约(不可改,前端与旧版本按它解析):
//   - 一帧 = 一行 `data: ` + JSON + 空行;JSON 里的换行是 Go 字符串的转义形式;
//   - 心跳是注释帧,前端只当"连接还活着",不解析内容;
//   - 单流按各自已有语义决定**是否**发心跳:6 条流里 3 条发(心跳语义见各 handler
//     注释),另外 3 条不发 —— 这里只提供能力,不改变任何一条流的既有行为。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// sseHeartbeatInterval 是空闲心跳间隔:足够让浏览器/中间层确认连接仍在,
	// 又不会为了保活把带宽和唤醒次数推高(25 秒是六条流一直以来的取值)。
	sseHeartbeatInterval = 25 * time.Second
	// ssePingFrame 是心跳帧的字节(`: ` 开头的注释行 + 空行)。
	ssePingFrame = ": ping\n\n"
)

// sseContentHeaders 设置所有事件流共有的响应头。
// 逐流额外的头(例如 mux 的 X-Accel-Buffering)由调用方自己补。
func sseContentHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
}

// sseStream 是一条事件流的写出器:统一 data 帧、心跳帧与刷新的语义。
// flusher 允许为 nil(httptest.ResponseRecorder 等不支持刷新的实现):
// 此时只写不刷,与逐流复制时的 `if flusher != nil` 等价。
type sseStream struct {
	w       io.Writer
	flusher http.Flusher
}

// data 写一帧并刷新,返回 false 表示写失败(调用方应结束这条流)。
// JSON 编码失败返回 true:与原先各 handler 的 `b, _ := json.Marshal(...)` 一样,
// 跳过这一帧、流继续(实际不可达 —— 帧都是 map/结构体,不含 channel/函数)。
func (s sseStream) data(v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return true
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", b); err != nil {
		return false
	}
	s.flush()
	return true
}

// flush 立刻把已写内容推给客户端(flusher 为 nil 时是空操作)。
func (s sseStream) flush() {
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

// open 把响应头(状态行 + Content-Type/Cache-Control)**立刻**推给客户端。
// 每条流设置完头部之后必须马上调用:net/http 会把响应头缓冲到第一次 Write,而
// 没有现存事件的流(例如空注册表的 /api/downloads/events)在心跳之前一次都不写
// —— 客户端在那 25 秒里连状态行都看不到。
func (s sseStream) open() {
	s.flush()
}

// heartbeat 打开心跳:返回的 ticker 每 sseHeartbeatInterval 触发一次,
// 触发时调用 ping。**调用方必须 defer ticker.Stop()**。
func (s sseStream) heartbeat() *time.Ticker {
	return time.NewTicker(sseHeartbeatInterval)
}

// ping 写心跳注释帧并刷新,返回 false 表示写失败(调用方应结束这条流)。
func (s sseStream) ping() bool {
	if _, err := io.WriteString(s.w, ssePingFrame); err != nil {
		return false
	}
	s.flush()
	return true
}
