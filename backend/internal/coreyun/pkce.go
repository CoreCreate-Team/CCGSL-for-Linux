package coreyun

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// PKCE(S256)+ state 的原语。桌面端单一实现:core/CCGSLBrowserLogin.h:52-62 / .cpp:128-215。
//
// 服务端口径(与桌面端注释里的服务端行号一致):
//   - verifier:43..128 字符,字符集 [A-Za-z0-9\-._~](authorization.go:208-222);
//   - challenge:**恰好 43 字符**,字符集 [A-Za-z0-9\-_](authorization.go:230-244,S256-only);
//   - state:1..256 字符,字符集 [A-Za-z0-9\-._~](站点 loopback.ts:173-178);
//   - 我们生成 32 字节 CSPRNG → base64url 无填充 = **恰好 43 字符**(两个都取到服务端下界)。
const (
	pkceVerifierBytes = 32
	pkceStateBytes    = 32
	// pkceChallengeLen 是 challenge 的唯一合法长度。
	pkceChallengeLen = 43
	// LoopbackCallbackPath 是唯一合法的回调路径(B5,**逐字节**等于它)。
	LoopbackCallbackPath = "/callback"
)

// LoginPath 是站点登录页路径(B2 §5.1 步骤 3:`<accountBase>/login`)。
const LoginPath = "/login"

// pkce charset 白名单。
const (
	charsetVerifier  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"
	charsetChallenge = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
)

// NewPKCEVerifier 生成 32 字节 CSPRNG verifier(base64url 无填充 ⇒ 恰好 43 字符)。
// 失败(熵源不可用)返回错误 —— **绝不降级为弱随机**(桌面端同口径:
// "本机随机数不可用,无法生成 PKCE(拒绝降级为弱随机)")。
func NewPKCEVerifier() (string, error) { return nonceBase64URL(pkceVerifierBytes) }

// NewPKCEState 生成 state(同为 32 字节 CSPRNG ⇒ 43 字符)。
func NewPKCEState() (string, error) { return nonceBase64URL(pkceStateBytes) }

// nonceBase64URL 返回 RawURLEncoding 的随机串;同时把中间缓冲覆写掉(尽力而为)。
func nonceBase64URL(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("本机随机数不可用,无法生成 PKCE(拒绝降级为弱随机):%w", err)
	}
	out := base64.RawURLEncoding.EncodeToString(buf)
	for i := range buf {
		buf[i] = 0
	}
	return out, nil
}

// PKCEChallengeOf 计算 S256 challenge = base64urlNoPad(SHA256(ASCII(verifier)))。
func PKCEChallengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ValidPKCEVerifier:43..128 字符,只允许 [A-Za-z0-9\-._~]。
func ValidPKCEVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	return charsetOK(v, charsetVerifier)
}

// ValidPKCEChallenge:**恰好 43 字符**,只允许 [A-Za-z0-9\-_]。
func ValidPKCEChallenge(c string) bool {
	if len(c) != pkceChallengeLen {
		return false
	}
	return charsetOK(c, charsetChallenge)
}

// ValidPKCEState:1..256 字符,只允许 [A-Za-z0-9\-._~]。
func ValidPKCEState(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	return charsetOK(s, charsetVerifier)
}

func charsetOK(s, allowed string) bool {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(allowed, s[i]) < 0 {
			return false
		}
	}
	return true
}

// BuildRedirectURI 拼出唯一合法形状 `http://127.0.0.1:<显式端口>/callback`。
//
// **绝不用** localhost(可能被 hosts/解析器改写)、**绝不用** https(服务端只收 http)、
// **绝不省略端口**(那意味着地址不唯一;服务端 passport.ValidateRedirectURI 要求端口显式)。
// 这个字符串既进登录 URL 的 query(percent-encoded)又进兑换 body(**原文**),
// 中间**不允许**任何重新序列化 —— 服务端逐字节比对。
func BuildRedirectURI(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + LoopbackCallbackPath
}

// ValidRedirectURI 复刻桌面端 validRedirectUri 的全部否证(CCGSLBrowserLogin.cpp:179-220):
// 前缀字面量、端口显式且 1..65535(拒绝前导 0)、path 恰好 /callback、
// 且不含 localhost / https:// / userinfo / query / fragment。
func ValidRedirectURI(uri string) bool {
	const prefix = "http://127.0.0.1:"
	if !strings.HasPrefix(uri, prefix) {
		return false
	}
	rest := uri[len(prefix):]
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 {
		return false // 端口必须显式且是十进制数字
	}
	portText := rest[:i]
	if len(portText) > 5 || (portText[0] == '0' && len(portText) > 1) {
		return false
	}
	n, err := strconv.Atoi(portText)
	if err != nil || n < 1 || n > 65535 {
		return false
	}
	if rest[i:] != LoopbackCallbackPath {
		return false
	}
	if strings.Contains(uri, "localhost") || strings.Contains(uri, "https://") ||
		strings.Contains(uri, "@") || strings.Contains(uri, "?") || strings.Contains(uri, "#") {
		return false
	}
	return true
}

// PercentEncodeQueryValue 只转义 query **值**:unreserved 字符原样,其余 %XX(大写十六进制)。
// 解码回来必须**逐字节**等于原串(站点/服务端解码后与签发时的 redirect_uri 逐字节比对)。
func PercentEncodeQueryValue(raw string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(raw) * 3)
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		unreserved := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~'
		if unreserved {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[(c>>4)&0x0F])
		b.WriteByte(hexDigits[c&0x0F])
	}
	return b.String()
}

// BuildLoginURL 拼出登录页 URL:`<accountBase>/login` + **恰好 4 个 query 键**
// (redirect_uri / state / code_challenge / code_challenge_method=S256),顺序即上述顺序。
//
// **verifier 绝不在这里出现**(硬性否证①)。返回错误时调用方不得继续(形状闸门)。
func BuildLoginURL(accountBase, redirectURI, state, challenge string) (string, error) {
	base := strings.TrimRight(accountBase, "/")
	if base == "" {
		return "", errors.New("未配置服务端地址(Cloud.baseUrl 为空且未注入编译期地址)")
	}
	if !ValidRedirectURI(redirectURI) {
		return "", errors.New("回调地址形状不合法(必须恰好是 http://127.0.0.1:<端口>/callback)")
	}
	if !ValidPKCEChallenge(challenge) {
		return "", errors.New("PKCE challenge 形状不合法(必须恰好 43 字符 base64url)")
	}
	if !ValidPKCEState(state) {
		return "", errors.New("state 形状不合法(1..256 个 unreserved 字符)")
	}
	// 恰好 4 个键;code_challenge_method 恒为 S256(服务端 S256-only)。
	return base + LoginPath +
		"?redirect_uri=" + PercentEncodeQueryValue(redirectURI) +
		"&state=" + PercentEncodeQueryValue(state) +
		"&code_challenge=" + PercentEncodeQueryValue(challenge) +
		"&code_challenge_method=S256", nil
}

// ParseLoginCallbackQuery 解析回调 query:返回 code/state 与"是否只含 code/state 两个键"。
//
// 与桌面端 loopbackQueryParam / loopbackHasOnlyKeys(CCGSLLoopbackAuth.cpp:202-262)**同形**:
//   - 键与值都做 percent 解码(不解会把 "%2F" 这类值当字面量,与站点/服务端的解码结果不一致);
//   - 重复键取**第一个**(与桌面端一致);
//   - 只校验**键集合**,不限制重复次数(桌面端亦然);
//   - 空 query 视为"键集合合法但无 code"(桌面端 loopbackHasOnlyKeys 对空串返回 true)。
//
// 注意:畸形百分号转义(如 "%ZZ")在桌面端是"原样保留",这里用 url.QueryUnescape 会在
// 失败时回退原串,效果一致。**绝不做任何宽松化**(例如额外接受 codeVerifier 键)。
func ParseLoginCallbackQuery(rawQuery string, allowed ...string) (values map[string]string, onlyAllowed bool) {
	if len(allowed) == 0 {
		allowed = []string{"code", "state"}
	}
	values = map[string]string{}
	onlyAllowed = true
	if rawQuery == "" {
		return values, true
	}
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		key := queryUnescapeLoose(k)
		if !containsString(allowed, key) {
			onlyAllowed = false
			continue
		}
		if _, dup := values[key]; !dup {
			values[key] = queryUnescapeLoose(v)
		}
	}
	return values, onlyAllowed
}

// queryUnescapeLoose 做 percent 解码;解不开时原样返回(与桌面端 percentDecode 的宽松口径一致)。
func queryUnescapeLoose(s string) string {
	if !strings.Contains(s, "%") && !strings.Contains(s, "+") {
		return s
	}
	if v, err := url.QueryUnescape(s); err == nil {
		return v
	}
	return s
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// OriginFromBaseURL 从 account 基址推 Origin 白名单(B7):`scheme://host[:port]`。
// 解析不出 scheme 时返回空串 ⇒ 任何带 Origin 的请求一律拒绝(回调是顶层导航,
// 正常**不带** Origin;带了就说明是页面脚本在发)。
func OriginFromBaseURL(baseURL string) string {
	lower := strings.ToLower(baseURL)
	var at int
	switch {
	case strings.HasPrefix(lower, "https://"):
		at = len("https://")
	case strings.HasPrefix(lower, "http://"):
		at = len("http://")
	default:
		return ""
	}
	origin := baseURL
	if i := strings.IndexByte(baseURL[at:], '/'); i >= 0 {
		origin = baseURL[:at+i]
	}
	return strings.TrimRight(origin, "/")
}

// ConstantTimeEqualString 常数时间比较(与桌面端 constantTimeEquals / 服务端
// subtle.ConstantTimeCompare 同口径):长度不同直接不等,长度相同则逐字节异或累加,
// **不因第一个不同的字符提前返回**。
func ConstantTimeEqualString(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
