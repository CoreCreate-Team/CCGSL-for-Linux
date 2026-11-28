package coreyun

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// 方案 C:把「浏览器地址栏里的回调地址 / 授权码」粘回来完成登录。
//
// 为什么需要它(事实链,全部有源码/实测证据):
//   - 面板的登录 URL 里 redirect_uri 是**写死的** http://127.0.0.1:<本次临时端口>/callback
//     (pkce.go:105-107 BuildRedirectURI),没有任何配置/环境变量/Host/X-Forwarded-* 能改它;
//   - 登录服务把 redirect_uri 当**形状白名单**校验:scheme 必须是 http、host 必须恰好是
//     127.0.0.1 或 [::1]、端口必须显式给出、path 必须恰好 /callback
//     (ccgsl-cloudsave/internal/passport/authorization.go:165-206 ValidateRedirectURI);
//   - 面板是 WEB 应用,运维浏览器通常在**另一台**机器上 ⇒ 登录成功后浏览器会导航到
//     **运维自己机器**的 127.0.0.1:<端口>,那里没有任何监听者:页面打不开
//     (ERR_CONNECTION_REFUSED),回调一个字节都到不了面板。
//
// 但 code 就在**地址栏**里。而兑换(POST /api/v1/auth/token,公开面免鉴权)只要求客户端
// 发回**逐字节相同**的 redirect_uri 串 + 内存里的 PKCE verifier ⇒ 面板只要把用户抄回来的
// code/state 收下,用**自己记下的** redirect_uri 原文走同一条兑换即可完成登录。
// **服务端零改动**。
//
// 本文件只做**纯解析与本地校验**(没有网络、没有全局状态),因此可以被表驱动测试穷举形状。
//
// 安全边界写在 service.go(常数时间比对 state / 同一时刻只允许一次兑换在飞 +
// 每次登录最多一次**成功**兑换 / 尝试次数上限 / 秘密清零),
// 这里的三条纪律:
//  1. **绝不信任粘贴来的 host**:端口/主机只作为"形状识别"与诊断,**兑换永远用面板自己
//     记下的 redirect_uri 原文**(buildRedirectURI 的原样字符串,见 loginSession.redirectURI)。
//  2. **只接受服务端可能签发过的形状**(http/https + 回环 host + /callback)。
//     拒绝不是安全边界(兑换地址不取自用户输入),而是"早点说清楚抄错了什么",
//     免得发一次注定失败的兑换请求、还给用户一句看不懂的 invalid_grant。
//  3. 错误文案是**固定模板**(不含用户输入),所以既能安全地进日志的分类,也能被前端词典
//     逐条翻译;绝不把粘贴内容回显进错误信息。

// PasteCodeTTLSec 是本层对**服务端**一次性授权码有效期的镜像(秒)。
//
// 权威:ccgsl-cloudsave/internal/passport/authorization.go:36 `AuthCodeTTL = 60 * time.Second`
// (且 :91-93 把 TTL 硬夹在 ≤ 60s),`authCodeStore.consume`(:112-124)与
// `Service.ExchangeAuthCode`(:294-306)都是**先消耗再校验** ⇒ 任何一次兑换尝试都作废该码。
//
// 面板的粘贴窗口(PasteTimeout,默认 300s)比它长得多:窗口是"面板愿意把 verifier 留在
// 内存里等多久"的上限,而**授权码本身**只有约 60 秒 —— 界面必须把这件事如实说清楚
// ("授权码有效期很短(约 60 秒)"),不能让用户以为窗口开着就随时能粘。
const PasteCodeTTLSec = 60

// maxPasteAttempts 是一次登录会话允许的**粘贴兑换**次数上限。
//
// 准确口径(比"同一个码只兑换一次、绝不重试"更精确):
//   - 每次登录最多一次**成功**兑换(最多一张令牌);
//   - 兑换失败时会话**故意留活** ⇒ 只要还有剩余次数,用户把**同一个码**再粘一次,面板就
//     会再发一次兑换请求(服务端的码"先消耗再校验",第一次就把码删了 ⇒ 那次请求注定失败,
//     不可能换来第二张令牌);想成功只能换一个**新**码(同一条登录链接重新走一遍站点流程即可);
//   - 请求数因此由本上限兜底:一次登录最多 5 次,用尽即收尾(用户重新发起登录即可)。
//
// 为什么要有上限:兑换端点是公开面(:internal/api/router.go:226),面板这一侧虽然已有
// 常数时间 state 比对挡在兑换之前,但"能无限次粘"就等于把面板变成一个可以拿别人的码
// 反复试的入口 —— 上限把它收敛成"一次登录最多 5 次"。
const maxPasteAttempts = 5

// 授权码形状闸门(只为"明显不是 code"的输入省一次网络往返;真正的安全边界是 state
// 比对 + 每次登录最多一次**成功**兑换 —— 失败后重粘只会再发一次请求,而服务端的码
// "先消耗再校验",同一个码不可能被成功兑换两次):
//
//	服务端的码是 32 字节 CSPRNG 的 base64url 无填充 = **恰好 43 字符**
//	(ccgsl-cloudsave/internal/auth/token.go:30 TokenBytes=32、:78-84 NewRawToken)。
//	这里放宽到 16..512:下界挡住"顺手粘了一段文字"的碎片,上界与服务端 token 形状同量级,
//	字符集取 base64url + unreserved(RFC 7636 的同一集合)。
const (
	minPasteCodeLen = 16
	maxPasteCodeLen = 512
)

// PasteSource 表示"这次粘贴被识别成哪一种形状"(诊断/测试用;**不含任何秘密**)。
type PasteSource string

const (
	// PasteSourceURL 完整绝对地址(整条粘贴)。
	PasteSourceURL PasteSource = "url"
	// PasteSourceEmbedded 一段文字里夹着一条绝对地址(例如从聊天/邮件里抄来的整句)。
	PasteSourceEmbedded PasteSource = "embedded"
	// PasteSourceRelative 没有 scheme 的地址(host[:port]/callback?… 或 /callback?…)。
	PasteSourceRelative PasteSource = "relative"
	// PasteSourceQuery 只有 query 串(?code=…&state=… 或 code=…&state=…)。
	PasteSourceQuery PasteSource = "query"
	// PasteSourceCode 只有授权码本身(state 由另一个字段单独给出)。
	PasteSourceCode PasteSource = "code"
)

// PasteInput 是一次"粘贴完成登录"的入参(api 层的请求体一一对应)。
//
//	Paste  用户粘回来的**原始内容**(可以是完整地址、地址的一部分、一条 query、或只有 code)
//	Code   单独粘贴的授权码(可选;给了就以它为准)
//	State  单独粘贴的 state(可选;给了就以它为准)
//
// 为什么三者都要:站点在"回跳端口没人应答"时会停在 blocked 面板不导航(见调查报告 §2),
// 用户能拿到的可能只有地址栏整条 URL、也可能只用鼠标选中了 `code=…` 那一小段;
// 把两种情况都收下来,比让用户自己去猜哪一段才是面板要的强。
type PasteInput struct {
	Paste string
	Code  string
	State string
}

// PastedCallback 是从粘贴内容里抽出来的两个值(**都不是 bearer token**)。
type PastedCallback struct {
	// Code 一次性授权码:单次使用,调用方用完立即丢弃(**绝不**落盘/进日志/进 HTTP 响应)。
	Code string
	// State 回调带回的 state:客户端自己的防 CSRF 串,只用于**常数时间**比对。
	State string
	// Source 识别出的形状(诊断用)。
	Source PasteSource
	// Port 粘贴地址里给出的端口(0 = 没给)。**只作诊断**,绝不参与兑换。
	Port int
}

// 解析/校验失败的固定原因。**面向用户**的中文,全部为固定模板(不含用户输入),
// 因此可以安全地原样回给前端(见 api 层的 {"error": …})。
var (
	// ErrPastedNoCode 粘贴内容里找不到授权码。
	ErrPastedNoCode = errors.New("粘贴内容里没有找到授权码(code)。请先在浏览器里完成登录,再把地址栏里那条约 127.0.0.1 的完整地址复制过来。")
	// ErrPastedNoState 有 code 但没有 state。state 是客户端自己的防 CSRF 校验 ⇒ **不给就拒**,
	// 绝不"跳过校验"(与 loopback.go:344-353 同口径:没有可比对的东西就无从证明这条回调属于本次登录)。
	ErrPastedNoState = errors.New("粘贴内容里没有 state,无法确认这条地址属于本次登录。请复制地址栏里那条完整的地址(同时带 code=… 与 state=…)。")
	// ErrPastedStateMismatch 形状与 code 都对,但 state 与本次登录不符。
	ErrPastedStateMismatch = errors.New("登录校验失败(state 不匹配),已中止(安全校验失败)。请重新点击「浏览器登录」。")
	// ErrPastedLocalhost host 是 localhost。登录服务**只签发字面量 127.0.0.1**
	// (authorization.go:186-188:host 必须恰好是 127.0.0.1 或 [::1],localhost 明确不行)。
	ErrPastedLocalhost = errors.New("回调地址的 host 是 localhost,而登录服务只签发字面量 127.0.0.1 的回调地址 —— 这条地址不是本次登录的回调。请从浏览器地址栏复制那条以 http://127.0.0.1: 开头的完整地址。")
	// ErrPastedNonLoopback host 不是回环。
	ErrPastedNonLoopback = errors.New("回调地址必须指向本机回环(127.0.0.1 或 [::1]):这条地址指向了别的站点,不会用于兑换。请复制浏览器地址栏里那条约 127.0.0.1 的地址。")
	// ErrPastedPath path 不是恰好 /callback(常见于粘成了登录页地址)。
	ErrPastedPath = errors.New("这条地址不是回调地址(路径必须恰好是 /callback)。如果在浏览器里看到的是登录页,请先完成登录,再把跳转之后的那条地址复制过来。")
	// ErrPastedShape 整条内容都无法识别成上表中任何一种形状。
	ErrPastedShape = errors.New("粘贴内容的形状无法识别。请复制浏览器地址栏里那条以 http://127.0.0.1: 开头的完整回调地址(带 code=… 与 state=…)。")
	// ErrPastedCodeShape code 的形状不像服务端签发的授权码。
	ErrPastedCodeShape = errors.New("授权码的形状不对(长度或字符集不符合服务端签发的形状)。请确认复制的是整条回调地址,或者它里面 code= 后面那一整段。")

	// ErrPasteNoSession 当前没有可粘贴的登录会话(还没开始、已经结束、或已经被新的登录取代)。
	ErrPasteNoSession = errors.New("当前没有正在进行的登录(或它已经结束)。请先点击「登录 / 注册」发起一次登录,再把浏览器地址栏里的回调地址粘进来。")
	// ErrPasteWindowClosed 粘贴窗口已经到点。
	ErrPasteWindowClosed = errors.New("粘贴登录已超时(长时间没有收到回调地址)。请重新点击「浏览器登录」。")
	// ErrPasteTooManyAttempts 粘贴兑换次数用尽。
	ErrPasteTooManyAttempts = errors.New("这次登录的粘贴次数已用完。请重新点击「浏览器登录」,拿一条新的回调地址再试。")
	// ErrPasteBusy 上一次粘贴还在兑换中。
	ErrPasteBusy = errors.New("上一次粘贴还在处理中,请稍候再试。")
)

// ParsePastedCallback 解析用户粘贴的内容,并做**本地**形状校验(没有网络、没有会话状态)。
//
// 接受(逐条对应表驱动测试):
//
//	① 完整绝对地址:http/https + host ∈ {127.0.0.1, [::1]} + 可选显式端口 + path 恰好 /callback
//	   (query 里多几个键**容忍**;重复键取第一个,与 ParseLoginCallbackQuery 同口径);
//	② 一段文字里夹着的绝对地址(取第一条形状合法的;`<…>`/引号/全角括号包裹自动剥掉);
//	③ 没有 scheme 的同形地址:127.0.0.1:52180/callback?… 或 /callback?… 或 //host/callback?…;
//	④ 只有 query:?code=…&state=… 或 code=…&state=…;
//	⑤ 只有 code(此时 state 必须由 PasteInput.State 单独给出,否则报 ErrPastedNoState)。
//
// 拒绝(每一种都有**独立**的固定文案):
//
//	localhost 主机 / 非回环主机 / path 不是 /callback / 没有 code / 没有 state /
//	code 形状不可信 / 整条无法识别。
//
// ⚠ 这里**不比对** state(那需要会话里期望的值),也不发任何请求:比对在 VerifyPastedState。
func ParsePastedCallback(in PasteInput) (PastedCallback, error) {
	out := PastedCallback{}
	raw := trimPasteWrapper(strings.TrimSpace(in.Paste))
	if raw != "" {
		pc, err := parsePastedShape(raw)
		if err != nil {
			return PastedCallback{}, err
		}
		out = pc
	}
	// 显式字段优先于从粘贴内容里抽出来的值(用户把 code/state 分别粘进各自输入框时,
	// 这两个字段就是他明确的意图)。
	if v := strings.TrimSpace(in.Code); v != "" {
		out.Code = v
	}
	if v := strings.TrimSpace(in.State); v != "" {
		out.State = v
	}
	if out.Code == "" {
		return PastedCallback{}, ErrPastedNoCode
	}
	if !plausibleAuthCode(out.Code) {
		return PastedCallback{}, ErrPastedCodeShape
	}
	if out.State == "" {
		return PastedCallback{}, ErrPastedNoState
	}
	return out, nil
}

// VerifyPastedState 用**常数时间**比对粘贴来的 state 与会话里期望的 state。
//
// expected 为空(会话没有期望值)⇒ **拒绝**,而不是"跳过校验":那种状态下没有可比对的
// 东西,放行等于把最后一道本地校验交给"套接字已经关了"这类并发事实(与回环路径的
// loopback.go:344-353 同一取舍)。
func VerifyPastedState(pasted string, expected []byte) error {
	if len(expected) == 0 {
		return ErrPastedNoState
	}
	if !constantTimeEqualStringBytes(pasted, expected) {
		return ErrPastedStateMismatch
	}
	return nil
}

// constantTimeEqualStringBytes 常数时间比对 string 与 []byte(**不**把 []byte 转成 string,
// 避免为比对多留一份无法清零的秘密副本)。口径与 ConstantTimeEqualString 完全一致。
func constantTimeEqualStringBytes(a string, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// plausibleAuthCode 判断一段文本"像不像"服务端签发的授权码。
//
// 这**不是**安全边界(码真不真由服务端兑换判定),只是把明显不是 code 的输入挡在
// 网络请求之前:少一次注定 invalid_grant 的往返,也少一次消耗尝试次数。
func plausibleAuthCode(code string) bool {
	if len(code) < minPasteCodeLen || len(code) > maxPasteCodeLen {
		return false
	}
	return charsetOK(code, charsetVerifier) // base64url ⊂ [A-Za-z0-9\-._~]
}

// pasteLogReason 把解析失败映射成**短的 ASCII 分类**(日志只允许写分类,绝不写粘贴内容)。
func pasteLogReason(err error) string {
	switch {
	case errors.Is(err, ErrPastedNoCode):
		return "no-code"
	case errors.Is(err, ErrPastedNoState):
		return "no-state"
	case errors.Is(err, ErrPastedStateMismatch):
		return "state-mismatch"
	case errors.Is(err, ErrPastedLocalhost):
		return "localhost"
	case errors.Is(err, ErrPastedNonLoopback):
		return "non-loopback"
	case errors.Is(err, ErrPastedPath):
		return "path"
	case errors.Is(err, ErrPastedCodeShape):
		return "code-shape"
	default:
		return "shape"
	}
}

// ---------------------------------------------------------------------------
// 形状解析(纯函数)
// ---------------------------------------------------------------------------

// parsePastedShape 把一段已去包裹的文本解析成 PastedCallback(允许 code 为空:
// 调用方还可能从显式字段拿到 code,例如只粘了地址、code 单独粘的情形)。
func parsePastedShape(raw string) (PastedCallback, error) {
	// ① 先找绝对地址(整条粘贴,或夹在文字里的一条)。
	if cands := absoluteURLCandidates(raw); len(cands) > 0 {
		var firstErr error
		var firstOK *PastedCallback
		for _, c := range cands {
			pc, err := parseAbsoluteURL(c.text)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			pc.Source = PasteSourceURL
			if c.embedded {
				pc.Source = PasteSourceEmbedded
			}
			if pc.Code != "" {
				return pc, nil
			}
			if firstOK == nil {
				pc := pc
				firstOK = &pc
			}
		}
		// 形状合法但一条都没有 code ⇒ 交给调用方(可能 code 在显式字段里);
		// 一条合法形状都没有 ⇒ 报**第一条**地址的问题(最可能是用户想粘的那条)。
		if firstOK != nil {
			return *firstOK, nil
		}
		return PastedCallback{}, firstErr
	}

	// ② 没有 scheme。
	head, query, hasQuery := strings.Cut(raw, "?")
	if hasQuery {
		pc := PastedCallback{Source: PasteSourceQuery}
		if head != "" {
			h := strings.TrimPrefix(strings.TrimPrefix(head, "//"), "/")
			switch h {
			case "", "callback":
				// 只有 query,或 "/callback?…":没有主机信息可校验。
				if h == "callback" {
					pc.Source = PasteSourceRelative
				}
			default:
				pc.Source = PasteSourceRelative
				path := h
				if i := strings.LastIndexByte(h, '/'); i >= 0 {
					path = h[i+1:]
					h = h[:i]
				} else if !looksLikeHostPort(h) {
					// 既没有 '/' 也不是 host[:port] ⇒ 这一坨不是回调地址。
					return PastedCallback{}, ErrPastedPath
				}
				if path != "callback" {
					return PastedCallback{}, ErrPastedPath
				}
				port, err := checkPastedHostPort(h)
				if err != nil {
					return PastedCallback{}, err
				}
				pc.Port = port
			}
		}
		pc.Code, pc.State = extractCallbackQuery(query)
		return pc, nil
	}
	// ③ 看不出是地址,但明显是一条 query 串(code=/state= 形态;用户常常只选中
	//    `code=…&state=…` 这一小段,连前导 '?' 都没带上)。
	if looksLikeCallbackQuery(raw) {
		code, state := extractCallbackQuery(raw)
		return PastedCallback{Code: code, State: state, Source: PasteSourceQuery}, nil
	}
	// ④ 没有 query:只可能是"只有 code"或"只有地址(缺 code)"。
	if plausibleAuthCode(raw) {
		return PastedCallback{Code: raw, Source: PasteSourceCode}, nil
	}
	// 形如 host[:port]/callback 或 /callback(缺整段 query)⇒ 形状对但没有 code;
	// 其余一律按"没找到 code"处理(比"形状无法识别"更贴近用户的实际情况)。
	h := strings.TrimPrefix(strings.TrimPrefix(raw, "//"), "/")
	if h == "callback" || strings.HasSuffix(h, "/callback") {
		hostPart := strings.TrimSuffix(strings.TrimSuffix(h, "callback"), "/")
		if _, err := checkPastedHostPort(hostPart); err != nil {
			return PastedCallback{}, err
		}
		return PastedCallback{Source: PasteSourceRelative}, nil
	}
	if looksLikeHostPort(h) {
		if _, err := checkPastedHostPort(h); err != nil {
			return PastedCallback{}, err
		}
		return PastedCallback{}, ErrPastedPath
	}
	return PastedCallback{}, ErrPastedNoCode
}

// urlCandidate 是文本里找到的一条"http(s)://…"候选串。
type urlCandidate struct {
	text     string
	embedded bool
}

// absoluteURLCandidates 按出现顺序找出文本里所有 http(s):// 开头的候选串。
//
// 边界规则(只为了让"粘了一整句话"也能用):从 scheme 起、遇到空白/引号/尖括号/括号/
// 逗号分号/任何非 ASCII 字节就断开 —— 回调地址的合法字符集里没有这些,
// 所以按它们切不会切坏一条真地址(中文标点全都是非 ASCII,一并断开)。
func absoluteURLCandidates(s string) []urlCandidate {
	var out []urlCandidate
	lower := strings.ToLower(s)
	for off := 0; off < len(s); {
		i := -1
		for _, scheme := range []string{"http://", "https://"} {
			if j := strings.Index(lower[off:], scheme); j >= 0 {
				if i < 0 || off+j < i {
					i = off + j
				}
			}
		}
		if i < 0 {
			break
		}
		rest := s[i:]
		end := len(rest)
		// IPv6 字面量主机里的方括号不算边界(`http://[::1]:52180/callback?…`);
		// 其余位置的 '[', ']' 一律当包裹字符断开。
		brackets := 0
		for k := 0; k < len(rest); k++ {
			switch c := rest[k]; c {
			case '[':
				if brackets > 0 || (k >= 3 && rest[k-3:k] == "://") {
					brackets++
					continue
				}
			case ']':
				if brackets > 0 {
					brackets--
					continue
				}
			}
			if isURLTerminator(rest[k]) {
				end = k
				break
			}
		}
		if end == 0 {
			break
		}
		out = append(out, urlCandidate{text: rest[:end], embedded: i > 0})
		off = i + end
		if end == len(rest) {
			break
		}
	}
	return out
}

// isURLTerminator 判断一个字节是否要断开 URL 候选串(见 absoluteURLCandidates)。
//
// 回调地址的合法字符集是 ASCII;所有非 ASCII 字节(中文标点、全角括号、书名号)一律断开。
func isURLTerminator(c byte) bool {
	if c >= 0x80 {
		return true
	}
	switch c {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '`':
		return true
	case '(', ')', '[', ']', '{', '}', ',', ';':
		return true
	}
	return false
}

// parseAbsoluteURL 校验一条绝对地址的形状并取出 code/state。
func parseAbsoluteURL(cand string) (PastedCallback, error) {
	u, err := url.Parse(cand)
	if err != nil {
		return PastedCallback{}, ErrPastedShape
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return PastedCallback{}, ErrPastedShape
	}
	if u.User != nil {
		// userinfo 只会让"这到底是哪条地址"变得含糊;回调地址里不可能有它。
		return PastedCallback{}, ErrPastedShape
	}
	port, err := checkPastedHostPort(u.Host)
	if err != nil {
		return PastedCallback{}, err
	}
	if u.Path != LoopbackCallbackPath {
		return PastedCallback{}, ErrPastedPath
	}
	code, state := extractCallbackQuery(u.RawQuery)
	return PastedCallback{Code: code, State: state, Source: PasteSourceURL, Port: port}, nil
}

// checkPastedHostPort 校验 "host[:port]" 这一坨(URL 的 u.Host 形态,或裸文本形态)。
//
// 允许的 host **只有**服务端可能签发的那两个:字面量 127.0.0.1 与 IPv6 回环 [::1]。
// 端口可以不给,给了就必须是 1..65535 的十进制(与服务端 authorization.go:193-200 同区间)。
func checkPastedHostPort(hostPort string) (int, error) {
	hp := strings.TrimSpace(hostPort)
	if hp == "" {
		return 0, nil
	}
	host, portText := hp, ""
	if strings.HasPrefix(hp, "[") {
		end := strings.LastIndexByte(hp, ']')
		if end < 0 {
			return 0, ErrPastedShape
		}
		host = hp[:end+1]
		if rest := hp[end+1:]; rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return 0, ErrPastedShape
			}
			portText = rest[1:]
		}
	} else if i := strings.LastIndexByte(hp, ':'); i >= 0 {
		host, portText = hp[:i], hp[i+1:]
	}
	// 归一化:去掉 IPv6 字面量的方括号后比对(URL 的 Hostname() 给的是不带括号的形态)。
	bare := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	switch {
	case bare == "127.0.0.1", bare == "::1":
	case strings.EqualFold(host, "localhost"), strings.EqualFold(bare, "localhost"):
		// localhost **明确拒绝**:服务端只认字面量 127.0.0.1(它可能被 hosts/解析器改写),
		// 所以面板的登录链接里永远不会出现 localhost ⇒ 出现它说明用户抄错了地方。
		return 0, ErrPastedLocalhost
	default:
		return 0, ErrPastedNonLoopback
	}
	if portText == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(portText)
	if err != nil || n < 1 || n > 65535 {
		return 0, ErrPastedShape
	}
	return n, nil
}

// looksLikeHostPort 判断一段文本是否形如 host[:port] / [::1][:port](用于区分
// "少抄了 /callback" 与 "整条都不是地址"这两种拒绝理由)。
func looksLikeHostPort(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "[") {
		return strings.Contains(s, "]")
	}
	host := s
	if i := strings.LastIndexByte(s, ':'); i >= 0 && strings.Count(s, ":") == 1 {
		host = s[:i]
	}
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	return strings.EqualFold(host, "localhost")
}

// looksLikeCallbackQuery 判断一段文本是不是一条(可能没带前导 '?')的回调 query 串。
func looksLikeCallbackQuery(s string) bool {
	for _, pair := range strings.Split(s, "&") {
		k, _, _ := strings.Cut(pair, "=")
		switch queryUnescapeLoose(k) {
		case "code", "state":
			return true
		}
	}
	return false
}

// extractCallbackQuery 从 query 串里取出 code/state(percent 解码;重复键取第一个)。
//
// 与 ParseLoginCallbackQuery **同口径**(宽松解码 + 第一个值胜出),但**容忍额外键**:
// 用户粘回来的地址可能被浏览器/中间层加了别的参数,多一个键不该让整条粘贴作废
// (回环监听器 B5 那条"只允许 code/state 两个键"是给**监听器**的防线,不是给粘贴的)。
func extractCallbackQuery(rawQuery string) (code, state string) {
	if rawQuery == "" {
		return "", ""
	}
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		switch queryUnescapeLoose(k) {
		case "code":
			if code == "" {
				code = queryUnescapeLoose(v)
			}
		case "state":
			if state == "" {
				state = queryUnescapeLoose(v)
			}
		}
	}
	return code, state
}

// trimPasteWrapper 去掉"复制时顺手带上"的包裹字符与首尾空白:
// 成对的尖括号/引号/全角引号/圆括号/方括号/书名号,以及 `<url>` 这类写法。
//
// 只剥**成对**且**整体**包裹的那一层(反复剥,直到不成对为止),不做任何内部改写 ——
// 粘进来的地址必须保持原样,否则 "%2F" 之类会被改坏。
func trimPasteWrapper(s string) string {
	pairs := map[rune]rune{
		'<': '>', '"': '"', '\'': '\'', '“': '”', '‘': '’',
		'(': ')', '（': '）', '[': ']', '「': '」', '『': '』',
	}
	for {
		rs := []rune(s)
		if len(rs) < 2 {
			return s
		}
		if closeRune, ok := pairs[rs[0]]; ok && rs[len(rs)-1] == closeRune {
			s = strings.TrimSpace(string(rs[1 : len(rs)-1]))
			continue
		}
		return s
	}
}
