package coreyun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 凭据落盘(Linux 口径)。
//
// 落点(数据目录由面板的 `--data` 决定,见 internal/datadir):
//
//	<dataDir>/coreyun/cloud_account.json   通行证:token / userId / phoneMasked / expiresAtMs (+ 配额缓存)
//	<dataDir>/coreyun/ai_account.json      官方 AI 凭据(账号):16 个契约键(+ 取值时刻 / 百分比来源标记)
//	<dataDir>/coreyun/ai_account_anon.json 免登录公共池凭据:**独立文件**(+ `anonymous:true` 标记)
//
// 目录 0700、文件 0600、**原子写**(同目录 temp → fsync → rename → fsync 目录)。
//
// # 与桌面端的映射(键名逐字一致,容器格式不同)
//
//	桌面端                              Linux 端口
//	dataPath("CCGSL/cloud_account.bin") <dataDir>/coreyun/cloud_account.json
//	8 字节头 + DPAPI 密文                纯 JSON 明文
//	AccountState{token,userId,phoneMasked,expiresAtMs}
//	dataPath("CCGSL/ai_account.bin")    <dataDir>/coreyun/ai_account.json
//	dataPath("CCGSL/ai_account_anon.bin") <dataDir>/coreyun/ai_account_anon.json
//
// 字段名沿用桌面端的 AccountState 键名 —— 将来若做配置/凭据互通,键名级一致;
// AI 侧同理(AiCredential 的 16 个键就是服务端契约本身:9 个旧键 + 服务端 5d15c85 增的
// state/pool/blocked/notice/noticeText + 服务端 bef6164 增的 anonymous/day;
// 落盘口径见 client.go 的 AiAccount 注释)。
//
// # 两个 AI 凭据文件为什么必须分家(而不是一个文件里存两份)
//
//   - **登出只清账号那一份**(`ai_account.json`):公共池凭据是"这台机器免登录也能用 AI"
//     的凭据,它不属于任何账号。桌面端口径一致(`clearAiAccount()` 只删账号文件,
//     见 core/CCGSLAuthClient.cpp:677,691 在 531fcb4..HEAD 区间内 0 行改动)。
//   - **"换用户必换 Key"**:账号文件只放账号凭据 ⇒ 换一个通行证登录不会用到上一个人的 Key。
//   - 桌面用 DPAPI 的**说明串**(`kAccountDesc` / `kAnonDesc`)当"这个 blob 属于哪个文件"
//     的可校验标记,解密后逐字比对 ⇒ **互换文件立刻失败**。Linux 没有 DPAPI,等价物是
//     文件里的 `anonymous` 标记 + 文件名,**读写两侧都校验**(见 aiCredentialFile)。
//
// # 安全口径(诚实声明:**降级**,不是等价)
//
// 桌面端的 DPAPI(CryptProtectData,当前用户作用域)让"拿到文件的人换个用户/换台机器
// 都解不开"。Linux 没有等价物,这里只有 inode 权限:
//
//	0600 挡得住:同机其它普通用户。
//	0600 挡不住:root、同 uid 的其它进程(例如任何以当前用户身份运行的 MCP/脚本)、
//	             整目录/整机镜像的离线读取、备份快照、以及被 dump 的内存。
//
// 公共池凭据与账号凭据在这一点上**没有任何区别**:两个文件都是 0600 明文 JSON,
// 池子 Key 也是本机可用的秘密(拿到它就能花掉今天的公共额度)⇒ 不给池子文件任何
// "反正不是账号"的降级理由。
//
// 本包**不做**自造加密:没有可信密钥来源时,密钥只能与密文同处一台机器、同一目录、
// 同一 uid、同一份备份 ⇒ 那只是安全剧场,还会制造"已经加密了"的错觉。
// 真正的加固路径是内核/桌面密钥环(Secret Service / TPM),属独立产品决策。
//
// # 坏文件与登出
//
//   - 坏文件(非 JSON / token 字段类型不对 / token 为空 / **标记与文件名不符**)⇒
//     删掉坏文件 + 记一行不含秘密的日志 + 返回空结构(不等于抛异常)。
//   - 登出 ⇒ **账号那份**无条件删除(`cloud_account.json` + `ai_account.json`);
//     公共池那份**保留**(见上面"两个文件为什么必须分家")。

// 文件名。刻意不用桌面端的 `.bin`:内容不是 DPAPI blob,名字要如实反映格式。
const (
	storeDirName          = "coreyun"
	accountFileName       = "cloud_account.json"
	aiAccountFileName     = "ai_account.json"
	aiAnonAccountFileName = "ai_account_anon.json"
)

// aiCredentialFile 把"一个 AI 凭据文件"折成一份**声明**(文件名 + 模式位 + 日志名)。
//
// 为什么要一个类型而不是两个 bool 参数:读侧与写侧**必须**用同一份声明 ——
// 读 `ai_account_anon.json` 说成账号凭据(或反过来)正是桌面端用 DPAPI 说明串防住的那件事
// (把池子 Key 当成账号 Key 用)。把文件名与模式位绑在同一个值里,漏改一侧在类型上就写不出来。
type aiCredentialFile struct {
	// anonymous 是这个文件**只能**装什么(读侧校验、写侧强制)。
	anonymous bool
	// name 是文件名。
	name string
	// logName 是日志里用的名字(**只写文件名,绝不写路径**:日志不带数据目录)。
	logName string
}

var (
	// aiCredentialFileAccount:账号凭据文件(历史值,永远不变名)。
	aiCredentialFileAccount = aiCredentialFile{anonymous: false, name: aiAccountFileName, logName: aiAccountFileName}
	// aiCredentialFileAnon:免登录公共池凭据文件(桌面 ai_account_anon.bin 的对应物)。
	aiCredentialFileAnon = aiCredentialFile{anonymous: true, name: aiAnonAccountFileName, logName: aiAnonAccountFileName}
)

// aiAccountOnDisk 是 **AI 凭据文件的磁盘形态**:一个信封包着凭据本身。
//
// 为什么要有信封(而不是直接落 AiAccount):文件里必须有一个**属于文件、不属于服务端契约**
// 的字段 —— `anonymous` 标记。它是桌面 DPAPI 说明串的等价物:
//
//	读 ai_account_anon.json 但标记不是 true ⇒ 当**坏文件丢弃**(绝不当成有效凭据);
//	读 ai_account.json 但标记是 true     ⇒ 同上。
//
// 于是 ls/cp/mv 把两个文件对上号(或手工拷一份)只会得到"那个文件被丢弃",绝不会得到
// "池子 Key 被当成账号 Key 用"(那是危险的那一侧:账号凭据的闸门更严,池子更松)。
//
// 为什么标记不能只靠"文件名":文件名是**外部**事实(用户/脚本/备份还原都能改),
// 而闸门的宽严取决于模式位;把模式位写进文件内容并对不上就丢弃,才是可校验的。
type aiAccountOnDisk struct {
	// Anonymous 是这个文件的模式位(true = 公共池)。**不是**服务端契约键 ——
	// 服务端 `anonymous` 只出现在 HTTP 响应里;这里是它在磁盘上的落点。
	Anonymous bool `json:"anonymous"`
	// 其余键原样内联,与修复前的文件格式**兼容**(旧文件没有 anonymous 键 ⇒ false)。
	AiAccount
}

// Account 是本地通行证凭据(字段名 = 桌面端 AccountState 的键名)。
type Account struct {
	Token       string `json:"token"`
	UserID      string `json:"userId"`
	PhoneMasked string `json:"phoneMasked"`
	ExpiresAtMS int64  `json:"expiresAtMs"`
	// Quota 是最近一次 /me 的缓存(Linux 附加键:让状态接口可以**纯本地**回答,
	// 不必每次轮询都打网络)。
	Quota *QuotaCache `json:"quota,omitempty"`
	// FetchedAtMS 是本次凭据写入时刻(诊断用,不参与鉴权决策)。
	FetchedAtMS int64 `json:"fetchedAtMs,omitempty"`
}

// QuotaCache 是 /me 的非秘密缓存(配额数字,前端可直接展示)。
type QuotaCache struct {
	QuotaBytes   int64 `json:"quotaBytes"`
	UsedBytes    int64 `json:"usedBytes"`
	TrashedBytes int64 `json:"trashedBytes"`
	BackupCount  int   `json:"backupCount"`
	FetchedAtMS  int64 `json:"fetchedAtMs"`
}

// IsLoggedIn 复刻桌面端语义:token 非空,且到期时间未知(0)或尚未到期。
//
// **客户端不做主动续期**(只有显式调用路径),缺失 token 的请求直接短路、一个字节都不发。
func (a Account) IsLoggedIn(now time.Time) bool {
	if strings.TrimSpace(a.Token) == "" {
		return false
	}
	if a.ExpiresAtMS == 0 {
		return true
	}
	return now.UnixMilli() < a.ExpiresAtMS
}

// ExpiresAt 把 expiresAtMs 折成时间;未知返回零值。
func (a Account) ExpiresAt() time.Time {
	if a.ExpiresAtMS == 0 {
		return time.Time{}
	}
	return time.UnixMilli(a.ExpiresAtMS).UTC()
}

// Store 是凭据文件仓库。
type Store struct {
	dir string
}

// NewStore 创建(必要时建目录 0700)。
func NewStore(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("凭据目录为空(数据目录未就绪)")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建凭据目录失败:%w", err)
	}
	// 目录已存在但权限更宽(例如历史遗留 0755)⇒ 收紧到 0700。
	if st, err := os.Stat(dir); err == nil && st.Mode().Perm() != 0o700 {
		_ = os.Chmod(dir, 0o700)
	}
	return &Store{dir: dir}, nil
}

// Dir 返回凭据目录。
func (s *Store) Dir() string { return s.dir }

// AccountPath / AiAccountPath / AiAnonAccountPath 返回三个凭据文件的绝对路径。
func (s *Store) AccountPath() string   { return filepath.Join(s.dir, accountFileName) }
func (s *Store) AiAccountPath() string { return filepath.Join(s.dir, aiAccountFileName) }

// AiAnonAccountPath 是**免登录公共池**凭据文件的路径(与账号那份分家)。
func (s *Store) AiAnonAccountPath() string {
	return filepath.Join(s.dir, aiAnonAccountFileName)
}

// LoadAccount 读通行证;坏文件 ⇒ 删除 + 空结构(永不 panic/永不抛)。
func (s *Store) LoadAccount() Account {
	var a Account
	raw, err := os.ReadFile(s.AccountPath())
	if err != nil {
		return a
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		logf("coreyun: 凭据文件无法解析,已丢弃 path=%s", accountFileName)
		_ = os.Remove(s.AccountPath())
		return Account{}
	}
	if strings.TrimSpace(a.Token) == "" {
		// 没有 token 的凭据文件没有意义(等价"未登录")⇒ 一并清掉。
		logf("coreyun: 凭据文件缺少 token,已丢弃 path=%s", accountFileName)
		_ = os.Remove(s.AccountPath())
		return Account{}
	}
	// 文件权限被放宽过(例如用户 chmod 过)⇒ 收紧并记一行(不含任何秘密)。
	if st, err := os.Stat(s.AccountPath()); err == nil && st.Mode().Perm()&0o077 != 0 {
		logf("coreyun: 凭据文件权限过宽(%04o),已收紧到 0600 path=%s", st.Mode().Perm(), accountFileName)
		_ = os.Chmod(s.AccountPath(), 0o600)
	}
	return a
}

// SaveAccount 原子写通行证(0600)。
func (s *Store) SaveAccount(a Account) error {
	if strings.TrimSpace(a.Token) == "" {
		return errors.New("拒绝写入空 token 的凭据")
	}
	unlock := s.lockAccountState()
	defer unlock()
	return s.writeAtomic(accountFileName, a)
}

// ClearAccount 删除通行证文件(不存在也算成功 —— 幂等)。
func (s *Store) ClearAccount() error {
	unlock := s.lockAccountState()
	defer unlock()
	return removeQuietly(s.AccountPath())
}

// LoadAiAccount 读**账号**AI 凭据;坏文件 ⇒ 删除 + 空结构。
func (s *Store) LoadAiAccount() AiAccount { return s.loadAiAccountFile(aiCredentialFileAccount) }

// LoadAnonAiAccount 读**免登录公共池**AI 凭据;坏文件 ⇒ 删除 + 空结构。
func (s *Store) LoadAnonAiAccount() AiAccount { return s.loadAiAccountFile(aiCredentialFileAnon) }

// loadAiAccountFile 是两个 AI 凭据文件**共用**的读侧(桌面 loadFromFile(path, desc,
// anonymousFile) 的 Go 形态)。
//
// 三道校验:① JSON 能解析;② 模式标记与文件名**相符**;③ virtualKey 非空。
// 任一条不过 ⇒ **删掉文件 + 记一行不含秘密的日志 + 空结构**(与既有坏文件口径一致)。
// 模式位**按文件定死**(不信文件里写的那个之外的任何来源),所以返回的
// `a.Anonymous` 恒等于文件声明 —— 下游(闸门/额度判据)只需看这一个字段。
func (s *Store) loadAiAccountFile(f aiCredentialFile) AiAccount {
	var st AiAccount
	path := filepath.Join(s.dir, f.name)
	raw, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	var disk aiAccountOnDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		logf("coreyun: AI 凭据文件无法解析,已丢弃 path=%s", f.logName)
		_ = os.Remove(path)
		return AiAccount{}
	}
	// ★ 标记校验(DPAPI 说明串的等价物):文件写着自己属于哪个模式,对不上就是坏文件。
	// 不校验的后果是把**池子** Key 当成**账号** Key(或反过来):前者的闸门更松
	// (额度永不算用尽、dry 不拦),等于让远端一个字段决定本地闸门 —— 所以这一条是硬的。
	if disk.Anonymous != f.anonymous {
		logf("coreyun: AI 凭据文件模式不符,已丢弃 path=%s", f.logName)
		_ = os.Remove(path)
		return AiAccount{}
	}
	st = disk.AiAccount
	if strings.TrimSpace(st.VirtualKey) == "" {
		logf("coreyun: AI 凭据文件缺少 virtualKey,已丢弃 path=%s", f.logName)
		_ = os.Remove(path)
		return AiAccount{}
	}
	// 模式位**由文件定死**(不信载荷里的任何其它来源),与桌面 :270/:296 同口径。
	st.Anonymous = f.anonymous
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		logf("coreyun: AI 凭据文件权限过宽(%04o),已收紧到 0600 path=%s", info.Mode().Perm(), f.logName)
		_ = os.Chmod(path, 0o600)
	}
	return st
}

// SaveAiAccount 原子写**账号**AI 凭据(0600)。virtualKey 为空 ⇒ 拒绝(不落"空凭据")。
func (s *Store) SaveAiAccount(a AiAccount) error {
	return s.saveAiAccountFile(aiCredentialFileAccount, a)
}

// SaveAnonAiAccount 原子写**免登录公共池**AI 凭据(0600;同一套原子写与权限纪律)。
func (s *Store) SaveAnonAiAccount(a AiAccount) error {
	return s.saveAiAccountFile(aiCredentialFileAnon, a)
}

// saveAiAccountFile 是两个 AI 凭据文件**共用**的写侧(桌面 saveToFile 的 Go 形态)。
//
// 写侧的 mode 由**文件声明**决定,不由入参决定:即使调用方递进来的 a.Anonymous 说反了,
// 落盘的那个文件也只会拿它自己那一份标记 ⇒ 两个文件永远不可能被"写成对方的模式"。
func (s *Store) saveAiAccountFile(f aiCredentialFile, a AiAccount) error {
	if strings.TrimSpace(a.VirtualKey) == "" {
		return errors.New("拒绝写入空 virtualKey 的 AI 凭据")
	}
	if a.FetchedAtMS == 0 {
		a.FetchedAtMS = time.Now().UnixMilli()
	}
	a.Anonymous = f.anonymous // ★ 模式位由文件定死(读侧会逐字校验)
	return s.writeAtomic(f.name, aiAccountOnDisk{Anonymous: f.anonymous, AiAccount: a})
}

// ClearAiAccount 删除**账号**AI 凭据文件(幂等)。
//
// ⚠ 它**不碰**公共池那一份:登出只清账号凭据是**故意**的(见文件头"两个 AI 凭据文件为什么
// 必须分家";桌面 CCGSLAuthClient.cpp 在 531fcb4..5c7dbd9 区间内 0 行改动,只删账号文件)。
func (s *Store) ClearAiAccount() error {
	return removeQuietly(filepath.Join(s.dir, aiAccountFileName))
}

// ClearAnonAiAccount 删除**免登录公共池**凭据文件(幂等)。
//
// 唯一调用方是"账号凭据成功到手"那条路径:不清的话,登出/取不到账号凭据时客户端会
// "悄悄"继续用池子 Key,而界面显示的是登录态 —— 那会让「登录后即可不受限制」变成一句
// 界面上的谎话(桌面 refreshAccountCredentialLocked 同一条)。
func (s *Store) ClearAnonAiAccount() error {
	return removeQuietly(filepath.Join(s.dir, aiAnonAccountFileName))
}

// AiCredentialPresence 报告两个 AI 凭据文件**各自**有没有一份可用凭据。
//
// 两个 bool 分开给(而不是一个"有没有凭据"):登录引导的判据要区分
// "账号凭据在(不用引导)"、"只有池子凭据(**Anonymous 是工作状态**)"、
// "两份都没有(该给升级入口)"—— 三者对用户说的话完全不同(桌面 aiCredentialPresence 同形)。
type AiCredentialPresence struct {
	Account   bool `json:"account"`
	Anonymous bool `json:"anonymous"`
}

// AiCredentialPresence 读盘判定两个凭据文件(纯本地,不打网络)。
func (s *Store) AiCredentialPresence() AiCredentialPresence {
	return AiCredentialPresence{
		Account:   strings.TrimSpace(s.LoadAiAccount().VirtualKey) != "",
		Anonymous: strings.TrimSpace(s.LoadAnonAiAccount().VirtualKey) != "",
	}
}

// writeAtomic 原子写:同目录 temp(0600)→ fsync → rename → fsync 目录。
//
// 为什么必须原子:token 是"有或没有"的单一事实来源,半截文件会让下次启动既读不出凭据
// 又留下一个坏文件(桌面端对坏文件的处理是"删掉",那等于把用户静默登出)。
// rename 在同目录内是原子的 ⇒ 读侧要么看到旧的完整内容,要么看到新的完整内容。
func (s *Store) writeAtomic(name string, v any) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("创建凭据目录失败:%w", err)
	}
	buf, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化凭据失败:%w", err)
	}
	final := filepath.Join(s.dir, name)
	tmp := final + ".tmp"
	// 0600 起手(O_CREATE|O_TRUNC + 显式 mode;后续写入不改变权限)。
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("创建临时凭据文件失败:%w", err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("写入临时凭据文件失败:%w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("同步临时凭据文件失败:%w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("关闭临时凭据文件失败:%w", err)
	}
	// 权限兜底:某些 umask/文件系统组合下 mode 可能被放宽。
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("设置凭据文件权限失败:%w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("替换凭据文件失败:%w", err)
	}
	// rename 的持久性靠目录 fsync(尽力而为:某些文件系统不支持对目录 fsync)。
	if d, err := os.Open(s.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// removeQuietly 删除文件:**不存在也算成功**(幂等)。
func removeQuietly(path string) error {
	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	return err
}

// StoreDirFor 返回数据目录下的凭据目录(供 api 层构造 Store)。
func StoreDirFor(dataDir string) string {
	return filepath.Join(dataDir, storeDirName)
}
