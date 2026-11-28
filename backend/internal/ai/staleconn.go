package ai

// 「复用了一条已经失效的 keep-alive 连接」这一种传输层失败的处理。
//
// Go 传输层自身只在请求**可以被重放**时才重试(net/http 的 Request.isReplayable),
// 而 POST 默认不可重放 —— 这是正确的保守选择("重发一个 POST" 可能是"把同一轮对话再发一遍")。
// 所以这里不做全局放开,只在一个**可证明请求没有到达任何活着的上游**的子集上补一次重试。
//
// 判定"可重试"的三个必要条件(缺一不可,宁可不重试也不重复发):
//
//  1. **本次用的是池子里的复用连接**(httptrace.GotConn 的 Reused)。
//     新建连接失败说明上游真的不可达(DNS/拒连/TLS/超时),必须让用户看到,不掩盖。
//  2. **错误属于"对端已消失"这一类**(EOF / RST / EPIPE / Go 的 idle-closed 哨兵)。
//     超时(timeout)一律排除:那说明请求可能已经送达,只是对方慢。
//  3. **拿不到任何响应**(client.Do 返回 err 且 resp == nil)、且 ctx 没被取消
//     (用户点「停止」必须立刻生效,不能因为重试而拖住)。
//
// 满足这三条时的语义:请求体被写进了一条**对端已经关闭**的 socket,上游进程早已不在,
// 不存在"处理过这个请求"的可能 —— 重试不会造成同一轮对话被上游执行两次。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"syscall"
)

// errServerClosedIdleText 是 Go 传输层 net/http 内部哨兵 errServerClosedIdle 的文案。
//
// 该值未导出,无法用 errors.Is 匹配,只能按文案比对。它专指"连接在空闲时被对端关闭",
// 由 readLoop 在 peek 到 EOF 时设置(net/http/transport.go 的 readLoopPeekFailLocked)。
// 万一未来 Go 改了文案,最坏结果是**不重试**(退化成今天的行为),不会误重试、不会重复发。
const errServerClosedIdleText = "http: server closed idle connection"

// connReuseTrace 记录本次请求是否用到了连接池里的复用连接。
//
// GotConn 由 net/http 在本 goroutine 内同步回调,atomic 只是额外的保险
// (配合 -race 也无争议)。
type connReuseTrace struct{ reused atomic.Bool }

func (t *connReuseTrace) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { t.reused.Store(info.Reused) },
	}
}

func (t *connReuseTrace) reusedConn() bool { return t.reused.Load() }

// staleKeepAliveError 判断 err 是否属于「复用了一条对端已关闭的 keep-alive 连接」。
//
// 排除项与包含项一样重要:
//   - 任何 Timeout(含 ResponseHeaderTimeout / ctx 超时)→ 不算:请求可能已送达;
//   - DNS / TLS / 拒连 / 地址错 → 不算:上游确实不可达,应当让用户看到;
//   - context.Canceled(用户点停止)→ 不算。
func staleKeepAliveError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var nerr interface{ Timeout() bool }
	if errors.As(err, &nerr) && nerr.Timeout() {
		return false
	}
	for _, sentinel := range []error{
		io.EOF, io.ErrUnexpectedEOF,
		syscall.ECONNRESET, syscall.EPIPE, syscall.ECONNABORTED,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return strings.Contains(err.Error(), errServerClosedIdleText)
}

// doStaleRetry 是生产入口:自动挂上 GotConn 追踪,判断本次请求是否复用了池子里的连接。
func doStaleRetry(client *http.Client, req *http.Request) (*http.Response, error) {
	tr := &connReuseTrace{}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), tr.trace()))
	resp, err := client.Do(req)
	return staleRetryTail(client, req, tr.reusedConn(), resp, err)
}

// 参数 req 必须是可重放的(http.NewRequestWithContext + bytes.Reader 会自带 GetBody);
// 拿不到 GetBody 时宁可不重试。
//
// 重试前会 CloseIdleConnections():保证重试用的是**新连接**,而不是又一条池子里的
// 死连接(否则一次重试可能还是失败,用户仍会看到失败)。
//
// 只重试**一次** —— 不做循环、不做退避,避免在真实故障时把请求放大成多次。
func staleRetryTail(client *http.Client, req *http.Request, reused bool,
	resp *http.Response, err error) (*http.Response, error) {
	if err == nil || resp != nil {
		return resp, err
	}
	if !reused {
		return nil, err
	}
	if req.Context().Err() != nil {
		return nil, err
	}
	if !staleKeepAliveError(err) {
		return nil, err
	}
	if req.GetBody == nil {
		return nil, err
	}
	body, berr := req.GetBody()
	if berr != nil {
		return nil, err
	}
	client.CloseIdleConnections()
	req2, rerr := http.NewRequestWithContext(req.Context(), req.Method, req.URL.String(), body)
	if rerr != nil {
		return nil, err
	}
	req2.Header = req.Header.Clone()
	resp2, err2 := client.Do(req2)
	if err2 != nil {
		return nil, err2
	}
	return resp2, nil
}
