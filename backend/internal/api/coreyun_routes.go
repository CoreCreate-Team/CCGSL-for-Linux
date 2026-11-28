package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

// CoreYun 通行证(身份基础层)的 HTTP 入口。
//
// 由 routes_features.go 的 featureRoutes() 显式登记(见那里的说明):api.go 是并行开发中的
// 公共文件,新路由不往里加。这一组 pattern(`/api/coreyun/*`)与 api.go 里既有的
// `/api/ai/*`、`/api/servers/*` 等都不相交,不会触发 ServeMux 的重复注册 panic。
//
// # 认证
//
// 门禁由 auth.Store.Gate 统一负责(main.go 把它包在最外层):本文件的**所有**路由天然要求
// 面板会话,未登录是 401 —— 不需要在这里写任何鉴权代码。写操作(POST)另需 CSRF 头
// `X-CCGSL-Client`(见 internal/auth 的 Gate),这是面板既有约定。
//
// ⚠ 这里保护的是"面板会话";本文件承载的是**CCGSL 通行证**(CoreYun 账号)的登录与凭据。
// 两者是两件事:面板用户在本机登录面板,再用通行证把本机绑到 CoreYun 账号上。
//
// # 响应约定
//
// 与面板其它接口一致:成功 writeJSON,失败 writeErr(HTTP 状态 + `{"error":"中文原因"}`)。
// 沿用"中文可读原因 + 409 表示状态冲突"的既有风格(如 ai_run_routes.go 的续跑冲突)。
//
// # 秘密纪律
//
// 本文件**只返回非秘密状态**:是否已登录、打码手机号、到期时间、配额数字、模型名、基址。
// token / virtualKey(虚拟密钥)/ 授权码 / PKCE verifier **绝不出现在任何响应里** ——
// 需要它们的是**同一进程内的**其它功能(云存档批次、AI 批次),它们通过
// coreyun.Service 的进程内访问器读取(见 coreyun.Service.Token / AiCredential)。
//
// # 与其它批次的分工
//
// 本文件**不含**云存档的上传/下载/清单接口,也不改 `/api/ai/*` 的任何行为:
//   - 云存档批次:自己新建文件 + 一行登记;
//   - AI 批次:`h.Coreyun()` 拿到同一个通行证服务实例,读 AiCredential()(含 virtualKey)
//     与 coreyun.AiLoginNeedOf / AiQuotaExhausted 三个判据。
func coreyunRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("POST /api/coreyun/login/start", h.coreyunLoginStart)
	mux.HandleFunc("GET /api/coreyun/login/status", h.coreyunLoginStatus)
	mux.HandleFunc("POST /api/coreyun/login/complete", h.coreyunLoginComplete)
	mux.HandleFunc("POST /api/coreyun/login/cancel", h.coreyunLoginCancel)
	mux.HandleFunc("POST /api/coreyun/logout", h.coreyunLogout)
	mux.HandleFunc("POST /api/coreyun/refresh", h.coreyunRefresh)
	mux.HandleFunc("POST /api/coreyun/ai/credential/refresh", h.coreyunAiCredentialRefresh)
	mux.HandleFunc("POST /api/coreyun/ai/credential/ensure", h.coreyunAiCredentialEnsure)
	mux.HandleFunc("GET /api/coreyun/status", h.coreyunStatus)
}

// ------------------------------------------------------------------
// 服务实例:每个数据目录一个(进程级)
// ------------------------------------------------------------------

var (
	coreyunMu  sync.Mutex
	coreyunSvc *coreyun.Service
	coreyunDir string
)

// Coreyun 返回本进程的通行证服务实例(懒创建,按数据目录缓存)。
//
// 供**同一进程内**的其它 api 文件复用(云存档/AI 批次):它们应当用这个实例,而不是
// 各自 coreyun.New() —— 登录会话是**内存**状态,只有同一个实例才看得见。
// (凭据本身落盘,任何实例都能读到;但"正在等浏览器回调"只在内存里。)
func (h *Handler) Coreyun() (*coreyun.Service, error) {
	if h.cfg == nil {
		return nil, errors.New("配置未就绪")
	}
	coreyunMu.Lock()
	defer coreyunMu.Unlock()
	if coreyunSvc != nil && coreyunDir == h.cfg.Dir {
		return coreyunSvc, nil
	}
	svc, err := coreyun.New(h.cfg)
	if err != nil {
		// 不缓存失败:数据目录可能稍后才可写,下次请求重试。
		return nil, err
	}
	coreyunSvc, coreyunDir = svc, h.cfg.Dir
	return svc, nil
}

// coreyunOrErr 是各 handler 的统一前置:服务不可用时给出 500 + 中文原因。
func (h *Handler) coreyunOrErr(w http.ResponseWriter) (*coreyun.Service, bool) {
	svc, err := h.Coreyun()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "通行证服务不可用:"+err.Error())
		return nil, false
	}
	return svc, true
}

// ------------------------------------------------------------------
// 登录:开始 / 状态 / 取消
// ------------------------------------------------------------------

// coreyunLoginStart 开始浏览器登录(PKCE + 本机回环回调)。
//
// **不阻塞**:立刻返回登录 URL 与"浏览器是否真的被打开"。
// browser_opened=false(无头服务器/没有 xdg-open)时,调用方应把 login_url 展示给用户
// 手工复制 —— 监听照旧继续等待,超时上限不变。
func (h *Handler) coreyunLoginStart(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	start, err := svc.BeginLogin()
	if err != nil {
		// 已有会话在跑是**状态冲突**(409),其余是不可用(500)。
		code := http.StatusInternalServerError
		if svc.LoginStatus().Phase == coreyun.PhaseWaiting {
			code = http.StatusConflict
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok":             true,
		"login_url":      start.LoginURL,
		"port":           start.Port,
		"browser_opened": start.BrowserOpened,
		"redirect_uri":   coreyun.BuildRedirectURI(start.Port),
		"timeout_sec":    svc.Status().LoginTimeoutSec,
		// 方案 C:一上来就可以选"粘贴地址"这条路(不必等回环超时);这三个字段是 additive 的,
		// 旧前端不认识就忽略。TTL 是**服务端授权码**的有效期镜像(见 coreyun.PasteCodeTTLSec)。
		"paste_enabled":      true,
		"paste_code_ttl_sec": coreyun.PasteCodeTTLSec,
	})
}

// coreyunLoginComplete 用「粘贴浏览器地址栏里的回调地址 / 授权码」完成登录(方案 C)。
//
// # 什么时候需要它
//
// 面板是 WEB 应用:运维的浏览器通常在**另一台**机器上,而登录链接里的 redirect_uri 是
// 写死的 `http://127.0.0.1:<本次临时端口>/callback`(服务端只认这个形状),所以登录成功后
// 浏览器会导航到**运维自己机器**的 127.0.0.1 —— 页面打不开,回调一个字节都到不了面板。
// 但地址栏里就有 code:把它(或整条地址)粘回来,面板用**自己记下的** redirect_uri 原文 +
// 内存里的 PKCE verifier 走同一条兑换即可完成登录。**服务端零改动。**
//
// # 请求体(两种形态;三个键都可选,但至少要能凑出 code 与 state)
//
//	{"url": "http://127.0.0.1:52180/callback?code=…&state=…"}   完整地址 / 地址的一部分 / query 串 / 只有 code
//	{"code": "…", "state": "…"}                                  两个值分别粘贴(显式字段优先于 url 里的值)
//
// # 响应
//
//	成功 200 {"ok":true,"phase":"success","logged_in":true,"login":{…}}
//	失败 400/409/502 {"ok":false,"error":"中文原因","outcome":"…","phase":"…","login":{…}}
//
// 失败时**仍然给出 login 视图**,前端据此决定"还能不能接着粘"(paste_available)还是
// "这次登录已经结束"(failed/paste_expired)。错误文案是后端固定模板 + 服务端原话,
// 前端原样显示即可(见 frontend/src/components/coreyun/passportLogin.ts)。
//
// # 秘密纪律
//
// 授权码/verifier/token **绝不**进日志、绝不进响应(响应里只有阶段、剩余秒数、错误原因)。
func (h *Handler) coreyunLoginComplete(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	var body struct {
		URL   string `json:"url"`
		Code  string `json:"code"`
		State string `json:"state"`
	}
	// 粘回来的东西大小有界:一条回调地址顶多几百字节,给 8 KiB 足够,顺便挡掉"拿面板当
	// 内存放大器"的玩法。
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, coreyunPasteBodyBytes))
	if err := dec.Decode(&body); err != nil {
		// 用反引号原样串:这句文案会**逐字**显示给用户,前端词典按整串翻译
		// (见 frontend/src/strings/pageDict.ts;那边的自测会直接从本文件抠出这句来对账)。
		writeErr(w, http.StatusBadRequest,
			`请求体不是合法 JSON:需要 {"url":"回调地址"} 或 {"code":"授权码","state":"state"}`)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), coreyunPasteTimeout)
	defer cancel()
	res := svc.CompleteLoginWithPaste(ctx, coreyun.PasteInput{
		Paste: body.URL, Code: body.Code, State: body.State,
	})
	// 尽力而为:请求体里的原文(含一次性授权码)用完立刻从本函数的作用域里抹掉。
	// (Go 的字符串不可变 ⇒ 只能丢引用;真正的"覆写"在 coreyun 侧对 verifier/state 的
	// []byte 上做,见 zeroSession。)
	body.URL, body.Code, body.State = "", "", ""
	out := map[string]any{
		"ok":        res.Outcome == coreyun.PasteSucceeded,
		"outcome":   string(res.Outcome),
		"phase":     res.View.Phase,
		"logged_in": svc.IsLoggedIn(),
		"login":     res.View,
	}
	if res.Error != "" {
		out["error"] = res.Error
	}
	if res.Outcome == coreyun.PasteSucceeded {
		writeJSON(w, out)
		return
	}
	// 失败也要把 login 视图带上(前端据此决定"还能不能再粘"),所以这里不用 writeErr
	// 那个只带 {"error":…} 的写法 —— 但**保留 error 键**,前端 readError 照旧取得到中文原因。
	writeJSONStatus(w, coreyunPasteStatus(res), out)
}

// coreyunPasteBodyBytes 是粘贴请求体的上限(一条回调地址顶多几百字节)。
const coreyunPasteBodyBytes = 8 << 10

// coreyunPasteTimeout 是"兑换一次"的网络预算(授权码 TTL ≤ 60s,超过这个时间再等也没意义)。
const coreyunPasteTimeout = 30 * time.Second

// coreyunPasteStatus 把粘贴结果映射成 HTTP 状态码:
//
//	400 输入不合规 / state 不匹配 / 兑换被服务端拒(会话还在,用户可以重粘)
//	409 没有会话 / 窗口到点 / 次数用尽 / 上一次还在兑换(状态冲突)
//	502 兑换请求根本没到服务端(网络失败 —— 码很可能还没被消耗)
func coreyunPasteStatus(res coreyun.PasteLoginResult) int {
	switch res.Outcome {
	case coreyun.PasteBadInput, coreyun.PasteStateMismatch:
		return http.StatusBadRequest
	case coreyun.PasteNoSession, coreyun.PasteWindowClosed, coreyun.PasteBusy:
		return http.StatusConflict
	case coreyun.PasteExchangeFailed:
		if res.UpstreamStatus == 0 {
			return http.StatusBadGateway
		}
		return http.StatusBadRequest
	default:
		return http.StatusConflict
	}
}

// coreyunLoginStatus 轮询登录状态(纯内存读取,不打网络)。
func (h *Handler) coreyunLoginStatus(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	view := svc.LoginStatus()
	writeJSON(w, map[string]any{
		"ok":        true,
		"login":     view,
		"phase":     view.Phase,
		"logged_in": svc.IsLoggedIn(),
	})
}

// coreyunLoginCancel 取消进行中的登录(等价桌面端 UI 的「取消登录」)。
func (h *Handler) coreyunLoginCancel(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	cancelled := svc.CancelLogin()
	writeJSON(w, map[string]any{"ok": true, "cancelled": cancelled})
}

// ------------------------------------------------------------------
// 登出 / 刷新
// ------------------------------------------------------------------

// coreyunLogout 登出通行证:**无条件**清本地凭据(通行证 + AI),服务端是否确认都不影响。
func (h *Handler) coreyunLogout(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	// 登出是用户点一下就要立刻见效的动作:服务端不可达时不陪它等满 30s。
	ctx, cancel := context.WithTimeout(r.Context(), coreyunLogoutTimeout)
	defer cancel()
	res := svc.Logout(ctx)
	out := map[string]any{"ok": true, "server_revoked": res.ServerRevoked}
	if res.Warning != "" {
		out["warning"] = res.Warning
	}
	writeJSON(w, out)
}

// coreyunLogoutTimeout 是登出时愿意等服务端确认的上限。
const coreyunLogoutTimeout = 10 * time.Second

// coreyunRefresh 主动刷新远端状态:滑动续期 + 配额(/me)+ AI 凭据。
//
// 任何一步失败都**不清凭据**(只有显式登出才清):令牌过期期间仍可用缓存。
func (h *Handler) coreyunRefresh(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), coreyunRefreshTimeout)
	defer cancel()
	res := svc.RefreshAll(ctx)
	out := map[string]any{
		"ok":              true,
		"token_refreshed": res.TokenRefreshed,
		"me_refreshed":    res.MeRefreshed,
		"ai_refreshed":    res.AiRefreshed,
	}
	if res.AIError != "" {
		out["ai_error"] = res.AIError
	}
	if res.ExpiresAtMS != 0 {
		out["expires_at_ms"] = res.ExpiresAtMS
	}
	writeJSON(w, out)
}

// coreyunRefreshTimeout 是主动刷新(续期 + /me + AI 凭据)的总预算。
const coreyunRefreshTimeout = 45 * time.Second

// coreyunAiCredentialRefresh 只刷 AI 凭据(桌面端 refreshAiCredentialNow 的等价入口)。
//
// 未登录 ⇒ 400(不发任何请求;这条路径是**账号**凭据那条)。失败时**不修改**已有缓存。
// ⚠ 免登录公共池凭据请走 ensure(见下);本路由保留原语义不动(旧前端仍能调)。
func (h *Handler) coreyunAiCredentialRefresh(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), coreyunRefreshTimeout)
	defer cancel()
	// 用户显式点了刷新 ⇒ 归还"自动取凭据那一次机会",让下一次发送也能重新尝试。
	coreyun.ResetOfficialCredentialBootstrap()
	acct, err := svc.FetchAiCredentialNow(ctx)
	if err != nil {
		code := http.StatusBadGateway
		if !svc.IsLoggedIn() {
			code = http.StatusBadRequest
		}
		writeErr(w, code, err.Error())
		return
	}
	// 只回非秘密字段(百分比/模型/基址):virtualKey 绝不出 HTTP。
	writeJSON(w, aiCredentialSummary(acct, false))
}

// coreyunAiCredentialEnsure 是"**尽力弄到一份能用的凭据**"(桌面
// ensureOfficialAiCredentialNow 的等价入口)。
//
// 请求体(可选):{"refresh_pool": true} —— 页面入口传 true(池子 Key 每天轮换,进页面要
// 保鲜),发送路径/首次使用传 false(已经有生效凭据 ⇒ **零请求**)。
//
// 与 refresh 的分工:
//   - refresh = "换掉**账号**凭据"(未登录 ⇒ 400,不发请求);
//   - ensure  = "手上这份还能用就别动;不能用就按 未登录→池子 / 已登录→账号→池子 的顺序
//     弄一份"。**未登录不再是一个错误**:免登录公共池凭据就绪时返回 ok:true。
//
// 失败时:502 + 中文原因(错误原因来自固定模板,不含服务端原文)。
func (h *Handler) coreyunAiCredentialEnsure(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	var body struct {
		RefreshPool bool `json:"refresh_pool"`
	}
	// 体是可选的(空体 = refresh_pool:false):解析失败不当错误,只当没传。
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
	ctx, cancel := context.WithTimeout(r.Context(), coreyunRefreshTimeout)
	defer cancel()
	// 用户显式点了这个入口(进页面 / 重试获取)⇒ 归还那次机会。
	coreyun.ResetOfficialCredentialBootstrap()
	acct, err := svc.EnsureOfficialAiCredentialNow(ctx, body.RefreshPool)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	// 非秘密字段:生效凭据的**模式**是前端选文案的唯一依据(账号/公共池两句不同)。
	writeJSON(w, aiCredentialSummary(acct, true))
}

// aiCredentialSummary 把一份 AI 凭据折成**只含非秘密字段**的响应体。
//
// ⚠ 绝不出现 virtualKey(秘密):这里逐字段列出来的做法就是"白名单",将来加字段必须
// 显式再加一行(而不是把结构体整个序列化出去)。
func aiCredentialSummary(a coreyun.AiCredential, withMode bool) map[string]any {
	out := map[string]any{
		"ok":                true,
		"base_url":          a.BaseURL,
		"model":             a.Model,
		"percent_remaining": coreyun.AiPercentRemainingFor(a),
		"exhausted":         coreyun.AiCredentialShowsExhausted(a),
		"state":             a.State,
		"pool":              a.Pool,
		"blocked":           coreyun.AiCredentialBlocked(a),
		"notice":            a.Notice,
		"notice_text":       coreyun.AiNoticeTextFor(a),
	}
	if withMode {
		out["anonymous"] = a.Anonymous
		out["day"] = a.Day
		out["mode"] = coreyun.AiCredentialModeName(a.Anonymous)
		out["anon_state"] = coreyun.AiAnonStateName(coreyun.AiAnonStateOf(a))
		out["blocks_new_chat"] = coreyun.AiCredentialBlocksNewChat(a)
	}
	return out
}

// ------------------------------------------------------------------
// 只读状态(前端轮询)
// ------------------------------------------------------------------

// coreyunStatus 返回**非秘密**的通行证状态:是否已登录、打码手机号、到期时间、
// 配额数字、模型名、基址、登录阶段。**纯本地读取,不打网络**,可以放心高频轮询。
func (h *Handler) coreyunStatus(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.coreyunOrErr(w)
	if !ok {
		return
	}
	writeJSON(w, svc.Status())
}
