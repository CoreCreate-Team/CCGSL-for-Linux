package coreyun

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 回环回调服务器:登录流程的**本地侧 wire 契约**(B2 §5.5 的 B1–B12)。
//
// 形态:系统浏览器 + 本机回环 HTTP 服务器 + 阻塞等待回调(**不是** in-app 浏览器、
// **不是** device code、**不是**轮询)。桌面端是裸 Winsock 手写 HTTP
// (core/CCGSLLoopbackAuth.cpp,全仓唯一裸 socket 服务端);Go 端用 net/http,但**逐条**
// 复刻它的安全边界:
//
//	B1  只绑 127.0.0.1(字面量),绝不 0.0.0.0/::  —— net.Listen("tcp", "127.0.0.1:0")
//	B2  端口 = 0(临时端口),bind 后从 listener 取回真实端口
//	B3  只承认**一次合法回调**;会话终结后立刻停止 listen
//	B4  对端必须是回环(127.0.0.0/8),否则**关连接并继续等待**
//	B5  路径**逐字节**等于 /callback;query **只允许** code、state 两个键
//	B6  Host 必须**恰好**是 127.0.0.1:<本次端口>(挡 DNS-rebinding)
//	B7  带 Origin 时必须等于 account 站点源;**刻意不做 CORS 预检**,只拒绝
//	B8  403/404/405 的拒绝页**不回显 code/state**(拒绝页也会进浏览器历史/截图)
//	B9  响应头固定:text/html; charset=utf-8 + no-store + no-referrer + nosniff + Connection: close
//	B10 生命上限(默认 180s,可配);超时 ⇒ 关监听 + 会话结构清零
//	B11 会话只在内存;结束(成功/超时/取消/state 不匹配/缺 code)立刻清零 verifier/state
//	B12 只接受 GET;非 GET 一律 405
//
// **关键取舍(B3 vs DoS;桌面端 CCGSLLoopbackAuth.h:22-30 的同一段论证)**:
// "只接受一次"指的是**一次合法回调**。形状/头不对的请求(恶意页面探测、Host 不符、
// favicon.ico)只回错并**继续等待** —— 否则浏览器里任意一个网页都能通过对本机端口发一次
// 带 Origin 的请求,把用户正在进行的登录打掉。只有"路径 = /callback **且** 形如真回调"
// 的请求才终结会话。

// LoopbackOutcome 是一次等待的结局。
type LoopbackOutcome int

const (
	// LoopbackSuccess 合法回调到达,code/state 已取出。
	LoopbackSuccess LoopbackOutcome = iota
	// LoopbackNoCode 形状与头都对,但缺 code(例如用户手工改了 URL)。
	LoopbackNoCode
	// LoopbackStateMismatch 形状合法但 state 不匹配/缺失 ⇒ 立刻收尾,**不发兑换**。
	LoopbackStateMismatch
	// LoopbackTimeout 到点(默认 180s)。
	LoopbackTimeout
	// LoopbackCancelled 调用方取消(UI 的「取消登录」)。
	LoopbackCancelled
	// LoopbackSocketError 监听/绑定失败。
	LoopbackSocketError
)

// LoopbackOutcomeText 给三条主路径(成功/超时/取消)与其余结局各一句可读中文。
// 文案与桌面端 loopbackOutcomeText 同义(超时那句把秒数写死 180 —— 与默认值一致;
// 自定义超时时调用方用 Result.ErrorOverride)。
func LoopbackOutcomeText(o LoopbackOutcome) string {
	switch o {
	case LoopbackSuccess:
		return "浏览器登录已完成"
	case LoopbackNoCode:
		return "浏览器没有返回登录凭据,已中止。请重新点击「浏览器登录」。"
	case LoopbackStateMismatch:
		return "登录校验失败(state 不匹配),已中止(安全校验失败)。请重新点击「浏览器登录」。"
	case LoopbackTimeout:
		return "等待浏览器登录超时(180 秒)。请重新点击「浏览器登录」。"
	case LoopbackCancelled:
		return "已取消浏览器登录。"
	default:
		return "本机回调监听不可用(无法在 127.0.0.1 上建立监听)。"
	}
}

// LoopbackResult 是一次 Wait 的结果。
type LoopbackResult struct {
	Outcome LoopbackOutcome
	// Code 一次性授权码(**不是** bearer token;仍要走兑换端点)。
	Code string
	// State 回调里带回的 state(仅供调用方做常数时间比对;用完即清零)。
	State string
	// Error 可读中文(SocketError/Timeout/Cancelled/StateMismatch/NoCode 非空)。
	Error string
	// Port 本次会话实际绑定的端口。
	Port int
	// LastStatus 最后一次回给浏览器的状态码(0 = 一次都没回过)。
	LastStatus int
	// RejectedRequests 被拒后**继续等待**的次数(形状/头/方法不对)。
	RejectedRequests int
}

// LoopbackServer 是一次登录会话的回环监听。
type LoopbackServer struct {
	ln            net.Listener
	srv           *http.Server
	port          int
	localAddr     string
	accountBase   string
	allowedOrigin string
	// expectedState 用原子指针持有:ServeHTTP(请求 goroutine)与 Close(等待 goroutine)
	// 会并发读写它(B11 的"会话结束即清零")。
	expectedState atomic.Pointer[string]

	resultCh chan LoopbackResult
	closed   atomic.Bool
	// terminated:已有一次合法回调终结过会话(第二个真回调只回错页,不再改状态)。
	terminated atomic.Bool
	rejected   atomic.Int64
	lastStatus atomic.Int64

	closeOnce sync.Once
	logf      func(format string, args ...any)
}

// LoopbackOptions 是 StartLoopback 的可选参数。
type LoopbackOptions struct {
	// Logger 日志出口(默认 log.Printf)。**只允许打印端口/状态码/计数**。
	Logger func(format string, args ...any)
}

// StartLoopback 只绑 127.0.0.1:0(B1+B2)并起一个严格校验的 HTTP 服务器。
//
// accountBase 用于两处:成功页里的 `<accountBase>/login/done` 链接,以及 B7 的 Origin 白名单。
//
// expectedState 是本次会话期望的 state(客户端自己校验;服务端**不校验** state)。
// 必须在**开始监听之前**就有值 —— 否则"监听已开、期望值还没设"的窗口里到达的真回调
// 会被当成匹配。传空串 ⇒ **任何回调都被拒**(state 不匹配):没有期望值就无从证明回调
// 属于本次会话,纵深防御不依赖"套接字已经关了"这条并发事实。
func StartLoopback(accountBase, expectedState string, opts LoopbackOptions) (*LoopbackServer, error) {
	logf := opts.Logger
	if logf == nil {
		logf = defaultLogf
	}
	base := strings.TrimRight(strings.TrimSpace(accountBase), "/")

	// B1:host 是**字面量** "127.0.0.1";端口 0 交给内核挑(B2)。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("无法在本机回环地址上启动回调监听:%w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("无法在本机回环地址上启动回调监听:监听地址类型不是 TCP")
	}
	l := &LoopbackServer{
		ln:            ln,
		port:          tcpAddr.Port,
		localAddr:     tcpAddr.IP.String(),
		accountBase:   base,
		allowedOrigin: OriginFromBaseURL(base),
		resultCh:      make(chan LoopbackResult, 1),
		logf:          logf,
	}
	l.expectedState.Store(&expectedState)
	l.srv = &http.Server{
		Handler: l,
		// 与桌面端"给已连接的 socket 设 5s 收发超时"同义:连上却不说话不许把登录拖死。
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       5 * time.Second,
	}
	// 回调页不需要任何请求体/长连接;关掉 Keep-Alive 让每条连接用完即弃(B9 的
	// Connection: close 是"响应级"的,这里是"服务级"的兜底)。
	l.srv.SetKeepAlivesEnabled(false)
	go func() {
		if err := l.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) &&
			!errors.Is(err, net.ErrClosed) {
			l.logf("coreyun: loopback serve ended port=%d err=%v", l.port, err)
		}
	}()
	// 日志只记端口与"Origin 白名单是否可用"(B7 的布尔量),**绝不记 URL/state/code**。
	originBound := 0
	if l.allowedOrigin != "" {
		originBound = 1
	}
	l.logf("coreyun: loopback listen ready port=%d addr=%s origin-bound=%d",
		l.port, l.localAddr, originBound)
	return l, nil
}

// Port 返回本次绑定的临时端口(B2:不是猜的、不是固定的)。
func (l *LoopbackServer) Port() int { return l.port }

// LocalAddr 返回实际绑定地址(应为 "127.0.0.1")。
func (l *LoopbackServer) LocalAddr() string { return l.localAddr }

// RedirectURI 返回唯一合法形状的 redirect_uri(既进登录 URL 的 query,又进兑换 body 原文)。
func (l *LoopbackServer) RedirectURI() string { return BuildRedirectURI(l.port) }

// AllowedOrigin 是 B7 推出来的 Origin 白名单(空串 ⇒ 带 Origin 的请求一律拒绝)。
func (l *LoopbackServer) AllowedOrigin() string { return l.allowedOrigin }

// Close 幂等地收尾:停止 listen 并等待在途响应写完(B3:会话终结后不再 listen)。
//
// 用 Shutdown(优雅)而不是直接 Close:handler 刚写完的那个"登录成功"页必须真的到达浏览器。
func (l *LoopbackServer) Close() {
	l.closeOnce.Do(func() {
		l.closed.Store(true)
		// B11:会话结束 ⇒ 本结构体不再持有 state 引用(调用方对 verifier/state 另有清零)。
		empty := ""
		l.expectedState.Store(&empty)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = l.srv.Shutdown(ctx) // 立刻停止 accept,等在途连接结束
		_ = l.srv.Close()       // 兜底:2s 内没结束的连接直接断
		_ = l.ln.Close()
	})
}

// Wait 阻塞等到"一次合法回调 / 超时 / 取消"。timeout<=0 ⇒ 用默认 180s。
// cancel 为 nil 表示没有外部取消源。
func (l *LoopbackServer) Wait(ctx context.Context, timeout time.Duration,
	cancel <-chan struct{}) LoopbackResult {
	if timeout <= 0 {
		timeout = DefaultLoginTimeoutSec * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case r := <-l.resultCh:
		l.Close() // B3:合法回调终结会话 ⇒ 立刻不再 listen
		return r
	case <-timer.C:
		// B10:超时 ⇒ 关监听(调用方随后清零 verifier/state)。
		l.Close()
		return LoopbackResult{
			Outcome:          LoopbackTimeout,
			Error:            fmt.Sprintf("等待浏览器登录超时(%d 秒)。请重新点击「浏览器登录」。", int(timeout.Seconds())),
			Port:             l.port,
			LastStatus:       int(l.lastStatus.Load()),
			RejectedRequests: int(l.rejected.Load()),
		}
	case <-cancel:
		l.Close()
		return LoopbackResult{
			Outcome:          LoopbackCancelled,
			Error:            LoopbackOutcomeText(LoopbackCancelled),
			Port:             l.port,
			LastStatus:       int(l.lastStatus.Load()),
			RejectedRequests: int(l.rejected.Load()),
		}
	case <-ctx.Done():
		l.Close()
		return LoopbackResult{
			Outcome:          LoopbackCancelled,
			Error:            LoopbackOutcomeText(LoopbackCancelled),
			Port:             l.port,
			LastStatus:       int(l.lastStatus.Load()),
			RejectedRequests: int(l.rejected.Load()),
		}
	}
}

// expectedStateText 读回期望的 state(会话结束后为空串)。
func (l *LoopbackServer) expectedStateText() string {
	if p := l.expectedState.Load(); p != nil {
		return *p
	}
	return ""
}

// ServeHTTP 是**唯一**的请求判定入口(判定顺序与桌面端 CCGSLLoopbackAuth.cpp:602-620 相同:
// 方法 → 路径 → Host → 查询键 → Origin → code/state)。
func (l *LoopbackServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// B4:对端必须是回环。不合格 ⇒ 关连接、**继续等待**(不终结会话)。
	if !isLoopbackPeer(r.RemoteAddr) {
		l.rejected.Add(1)
		l.logf("coreyun: loopback rejected non-loopback peer port=%d", l.port)
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		l.writePage(w, http.StatusForbidden, verifyFailedPage)
		return
	}

	if l.terminated.Load() {
		// 会话已被一次合法回调终结:后续请求只回错页,不改任何状态(B3)。
		l.rejected.Add(1)
		l.writePage(w, http.StatusBadRequest, verifyFailedPage)
		return
	}

	// B12:只接受 GET。
	if r.Method != http.MethodGet {
		l.rejected.Add(1)
		l.writePage(w, http.StatusMethodNotAllowed, methodNotAllowedPage)
		return
	}
	// B5:路径**逐字节**等于 /callback(含 / 与 /favicon.ico 都拒)。
	if r.URL.Path != LoopbackCallbackPath {
		l.rejected.Add(1)
		l.writePage(w, http.StatusNotFound, notFoundPage)
		return
	}
	// B6:Host **恰好**是 127.0.0.1:<本次端口>(挡 DNS-rebinding)。
	// 注意用 r.Host(而不是 r.URL.Host):它就是 Host 头(HTTP/1.0 无 Host 时为空 ⇒ 拒绝)。
	if r.Host != fmt.Sprintf("127.0.0.1:%d", l.port) {
		l.rejected.Add(1)
		l.writePage(w, http.StatusBadRequest, verifyFailedPage)
		return
	}
	// B5:query 只允许 code、state 两个键(多一个键就拒;重复键不算多键,与桌面端同口径)。
	values, onlyAllowed := ParseLoginCallbackQuery(r.URL.RawQuery, "code", "state")
	if !onlyAllowed {
		l.rejected.Add(1)
		l.writePage(w, http.StatusBadRequest, verifyFailedPage)
		return
	}
	// B7:带 Origin 时必须等于 account 站点源。**不做 CORS 预检**,只拒绝。
	if origin := r.Header.Get("Origin"); origin != "" {
		if l.allowedOrigin == "" || origin != l.allowedOrigin {
			l.rejected.Add(1)
			l.writePage(w, http.StatusBadRequest, verifyFailedPage)
			return
		}
	}

	// ---- 到这里就是"真的回调":会话**终结**(B3)----
	code := values["code"]
	state := values["state"]
	res := LoopbackResult{
		Code:             code,
		State:            state,
		Port:             l.port,
		RejectedRequests: int(l.rejected.Load()),
	}
	switch {
	case code == "":
		l.lastStatus.Store(http.StatusBadRequest)
		l.writePage(w, http.StatusBadRequest, verifyFailedPage)
		res.Outcome = LoopbackNoCode
		res.Error = LoopbackOutcomeText(LoopbackNoCode)
		res.LastStatus = http.StatusBadRequest
	case l.expectedStateText() == "" || !ConstantTimeEqualString(state, l.expectedStateText()):
		// 服务端**不校验** state;这是客户端自己的安全校验 ⇒ 不匹配立刻收尾、**不发兑换**。
		// ⚠ 期望 state 为空(调用方传了空串、或会话已被 Close/超时清零)⇒ **拒绝**,不是"跳过校验":
		// 那种状态下"没有可比对的东西"= 无法证明这次回调属于本次会话,放行等于把最后一道
		// 本地校验也交给"套接字已经关了"这条并发事实(纵深防御不该依赖它)。
		l.lastStatus.Store(http.StatusBadRequest)
		l.writePage(w, http.StatusBadRequest, verifyFailedPage)
		res.Outcome = LoopbackStateMismatch
		res.Error = LoopbackOutcomeText(LoopbackStateMismatch)
		res.LastStatus = http.StatusBadRequest
	default:
		l.lastStatus.Store(http.StatusOK)
		l.writePage(w, http.StatusOK, successPage(l.accountBase))
		res.Outcome = LoopbackSuccess
		res.LastStatus = http.StatusOK
	}
	l.terminated.Store(true)
	select {
	case l.resultCh <- res:
	default:
		// 缓冲为 1 且只会有一个 winner;真到这里说明有并发真回调,丢弃即可。
	}
}

// writePage 写出 B8/B9 的固定响应:**拒绝页绝不回显 code/state**。
//
// body 恒为上面四个**静态常量页**之一 —— 本函数只接收页面常量,不接收任何来自请求的
// 字符串,这是"不回显"的结构性保证(而不是靠调用方自觉)。
func (l *LoopbackServer) writePage(w http.ResponseWriter, status int, body string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Connection", "close")
	h.Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// isLoopbackPeer 判断 "ip:port" 形式的对端地址是否落在回环里(B4)。
//
// 只认 127.0.0.0/8 字面量:**不做任何名字/DNS 解析**(名字可被 hosts 改写)。
// 同时接受 IPv6 回环 ::1 —— 我们只绑 IPv4,这一步只是不让 ::1 形态漏成"非回环"。
func isLoopbackPeer(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// IsLoopbackIPv4 判断点分十进制 IPv4 是否落在 127.0.0.0/8(桌面端 loopbackIsLoopbackPeer
// 的 Go 形态;**只认字面量**,不做名字解析)。导出是为了让 B4 的判定可被逐条测试与复用。
func IsLoopbackIPv4(dotted string) bool {
	if !strings.HasPrefix(dotted, "127.") {
		return false
	}
	parts := strings.Split(dotted, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

// ------------------------------------------------------------------
// B8:四个页面。**静态文案**,绝不回显 code/state(连请求头都不引用)。
// 文案与桌面端 loopbackSuccessPage / VerifyFailed / NotFound / MethodNotAllowed 一致。
// ------------------------------------------------------------------

const verifyFailedPage = "<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">" +
	"<title>回调校验失败</title></head><body>" +
	"<h1>回调校验失败</h1><p>请返回应用重新登录。</p></body></html>"

const notFoundPage = "<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">" +
	"<title>无效的回调地址</title></head><body>" +
	"<h1>无效的回调地址。</h1></body></html>"

const methodNotAllowedPage = "<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">" +
	"<title>不支持的方法</title></head><body>" +
	"<h1>不支持的方法。</h1></body></html>"

// successPage 明确宣告成功,并告诉用户可以关窗回应用。
// 页尾那个链接用 <a href> 而不是自动跳转:自动跳转会在网络不通时把用户留在白屏上。
func successPage(accountBase string) string {
	html := "<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">" +
		"<title>登录成功</title></head><body>" +
		"<h1>登录成功</h1>" +
		"<p>登录成功,可以关闭此窗口并返回应用。</p>"
	base := strings.TrimRight(accountBase, "/")
	if base != "" {
		html += "<p><a href=\"" + base + "/login/done\">返回登录页</a></p>"
	}
	return html + "</body></html>"
}
