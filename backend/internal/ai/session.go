// Package ai 实现 AI 服务器助手:OpenAI 兼容对话 + 本地 agent 循环。
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcp"
)

type Msg struct {
	Role      string `json:"role"` // user / assistant
	Content   string `json:"content"`
	Reasoning string `json:"reasoning,omitempty"` // 深度思考过程(模型 reasoning_content)
	Time      int64  `json:"time"`
}

type OpTool struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type OpCard struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// Kind 区分两种卡:"task" = 一次授权卡(同意后本任务内的**建设类**写操作自动连续执行,
	// 不再逐条询问);"confirm" = 单次确认卡(卡内含高风险写操作,只授权这张卡列出的这几步)。
	Kind string `json:"kind"`
	// Scope 是 task 卡的授权范围说明(中文动作名,给用户看"同意后哪些事会自动做")。
	Scope []string `json:"scope,omitempty"`
	// ScopeTools 是 task 卡实际授予的工具名(前端不展示,便于排查与测试断言)。
	ScopeTools []string `json:"scope_tools,omitempty"`
	Tools      []OpTool `json:"tools"`
}

type StepEvent struct {
	RunID  string `json:"run_id"`
	Index  int    `json:"index"` // 从 1 开始
	Tool   string `json:"tool"`
	Title  string `json:"title"`
	Status string `json:"status"` // running / ok / failed / skipped
	Detail string `json:"detail,omitempty"`
	// Tier 是这一步的授权级别(read/constructive/confirm),让用户看清哪些是"授权内自动执行"。
	Tier string `json:"tier,omitempty"`
}

// Event SSE 事件:kind = history/tool/op/reply/busy/error
type Event struct {
	Kind string `json:"kind"`
	Data any    `json:"data,omitempty"`
	Text string `json:"text,omitempty"`
}

type Session struct {
	cfg *config.Config
	mcp *mcp.Server

	mu      sync.Mutex
	history []Msg
	busy    bool
	op      *pendingOp
	plan    *Plan
	subs    map[chan Event]struct{}
	client  *http.Client
	// creds 是官方 AI 凭据的读取面(生产 = internal/coreyun;测试可注入假凭据)。
	// ⚠ 它拿到的 virtualKey 是**秘密**:绝不允许序列化进任何响应或日志。
	creds CredentialSource

	// handledOps:已处理过的 opId(同意或拒绝)→ 处理时刻。同一个 opId 只会被执行一次。
	handledOps map[string]time.Time
	// recentOps:本会话刚刚执行过的写工具(仅用于识别模型重放,不在 API 上暴露)。
	recentOps []opRecord

	// grant:当前任务的用户授权(见 grant 的注释)。nil = 未授权,写操作要出卡等确认。
	grant   *grant
	run     *runState
	lastRun *runSnapshot
	// runCancel / stopped:本轮的停止开关。Stop() 会取消 ctx,让模型请求与
	// 正在下载/安装的工具尽快返回,并在下一步开始前退出循环。
	runCancel context.CancelFunc
	stopped   bool

	// chat 是可注入的模型调用入口(单测用假上游脚本驱动 agent 循环,
	// 生产环境恒为 callModelStream 的包装)。
	chat chatFunc
}

type chatFunc func(ctx context.Context, ep providerConfig, offerTools bool, msgs []openaiMsg,
	onDelta func(content, reasoning string)) (modelResult, error)

func NewSession(cfg *config.Config, srv *mcp.Server) *Session {
	s := &Session{
		cfg: cfg, mcp: srv,
		subs:       map[chan Event]struct{}{},
		handledOps: map[string]time.Time{},
		client: &http.Client{
			// 请求期限在发送前设置，覆盖连接、响应头和读取响应体。
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				// 解析/连接/发送超时 30 s(桌面 kHttpConnectTimeoutSeconds)。
				DialContext:           (&net.Dialer{Timeout: httpConnectTimeoutSeconds * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   httpConnectTimeoutSeconds * time.Second,
				ResponseHeaderTimeout: httpReceiveTimeoutSeconds * time.Second,
				ForceAttemptHTTP2:     true,
				// IdleConnTimeout 给空闲连接一个上限寿命(零值 = 永不回收):让"躺太久"的连接在
				// **被复用之前**就被本端丢掉,减少复用死连接的机会。
				IdleConnTimeout: 30 * time.Second,
			},
		},
	}
	s.chat = func(ctx context.Context, ep providerConfig, offerTools bool, msgs []openaiMsg,
		onDelta func(string, string)) (modelResult, error) {
		return s.callModelStream(ctx, ep, offerTools, msgs, onDelta)
	}
	s.loadHistory()
	return s
}

// ---- 会话历史持久化 ----

func (s *Session) historyPath() string {
	return filepath.Join(s.cfg.Dir, "ai_history.json")
}

// loadHistory 读会话历史。上限 historyMaxMessages(40)——超过时**丢最旧的 2 条**
// (桌面端 :373-375;Linux 原先在上限 200,本次对齐)。**没有摘要**。
func (s *Session) loadHistory() {
	b, err := os.ReadFile(s.historyPath())
	if err != nil {
		return
	}
	var h []Msg
	if json.Unmarshal(b, &h) == nil {
		s.history = trimHistory(h)
	}
}

// trimHistory 把历史裁到上限:超出时每次丢最旧的 historyOverflowDrop(2) 条。
func trimHistory(h []Msg) []Msg {
	for len(h) > historyMaxMessages {
		h = h[historyOverflowDrop:]
	}
	return h
}

// appendHistoryLocked 追加一条历史并立即执行同一套裁剪(调用方须持有 s.mu)。
func (s *Session) appendHistoryLocked(m Msg) {
	s.history = append(s.history, m)
	s.history = trimHistory(s.history)
}

func (s *Session) saveHistory() {
	s.mu.Lock()
	h := append([]Msg(nil), s.history...)
	s.mu.Unlock()
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.historyPath(), b, 0o644)
}

// ErrBusy 表示上一轮还在跑:这条新消息**没有被接受**(既不排队,也不静默丢弃)。
// HTTP 层据此回 409 + code=ai_busy,而不是回一个 ok:true 把消息吞掉。
var ErrBusy = errors.New("正在处理上一条消息,请稍候再试")

// ErrEmptyMessage 表示 trim 之后没有内容可发(HTTP 层对应既有的 400「缺少 message」)。
var ErrEmptyMessage = errors.New("缺少 message")

// Send 开始一段**新对话**。三道闸门(凭据 → 额度 → 条款)在发请求之前一次问清:
// 官方通道没有凭据/额度用尽/条款未接受时**一个字节都不发**,只把原因写进对话。
//
// 返回值:nil = 这句话被接受并已开始处理;ErrBusy = 上一轮还在跑,这句话**没有被接受**;
// 其余错误 = 三道闸门拦下(原因已写进历史)。**永不排队**:收不下就如实说,不假装成功。
//
// "额度用尽拦住新对话"是桌面端 ff20631 的规则;续跑(ApproveOp/ApprovePlan/Resume)
// 不是新对话,不受该闸门影响。
func (s *Session) Send(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return ErrEmptyMessage
	}
	if err := s.Ready(); err != nil {
		// 与桌面端 startChat 的失败收尾同形:历史里留一条"请求失败:<原因>"。
		s.appendAssistant("请求失败:" + err.Error())
		return err
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return ErrBusy
	}
	s.busy = true
	// 新的一句话代表新的任务:清掉"刚执行过的写操作"记录与上一轮的任务授权。
	s.recentOps = nil
	s.grant = nil
	s.lastRun = nil
	s.appendHistoryLocked(Msg{Role: "user", Content: text, Time: time.Now().Unix()})
	s.mu.Unlock()
	s.saveHistory()

	s.publishAll(
		Event{Kind: "history", Data: s.histCopy()},
		Event{Kind: "busy", Text: "true"},
	)
	go func() {
		ctx, run := s.startRun()
		s.runLoop(ctx, run)
	}()
	return nil
}

func (s *Session) appendAssistant(text string) {
	s.appendAssistantFull(text, "")
}

func (s *Session) appendAssistantFull(text, reasoning string) {
	s.mu.Lock()
	s.appendHistoryLocked(Msg{Role: "assistant", Content: text, Reasoning: reasoning, Time: time.Now().Unix()})
	s.mu.Unlock()
	s.publishAll(
		Event{Kind: "reply", Text: text},
		Event{Kind: "history", Data: s.histCopy()},
	)
	s.saveHistory()
}

func (s *Session) finish() {
	s.mu.Lock()
	s.busy = false
	s.mu.Unlock()
	s.publish(Event{Kind: "busy", Text: "false"})
}
