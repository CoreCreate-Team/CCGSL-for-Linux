package coreyun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 账号域(account)与传输域(transfer)的 HTTP 客户端。
//
// 契约要点(B2 §3/§4,**逐条**)：
//   - 前缀 `/api/v1`;**`/health` 是根路径例外**(写成 /api/v1/health 会 401/404);
//   - 鉴权**只有** `Authorization: Bearer <token>`(没有签名、没有 AppKey 头、没有 cookie);
//   - JSON `Content-Type: application/json; charset=utf-8`;分片体 `application/octet-stream`;
//   - 反缓存:请求头 `Cache-Control: no-store, no-cache` + `Pragma: no-cache`,
//     **GET 追加 `_ts=<epoch_ms>`**;
//   - UA:`Mozilla/5.0 CCGSL/1.0`(桌面端全仓唯一常量 core/CCGSLCommon.h:55);
//   - 错误包络 `{"error":{"code","message"}}`(兼容顶层 code/message);
//   - 域归属**写在调用点**(account 元数据 / transfer 字节),不用任何 URL 形态启发式;
//   - 404 有两种含义,判据用**服务端自己的报文**:message `未知路径：<path>` ⇒ 真·未知路径/
//     跨域(报"配置错误");message `备份不存在` ⇒ 这一份备份没了(报 NotFoundItemText)。
//     两者的 code 都是 `not_found`(api/router.go:276、hosts.go:442-457、service.go:1925-1932);
//   - 续传位置 = `uploadedBytes + bufferedBytes`(见 BackupPart.ContinuableBytes)。

// UserAgent 与桌面端 core/CCGSLCommon.h:55 一致(B2 §9 #20:非契约,沿用可保逐字节对齐)。
const UserAgent = "Mozilla/5.0 CCGSL/1.0"

// Base 声明请求落在哪个域上(**调用点显式声明**,默认 account)。
type Base int

const (
	// BaseAccount = A 域(account):登录/会话/配额/备份管理/运维详情/AI 凭据。
	BaseAccount Base = iota
	// BaseTransfer = T 域(transfer):**只做字节**(init/PUT content/complete/parts/下载)。
	BaseTransfer
)

func (b Base) String() string {
	if b == BaseTransfer {
		return "transfer"
	}
	return "account"
}

// 端点路径常量(B2 §4 表;`/api/v1` 前缀在 buildURL 里加,根路径例外见 HealthPath)。
const (
	apiPrefix = "/api/v1"

	PathAuthToken    = apiPrefix + "/auth/token"
	PathAuthRefresh  = apiPrefix + "/auth/refresh"
	PathAuthLogout   = apiPrefix + "/auth/logout"
	PathMe           = apiPrefix + "/me"
	PathHealth       = "/health" // **根路径**,不能写成 /api/v1/health
	PathHealthDetail = apiPrefix + "/health/detail"
	PathBackups      = apiPrefix + "/backups"
	PathAICredential = "/api/ai/credential" // **不在 /api/v1 之下**(B2 §5.6)
	// PathAIAnonCredential 是**免登录公共池**凭据的入口(桌面 wire::kAnonCredentialPath)。
	//
	// ⚠ 这条请求**不带任何 Authorization 头**:服务端在无 bearer 时才走匿名池分支
	// (`ccgsl-account-web/server/api/ai/credential.post.ts:22-30` 的 WHY 段;
	// `anon-credential.post.ts` 更是"NEVER looks at Authorization")。带上通行证令牌
	// ⇒ 服务端走账号路径,免登录体验永远拿不到池子 Key。
	PathAIAnonCredential = "/api/ai/anon-credential"
)

// Response 是一次请求的结果。
//
// ⚠ **Status==0 表示"根本没拿到响应"**(断网/超时/地址非法),它与"服务端明确拒绝"
// 必须能被区分(桌面端同一语义:NetResult::got=false ↔ status=0)。
type Response struct {
	Status int
	Body   []byte
	Header http.Header
	// RetryAfterSec 是 429 的 Retry-After(秒;响应没带就是 0)。
	RetryAfterSec int
	// Err 是传输层错误(Status==0 时非空)。
	Err error
}

// OK 表示拿到了 2xx。
func (r Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// ErrorCode 从错误包络里取 code(兼容顶层 code);没有就返回空串。
func (r Response) ErrorCode() string { return ErrorCodeOf(r.Body) }

// Client 是账号域 + 传输域的唯一 HTTP 客户端(桌面端"两套栈合并成一套"的建议落地)。
type Client struct {
	ep Endpoints
	hc *http.Client
	// now 可注入(测试用固定时钟算 _ts 与滑动到期)。
	now func() time.Time
}

// NewClient 造一个客户端。ep 通常来自 Resolve()。
func NewClient(ep Endpoints) *Client {
	return &Client{
		ep: ep,
		hc: &http.Client{
			// 单请求超时在每次 Do 里用 context 控制(分片 PUT 要 300s,小 JSON 只要 30s,
			// 两者不能共用一个 http.Client.Timeout)。
			Timeout: 0,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          8,
				IdleConnTimeout:       30 * time.Second,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 120 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
			},
		},
		now: time.Now,
	}
}

// Endpoints 返回本客户端正在用的端点(只读快照)。
func (c *Client) Endpoints() Endpoints { return c.ep }

// SetEndpoints 换一组端点(测试/联调改基址用)。
func (c *Client) SetEndpoints(ep Endpoints) { c.ep = ep }

// baseURLOf 返回某个域当前生效的基址。
func (c *Client) baseURLOf(base Base) (string, error) {
	if base == BaseTransfer {
		if c.ep.Transfer == "" {
			return "", errors.New("未配置传输域地址(Cloud.transferBaseUrl 为空且未注入官方传输域)")
		}
		return c.ep.Transfer, nil
	}
	if c.ep.Account == "" {
		return "", errors.New("未配置服务端地址(Cloud.baseUrl 为空且未注入编译期地址)")
	}
	return c.ep.Account, nil
}

// Do 发一次请求。**绝不 panic、绝不返回裸 error**:传输失败落成 Status==0 + Err。
//
//	path   以 "/" 开头的路径(会拼在该 base 之后);也可传完整 URL(自测用,越过基址)
//	token  非空时加 `Authorization: Bearer <token>`(唯一鉴权方案)
//	body   JSON 字节;**GET 追加 _ts**;body 为空时不带请求体
//	extra  额外请求头(例如分片的 X-Chunk-Sha256;Content-Range 属于内容头,v = 同一个 map)
func (c *Client) Do(ctx context.Context, method string, base Base, path string, token string,
	body []byte, extra map[string]string, contentType string, timeout time.Duration) Response {
	if ctx == nil {
		ctx = context.Background()
	}
	full, err := c.buildURL(base, path, method == http.MethodGet)
	if err != nil {
		return Response{Status: 0, Err: err}
	}
	target, err := url.Parse(full)
	if err != nil {
		return Response{Status: 0, Err: fmt.Errorf("服务端地址不合法:%w", err)}
	}
	if timeout <= 0 {
		timeout = c.ep.RequestTimeout
	}
	if timeout <= 0 {
		timeout = DefaultRequestTimeoutSec * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, target.String(), reader)
	if err != nil {
		return Response{Status: 0, Err: err}
	}
	req.Header.Set("User-Agent", UserAgent)
	// 反缓存(自家 API 一律;机制级 + 显式头互为兜底)。
	req.Header.Set("Cache-Control", "no-store, no-cache")
	req.Header.Set("Pragma", "no-cache")
	if len(body) > 0 {
		ct := contentType
		if ct == "" {
			ct = "application/json; charset=utf-8"
		}
		req.Header.Set("Content-Type", ct)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}

	started := time.Now()
	resp, err := c.hc.Do(req)
	elapsed := time.Since(started)
	if err != nil {
		// 状态码 0 + 无 body:断网/连不上/超时/地址非法。文案必须带"网络"字样,
		// 让 UI 与自测能把它与"服务端明确拒绝"区分开。
		logf("coreyun: %s %s status=0 %dms net=1", method, pathForLog(target.Path), elapsed.Milliseconds())
		return Response{Status: 0, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	// 流式读,但设一个上界:自家 JSON 响应很小;分片响应体也不该被一次性 readAll 撑爆。
	// 桌面端用 ResponseHeadersRead(先拿头再读体),Go 的 http.Client 默认同语义。
	buf, readErr := readBodyBounded(resp.Body, maxResponseBytes)
	if readErr != nil {
		logf("coreyun: %s %s status=%d %dms readerr=1", method, pathForLog(target.Path),
			resp.StatusCode, elapsed.Milliseconds())
		return Response{Status: 0, Err: fmt.Errorf("读取响应失败:%w", readErr)}
	}
	out := Response{
		Status:        resp.StatusCode,
		Body:          buf,
		Header:        resp.Header,
		RetryAfterSec: parseRetryAfter(resp.Header.Get("Retry-After"), c.now()),
	}
	logCall(method, pathForLog(target.Path), out.Status, elapsed.Milliseconds(), ErrorCodeOf(buf))
	return out
}

// maxResponseBytes 是读取响应体的上界(32 MiB):JSON 响应远小于它,
// 而下载路径由字节流接口(不走本函数)负责,不会被它截断。
const maxResponseBytes = 32 << 20

func readBodyBounded(r io.Reader, limit int64) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(r, limit)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildURL 拼 URL:base + path;绝对 URL 原样返回(自测把请求打到 stub 用)。
// GET 追加 `_ts=<epoch_ms>`(B2 §3:反缓存;服务端对未知 query 无障碍)。
func (c *Client) buildURL(base Base, path string, appendTS bool) (string, error) {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path, nil
	}
	b, err := c.baseURLOf(base)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	out := b + path
	if appendTS {
		sep := "?"
		if strings.Contains(out, "?") {
			sep = "&"
		}
		out += sep + "_ts=" + strconv.FormatInt(c.now().UnixMilli(), 10)
	}
	return out, nil
}

// pathForLog 只留路径(丢 query):`_ts` 之类不进日志,也不给"把完整 URL 抄进日志"留缝。
func pathForLog(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

// logCall 是本包唯一的请求日志格式:**路径 + 状态码 + 耗时 +（可选)错误码**。
func logCall(method, path string, status int, elapsedMs int64, code string) {
	line := fmt.Sprintf("coreyun: %s %s status=%d %dms", method, path, status, elapsedMs)
	if code != "" {
		line += " code=" + code
	}
	logf("%s", line)
}

// parseRetryAfter 解析 Retry-After(秒或 HTTP-date);解析不出返回 0。
func parseRetryAfter(v string, now time.Time) int {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := int(t.Sub(now).Seconds()); d > 0 {
			return d
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// 错误码 → 可读中文(B2 §3.2;文案保留语义,语言为中文,与面板既有 writeErr 风格一致)
// ---------------------------------------------------------------------------

// StatusText 复刻桌面端 statusText(status) 的中文语义表。
func StatusText(status int) string {
	switch status {
	case 200:
		return "OK"
	case 400:
		return "参数错误"
	case 401:
		return "未认证或登录已失效"
	case 403:
		return "无权限"
	case 404:
		return "接口不存在"
	case 409:
		return "冲突"
	case 413:
		return "超出配额"
	case 429:
		return "请求过于频繁"
	case 500:
		return "服务端内部错误"
	}
	if status >= 500 {
		return "服务端错误"
	}
	return "请求失败"
}

// ErrorCodeOf 从错误包络里取 code:兼容 `{"error":{"code":"x"}}`、**`{"error":"x"}`**
// 与顶层 `{"code":"x"}`;不解 JSON 或没有 code ⇒ 空串。
//
// `{"error":"<字符串>"}` 是账号站 `/api/ai/credential` 的固定错误体
// (`credential.post.ts:64-88`:error 是**字符串**,不是对象)——
// 修复前这里对这种形态恒返回空串,于是 4 个 503 code 全部塌缩成"服务端错误"。
//
// 安全边界:字符串形态**只在它长得像机器码**(小写 snake_case,`looksLikeErrorCode`)时采信,
// 免得把服务端的一段人话(甚至一段含路径的消息)当成 code 传播进日志/前端分支。
func ErrorCodeOf(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return ""
	}
	if raw, ok := top["error"]; ok {
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(raw, &inner); err == nil {
			if code := rawString(inner["code"]); code != "" {
				return code
			}
		} else if s := strings.TrimSpace(rawString(raw)); looksLikeErrorCode(s) {
			return s
		}
	}
	return rawString(top["code"])
}

// looksLikeErrorCode 判断一段字符串是否"像机器码":小写字母开头,只含小写字母/数字/下划线,
// 长度 3..64。7 个 AI code(unauthorized / ai_unavailable / ai_provision_failed /
// ai_key_revoked / ai_secret_drift / rate_limited / server_error)全部命中;
// "Insufficient balance"、"HTTP 500"、中文句子一律不命中。
func looksLikeErrorCode(s string) bool {
	if len(s) < 3 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 'a' && ch <= 'z' {
			continue
		}
		if i > 0 && (ch == '_' || (ch >= '0' && ch <= '9')) {
			continue
		}
		return false
	}
	return true
}

// jsonHasKey 判断 JSON 对象里**是否真的有**这个键。
// 用来区分"服务端下发了 0" 与 "服务端没这一项"(percentRemaining 的 0 是合法值)。
func jsonHasKey(body []byte, key string) bool {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return false
	}
	_, ok := top[key]
	return ok
}

// jsonIntField 取顶层的整数字段(数字或字符串都认);没有/解析不出 ⇒ 0。
// 用于 429 体里的 `retryAfterSeconds`(Retry-After 头被剥掉时的冗余路径)。
func jsonIntField(body []byte, key string) int {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return 0
	}
	return int(rawInt64(top[key]))
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

// MapErrorText 把一次失败响应翻成可读中文:**HTTP nnn + 中文语义 + [code] + 服务端 message**。
//
// 与桌面端 mapErrorText 同形,但**不把响应体原文**当作消息透出:message 只取错误包络里的
// message 字段(服务端契约字段),不会把任意响应体抄进 UI/日志。
func MapErrorText(status int, body []byte) string {
	code, message := EnvelopeOf(body)
	out := fmt.Sprintf("HTTP %d %s", status, StatusText(status))
	if status == 0 {
		out = "网络不可达"
	}
	if code != "" {
		out += " [" + code + "]"
	}
	if message != "" {
		out += ":" + message
	}
	return out
}

// EnvelopeOf 解析错误包络 {"error":{"code","message"}}:兼容顶层 code/message 与
// `error` 为字符串的形态。返回 code/message(都可能为空)。
func EnvelopeOf(body []byte) (code, message string) {
	if len(body) == 0 {
		return "", ""
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return "", ""
	}
	if raw, ok := top["error"]; ok {
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(raw, &inner); err == nil {
			code = rawString(inner["code"])
			message = rawString(inner["message"])
		} else {
			message = rawString(raw) // error 为字符串的形态
		}
	}
	if message == "" {
		message = rawString(top["message"])
	}
	if code == "" {
		code = rawString(top["code"])
	}
	return code, message
}

// ---------------------------------------------------------------------------
// 404 的两种含义(桌面端 cloudPathWithoutQuery/cloudIsKnownPath/cloudNotFoundText 的 Go 形态)
// ---------------------------------------------------------------------------

// knownPathPrefixes 是客户端会调用的**已知端点前缀**并集(B2 §4 表的前缀;B2 §3 的
// "已知路径"判据)。只列前缀,`{id}` 段不展开。
var knownPathPrefixes = []string{
	PathAuthToken, PathAuthRefresh, PathAuthLogout,
	PathMe, PathHealthDetail,
	PathBackups, // 覆盖 /backups、/backups/{id} 与全部子路径
	PathHealth,
}

// PathWithoutQuery 剥掉 scheme+authority 与 query/fragment,只留路径。
func PathWithoutQuery(pathOrFullURL string) string {
	p := pathOrFullURL
	if i := strings.Index(p, "://"); i >= 0 {
		rest := p[i+3:]
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			p = rest[slash:]
		} else {
			p = "/"
		}
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	return p
}

// IsKnownPath 判断路径是否属于客户端会调用的已知端点集合。
func IsKnownPath(pathNoQuery string) bool {
	for _, prefix := range knownPathPrefixes {
		if strings.HasPrefix(pathNoQuery, prefix) {
			return true
		}
	}
	return false
}

// KnownPathIsItemScoped 判断一个已知路径是否**绑定到具体某一份备份**(`/api/v1/backups/{id}…`)。
//
// 为什么需要它:服务端的 404 有两种含义,而它们的**包络形状不同**:
//
//	① 未知路径 / 跨域(配错基址):代码 `not_found`,message **`未知路径：<path>`**
//	   (api/router.go:276、hosts.go:442-457);
//	② 这一份备份不存在:不存在 / 不是你的 / 正在删除 / 已删除 —— 代码 `not_found`,
//	   message **`备份不存在`**(service.go:1925-1932 的 `owned()`)。
//
// 对 ①,"配置错误:…不在当前 …域名上"是**唯一正确**的指路;对 ②,同一句话就是把用户
// 引去查域名/基址 —— 而真相是"这份备份没了"。判据只用**服务端自己的报文**
// (message 前缀),不靠路径形状猜;只有报文读不出(message 为空/不是 JSON)时才退回
// 路径形状:集合路径(`/api/v1/backups`、`/health`、auth)不存在只可能是配错;
// 带 {id} 的项路径则更可能是"这份备份没了"。
func KnownPathIsItemScoped(pathNoQuery string) bool {
	if !strings.HasPrefix(pathNoQuery, PathBackups+"/") {
		return false
	}
	rest := strings.TrimPrefix(pathNoQuery, PathBackups+"/")
	if rest == "" {
		return false
	}
	// `/api/v1/backups/{id}...`:第一段是 id(非空)。
	id := rest
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		id = rest[:i]
	}
	return id != ""
}

// IsUnknownPathEnvelope 报告这具 404 响应体是不是服务端那句"真·未知路径/跨域"
// (`未知路径：<path>`;旧的 27c0cba 版同形,router.go 与 hosts.go 都是这个码+这个前缀)。
func IsUnknownPathEnvelope(body []byte) bool {
	_, message := EnvelopeOf(body)
	return strings.Contains(message, "未知路径") || strings.Contains(message, "接口不存在")
}

// HasServerMessage 报告这具响应体里有没有**服务端自己的**报文(错误包络的 message 非空)。
//
// 为什么 404 的判据需要它:服务端的 404 一定带 `{"error":{"code","message"}}`;而**裸 404**
// (反向代理/中间层自己回的 "404 page not found"、HTML 错误页、空体)读不出 message ⇒
// 此时**不能**替服务端下结论(见 NotFoundItemUnattributedText)。
func HasServerMessage(body []byte) bool {
	_, message := EnvelopeOf(body)
	return strings.TrimSpace(message) != ""
}

// NotFoundText 给"已知路径上的 404"一句**配置错误**文案。
//
// ⚠ 只对**真·未知路径/跨域**用它(`IsUnknownPathEnvelope` 为真,或路径形状确实是
// 不存在就只能是配错的集合路径)。备份不存在的 404 请走 NotFoundItemText:把
// "这份备份没了"说成"域名配错了"会把用户引到完全错误的方向(实测:改名/卷 complete
// 撞到"备份已不存在"时,用户被指去改 Cloud.baseUrl)。
func NotFoundText(pathNoQuery string, base Base) string {
	if IsKnownPath(pathNoQuery) {
		key := "Cloud." + CfgBaseURL
		if base == BaseTransfer {
			key = "Cloud." + CfgTransferBaseURL
		}
		return "配置错误:" + pathNoQuery + " 不在当前 " +
			(baseLabel(base)) + "(" + key + ")对应的域名上" +
			"(服务端按域路由:不属于该域的端点返回 404)。"
	}
	return "接口不存在(HTTP 404)"
}

// NotFoundItemText 给"服务端明确说这一份备份不存在"的 404 一句**真话**。
//
// 服务端的 404 覆盖三种真实情形(service.go:1925-1932):记录不存在、记录不属于当前账号、
// 记录正在删除(`deleting` 对外一律"不存在")。它不是配置问题,重试也不会变。
//
// ⚠ 只有**读到了服务端自己的报文**时才用它(即 HasServerMessage 为真)。报文读不出时两种
// 可能同样成立,必须走 NotFoundItemUnattributedText —— 不然就会把"服务地址配错了"的用户
// 引去刷新备份列表、反复重试(2026-09-24 独立复核 item 2)。
func NotFoundItemText(pathNoQuery string) string {
	return "HTTP 404 未找到 [not_found]:这份备份在云端**不再存在**" +
		"(" + pathNoQuery + ")" +
		"—— 可能已被删除、正在删除,或不属于当前登录的账号。" +
		"请刷新备份列表;若它应该还在,请稍后重试或联系服务端管理员。"
}

// NotFoundItemUnattributedText 给"项路径上的 404、但**读不到服务端报文**"一句**两可**的文案。
//
// 为什么不能只说"这份备份没了":没有服务端报文时,404 有两种同样真实的来源 ——
//
//	① 备份确实没了:删除中/已删除/不属于本账号(service.go:1925-1932 的 `owned()`);
//	② 服务地址配错了:请求被发到不提供云存档端点的域名(或反代)上,由中间层回了一具**裸 404**
//	   —— 没有 `{"error":{...}}` 包络 ⇒ message 读不出来,与 ① 在报文层面**无法区分**。
//
// 只报 ① 会把 ② 的用户引去刷新列表/重试;只报 ② 会把 ① 的用户引去改配置。所以两条路都写出来,
// 并给出**可执行**的分辨动作(先看列表里还在不在,再看服务地址)。服务端**自己的报文**说清了是哪一种时
// (message `备份不存在` / `未知路径：<path>`),仍按报文精确归因,不走本函数。
func NotFoundItemUnattributedText(pathNoQuery string) string {
	return "HTTP 404 未找到 [not_found]:服务端没有给出原因说明,可能是这份备份在云端" +
		"**不再存在**(已被删除、正在删除,或不属于当前登录的账号),也可能是**服务地址配错了**" +
		"(当前配置的账号基址/传输基址指向的不是这台云存档服务端,请求被中间层以 404 挡下)。" +
		"请先刷新备份列表确认这份备份是否还在;若列表里还看得到它," +
		"请检查云存档设置里的服务地址(账号基址 Cloud.baseUrl、传输基址 Cloud.transferBaseUrl)" +
		"是否填对。(" + pathNoQuery + ")"
}

func baseLabel(base Base) string {
	if base == BaseTransfer {
		return "传输基址"
	}
	return "账号基址"
}

// ---------------------------------------------------------------------------
// 状态码宽容集合(B2 §7.9:不要假定 200)
// ---------------------------------------------------------------------------

// InitSucceeded:POST /backups 与 parts/{i}/init 接受 200 与 201。
func InitSucceeded(status int) bool { return status == 200 || status == 201 }

// PutSucceeded:PUT …/content 接受 200/201/204。
func PutSucceeded(status int) bool { return status == 200 || status == 201 || status == 204 }

// PatchSucceeded:PATCH …/backups/{id} 接受 200/204。
func PatchSucceeded(status int) bool { return status == 200 || status == 204 }

// DeleteSucceeded:DELETE …/backups/{id} 接受 200/202/204,**404 也算成功**(幂等)。
func DeleteSucceeded(status int) bool {
	return status == 200 || status == 202 || status == 204 || status == 404
}

// ---------------------------------------------------------------------------
// 账号层(account 域):唯一凭据签发口 / 续期 / 登出 / 配额
// ---------------------------------------------------------------------------

// AuthResult 是 /auth/token 与 /auth/refresh 的统一解析结果(两处结构相同)。
type AuthResult struct {
	OK          bool
	Token       string
	UserID      string
	ExpiresAtMS int64
	IsNew       bool
	Status      int
	Error       string
}

// ExchangeAuthCode 用一次性授权码换令牌(POST /api/v1/auth/token,**A 域**)。
//
// 请求体**恰好 4 个键**:code / codeVerifier / redirectUri / clientId(camelCase,
// **没有 state**);redirectUri 与 clientId 必须与签发时**逐字节相同**。
//
// ⚠ 授权码 **TTL ≤ 60s 且一次性**:服务端"先消耗再校验"⇒ **失败后绝不自动重试**
// (本函数只发一次请求,任何失败都直接返回;重来只能由用户手工发起 —— 重新点「浏览器登录」,
// 或把同一个登录链接换来的**新**码再粘一次;同一个码再粘只会再发一次注定失败的请求,
// 不可能换来第二张令牌,见 paste.go 的 maxPasteAttempts)。
func (c *Client) ExchangeAuthCode(ctx context.Context, code, verifier, redirectURI, clientID string) AuthResult {
	if strings.TrimSpace(code) == "" {
		return AuthResult{Error: "浏览器没有返回登录凭据,已中止。请重新点击「浏览器登录」。"}
	}
	if strings.TrimSpace(verifier) == "" {
		return AuthResult{Error: "本机登录会话已失效,请重新点击「浏览器登录」。"}
	}
	if strings.TrimSpace(redirectURI) == "" {
		return AuthResult{Error: "回调地址缺失"}
	}
	if strings.TrimSpace(clientID) == "" {
		return AuthResult{Error: "客户端标识缺失(Cloud.clientId)"}
	}
	// body 里**没有** state —— 服务端不校验 state,它由客户端自己在回调处校验。
	payload, err := json.Marshal(map[string]string{
		"code":         code,
		"codeVerifier": verifier,
		"redirectUri":  redirectURI, // 逐字节原样,不许重新序列化
		"clientId":     clientID,
	})
	if err != nil {
		return AuthResult{Error: "请求体序列化失败"}
	}
	resp := c.Do(ctx, http.MethodPost, BaseAccount, PathAuthToken, "", payload, nil, "", 0)
	return c.parseAuthExchange(resp)
}

// parseAuthExchange 处理 /auth/token 失败文案(桌面端 exchangeAuthCode 的分支)。
func (c *Client) parseAuthExchange(resp Response) AuthResult {
	if !resp.OK() {
		code := resp.ErrorCode()
		if resp.Status == 0 {
			// 码**还没被消耗**(请求没到服务端)⇒ 文案沿用网络层;仍要求重开流程。
			msg := "网络请求失败"
			if resp.Err != nil {
				msg = "网络请求失败: " + resp.Err.Error()
			}
			return AuthResult{Status: 0, Error: msg}
		}
		switch resp.Status {
		case 400:
			if code == "invalid_grant" {
				return AuthResult{Status: 400,
					Error: "登录失败(授权码无效、已使用或已过期),请重新点击「浏览器登录」。 [invalid_grant]"}
			}
		case 429:
			text := "登录请求过于频繁,请稍后重试。 [ratelimit_token]"
			if resp.RetryAfterSec > 0 {
				text += fmt.Sprintf("(建议等待 %d 秒)", resp.RetryAfterSec)
			}
			return AuthResult{Status: 429, Error: text}
		case 404:
			if msg := NotFoundText(PathAuthToken, BaseAccount); strings.Contains(msg, "配置错误") {
				return AuthResult{Status: 404, Error: msg}
			}
			return AuthResult{Status: 404,
				Error: "配置错误:登录接口不在当前服务端地址对应的域名上(Cloud.baseUrl 可能配错)。"}
		case 500:
			return AuthResult{Status: 500, Error: "服务端内部错误,请稍后重试。"}
		}
		return AuthResult{Status: resp.Status, Error: MapErrorText(resp.Status, resp.Body)}
	}
	return parseAuthPayload(resp.Body, resp.Status)
}

// parseAuthPayload 是登录类响应的统一解析(login / refresh 结构相同)。
func parseAuthPayload(body []byte, status int) AuthResult {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return AuthResult{Status: status,
			Error: "服务端响应不是 JSON 对象(" + MapErrorText(status, body) + ")"}
	}
	if _, ok := m["token"]; !ok {
		return AuthResult{Status: status,
			Error: "服务端响应缺少 token 字段(" + MapErrorText(status, body) + ")"}
	}
	token := rawString(m["token"])
	if token == "" {
		return AuthResult{Status: status,
			Error: "服务端返回的 token 为空(" + MapErrorText(status, body) + ")"}
	}
	return AuthResult{
		OK:          true,
		Token:       token,
		UserID:      rawString(m["userId"]),
		IsNew:       rawBool(m["isNew"]),
		ExpiresAtMS: ParseRFC3339MS(rawString(m["expiresAt"])),
		Status:      status,
	}
}

// RefreshToken 滑动续期(POST /api/v1/auth/refresh,**Bearer,无体**)。
// 契约:返回**同一个** token,expiresAt 是 RFC3339(UTC)⇒ 调用方必须兼容"token 没变"。
func (c *Client) RefreshToken(ctx context.Context, token string) AuthResult {
	if strings.TrimSpace(token) == "" {
		return AuthResult{Error: "未登录(缺少 token)"}
	}
	resp := c.Do(ctx, http.MethodPost, BaseAccount, PathAuthRefresh, token, nil, nil, "", 0)
	if !resp.OK() {
		return AuthResult{Status: resp.Status, Error: respErrorText(resp, PathAuthRefresh, BaseAccount)}
	}
	return parseAuthPayload(resp.Body, resp.Status)
}

// Logout 服务端登出(POST /api/v1/auth/logout,Bearer,无体)。
// 返回服务端是否确认撤销 —— **本地凭据的清理由调用方无条件执行**(登出即删)。
func (c *Client) Logout(ctx context.Context, token string) (serverOK bool, err error) {
	if strings.TrimSpace(token) == "" {
		return false, nil
	}
	resp := c.Do(ctx, http.MethodPost, BaseAccount, PathAuthLogout, token, nil, nil, "", 0)
	if !resp.OK() {
		return false, errors.New(respErrorText(resp, PathAuthLogout, BaseAccount))
	}
	return true, nil
}

// MeInfo 是 GET /api/v1/me 的结果(后端 §4 #4)。
type MeInfo struct {
	OK           bool
	UserID       string
	PhoneMasked  string
	QuotaBytes   int64
	UsedBytes    int64
	BackupCount  int
	TrashedBytes int64
	// 后 4 键仅"每日下载限额启用"时**恒在**(含 0);限额关闭时整体缺席 ⇒ 用指针区分。
	DownloadsToday     *int
	DownloadDailyLimit *int
	DownloadsRemaining *int
	DownloadsResetAt   string
	Status             int
	Error              string
}

// FetchMe 拉配额/账号概览(GET /api/v1/me,Bearer)。
// 必需键 `userId`(缺 ⇒ 响应非法);其余缺省 0/空。
func (c *Client) FetchMe(ctx context.Context, token string) MeInfo {
	if strings.TrimSpace(token) == "" {
		return MeInfo{Error: "未登录(缺少 token)"}
	}
	resp := c.Do(ctx, http.MethodGet, BaseAccount, PathMe, token, nil, nil, "", 0)
	if !resp.OK() {
		return MeInfo{Status: resp.Status, Error: respErrorText(resp, PathMe, BaseAccount)}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &m); err != nil {
		return MeInfo{Status: resp.Status,
			Error: fmt.Sprintf("服务端响应不是 JSON 对象(HTTP %d)", resp.Status)}
	}
	if _, ok := m["userId"]; !ok {
		return MeInfo{Status: resp.Status,
			Error: fmt.Sprintf("服务端响应缺少 userId 字段(HTTP %d)", resp.Status)}
	}
	return MeInfo{
		OK:                 true,
		UserID:             rawString(m["userId"]),
		PhoneMasked:        rawString(m["phoneMasked"]),
		QuotaBytes:         rawInt64(m["quotaBytes"]),
		UsedBytes:          rawInt64(m["usedBytes"]),
		TrashedBytes:       rawInt64(m["trashedBytes"]),
		BackupCount:        int(rawInt64(m["backupCount"])),
		DownloadsToday:     rawIntPtr(m["downloadsToday"]),
		DownloadDailyLimit: rawIntPtr(m["downloadDailyLimit"]),
		DownloadsRemaining: rawIntPtr(m["downloadsRemaining"]),
		DownloadsResetAt:   rawString(m["downloadsResetAt"]),
		Status:             resp.Status,
	}
}

// ErrorTextFor 是 respErrorText 的**导出形态**:调用方用 client.Do 直接发请求时,
// 必须把**真实路径**(例如 /api/v1/backups/{id},不是裸的集合常量)与**真正用的基址**
// 传进来,才能得到"配错域"的正确文案(B2 §12.5)。
func ErrorTextFor(resp Response, path string, base Base) string {
	return respErrorText(resp, path, base)
}

// respErrorText 是通用失败文案:已知路径 404 ⇒ 配置错误(B2 §12.5);其余 ⇒ HTTP + code。
//
// 404 的三条分支(见 KnownPathIsItemScoped 与 NotFoundItemUnattributedText 的说明):
//   - 报文说"未知路径/接口不存在" ⇒ 配置错误(真·未知路径;服务端对跨域与未知路径同形);
//   - 项路径且**读到了**报文(如"备份不存在") ⇒ 这份备份没了(NotFoundItemText);
//   - 项路径但**读不出报文**(裸 404:反代自己回的 / 不是 JSON / 空体)⇒ 两可
//     (NotFoundItemUnattributedText:"备份没了"与"服务地址配错"都写出来,不再只报一种);
//   - 集合路径(非项路径)读不出报文 ⇒ 按配置错误(集合端点不存在只可能是配错)。
func respErrorText(resp Response, path string, base Base) string {
	if resp.Status == 0 {
		if resp.Err != nil {
			return "网络请求失败: " + resp.Err.Error()
		}
		return "网络请求失败"
	}
	if resp.Status == 404 {
		pathNoQuery := PathWithoutQuery(path)
		if !IsKnownPath(pathNoQuery) {
			return NotFoundText(pathNoQuery, base)
		}
		if IsUnknownPathEnvelope(resp.Body) {
			return NotFoundText(pathNoQuery, base)
		}
		if KnownPathIsItemScoped(pathNoQuery) {
			if !HasServerMessage(resp.Body) {
				// 没有服务端报文 ⇒ **不许**替它下结论(2026-09-24 独立复核 item 2)。
				return NotFoundItemUnattributedText(pathNoQuery)
			}
			return NotFoundItemText(pathNoQuery)
		}
		return NotFoundText(pathNoQuery, base)
	}
	return MapErrorText(resp.Status, resp.Body)
}

func rawBool(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	return false
}

func rawInt64(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int64(f)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

func rawIntPtr(raw json.RawMessage) *int {
	if len(raw) == 0 {
		return nil
	}
	v := int(rawInt64(raw))
	return &v
}

// ParseRFC3339MS 把 RFC3339(带小数秒 / ±HH:MM 偏移都接受)折成 epoch 毫秒;
// 解析不了返回 0 = "到期时间未知"(调用方按"本地仍持有凭据"处理,不据此判死)。
func ParseRFC3339MS(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli()
	}
	return 0
}

// ---------------------------------------------------------------------------
// AI 凭据端点(B2 §5.6 / A1 / A2)
// ---------------------------------------------------------------------------

// AiCredential 是 `POST {account}/api/ai/{credential,anon-credential}` 的契约键。
//
//	POST https://<account 域>/api/ai/credential        Authorization: Bearer <通行证 token>
//	POST https://<account 域>/api/ai/anon-credential   **没有任何 Authorization 头**
//	(两条都是无请求体 / POST)
//	200 → {ok,anonymous,day,userId,baseUrl,model,virtualKey,grantedYuan,remainingYuan,
//	       percentRemaining,exhausted,state,pool,blocked,notice,noticeText}
//	                                                     ← **16 键,全部恒存在**
//	4xx/5xx → {ok:false,error:"<code>"}                   ← error 是**字符串**
//
// 为什么是 POST:每用户一把虚拟 Key,**首次调用即开通**(有副作用)⇒ 不能被任何预取/缓存碰到。
//
// VirtualKey **是秘密**:绝不进日志、绝不进 HTTP 响应(只在进程内交给 AI 侧)。
//
// 16 键契约的真相在服务端 `server/utils/ai/credential.ts:238-303`(buildCredentialPayload
// 无条件写满 16 键;handler 头注释 `credential.post.ts:6-14` 是同一张表)。
// 演进:9 键(初版)→ 14 键(服务端 5d15c85 加 state/pool/blocked/notice/noticeText)
// → **16 键**(服务端 bef6164 加 `anonymous`/`day`,匿名池)。旧部署只回前面几键
// ⇒ 本结构体后面的项在旧部署下是零值(空串/false),判据见 aipolicy.go。
type AiCredential struct {
	OK               bool    `json:"ok"`
	UserID           string  `json:"userId"`
	BaseURL          string  `json:"baseUrl"`
	Model            string  `json:"model"`
	VirtualKey       string  `json:"virtualKey"`
	GrantedYuan      float64 `json:"grantedYuan"`
	RemainingYuan    float64 `json:"remainingYuan"`
	PercentRemaining int     `json:"percentRemaining"`
	Exhausted        bool    `json:"exhausted"`

	// ---- 以下 7 键是 14→16 键契约的后半段(旧部署不下发;零值 = "没这一项")----
	//
	// Anonymous 这一份是**免登录公共池**凭据(而不是账号凭据)。它的额度是**多人共享**的
	// 那一份,所以"额度用完"**不是**这个用户自己的额度用完(见 AiQuotaExhausted 的
	// 第一行早退;桌面 CCGSLAiAccount.h 的 aiQuotaExhausted 同一条)。
	//
	// ⚠ **模式位由文件/请求路径定死,不由响应体定死**(桌面 `CCGSLAiAccount.cpp:270,296`:
	// 「匿名文件只能给出匿名凭据」):读池子文件 ⇒ true,读账号文件/账号响应 ⇒ 不信任
	// 载荷里的 `anonymous:true`,一律当账号凭据。
	Anonymous bool `json:"anonymous"`
	// Day 是服务端算出来的"今天是哪一天"(Asia/Shanghai,`YYYY-MM-DD`;账号包络里是 null)。
	// **客户端只把它当诊断信息**:不做任何跨天推导 —— 时区算术放在服务端一处,客户端只通过
	// 402 发现"手上这份凭据已经不认了"(桌面 wire::kDay 的注释同口径)。
	Day string `json:"day"`
	// State `ready | exhausted | service_degraded`;空串 ⇒ 旧 9 键部署
	// (只有这时 AiQuotaExhausted 才退回旧的金额兜底)。
	State string `json:"state"`
	// Pool `ok | low | dry | unknown` —— 只给等级,**绝不给金额**(运营方余额不是客户的事)。
	// low = 仅预警(不拦);dry = 不可用(blocked:true,但用户自己的额度**还在**);
	// unknown = 服务端探针坏了,**故意**不等于 dry ⇒ 当可用处理,绝不能显示成"服务挂了"。
	Pool string `json:"pool"`
	// Blocked 服务端原文:"TRUE when the client must not send an AI call at all.
	// The single branch field."(`credential.ts:112-113`)—— 硬闸门,不是提示。
	Blocked bool `json:"blocked"`
	// Notice `trial_quota_exhausted | upstream_pool_low | upstream_pool_dry`;空串 = 无。
	Notice string `json:"notice"`
	// NoticeText 服务端逐字中文句子(不只 exhausted 时有 —— dry/low 也有;
	// 服务端接口注释 `credential.ts:116-117` 写"只有 exhausted 才有",那是注释与实现不符)。
	NoticeText string `json:"noticeText"`

	// PercentFromServer 记录 `percentRemaining` 是**服务端下发**的(而非本地兜底算的)。
	//
	// 非秘密(bool),随凭据缓存一起落盘:重启后仍用服务端口径,不会退回截断值。
	// 为什么需要它:`percentRemaining` 的合法值可以是 0 ⇒ 用"值是否为 0"无法表达"有没有下发"。
	PercentFromServer bool `json:"percentFromServer,omitempty"`
}

// AiAccount 是本机缓存的 AI 凭据:16 个契约字段 + 取值时刻 + 百分比来源标记
// (后两者是 Linux 附加项,不参与鉴权决策)。
//
// **落盘口径(P1 决策)**:落 16 个契约字段里的**非秘密状态**
// (anonymous/day/state/pool/blocked/notice/noticeText/percentRemaining/percentFromServer
// 以及 baseUrl/model/grantedYuan/remainingYuan/userId/exhausted);
// `virtualKey` 与修复前**完全一样**照落(本机使用凭据的必需品:文件 0600、原子写),
// 但任何 `/api/**` 响应体里都不出现它(秘密只在进程内交给 AI 侧)。
//
// ⚠ 两个文件(账号 / 免登录公共池)各自只放自己那一份;**模式位由文件定死**
// (见 store.go 的 aiCredentialFile 与 client.go 的 aiCredentialModeFor)。
type AiAccount struct {
	AiCredential
	FetchedAtMS int64 `json:"fetchedAtMs,omitempty"`
}

// FetchAiCredential 拉取(或首次开通)AI 凭据。bearerToken 为空 ⇒ **一个字节都不发**;
// 429 冷却期内也 ⇒ **一个字节都不发**(见 aierrors.go 的 aiCredentialCooldown)。
//
// ⚠ 本函数是**账号**那条路(要 bearer);免登录公共池走 FetchAnonAiCredential。
// 因此这里的"需要登录"只是**这条入口**的性质,不是"AI 需要登录"(用户没登录也能用池子);
// 文案按这个口径写,别让读者以为整个 AI 功能都要登录。
//
// 失败**不影响**登录成功(调用方决定是否记日志)。
func (c *Client) FetchAiCredential(ctx context.Context, bearerToken string) (AiAccount, error) {
	token := strings.TrimSpace(bearerToken)
	if token == "" {
		return AiAccount{}, errors.New(
			"这条入口使用 CCGSL 通行证账号凭据,需先登录通行证;未登录也可以使用免登录公共体验额度")
	}
	// 限流冷却:服务端 429 过我们、且还没到它要求的时刻 ⇒ 直接复用同一句话,不再打它一次。
	// (修复前这里会立刻重发:自己把限流桶打得更满、用户还看不到"要等多久"。)
	if wait, cooling := c.aiCredentialCooldown(); cooling {
		waitSec := int(wait/time.Second) + 1 // 向上取整,绝不告诉用户"可以试了"却还在冷却
		reason, _ := aiCredentialFailureText(429, AiErrRateLimited, waitSec)
		// 这里的 waitSec 取自**本机正在执行的冷却**(它本来就是折算后的值,不是服务端原话),
		// 所以字段语义与 aiCredentialRateLimited 一致:报的秒数 = 本机还会挡多久(向上取整)。
		return AiAccount{}, &AiCredentialError{
			Status: 429, Code: AiErrRateLimited, RetryAfterSec: waitSec,
			Reason: reason + "(本机正在冷却,本次未发送请求)",
		}
	}
	// jsonBody 为空 ⇒ 不带请求体。归属显式声明为 account 基址。
	resp := c.Do(ctx, http.MethodPost, BaseAccount, PathAICredential, token, nil, nil, "", 0)
	if !resp.OK() {
		return AiAccount{}, c.aiCredentialFailure(resp)
	}
	var acct AiAccount
	if err := json.Unmarshal(resp.Body, &acct); err != nil {
		return AiAccount{}, errors.New("官方 AI 服务返回内容无法解析")
	}
	// ok:false 也是失败(契约里 4xx/5xx 用 ok:false;200+ok:false 视为失败更安全)。
	if !acct.OK {
		return AiAccount{}, errors.New("官方 AI 服务未下发凭据(ok=false)")
	}
	if strings.TrimSpace(acct.VirtualKey) == "" {
		// 200 但没有凭据 = 契约不成立。宁可当失败,也不让上层拿着空 Key 去发请求
		// (那会表现为"请求失败:模型接口错误: Authentication Fails")。
		return AiAccount{}, errors.New("官方 AI 服务未下发凭据(请稍后重试或联系客服)")
	}
	// 百分比:**服务端下发的值优先**(服务端权威,原样透出);只有旧 9 键部署才本地兜底,
	// 且兜底与服务的 Math.round 同口径(见 aipolicy.go 的 AiPercentRemaining)。
	acct.PercentFromServer = jsonHasKey(resp.Body, "percentRemaining")
	if !acct.PercentFromServer {
		acct.PercentRemaining = AiPercentRemaining(acct.GrantedYuan, acct.RemainingYuan)
	}
	// 模式位**按请求路径定死**:账号端点即使下发 anonymous:true 也只当账号凭据
	// (桌面 saveToFile/loadFromFile 的「模式位由文件决定,不由入参/密文决定」同一口径)。
	acct.Anonymous = aiCredentialModeFor(false, acct.Anonymous)
	acct.FetchedAtMS = c.now().UnixMilli()
	return acct, nil
}

// FetchAnonAiCredential 拉取**免登录公共池**凭据(POST /api/ai/anon-credential)。
//
// ★ 与 FetchAiCredential 的**唯一**区别,也正是这个函数必须单独存在的原因:
//   - **不带任何 Authorization 头**。本函数没有 bearer 参数 —— 它**不可能**被误传一张
//     通行证令牌(桌面 fetchAnonAiCredential 传空 bearer 给 cloud::apiRequest,靠的是
//     那条函数的"空 ⇒ 不加头"约定;Go 这边把参数整个去掉,把约定变成类型级事实)。
//     带令牌的后果不是"多一个头":服务端会把请求当**账号**分支处理,公共池永远到不了。
//   - 所以这里**不检查**"有没有登录"、**不检查** token 是否为空:
//     "没登录"恰恰是这条路径的唯一合法前提。
//
// 返回的凭据 `Anonymous` 恒为 true —— 强制置位,不管服务端有没有下发这个键
// (桌面 :75「把池子 Key 当成账号凭据才是危险的那一侧」)。
//
// 429 冷却闸(aiCredentialCooldown)**不适用**于本路径:那是"账号端点被限流"的状态,
// 而匿名路径有自己的 per-IP 桶(`NUXT_AI_ANON_PER_MIN`)。拿账号的冷却去挡池子会把
// 一个与用户无关的 429 传播成"免登录体验也不可用"(桌面同样不复用它)。
func (c *Client) FetchAnonAiCredential(ctx context.Context) (AiAccount, error) {
	// 显式空 token:这是本路径的**契约**(见上),不是笔误。
	resp := c.Do(ctx, http.MethodPost, BaseAccount, PathAIAnonCredential, "", nil, nil, "", 0)
	if !resp.OK() {
		return AiAccount{}, c.aiAnonCredentialFailure(resp)
	}
	var acct AiAccount
	if err := json.Unmarshal(resp.Body, &acct); err != nil {
		return AiAccount{}, errors.New("官方 AI 服务返回内容无法解析")
	}
	if !acct.OK {
		return AiAccount{}, errors.New("官方 AI 服务未下发凭据(ok=false)")
	}
	if strings.TrimSpace(acct.VirtualKey) == "" {
		return AiAccount{}, errors.New("官方 AI 服务未下发凭据(请稍后重试或联系客服)")
	}
	acct.PercentFromServer = jsonHasKey(resp.Body, "percentRemaining")
	if !acct.PercentFromServer {
		acct.PercentRemaining = AiPercentRemaining(acct.GrantedYuan, acct.RemainingYuan)
	}
	// ★ 强制 anonymous=true:这条路径的语义就是"公共池",服务端漏发这个键也不改语义
	// (反过来说,把池子 Key 当账号凭据是危险的那一侧)。
	acct.Anonymous = true
	acct.FetchedAtMS = c.now().UnixMilli()
	return acct, nil
}

// aiCredentialModeFor 是"这份凭据属于哪个模式"的**唯一折算口**。
//
// 规则(桌面 CCGSLAiAccount.cpp:270/296 同口径):
//   - `poolRequest`(这条响应来自池子的请求路径 / 这个文件是池子文件)⇒ true;
//   - 否则**不接受**载荷里的 anonymous:true ⇒ false。
//
// 为什么"不信载荷":服务端只要回一个字段就能把账号凭据标成池子凭据,而池子凭据的判据
// 是**更宽松**的(不拦新对话、额度永远不算"用尽")⇒ 那是一条由远端控制的闸门绕过。
// 方向只有宽松的一侧被关闭:`anonymous:true` 只在我们**自己**走池子路径时才成立。
func aiCredentialModeFor(poolRequest bool, fromWire bool) bool {
	if poolRequest {
		return true
	}
	_ = fromWire // 显式吞掉:这个入参故意不参与判定(见上面的理由)
	return false
}

// aiCredentialFailure 把本端点的一次失败翻成 *AiCredentialError(机器码 + 中文 + 等待秒数)。
//
// 分支顺序:网络(0)→ 401(服务端在这一步只给 code,文案必须自己给)→ 429(等多久)→
// 已认识的 code(逐码不同文案)→ 其余走仓内既有通用文案(不认识的形态不外泄原文)。
func (c *Client) aiCredentialFailure(resp Response) error {
	code := resp.ErrorCode()
	if resp.Status == 0 {
		msg := "无法连接 CCGSL 账号服务(网络不通或超时),请稍后重试"
		if resp.Err != nil {
			msg += ":" + resp.Err.Error()
		}
		return &AiCredentialError{Status: 0, Code: code, Reason: msg}
	}
	if resp.Status == 429 || code == AiErrRateLimited {
		return c.aiCredentialRateLimited(resp) // 429 要顺带记冷却,不能只给文案
	}
	if text, known := aiCredentialFailureText(resp.Status, code, 0); known {
		return &AiCredentialError{Status: resp.Status, Code: code, Reason: text}
	}
	return &AiCredentialError{Status: resp.Status, Code: code,
		Reason: respErrorText(resp, PathAICredential, BaseAccount)}
}

// aiAnonCredentialFailure 是**免登录公共池路径**的失败折算(与账号路径共用
// aiCredentialFailureText 的词表,差别只在两处:不记账号冷却、401 另有措辞)。
//
// 401 为什么特殊:这条路径**不带** bearer,服务端按契约只在该路由"显式拒绝匿名"时才回
// 401 —— 对客户端而言那是"这条入口的账号侧出了问题",说"登录状态已失效"是错的
// (用户可能压根没登录)。桌面把它与 ai_unavailable 归成 Unavailable 一类。
func (c *Client) aiAnonCredentialFailure(resp Response) error {
	code := resp.ErrorCode()
	if resp.Status == 0 {
		msg := "无法连接 CCGSL 账号服务(网络不通或超时),请稍后重试"
		if resp.Err != nil {
			msg += ":" + resp.Err.Error()
		}
		return &AiCredentialError{Status: 0, Code: code, Reason: msg}
	}
	if resp.Status == 429 || code == AiErrRateLimited {
		// 不记账号冷却(见 FetchAnonAiCredential 的注释),但仍给出"等多久"的文案。
		wait := resp.RetryAfterSec
		if wait <= 0 {
			wait = jsonIntField(resp.Body, "retryAfterSeconds")
		}
		if wait <= 0 {
			wait = aiCredentialDefaultRetryAfterSec
		}
		text, _ := aiCredentialFailureText(429, AiErrRateLimited, wait)
		return &AiCredentialError{Status: 429, Code: AiErrRateLimited,
			RetryAfterSec: AiCredentialEnforcedWaitSec(wait), Reason: text}
	}
	if text, known := aiCredentialFailureText(resp.Status, code, 0); known {
		if code == AiErrUnauthorized {
			text = "免登录体验凭据被账号服务拒绝(这条入口当前不可用),请稍后重试或登录 CCGSL 通行证。" +
				aiCodeSuffix(code)
		}
		return &AiCredentialError{Status: resp.Status, Code: code, Reason: text}
	}
	return &AiCredentialError{Status: resp.Status, Code: code,
		Reason: respErrorText(resp, PathAIAnonCredential, BaseAccount)}
}

// aiCredentialRateLimited 处理 429:先取服务端要求的等待时长(Retry-After 头优先,
// 头的缺失/被中间层剥掉时退回体里的 retryAfterSeconds),记下冷却,再给带秒数的文案。
//
// 暴露给调用方的 `RetryAfterSec` **只放折算后的执行值**(AiCredentialEnforcedWaitSec):
// 服务端的原始值可能是 99999 这种本机根本不会执行的数(冷却上限 300 秒)⇒ 原样放进结构体
// 等于给"按本字段排期"的调用方埋一个错的时刻(2026-09-24 独立复核 item 3)。
// 原始值在 `Response.RetryAfterSec` 那一层仍然拿得到,本层的契约是"本机实际会挡多久"。
func (c *Client) aiCredentialRateLimited(resp Response) error {
	code := resp.ErrorCode()
	if code == "" {
		code = AiErrRateLimited
	}
	wait := resp.RetryAfterSec
	if wait <= 0 {
		// 冗余路径(修复前只认头):HTTP/2 转发或某些代理会剥掉 Retry-After。
		wait = jsonIntField(resp.Body, "retryAfterSeconds")
	}
	if wait <= 0 {
		wait = aiCredentialDefaultRetryAfterSec
	}
	c.noteAiCredentialRateLimit(wait)
	text, _ := aiCredentialFailureText(429, code, wait)
	return &AiCredentialError{Status: 429, Code: code,
		RetryAfterSec: AiCredentialEnforcedWaitSec(wait), Reason: text}
}

// ---------------------------------------------------------------------------
// 云存档目录(B2 §4 #7–#19):本批次只做**客户端封装 + 状态码宽容集合**,
// 上传/下载状态机属于云存档批次。放在这里是为了让"两个域的分工"只有一个实现。
// ---------------------------------------------------------------------------

// HealthInfo 是 GET /health(**根路径,无鉴权**)的公开面白名单(B2 §4.1:只有 6 键)。
type HealthInfo struct {
	OK             bool
	MaxFileBytes   int64
	PartBytes      int64
	MaxParts       int
	MaxBackupBytes int64
	PartsSupported bool
	LowSpace       bool
	Status         int
	Error          string
	// RateLimited / RetryAfterSec 把"这个端点是**免鉴权**的 per-IP 限流口"这件事记下来
	// (server api/router.go:356-363:429 `ratelimit_health` + `Retry-After: 10`,默认 60/min)。
	// 它与"网络不通/服务端版本不兼容"是**完全不同**的原因,调用方必须分开说话。
	RateLimited   bool
	RetryAfterSec int
	// Code 是失败包络里的机器码(诊断/文案用;成功时为空)。
	Code string
}

// FetchHealth 能力探测。字段允许直接挂顶层(storage 缺省时也能读到)。
// **缺 storage 容量字段 ⇒ fail-closed**:调用方(上传路径)必须中止,一个上传请求都不发。
func (c *Client) FetchHealth(ctx context.Context) HealthInfo {
	resp := c.Do(ctx, http.MethodGet, BaseAccount, PathHealth, "", nil, nil, "", 0)
	out := HealthInfo{Status: resp.Status}
	if !resp.OK() {
		code, _ := EnvelopeOf(resp.Body)
		out.Code = code
		out.Error = MapErrorText(resp.Status, resp.Body)
		out.RateLimited = resp.Status == 429 || IsRateLimitCode(code)
		out.RetryAfterSec = resp.RetryAfterSec
		if resp.Status == 0 && resp.Err != nil {
			out.Error = "网络请求失败: " + resp.Err.Error()
		}
		if out.RateLimited {
			// 原因必须是**限流**,不是"网络不可达/版本不兼容"(旧行为把两者混成一句话)。
			out.Error = HealthRateLimitText(out.RetryAfterSec)
		}
		return out
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &top); err != nil {
		out.Error = "服务端响应不是 JSON 对象"
		return out
	}
	storage := top
	if raw, ok := top["storage"]; ok {
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(raw, &inner); err == nil {
			storage = inner
		}
	}
	out.OK = true
	out.MaxFileBytes = rawInt64(storage["maxFileBytes"])
	out.PartBytes = rawInt64(storage["partBytes"])
	out.MaxParts = int(rawInt64(storage["maxParts"]))
	out.MaxBackupBytes = rawInt64(storage["maxBackupBytes"])
	out.PartsSupported = rawBool(storage["partsSupported"])
	out.LowSpace = rawBool(storage["lowSpace"])
	return out
}

// BackupSummary 是清单/详情里客户端实际读的键(B2 §4.2;只读我们认得的,其余保留在 Raw)。
type BackupSummary struct {
	ID             string
	Name           string
	Server         string
	State          string
	CreatedAt      string
	SizeBytes      int64
	SHA256         string
	UploadedBytes  int64
	UploadedSlices []int
	SliceSize      int64
	Mode           string
	Parts          []BackupPart
	// Note 是**给人看的原话**(可缺:服务端没有就空串)。
	//
	// ⚠ 真相(以服务端源码为准):`note` **只在 DELETE 回执里出现**
	// (server api/backups.go:359-365;它的语义是"远端删除是 done 还是 pending"的说明)。
	// **列表项(`GET /api/v1/backups` 的 items[])与详情都没有这个键**
	// (items[] 的键集见 api/backups.go:87-100:只有 id/name/server/sizeBytes/sha256/
	// createdAt/state/partCount/partsReady/multiPart)⇒ 这里的解析对列表/详情恒为空串,
	// 留着它只为兼容**历史假件**(仓内 mock 曾经伪造过列表 note)。
	// 纪律不变:它只是文案,不是机器令牌 —— 绝不拿 `remoteDelete` 之类的状态字段当文案回退。
	Note string
}

// BackupPart 是 parts[] 的一项。
//
// ⚠ **续传位置 = UploadedBytes + BufferedBytes**(服务端 store.go:118-121,199-201 的
// `Part.total()`;service.go:448 的 Progress 口径;逐卷 init 回执给的 `uploadedBytes` 已经是
// 这个和)。parts[] 把两者**分列**(api/backups.go:49-50 `bufferedBytes,omitempty`)⇒ 任何
// "只读 parts[].uploadedBytes 就规划续传"的路径都会把水位读**低**一个缓冲段。
// 取续传位置请用 ContinuableBytes(),不要自己加。
type BackupPart struct {
	Index         int    `json:"index"`
	SizeBytes     int64  `json:"sizeBytes"`
	SHA256        string `json:"sha256"`
	State         string `json:"state"`
	UploadedBytes int64  `json:"uploadedBytes"`
	// BufferedBytes 是"已收下但还没攒满一个后端分片、仍在服务端缓冲里"的那一段
	// (api/backups.go:50;`bufferedBytes,omitempty` ⇒ 0 时服务端不下发该键,零值语义一致)。
	BufferedBytes int64 `json:"bufferedBytes,omitempty"`
	// FileID 是该卷在存储后端上的对象 id(0 = 还没有对象)。服务端用它决定
	// "重新 init 这一卷能不能安全重置"(details.resetSupported,service.go:1073-1093;
	// parts.go:327-361 的 D3 分支)。
	FileID      int64  `json:"fileID,omitempty"`
	RemoteName  string `json:"remoteName"`
	SessionLost bool   `json:"sessionLost,omitempty"`
}

// ContinuableBytes 是这一卷**服务端已经收下的连续前缀长度** = uploadedBytes + bufferedBytes。
//
// 缺失 bufferedBytes 的旧服务端 ⇒ 该项为 0 ⇒ 本函数退化成 uploadedBytes(行为与修复前一致)。
func (p BackupPart) ContinuableBytes() int64 { return p.UploadedBytes + p.BufferedBytes }

// ListBackupsResult 是 GET /api/v1/backups?limit=200[&cursor=…] 的结果。
type ListBackupsResult struct {
	OK     bool
	Items  []BackupSummary
	Next   string
	Status int
	Error  string
}

// BackupListMaxLimit 是服务端夹取上限(B2 §4 #7:limit 最大 200,超出被夹到 200)。
const BackupListMaxLimit = 200

// ListBackups 拉清单(**A 域**)。游标是 base64.RawURLEncoding 的不透明串:
// **原样透传,不二次编解码**;缺 items ⇒ 报错(不清空本地历史)。
//
// ⚠ 服务端列表项**没有** `note`(api/backups.go:87-100),也没有 `parts[]`
// (SPEC-API.md:867 说列表给 parts[] 是**文档错**)。`note` 只在 DELETE 回执里。
func (c *Client) ListBackups(ctx context.Context, token string, limit int, cursor string) ListBackupsResult {
	if strings.TrimSpace(token) == "" {
		return ListBackupsResult{Error: "未登录(缺少 token)"}
	}
	if limit <= 0 || limit > BackupListMaxLimit {
		limit = BackupListMaxLimit
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	if cursor != "" {
		q.Set("cursor", cursor) // 原样
	}
	resp := c.Do(ctx, http.MethodGet, BaseAccount, PathBackups+"?"+q.Encode(), token, nil, nil, "", 0)
	if !resp.OK() {
		return ListBackupsResult{Status: resp.Status, Error: respErrorText(resp, PathBackups, BaseAccount)}
	}
	var m struct {
		Items []json.RawMessage `json:"items"`
		Next  string            `json:"next"`
	}
	if err := json.Unmarshal(resp.Body, &m); err != nil {
		return ListBackupsResult{Status: resp.Status, Error: "服务端响应不是 JSON 对象"}
	}
	if m.Items == nil {
		// 缺 items ⇒ **报错,不清空本地历史**。
		return ListBackupsResult{Status: resp.Status, Error: "服务端清单响应缺少 items 字段"}
	}
	out := ListBackupsResult{OK: true, Next: m.Next, Status: resp.Status}
	for _, raw := range m.Items {
		out.Items = append(out.Items, parseBackupSummary(raw))
	}
	return out
}

// FetchBackupDetail 读续传水位的**唯一权威**(GET /api/v1/backups/{id},**A 域**)。
//
// ⚠ `uploadedBytes > sizeBytes` 或 `< 0` ⇒ 调用方必须把水位与已完成分片整体归零(不信任)。
func (c *Client) FetchBackupDetail(ctx context.Context, token, id string) (BackupSummary, int, string) {
	if strings.TrimSpace(token) == "" {
		return BackupSummary{}, 0, "未登录(缺少 token)"
	}
	path := PathBackups + "/" + url.PathEscape(id)
	resp := c.Do(ctx, http.MethodGet, BaseAccount, path, token, nil, nil, "", 0)
	if !resp.OK() {
		// ⚠ 必须传**真实路径**(带 {id}):传 PathBackups 会把 404 的配置错误文案
		// 说成"裸 /api/v1/backups 不在账号域上",把用户引到错误的端点。
		return BackupSummary{}, resp.Status, respErrorText(resp, path, BaseAccount)
	}
	return parseBackupSummary(resp.Body), resp.Status, ""
}

// CreateBackup 初始化整份上传(POST /api/v1/backups,**T 域**)。接受 **200 与 201**。
//
// body 键:`server` / `name` / `sizeBytes` / `sha256` / `md5`(md5 是历史遗留字段,
// 桌面端一直发、服务端不强制 ⇒ 保留以逐字节对齐)。
func (c *Client) CreateBackup(ctx context.Context, token, server, name string, sizeBytes int64,
	sha256Hex, md5Hex string) (BackupSummary, int, string) {
	payload, _ := json.Marshal(map[string]any{
		"server": server, "name": name, "sizeBytes": sizeBytes,
		"sha256": sha256Hex, "md5": md5Hex,
	})
	resp := c.Do(ctx, http.MethodPost, BaseTransfer, PathBackups, token, payload, nil, "", 0)
	if !InitSucceeded(resp.Status) {
		return BackupSummary{}, resp.Status, respErrorText(resp, PathBackups, BaseTransfer)
	}
	if !resp.OK() {
		// 201 也是成功,但 2xx 之外(理论上到不了)按失败处理。
		return BackupSummary{}, resp.Status, respErrorText(resp, PathBackups, BaseTransfer)
	}
	summary := parseBackupSummary(resp.Body)
	if !ValidCloudID(summary.ID) {
		return BackupSummary{}, resp.Status, "服务端返回的 id 不合法(server returned invalid id)"
	}
	return summary, resp.Status, ""
}

// ValidCloudID 是桌面端 cloudSafeId 的 Go 形态:**1..64 字符,字符集 [A-Za-z0-9_-]**。
func ValidCloudID(id string) bool {
	if len(id) < 1 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

// ChunkHeaders 构造分片 PUT 的两个头(B2 §6.1,**两个都必须在线上**):
//
//	X-Chunk-Sha256: <该片字节的 sha256 小写 hex>   ← 缺 ⇒ 400 missing_chunk_sha
//	Content-Range:  bytes <first>-<last>/<total>   ← **bytes 后是空格,不是 '='**;
//	                缺/非法 ⇒ 400 `bad_content_range`(api/backups.go:385-389,527-562;
//	                历史文档/旧假件里写的 `bad_range` 是**不存在的**码名)
//
// `T`(总长)全程必须恒定。
func ChunkHeaders(first, size int, total int64, chunk []byte) map[string]string {
	sum := sha256.Sum256(chunk)
	return map[string]string{
		"X-Chunk-Sha256": hex.EncodeToString(sum[:]),
		"Content-Range":  fmt.Sprintf("bytes %d-%d/%d", first, first+size-1, total),
	}
}

// PutChunk 上传一个分片(PUT /api/v1/backups/{id}/content,**T 域**),单次尝试。
// 成功集合 200/201/204(见 PutSucceeded)。
func (c *Client) PutChunk(ctx context.Context, token, id string, first int, total int64,
	chunk []byte) Response {
	path := PathBackups + "/" + url.PathEscape(id) + "/content"
	return c.Do(ctx, http.MethodPut, BaseTransfer, path, token, chunk,
		ChunkHeaders(first, len(chunk), total, chunk), "application/octet-stream", ChunkSendTimeoutSec*time.Second)
}

// ChunkRetryOptions 是分片 PUT 的重试参数(默认 = 桌面端常量:B2 §6.4)。
type ChunkRetryOptions struct {
	// MaxAttempts 每片最多尝试次数(桌面端 kChunkRetries = 3)。
	MaxAttempts int
	// BackoffBase 指数退避起点(桌面端 1000ms)。
	BackoffBase time.Duration
	// BackoffMax 退避上限(桌面端 8000ms)。
	BackoffMax time.Duration
	// JitterPercent 抖动百分比(桌面端 25)。
	JitterPercent int
	// RetryAfterCap 服务端 Retry-After 超过它就不睡、直接放弃(桌面端 20s)。
	RetryAfterCap time.Duration
	// Sleep 可注入(测试把等待压成 0)。
	Sleep func(ctx context.Context, d time.Duration) error
}

func defaultChunkRetryOptions() ChunkRetryOptions {
	return ChunkRetryOptions{
		MaxAttempts:   3,
		BackoffBase:   time.Second,
		BackoffMax:    8 * time.Second,
		JitterPercent: 25,
		RetryAfterCap: 20 * time.Second,
		Sleep:         sleepInterruptible,
	}
}

// PutChunkWithRetry 带重试的上传(重试策略逐条照 B2 §6.4):
//
//	· 每片最多 3 次;
//	· 无 Retry-After 时指数退避 1s→2s→4s(盖 8s)+ [0,25%] 抖动;
//	· 有 Retry-After 时**完全以服务端为准**(不叠加抖动);超过 20s ⇒ 不睡,直接放弃
//	  (可能是"每日额度重置"的小时级数字,该交给用户文案);
//	· 401/403(unauthorized)、413(尺寸/配额家族)⇒ **不可重试**;
//	· 409 除 `chunk_out_of_order` 外全部终态(见 TerminalConflictCode);
//	· 503 里的终态码(磁盘/后端空间不足、单卷上限未配置、后端鉴权失败、对象大小与记账不符)
//	  不可重试(见 TerminalUnavailableCode);
//	· 500 里由 ChunkWatermarkStraddled 认出的"跨水位负偏移 Seek"不可重试(重发同一偏移必再撞);
//	· 429(rateLimited)可重试但必须退避(这里的 429 只可能是 ratelimit_* 家族:
//	  每日下载额度的 `download_daily_limit` 只出现在下载路径,在那边是终态)。
//
// 返回最后一次 Response 与"是否成功"(PutSucceeded)。
func (c *Client) PutChunkWithRetry(ctx context.Context, token, id string, first int, total int64,
	chunk []byte, opts ChunkRetryOptions) (Response, bool) {
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 3
	}
	def := defaultChunkRetryOptions()
	if opts.BackoffBase <= 0 {
		opts.BackoffBase = def.BackoffBase
	}
	if opts.BackoffMax <= 0 {
		opts.BackoffMax = def.BackoffMax
	}
	if opts.RetryAfterCap <= 0 {
		opts.RetryAfterCap = def.RetryAfterCap
	}
	if opts.Sleep == nil {
		opts.Sleep = def.Sleep
	}
	var last Response
	for attempt := 0; attempt < opts.MaxAttempts; attempt++ {
		last = c.PutChunk(ctx, token, id, first, total, chunk)
		if PutSucceeded(last.Status) {
			return last, true
		}
		if !chunkRetryable(last) {
			return last, false
		}
		if attempt == opts.MaxAttempts-1 {
			break
		}
		wait := chunkBackoff(attempt, opts)
		if last.RetryAfterSec > 0 {
			serverWait := time.Duration(last.RetryAfterSec) * time.Second
			if serverWait > opts.RetryAfterCap {
				// 不睡,直接放弃(把秒数交给用户文案)。
				return last, false
			}
			wait = serverWait // 完全以服务端为准
		}
		if err := opts.Sleep(ctx, wait); err != nil {
			return last, false
		}
	}
	return last, false
}

// chunkRetryable 判定一次失败是否可重试(不可重试的集合见 B2 §6.4)。
// 实现只有一处:ChunkRetryable(cloudsave 侧也复用它,免得两条路径各写一套判据)。
func chunkRetryable(resp Response) bool { return ChunkRetryable(resp) }

// ChunkRetryable 判定一次**字节面**(PUT 分片)失败能不能重试同一个请求。
//
// 判据以**服务端源码**为权威(不是我们历史上的猜测):
//
//	· 0(没拿到响应:断网/超时)⇒ 可重试;
//	· 401/403(unauthorized)⇒ 不可重试(要先登录);
//	· 409:除 chunk_out_of_order 外**全部终态**(见 TerminalConflictCode);
//	· 413:终态尺寸/配额错误 ⇒ 不可重试;
//	· 429:可重试,但调用方**必须**尊重 Retry-After(见 PutChunkWithRetry)。这条只针对
//	  **字节面**上真会出现的 429(ratelimit_* 家族);`download_daily_limit` 属于下载路径,
//	  在那里是终态、根本不进本判据(见 IsRateLimitCode);
//	· 500:`ChunkWatermarkStraddled` 识别出的那一格(服务端负偏移 Seek)⇒ **不可重试**,
//	  因为同一偏移再发一次必然再撞(调用方的正确动作是重读水位、按新水位裁剪后重发);
//	  其余 500 仍可重试;
//	· 502/503/504:默认可重试,但 503 里的**终态码**(TerminalUnavailableCode:磁盘/后端空间
//	  不足、单卷上限未配置、后端鉴权失败、对象大小与记账不符)不可重试 —— 服务端自己的文案
//	  写着"清理/扩容/核对权限后再试",重试同一片只是白等(1s+2s);
//	· 其余 5xx ⇒ 可重试。
//
// ⚠ 服务端真的考虑"可以稍后重试"的码只有:`too_many_uploads`(503,并发闸门)、
// `storage_unreachable`/`storage_error`(503,后端网络/内部抖动)—— 它们保持可重试。
func ChunkRetryable(resp Response) bool {
	switch resp.Status {
	case 0:
		return true // 没拿到响应(断网/超时):可重试
	case 401, 403, 413:
		return false
	case 409:
		return !TerminalConflictCode(resp.ErrorCode())
	case 500:
		return !ChunkWatermarkStraddled(resp.Status, resp.Body)
	case 502, 504:
		return true
	case 503:
		return !TerminalUnavailableCode(resp.ErrorCode())
	case 429:
		return true
	}
	return resp.Status >= 500
}

// TerminalConflictCode 报告一个 409 `code` 是否**终态**(重试同一个请求没有任何意义)。
//
// 逐个都有服务端依据:
//
//	chunk_conflict        同一**精确区间**曾被以不同内容接受过,区间不可覆盖;
//	                      唯一的出路是 DELETE 后整份重传(service.go:1303-1308,1314-1333)。
//	part_state            状态机拒绝(该卷不是 uploading;service.go:1289-1296,2106-2108)。
//	invalid_state         同上,退化单卷路径的老码(同一分支的 F5 分支)。
//	session_lost/expired  上传会话已死(服务端重启);正确动作是重新 init 这一卷或放弃整份
//	                      (service.go:1073-1093)。
//	sha_mismatch/sha256_mismatch/storage_verify_failed
//	                      服务端按**实收字节**重算过 sha256,内容不符是确定性结论
//	                      (service.go:2165-2190,2220 的 storage_verify_failed 也是 409)。
//	part_size_conflict    该卷的字节布局已冻结,声明不一致被明确拒绝(service.go:1112-1129)。
//	parts_incomplete / completed_size_mismatch / quota_exceeded
//	                      终态的账目/配额结论(service.go:1995-2026)。
//	ambiguous_part        多卷备份整份下载被拒(下载侧同判据)。
//
// 只有 `chunk_out_of_order` 保留可重试:服务端自己的文案是"请从 uploadedBytes 继续"
// (service.go:1316-1319)—— 它指的是**换偏移**,而"洞被另一个写入者补齐"之后同一偏移
// 也能成功,所以留着它换来的是自愈而不是风暴。
//
// 空 code(服务端 409 没给机器码)按可重试处理:未知形态不擅自收窄。
func TerminalConflictCode(code string) bool {
	switch code {
	case "chunk_conflict",
		"part_state", "invalid_state", "not_ready",
		"session_lost", "session_expired",
		"sha_mismatch", "sha256_mismatch", "storage_verify_failed",
		"part_size_conflict", "parts_incomplete", "completed_size_mismatch",
		"quota_exceeded", "ambiguous_part", "part_too_large", "parts_too_many":
		return true
	}
	return false
}

// TerminalUnavailableCode 报告一个 503 `code` 是否**终态**(直到运维动手之前都不会变)。
//
//	storage_low_space        服务端本机磁盘不足(service.go:1019-1049;带 freeBytes/requiredBytes/
//	                         minFreeBytes/mountPath)⇒ 只有管理员清理/扩容后才有意义。
//	storage_quota_exceeded   存储后端空间不足(storageError 的 ErrQuota 分支,service.go:685-686)。
//	storage_auth_failed      存储后端拒绝访问(storageError 的 ErrAuth 分支,service.go:680-682;
//	                         服务端文案"检查数据目录/存储目录的权限与属主";storage/storage.go:36
//	                         与 SPEC-API.md:751 都把它记成"平台拒绝鉴权")⇒ 这是**凭据/权限/
//	                         配置**层面的确定性拒绝,与 401/403 同类:重试同一片只会拿到同一个
//	                         答复。服务端把**暂时性**失败单独归到 ErrUnreachable/ErrServer
//	                         (见下"保持可重试"那一行)⇒ 本码不是"抖一下就好"的那一类。
//	storage_size_mismatch    服务端在**已经成功的对象**上读出的大小与它自己的记账不符:
//	                         calibratePartSize 拿到 platformSize<=0(service.go:2442-2445,
//	                         调用点 service.go:2241 = CompleteFile 已回成功、异步也已轮询确认
//	                         之后读 Detail)、hashRemote 回捞字节数 != 声明长度
//	                         (service.go:2537-2539)。两处都是"对象已存在、元数据/内容已定型"
//	                         之后的确定性结论,重发同一请求只会再读一次同一个大小;服务端对
//	                         同一族的"内容校验失败"明确写成"确定性的、不可重试的失败"
//	                         (storage.ErrVerifyFailed ⇒ 409,service.go:695-700)。若只是"没确认
//	                         完成",服务端走的是 409 storage_verify_failed(service.go:2218-2222),
//	                         不是本码。
//	part_bytes_unconfigured  服务端单卷上限未配置(parts.go:184-191;拒绝在未知上限下收数据)。
//	storage_unsupported / storage_bad_request / storage_conflict / storage_not_found
//	                         后端确定性拒绝,重试同一请求只会得到同一个答复。
//
// 保持**可重试**的 503:`too_many_uploads`(服务端文案"请稍后重试")、`storage_unreachable`、
// `storage_error`(后端网络/内部抖动,服务端文案"可稍后重试")。
func TerminalUnavailableCode(code string) bool {
	switch code {
	case "storage_low_space", "storage_quota_exceeded", "part_bytes_unconfigured",
		"storage_auth_failed", "storage_size_mismatch",
		"storage_unsupported", "storage_bad_request", "storage_conflict",
		"storage_not_found":
		return true
	}
	return false
}

// ChunkWatermarkStraddled 识别服务端那个**具体的**缺陷分支:"跨水位写入 ⇒ 负偏移 Seek ⇒ 500"。
//
// 判据逐字来自服务端源码,不是猜的:
//
//	service.go:1480-1490  forward() 的通用路径:`writeAtPath(bufPath, sp.path, offset-watermark, …)`
//	                      —— offset < watermark(= ps.uploaded())时传进去的是**负数**;
//	service.go:3414-3432  writeAtPath:`out.Seek(off, io.SeekStart)` 对负数偏移报错 ⇒
//	                      `&Error{Kind: KindInternal, Code: "internal", Message: "定位缓冲写入点失败"}`;
//	api/backups.go:627-666 KindInternal ⇒ **500**,包络 = `{"error":{"code":"internal",
//	                      "message":"定位缓冲写入点失败"}}`。
//
// 所以判据 = 500 + code `internal` + message `定位缓冲写入点失败` 三件同时成立。
// 命中它说明"客户端手上的 offset 已经过期(服务端水位在它读完之后前进了)",唯一有意义的
// 动作是**重读水位**后按新水位重发(绝不能把同一个偏移再发一遍)。
func ChunkWatermarkStraddled(status int, body []byte) bool {
	if status != 500 {
		return false
	}
	code, message := EnvelopeOf(body)
	if code != "internal" {
		return false
	}
	return strings.Contains(message, "定位缓冲写入点失败")
}

// IsRateLimitCode 报告一个 code 是否属于"限流"(服务端 429 家族)。
//
//	ratelimit_token     /auth/token 的 per-IP 桶(router.go:518-586,Retry-After: 10);
//	ratelimit_host      账户类端点的 per-IP 桶(ratelimit_path.go:139-141,618);
//	ratelimit_health    **免鉴权** /health 的 per-IP 桶(router.go:356-363,Retry-After: 10)
//	                    —— 共享出口 IP 的探测把桶打满时,整单上传会被它挡在预检门口;
//	rate_limited        AI 凭据端点(第三方 account-web)的限流码;
//	download_daily_limit 每账号每日下载额度(429 + Retry-After = 距重置秒数)。
//
// 本函数**只做归类**(这些码都属于 429 家族),**不是**重试判据 —— 这两件事必须分开说:
//
//	· 前四个是"**你**在配额内请求得太快/太多"(与 503"服务端暂时不行"相反),
//	  可退避后重试,但必须尊重 Retry-After;
//	· `download_daily_limit` 是**终态**:每账号每日额度用完时,下载路径按设计**不重试**
//	  (cloudsave/download.go 的 quotaLimited 分支直接返回 DailyQuotaText),再重试也只是
//	  再吃一次拒绝 —— 要等额度重置(北京时间次日 00:00,server
//	  internal/cloudsave/download_limit.go:193-220)。该闸门只装在**下载**路径上
//	  (server service.go:2874 的 admitDownload 调用,两条下载路由都收敛到 PartOpen)。
func IsRateLimitCode(code string) bool {
	switch code {
	case "ratelimit_token", "ratelimit_host", "ratelimit_health",
		"rate_limited", "download_daily_limit":
		return true
	}
	return false
}

// chunkBackoff 计算第 attempt 次(0 起)的退避:base×2^attempt,盖 max,再加 [0,jitter%]。
func chunkBackoff(attempt int, opts ChunkRetryOptions) time.Duration {
	d := opts.BackoffBase
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= opts.BackoffMax {
			break
		}
	}
	if d > opts.BackoffMax {
		d = opts.BackoffMax
	}
	if opts.JitterPercent > 0 {
		jitterMax := int64(d) * int64(opts.JitterPercent) / 100
		if jitterMax > 0 {
			//nolint:gosec // 抖动**不是**安全用途,不需要 CSPRNG(桌面端同口径:种子=时间^attempt×常数)。
			d += time.Duration(rand.Int63n(jitterMax))
		}
	}
	return d
}

// sleepInterruptible 可中断等待(100ms 步进;桌面端 cloudSleepInterruptible 同口径):
// ctx 取消 ⇒ 立刻返回错误。
func sleepInterruptible(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	const step = 100 * time.Millisecond
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(step)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return nil
		case <-tick.C:
		}
	}
}

// HealthRateLimitText 是 /health 被限流时的准确文案(server api/router.go:356-363)。
//
//	"存活探测过于频繁：请降低轮询频率（本端点是免鉴权的，必须限制被滥用的空间）"
//
// 共享出口 IP(公司/机房 NAT)下,这个按 **per-IP** 计数的桶很容易被别人打满 ⇒
// 用户看到的绝不该是"请检查网络或服务端版本"。
func HealthRateLimitText(retryAfterSec int) string {
	s := "storage_caps_unavailable: 服务端把本机的存活探测(`GET /health`)限流了" +
		"(429 [ratelimit_health])—— 这是**按出口 IP** 计的探测频率上限(默认 60 次/分钟)," +
		"共享同一出口 IP 时很容易被别人打满;它不是网络故障,也不代表客户端与服务端版本不兼容。"
	if retryAfterSec > 0 {
		s += fmt.Sprintf(" 服务端建议等待 %d 秒后再试。", retryAfterSec)
	} else {
		s += " 请稍等约 1 分钟后重试。"
	}
	s += "本次没有发出任何上传请求。"
	return s
}

// CompleteReceipt 是 POST …/complete(整份)的回执里**参与判据**的字段。
//
// `shaVerified` 是服务端的**内容校验结论**:它按各卷实际收到的字节算过 sha256
// (service.go:2191-2210 的增量 hasher,或 -verify 时的回捞重算)⇒ true;
// **服务端重启导致增量校验器丢失且没开 -verify 时会跳过校验并如实报 false**
// (明示在 api/backups.go:434-437)。旧服务端可能不带这个键 ⇒ SHAVerifiedPresent=false
// ⇒ 调用方**不许**把"没这一项"当成"校验失败"。
type CompleteReceipt struct {
	Status             int
	OK                 bool
	SHAVerified        bool
	SHAVerifiedPresent bool
	State              string
	SizeBytes          int64
	Parts              int
	// Code/Message 是失败包络里的机器码与原话(成功时为空)。
	Code    string
	Message string
	// Body 是失败响应的原始体(成功时为空):调用方按 details 分派文案
	// (parts_incomplete 的 parts[]、completed_size_mismatch 的两个数字…)时需要它。
	Body []byte
}

// CompletePartReceipt 是 POST …/parts/{i}/complete 的回执(键集见 api/backups.go:878-882)。
type CompletePartReceipt struct {
	Status             int
	OK                 bool
	SHAVerified        bool
	SHAVerifiedPresent bool
	State              string
	PartIndex          int
	SizeBytes          int64
	Code               string
	Message            string
	// Body 是失败响应的原始体(成功时为空)。
	Body []byte
}

// CompleteBackupVerified 与 CompleteBackup 同一条请求,但把回执里的 `shaVerified` 读出来
// (整份完成的键见 api/backups.go:434-437)。返回的 errorText 与 CompleteBackup 逐字一致。
func (c *Client) CompleteBackupVerified(ctx context.Context, token, id string,
	sha256Hex, md5Hex string, multiPart bool) (CompleteReceipt, string) {

	body := []byte("{}")
	if !multiPart {
		body, _ = json.Marshal(map[string]string{"sha256": sha256Hex, "md5": md5Hex})
	}
	path := PathBackups + "/" + url.PathEscape(id) + "/complete"
	resp := c.Do(ctx, http.MethodPost, BaseTransfer, path, token, body, nil, "", 0)
	out := CompleteReceipt{Status: resp.Status}
	if !resp.OK() {
		out.Code, out.Message = EnvelopeOf(resp.Body)
		out.Body = resp.Body
		return out, respErrorText(resp, path, BaseTransfer)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &m); err == nil {
		if raw, present := m["ok"]; present {
			out.OK = rawBool(raw)
		} else {
			out.OK = true
		}
		if raw, present := m["shaVerified"]; present {
			out.SHAVerifiedPresent = true
			out.SHAVerified = rawBool(raw)
		}
		out.State = rawString(m["state"])
		out.SizeBytes = rawInt64(m["sizeBytes"])
		out.Parts = int(rawInt64(m["parts"]))
	} else {
		out.OK = true
	}
	if !out.OK {
		return out, "服务端确认完成失败(ok=false)"
	}
	return out, ""
}

// CompletePartVerified 与 CompletePart 同一条请求,但把回执里的 `shaVerified` 读出来
// (逐卷完成的键见 api/backups.go:878-882)。errorText 与 CompletePart 逐字一致。
func (c *Client) CompletePartVerified(ctx context.Context, token, id string, index int,
	sha256Hex string) (CompletePartReceipt, string) {

	body, _ := json.Marshal(map[string]string{"sha256": sha256Hex})
	path := fmt.Sprintf("%s/%s/parts/%d/complete", PathBackups, url.PathEscape(id), index)
	resp := c.Do(ctx, http.MethodPost, BaseTransfer, path, token, body, nil, "", 0)
	out := CompletePartReceipt{Status: resp.Status, PartIndex: index}
	if !resp.OK() {
		out.Code, out.Message = EnvelopeOf(resp.Body)
		out.Body = resp.Body
		return out, respErrorText(resp, path, BaseTransfer)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &m); err == nil {
		if raw, present := m["ok"]; present {
			out.OK = rawBool(raw)
		} else {
			out.OK = true
		}
		if raw, present := m["shaVerified"]; present {
			out.SHAVerifiedPresent = true
			out.SHAVerified = rawBool(raw)
		}
		out.State = rawString(m["state"])
		if raw, present := m["partIndex"]; present {
			out.PartIndex = int(rawInt64(raw))
		}
		out.SizeBytes = rawInt64(m["sizeBytes"])
	}
	if !out.OK {
		return out, "服务端确认完成失败(ok=false)"
	}
	return out, ""
}

// CompleteBackup 整份完成(POST /api/v1/backups/{id}/complete,**T 域**)。
//
//	N==1 退化单卷路径:体 `{"sha256":<整包hex>,"md5":<整包hex>}`;
//	多分卷路径:体 **`{}`**(**不声明 sizeBytes** —— 服务端会改写为 Σ 权威大小)。
//
// 响应 `{"ok":…}`:`ok:false` **也算失败**。
func (c *Client) CompleteBackup(ctx context.Context, token, id string, sha256Hex, md5Hex string, multiPart bool) (int, string) {
	body := []byte("{}")
	if !multiPart {
		body, _ = json.Marshal(map[string]string{"sha256": sha256Hex, "md5": md5Hex})
	}
	path := PathBackups + "/" + url.PathEscape(id) + "/complete"
	resp := c.Do(ctx, http.MethodPost, BaseTransfer, path, token, body, nil, "", 0)
	if !resp.OK() {
		return resp.Status, respErrorText(resp, path, BaseTransfer)
	}
	okFlag := true
	var m map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &m); err == nil {
		if raw, present := m["ok"]; present {
			okFlag = rawBool(raw)
		}
	}
	if !okFlag {
		return resp.Status, "服务端确认完成失败(ok=false)"
	}
	return resp.Status, ""
}

// InitPart 逐卷初始化(POST /api/v1/backups/{id}/parts/{i}/init,**T 域**)。
//
// 卷号 **从 1 开始**。响应里 `resetBytes` **恒在**(未重启时为 0)⇒ 判据必须**按值**,
// 不能按"键是否存在"。
func (c *Client) InitPart(ctx context.Context, token, id string, index int, sizeBytes int64,
	sha256Hex, md5Hex string) (map[string]any, int, string) {
	payload := map[string]any{"sizeBytes": sizeBytes, "sha256": sha256Hex}
	if md5Hex != "" {
		payload["md5"] = md5Hex
	}
	body, _ := json.Marshal(payload)
	path := fmt.Sprintf("%s/%s/parts/%d/init", PathBackups, url.PathEscape(id), index)
	resp := c.Do(ctx, http.MethodPost, BaseTransfer, path, token, body, nil, "", 0)
	if !InitSucceeded(resp.Status) {
		return nil, resp.Status, respErrorText(resp, path, BaseTransfer)
	}
	var m map[string]any
	if err := json.Unmarshal(resp.Body, &m); err != nil {
		return nil, resp.Status, "服务端响应不是 JSON 对象"
	}
	return m, resp.Status, ""
}

// PutPartChunk 上传某卷的一个分片(PUT …/parts/{i}/content)。
func (c *Client) PutPartChunk(ctx context.Context, token, id string, index, first int, total int64,
	chunk []byte) Response {
	path := fmt.Sprintf("%s/%s/parts/%d/content", PathBackups, url.PathEscape(id), index)
	return c.Do(ctx, http.MethodPut, BaseTransfer, path, token, chunk,
		ChunkHeaders(first, len(chunk), total, chunk), "application/octet-stream", ChunkSendTimeoutSec*time.Second)
}

// CompletePart 逐卷完成(POST …/parts/{i}/complete,体 `{"sha256":<该卷hex>}`)。
func (c *Client) CompletePart(ctx context.Context, token, id string, index int, sha256Hex string) (int, string) {
	body, _ := json.Marshal(map[string]string{"sha256": sha256Hex})
	path := fmt.Sprintf("%s/%s/parts/%d/complete", PathBackups, url.PathEscape(id), index)
	resp := c.Do(ctx, http.MethodPost, BaseTransfer, path, token, body, nil, "", 0)
	if !resp.OK() {
		return resp.Status, respErrorText(resp, path, BaseTransfer)
	}
	return resp.Status, ""
}

// DeleteBackup 删除(PATCH 改名见 RenameBackup;**DELETE 的 404 视为成功** —— 幂等)。
//
// 返回值 note 只用于给用户看的原话;`remoteDelete ∈ {done,pending}` 是机器令牌,
// **不可当 note 显示**(B2 §4 #11)。
func (c *Client) DeleteBackup(ctx context.Context, token, id string) (note string, remoteDelete string, status int, err error) {
	path := PathBackups + "/" + url.PathEscape(id)
	resp := c.Do(ctx, http.MethodDelete, BaseAccount, path, token, nil, nil, "", 0)
	if !DeleteSucceeded(resp.Status) {
		return "", "", resp.Status, errors.New(respErrorText(resp, path, BaseAccount))
	}
	if resp.Status == 404 {
		return "", "", resp.Status, nil // 幂等成功
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &m); err == nil {
		note = rawString(m["note"])
		remoteDelete = rawString(m["remoteDelete"])
	}
	return note, remoteDelete, resp.Status, nil
}

// RenameBackup 只改显示名(PATCH /api/v1/backups/{id},**A 域**;接受 200/204)。
func (c *Client) RenameBackup(ctx context.Context, token, id, name string) (int, string) {
	body, _ := json.Marshal(map[string]string{"name": name})
	path := PathBackups + "/" + url.PathEscape(id)
	resp := c.Do(ctx, http.MethodPatch, BaseAccount, path, token, body, nil, "", 0)
	if !PatchSucceeded(resp.Status) {
		return resp.Status, respErrorText(resp, path, BaseAccount)
	}
	return resp.Status, ""
}

// parseBackupSummary 只读我们认得的键(其余键原样忽略,不改变任何契约)。
func parseBackupSummary(raw []byte) BackupSummary {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return BackupSummary{}
	}
	out := BackupSummary{
		ID:            rawString(m["id"]),
		Name:          rawString(m["name"]),
		Server:        rawString(m["server"]),
		State:         rawString(m["state"]),
		CreatedAt:     rawString(m["createdAt"]),
		SizeBytes:     rawInt64(m["sizeBytes"]),
		SHA256:        rawString(m["sha256"]),
		UploadedBytes: rawInt64(m["uploadedBytes"]),
		SliceSize:     rawInt64(m["sliceSize"]),
		Mode:          rawString(m["mode"]),
		// 可选文案键:服务端不带 ⇒ 空串(不改变任何既有键的语义)。
		Note: rawString(m["note"]),
	}
	if out.SliceSize == 0 {
		out.SliceSize = rawInt64(m["chunkSize"]) // 旧名回退
	}
	if out.SliceSize == 0 {
		out.SliceSize = DefaultSliceBytes
	}
	if rawSlices, ok := m["uploadedSlices"]; ok {
		var slices []int
		if err := json.Unmarshal(rawSlices, &slices); err == nil {
			out.UploadedSlices = slices
		}
	}
	if rawParts, ok := m["parts"]; ok {
		var parts []BackupPart
		if err := json.Unmarshal(rawParts, &parts); err == nil {
			out.Parts = parts
		}
	}
	return out
}

// DefaultSliceBytes 是客户端默认分片大小(桌面端 kDefaultChunkBytes = 8 MiB;
// 服务端 init 回的 sliceSize / chunkSize 优先)。
const DefaultSliceBytes = 8 << 20

// TrustedUploadedBytes 复刻桌面端的"水位不信任"判据:B2 §4.2 ——
// `uploadedBytes > sizeBytes` 或 `< 0` ⇒ 客户端把水位与已完成分片列表**整体归零**。
func TrustedUploadedBytes(uploadedBytes, sizeBytes int64) (int64, bool) {
	if uploadedBytes < 0 || uploadedBytes > sizeBytes {
		return 0, false
	}
	return uploadedBytes, true
}

// StatusAllowedFor 是一个便于云存档批次复用的总入口:按"操作种类"判定成功集合。
func StatusAllowedFor(kind string, status int) bool {
	switch kind {
	case "init":
		return InitSucceeded(status)
	case "put":
		return PutSucceeded(status)
	case "patch":
		return PatchSucceeded(status)
	case "delete":
		return DeleteSucceeded(status)
	case "json":
		return status >= 200 && status < 300
	}
	// 409 家族 / 413 家族 / 429 等由调用方按 code 分派,这里只做通用 2xx 判定。
	return status >= 200 && status < 300
}
