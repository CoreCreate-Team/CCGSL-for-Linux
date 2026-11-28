// Package auth 提供 CCGSL Linux 版的账户与会话系统(零第三方依赖)。
//
// 设计要点(安全优先):
//   - 口令:PBKDF2-HMAC-SHA256(标准库实现),每用户独立随机盐,恒定时间比较。
//   - 会话:服务端随机 256 位令牌(HttpOnly Cookie),落盘持久化,重启后仍有效。
//   - 门禁:Gate 中间件包住整个 mux,未登录时 /api/* 与 /mcp 一律 401,
//     只有登录页需要的 /api/auth/* 与 /api/health 放行。
//   - CSRF:写操作(POST/PUT/PATCH/DELETE)额外要求自定义请求头
//     X-CCGSL-Client: web;跨站表单无法携带该头。
//   - 登录失败按「用户名+来源 IP」指数退避锁定。
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// SessionCookie 是会话 Cookie 名。
	SessionCookie = "ccgsl_session"
	// ClientHeader 是写操作必须携带的客户端标识头(CSRF 防护)。
	ClientHeader = "X-CCGSL-Client"
	// BootstrapDataDirPath 是「首次使用 → 选择数据目录」的引导接口。
	// 它必须在**还没有任何账户**时就能访问(那时用户尚未登录),所以由 Gate 在
	// 「未初始化」窗口内放行(见 Store.bootstrapAllowed)。
	BootstrapDataDirPath = "/api/system/datadir"
	// AuthReasonHeader 在 401 响应上给出机器可读的原因(host-mismatch 等),
	// 前端据此显示「检测到不同的访问地址,请重新登录」这类可读提示。
	AuthReasonHeader = "X-CCGSL-Auth"
	// HostMismatchMessage 会话与环境不匹配时的可读提示(不是空页面,也不是 404)。
	HostMismatchMessage = "检测到不同的访问地址,请重新登录"
	// sessionTTL 会话有效期(滑动续期)。
	// 必须与会话 Cookie 的 Max-Age 同源:setCookie 用同一次会话的 exp 计算 Max-Age。
	sessionTTL = 30 * 24 * time.Hour
	// pbkdf2Iterations 口令派生迭代次数。
	pbkdf2Iterations = 210000
	// maxFailures 连续失败次数上限,超过后按指数退避锁定。
	maxFailures = 5
	// lockBase 首次锁定时间。
	lockBase = 30 * time.Second
)

var (
	// ErrInvalidCredentials 用户名或口令错误。
	ErrInvalidCredentials = errors.New("用户名或口令错误")
	// ErrTooManyAttempts 失败次数过多,已被临时锁定。
	ErrTooManyAttempts = errors.New("登录失败次数过多,请稍后再试")
	// ErrNotInitialized 尚未创建任何账户。
	ErrNotInitialized = errors.New("尚未初始化账户")
	// ErrAlreadyInitialized 已初始化,不能重复初始化。
	ErrAlreadyInitialized = errors.New("账户系统已初始化")
	// ErrUserExists 用户名已存在。
	ErrUserExists = errors.New("用户名已存在")
	// ErrUserNotFound 用户不存在。
	ErrUserNotFound = errors.New("用户不存在")
	// ErrLastAdmin 不能删除/禁用最后一个管理员。
	ErrLastAdmin = errors.New("不能删除或禁用最后一个管理员")
	// ErrWeakPassword 口令强度不足。
	ErrWeakPassword = errors.New("口令至少 8 个字符")
	// ErrBadUsername 用户名不合法。
	ErrBadUsername = errors.New("用户名需为 3-32 位字母、数字、下划线、点或短横线")
)

// User 是一个账户(口令只以派生值保存)。
type User struct {
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	Role         string    `json:"role"` // admin | user
	PasswordHash string    `json:"password_hash"`
	Salt         string    `json:"salt"`
	Iterations   int       `json:"iterations"`
	CreatedAt    time.Time `json:"created_at"`
	Disabled     bool      `json:"disabled"`
}

// Public 返回可安全下发给前端的字段。
type Public struct {
	ID        string    `json:"id"`
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	Disabled  bool      `json:"disabled"`
}

func (u *User) public() Public {
	return Public{ID: u.ID, Username: u.Username, Role: u.Role, CreatedAt: u.CreatedAt, Disabled: u.Disabled}
}

type session struct {
	Token     string    `json:"token"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	UserAgent string    `json:"user_agent,omitempty"`
	IP        string    `json:"ip,omitempty"`
	// Host 是**签发这个会话时浏览器请求的地址**(r.Host 原文,含端口)。
	//
	// Cookie 不区分端口:同一台主机上的 8720(内部)与 38720(端口映射后的对外地址)
	// 在浏览器眼里是同一个 Cookie 域。记下签发地址并在校验时要求一致,
	// 就实现了「不同环境必须重新登录」。
	Host string `json:"host,omitempty"`
}

// LookupStatus 是一次会话校验的结果。区分「没有令牌 / 令牌无效 / 已过期 /
// 环境不匹配 / 用户已失效」是为了给前端**可读**提示(而不是一律 401 空页面)。
type LookupStatus int

const (
	// LookupOK 会话有效。
	LookupOK LookupStatus = iota
	// LookupNoToken 请求没有携带会话令牌。
	LookupNoToken
	// LookupUnknownToken 令牌不存在(伪造的、或已注销)。
	LookupUnknownToken
	// LookupExpired 会话已过期。
	LookupExpired
	// LookupHostMismatch 会话是在另一个访问地址(环境)上建立的。
	LookupHostMismatch
	// LookupUserGone 会话对应的用户已被删除或禁用。
	LookupUserGone
)

// String 便于日志与测试断言。
func (s LookupStatus) String() string {
	switch s {
	case LookupOK:
		return "ok"
	case LookupNoToken:
		return "no-token"
	case LookupUnknownToken:
		return "unknown-token"
	case LookupExpired:
		return "expired"
	case LookupHostMismatch:
		return "host-mismatch"
	case LookupUserGone:
		return "user-gone"
	}
	return "unknown"
}

type attempt struct {
	Failures  int
	LockUntil time.Time
}

type Store struct {
	mu       sync.Mutex
	dir      string
	users    map[string]*User    // id -> user
	sessions map[string]*session // token -> session
	attempts map[string]*attempt
	secure   bool   // 仅当请求经 HTTPS 时置位(逐请求判断)
	mcpToken string // MCP 客户端令牌(为空表示只能带会话访问 /mcp)
}

// SetMCPToken 设置 MCP 访问令牌(空串表示关闭令牌通道)。
func (s *Store) SetMCPToken(tok string) {
	s.mu.Lock()
	s.mcpToken = strings.TrimSpace(tok)
	s.mu.Unlock()
}

// MCPToken 返回当前 MCP 令牌。
func (s *Store) MCPToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mcpToken
}

// mcpTokenMatch 校验 MCP 请求携带的令牌。
func mcpTokenMatch(r *http.Request, want string) bool {
	got := r.Header.Get("X-CCGSL-Mcp-Token")
	if got == "" {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			got = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		}
	}
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// New 加载(或初始化)数据目录中的账户与会话文件。
func New(dir string) (*Store, error) {
	s := &Store{
		dir:      dir,
		users:    map[string]*User{},
		sessions: map[string]*session{},
		attempts: map[string]*attempt{},
	}
	if err := s.load(filepath.Join(dir, "users.json"), &s.users); err != nil {
		return nil, err
	}
	if err := s.load(filepath.Join(dir, "sessions.json"), &s.sessions); err != nil {
		return nil, err
	}
	// 清理过期会话。
	now := time.Now()
	for tok, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			delete(s.sessions, tok)
		}
	}
	return s, nil
}

func (s *Store) load(path string, dst any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func (s *Store) save(path string, src any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(src, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------- 口令派生

// pbkdf2SHA256 按 RFC 2898 派生密钥(标准库实现,不引入第三方依赖)。
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hLen := sha256.Size
	numBlocks := (keyLen + hLen - 1) / hLen
	var out []byte
	block := make([]byte, 4)
	for i := 1; i <= numBlocks; i++ {
		binary.BigEndian.PutUint32(block, uint32(i))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(block)
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for j := 1; j < iter; j++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(nil)
			for k := range t {
				t[k] ^= u[k]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// rand 失败属于系统级异常,退化为时间戳(不可预测性下降,但不会 panic)。
		for i := range b {
			b[i] = byte(time.Now().UnixNano() >> (i % 8))
		}
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashPassword(password, saltB64 string, iter int) string {
	salt, _ := base64.RawStdEncoding.DecodeString(saltB64)
	sum := pbkdf2SHA256([]byte(password), salt, iter, 32)
	return base64.RawStdEncoding.EncodeToString(sum)
}

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{3,32}$`)

func validateCredentials(username, password string) error {
	if !usernameRe.MatchString(username) {
		return ErrBadUsername
	}
	if len([]rune(password)) < 8 {
		return ErrWeakPassword
	}
	return nil
}

// ---------------------------------------------------------------- 用户管理

func (s *Store) Initialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.users) > 0
}

// CreateUser 创建账户(首个账户自动成为管理员)。
func (s *Store) CreateUser(username, password, role string) (*User, error) {
	if err := validateCredentials(username, password); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if strings.EqualFold(u.Username, username) {
			return nil, ErrUserExists
		}
	}
	if len(s.users) == 0 {
		role = "admin"
	}
	if role != "admin" {
		role = "user"
	}
	saltB64 := randomToken(16)
	u := &User{
		ID:           randomToken(12),
		Username:     username,
		Role:         role,
		Salt:         saltB64,
		Iterations:   pbkdf2Iterations,
		PasswordHash: hashPassword(password, saltB64, pbkdf2Iterations),
		CreatedAt:    time.Now(),
	}
	s.users[u.ID] = u
	if err := s.save(filepath.Join(s.dir, "users.json"), s.users); err != nil {
		delete(s.users, u.ID)
		return nil, err
	}
	return u, nil
}

// Authenticate 校验口令并返回用户(含失败退避)。
func (s *Store) Authenticate(username, password, ip string) (*User, error) {
	key := strings.ToLower(username) + "|" + ip
	s.mu.Lock()
	att := s.attempts[key]
	if att != nil && time.Now().Before(att.LockUntil) {
		s.mu.Unlock()
		return nil, ErrTooManyAttempts
	}
	var found *User
	for _, u := range s.users {
		if strings.EqualFold(u.Username, username) {
			found = u
			break
		}
	}
	s.mu.Unlock()

	if found == nil {
		// 不区分「用户不存在」与「口令错误」,避免枚举用户。
		s.recordFailure(key)
		return nil, ErrInvalidCredentials
	}
	if found.Disabled {
		s.recordFailure(key)
		return nil, ErrInvalidCredentials
	}
	want := hashPassword(password, found.Salt, found.Iterations)
	if subtle.ConstantTimeCompare([]byte(want), []byte(found.PasswordHash)) != 1 {
		s.recordFailure(key)
		return nil, ErrInvalidCredentials
	}
	s.mu.Lock()
	delete(s.attempts, key)
	s.mu.Unlock()
	return found, nil
}

func (s *Store) recordFailure(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	att := s.attempts[key]
	if att == nil {
		att = &attempt{}
		s.attempts[key] = att
	}
	att.Failures++
	if att.Failures >= maxFailures {
		back := lockBase << (att.Failures - maxFailures)
		if back > 5*time.Minute {
			back = 5 * time.Minute
		}
		att.LockUntil = time.Now().Add(back)
	}
}

// UserByID 按 ID 取用户。
func (s *Store) UserByID(id string) (*User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	return u, ok
}

// ListUsers 返回全部用户的公开字段。
func (s *Store) ListUsers() []Public {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Public, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u.public())
	}
	return out
}

// SetDisabled 启用/禁用账户(管理员)。
func (s *Store) SetDisabled(id string, disabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return ErrUserNotFound
	}
	if disabled && u.Role == "admin" && s.adminCountLocked() <= 1 {
		return ErrLastAdmin
	}
	u.Disabled = disabled
	if disabled {
		for tok, sess := range s.sessions {
			if sess.UserID == id {
				delete(s.sessions, tok)
			}
		}
	}
	if err := s.save(filepath.Join(s.dir, "users.json"), s.users); err != nil {
		return err
	}
	return s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
}

// DeleteUser 删除账户(管理员)。
func (s *Store) DeleteUser(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return ErrUserNotFound
	}
	if u.Role == "admin" && s.adminCountLocked() <= 1 {
		return ErrLastAdmin
	}
	delete(s.users, id)
	for tok, sess := range s.sessions {
		if sess.UserID == id {
			delete(s.sessions, tok)
		}
	}
	if err := s.save(filepath.Join(s.dir, "users.json"), s.users); err != nil {
		return err
	}
	return s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
}

func (s *Store) adminCountLocked() int {
	n := 0
	for _, u := range s.users {
		if u.Role == "admin" && !u.Disabled {
			n++
		}
	}
	return n
}

// ChangePassword 修改口令(需校验原口令)。
func (s *Store) ChangePassword(id, current, next string) error {
	if len([]rune(next)) < 8 {
		return ErrWeakPassword
	}
	s.mu.Lock()
	u, ok := s.users[id]
	if !ok {
		s.mu.Unlock()
		return ErrUserNotFound
	}
	salt := u.Salt
	iter := u.Iterations
	want := u.PasswordHash
	s.mu.Unlock()

	if subtle.ConstantTimeCompare([]byte(hashPassword(current, salt, iter)), []byte(want)) != 1 {
		return ErrInvalidCredentials
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	newSalt := randomToken(16)
	u.Salt = newSalt
	u.Iterations = pbkdf2Iterations
	u.PasswordHash = hashPassword(next, newSalt, pbkdf2Iterations)
	if err := s.save(filepath.Join(s.dir, "users.json"), s.users); err != nil {
		return err
	}
	// 改密后使其它会话失效,仅保留当前会话(调用方随后会重新下发)。
	return nil
}

// ---------------------------------------------------------------- 会话管理

// normalizeHost 归一化 r.Host:去空白、转小写、去掉结尾的点(FQDN 写法)。
//
// 有意**不剥掉端口**:端口正是「不同环境」的判据之一(同一台主机上的
// 127.0.0.1:8720 与 127.0.0.1:38720 是两个环境)。
//
// 判据以 r.Host 为准,不用 X-Forwarded-Host / X-Forwarded-Proto / 配置里的 BaseURL:
// r.Host 就是浏览器在 Host 头里请求的地址,反向代理默认原样透传,
// 而 X-Forwarded-Host 由代理决定写不写、怎么写,判据会随代理配置漂移。
func normalizeHost(h string) string {
	h = strings.TrimRight(strings.ToLower(strings.TrimSpace(h)), ".")
	// 防御:Host 头理论上可以很长,截断到 DNS 允许的上限,避免把畸形值写进会话记录
	// 又被拼进给用户看的提示里。
	if len(h) > 255 {
		h = h[:255]
	}
	return h
}

// envHost 取出本次请求所属的环境(会话绑定的键)。
func envHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	return normalizeHost(r.Host)
}

// NewSession 为用户创建会话并返回令牌。
// host 是签发时的访问地址(r.Host),之后每次校验都要与它一致。
func (s *Store) NewSession(userID, ua, ip, host string) (string, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	token := randomToken(32)
	exp := time.Now().Add(sessionTTL)
	s.sessions[token] = &session{
		Token: token, UserID: userID, CreatedAt: time.Now(), ExpiresAt: exp, UserAgent: ua, IP: ip,
		Host: normalizeHost(host),
	}
	if err := s.save(filepath.Join(s.dir, "sessions.json"), s.sessions); err != nil {
		delete(s.sessions, token)
		return "", time.Time{}, err
	}
	return token, exp, nil
}

// LookupEx 校验令牌,命中时滑动续期并返回用户与具体结果。
//
// host 传本次请求的 r.Host(可空:为空表示调用方没有请求上下文,此时跳过环境校验,
// 但仍然要做令牌/有效期/用户校验)。
func (s *Store) LookupEx(token, host string) (*User, LookupStatus) {
	if token == "" {
		return nil, LookupNoToken
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return nil, LookupUnknownToken
	}
	if time.Now().After(sess.ExpiresAt) {
		delete(s.sessions, token)
		_ = s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
		return nil, LookupExpired
	}
	u, ok := s.users[sess.UserID]
	if !ok || u.Disabled {
		delete(s.sessions, token)
		_ = s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
		return nil, LookupUserGone
	}
	if reqHost := normalizeHost(host); reqHost != "" {
		switch {
		case normalizeHost(sess.Host) == "":
			// 升级前写下的会话没有 host 字段:就地绑定当前访问地址(令牌本身是 256 位
			// 随机、HttpOnly、只存服务端,补一次绑定不降低已有安全等级),之后按新规则校验。
			sess.Host = reqHost
			_ = s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
		case normalizeHost(sess.Host) != reqHost:
			return nil, LookupHostMismatch
		}
	}
	sess.ExpiresAt = time.Now().Add(sessionTTL) // 滑动续期
	return u, LookupOK
}

// SessionHost 返回某会话签发时绑定的访问地址(用于可读提示与排查)。
func (s *Store) SessionHost(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return "", false
	}
	return sess.Host, true
}

// DeleteSession 注销单个会话。
func (s *Store) DeleteSession(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[token]; ok {
		delete(s.sessions, token)
		_ = s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
	}
}

// DeleteUserSessions 使某用户的全部会话失效。
func (s *Store) DeleteUserSessions(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for tok, sess := range s.sessions {
		if sess.UserID == userID {
			delete(s.sessions, tok)
		}
	}
	_ = s.save(filepath.Join(s.dir, "sessions.json"), s.sessions)
}

// ---------------------------------------------------------------- HTTP 门禁

// userKey 是写入请求上下文的键类型。
type ctxKey int

const userCtxKey ctxKey = 1

// UserFrom 从请求上下文取出已登录用户(Gate 保证存在)。
func UserFrom(r *http.Request) (*User, bool) {
	return UserFromContext(r.Context())
}

// UserFromContext 从上下文取出已登录用户(没有用户时 ok=false)。
//
// 供 HTTP 之外的调用点使用:MCP 的 JSON-RPC 分派拿不到 *http.Request,但需要
// 判断「调用者是带会话的普通用户(要按工具拦写)还是带令牌/stdio 的机器调用者
// (令牌即 admin 等价,放行)」。见 internal/mcp 的 adminTierTool。
func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(userCtxKey).(*User)
	return u, ok
}

// WithUser 把一个已认证用户放进上下文(Gate 内部也用它注入)。
//
// 用途:HTTP 之外的同进程调用点(例如在没有请求对象的地方复用同一套授权判定),
// 以及直接测处理器里的内联角色检查 —— 那种检查在 Gate 之前/之外运行,只有把用户
// 放进上下文才测得到。它不是「伪造登录」的入口:能调用它的代码本来就与 Store 同进程。
func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, userCtxKey, u)
}

func isAuthPath(p string) bool {
	return p == "/api/auth/state" || p == "/api/auth/login" || p == "/api/auth/logout" ||
		p == "/api/auth/setup" || p == "/api/auth/me" || p == "/api/auth/password" ||
		strings.HasPrefix(p, "/api/auth/users")
}

// bootstrapAllowed 是「首次使用引导」的例外放行:这两个入口在**还没有任何账户**
// 时必须可用(那时用户不可能登录);一旦存在账户就立刻收回放行。
//
//   - 数据目录引导接口本身(GET 状态 / POST 保存);
//   - 目录列举 GET /api/fssel/list:引导页的「浏览服务器…」要用它;只放行只读的 GET,
//     写入类(fssel/check、fssel/serverdir)一律仍要登录。
//
// 权衡:未初始化窗口内,任何能访问该端口的人都能看到服务器目录名与改写数据目录选择;
// 保存的数据目录要等运维重启服务才生效。生产部署建议在初始化完成前不要暴露到公网。
func (s *Store) bootstrapAllowed(r *http.Request) bool {
	if s.Initialized() {
		return false
	}
	switch r.URL.Path {
	case BootstrapDataDirPath:
		return true
	case "/api/fssel/list":
		return r.Method == http.MethodGet
	}
	return false
}

// Gate 包住整个 mux:未登录时除 /api/auth/* 与 /api/health 外一律 401。
func (s *Store) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		isAPI := strings.HasPrefix(p, "/api/")
		isMCP := p == "/mcp" || strings.HasPrefix(p, "/mcp/")
		if !isAPI && !isMCP {
			next.ServeHTTP(w, r) // 静态资源 / SPA 外壳放行(数据仍由 API 门禁保护)
			return
		}
		// MCP 客户端(无浏览器 Cookie)可用令牌访问:Authorization: Bearer <token>
		// 或 X-CCGSL-Mcp-Token 头。令牌在设置页「MCP 服务」卡片可见。
		if isMCP && s.mcpToken != "" && mcpTokenMatch(r, s.mcpToken) {
			next.ServeHTTP(w, r)
			return
		}
		// 有会话就把用户注入上下文(公开端点也需要,如 /api/auth/users 的管理员校验)。
		tok := sessionToken(r)
		status := LookupNoToken
		if tok != "" {
			var u *User
			if u, status = s.LookupEx(tok, envHost(r)); status == LookupOK {
				r = r.WithContext(contextWithUser(r, u))
			}
		}
		if isAuthPath(p) || p == "/api/health" || s.bootstrapAllowed(r) {
			next.ServeHTTP(w, r)
			return
		}
		if _, ok := UserFrom(r); !ok {
			// 用 json.Marshal 而不是拼字符串:提示里带 Host 头原文,拼接可能产生非法 JSON。
			body, _ := json.Marshal(map[string]string{
				"error":  s.unauthorizedMessage(status, tok, r),
				"reason": status.String(),
			})
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set(AuthReasonHeader, status.String())
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write(body)
			return
		}
		// CSRF:写操作必须携带自定义头(跨站表单无法伪造)。
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if r.Header.Get(ClientHeader) == "" {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"缺少客户端标识头"}`))
				return
			}
		}
		// 角色门禁:普通用户(role=user)对本面板**只读** —— 任何改变状态的操作
		// (以及实例级管理操作)都需要管理员。表在 roleguard.go,按 (method, path)
		// 逐行分类,不用「POST 即写」这类启发式(反例见 roleguard.go 注释)。
		//
		// 位置是契约的一部分,三个「必须在其后」:
		//   - 在认证之后(匿名请求在上面就已 401,绝不会拿到 403);
		//   - 在 CSRF 之后(非管理员漏带 X-CCGSL-Client 仍是「缺少客户端标识头」);
		//   - 在两种豁免之后(/api/auth/* 与引导窗口),所以它们走不到这里。
		// 正文用 writeErr(编码器写法,带换行),与 requireAdmin 逐字节一致。
		if u, ok := UserFrom(r); ok && u.Role != RoleAdmin && RequiresAdmin(r.Method, p) {
			writeErr(w, http.StatusForbidden, AdminRequiredMessage)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// unauthorizedMessage 生成 401 的可读原因:环境不匹配时明确告诉用户
// 「检测到不同的访问地址,请重新登录」,而不是一句没有信息量的「未登录」。
func (s *Store) unauthorizedMessage(status LookupStatus, tok string, r *http.Request) string {
	switch status {
	case LookupHostMismatch:
		msg := HostMismatchMessage
		if host, ok := s.SessionHost(tok); ok && host != "" {
			msg += "(本会话是在「" + host + "」上登录的,当前访问地址是「" + envHost(r) + "」)"
		}
		return msg
	case LookupExpired:
		return "登录已过期,请重新登录"
	case LookupUnknownToken, LookupUserGone:
		return "登录状态无效(会话已注销或账户已停用),请重新登录"
	}
	return "未登录或会话已过期"
}

func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		return c.Value
	}
	// 允许 MCP/命令行客户端用 Bearer 头携带同一令牌。
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

func contextWithUser(r *http.Request, u *User) context.Context {
	return context.WithValue(r.Context(), userCtxKey, u)
}

// ---------------------------------------------------------------- 路由

// Register 注册 /api/auth/* 端点。
func (s *Store) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/state", s.handleState)
	mux.HandleFunc("POST /api/auth/setup", s.handleSetup)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.handleMe)
	mux.HandleFunc("POST /api/auth/password", s.handlePassword)
	mux.HandleFunc("GET /api/auth/users", s.handleListUsers)
	mux.HandleFunc("POST /api/auth/users", s.handleCreateUser)
	mux.HandleFunc("POST /api/auth/users/{id}/disabled", s.handleSetDisabled)
	mux.HandleFunc("DELETE /api/auth/users/{id}", s.handleDeleteUser)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	if err := dec.Decode(dst); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式错误")
		return false
	}
	return true
}

// setCookie 下发会话 Cookie。
//
// 生命周期:同时给 Expires 与 Max-Age(= 该会话的服务端 expires_at),浏览器才会把它
// 当**持久 Cookie** 存盘(只给其中一个在少数浏览器上会被当成「关浏览器即失效」);
// 两个值与服务端会话有效期同源,不会出现「Cookie 还在、服务端已过期」。
//
// 安全属性:
//   - HttpOnly:JS 读不到(localStorage 里不放 token)。
//   - SameSite=Lax:跨站 POST 不携带,配合 X-CCGSL-Client 头做 CSRF 防护。
//   - Secure:只在 HTTPS 下设置。明文 HTTP 端口映射下加上 Secure 会让浏览器
//     **直接丢弃**这个 Cookie(登录后立刻又变成未登录),故按请求是否经 HTTPS
//     动态决定(r.TLS 或 X-Forwarded-Proto: https)。
func (s *Store) setCookie(w http.ResponseWriter, r *http.Request, token string, exp time.Time) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	maxAge := int(time.Until(exp).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  exp.UTC(),
		MaxAge:   maxAge,
	})
}

func (s *Store) clearCookie(w http.ResponseWriter, r *http.Request) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: secure,
		SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0),
	})
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i > 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return host
}

// handleState 是前端启动时的第一个请求:除了「是否已初始化 / 是否已登录」,
// 还在会话被拒时给出**可读原因**(reason/notice),让登录页能说明为什么被踢回登录。
func (s *Store) handleState(w http.ResponseWriter, r *http.Request) {
	init := s.Initialized()
	resp := map[string]any{"initialized": init, "authenticated": false}
	tok := sessionToken(r)
	if tok == "" {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	u, status := s.LookupEx(tok, envHost(r))
	switch status {
	case LookupOK:
		resp["authenticated"] = true
		resp["user"] = u.public()
	case LookupHostMismatch:
		resp["reason"] = status.String()
		resp["notice"] = HostMismatchMessage
		if host, ok := s.SessionHost(tok); ok {
			resp["session_host"] = host
		}
		resp["request_host"] = envHost(r)
	case LookupExpired:
		resp["reason"] = status.String()
		resp["notice"] = "登录已过期,请重新登录"
	case LookupUnknownToken, LookupUserGone:
		resp["reason"] = status.String()
		resp["notice"] = "登录状态无效(会话已注销或账户已停用),请重新登录"
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Store) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if s.Initialized() {
		writeErr(w, http.StatusConflict, ErrAlreadyInitialized.Error())
		return
	}
	u, err := s.CreateUser(body.Username, body.Password, "admin")
	if err != nil {
		var storageErr *os.PathError
		if errors.As(err, &storageErr) {
			writeErr(w, http.StatusBadRequest, "无法保存管理员账户，请检查数据目录是否可写后重试")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	token, exp, err := s.NewSession(u.ID, r.UserAgent(), clientIP(r), envHost(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "会话创建失败")
		return
	}
	s.setCookie(w, r, token, exp)
	writeJSON(w, http.StatusOK, map[string]any{"user": u.public()})
}

func (s *Store) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	u, err := s.Authenticate(body.Username, body.Password, clientIP(r))
	if err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, ErrTooManyAttempts) {
			code = http.StatusTooManyRequests
		}
		writeErr(w, code, err.Error())
		return
	}
	token, exp, err := s.NewSession(u.ID, r.UserAgent(), clientIP(r), envHost(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "会话创建失败")
		return
	}
	s.setCookie(w, r, token, exp)
	writeJSON(w, http.StatusOK, map[string]any{"user": u.public()})
}

func (s *Store) handleLogout(w http.ResponseWriter, r *http.Request) {
	if tok := sessionToken(r); tok != "" {
		s.DeleteSession(tok)
	}
	s.clearCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) handleMe(w http.ResponseWriter, r *http.Request) {
	tok := sessionToken(r)
	u, status := s.LookupEx(tok, envHost(r))
	if status != LookupOK {
		writeErr(w, http.StatusUnauthorized, s.unauthorizedMessage(status, tok, r))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u.public()})
}

func (s *Store) handlePassword(w http.ResponseWriter, r *http.Request) {
	tok := sessionToken(r)
	u, status := s.LookupEx(tok, envHost(r))
	if status != LookupOK {
		writeErr(w, http.StatusUnauthorized, s.unauthorizedMessage(status, tok, r))
		return
	}
	var body struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if err := s.ChangePassword(u.ID, body.Current, body.Next); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, ErrInvalidCredentials) {
			code = http.StatusUnauthorized
		}
		writeErr(w, code, err.Error())
		return
	}
	// 改密后仅保留当前会话,其余会话失效。
	s.DeleteUserSessions(u.ID)
	exp, err := s.reissue(tok, u.ID, r)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "会话续期失败")
		return
	}
	s.setCookie(w, r, tok, exp)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) reissue(token, userID string, r *http.Request) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp := time.Now().Add(sessionTTL)
	s.sessions[token] = &session{Token: token, UserID: userID, CreatedAt: time.Now(), ExpiresAt: exp,
		UserAgent: r.UserAgent(), IP: clientIP(r), Host: envHost(r)}
	if err := s.save(filepath.Join(s.dir, "sessions.json"), s.sessions); err != nil {
		return time.Time{}, err
	}
	return exp, nil
}

func requireAdmin(w http.ResponseWriter, r *http.Request) (*User, bool) {
	u, ok := UserFrom(r)
	if !ok {
		// 直接调用(未过 Gate)时兜底自查。
		writeErr(w, http.StatusUnauthorized, "未登录或会话已过期")
		return nil, false
	}
	if u.Role != RoleAdmin {
		writeErr(w, http.StatusForbidden, AdminRequiredMessage)
		return nil, false
	}
	return u, true
}

func (s *Store) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": s.ListUsers()})
}

func (s *Store) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	u, err := s.CreateUser(body.Username, body.Password, body.Role)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u.public()})
}

func (s *Store) handleSetDisabled(w http.ResponseWriter, r *http.Request) {
	me, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var body struct {
		Disabled bool `json:"disabled"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if id == me.ID && body.Disabled {
		writeErr(w, http.StatusBadRequest, "不能禁用当前登录账户")
		return
	}
	if err := s.SetDisabled(id, body.Disabled); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	me, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if id == me.ID {
		writeErr(w, http.StatusBadRequest, "不能删除当前登录账户")
		return
	}
	if err := s.DeleteUser(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// String 便于日志输出(不暴露口令)。
func (u Public) String() string {
	return fmt.Sprintf("%s(%s)", u.Username, u.Role)
}
