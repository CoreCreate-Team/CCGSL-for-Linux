package coreyun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// Service 是「通行证」的门面:登录编排、令牌生命周期、AI 凭据、只读状态。
//
// 线程模型:所有公开方法都可以被并发调用(HTTP handler 并发);内部用一把互斥锁保护
// 会话与视图(临界区里**不做网络请求** —— 登录等待在自己的 goroutine 里)。
//
// 秘密的生命周期:verifier/state 只存在内存会话里(绝不写配置、绝不写盘、绝不进日志);
// 会话结束(成功/超时/取消/state 不匹配/缺 code)时立刻覆写清零(见 zeroSession)。
type Service struct {
	mu     sync.Mutex
	ep     Endpoints
	client *Client
	store  *Store
	now    func() time.Time

	// opener 可注入(测试用它模拟用户浏览器)。默认 OpenInSystemBrowser。
	opener BrowserOpener

	session *loginSession
	// settled 是**当前视图**所属的那个已收尾会话(nil = 当前视图不属于任何已收尾会话:
	// 还没登录过、新登录已接管、或已登出)。它只服务一件事:让"窗口到点先把会话收尾、
	// 而那次已经在飞的兑换随后才成功"这个结局能把已落定的终态纠正成 success
	// (见 finishSession),同时保证**被新一轮登录/登出取代**的老会话绝不回写视图。
	settled *loginSession
	view    LoginView
}

// loginSession 是一次登录的**内存**会话(B11:只在内存)。
type loginSession struct {
	// verifier/state 用 []byte 持有:Go 的字符串不可变、无法清零,
	// 而这两个值是本流程唯一的秘密(verifier 绝不进 URL)。
	verifier []byte
	state    []byte
	loopback *LoopbackServer
	loginURL string
	// redirectURI 是本次会话**生成时**那一条回调地址的原文
	// (loopback.RedirectURI() ⇒ http://127.0.0.1:<本次端口>/callback)。
	//
	// 为什么要在会话里存下来:两条完成路径(回环回调 / 粘贴)的兑换都**必须**用它,
	// 而不是"按端口重新拼一遍"、更不是用户粘贴里那条地址 —— 服务端对 redirect_uri 是
	// 逐字节比对(authorization.go:317-319),任何一次重新序列化都可能对不上。
	redirectURI string
	started     time.Time
	cancel      chan struct{}
	cancelOnce  sync.Once
	done        chan struct{}
	// finished 表示"收尾"已经生效过一次(三条并发来源:回环等待 goroutine、粘贴的 HTTP 请求、
	// 新的登录接管)。收尾 = 落终态视图 + 清零秘密 + 摘掉会话 + 关 done。
	// 由 s.mu 保护(不用 sync.Once:唯一例外——"窗口到点先收尾、随后那次在飞兑换才成功"——
	// 需要**有条件地**纠正已落定的终态,见 finishSession)。
	finished bool
	// view 是**本会话**的视图。放在会话里(而不是只放在 Service.view)是为了让"被新登录
	// 取代的老会话"没法用它的终态视图覆盖掉新会话的视图。
	view LoginView

	// ---- 方案 C(粘贴回调地址)----
	// pasteDeadline 是粘贴窗口的截止时刻;**零值 = 窗口还没打开**(即仍在回环等待期,
	// 此时也接受粘贴 —— 用户完全可以一上来就选粘贴这条更省事的路)。
	pasteDeadline time.Time
	// pasteAttempts 是已经发生的**兑换尝试**次数(每次粘贴只发一次兑换;上限见
	// maxPasteAttempts —— 每次登录最多一次**成功**兑换,失败后会话留活 ⇒ 重粘会再发一次
	// 请求,但那不可能换来第二张令牌)。
	pasteAttempts int
	// exchanging 是"**同一时刻只允许一次兑换在飞**"的闸门(回环回调路径与粘贴路径共用它)。
	// 两条路径可能同时到(用户在回调到达的同时也粘贴了),必须串行 —— 否则同一账号会被
	// 兑换两次、发出两张令牌。它在每次兑换结束时释放(失败后用新码重粘会重新占用),
	// 所以它**不是**"本会话只兑换一次"的保证:那条保证来自服务端的一次性码 + 一次性令牌
	// (见 paste.go 的 maxPasteAttempts)。
	exchanging bool
}

// Option 是 Service 的可选配置。
type Option func(*Service)

// WithEndpoints 覆盖端点(测试把两个域指向本地 mock 的最直接方式)。
func WithEndpoints(ep Endpoints) Option {
	return func(s *Service) {
		s.ep = ep
		s.client.SetEndpoints(ep)
	}
}

// WithOpener 覆盖"打开系统浏览器"的实现(测试用它模拟浏览器跳转)。
func WithOpener(fn BrowserOpener) Option {
	return func(s *Service) { s.opener = fn }
}

// WithStore 覆盖凭据仓库(测试用 t.TempDir())。
func WithStore(st *Store) Option {
	return func(s *Service) { s.store = st }
}

// WithClient 覆盖 HTTP 客户端(测试注入固定时钟等)。
func WithClient(c *Client) Option {
	return func(s *Service) {
		s.client = c
		s.ep = c.Endpoints()
	}
}

// WithClock 覆盖时钟(测试固定"现在")。
func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		s.now = fn
		s.client.now = fn
	}
}

// New 造一个 Service。cfg 可为 nil(纯环境变量/默认常量)。
func New(cfg *config.Config, opts ...Option) (*Service, error) {
	ep := Resolve(cfg)
	client := NewClient(ep)
	s := &Service{
		ep:     ep,
		client: client,
		now:    time.Now,
		opener: OpenInSystemBrowser,
		// 初始阶段是 idle(不是空串):前端据 phase 决定按钮形态。
		view: LoginView{Phase: PhaseIdle},
	}
	for _, o := range opts {
		o(s)
	}
	if s.store == nil {
		// 数据目录来自面板启动参数(见 internal/datadir;--data > 引导文件 > ./data)。
		dir := ""
		if cfg != nil {
			dir = cfg.Path(storeDirName)
		}
		if strings.TrimSpace(dir) == "" {
			return nil, errors.New("数据目录未就绪,无法确定凭据落盘位置")
		}
		st, err := NewStore(dir)
		if err != nil {
			return nil, err
		}
		s.store = st
	}
	return s, nil
}

// Endpoints 返回当前端点(只读快照;前端要展示基址与 clientId)。
func (s *Service) Endpoints() Endpoints { return s.ep }

// Client 返回底层 HTTP 客户端(云存档批次复用同一套超时/错误映射)。
func (s *Service) Client() *Client { return s.client }

// Store 返回凭据仓库。
func (s *Service) Store() *Store { return s.store }

// ---------------------------------------------------------------------------
// 供**进程内**其它功能(云存档批次 / AI 批次)读取凭据的访问器。
//
// ⚠ 这两个函数返回的是**秘密**:它们只允许在同一进程内被使用,绝不允许序列化进
// HTTP 响应或日志。api 层只暴露 Status()(非秘密子集)。
// ---------------------------------------------------------------------------

// Token 返回本机当前持有的通行证 token(未登录时为空串)。
//
// ⚠ 进程内使用;**不得**写进任何响应体/日志。
func (s *Service) Token() string {
	return s.store.LoadAccount().Token
}

// AiCredential 返回本机缓存的**生效**AI 凭据(账号优先,没有账号才用公共池)。
//
// ⚠ 进程内使用;VirtualKey 是秘密,**不得**写进任何响应体/日志。
// ⚠ 第二返回值为 false 表示"两份凭据文件都没有可用凭据"。**注意**:本函数返回的凭据
// 可能是**公共池**那一份(`Anonymous == true`)—— 调用方必须按模式分支(桌面
// loadEffectiveAiAccount 的 Go 形态)。
func (s *Service) AiCredential() (AiCredential, bool) {
	a := LoadEffectiveAiAccount(s.store)
	if strings.TrimSpace(a.VirtualKey) == "" {
		return AiCredential{}, false
	}
	return a.AiCredential, true
}

// LoadEffectiveAiAccount 是"**生效**凭据"的**唯一**仲裁口(纯函数:只读盘,不打网络)。
//
// 账号赢,池子兜底。为什么账号优先而不是"哪个新用哪个":需求原话
// 「登陆后是每天一个账户10元」—— 用户登录的**意图**就是要自己的额度;而池子那份是
// 免登录的兜底("这台机器还没登录也能把 AI 用起来")。反过来(池子优先)会让登录
// 变成一句空话。
//
// "两份同时在"只可能出现在"登录了但这一次账号凭据没取到"的窗口里(每一次成功的账号
// 凭据都会**清掉**池子文件,见 refreshAccountCredentialLocked),那时用池子把 AI 续上
// 比让用户对着"凭据没取到"发愣更符合需求 —— 界面会如实显示"你正在用公共额度"。
func LoadEffectiveAiAccount(st *Store) AiAccount {
	if st == nil {
		return AiAccount{}
	}
	if a := st.LoadAiAccount(); strings.TrimSpace(a.VirtualKey) != "" {
		return a
	}
	return st.LoadAnonAiAccount()
}

// AiAccountCredentialReady 报告账号那一份凭据在不在(纯本地判定,不打网络)。
func (s *Service) AiAccountCredentialReady() bool {
	return strings.TrimSpace(s.store.LoadAiAccount().VirtualKey) != ""
}

// AiAnonCredentialReady 报告公共池那一份凭据在不在(纯本地判定,不打网络)。
func (s *Service) AiAnonCredentialReady() bool {
	return strings.TrimSpace(s.store.LoadAnonAiAccount().VirtualKey) != ""
}

// AiCredentialPresence 读盘报告两个凭据文件各自的存在性(登录引导的输入之一)。
func (s *Service) AiCredentialPresence() AiCredentialPresence {
	return s.store.AiCredentialPresence()
}

// EffectiveAiCredential 返回生效凭据的**完整结构**(含模式位),供 AI 侧按模式分支。
func (s *Service) EffectiveAiCredential() (AiCredential, bool) {
	a := LoadEffectiveAiAccount(s.store)
	if strings.TrimSpace(a.VirtualKey) == "" {
		return AiCredential{}, false
	}
	return a.AiCredential, true
}

// IsLoggedIn 是本机是否持有可用通行证(纯本地判定,不打网络)。
func (s *Service) IsLoggedIn() bool {
	return s.store.LoadAccount().IsLoggedIn(s.now())
}

// ---------------------------------------------------------------------------
// 免登录公共池:进程级"最近一次拉取失败态"
//
// 为什么必须是**进程级**(而不是挂在 Service 上):面板每次请求都会新建一个 Service 实例
// 来读盘(见 ai/official.go 的 credentialSource),挂在实例上等于没有。既有先例:
// 429 冷却表也是进程级(aierrors.go 的 aiCredentialCooldowns,同一条理由)。
//
// 它回答的问题只有一个:凭据**拉不到**的时候,界面不能只剩"正在获取…"一句话 ——
// anon_disabled(入口没开)/ ai_unavailable(服务暂时不可用)/ rate_limited(太频繁)
// 必须说得出来(桌面 aiLastAnonFetchState 同形)。
// ---------------------------------------------------------------------------

var aiAnonFetchState = struct {
	mu sync.Mutex
	st AiAnonState
}{}

// AiLastAnonFetchState 返回最近一次公共池凭据拉取失败派生出的状态。
//
// NotAnonymous 是"没有失败态"的哨兵值(成功 / 还没试过 / 拉取之外的失败);
// 其余值见 aiAnonStateForCredentialErrorCode 的映射。
func AiLastAnonFetchState() AiAnonState {
	aiAnonFetchState.mu.Lock()
	defer aiAnonFetchState.mu.Unlock()
	return aiAnonFetchState.st
}

// ResetAiAnonFetchStateForTest 清空进程级匿名失败态。**仅供自测**
// (与 ResetAiCredentialCooldownForTest 同一理由:进程状态必须能在用例间隔离)。
func ResetAiAnonFetchStateForTest() {
	aiAnonFetchState.mu.Lock()
	aiAnonFetchState.st = AiAnonNotAnonymous
	aiAnonFetchState.mu.Unlock()
}

// SetAiAnonFetchStateForTest 直接置一个匿名失败态。**仅供自测**
// (生产路径只有 RefreshAnonAiCredentialNow 会写它,且写的是**从失败码派生**的值)。
func SetAiAnonFetchStateForTest(v AiAnonState) { setAiAnonFetchState(v) }

// setAiAnonFetchState 记下一次公共池失败态。
func setAiAnonFetchState(v AiAnonState) {
	aiAnonFetchState.mu.Lock()
	aiAnonFetchState.st = v
	aiAnonFetchState.mu.Unlock()
}

// ---------------------------------------------------------------------------
// "这段会话已经尽力取过一次凭据"的进程级标志
//
// 为什么需要它:未登录用户的第一次发送要**在发送路径上**自动取一份公共池凭据
// (桌面 CCGSLLocalAgent.cpp:527-556 的 first-use bootstrap),但发送路径会被 agent
// 循环反复经过(每一轮迭代都重新解析端点)⇒ 没有这个标志就会变成"每轮打一次账号服务"。
//
// 语义是"**每段面板进程会话最多自动尝试一次**":取失败时用户去登录 / 手动点「重试获取」
// 都能立刻改变结果(那些路径走的是显式刷新,不受本标志限制)。
// 进程级而不是挂在 Service 上:面板每次请求都新建 Service 来读盘(同 aiAnonFetchState)。
// ---------------------------------------------------------------------------

var aiCredentialBootstrap = struct {
	mu   sync.Mutex
	done bool
}{}

// MarkOfficialCredentialBootstrapAttempted 尝试占用"自动取凭据"这一次机会。
//
// 返回 true 表示**这次由你来做**(并且已经记账);false 表示本进程已经试过了,别再打服务端。
func MarkOfficialCredentialBootstrapAttempted() bool {
	aiCredentialBootstrap.mu.Lock()
	defer aiCredentialBootstrap.mu.Unlock()
	if aiCredentialBootstrap.done {
		return false
	}
	aiCredentialBootstrap.done = true
	return true
}

// ResetOfficialCredentialBootstrap 归还那次机会(**显式用户动作**专用:
// 登录成功、用户手动点「重试获取」/「刷新」)—— 那些动作之后应当立刻再试一次,
// 不受"启动时那次自动尝试"的限制。
func ResetOfficialCredentialBootstrap() {
	aiCredentialBootstrap.mu.Lock()
	aiCredentialBootstrap.done = false
	aiCredentialBootstrap.mu.Unlock()
}

// ResetOfficialCredentialBootstrapForTest 是上面那个的**测试别名**(语义相同)。
func ResetOfficialCredentialBootstrapForTest() { ResetOfficialCredentialBootstrap() }

// ---------------------------------------------------------------------------
// 登录视图(前端轮询)
// ---------------------------------------------------------------------------

// 登录阶段。
const (
	PhaseIdle      = "idle"
	PhaseWaiting   = "waiting"
	PhaseSuccess   = "success"
	PhaseFailed    = "failed"
	PhaseCancelled = "cancelled"
	PhaseTimeout   = "timeout"
	// PhasePasteAvailable:回环等待已经结束(**超时**),但**会话没有丢** —— PKCE verifier/
	// state 仍在内存里,用户可以把浏览器地址栏里的回调地址(或授权码)粘回来完成登录。
	// 它有自己的截止时间(Endpoints.PasteTimeout,默认 300s;配置夹取 30..1800s)。
	// ⇒ verifier/state 的内存驻留上界 = LoginTimeout + PasteTimeout(默认 480s;
	// 配置夹取的最坏组合 900+1800 = 2700s ≈ 45 分钟;会话一收尾立即清零,见 doc.go)。
	//
	// 这是方案 C 的核心:面板是 WEB 应用、运维浏览器在别的机器上时,回环回调**物理上**
	// 到不了面板(域名/端口/Host 三层都写死 127.0.0.1),超时是必然结局。旧行为在超时点
	// 就把会话连同 verifier 一起丢掉,用户连补救的机会都没有。
	PhasePasteAvailable = "paste_available"
	// PhasePasteExpired:粘贴窗口到点(一直没有收到可用的回调地址)⇒ 会话收尾、秘密清零。
	PhasePasteExpired = "paste_expired"
)

// LoginView 是一次登录的当前状态(**不含任何秘密**)。
type LoginView struct {
	Phase string `json:"phase"`
	Error string `json:"error,omitempty"`
	// LoginURL 只在等待期间给出:浏览器打不开时用户要手工复制它。
	// URL 里含 state 与 code_challenge(都是公开值),**不含 verifier**。
	//
	// 粘贴窗口里**继续给出**:用户可以拿同一条链接重新走一遍站点流程,换一个**新**的
	// 授权码再粘(旧的码已经单次使用掉了);等会话真正收尾才置空。
	LoginURL string `json:"login_url,omitempty"`
	// BrowserOpened=false ⇒ "无法打开系统浏览器,请手工复制上面的链接"。
	BrowserOpened bool  `json:"browser_opened"`
	StartedAtMS   int64 `json:"started_at_ms,omitempty"`
	FinishedAtMS  int64 `json:"finished_at_ms,omitempty"`
	// RejectedRequests 是被拒后**继续等待**的次数(形状/头/方法不对),仅诊断用。
	RejectedRequests int `json:"rejected_requests,omitempty"`

	// ---- 方案 C 附加字段(全部 additive;旧前端不认识就忽略)----
	//
	// PasteEnabled=true ⇒ 现在可以把回调地址/授权码粘进来完成登录
	// (等待期与粘贴窗口期都为 true;其余阶段为 false)。
	PasteEnabled bool `json:"paste_enabled"`
	// DeadlineAtMS 是**当前阶段**的截止时刻(墙钟毫秒):waiting ⇒ 回环等待上限;
	// paste_available ⇒ 粘贴窗口截止;其余阶段为 0。
	DeadlineAtMS int64 `json:"deadline_at_ms,omitempty"`
	// DeadlineRemainingSec 是距上面那个截止时刻还剩几秒(由服务端算好,前端不必自己推时钟)。
	DeadlineRemainingSec int `json:"deadline_remaining_sec,omitempty"`
	// PasteCodeTTLSec 是**服务端**一次性授权码有效期(秒)的镜像(60,
	// 见 authorization.go:36 AuthCodeTTL),供界面给出"授权码有效期很短(约 60 秒)"这句
	// 有据可依的提示 —— 粘贴窗口比它长得多,两者不能混为一谈。
	PasteCodeTTLSec int `json:"paste_code_ttl_sec,omitempty"`
	// PasteAttemptsLeft 是本会话还能粘贴兑换几次(用尽即收尾,防"拿别人的码反复试")。
	PasteAttemptsLeft int `json:"paste_attempts_left,omitempty"`
}

// LoginStart 是 BeginLogin 的返回值。
type LoginStart struct {
	LoginURL string `json:"login_url"`
	Port     int    `json:"port"`
	// BrowserOpened=false ⇒ 调用方应把 login_url 展示给用户手工复制。
	BrowserOpened bool `json:"browser_opened"`
}

// BeginLogin 生成 PKCE + 起回环监听 + 打开系统浏览器(**非阻塞**)。
//
// 失败时**不生成 verifier、不起监听**(与桌面端"未配置基址时一个字节都不发"同口径)。
//
// 与旧行为的一处差异(方案 C 的一部分):如果当前会话已经在"粘贴窗口"里,新的 BeginLogin
// **不再**回 409,而是显式**取代**它 —— 用户点「重新登录」时粘窗口往往是开着的
// (授权码过期了、地址抄错了),把他挡在门外只会让人以为面板坏了。回环等待期仍然回 409
// (一次只跑一条浏览器等待)。
func (s *Service) BeginLogin() (LoginStart, error) {
	s.mu.Lock()
	var superseded *loginSession
	if cur := s.session; cur != nil {
		if cur.pasteDeadline.IsZero() {
			s.mu.Unlock()
			return LoginStart{}, errors.New("已有浏览器登录正在进行中,请先等它结束或取消。")
		}
		superseded = cur
	}
	ep := s.ep
	if strings.TrimSpace(ep.Account) == "" {
		s.mu.Unlock()
		return LoginStart{}, errors.New("未配置服务端地址(Cloud.baseUrl 为空且未注入编译期地址)")
	}

	// ① PKCE verifier + state(只在内存;challenge 是公开值)。
	verifier, err := NewPKCEVerifier()
	if err != nil {
		s.mu.Unlock()
		return LoginStart{}, err
	}
	state, err := NewPKCEState()
	if err != nil {
		s.mu.Unlock()
		return LoginStart{}, err
	}
	challenge := PKCEChallengeOf(verifier)
	if !ValidPKCEVerifier(verifier) || !ValidPKCEChallenge(challenge) || !ValidPKCEState(state) {
		s.mu.Unlock()
		return LoginStart{}, errors.New("本机随机数不可用,无法生成 PKCE(拒绝降级为弱随机)")
	}

	// ② 起回环监听(只绑 127.0.0.1;端口系统分配;期望 state 在监听前就位)。
	lb, err := StartLoopback(ep.Account, state, LoopbackOptions{Logger: logf})
	if err != nil {
		s.mu.Unlock()
		return LoginStart{}, err
	}
	// ③ 拼登录 URL(恰好 4 个 query 键;**verifier 绝不进 URL**)。
	redirectURI := lb.RedirectURI()
	loginURL, err := BuildLoginURL(ep.Account, redirectURI, state, challenge)
	if err != nil {
		lb.Close()
		s.mu.Unlock()
		return LoginStart{}, err
	}

	sess := &loginSession{
		verifier:    []byte(verifier),
		state:       []byte(state),
		loopback:    lb,
		loginURL:    loginURL,
		redirectURI: redirectURI,
		started:     s.now(),
		cancel:      make(chan struct{}),
		done:        make(chan struct{}),
	}
	sess.view = LoginView{
		Phase:        PhaseWaiting,
		LoginURL:     loginURL,
		StartedAtMS:  sess.started.UnixMilli(),
		PasteEnabled: true,
	}
	s.session = sess
	// 新会话接管视图 ⇒ 上一份终态视图不再"属于"任何会话(否则老会话的迟到成功会回写它)。
	s.settled = nil
	s.view = sess.view
	s.mu.Unlock()

	// 取代粘贴窗口里的老会话:**先**装好新会话(上面),**再**收尾老的 ——
	// finishSession 只在 `s.session == 老会话` 时才写终态视图,所以这个顺序保证
	// 老会话的收尾不会覆盖掉新会话的视图。
	if superseded != nil {
		logf("coreyun: login superseded previous paste session")
		s.endSession(superseded, PhaseCancelled, "", 0)
	}

	// ④ 打开系统浏览器。**打不开不是致命错误**:监听继续等待,用户可手工复制 URL。
	//    日志**只记 ok=0/1**(URL 带 state/code_challenge,绝不落盘)。
	opened := false
	if s.opener != nil {
		if err := s.opener(loginURL); err == nil {
			opened = true
		} else {
			logf("coreyun: login browser open failed err=%v", err)
		}
	}
	logf("coreyun: login browser open ok=%d port=%d", boolToInt(opened), lb.Port())

	s.mu.Lock()
	if s.session == sess {
		sess.view.BrowserOpened = opened
		s.view = sess.view
	}
	s.mu.Unlock()

	// ⑤ 后台等待回调(阻塞最长 ep.LoginTimeout;不占 HTTP handler 的 goroutine)。
	go s.runLogin(sess)

	return LoginStart{LoginURL: loginURL, Port: lb.Port(), BrowserOpened: opened}, nil
}

// runLogin 是"等待回调 + 收尾"的唯一路径。**这条路径的兑换只发一次请求**(授权码一次性、
// TTL ≤ 60s);粘贴路径最多再试 maxPasteAttempts 次,但每次登录只可能**成功**一次
// (准确口径见 paste.go 的 maxPasteAttempts)。
//
// 三条出口:
//   - 合法回调到达 ⇒ 立刻兑换(唯一一次)并按结果收尾;
//   - 回环等待**超时** ⇒ 不丢会话,转入粘贴窗口(方案 C),在窗口里等粘贴/取消/到点;
//   - 其余结局(缺 code / state 不匹配 / 取消 / 监听故障)⇒ 与旧行为一致,立刻收尾清零。
func (s *Service) runLogin(sess *loginSession) {
	res := sess.loopback.Wait(context.Background(), s.ep.LoginTimeout, sess.cancel)
	switch res.Outcome {
	case LoopbackSuccess:
		s.exchangeAndSettle(sess, res)
	case LoopbackTimeout:
		if s.openPasteWindow(sess, res) {
			s.waitPasteWindow(sess)
		}
	default:
		s.settleOutcome(sess, res)
	}
}

// openPasteWindow 把一次超时的会话转入"可粘贴"状态。返回 false 表示会话已经不在
// (被取消/被新的登录取代/已被粘贴路径收尾)⇒ 调用方直接返回,不要动视图。
func (s *Service) openPasteWindow(sess *loginSession, res LoopbackResult) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != sess {
		return false
	}
	if !sess.pasteDeadline.IsZero() {
		return true // 已经在窗口里(理论上到不了;幂等处理)
	}
	sess.pasteDeadline = s.now().Add(s.ep.PasteTimeout)
	v := sess.view
	v.Phase = PhasePasteAvailable
	v.Error = "" // 超时不再是"错误":会话还活着,用户还能把码粘回来
	v.LoginURL = sess.loginURL
	v.RejectedRequests = res.RejectedRequests
	v.PasteEnabled = true
	sess.view = v
	s.view = v
	logf("coreyun: login paste window open sec=%d", int(s.ep.PasteTimeout/time.Second))
	return true
}

// waitPasteWindow 在粘贴窗口里等三种结局:到点 / 取消 / 会话已被粘贴路径收尾。
//
// 注意 `<-sess.done`:粘贴成功(或粘贴次数用尽)是由**HTTP 请求**那条 goroutine 收尾的,
// 它收尾时会关掉 done;这里必须跟着退出,**绝不能**再补一次"到点"收尾
// (收尾只生效一次,但语义上也不该让"到点"有机会出现)。
func (s *Service) waitPasteWindow(sess *loginSession) {
	timer := time.NewTimer(s.remainingPasteWindow(sess))
	defer timer.Stop()
	select {
	case <-timer.C:
		if s.expirePasteWindow(sess) {
			logf("coreyun: login done ok=0 paste-expired=1")
		}
	case <-sess.cancel:
		s.endSession(sess, PhaseCancelled, LoopbackOutcomeText(LoopbackCancelled), 0)
		logf("coreyun: login done ok=0 cancelled=1")
	case <-sess.done:
		// 已由粘贴路径收尾。
	}
}

// remainingPasteWindow 返回粘贴窗口还剩多久(<=0 ⇒ 已到点,给一个极小的正值让 Timer 立刻触发)。
func (s *Service) remainingPasteWindow(sess *loginSession) time.Duration {
	s.mu.Lock()
	deadline := sess.pasteDeadline
	s.mu.Unlock()
	d := deadline.Sub(s.now())
	if d <= 0 {
		return time.Millisecond
	}
	return d
}

// expirePasteWindow 处理"窗口到点"(等待 goroutine 到点、或粘贴请求在到点后才到达)。
// 返回是否由本次调用落了终态。
func (s *Service) expirePasteWindow(sess *loginSession) bool {
	s.mu.Lock()
	if s.session != sess {
		s.mu.Unlock()
		return false
	}
	expired := sess.pasteDeadline.IsZero() || !s.now().Before(sess.pasteDeadline)
	s.mu.Unlock()
	if expired {
		s.endSession(sess, PhasePasteExpired, ErrPasteWindowClosed.Error(), 0)
	}
	return expired
}

// settleOutcome 处理"没有被粘贴接管"的那几条终态(缺 code / state 不匹配 / 取消 / 监听故障)。
func (s *Service) settleOutcome(sess *loginSession, res LoopbackResult) {
	switch res.Outcome {
	case LoopbackNoCode, LoopbackStateMismatch:
		if res.Outcome == LoopbackStateMismatch {
			logf("coreyun: login done ok=0 state-mismatch=1")
		} else {
			logf("coreyun: login done ok=0 no-code=1")
		}
		s.endSession(sess, PhaseFailed, res.Error, res.RejectedRequests)
	case LoopbackCancelled:
		logf("coreyun: login done ok=0 cancelled=1")
		s.endSession(sess, PhaseCancelled, res.Error, res.RejectedRequests)
	case LoopbackTimeout:
		// 理论上到不了(超时在 runLogin 里已转成粘贴窗口);真到这儿按超时收尾,不清零就跑。
		logf("coreyun: login done ok=0 timeout=1")
		s.endSession(sess, PhaseTimeout, res.Error, res.RejectedRequests)
	default:
		errText := res.Error
		if errText == "" {
			errText = LoopbackOutcomeText(res.Outcome)
		}
		logf("coreyun: login done ok=0 socket=1")
		s.endSession(sess, PhaseFailed, errText, res.RejectedRequests)
	}
}

// exchangeAndSettle 是**回环回调**这条路径的兑换:用会话里记下的 redirect_uri 原文 +
// 内存 verifier 走这条路径的那一次兑换,然后收尾(无论成功失败)。
//
// ⚠ 兑换要用 verifier 的原文。Go 的字符串不可变,所以这里必然产生一个**短生命周期、
// 无法覆写**的字符串副本(桌面端用 SecureZeroMemory 抹 std::string,Go 抹不掉):
// 这是"尽力而为"口径的一部分(见包注释 B11)。该副本只进请求体,不进日志、不进盘。
func (s *Service) exchangeAndSettle(sess *loginSession, res LoopbackResult) {
	// 与粘贴路径**共用**"同一时刻只允许一次兑换在飞"的闸门:用户在回调到达的同一瞬间也可能
	// 粘了一条地址 —— 两条路径都去兑换就会给同一账号发两张令牌。这里让**先到者**独占。
	// verifier/redirect_uri 也必须在锁内取(会话可能正被另一条路径收尾清零)。
	s.mu.Lock()
	if s.session != sess || sess.exchanging {
		s.mu.Unlock()
		logf("coreyun: login loopback exchange skipped reason=exchange-already-claimed")
		return
	}
	sess.exchanging = true
	verifier := string(sess.verifier)
	redirectURI := sess.redirectURI
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.session == sess {
			sess.exchanging = false
		}
		s.mu.Unlock()
	}()

	auth := s.client.ExchangeAuthCode(context.Background(), res.Code, verifier,
		redirectURI, s.ep.ClientID)
	verifier = ""
	// 无论成功失败:本会话的 verifier/state 已经在收尾时清零;这里不再持有任何 code。
	res.Code = ""
	if !auth.OK {
		// F5:失败后**绝不自动重试**(服务端"先消耗再校验" ⇒ 码已作废);
		//     界面只留一个动作:再次点击「用浏览器登录」。
		logf("coreyun: login done ok=0 exchange=1 status=%d", auth.Status)
		s.endSession(sess, PhaseFailed, auth.Error, res.RejectedRequests)
		return
	}
	if msg := s.persistIssuedToken(context.Background(), auth); msg != "" {
		logf("coreyun: login done ok=0 persist=1")
		s.endSession(sess, PhaseFailed, msg, res.RejectedRequests)
		return
	}
	logf("coreyun: login done ok=1 new=%d", boolToInt(auth.IsNew))
	s.endSession(sess, PhaseSuccess, "", res.RejectedRequests)
}

// persistIssuedToken 把兑换到的令牌落盘,并顺手刷新 /me 与 AI 凭据。返回空串 = 成功;
// 非空是**面向用户**的中文原因。回环路径与粘贴路径共用它(两条路径的"登录成功"必须同形)。
func (s *Service) persistIssuedToken(ctx context.Context, auth AuthResult) string {
	acct := Account{
		Token:       auth.Token,
		UserID:      auth.UserID,
		ExpiresAtMS: auth.ExpiresAtMS,
		FetchedAtMS: s.now().UnixMilli(),
	}
	// /me 是**非秘密**的状态(打码手机号 + 配额);失败不影响登录成功。
	if me := s.client.FetchMe(ctx, auth.Token); me.OK {
		acct.PhoneMasked = me.PhoneMasked
		acct.Quota = &QuotaCache{
			QuotaBytes: me.QuotaBytes, UsedBytes: me.UsedBytes,
			TrashedBytes: me.TrashedBytes, BackupCount: me.BackupCount,
			FetchedAtMS: s.now().UnixMilli(),
		}
	}
	if err := s.store.SaveAccount(acct); err != nil {
		return "登录成功但凭据无法落盘:" + err.Error()
	}
	// 同一张 token 顺手换 AI 凭据(§5.4「一个 token 两用」)。
	// **失败只记日志,不影响登录成功**(桌面端 ui/BrowserLoginFlow.h 同口径)。
	//
	// ★ 登录是**显式用户动作** ⇒ 归还"自动取凭据那一次机会":刚登录的人应当立刻拿到
	// **账号**凭据,而不是被"启动时那次免登录尝试已经用掉了机会"挡住
	// (见 MarkOfficialCredentialBootstrapAttempted)。
	ResetOfficialCredentialBootstrap()
	if _, err := s.FetchAiCredentialNow(ctx); err != nil {
		logf("coreyun: login ai-credential skipped err=%v", err)
	}
	return ""
}

// setView 落一个**会话内**的视图(阶段还在进行中,例如"上次粘贴失败了,还能再粘")。
// 会话已不在时返回 false(终态由 finishSession 落定)。
func (s *Service) setView(sess *loginSession, view LoginView) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != sess {
		return false
	}
	sess.view = view
	s.view = view
	return true
}

// finishSession 是一次登录会话的收尾:清零秘密(verifier/state)+ 摘掉会话 +
// 落终态视图 + 关 done。幂等:三条并发来源(等待 goroutine / 粘贴请求 / 新的登录接管)
// 只会生效一次,**先到者胜**。
//
// 唯一例外(方案 C 的"窗口到点撞上在飞兑换"):窗口到点(或取消/监听结束)可能先把会话
// 按非成功阶段收尾,而那次**已经发出去**的兑换随后完成 —— 成功是既成事实(令牌已落盘、
// 用户确实登录了),终态必须跟上,否则 HTTP 响应会出现 ok:true / outcome=succeeded 与
// login.phase=paste_expired 并存的自相矛盾状态。
//
// 纠正的方向是**单向**的:
//   - 只有以 PhaseSuccess 收尾(即真的兑换成功并落盘)才能纠正已落定的非成功终态;
//     失败/到点/取消**永远**不能盖掉 success,也不能盖掉任何已落定的终态 ⇒
//     "失败的兑换被报告成成功"在结构上不可能;
//   - 只纠正**当前视图仍属于该会话**的那份终态(s.settled == sess):新一轮登录或登出
//     已经把视图换掉时绝不回写;"会话还在"才成立的字段(LoginURL / 剩余时间 / 可粘次数)
//     保持首次收尾时清掉的状态,完成时刻也保持首次收尾那个时刻(那是"会话关门"的时刻)。
//
// 只接收"阶段 + 文案"而不是一个现成的视图:终态视图必须在**锁内**从会话自己的视图派生
// (sess.view 是并发读写字段,锁外读它就是数据竞争)。
//
// ⚠ 调用者**不得**持有 s.mu。
func (s *Service) finishSession(sess *loginSession, phase, errText string, rejected int) {
	s.mu.Lock()
	if sess.finished {
		// 已落定的终态:只允许"真成功"向上纠正一次(见上面的单向规则)。
		// 纠正的是**已经发布的那份终态视图**(s.view;会话结束后 LoginStatus 直接读它)——
		// sess.view 还留着收尾前的样子(它是"会话还在"时的视图),不能被当成终态写回去。
		upgrade := phase == PhaseSuccess && s.settled == sess && s.view.Phase != PhaseSuccess
		if upgrade {
			s.view.Phase = PhaseSuccess
			s.view.Error = ""
			sess.view.Phase = PhaseSuccess
			sess.view.Error = ""
		}
		s.mu.Unlock()
		if upgrade {
			logf("coreyun: login terminal phase corrected to success (exchange finished after the session was closed)")
		}
		return
	}
	sess.finished = true
	v := sess.view // 继承开始时间/浏览器/被拒计数/已发生的提示
	v.Phase = phase
	v.Error = errText
	if rejected != 0 {
		v.RejectedRequests = rejected
	}
	// 会话结束 ⇒ 所有"会话还在"才成立的字段一律清掉。
	v.LoginURL = ""
	v.PasteEnabled = false
	v.DeadlineAtMS = 0
	v.DeadlineRemainingSec = 0
	v.PasteAttemptsLeft = 0
	v.FinishedAtMS = s.now().UnixMilli()
	zeroSession(sess)
	// 只有"当前会话就是它"时才接管终态视图:被新登录取代的老会话不许覆盖新会话。
	if s.session == sess {
		s.session = nil
		s.settled = sess
		s.view = v
	}
	s.mu.Unlock()
	close(sess.done)
}

// endSession = finishSession + 让**还在阻塞的**等待 goroutine 立刻醒过来(关掉回环监听 +
// 触发同一个 cancel 通道,Wait 会立刻返回 Cancelled 并被"只收尾一次"幂等吃掉)。
//
// 顺序不能颠倒:先唤醒的话,等待 goroutine 可能抢在终态之前把"已取消"写成结果 ——
// 兑换成功也会被显示成 cancelled。
func (s *Service) endSession(sess *loginSession, phase, errText string, rejected int) {
	s.finishSession(sess, phase, errText, rejected)
	sess.loopback.Close()
	sess.cancelOnce.Do(func() { close(sess.cancel) })
}

// zeroSession 覆写 verifier/state(B11;Go 无 SecureZeroMemory ⇒ **尽力而为**:
// 覆写切片内容 + 缩容为 0,避免后续再被读到。字符串副本(如兑换时临时转出的)
// 无法覆写,所以兑换路径**只允许**把 verifier 直接交给请求体序列化,不落任何副本)。
func zeroSession(sess *loginSession) {
	for i := range sess.verifier {
		sess.verifier[i] = 0
	}
	for i := range sess.state {
		sess.state[i] = 0
	}
	sess.verifier = sess.verifier[:0]
	sess.state = sess.state[:0]
	sess.loginURL = ""
	sess.redirectURI = ""
}

// LoginStatus 返回登录视图(**纯本地**,不打网络;可被前端高频轮询)。
//
// 会话还在时以**会话自己的视图**为准,并补上"当前阶段的截止时间/剩余秒数/还能粘几次"
// 这组由时间算出来的字段(所以前端每 1s 轮询即可,不必自己推时钟)。
func (s *Service) LoginStatus() LoginView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.view
	sess := s.session
	if sess == nil {
		return v
	}
	v = sess.view
	v.PasteCodeTTLSec = PasteCodeTTLSec
	v.PasteEnabled = true
	v.PasteAttemptsLeft = maxPasteAttempts - sess.pasteAttempts
	if v.PasteAttemptsLeft < 0 {
		v.PasteAttemptsLeft = 0
	}
	if sess.pasteDeadline.IsZero() {
		// 还在等浏览器回调:给的是**回环等待**的截止时间。
		v.Phase = PhaseWaiting
		v.LoginURL = sess.loginURL
		deadline := sess.started.Add(s.ep.LoginTimeout)
		v.DeadlineAtMS = deadline.UnixMilli()
		v.DeadlineRemainingSec = remainingSeconds(deadline.Sub(s.now()))
		return v
	}
	// 粘贴窗口:登录 URL **继续给出**(换一个新授权码要用它),截止时间是粘贴窗口的。
	v.Phase = PhasePasteAvailable
	v.LoginURL = sess.loginURL
	v.DeadlineAtMS = sess.pasteDeadline.UnixMilli()
	v.DeadlineRemainingSec = remainingSeconds(sess.pasteDeadline.Sub(s.now()))
	return v
}

// remainingSeconds 把"还剩多久"折成**不小于 0** 的整秒(前端要显示,不许显示负数)。
func remainingSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(d / time.Second)
}

// CancelLogin 取消进行中的登录(B10 之外的第二个取消源)。
// 返回是否真的有会话被取消。
func (s *Service) CancelLogin() bool {
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess == nil {
		return false
	}
	sess.cancelOnce.Do(func() { close(sess.cancel) })
	return true
}

// AwaitLoginDone 等到当前(或刚结束的)登录会话收尾,返回登录视图。
// 没有会话时立刻返回当前视图。**仅用于测试与内部编排**。
func (s *Service) AwaitLoginDone(ctx context.Context) LoginView {
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess == nil {
		return s.LoginStatus()
	}
	select {
	case <-sess.done:
	case <-ctx.Done():
	}
	return s.LoginStatus()
}

// ---------------------------------------------------------------------------
// 方案 C:粘贴回调地址 / 授权码完成登录
//
// 前提(已在调查报告里逐条核实):面板的 redirect_uri 写死 http://127.0.0.1:<本次端口>/callback,
// 云存档服务只认这个**形状**(authorization.go:165-206),所以"浏览器在另一台机器"的形态下
// 回调物理上到不了面板 —— 但地址栏里就有 code,而兑换只要求客户端把**同一个 redirect_uri 串**
// 与内存里的 PKCE verifier 发回去。于是面板侧就能在**服务端零改动**的前提下完成登录。
// ---------------------------------------------------------------------------

// PasteOutcome 是一次"粘贴完成登录"尝试的**机器可判定**分类(api 层据此选 HTTP 状态码,
// 前端据此决定还让不让再粘)。取值本身不是秘密,可以进响应体与日志。
type PasteOutcome string

const (
	// PasteSucceeded 兑换成功并且凭据已落盘。
	PasteSucceeded PasteOutcome = "succeeded"
	// PasteBadInput 粘贴内容本身不合规(没 code / 没 state / host 或 path 不对 / 码形状不可信)。
	// **没有发任何网络请求**,会话不受影响,用户可以重粘。
	PasteBadInput PasteOutcome = "bad_input"
	// PasteStateMismatch 形状与 code 都对,但 state 与本次登录不符(常数时间比对)。
	// 同样**没有发兑换请求**(绝不让攻击者拿别人的 code 打兑换);会话留活,用户可以重粘。
	PasteStateMismatch PasteOutcome = "state_mismatch"
	// PasteNoSession 没有可粘贴的会话(还没登录 / 已结束 / 已被取消)。
	PasteNoSession PasteOutcome = "no_session"
	// PasteWindowClosed 粘贴窗口已到点,或粘贴次数用尽 ⇒ 会话已收尾。
	PasteWindowClosed PasteOutcome = "window_closed"
	// PasteExchangeFailed 兑换被服务端拒绝(或网络失败)。授权码**已经作废**
	// (服务端先消耗再校验),但会话留活:用户可以拿**同一条登录链接**重新走一遍站点流程,
	// 换一个新的码再粘(同一个 redirect_uri / state / challenge,所以新的码仍然匹配本次会话)。
	// UpstreamStatus == 0 表示请求没到服务端(码很可能还没被消耗)。
	PasteExchangeFailed PasteOutcome = "exchange_failed"
	// PasteBusy 上一次粘贴还在兑换中(并发粘贴必须串行:码是一次性的)。
	PasteBusy PasteOutcome = "busy"
)

// PasteLoginResult 是一次粘贴尝试的结果。
type PasteLoginResult struct {
	Outcome PasteOutcome
	// Error 是**面向用户**的中文原因(成功时为空);全部来自固定模板,可以原样回给前端与日志的分类。
	Error string
	// UpstreamStatus 是兑换请求的上游 HTTP 状态码(0 = 请求根本没到服务端)。
	UpstreamStatus int
	// View 是本次尝试之后的登录视图(成功 ⇒ success;失败但还能再粘 ⇒ paste_available)。
	View LoginView
}

// CompleteLoginWithPaste 用"粘贴回调地址 / 授权码"这条路径完成当前登录。
//
// 检查顺序(任何一步不过都**不发兑换**,顺序本身就是设计要求):
//  1. 解析 + 本地形状校验(纯函数 ParsePastedCallback:没 code / 没 state / host 不是回环 /
//     path 不是 /callback / 码形状不可信 ⇒ 立刻拒,连一次网络请求都不发);
//  2. 会话存在且在窗口内(没有会话 ⇒ PasteNoSession;窗口到点/次数用尽 ⇒ PasteWindowClosed);
//  3. state **常数时间**比对(不匹配 ⇒ PasteStateMismatch,**不发兑换**);
//  4. 每次粘贴只发一次兑换(**绝不自动重试**);一次登录最多一次**成功**兑换 ——
//     失败时服务端"先消耗再校验"已经作废那个码 ⇒ 重粘只会再发一次请求,不可能换来
//     第二张令牌(准确口径见 paste.go 的 maxPasteAttempts);
//  5. 无论成败:code 立即丢弃,verifier 在会话收尾时清零(zeroSession)。
//
// 与回环路径的差异:**只有**"本地拒绝"与"兑换失败"不终结会话(用户可以再粘一次,或用同一个
// 登录链接换一个新码)。窗口到点、取消、次数用尽才收尾。
func (s *Service) CompleteLoginWithPaste(ctx context.Context, in PasteInput) PasteLoginResult {
	// ① 纯解析(不发任何请求)。本地拒绝也记进会话视图:用户刷新页面/重开面板时,
	//    仍然能看到"上次为什么没成"(而不是一个没有任何线索的输入框)。
	pc, err := ParsePastedCallback(in)
	if err != nil {
		logf("coreyun: login paste rejected reason=%s", pasteLogReason(err))
		return PasteLoginResult{Outcome: PasteBadInput, Error: err.Error(),
			View: s.notePasteFailureLatest(err.Error())}
	}

	// ② 取会话 + 窗口/次数/并发闸门(全部在一个临界区里判定,避免"判定过了但状态变了")。
	s.mu.Lock()
	sess := s.session
	if sess == nil {
		s.mu.Unlock()
		logf("coreyun: login paste rejected reason=no-session")
		return PasteLoginResult{Outcome: PasteNoSession, Error: ErrPasteNoSession.Error(), View: s.LoginStatus()}
	}
	if sess.exchanging {
		s.mu.Unlock()
		return PasteLoginResult{Outcome: PasteBusy, Error: ErrPasteBusy.Error(), View: s.LoginStatus()}
	}
	if !sess.pasteDeadline.IsZero() && !s.now().Before(sess.pasteDeadline) {
		s.mu.Unlock()
		s.expirePasteWindow(sess)
		logf("coreyun: login paste rejected reason=window-closed")
		return PasteLoginResult{Outcome: PasteWindowClosed, Error: ErrPasteWindowClosed.Error(), View: s.LoginStatus()}
	}
	if sess.pasteAttempts >= maxPasteAttempts {
		s.mu.Unlock()
		s.endSession(sess, PhaseFailed, ErrPasteTooManyAttempts.Error(), 0)
		logf("coreyun: login paste rejected reason=attempts-exhausted")
		return PasteLoginResult{Outcome: PasteWindowClosed, Error: ErrPasteTooManyAttempts.Error(), View: s.LoginStatus()}
	}
	// ③ state 常数时间比对(拿的是会话里 []byte 的引用;比对本身不做 string 拷贝)。
	if stateErr := VerifyPastedState(pc.State, sess.state); stateErr != nil {
		s.mu.Unlock()
		logf("coreyun: login paste rejected reason=%s", pasteLogReason(stateErr))
		return PasteLoginResult{Outcome: PasteStateMismatch, Error: stateErr.Error(),
			View: s.notePasteFailureLatest(stateErr.Error())}
	}
	// ④ 占位(与回环路径共用同一把闸门)+ 记一次尝试 + 取出兑换所需的两样东西
	//    (redirect_uri **原文**与 verifier 原文)。
	sess.exchanging = true
	sess.pasteAttempts++
	verifier := string(sess.verifier)
	redirectURI := sess.redirectURI
	s.mu.Unlock()

	// 占位必须在任何出口释放(包括 panic)。
	defer func() {
		s.mu.Lock()
		if s.session == sess {
			sess.exchanging = false
		}
		s.mu.Unlock()
	}()

	// ⑤ 兑换:**唯一一次**。code 用完立刻丢掉(本函数不再持有它)。
	auth := s.client.ExchangeAuthCode(ctx, pc.Code, verifier, redirectURI, s.ep.ClientID)
	verifier = ""
	pc.Code = ""
	if !auth.OK {
		logf("coreyun: login paste exchange ok=0 status=%d", auth.Status)
		// 会话**留活**:码已被服务端消耗(或请求没到),用户可以用同一个登录链接取一个新码再粘。
		// 视图里带上服务端/客户端映射后的原话,让用户看到真实原因(不谎报成功,也不谎报超时)。
		s.notePasteFailure(sess, auth.Error)
		return PasteLoginResult{
			Outcome: PasteExchangeFailed, Error: auth.Error, UpstreamStatus: auth.Status,
			View: s.LoginStatus(),
		}
	}
	if msg := s.persistIssuedToken(ctx, auth); msg != "" {
		logf("coreyun: login paste done ok=0 persist=1")
		s.endSession(sess, PhaseFailed, msg, 0)
		return PasteLoginResult{Outcome: PasteExchangeFailed, Error: msg, UpstreamStatus: auth.Status, View: s.LoginStatus()}
	}
	logf("coreyun: login paste done ok=1 new=%d", boolToInt(auth.IsNew))
	s.endSession(sess, PhaseSuccess, "", 0)
	return PasteLoginResult{Outcome: PasteSucceeded, View: s.LoginStatus()}
}

// notePasteFailureLatest 与 notePasteFailure 同义,只是自己取当前会话(供"本地拒绝"那些
// 出口用:它们已经把 s.mu 放掉了)。返回写后的登录视图。
func (s *Service) notePasteFailureLatest(errText string) LoginView {
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess == nil {
		return s.LoginStatus()
	}
	s.notePasteFailure(sess, errText)
	return s.LoginStatus()
}

// notePasteFailure 把一次失败(本地拒绝或兑换失败)的原因写进**仍然活着**的会话视图
// (阶段不变:还能再粘),返回是否写进去了(会话已收尾 ⇒ false,终态由 finishSession 落定,不许覆盖)。
func (s *Service) notePasteFailure(sess *loginSession, errText string) bool {
	s.mu.Lock()
	live := s.session == sess
	v := sess.view
	s.mu.Unlock()
	if !live {
		return false
	}
	v.Error = errText
	return s.setView(sess, v)
}

// ---------------------------------------------------------------------------
// 令牌生命周期
// ---------------------------------------------------------------------------

// LogoutResult 是登出结果。
type LogoutResult struct {
	// ServerRevoked=服务端是否确认吊销(网络失败时为 false,**但本地已登出**)。
	ServerRevoked bool `json:"server_revoked"`
	// Warning 给出"服务端没确认"这类提示(非空时前端应展示)。
	Warning string `json:"warning,omitempty"`
}

// Logout 登出:**无条件**清本地**账号**凭据(无论服务端是否应答)。
//
// 桌面端口径(core/CCGSLAuthClient.cpp:665-700):用户的意图就是退出,本地留着的
// token 反而是风险 ⇒ `logout()` 无条件 `clearAccount()` + `clearAiAccount()`。
// 账号 AI 凭据必须**同一规则**(它是这张令牌换来的每用户虚拟 Key;留着它等于换个人登录
// 还能用上一个人的额度)。
//
// ★ **公共池凭据例外,它**故意**活过登出**(桌面 CCGSLAuthClient.cpp 在
// 531fcb4..5c7dbd9 区间内 0 行改动,只清账号文件;CHANGELOG 明确写"登出不会连带删掉它"):
// 它是"这台机器免登录也能用 AI"的凭据,不属于任何账号 —— 把它一起删掉,等于**登出**
// 这个动作顺手毁掉一个与账号无关的功能(用户下次还得再等一次网络取池子 Key)。
// 安全上这样是自洽的:池子凭据是**公共**份额(多人共享、每天 ¥10、并发 2),
// 不含任何个人信息;账号凭据才是"换用户必须换 Key"的那一份,它照旧被清掉。
func (s *Service) Logout(ctx context.Context) LogoutResult {
	acct := s.store.LoadAccount()
	out := LogoutResult{}
	if strings.TrimSpace(acct.Token) != "" {
		ok, err := s.client.Logout(ctx, acct.Token)
		out.ServerRevoked = ok
		if !ok {
			out.Warning = "服务端未确认登出(网络不可达或已失效),本地凭据已清除。"
			if err != nil {
				logf("coreyun: logout not confirmed by server")
			}
		}
	}
	// 本地清理:**账号**两份都清(幂等);公共池那一份保留(见上面的理由)。
	if err := s.store.ClearAccount(); err != nil {
		logf("coreyun: logout clear account failed err=%v", err)
	}
	if err := s.store.ClearAiAccount(); err != nil {
		logf("coreyun: logout clear ai credential failed err=%v", err)
	}
	// 池子凭据还在 ⇒ 失败态要跟着清掉,否则界面会拿"登出前那一次匿名失败"说事
	// (那时生效的凭据模式已经换人了)。
	setAiAnonFetchState(AiAnonNotAnonymous)
	s.CancelLogin()
	s.mu.Lock()
	// 登出把视图交还给 idle:已收尾会话的终态从此不再"属于"任何会话,迟到的成功也不许回写
	// (否则用户已经登出,状态面却会翻回 success)。
	s.settled = nil
	s.view = LoginView{Phase: PhaseIdle}
	s.mu.Unlock()
	logf("coreyun: logout done server-revoked=%d", boolToInt(out.ServerRevoked))
	return out
}

// RefreshResult 是"刷新一次远端状态"的结果(续期 + 配额 + AI 凭据)。
type RefreshResult struct {
	// TokenRefreshed=服务端确认续期(滑动 30 天;返回**同一张** token)。
	TokenRefreshed bool `json:"token_refreshed"`
	// ExpiresAtMS 是续期后的到期时间(0 = 未知)。
	ExpiresAtMS int64 `json:"expires_at_ms"`
	// MeRefreshed=配额/打码手机号已更新。
	MeRefreshed bool `json:"me_refreshed"`
	// AiRefreshed=AI 凭据已更新。
	AiRefreshed bool `json:"ai_refreshed"`
	// AIError 是 AI 凭据失败的原因(**不含秘密**)。
	AIError string `json:"ai_error,omitempty"`
}

// RefreshToken 续期(POST /api/v1/auth/refresh)。返回可读错误(未登录/网络/服务端)。
//
// ⚠ 续期是**账号**操作(要那张通行证 token)—— 这里的"需要登录"不是"AI 需要登录":
// 免登录公共池凭据由 EnsureOfficialAiCredentialNow 负责,与本函数无关。
func (s *Service) RefreshToken(ctx context.Context) (AuthResult, error) {
	acct := s.store.LoadAccount()
	if strings.TrimSpace(acct.Token) == "" {
		return AuthResult{}, errors.New("续期使用 CCGSL 通行证账号凭据,需先登录通行证")
	}
	r := s.client.RefreshToken(ctx, acct.Token)
	if !r.OK {
		return r, errors.New(r.Error)
	}
	// 契约:refresh **返回同一个 token**(无换发竞态);这里如实写回服务端给的 token
	// (它可能因为契约变化而不同,所以不假设相等)。
	expectedToken := acct.Token
	acct.Token = r.Token
	acct.ExpiresAtMS = r.ExpiresAtMS
	if r.UserID != "" {
		acct.UserID = r.UserID
	}
	acct.FetchedAtMS = s.now().UnixMilli()
	if err := s.store.saveAccountIfCurrent(expectedToken, acct); err != nil {
		if errors.Is(err, errAccountChanged) {
			return r, err
		}
		return r, fmt.Errorf("续期成功但凭据无法落盘:%w", err)
	}
	return r, nil
}

// RefreshAll 一次做完:续期 + /me + AI 凭据。**任何一步失败都不清凭据**
// (只有显式登出才清;令牌过期期间仍可用缓存,服务端 401 时再由调用方报"登录已失效")。
func (s *Service) RefreshAll(ctx context.Context) RefreshResult {
	var out RefreshResult
	r, err := s.RefreshToken(ctx)
	if err == nil {
		out.TokenRefreshed = true
		out.ExpiresAtMS = r.ExpiresAtMS
	}
	acct := s.store.LoadAccount()
	if strings.TrimSpace(acct.Token) == "" {
		return out
	}
	if me := s.client.FetchMe(ctx, acct.Token); me.OK {
		acct.PhoneMasked = me.PhoneMasked
		if acct.UserID == "" {
			acct.UserID = me.UserID
		}
		acct.Quota = &QuotaCache{
			QuotaBytes: me.QuotaBytes, UsedBytes: me.UsedBytes,
			TrashedBytes: me.TrashedBytes, BackupCount: me.BackupCount,
			FetchedAtMS: s.now().UnixMilli(),
		}
		if err := s.store.saveAccountIfCurrent(acct.Token, acct); err == nil {
			out.MeRefreshed = true
		}
	}
	if _, err := s.FetchAiCredentialNow(ctx); err != nil {
		out.AIError = err.Error()
	} else {
		out.AiRefreshed = true
	}
	return out
}

// ---------------------------------------------------------------------------
// AI 凭据(B2 §5.6)
// ---------------------------------------------------------------------------

// FetchAiCredentialNow 是桌面端 refreshAccountCredentialLocked() 的等价实现:
// 已登录通行证则**同步**拉取**账号**凭据并落盘;未登录 ⇒ **不发任何请求**、直接返回错误。
//
// 返回错误时**不修改**已有缓存(令牌过期期间仍可用缓存)。
//
// ⚠ **不做**账号→池子的兜底:本函数是"账号这条路"本身(它被 FetchAiCredential 调用后
// 由调用方决定要不要退)。要"尽力弄到一份能用的凭据"请用 EnsureOfficialAiCredentialNow。
func (s *Service) FetchAiCredentialNow(ctx context.Context) (AiCredential, error) {
	acct := s.store.LoadAccount()
	if strings.TrimSpace(acct.Token) == "" {
		// ⚠ 只是**这条账号入口**需要登录:未登录也可以使用免登录公共体验额度
		// (走 EnsureOfficialAiCredentialNow / /api/coreyun/ai/credential/ensure)。
		return AiCredential{}, errors.New(
			"刷新账号凭据需先登录 CCGSL 通行证;未登录也可以使用官方 AI 服务的免登录公共体验额度")
	}
	a, err := s.fetchAccountCredential(ctx, acct.Token)
	if err != nil {
		return AiCredential{}, err
	}
	return a.AiCredential, nil
}

// fetchAccountCredential 拉一次**账号**凭据并落盘(含"成功即作废池子凭据")。
//
// 这里是"账号凭据到手 ⇒ 公共池凭据作废"的**唯一**落点(桌面 refreshAccountCredentialLocked):
// 不清的话,登出/取不到账号凭据时客户端会"悄悄"继续用池子 Key,而界面显示的是登录态 ——
// 那会让「登录后即可不受限制」变成一句界面上的谎话。
func (s *Service) fetchAccountCredential(ctx context.Context, token string) (AiAccount, error) {
	a, err := s.client.FetchAiCredential(ctx, token)
	if err != nil {
		// 只记状态码这一类的粗信息;err 文案本身来自固定模板,不含凭据。
		logf("coreyun: ai credential fetch failed")
		return AiAccount{}, err
	}
	a.AiCredential = aiPercentNormalized(a.AiCredential)
	if err := s.store.saveAccountAIIfCurrent(token, a); err != nil {
		if errors.Is(err, errAccountChanged) {
			return AiAccount{}, err
		}
		return AiAccount{}, fmt.Errorf("AI 凭据已下发但无法落盘:%w", err)
	}
	setAiAnonFetchState(AiAnonNotAnonymous) // 这一轮不再有匿名失败态
	s.logAiCredentialOK("account", a.AiCredential)
	return a, nil
}

// RefreshAnonAiCredentialNow 拉一次**免登录公共池**凭据并落盘(桌面 refreshAnonAiCredentialNow)。
//
// 失败时把状态记在**进程内**(见 AiLastAnonFetchState):免登录凭据拉不到时本机没有任何
// 凭据可看,界面就只剩"正在获取…"一句话 —— 而 anon_disabled(入口没开)这种状态必须
// 说出来,否则用户会一直等一个永远不会来的凭据。
func (s *Service) RefreshAnonAiCredentialNow(ctx context.Context) (AiCredential, error) {
	a, err := s.client.FetchAnonAiCredential(ctx)
	if err != nil {
		// 机器码优先判定;HTTP 0(没拿到响应)⇒ NotAnonymous(网络不通,别假装知道
		// 服务端那侧的状态)。
		setAiAnonFetchState(aiAnonStateForCredentialErrorCode(aiErrorCodeOf(err), aiErrorStatusOf(err)))
		logf("coreyun: anon ai credential fetch failed state=%s", logSafeAnonState(AiLastAnonFetchState()))
		return AiCredential{}, err
	}
	if a, err = s.persistAiAccount(a); err != nil {
		setAiAnonFetchState(AiAnonUnavailable)
		return AiCredential{}, err
	}
	setAiAnonFetchState(AiAnonNotAnonymous) // 成功 ⇒ 清掉失败态
	s.logAiCredentialOK("anon", a.AiCredential)
	return a.AiCredential, nil
}

// persistAiAccount 把一份 AI 凭据(账号或池子)按**它自己的模式**落盘,并返回**落盘后**
// 的那一份(调用方拿到的必须与盘上一致 —— 尤其百分比已经折回契约域)。
//
// 写哪个文件由载荷的 `Anonymous` 决定,而那个位在 FetchAiCredential / FetchAnonAiCredential
// 里已经**由请求路径定死**(不信服务端下发的 anonymous)—— 所以这里不会把池子 Key 写进
// 账号文件(或反过来);即使写错,读侧还会用文件里的标记再拦一次(store.go 的
// loadAiAccountFile)。
func (s *Service) persistAiAccount(a AiAccount) (AiAccount, error) {
	// 越域百分比在**入口**折回域内(见 aipolicy.go 的 aiPercentNormalized):此后落盘缓存、
	// 状态面(Status)、provider 载荷与 api 层"刷新凭据"那条直接读 acct.PercentRemaining 的
	// 路由都只可能看到 [0,100] 内的值 —— 服务端权威口径只在契约域内成立(复核 item 3)。
	//
	// ⚠ 折回的结果必须**同时**回到返回值:api 层"刷新凭据"那条路由读的就是返回值,
	// 只折盘上那一份会让那条路由原样透出越域值(2026-09-24 复核 item 3 的原始形态)。
	a.AiCredential = aiPercentNormalized(a.AiCredential)
	if a.Anonymous {
		if err := s.store.SaveAnonAiAccount(a); err != nil {
			return AiAccount{}, fmt.Errorf("免登录凭据已下发但无法落盘:%w", err)
		}
		return a, nil
	}
	if err := s.store.SaveAiAccount(a); err != nil {
		return AiAccount{}, fmt.Errorf("AI 凭据已下发但无法落盘:%w", err)
	}
	return a, nil
}

// logAiCredentialOK 记一行"成功"(口径与修复前逐字一致 + 新增 anon/day 两列)。
//
// 日志只写"成功 + 剩余百分比 + 服务端状态码 + baseUrl 是否下发 + 模式 + 哪一天",
// **不写凭据、不写长度、不写前缀**(state/pool/blocked 都是非秘密状态码,排障必需;
// day 是服务端算的日期,同样非秘密)。day 走过 logSafeDay 白名单:服务端下发的任意字符串
// 绝不原样进日志。
func (s *Service) logAiCredentialOK(mode string, a AiCredential) {
	logf("coreyun: ai credential ok mode=%s userId-set=%d percentRemaining=%d baseUrl-set=%d state=%s pool=%s blocked=%d day=%s",
		mode, boolToInt(a.UserID != ""), a.PercentRemaining, boolToInt(a.BaseURL != ""),
		logSafeState(a.State), logSafePool(a.Pool), boolToInt(a.Blocked), logSafeDay(a.Day))
}

// EnsureOfficialAiCredentialNow 是桌面端 ensureOfficialAiCredentialNow 的等价实现:
// "**尽力**弄到一份能用的凭据"。
//
//	① 已经有生效凭据 ⇒ **一个字节都不发**(这条路径不是"每次都刷新";做成无条件刷新会让
//	   每次进页面都打一次服务端)。例外:`refreshAnonymousAlways && 生效的是池子凭据`
//	   ⇒ 重取池子凭据(池子 Key **每天轮换**,昨天那份今天必然 402;额度条拿昨天的余额
//	   渲染会说出一句没有证据的话)。
//	② 没生效凭据 + 已登录 ⇒ 先拉**账号**凭据;这一次没取到 ⇒ 退回公共池把 AI 续上
//	   (登录**不是**必须成功的门;界面会如实显示"你正在用公共额度 + 重试获取")。
//	③ 没生效凭据 + 未登录 ⇒ 拉公共池凭据。这就是「不登录也能用 AI」的落地点。
//
// `refreshAnonymousAlways` 与桌面端同名参数同义(页面入口传 true;发送路径传 false)。
func (s *Service) EnsureOfficialAiCredentialNow(ctx context.Context, refreshAnonymousAlways bool) (AiCredential, error) {
	eff := LoadEffectiveAiAccount(s.store)
	if strings.TrimSpace(eff.VirtualKey) != "" {
		if refreshAnonymousAlways && eff.Anonymous {
			return s.RefreshAnonAiCredentialNow(ctx) // 换掉那把每天轮换的池子 Key
		}
		return eff.AiCredential, nil // ★ 零请求
	}
	setAiAnonFetchState(AiAnonNotAnonymous) // 新的一次"尽力":别把上一轮的失败态当成这一轮的
	if s.IsLoggedIn() {
		token := s.store.LoadAccount().Token
		acct, acctErr := s.fetchAccountCredential(ctx, token)
		if acctErr == nil {
			return acct.AiCredential, nil
		}
		pool, poolErr := s.RefreshAnonAiCredentialNow(ctx)
		if poolErr == nil {
			return pool, nil
		}
		// 两条都失败 ⇒ 报**账号路径**的原因:它包含通行证状态的信息量更大。
		return AiCredential{}, acctErr
	}
	return s.RefreshAnonAiCredentialNow(ctx)
}

// RefetchOfficialAiCredentialNow 是 402 之后的**强制**重取(跨天轮换 / 池子当日用尽)。
//
// 与 EnsureOfficialAiCredentialNow 的分工:"手上这份已经不认了" vs "尽力弄到一份"。
// 凭据模式**按当前生效的那一份**决定,不按"有没有通行证"决定 —— 否则会在一份过期的账号
// 凭据上把用户悄悄切到池子(那是"悄悄降级",而且会让 402 的终态文案说错模式)。
//
//	token 有主(有通行证)⇒ 账号文件还在 ⇒ 重取账号凭据
//	生效的是池子凭据 ⇒ 重取池子凭据
//	手上什么都没有 + 未登录 ⇒ 试一次池子
//	手上是账号凭据但通行证已失效 ⇒ **如实报"没换成"**(调用方据此给账号通道的终态文案)
func (s *Service) RefetchOfficialAiCredentialNow(ctx context.Context) (AiCredential, error) {
	eff := LoadEffectiveAiAccount(s.store)
	if eff.Anonymous {
		return s.RefreshAnonAiCredentialNow(ctx)
	}
	acct := s.store.LoadAccount()
	if acct.IsLoggedIn(s.now()) {
		a, err := s.fetchAccountCredential(ctx, acct.Token)
		if err != nil {
			return AiCredential{}, err
		}
		return a.AiCredential, nil
	}
	if strings.TrimSpace(eff.VirtualKey) == "" {
		return s.RefreshAnonAiCredentialNow(ctx)
	}
	// 生效的是账号凭据、但通行证已过期(或令牌取不到):没有身份可换新凭据。
	return AiCredential{}, errors.New("CCGSL 通行证登录状态已失效,无法刷新官方 AI 凭据")
}

// aiErrorCodeOf / aiErrorStatusOf 从一次凭据失败里取机器码与 HTTP 状态(取不到给零值)。
//
// 为什么需要它:匿名失败的**状态派生**只看机器码(HTTP 状态只用来区分"没拿到响应"),
// 而错误本身是一个 error 接口(桌面那边是 AiCredentialResult 的两个字段)。
func aiErrorCodeOf(err error) string {
	if e := AiCredentialErrorOf(err); e != nil {
		return e.Code
	}
	return ""
}

func aiErrorStatusOf(err error) int {
	if e := AiCredentialErrorOf(err); e != nil {
		return e.Status
	}
	return 0
}

// ---------------------------------------------------------------------------
// 只读状态(给前端的轮询接口)
// ---------------------------------------------------------------------------

// StatusQuota 是配额缓存(**非秘密**)。
type StatusQuota struct {
	Known        bool  `json:"known"`
	QuotaBytes   int64 `json:"quota_bytes"`
	UsedBytes    int64 `json:"used_bytes"`
	TrashedBytes int64 `json:"trashed_bytes"`
	BackupCount  int   `json:"backup_count"`
	FetchedAtMS  int64 `json:"fetched_at_ms"`
}

// StatusAI 是官方 AI 通道的**非秘密**状态。
//
// 刻意**不暴露** virtualKey(秘密)与 grantedYuan/remainingYuan(桌面端口径:
// 两者只参与百分比计算、不显示给用户 —— 界面画的是 percent_remaining 进度条)。
//
// 2026-09-24 起把服务端 14 键契约里的 5 个状态键**原样透出**(additive:旧键一个不动):
// 前端据此不再需要自己猜状态 —— state/pool/blocked/notice/notice_text 就是服务端的原话。
//
// 2026-09-26 追加**免登录公共池**那一批(同样 additive:旧键一个不动):
// anonymous / day / anon_state / mode / blocks_new_chat / account_credential_ready /
// anon_credential_ready。前端据此能画出"你正在用公共体验额度(多人共享)"这一支,
// 并按**模式**选用正确的文案(账号那句与公共池那句必须分开)。
type StatusAI struct {
	Ready   bool   `json:"ready"`
	BaseURL string `json:"base_url,omitempty"`
	Model   string `json:"model,omitempty"`
	// PercentRemaining 剩余额度百分比,**恒在 [0,100]**:服务端越域值会被折回
	// "没下发"形态并用本地同口径兜底(见 aipolicy.go 的 AiPercentRemainingFor)。
	PercentRemaining int   `json:"percent_remaining"`
	Exhausted        bool  `json:"exhausted"`
	FetchedAtMS      int64 `json:"fetched_at_ms,omitempty"`
	// State `ready | exhausted | service_degraded`(旧 9 键部署时为空串)。
	State string `json:"state,omitempty"`
	// Pool `ok | low | dry | unknown`;只有等级,不含金额。
	Pool string `json:"pool,omitempty"`
	// Blocked=true ⇒ 一个 AI 调用都不该发(服务端的**原始**字段:`state != 'ready'`)。
	//
	// ⚠ 它是**证据**,不是闸门本身:闸门是 BlocksNewChat(见那里:上游干涸不拦)。
	// 两个键都给,是因为前端需要在**不拦**的时候也能显示"上游暂时不行"的提示。
	Blocked bool `json:"blocked"`
	// Notice `trial_quota_exhausted | upstream_pool_low | upstream_pool_dry`(账号)
	// 或 `anon_pool_exhausted | anon_pool_degraded`(公共池);空串 = 无。
	Notice string `json:"notice,omitempty"`
	// NoticeText 服务端逐字中文(空白/缺席时用本地兜底);空串 = 无提示。
	NoticeText string `json:"notice_text,omitempty"`

	// ---- 免登录公共池(2026-09-26;服务端 16 键契约的 anonymous/day + 本机派生)----

	// Anonymous 生效凭据是不是**公共池**那一份(多人共享的免登录额度)。
	Anonymous bool `json:"anonymous"`
	// Day 服务端算的"今天是哪一天"(Asia/Shanghai,`YYYY-MM-DD`);账号凭据为空串。
	// **只作诊断**:客户端不做任何跨天推导(桌面 wire::kDay 同口径)。
	Day string `json:"day,omitempty"`
	// AnonState 是**由机器码派生**的匿名通道状态(桌面 AiAnonState 的 6 态词表):
	// `not_anonymous | ready | pool_exhausted | pool_degraded | disabled | unavailable | throttled`。
	// 空串 ⇒ 只读状态没有它(纯本地读取不会真的为空这里是防御性的)。
	AnonState string `json:"anon_state,omitempty"`
	// Mode 是当前生效凭据的模式:`account` | `anonymous` | ""(没有凭据)。
	// 它是前端选文案的**唯一**依据(账号那句与公共池那句不是同一句话)。
	Mode string `json:"mode,omitempty"`
	// BlocksNewChat="这条凭据现在该不该拦住新对话"。与 Blocked 的区别是**故意的**:
	// 上游干涸(service_degraded / pool=dry)时 Blocked=true 而 BlocksNewChat=false ——
	// 拦了会让用户连"再试一次"都做不到,而那时本来就有准确的失败文案(桌面
	// aiCredentialBlocksNewChat 的注释:"上游干涸…**不拦**")。
	BlocksNewChat bool `json:"blocks_new_chat"`
	// ShowsExhausted 是"额度条该不该画成用尽"(匿名条与账号条**口径不同**:
	// 匿名条只认机器码派生的 PoolExhausted,不看 percentRemaining;账号条保持原样)。
	ShowsExhausted bool `json:"shows_exhausted"`
	// AccountCredentialReady / AnonCredentialReady 是两个凭据文件各自的存在性
	// (登录引导的输入:只有池子凭据 ⇒ **Anonymous 是工作状态**,登录是**升级**)。
	AccountCredentialReady bool `json:"account_credential_ready"`
	AnonCredentialReady    bool `json:"anon_credential_ready"`
}

// StatusView 是 GET /api/coreyun/status 的响应体(**非秘密子集**)。
//
// 逐条对应交付要求 D:"expose only non-secret status: logged in?, masked phone,
// expiry, quota numbers, model, base URL"。
// **绝不包含**:token、virtualKey、授权码、verifier/state、userId 也不是必须的 ⇒ 不给。
type StatusView struct {
	OK       bool `json:"ok"`
	LoggedIn bool `json:"logged_in"`
	// Expired=true 表示本机凭据存在但已过期(前端据此提示重新登录)。
	Expired     bool   `json:"expired"`
	PhoneMasked string `json:"phone_masked,omitempty"`
	ExpiresAtMS int64  `json:"expires_at_ms"`
	// ExpiresAt 是 RFC3339 字符串(到期时间未知时为空串)。
	ExpiresAt string      `json:"expires_at,omitempty"`
	Quota     StatusQuota `json:"quota"`
	AI        StatusAI    `json:"ai"`
	Login     LoginView   `json:"login"`

	// 两个基址与 clientId:非秘密(它们是地址与身份常量,不是凭据),
	// 前端"设置"里要能看出当前连的是哪个域。
	AccountBaseURL  string `json:"account_base_url"`
	TransferBaseURL string `json:"transfer_base_url"`
	ClientID        string `json:"client_id"`
	// LoginTimeoutSec 是当前生效的登录等待上限(B10 可配置的证据)。
	LoginTimeoutSec int `json:"login_timeout_sec"`
}

// Status 组装只读状态(**纯本地,不打网络**)。
func (s *Service) Status() StatusView {
	now := s.now()
	acct := s.store.LoadAccount()
	loggedIn := acct.IsLoggedIn(now)
	v := StatusView{
		OK:              true,
		LoggedIn:        loggedIn,
		Expired:         strings.TrimSpace(acct.Token) != "" && !loggedIn,
		PhoneMasked:     acct.PhoneMasked,
		ExpiresAtMS:     acct.ExpiresAtMS,
		AccountBaseURL:  s.ep.Account,
		TransferBaseURL: s.ep.Transfer,
		ClientID:        s.ep.ClientID,
		LoginTimeoutSec: int(s.ep.LoginTimeout / time.Second),
		Login:           s.LoginStatus(),
	}
	if acct.ExpiresAtMS != 0 {
		v.ExpiresAt = acct.ExpiresAt().Format(time.RFC3339)
	}
	if acct.Quota != nil {
		v.Quota = StatusQuota{
			Known: true, QuotaBytes: acct.Quota.QuotaBytes, UsedBytes: acct.Quota.UsedBytes,
			TrashedBytes: acct.Quota.TrashedBytes, BackupCount: acct.Quota.BackupCount,
			FetchedAtMS: acct.Quota.FetchedAtMS,
		}
	}
	if ai := LoadEffectiveAiAccount(s.store); strings.TrimSpace(ai.VirtualKey) != "" {
		presence := s.store.AiCredentialPresence()
		v.AI = StatusAI{
			Ready:            true,
			BaseURL:          ai.BaseURL,
			Model:            ai.Model,
			PercentRemaining: AiPercentRemainingFor(ai.AiCredential),
			Exhausted:        AiQuotaExhausted(ai.AiCredential),
			FetchedAtMS:      ai.FetchedAtMS,
			State:            ai.State,
			Pool:             ai.Pool,
			// Blocked 是服务端的**原始**字段(证据);BlocksNewChat 才是闸门。
			Blocked:       AiCredentialBlocked(ai.AiCredential),
			BlocksNewChat: AiCredentialBlocksNewChat(ai.AiCredential),
			Notice:        ai.Notice,
			NoticeText:    AiNoticeTextFor(ai.AiCredential),

			Anonymous:              ai.Anonymous,
			Day:                    ai.Day,
			AnonState:              aiAnonStateName(AiAnonStateOf(ai.AiCredential)),
			Mode:                   aiCredentialModeName(ai.Anonymous),
			ShowsExhausted:         AiCredentialShowsExhausted(ai.AiCredential),
			AccountCredentialReady: presence.Account,
			AnonCredentialReady:    presence.Anonymous,
		}
	} else {
		// 没有生效凭据时也要把两个文件的**存在性**报出去(前端据此区分
		// "只差一次获取"与"这台机器什么都没有"),而 anon_state 用**失败态**兜底:
		// 凭据拉不到时那几个状态(anon_disabled / unavailable / throttled)必须说得出来,
		// 否则用户只会看到"正在获取…"然后永远等下去。
		presence := s.store.AiCredentialPresence()
		v.AI = StatusAI{
			// State/Pool/Notice 都留空:没有凭据就没有服务端的说法,**绝不臆造**一个 state。
			AnonState:              aiAnonStateName(AiLastAnonFetchState()),
			AccountCredentialReady: presence.Account,
			AnonCredentialReady:    presence.Anonymous,
		}
	}
	return v
}

// SecretBytesForTest 返回当前内存会话里 verifier+state 的字节数。**仅自测**
// (0 ⇒ 已清零;桌面端 browserLoginSecretBytes 同形)。
func (s *Service) SecretBytesForTest() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil {
		return 0
	}
	return len(s.session.verifier) + len(s.session.state)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
