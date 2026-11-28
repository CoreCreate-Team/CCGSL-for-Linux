// Package server 管理 Minecraft 服务器进程:创建/启动/停止/控制台输出。
// 控制台走 PTY(等价于 Windows 版 ConPty 桥),输出进环形缓冲并广播给 SSE。
package server

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/snapshotfile"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

type Record struct {
	Name         string   `json:"name"`
	Type         string   `json:"server_type"`
	Version      string   `json:"mc_version"`
	CoreFile     string   `json:"core_file_name"`
	JavaPath     string   `json:"java_path"`
	MinMemMB     int      `json:"min_memory"`
	MaxMemMB     int      `json:"max_memory"`
	OutputDecode string   `json:"output_decoding"` // utf-8 / GB18030 / ansi
	InputEncode  string   `json:"input_encoding"`
	Args         []string `json:"args,omitempty"`
	StopCommands []string `json:"stop_commands,omitempty"`
	Running      bool     `json:"running"`
	AutoRestart  bool     `json:"restart_when_crashed"`
	CreatedAt    int64    `json:"first_start_time"`
	// MemoryUnit 记录内存显示单位(M / G),与 Windows 版记录一致。
	MemoryUnit string `json:"memory_unit,omitempty"`
	// AppID / Ports 仅 Steam 游戏服务器使用(部署时取自 egg 定义)。
	AppID string `json:"appid,omitempty"`
	Ports []int  `json:"ports,omitempty"`
	// AcceptEULA 为「自动同意 Mojang EULA」勾选状态;nil 视为同意(旧记录兼容)。
	AcceptEULA *bool `json:"accept_eula,omitempty"`
	// ExternalDir 非空表示导入的外部文件夹(不复制、不删除原文件)。
	ExternalDir string `json:"external_dir,omitempty"`
	// McServer 表示导入的这个文件夹确实是 Minecraft 服务端(导入时探测得出)。
	//
	// 用途:决定是否保留 MC 专属功能(编辑配置文件/计划任务/错误分析/服务器设置)。
	// 「脚本启动方式」导入的服务器 Type 记成 external,并不等于"不是 MC"。
	//
	// 用指针区分三态:字段缺失(旧记录,还没判过)/ 明确 true / 明确 false。
	// 缺失时由 loadRecords 走一次 migrateMcServerFlags 补判并落盘。
	McServer *bool `json:"mc_server,omitempty"`
	// ExtraData 是每服配置里的**自由 JSON 对象**(与桌面版 ServerConfig::extra_data 同形:
	// 面板对它整体透传,加一个键不用改任何序列化代码)。
	//
	// 目前唯一的键是云存档的每服务器「备份内容选择」`extra_data.backup_content`
	// (云存档数据面的落点与权威排序见 internal/cloudsave/content.go)。它必须住在
	// Record 上:每服配置留档是**这个结构体的逐字段副本**(perserverconfig.go),
	// 任何一次设置保存/改名/启动期对齐都会从 Record 重写那份文件 —— 不在这里带一份,
	// 用户的选择就会被下一次设置保存静默清掉(桌面端 extraDataPreserved 不变量防的正是这件事)。
	ExtraData map[string]any `json:"extra_data,omitempty"`
}

// ProcOutput 是「全局控制台事件流」的一帧:哪个服务器的输出 + 输出内容。
// 供 GET /api/servers/events 使用(见 Manager.SubscribeAll)。
type ProcOutput struct {
	Server string `json:"server"`
	Data   []byte `json:"-"`
}

type Manager struct {
	createMu sync.Mutex // Serialize lifecycle changes, process creation and directory leases.
	// directoryOps protects destructive background work across record aliases.
	// Both the map and its checks are protected by createMu, not mu.
	directoryOps map[string]string
	// directoryAccess is shared by ordinary reads/writes which must not cross a
	// restore commit. It is protected by createMu and permits hot edits/backups.
	directoryAccess map[string]map[string]int
	cfg             *config.Config
	mu              sync.Mutex
	servers         map[string]*proc
	recordSaveMu    sync.Mutex
	recordLoadErr   error
	// allSubs 是「全部服务器控制台」订阅者(GET /api/servers/events 用,受 mu 保护):
	// 一条 SSE 覆盖所有服务器,避免每个详情窗口各占一条 HTTP/1.1 连接把浏览器连接池
	// 占满(与 download.Manager.allSubs 同构)。
	allSubs map[chan ProcOutput]struct{}
	// OnProc synchronously updates process monitoring. A callback must not call
	// blocking Shutdown itself: shutdown drains callbacks as part of pump completion.
	OnProc func(name string, pid int, running bool)

	// closed 表示进程正在退出(Shutdown 已调用):此后不再启动任何进程,
	// 排队中的「崩溃后自动重启」也会放弃(见 autorestart.go)。
	closed bool
	// pumps is registered under mu in the spawn commit, before Shutdown can set
	// closed. Completion includes the final notification, persistence and cleanup.
	pumps        sync.WaitGroup
	shutdownDone chan struct{} // protected by mu; all Shutdown callers share it
	// done 在 Shutdown 时关闭,用于打断自动重启的退避等待。
	done chan struct{}
	// 自动重启退避参数(留零值即用 autorestart.go 里的生产默认值;单测可缩短)。
	restartBase     time.Duration
	restartDelayMax time.Duration
	restartTries    int
}

type proc struct {
	rec      Record
	cmd      *exec.Cmd
	ptyFile  *os.File
	cancel   context.CancelFunc
	out      *ring
	subs     map[chan []byte]struct{}
	subsMu   sync.Mutex
	stopOnce sync.Once

	// 运行阶段与最近一次退出信息(受 Manager.mu 保护):
	// state 取值 stopped / starting / running / failed;reason 为失败原因(中文,可直接展示)。
	state     string
	reason    string
	exitCode  *int
	startedAt time.Time
	exitedAt  time.Time
	// stopping 表示本次退出由用户主动停止/强制终止触发,不记为「启动失败」。
	stopping bool
	// 崩溃后自动重启状态(受 Manager.mu 保护,见 autorestart.go):
	//   restartPending 退避等待中(用户点「停止」应能取消);
	//   restartCount   连续自动重启次数(稳定运行 autoRestartStableUptime 后清零);
	//   restartNote    追加在 reason 末尾的「将在 N 秒后自动重启…」说明(取消时原样摘掉)。
	restartPending bool
	restartCount   int
	restartNote    string
}

const ringSize = 256 * 1024

// startGrace 启动宽限期:进程在此时间内自行退出视为「启动失败」,退出码与控制台尾部
// 会被记入运行状态(reason)与控制台缓冲,便于前端与 MCP 查询。
const startGrace = 3 * time.Second

type ring struct {
	mu  sync.Mutex
	buf []byte
}

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.buf = append(r.buf, p...)
	if len(r.buf) > ringSize {
		r.buf = r.buf[len(r.buf)-ringSize:]
	}
	r.mu.Unlock()
	return len(p), nil
}

func (r *ring) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.buf...)
}

// reset 清空缓冲(「停止时清空控制台」用):清的是**服务端**的 ring,不只糊一层 UI。
func (r *ring) reset() {
	r.mu.Lock()
	r.buf = nil
	r.mu.Unlock()
}

func NewManager(cfg *config.Config) *Manager {
	m, _ := NewManagerChecked(cfg)
	return m
}

// NewManagerChecked keeps an unreadable existing list intact and prevents a
// normal startup from treating it as an empty installation.
func NewManagerChecked(cfg *config.Config) (*Manager, error) {
	m := &Manager{cfg: cfg, servers: map[string]*proc{}, allSubs: map[chan ProcOutput]struct{}{}, done: make(chan struct{})}
	_ = os.MkdirAll(cfg.ServerRoot(), 0o755)
	if err := m.loadRecords(); err != nil {
		m.recordLoadErr = err
		return m, err
	}
	m.syncAllPerServerConfigs()
	return m, nil
}

func (m *Manager) loadRecords() error {
	raw, err := snapshotfile.Read(m.cfg.Path("CCGSL_ServerList.json"), 16<<20)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("无法读取服务器列表：%w", err)
	}
	var list struct {
		Servers []Record `json:"CCGSLServerList"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return fmt.Errorf("服务器列表 JSON 无效，字节位置 %d", syntax.Offset)
		}
		return errors.New("服务器列表格式无效")
	}

	changed := false
	for _, r := range list.Servers {
		r.Running = false
		rec := r
		if migrateMcServerFlags(&rec) {
			changed = true
		}
		// 启动时兜底采纳:目录里已经有核心 jar 而记录里空着 → 按文件名补上,
		// 前端拿到的 core_file_name 才准确,「还没有核心」的提示不会误报。
		if adoptCoreFile(&rec, m.recDir(rec)) != "" {
			changed = true
		}
		m.servers[r.Name] = &proc{rec: rec, out: &ring{}, subs: map[chan []byte]struct{}{}}
	}
	if changed {
		// 补判结果立刻落盘:升级后只跑一遍,之后不再重复扫目录。
		m.saveRecords()
	}
	return nil
}

// migrateMcServerFlags 给"导入时还没有 mc_server 字段"的旧记录补上判定结果。
// 判定依据与导入时完全一致(IsMcServerFolder),只处理脚本启动方式(external/custom)
// 的记录;返回是否发生了修改。
func migrateMcServerFlags(rec *Record) bool {
	if rec == nil || rec.McServer != nil {
		return false // 已经判过(含明确的 false):不要每次启动都重新扫目录
	}
	if rec.Type != "external" && rec.Type != "custom" {
		// 非脚本方式的服务器本来就有完整功能,不需要这个标记(保持 nil)。
		return false
	}
	if strings.TrimSpace(rec.ExternalDir) == "" {
		// 没有外部目录的纯自定义脚本:没有可探测的痕迹,按非 MC 处理。
		v := false
		rec.McServer = &v
		return true
	}
	v := IsMcServerFolder(DetectFolder(rec.ExternalDir))
	rec.McServer = &v
	return true
}

// saveRecords 落盘全部服务器记录。
//
// 它读的是受 m.mu 保护的共享状态(servers 映射与每服记录),而且**所有调用方都在锁外
// 调它**(pump 进程退出、Start、Create、Delete、Rename、UpdateSettings…),所以快照必须
// 由它自己在锁内取:否则任何持锁改状态的合法调用方(改设置、新建/删除服务器、重命名)
// 都会与它竞争,读到的还可能是半写的映射项(nil → 直接 panic)。
// 文件 IO 仍在锁外做,与 Create「文件 IO 不应持锁」的纪律一致。
func (m *Manager) saveRecords() {
	if m.recordLoadErr != nil {
		return
	}
	m.recordSaveMu.Lock()
	defer m.recordSaveMu.Unlock()
	m.mu.Lock()
	servers := m.recordsSnapshotLocked()
	m.mu.Unlock()
	m.writeRecords(servers)
}

// recordsSnapshotLocked 取一份全部服务器记录的副本(与 syncAllPerServerConfigs 同一手法)。
// 调用方须持有 m.mu。
func (m *Manager) recordsSnapshotLocked() []Record {
	var out []Record
	for _, p := range m.servers {
		out = append(out, p.rec)
	}
	return out
}

// recordSnapshotLocked 取**一台**服务器记录的副本(调用方须持有 m.mu)。
//
// 「锁外的读改」是本包踩过的坑(见 saveRecords 的注释):记录字段(含 Args/ExtraData
// 这类切片/映射头)一律在锁内拷出来,锁外只用副本。返回 false 表示记录已不在库里。
func (m *Manager) recordSnapshotLocked(name string) (Record, bool) {
	p, ok := m.servers[name]
	if !ok {
		return Record{}, false
	}
	return p.rec, true
}

// writeRecords 把记录快照写进全局列表(锁外调用,不读任何共享状态)。
func (m *Manager) writeRecords(servers []Record) {
	type list struct {
		Servers []Record `json:"CCGSLServerList"`
	}
	b, err := json.MarshalIndent(list{Servers: servers}, "", "  ")
	if err != nil {
		log.Print("服务器列表无法编码，保留已保存的文件")
		return
	}
	if err := snapshotfile.Write(m.cfg.Path("CCGSL_ServerList.json"), b, 0o600); err != nil {
		log.Printf("无法保存服务器列表：%v", err)
	}
}

// List 返回全部服务器(稳定顺序按名称)。
func (m *Manager) List() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Record, 0, len(m.servers))
	for _, p := range m.servers {
		out = append(out, p.rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// reservedNames 与 Windows 版一致:禁止与系统/文件系统保留名冲突。
var reservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// ValidateName 校验服务器名(字符表与 Windows 版 CCGSLServerManager 一致)。
func ValidateName(name string) error {
	if name == "." || strings.ContainsAny(name, "\x00\r\n") {
		return fmt.Errorf("服务器名无效")
	}
	if name == "" {
		return fmt.Errorf("服务器名不能为空")
	}
	if len([]rune(name)) > 64 {
		return fmt.Errorf("服务器名过长(最多 64 个字符)")
	}
	if strings.ContainsAny(name, "\\/:*?\"<>|") {
		return fmt.Errorf(`服务器名不能包含 \ / : * ? " < > | 等字符`)
	}
	if strings.TrimSpace(name) != name {
		return fmt.Errorf("服务器名首尾不能有空格")
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("服务器名不能包含 ..")
	}
	if reservedNames[strings.ToLower(name)] {
		return fmt.Errorf("服务器名 %s 为系统保留名", name)
	}
	return nil
}

func (m *Manager) Get(name string) (Record, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.servers[name]
	if !ok {
		return Record{}, false
	}
	return p.rec, true
}

// Dir 返回服务器的实际目录:导入的外部文件夹用 ExternalDir,其余在开服目录下。
func (m *Manager) Dir(name string) string {
	m.mu.Lock()
	p, ok := m.servers[name]
	dir := ""
	if ok {
		// 目录按记录算,而记录字段受 m.mu 保护 ⇒ 必须在锁内算完再解锁
		// (recDir 与 Dir(name) 同语义,但它自己不加锁,所以只能在锁内调用)。
		dir = m.recDir(p.rec)
	}
	m.mu.Unlock()
	if ok {
		return dir
	}
	return filepath.Join(m.cfg.ServerRoot(), name)
}

// recDir 与 Dir(name) 同语义,但只按记录算目录(loadRecords 期间记录还没入库)。
func (m *Manager) recDir(rec Record) string {
	if strings.TrimSpace(rec.ExternalDir) != "" {
		return rec.ExternalDir
	}
	return filepath.Join(m.cfg.ServerRoot(), rec.Name)
}

// IsExternal 判断是否管理外部文件夹(不复制、不删除原文件)。
func (m *Manager) IsExternal(name string) bool {
	rec, ok := m.Get(name)
	return ok && rec.ExternalDir != ""
}

// DetectFolder 扫描一个已存在的服务端文件夹,识别核心/脚本/模组/插件/配置/Java。
func DetectFolder(dir string) map[string]any {
	out := map[string]any{"dir": dir, "exists": false}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return out
	}
	out["exists"] = true
	core := ""
	script := ""
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		switch {
		case strings.HasSuffix(lower, ".jar") && core == "":
			core = name
		case lower == "start.sh" || lower == "start.bat" || lower == "run.sh" ||
			lower == "start-server.sh" || lower == "server.sh":
			if script == "" {
				script = name
			}
		}
	}
	// 子目录里的核心(如 Server/xxx.jar)。
	if core == "" {
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			if core == "" && strings.HasSuffix(strings.ToLower(info.Name()), ".jar") {
				if rel, err := filepath.Rel(dir, p); err == nil {
					core = filepath.ToSlash(rel)
				}
			}
			return nil
		})
	}
	mods, plugins := 0, 0
	if es, err := os.ReadDir(filepath.Join(dir, "mods")); err == nil {
		mods = len(es)
	}
	if es, err := os.ReadDir(filepath.Join(dir, "plugins")); err == nil {
		plugins = len(es)
	}
	_, propsErr := os.Stat(filepath.Join(dir, "server.properties"))
	out["core_file"] = core
	out["script"] = script
	out["mods"] = mods
	out["plugins"] = plugins
	out["has_properties"] = propsErr == nil
	out["bedrock"] = fileExists(filepath.Join(dir, "bedrock_server"))
	out["forge"] = fileExists(filepath.Join(dir, "libraries")) ||
		fileExists(filepath.Join(dir, "run.sh"))
	// Windows 版导入摘要需要的字段:核心类型 / MC 版本 / 目录名 / 启动脚本候选。
	out["folder_name"] = filepath.Base(filepath.Clean(dir))
	out["core_type"] = DetectCoreType(core)
	out["mc_version"] = mcVersionFromName(core)
	scripts := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		if strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".bat") ||
			strings.HasSuffix(lower, ".cmd") {
			scripts = append(scripts, e.Name())
		}
	}
	sort.Strings(scripts)
	out["scripts"] = scripts
	// MC 判定结果一并给出:导入页与导入处理器都直接读这个字段,避免两处各写一套规则。
	out["mc_server"] = IsMcServerFolder(out)
	return out
}

// IsMcServerFolder 判断 DetectFolder 的结果是否指向一个 Minecraft 服务端。
//
// 不能只看"文件夹里有没有 jar"(任何 Java 程序都有 jar),按 MC 专有痕迹判断:
//   - Bedrock 版可执行文件、server.properties(Minecraft 服务端标志性配置)
//   - 文件名识别得出的核心类型(paper/purpur/fabric/forge/...)
//   - 从核心文件名解析出的 MC 版本号
//   - mods/ 或 plugins/ 目录里有内容(MC 独有的加载器目录)
//
// 命中任意一条即视为 MC 服务端,保留与自带开服一致的功能;都不命中则只提供
// 概览 + 快捷终端。
func IsMcServerFolder(det map[string]any) bool {
	if det == nil {
		return false
	}
	if b, _ := det["bedrock"].(bool); b {
		return true
	}
	if b, _ := det["has_properties"].(bool); b {
		return true
	}
	if s, _ := det["core_type"].(string); strings.TrimSpace(s) != "" &&
		!strings.EqualFold(strings.TrimSpace(s), "custom") {
		return true
	}
	if s, _ := det["mc_version"].(string); strings.TrimSpace(s) != "" {
		return true
	}
	if n, _ := det["mods"].(int); n > 0 {
		return true
	}
	if n, _ := det["plugins"].(int); n > 0 {
		return true
	}
	return false
}

// coreTypeByNameHints 是「按核心文件名猜类型」的判定顺序(与 Windows
// detectCoreTypeByName 同源):Bukkit 系 → 模组加载器 → 代理端 → 原版。
// 关键词与加载器名的对应关系来自 mods 包(唯一来源),这里只表达优先级;
// craftbukkit/bungee/server.jar/minecraft 是同一加载器的别名写法。
var coreTypeByNameHints = []mods.LoaderHint{
	{Keywords: []string{mods.LoaderASPaper}, Loader: mods.LoaderASPaper},
	{Keywords: []string{mods.LoaderLeaf}, Loader: mods.LoaderLeaf},
	{Keywords: []string{mods.LoaderLeaves}, Loader: mods.LoaderLeaves},
	{Keywords: []string{mods.LoaderPaper}, Loader: mods.LoaderPaper},
	{Keywords: []string{mods.LoaderPurpur}, Loader: mods.LoaderPurpur},
	{Keywords: []string{mods.LoaderSpigot}, Loader: mods.LoaderSpigot},
	{Keywords: []string{mods.LoaderBukkit, "craftbukkit"}, Loader: mods.LoaderBukkit},
	{Keywords: []string{mods.LoaderFabric}, Loader: mods.LoaderFabric},
	{Keywords: []string{mods.LoaderMohist}, Loader: mods.LoaderMohist},
	{Keywords: []string{mods.LoaderArclight}, Loader: mods.LoaderArclight},
	{Keywords: []string{mods.LoaderMagma}, Loader: mods.LoaderMagma},
	{Keywords: []string{mods.LoaderNeoForge}, Loader: mods.LoaderNeoForge},
	{Keywords: []string{mods.LoaderForge}, Loader: mods.LoaderForge},
	{Keywords: []string{mods.LoaderQuilt}, Loader: mods.LoaderQuilt},
	{Keywords: []string{mods.LoaderVelocity}, Loader: mods.LoaderVelocity},
	{Keywords: []string{mods.LoaderBungeeCord, "bungee"}, Loader: mods.LoaderBungeeCord},
	{Keywords: []string{mods.LoaderWaterfall}, Loader: mods.LoaderWaterfall},
	{Keywords: []string{mods.LoaderBedrock}, Loader: mods.LoaderBedrock},
	{Keywords: []string{"server.jar", "minecraft"}, Loader: mods.LoaderVanilla},
}

// DetectCoreType 按核心文件名推断类型(与 Windows detectCoreTypeByName 同源)。
// 认不出来返回空字符串(与修复前一致)。
func DetectCoreType(name string) string {
	low := strings.ToLower(name)
	if low == "" {
		return ""
	}
	return mods.FirstLoaderHint(low, coreTypeByNameHints, "")
}

// mcVersionFromName 从文件名里取形如 1.21.1 的 MC 版本。
func mcVersionFromName(name string) string {
	re := regexp.MustCompile(`\d+\.\d+(\.\d+)?`)
	return re.FindString(name)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Create 创建服务器:建目录、写 eula.txt 与默认属性。
func (m *Manager) Create(rec Record) error {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	return m.createLocked(rec, false)
}

func validateCreateRecord(rec *Record) error {
	rec.Name = strings.TrimSpace(rec.Name)
	if err := ValidateName(rec.Name); err != nil {
		return err
	}
	if rec.MinMemMB < 0 || rec.MaxMemMB < 0 {
		return fmt.Errorf("内存不能为负数")
	}
	if rec.MaxMemMB > 0 && rec.MinMemMB > rec.MaxMemMB {
		return fmt.Errorf("最小内存不能大于最大内存")
	}
	return nil
}

// CreateFromStaged publishes an already prepared ZIP import. Extraction must
// take place in a unique sibling directory; no incomplete import uses the final
// server name. The name, final directory and record are committed under the same
// lifecycle lock used by ordinary creation, deletion and rename.
func (m *Manager) CreateFromStaged(rec Record, stagedDir string) error {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	if err := validateCreateRecord(&rec); err != nil {
		return err
	}
	if strings.TrimSpace(rec.ExternalDir) != "" {
		return fmt.Errorf("压缩包导入不能登记为外部目录")
	}
	root, err := filepath.Abs(m.cfg.ServerRoot())
	if err != nil {
		return err
	}
	stage, err := filepath.Abs(stagedDir)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, rec.Name)
	if err := m.directoryAvailableLocked(dir); err != nil {
		return err
	}
	if filepath.Dir(stage) != root || stage == dir || !strings.HasPrefix(filepath.Base(stage), ".ccgsl-import-") {
		return fmt.Errorf("导入暂存目录无效")
	}
	info, err := os.Lstat(stage)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("导入暂存目录不存在或不是目录")
	}
	m.mu.Lock()
	_, exists := m.servers[rec.Name]
	m.mu.Unlock()
	if exists {
		return fmt.Errorf("服务器已存在: %s: %w", rec.Name, os.ErrExist)
	}
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("目标目录已存在,请使用其他服务器名称: %w", os.ErrExist)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("无法检查目标目录: %w", err)
	}
	if err := os.Chmod(stage, 0o755); err != nil {
		return fmt.Errorf("无法准备导入目录: %w", err)
	}
	if err := os.Rename(stage, dir); err != nil {
		return fmt.Errorf("无法提交导入目录: %w", err)
	}
	if err := m.createLocked(rec, true); err != nil {
		// Restore only this operation's directory to its original staging name.
		// Never remove a final directory that another filesystem actor replaced.
		if current, statErr := os.Lstat(dir); statErr == nil && os.SameFile(info, current) {
			if _, stageErr := os.Lstat(stage); os.IsNotExist(stageErr) {
				if rollbackErr := os.Rename(dir, stage); rollbackErr != nil {
					return fmt.Errorf("登记导入失败且目录已保留,请检查目标目录: %w", err)
				}
			}
		}
		return err
	}
	return nil
}

// createLocked retains normal creation's existing-directory adoption behavior.
// Prepared imports already own their directory and must preserve its templates.
func (m *Manager) createLocked(rec Record, prepared bool) error {
	if err := validateCreateRecord(&rec); err != nil {
		return err
	}
	// 导入的外部文件夹必须已存在,且不复制、不写模板文件。
	external := strings.TrimSpace(rec.ExternalDir) != ""
	if external {
		st, err := os.Stat(rec.ExternalDir)
		if err != nil || !st.IsDir() {
			return fmt.Errorf("文件夹不存在: %s", rec.ExternalDir)
		}
		abs, err := filepath.Abs(rec.ExternalDir)
		if err == nil {
			rec.ExternalDir = abs
		}
	}
	if err := m.directoryAvailableLocked(m.recDir(rec)); err != nil {
		return err
	}
	if rec.OutputDecode == "" {
		rec.OutputDecode = "utf-8"
	}
	if rec.InputEncode == "" {
		rec.InputEncode = "follow"
	}
	if rec.CreatedAt == 0 {
		rec.CreatedAt = time.Now().Unix()
	}
	// 检查重名时加锁,建目录/写模板在锁外进行(文件 IO 不应持锁)。
	m.mu.Lock()
	_, exists := m.servers[rec.Name]
	m.mu.Unlock()
	if exists {
		return fmt.Errorf("服务器已存在: %s", rec.Name)
	}
	// 空 core_file_name **不**在创建期报错:「先建服务器 → 再装/指定核心 → 启动」
	// 是正常流程(下载页、MCP ccgsl.create_server、外部调用方都走这条)。
	// 创建期只做一次非阻塞兜底采纳:目录里已经有核心 jar 就按文件名认下来;
	// 真正的硬拦截在启动时(preflight,同一句可读中文,见 coreFileRequired)。
	_ = adoptCoreFile(&rec, filepath.Join(m.cfg.ServerRoot(), rec.Name))
	// 导入的外部目录:不复制文件、不写模板,直接接管原文件夹。
	if !external {
		dir := filepath.Join(m.cfg.ServerRoot(), rec.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		// Java 系才写 eula/server.properties;BDS 由 bedrock 包生成,
		// Steam 由游戏自身生成配置,自定义命令/外部目录不动原文件。
		writeTemplates := !prepared && !strings.EqualFold(rec.Type, "bedrock") &&
			!strings.EqualFold(rec.Type, "steam") && !strings.EqualFold(rec.Type, "external")
		if writeTemplates {
			// 勾选「自动同意 Mojang EULA」写 eula=true,否则写 false
			// (未勾选时由服务端自行提示同意)。
			//
			// 请求里没带 accept_eula(旧记录、MCP ccgsl.create_server、外部调用方)时,
			// 缺省值取自配置键「自动同意 Mojang EULA」;显式传参永远优先。
			eula := "eula=true\n"
			switch {
			case rec.AcceptEULA != nil && !*rec.AcceptEULA:
				eula = "eula=false\n"
			case rec.AcceptEULA == nil && !m.acceptAllMojangEula():
				eula = "eula=false\n"
				log.Printf("[CCGSL] 新建服务器 %s 写入 eula=false(未显式传 accept_eula,"+
					"且「设置 → 服务器设置 → 自动同意 Mojang EULA」为关)", rec.Name)
			}
			_ = os.WriteFile(filepath.Join(dir, "eula.txt"), []byte(eula), 0o644)
			if _, err := os.Stat(filepath.Join(dir, "server.properties")); err != nil {
				props := "server-port=25565\nmotd=CCGSL Linux Server\nonline-mode=true\n"
				_ = os.WriteFile(filepath.Join(dir, "server.properties"), []byte(props), 0o644)
			}
		}
	}

	m.mu.Lock()
	m.servers[rec.Name] = &proc{rec: rec, out: &ring{}, subs: map[chan []byte]struct{}{}}
	m.mu.Unlock()
	// 「退出时清空新建配置」只清**本次运行新建**的留档,故在此登记(启动时
	// syncAllPerServerConfigs 补齐的旧留档不算"新建")。
	m.noteNewServerConfig(rec.Name)
	m.saveRecords()
	// 「仅保存全局服务器配置」的写入/跳过(见 perserverconfig.go)。
	m.syncPerServerConfig(rec)
	return nil
}

func (m *Manager) Delete(name string) error {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	if err := ValidateName(name); err != nil {
		return err
	}
	m.mu.Lock()
	p, ok := m.servers[name]
	var rec Record
	if ok {
		// 运行中判定与目录都按锁内快照算(崩溃泵/设置保存并发时不在锁外读 p.rec)。
		rec = p.rec
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if err := m.directoryIdleLocked(m.recDir(rec)); err != nil {
		return err
	}
	if rec.Running {
		if err := m.Stop(name); err != nil {
			return err
		}
	}
	external := rec.ExternalDir != ""
	dir := rec.ExternalDir
	if !external {
		dir = filepath.Join(m.cfg.ServerRoot(), name)
	}
	m.mu.Lock()
	delete(m.servers, name)
	m.mu.Unlock()
	m.saveRecords()
	// 每服配置留档随之删除(服务器记录已不存在)。
	m.removePerServerConfig(name)
	// 导入的外部文件夹只移除记录,不删除用户原文件。
	if external {
		return nil
	}
	return os.RemoveAll(dir)
}

// corePath 解析记录里的核心/脚本文件路径:绝对路径直接用,否则相对服务器目录。
func corePath(dir, file string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return filepath.Join(dir, file)
}

// programExists 判断启动程序是否可用。
//
// 与 corePath 的区别:没有路径分隔符的程序名(Steam egg 解析出的 `wine` / `proton` /
// `mono` / `java` / `dotnet` / `srcds_run` 等)在 Pterodactyl 容器里是 **PATH 上的命令**,
// 并不在服务器目录里。判定顺序:先看服务器目录里的同名文件(用户自带的最优先),
// 再回退 PATH。
func (m *Manager) programExists(dir, bin string) bool {
	return resolveProgramPath(dir, bin) != ""
}

// resolveProgramPath 给出真正要执行的文件:服务器目录内的同名文件优先,
// 否则用 PATH 上的命令(`proton` / `wine` / `java` / `dotnet` …);返回空串表示找不到。
func resolveProgramPath(dir, bin string) string {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return ""
	}
	inDir := corePath(dir, bin)
	if fileExists(inDir) {
		return inDir
	}
	if strings.ContainsAny(bin, `/\`) {
		return "" // 显式路径:只认服务器目录/绝对路径
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	return ""
}

// execUsable 判断可执行文件是否可用(存在、非目录、有执行位)。
func execUsable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// javaForRecord 决定这条记录启动时实际用哪个 java 可执行文件,并做启动前校验。
//
// 返回 (可执行文件绝对路径, 该 MC 版本需要的主版本(0=未知), 错误)。
//
// 规则(与桌面版 pickOrExplainJava / pickJavaExeForMajor 的语义对齐):
//
//  1. 用户显式给了绝对/相对路径 → 保留选择，已知低于要求时提示更换;
//  2. 否则在 java.Detect 的结果(PATH + /usr/lib/jvm + 数据目录 JDK/ 与 Java/)里
//     按 MC 版本挑「刚好够用的最小 major」;
//  3. 一个都不满足 → 可读中文错误,写清"需要 Java N、当前最高只有 M";
//  4. 版本号认不出是 MC 版本(代理端/自定义核心)→ 取最新可用的那个
//     (与下载页简易模式 firstJavaPath 的默认一致)。
func (m *Manager) javaForRecord(rec Record, dir string) (string, int, error) {
	mcVersion, need := JavaRequirement(rec, dir)
	explicit := strings.TrimSpace(rec.JavaPath)
	if strings.ContainsAny(explicit, `/\`) {
		if !execUsable(explicit) {
			return "", need, fmt.Errorf("未找到可用的 Java: %s,请到「服务器设置」里重新指定,或到「Java 下载」页安装", explicit)
		}
		if need > 0 {
			if major := java.MajorAt(explicit); major > 0 && major < need {
				return "", need, fmt.Errorf("该服务器核心需要 Java %d,当前指定的是 Java %d,请到「服务器设置」更换", need, major)
			}
		}
		return explicit, need, nil
	}
	dets := java.Detect(m.cfg.Dir)
	if need > 0 {
		if p := java.PickForMajor(dets, need); p != "" {
			return p, need, nil
		}
		max := 0
		for _, d := range dets {
			if d.Major > max {
				max = d.Major
			}
		}
		if max == 0 {
			return "", need, fmt.Errorf("未检测到可用的 Java,请先到「Java 下载」页安装 Java %d 或更高版本", need)
		}
		target := "该服务器核心"
		if mcVersion != "" {
			target += " (Minecraft " + mcVersion + ")"
		}
		return "", need, fmt.Errorf("%s需要 Java %d,当前检测到最高只有 Java %d,请先到「Java 下载」页安装 Java %d 后再启动", target, need, max, need)
	}
	// 版本认不出来(代理端 / 自定义核心 / 旧记录):取最新的一个,与下载页简易模式一致。
	if len(dets) > 0 {
		return dets[0].Path, 0, nil
	}
	if p, err := exec.LookPath("java"); err == nil {
		return p, 0, nil
	}
	return "", 0, fmt.Errorf("未检测到可用的 Java,请先到「Java 下载」页安装")
}

var mcVersionRe = regexp.MustCompile(`(?:^|[^0-9.])((?:1|2[6-9]|[3-9][0-9])\.\d+(?:\.\d+)?)(?:$|[^0-9.])`)

// JavaRequirement combines the declared Minecraft version and the executable JAR's class version.
func JavaRequirement(rec Record, dir string) (mcVersion string, major int) {
	loader := mods.NormalizeLoader(rec.Type)
	if loader == "" || loader == "java" {
		loader = DetectCoreType(filepath.Base(rec.CoreFile))
	}
	switch loader {
	case "steam", "external", mods.LoaderBedrock:
		return "", 0
	case mods.LoaderVelocity, mods.LoaderWaterfall, mods.LoaderBungeeCord:
	default:
		version := strings.TrimSpace(rec.Version)
		if version == "" {
			version = strings.TrimSuffix(filepath.Base(rec.CoreFile), filepath.Ext(rec.CoreFile))
		}
		if found := mcVersionRe.FindStringSubmatch(version); found != nil {
			mcVersion = found[1]
			major = java.MinMajorForMcVersion(mcVersion)
		}
	}
	if loader == mods.LoaderQuilt && filepath.Base(rec.CoreFile) == "server.jar" {
		build, _ := rec.ExtraData["core_version"].(string)
		if source, ok := rec.ExtraData["cloud_environment_source"].(map[string]any); ok {
			if v, ok := source["coreBuild"].(string); ok && v != "" {
				build = v
			}
		}
		if build != "" && filepath.IsLocal(build) && filepath.Base(build) == build && !strings.Contains(build, `\`) {
			loaderJar := filepath.Join(dir, "libraries", "org", "quiltmc", "quilt-loader", build, "quilt-loader-"+build+".jar")
			major = max(major, java.JarClassMinimum(loaderJar, "org/quiltmc/loader/impl/launch/server/QuiltServerLauncher.class"))
		}
	}
	return mcVersion, max(major, java.ExecutableJarMinimum(corePath(dir, rec.CoreFile)))
}

// coreFileRequired 判断该记录在**启动时**是否必须有核心文件。
//
// ⚠ 只服务于**启动**(preflight + 兜底采纳);创建与更新服务器时**不**把它当错误 ——
// 「先建服务器 → 再装/指定核心 → 启动」是正常中间态,不是用户错误,
// 启动这一道由 preflight 对空核心名给同一句可读中文。
//
// 依据(桌面端 ccgsl,只读参考):CCGSLServerManager::createServer 自身**不**校验
// core_file_name,校验只存在于 validate(),而它只被界面前置检查调用;桌面端也只在
// 启动期报「服务器核心文件不存在」。即:manager 层语义 = 创建时不要求核心。
//
// 以下类型启动时也不要求核心名:
//
//	基岩版   → 有默认的 bedrock_server,不需要用户填;
//	Steam 型 → 核心由「Steam 游戏」页部署时写入(部署前为空是正常中间态);
//	external/脚本型 → 启动程序就是用户指定的脚本,空值另有专门报错;
//	导入的服务器(ExternalDir 非空)→ 直接接管原文件夹,不复制也不要求核心名。
func coreFileRequired(rec Record) bool {
	if strings.TrimSpace(rec.ExternalDir) != "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(rec.Type)) {
	case "bedrock", "steam", "external":
		return false
	}
	return true
}

// ErrCoreFileMissing 是「还没有核心文件」这条启动前置校验错误的哨兵值。
//
// 调用方(MCP 工具层 / AI 助手)需要区分「没核心所以起不来」与其它启动失败:
// 前者可以自动补装核心(ccgsl.install_core)后重试。
var ErrCoreFileMissing = errors.New("该服务器还没有核心文件,请先在「核心下载」安装核心(或在「服务器设置 → 核心文件」里填写服务器目录内的核心 jar 文件名)后再启动")

// errCoreFileMissing 是「还没有核心文件」的统一可读错误(**只在启动时**用):
// 语义是"现在还不能启动",不是"这条记录非法"。
func errCoreFileMissing() error { return ErrCoreFileMissing }

// IsCoreFileMissing 判断启动失败的原因是不是"还没有核心文件"。
func IsCoreFileMissing(err error) bool { return errors.Is(err, ErrCoreFileMissing) }

// adoptCoreFile 做一次**非阻塞**的兜底采纳:记录里没写核心名,但服务器目录里
// 已经有像核心的 jar(用户手工放进去 / 先建后配)→ 按文件名写回记录。
//
// 创建、更新设置、启动前各调一次;永不返回错误(没有核心是正常中间态)。
// 返回被采纳的文件名(未采纳为空串)。
func adoptCoreFile(rec *Record, dir string) string {
	if !coreFileRequired(*rec) || strings.TrimSpace(rec.CoreFile) != "" {
		return ""
	}
	name := detectCoreJar(dir)
	if name != "" {
		rec.CoreFile = name
	}
	return name
}

// detectCoreJar 在服务器目录里找一个像服务端核心的 jar(仅用于"核心名为空但文件已在"的兜底)。
func detectCoreJar(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best := ""
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".jar") {
			continue
		}
		low := strings.ToLower(e.Name())
		switch {
		case low == "server.jar":
			return e.Name() // 最标准的名字,直接采纳
		case strings.Contains(low, "server"), strings.Contains(low, "paper"),
			strings.Contains(low, "forge"), strings.Contains(low, "fabric"),
			strings.Contains(low, "spigot"), strings.Contains(low, "purpur"),
			strings.Contains(low, "bukkit"):
			if best == "" {
				best = e.Name()
			}
		}
	}
	return best
}

// preflight 启动前置校验:目录存在、核心/脚本存在、Java 可用。
// 返回的文案与 Windows 版语义一致(中文原文,便于词典翻译),前端直接弹框展示。
func (m *Manager) preflight(rec Record, dir string) error {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("服务器目录不存在: %s,请重新创建服务器或检查「服务器设置」里的目录", dir)
	}
	switch {
	case strings.EqualFold(rec.Type, "bedrock"):
		bin := strings.TrimSpace(rec.CoreFile)
		if bin == "" {
			bin = "bedrock_server"
		}
		if !fileExists(corePath(dir, bin)) {
			return fmt.Errorf("未找到核心文件: %s,请先到「下载」或「新建」页准备核心", bin)
		}
	case strings.EqualFold(rec.Type, "steam"):
		bin := strings.TrimSpace(rec.CoreFile)
		if bin == "" {
			return fmt.Errorf("未设置服务端程序,请先到「Steam 游戏」页重新部署")
		}
		if !m.programExists(dir, bin) {
			return fmt.Errorf("未找到服务端程序: %s,请先到「Steam 游戏」页重新部署", bin)
		}
	case strings.EqualFold(rec.Type, "external"):
		bin := strings.TrimSpace(rec.CoreFile)
		if bin == "" {
			return fmt.Errorf("未设置启动程序/脚本,请到「服务器设置」里指定启动命令")
		}
		low := strings.ToLower(bin)
		if strings.HasSuffix(low, ".bat") || strings.HasSuffix(low, ".cmd") {
			return fmt.Errorf("Linux 版无法运行 .bat/.cmd 脚本,请改用 .sh 脚本或在「服务器设置」里改为 CCGSL 启动命令")
		}
		if !fileExists(corePath(dir, bin)) {
			return fmt.Errorf("未找到启动脚本: %s,请先把脚本放入服务器目录,或到「服务器设置」里重新指定启动命令", bin)
		}
	default:
		core := strings.TrimSpace(rec.CoreFile)
		if core == "" {
			// 空核心名给同一句可读文案(启动前校验是最后一道防线)。
			return errCoreFileMissing()
		}
		if !fileExists(corePath(dir, core)) {
			return fmt.Errorf("未找到核心文件: %s,请先到「下载」或「新建」页准备核心", core)
		}
		// 服务端压缩包(创云镜像的 forge-*.zip / neoforge-*.zip 预装包)不能直接
		// `java -jar` 启动,这里直接给出该走哪条路(与新建页「服务端压缩包」标签页同一件事)。
		if strings.EqualFold(filepath.Ext(core), ".zip") {
			return fmt.Errorf("核心文件 %s 是服务端压缩包,不能直接启动:请到「新建服务器 → 服务端压缩包」导入它(会自动解压并识别 Forge/NeoForge 启动配置)", core)
		}
		// Java 校验按「MC 版本 → 需要的主版本」做,而不是"有 java 就行":
		// 只有 Java 8 而核心要 Java 21 时直接给可读原因(与桌面版 pickOrExplainJava 同义)。
		if _, _, err := m.javaForRecord(rec, dir); err != nil {
			return err
		}
		// Forge/NeoForge **安装器** jar 不能当核心启动(会打开安装器交互界面或直接卡住);
		// 按内容判断(install_profile.json),不看文件名 —— 与桌面版 Guard 2 同源。
		if isForgeInstallerJar(corePath(dir, core)) {
			return fmt.Errorf("核心文件 %s 是 Forge/NeoForge 安装器,不能直接启动:请到「新建服务器 → 服务端压缩包」导入创云镜像的预装包(forge-*.zip / neoforge-*.zip),里面已经带好 server.jar 与 libraries", core)
		}
	}
	return nil
}

// buildCmd 按记录类型构造启动命令(Java 核心 / BDS / Steam / 自定义脚本)。
func (m *Manager) buildCmd(ctx context.Context, rec Record, dir string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch {
	case strings.EqualFold(rec.Type, "bedrock"):
		// BDS 原生可执行文件:解压后位于服务器目录,需 LD_LIBRARY_PATH 找动态库。
		bin := rec.CoreFile
		if bin == "" {
			bin = "bedrock_server"
		}
		cmd = exec.CommandContext(ctx, "./"+bin)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH=.:"+os.Getenv("LD_LIBRARY_PATH"))
	case strings.EqualFold(rec.Type, "steam"):
		// Steam 游戏服务器:启动 egg 定义的程序+参数(目录即部署目录)。
		// 程序名可能是 PATH 上的包装器(wine/proton/java/dotnet),也可能是服务器
		// 目录里的相对/绝对路径 —— 交给 resolveProgramPath 决定(见其注释)。
		bin := rec.CoreFile
		if strings.ContainsAny(bin, "/\\") {
			bin = corePath(dir, bin)
		} else if p := resolveProgramPath(dir, bin); p != "" {
			bin = p
		} else {
			bin = "./" + bin
		}
		if cwd, args, env, ok := steam.CryofallPrivateCommand(dir, rec.Version, rec.CoreFile, rec.Args, os.Environ()); ok {
			cmd = exec.CommandContext(ctx, bin, args...)
			cmd.Dir, cmd.Env = cwd, env
		} else {
			cmd = exec.CommandContext(ctx, bin, rec.Args...)
			cmd.Dir = dir
		}
	case strings.EqualFold(rec.Type, "external"):
		// 自定义命令/导入文件夹:直接运行指定程序或脚本(不复制文件)。
		bin := strings.TrimSpace(rec.CoreFile)
		if bin == "" {
			return nil, fmt.Errorf("未设置启动程序/脚本,请到「服务器设置」里指定启动命令")
		}
		lower := strings.ToLower(bin)
		if strings.HasSuffix(lower, ".bat") || strings.HasSuffix(lower, ".cmd") {
			return nil, fmt.Errorf("Linux 版无法运行 .bat/.cmd 脚本,请改用 .sh 脚本或在「服务器设置」里改为 CCGSL 启动命令")
		}
		prog := resolveProgramPath(dir, bin)
		if prog == "" {
			prog = "./" + bin
		}
		argv := append([]string(nil), rec.Args...)
		if strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".bash") {
			argv = append([]string{bin}, argv...)
			prog = "bash"
		}
		cmd = exec.CommandContext(ctx, prog, argv...)
		cmd.Dir = dir
	default:
		// 记录里 java_path 为空/是裸 "java" 时,解析成**真实可执行文件**:
		// 「Java 下载」页装到数据目录的 JDK 也要能用(见 javaForRecord)。
		exe, _, jerr := m.javaForRecord(rec, dir)
		if jerr != nil {
			return nil, jerr
		}
		argsFile := launchArgsFile(rec, dir)
		if argsFile == "" && !hasJavaEntryPoint(jvmArgsOf(rec.Args)) &&
			isForgeType(rec.Type) && !strings.EqualFold(filepath.Ext(rec.CoreFile), ".jar") {
			return nil, fmt.Errorf("找不到 Forge/NeoForge 启动参数文件，请完成服务端安装")
		}
		args := javaLaunchArgs(rec, argsFile, isForgeType(rec.Type))
		cmd = exec.CommandContext(ctx, exe, args...)
		cmd.Dir = dir
		// 把解析出来的 JDK 的 bin 放进 PATH:核心自己 fork 子进程时会去 PATH 找
		// `java`,机器上只用「Java 下载」装了自带 JDK 时必须带上。
		cmd.Env = withJavaBinOnPath(os.Environ(), exe)
	}
	return cmd, nil
}

// withJavaBinOnPath 把 javaExe 所在目录插到 PATH 最前面(已经是 PATH 里的一项时原样返回)。
func withJavaBinOnPath(env []string, javaExe string) []string {
	binDir := filepath.Dir(javaExe)
	pathKey := "PATH="
	out := make([]string, 0, len(env)+1)
	found := false
	for _, kv := range env {
		if len(kv) >= len(pathKey) && strings.EqualFold(kv[:len(pathKey)], pathKey) {
			found = true
			cur := kv[len(pathKey):]
			parts := strings.Split(cur, string(os.PathListSeparator))
			dup := false
			for _, p := range parts {
				if p == binDir {
					dup = true
					break
				}
			}
			if dup {
				out = append(out, kv)
				continue
			}
			out = append(out, pathKey+binDir+string(os.PathListSeparator)+cur)
			continue
		}
		out = append(out, kv)
	}
	if !found {
		out = append(out, pathKey+binDir)
	}
	return out
}

// isForgeInstallerJar 判断一个 jar 是不是 Forge/NeoForge 安装器:按**内容**判断
// (根目录下有 install_profile.json),文件名不可靠(上游命名不统一);读不动
// (不是 zip / 不存在)就当不是安装器,交给后面的 java 启动去报它自己的错。
func isForgeInstallerJar(path string) bool {
	if !strings.EqualFold(filepath.Ext(path), ".jar") {
		return false
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "install_profile.json" || f.Name == "install_profile.json.disabled" {
			return true
		}
	}
	return false
}

// jvmArgsOf 从记录的 args 里挑出真正的 JVM 参数 / 参数文件(@argfile)。
//
// 必须过滤:args 字段在不同创建路径下语义不同 —— 「新建服务器 → 高级模式」放的是
// JVM 参数(-XX:+UseG1GC、@libraries/.../unix_args.txt),而 importServer /
// importZipServer 放的是**程序参数**(nogui,见 api.go)。
// 只有以 '-' 或 '@' 开头的才当 JVM 参数,`nogui` 这类程序参数照旧由 buildCmd
// 自己追加在 -jar 之后(否则会拼出 `java … nogui -jar x.jar` 这种废命令)。
func jvmArgsOf(args []string) []string {
	out := make([]string, 0, len(args))
	valueNext := false
	for _, a := range args {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if valueNext || strings.HasPrefix(a, "-") || strings.HasPrefix(a, "@") || javaEntryClass.MatchString(a) {
			out = append(out, a)
			if valueNext {
				valueNext = false
			} else {
				valueNext = javaArgTakesValue(a)
			}
		}
	}
	return out
}

// hasJavaEntryPoint treats user_jvm_args.txt as JVM options only.
func hasJavaEntryPoint(args []string) bool {
	valueNext := false
	for _, a := range args {
		if valueNext {
			valueNext = false
			continue
		}
		if a == "-jar" || a == "-m" || a == "--module" || strings.HasPrefix(a, "--module=") || javaEntryClass.MatchString(a) {
			return true
		}
		if file, ok := strings.CutPrefix(a, "@"); ok && file != "" &&
			!strings.EqualFold(filepath.Base(strings.Trim(file, `"`)), "user_jvm_args.txt") {
			return true
		}
		valueNext = javaArgTakesValue(a)
	}
	return false
}

var javaEntryClass = regexp.MustCompile(`^(?:[a-zA-Z_$][a-zA-Z0-9_$]*\.)+[a-zA-Z_$][a-zA-Z0-9_$]*$`)

func javaArgTakesValue(arg string) bool {
	switch arg {
	case "-jar", "-m", "--module", "-cp", "-classpath", "--class-path", "-p", "--module-path", "--upgrade-module-path",
		"--add-modules", "--limit-modules", "--add-reads", "--add-exports", "--add-opens", "--patch-module", "--enable-native-access", "--source":
		return true
	}
	return false
}

// launchArgsFile recognizes the installed Forge layout. An executable JAR can
// start independently of stale libraries left by a previous installation.
func launchArgsFile(rec Record, dir string) string {
	if hasJavaEntryPoint(jvmArgsOf(rec.Args)) || java.ExecutableJarMinimum(corePath(dir, rec.CoreFile)) > 0 {
		return ""
	}
	return forgeArgsFile(dir)
}

func javaLaunchArgs(rec Record, argsFile string, forge bool) []string {
	var args []string
	if forge || argsFile != "" {
		args = append(args, "-XX:+UnlockExperimentalVMOptions")
	}
	if rec.MaxMemMB > 0 {
		args = append(args, fmt.Sprintf("-Xms%dM", rec.MinMemMB), fmt.Sprintf("-Xmx%dM", rec.MaxMemMB))
	}
	jvm := jvmArgsOf(rec.Args)
	args = append(args, jvm...)
	if !hasJavaEntryPoint(jvm) {
		if argsFile == "" {
			args = append(args, "-jar", rec.CoreFile)
		} else {
			args = append(args, "@"+argsFile)
		}
	}
	return append(args, "nogui")
}

// forgeArgsFile 在服务器目录里找 Forge/NeoForge 的 unix 参数文件,返回相对目录的路径
// (找不到返回空串)。路径与桌面端/整合包转换一致:
//
//	Forge    → libraries/net/minecraftforge/forge/<mc>-<ver>/unix_args.txt
//	NeoForge → libraries/net/neoforged/neoforge/<ver>/unix_args.txt
//
// 这里做一次有界递归(libraries 下最多 4 层),不硬拼版本号 —— 上游目录名格式变过。
func forgeArgsFile(dir string) string {
	root := filepath.Join(dir, "libraries")
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return ""
	}
	var found string
	var walk func(p string, depth int)
	walk = func(p string, depth int) {
		if found != "" || depth > 5 {
			return
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return
		}
		for _, e := range entries {
			if found != "" {
				return
			}
			full := filepath.Join(p, e.Name())
			if e.IsDir() {
				walk(full, depth+1)
				continue
			}
			if e.Name() == "unix_args.txt" {
				rel, err := filepath.Rel(dir, full)
				if err == nil {
					found = rel
				}
				return
			}
		}
	}
	walk(root, 0)
	return found
}

// Start 启动服务器(PTY 伪终端;Java 核心跑 java -jar,BDS 跑原生二进制)。
// 启动前做前置校验:核心文件/启动脚本不存在、Java 不可用、目录不存在、已在运行
// 都会返回明确中文原因(前端据此直接提示用户)。
func (m *Manager) Start(name string) error { return m.start(name, false) }

// start 是启动的实现。auto=true 表示由「崩溃后自动重启」触发:此时保留连续重启计数;
// 用户手动启动(auto=false)会把计数清零(用户干预视为一次新的开始)。
func (m *Manager) start(name string, auto bool) error {
	// The lifecycle lock covers the entire check/preflight/spawn/record commit.
	// A restore cannot reserve the directory between the stopped check and spawn.
	m.createMu.Lock()
	defer m.createMu.Unlock()
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if m.closed {
		m.mu.Unlock()
		return fmt.Errorf("程序正在退出,无法启动服务器")
	}
	if p.rec.Running {
		m.mu.Unlock()
		return fmt.Errorf("服务器已在运行: %s", name)
	}
	rec := p.rec
	m.mu.Unlock()
	if err := m.directoryAvailableLocked(m.recDir(rec)); err != nil {
		return err
	}

	dir := m.Dir(name)

	// Steam 型:启动前先做两件事(见 steamheal.go 与 steam/launch.go):
	//   (B) 按当前游戏定义 + 实际部署目录自愈 core_file_name/args,修掉内置定义
	//       过期与旧 egg 解析缺陷留下的坏记录,不必重新下载;
	//   (C) Windows 服务端(proton/wine)的依赖自检 —— 缺 wine/xvfb 时给出可执行的中文提示。
	if strings.EqualFold(rec.Type, "steam") {
		healRes, herr := m.HealSteamServer(name)
		if herr != nil {
			// 解析不到可执行产物:明确告知「需要重新部署」而不是静默失败。
			return herr
		}
		if healed, ok2 := m.Get(name); ok2 {
			rec = healed
		}
		if derr := steam.CheckWindowsLaunchDeps(healRes.After.Program, healRes.NeedsXvfb, healRes.After.Args); derr != nil {
			return derr
		}
		// UE 专服(Palworld/幸福工厂)启动时要加载 Steam API:缺
		// ~/.steam/sdk64/steamclient.so 会刷上百行 SteamAPI_Init 失败,这里补一次
		// (幂等,见 EnsureSteamClientSDK)。
		if note, serr := steam.EnsureSteamClientSDK(m.cfg.Dir, dir); serr != nil {
			log.Printf("[CCGSL] steamclient.so 补拷失败(%s): %v", name, serr)
		} else if note != "" {
			line := "[CCGSL | 提示]: 已修复 Steam API 运行库(" + note + ")\n"
			_, _ = p.out.Write([]byte(line))
			m.broadcast(name, p, []byte(line))
		}
	}

	// 启动前兜底采纳:记录里没写核心名、但目录里已经有核心 jar → 按文件名认下来并落盘;
	// 采纳不到就交给下面的 preflight 给可读提示。
	if name := adoptCoreFile(&rec, dir); name != "" {
		m.mu.Lock()
		p.rec.CoreFile = name
		m.mu.Unlock()
		m.saveRecords()
	}

	// Pterodactyl 内置变量({{SERVER_MEMORY}}/{{SERVER_PORT}}…)用运行时真实值填充:
	// 内存/端口/名字来自服务器记录与配置,填不上的**保留占位符**并打印可读警告
	// (见 builtinvars.go;绝不产出 `-XmxM` / `+serverport=` 这类非法参数)。
	var missingBuiltins []string
	if len(rec.Args) > 0 {
		rec.Args, missingBuiltins = m.expandBuiltinVars(rec, rec.Args)
	}

	if err := m.preflight(rec, dir); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd, err := m.buildCmd(ctx, rec, dir)
	if err != nil {
		cancel()
		return err
	}

	// Shutdown may have completed while Java detection/preflight was waiting.
	// Its closed flag and process snapshot share mu with this final spawn commit:
	// either Shutdown sees this process or no process can be created afterwards.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return fmt.Errorf("程序正在退出,无法启动服务器")
	}
	f, err := pty.Start(cmd)
	if err != nil {
		m.mu.Unlock()
		cancel()
		return fmt.Errorf("启动失败: %w", err)
	}
	// Rewrap the master as an already nonblocking descriptor so Go registers it
	// with the poller, including when creack/pty used os.NewFile before enabling
	// nonblocking mode. Shutdown must be able to interrupt a pending read.
	master, err := pollablePTY(f)
	_ = f.Close()
	if err != nil {
		cancel()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		m.mu.Unlock()
		return fmt.Errorf("初始化服务器终端失败: %w", err)
	}
	f = master

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	p.cmd = cmd
	p.ptyFile = f
	p.cancel = cancel
	p.stopOnce = sync.Once{}
	p.rec.Running = true
	p.state = "starting"
	p.reason = ""
	p.exitCode = nil
	p.startedAt = time.Now()
	p.exitedAt = time.Time{}
	p.stopping = false
	p.restartPending = false
	p.restartNote = ""
	if !auto {
		// 用户主动启动:连续重启计数清零。
		p.restartCount = 0
	}
	// Register before releasing the same lock used by Shutdown's closed flag.
	// The pump launches after initial persistence/OnProc(true), so its completion
	// also fences those writes and preserves Attach-before-Detach ordering.
	m.pumps.Add(1)
	m.mu.Unlock()
	m.saveRecords()
	if m.OnProc != nil && pid > 0 {
		m.OnProc(name, pid, true)
	}

	// 输出泵:PTY → 环形缓冲 → SSE 订阅者;进程退出时记录退出原因。
	go m.pump(name, p, cmd, f)

	// 内置变量没填上时在控制台给一行可读警告,并写进环形缓冲(只走 broadcast 的话,
	// 事后打开控制台窗口的人看不到这行)。
	if w := builtinVarsWarning(missingBuiltins); w != "" {
		note := []byte("\n[CCGSL | 警告]: " + w + "\n")
		_, _ = p.out.Write(note)
		m.broadcast(name, p, note)
	}

	return nil
}

func pollablePTY(f *os.File) (*os.File, error) {
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	if err := syscall.SetNonblock(fd, true); err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	master := os.NewFile(uintptr(fd), f.Name())
	// A zero deadline is a capability check without imposing a time limit on
	// ordinary console I/O. Refuse terminals whose reads cannot be interrupted.
	if err := master.SetReadDeadline(time.Time{}); err != nil {
		_ = master.Close()
		return nil, err
	}
	return master, nil
}

// broadcast 把输出块推给全部 SSE 订阅者(不阻塞)。
func (m *Manager) broadcast(name string, p *proc, chunk []byte) {
	// 全局订阅者(GET /api/servers/events):帧里带服务器名。
	// 先取订阅者再取 p.subsMu,与 Subscribe/SubscribeAll 的加锁顺序一致(先 m.mu 后 p.subsMu)。
	m.mu.Lock()
	all := make([]chan ProcOutput, 0, len(m.allSubs))
	for ch := range m.allSubs {
		all = append(all, ch)
	}
	m.mu.Unlock()
	for _, ch := range all {
		select {
		case ch <- ProcOutput{Server: name, Data: chunk}:
		default:
		}
	}
	p.subsMu.Lock()
	defer p.subsMu.Unlock()
	for ch := range p.subs {
		select {
		case ch <- chunk:
		default:
		}
	}
}

// tailText 取控制台输出尾部(去首尾空白,最多 maxBytes 字节,统一换行)。
func tailText(b []byte, maxBytes int) string {
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	s := strings.TrimSpace(trimUTF8Start(string(b)))
	if s == "" {
		return ""
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// tailSuffix 把控制台尾部拼进失败原因(前端/日志无需再翻日志即可看到 stderr 末尾)。
func tailSuffix(tail string) string {
	if tail == "" {
		return ""
	}
	if len(tail) > 300 {
		tail = trimUTF8Start(tail[len(tail)-300:])
	}
	return ",控制台末尾输出: " + strings.ReplaceAll(tail, "\n", " | ")
}

// trimUTF8Start 去掉开头被切断的多字节字符残留。
//
// reason 里的"控制台末尾输出"是按字节截断的,截点落在多字节字符中间时前端会看到
// U+FFFD():这里把不完整的首字符丢掉,保证展示的文案干净。
func trimUTF8Start(s string) string {
	// 只丢开头的续接字节(0b10xxxxxx);不动字符串中部的字节 —— 服务端控制台可能是
	// GB18030 等非 UTF-8 内容,那属于解码设置的问题,不能因此丢掉整段末尾输出。
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return s
}

// exitCodeText 渲染退出码(信号终止时 ExitCode 为 -1)。
func exitCodeText(code int) string {
	if code < 0 {
		return "未知(进程被信号终止)"
	}
	return strconv.Itoa(code)
}

// pump 泵送 PTY 输出到环形缓冲与 SSE 订阅者,并在进程退出时记录退出码与原因。
// 宽限期内退出记为 failed(例如核心损坏、Java 版本不符、端口占用),
// 原因同时写入控制台缓冲,前端「快捷终端」与 /api/servers/{name}/log 可见。
func (m *Manager) pump(name string, p *proc, cmd *exec.Cmd, f *os.File) {
	defer m.pumps.Done()
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		buf := make([]byte, 4096)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				_, _ = p.out.Write(chunk)
				m.broadcast(name, p, chunk)
			}
			if err != nil {
				return
			}
		}
	}()
	// Wait for the managed process independently of the terminal. A descendant
	// can keep the slave descriptor open after its parent has exited.
	_ = cmd.Wait()
	drain := time.NewTimer(500 * time.Millisecond)
	defer drain.Stop()
	select {
	case <-outputDone:
	case <-drain.C:
		_ = f.Close()
		<-outputDone
	}
	_ = f.Close()

	m.mu.Lock()
	uptime := time.Since(p.startedAt)
	stopping := p.stopping
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if code >= 0 {
		c := code
		p.exitCode = &c
	}
	tail := tailText(p.out.Bytes(), 400)
	p.exitedAt = time.Now()
	p.rec.Running = false
	p.ptyFile = nil
	p.cmd = nil
	p.cancel = nil
	switch {
	case stopping:
		p.state = "stopped"
		p.reason = ""
	case uptime < startGrace:
		p.state = "failed"
		p.reason = fmt.Sprintf("启动失败: 进程在 %.1f 秒内退出(退出码 %s)%s",
			uptime.Seconds(), exitCodeText(code), tailSuffix(tail))
	default:
		p.state = "stopped"
		p.reason = fmt.Sprintf("服务器进程已退出(退出码 %s)%s", exitCodeText(code), tailSuffix(tail))
	}
	reason := p.reason
	// notify 用于「错误提示」:启动宽限期内退出(即使退出码 0)也算启动失败。
	notify := !stopping && (p.state == "failed" || code != 0)
	// 自动重启的触发条件与桌面端一致:非用户主动停止且退出码非 0
	// (CCGSLServerProcess.cpp `!rs.expectExit && code != 0`);干净的 exit 0 不重启。
	var (
		restartExitAt time.Time
		restartDelay  time.Duration
		restartTry    int
	)
	if !stopping && code != 0 {
		restartExitAt, restartDelay, restartTry = m.planAutoRestartLocked(p, uptime)
		reason = p.reason // planAutoRestartLocked 会追加「将在 N 秒后自动重启…」/「已放弃…」
	}
	m.mu.Unlock()

	if notify && reason != "" {
		note := []byte("\n[CCGSL | 错误]: " + reason + "\n")
		_, _ = p.out.Write(note)
		m.broadcast(name, p, note)
	}
	if !restartExitAt.IsZero() {
		log.Printf("[CCGSL] 服务器 %s 异常退出,将在 %s 后自动重启(第 %d/%d 次)",
			name, restartDelay, restartTry, m.restartMaxTries())
		note := []byte(fmt.Sprintf("\n[CCGSL | 提示]: 服务器异常退出,将在 %s 后自动重启(第 %d/%d 次)…\n",
			restartDelay, restartTry, m.restartMaxTries()))
		_, _ = p.out.Write(note)
		m.broadcast(name, p, note)
		go m.autoRestartAfter(name, p, restartExitAt, restartDelay, restartTry)
	}
	if m.OnProc != nil {
		m.OnProc(name, 0, false)
	}
	m.saveRecords()
	p.subsMu.Lock()
	for ch := range p.subs {
		close(ch)
	}
	p.subs = map[chan []byte]struct{}{}
	p.subsMu.Unlock()
	// 「停止时清空控制台」(Console.clearConsoleWhenStopServer):只在**真的停下来**时清;
	// 若已排上「崩溃后自动重启」则不清,崩溃原因必须留给用户看。
	if restartExitAt.IsZero() {
		m.clearConsoleOnStop(p)
	}
}

// RuntimeStatus 描述一台服务器的运行阶段(供 Web UI 与 MCP 查询)。
type RuntimeStatus struct {
	Name          string `json:"name"`
	State         string `json:"state"` // stopped / starting / running / failed
	Running       bool   `json:"running"`
	PID           int    `json:"pid,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	StartedAt     int64  `json:"started_at,omitempty"`
	ExitedAt      int64  `json:"exited_at,omitempty"`
	UptimeSeconds int64  `json:"uptime_seconds,omitempty"`
	// ConsoleTail 仅在专用运行时接口上填充。
	ConsoleTail string `json:"console_tail,omitempty"`
	// RestartPending 表示「崩溃后自动重启」正在退避等待(此时 Running=false,
	// 但进程很快会被重新拉起);AutoRestartCount 为已连续自动重启的次数。
	RestartPending   bool `json:"restart_pending,omitempty"`
	AutoRestartCount int  `json:"auto_restart_count,omitempty"`
}

// statusLocked 组装运行阶段快照(调用方须持有 m.mu)。
func (p *proc) statusLocked() RuntimeStatus {
	st := RuntimeStatus{Name: p.rec.Name, Running: p.rec.Running, Reason: p.reason, ExitCode: p.exitCode}
	st.RestartPending, st.AutoRestartCount = p.autoRestartStateLocked()
	switch {
	case p.rec.Running:
		st.State = "running"
		if !p.startedAt.IsZero() && time.Since(p.startedAt) < startGrace {
			st.State = "starting"
		}
		if p.cmd != nil && p.cmd.Process != nil {
			st.PID = p.cmd.Process.Pid
		}
		if !p.startedAt.IsZero() {
			st.StartedAt = p.startedAt.Unix()
			st.UptimeSeconds = int64(time.Since(p.startedAt).Seconds())
		}
	case p.state == "failed":
		st.State = "failed"
	default:
		st.State = "stopped"
	}
	if !p.exitedAt.IsZero() {
		st.ExitedAt = p.exitedAt.Unix()
	}
	return st
}

// StatusOf 返回某台服务器的运行阶段快照;第二个返回值为 false 表示服务器不存在。
func (m *Manager) StatusOf(name string) (RuntimeStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.servers[name]
	if !ok {
		return RuntimeStatus{}, false
	}
	return p.statusLocked(), true
}

// IsRunning 查询服务器进程是否存活(线程安全)。
func (m *Manager) IsRunning(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.servers[name]
	return ok && p.rec.Running
}

// ConsoleTail 返回控制台环形缓冲尾部(不读磁盘日志),用于展示启动失败原因。
func (m *Manager) ConsoleTail(name string, maxBytes int) string {
	m.mu.Lock()
	p, ok := m.servers[name]
	m.mu.Unlock()
	if !ok || p.out == nil {
		return ""
	}
	b := p.out.Bytes()
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	return string(b)
}

// killProcess 立即终止进程(cancel + SIGKILL),幂等。
func (m *Manager) killProcess(p *proc) {
	m.mu.Lock()
	cancel, cmd := p.cancel, p.cmd
	m.mu.Unlock()
	p.stopOnce.Do(func() {
		if cancel != nil {
			cancel()
		}
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
}

// Stop 按配置发 stop 命令(默认)或强杀。优雅退出超时后强杀,并确认进程确实退出。
func (m *Manager) Stop(name string) error {
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if !p.rec.Running || p.ptyFile == nil {
		// 用户主动停止必须彻底:进程刚崩溃、自动重启还在退避等待时,这一句会取消它
		// (stopping=true 让等待中的 autoRestartAfter 放弃);Start() 会复位 stopping,
		// 所以对「本来就已停止」的服务器调用 Stop 不会污染下一次启动。
		p.stopping = true
		m.cancelAutoRestartLocked(p)
		m.mu.Unlock()
		return nil
	}
	// 标记为用户主动停止:进程退出时不记为「启动失败」,也不再自动重启。
	p.stopping = true
	m.cancelAutoRestartLocked(p)
	graceful := m.cfg.Bool("Server", "sendStopInsteadOfKill", true)
	serverType, appID := p.rec.Type, p.rec.AppID
	stopCmd := "stop"
	if len(p.rec.StopCommands) > 0 && p.rec.StopCommands[0] != "" {
		stopCmd = p.rec.StopCommands[0]
	}
	pty := p.ptyFile
	m.mu.Unlock()

	if graceful {
		// 控制字符形态的停止命令(`^C`/`^c`/`^D`…,Pterodactyl egg 的写法)按**控制字节**
		// 直接写进 PTY:行规程会把它变成对应信号(SIGINT/SIGEOF)发给前台进程组。
		if b, ok := ctrlStopByte(stopCmd); ok {
			_, _ = pty.Write([]byte{b})
		} else {
			_, _ = io.WriteString(pty, stopCmd+"\n")
		}
		// 等待保存完成，超过宽限期后强制结束进程。
		deadline := time.Now().Add(shutdownGrace(serverType, appID, stopCmd))
		for time.Now().Before(deadline) {
			if !m.IsRunning(name) {
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	m.killProcess(p)
	// 强杀后短暂等待,确认进程真的退出(否则紧接着的「启动」会撞上「已在运行」)。
	for i := 0; i < 25; i++ {
		if !m.IsRunning(name) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	if m.IsRunning(name) {
		return fmt.Errorf("关闭服务器失败: 服务器 %s 的进程仍在运行,请使用「强制终止进程」", name)
	}
	return nil
}

func shutdownGrace(serverType, appID, stopCommand string) time.Duration {
	if _, control := ctrlStopByte(stopCommand); !control {
		switch strings.ToLower(strings.TrimSpace(serverType)) {
		case "steam":
			if appID == "1061710" {
				// CryoFall's stop command can schedule a countdown before saving.
				// Preserve the Windows policy's 60 seconds plus a valid countdown.
				fields := strings.Fields(stopCommand)
				delay := 0
				if len(fields) >= 2 && fields[0] == "stop" && len(fields[1]) <= 3 && strings.Trim(fields[1], "0123456789") == "" {
					if seconds, err := strconv.Atoi(fields[1]); err == nil && seconds <= 300 {
						delay = seconds
					}
				}
				return time.Minute + time.Duration(delay)*time.Second
			}
		case "bedrock", "custom", "external":
		default:
			return time.Minute
		}
	}
	return 30 * time.Second
}

// ctrlStopByte 把 `^C`(Ctrl-C)这类**控制字符停止命令**解析成要写进 PTY 的字节。
// 支持 Pterodactyl egg 的 `^X` 写法与常见别名(ctrl_c / CTRL-C)。
// 返回 ok=false 表示这是一条普通文本命令,按 `cmd\n` 发送。
func ctrlStopByte(cmd string) (byte, bool) {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return 0, false
	}
	switch strings.ToLower(strings.ReplaceAll(s, "_", "-")) {
	case "ctrl-c", "ctrl+c", "^c":
		return 0x03, true // ETX → SIGINT
	case "ctrl-d", "ctrl+d", "^d":
		return 0x04, true // EOT → SIGEOF(正常结束 stdin)
	}
	// 通用 `^X` 写法(A-Z → 0x01-0x1A)
	if len(s) == 2 && s[0] == '^' {
		c := s[1]
		if c >= 'A' && c <= 'Z' {
			return c - 'A' + 1, true
		}
		if c >= 'a' && c <= 'z' {
			return c - 'a' + 1, true
		}
	}
	return 0, false
}

// Kill 立即强制终止服务器进程(不等优雅退出,对齐 Windows「强制终止」)。
func (m *Manager) Kill(name string) error {
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if !p.rec.Running {
		m.mu.Unlock()
		return fmt.Errorf("服务器未运行: %s", name)
	}
	p.stopping = true
	m.mu.Unlock()
	m.killProcess(p)
	return nil
}

// Send 向控制台写入一行命令。
func (m *Manager) Send(name, line string) error {
	return m.SendMode(name, line, "auto")
}

// SendMode 按传输方式发送指令:auto(有 RCON 用 RCON,否则传统输入)/
// rcon(强制 RCON)/traditional(强制写标准输入),与 Windows 版快捷终端一致。
func (m *Manager) SendMode(name, line, mode string) error {
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	running := p.rec.Running
	dir := p.rec.ExternalDir
	if dir == "" {
		dir = filepath.Join(m.cfg.ServerRoot(), p.rec.Name)
	}
	pty := p.ptyFile
	m.mu.Unlock()
	if !ok || !running || (pty == nil && mode == "traditional") {
		return fmt.Errorf("服务器未运行: %s", name)
	}
	useRCON := mode == "rcon"
	if mode == "auto" {
		cfg := readRCONConfig(dir)
		useRCON = cfg.Enabled && cfg.Password != ""
	}
	if useRCON {
		cfg := readRCONConfig(dir)
		if !cfg.Enabled || cfg.Password == "" {
			if mode == "rcon" {
				return fmt.Errorf("服务器未启用 RCON(请在 server.properties 里开启 enable-rcon 并设置 rcon.password)")
			}
		} else {
			addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
			if _, err := RCONExec(addr, cfg.Password, line, 5*time.Second); err == nil {
				return nil
			} else if mode == "rcon" {
				return err
			}
		}
	}
	if pty == nil {
		return fmt.Errorf("服务器未运行: %s", name)
	}
	_, err := io.WriteString(pty, line+"\n")
	return err
}

// SettingsPatch 服务器设置可更新字段(指针表示可选)。
type SettingsPatch struct {
	// CloudEnvironmentSource is supplied only by the verified cloud runtime
	// installer. Normal settings updates leave this provenance intact.
	CloudEnvironmentSource map[string]any
	JavaPath               string
	MinMemMB               *int
	MaxMemMB               *int
	OutputDecode           string
	InputEncode            string
	AutoRestart            *bool
	CoreFile               string
	StopCommands           []string
	Args                   []string
	MemoryUnit             string
	// Type / Version 只在记录里为空时被写入(见 UpdateSettings):给"先建了空记录、
	// 之后才装核心"的服务器补上类型与 MC 版本(install_core 用);非空不覆盖。
	Type    string
	Version string
}

// UpdateSettings 更新服务器设置并持久化。
func (m *Manager) UpdateSettings(name string, patch SettingsPatch) error {
	_, release, err := m.AcquireDirectoryOperation(name, "修改服务器设置")
	if err != nil {
		return err
	}
	defer release()
	return m.updateSettings(name, patch)
}

func (m *Manager) updateSettings(name string, patch SettingsPatch) error {
	// 记录字段受 m.mu 保护:整条「读 → 改」都在锁内做完。锁外读改 p.rec 会与
	// saveRecords 的锁内快照(崩溃泵落盘)以及云存档的并发写撞车,见 saveRecords 注释。
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if p.rec.Running {
		m.mu.Unlock()
		return fmt.Errorf("服务器运行中,请先停止再修改设置")
	}
	// 内存校验与 Create 同一套规则、同一句中文:补丁里没给的字段按记录现值算
	// (前端只改了最大内存时,最小内存仍是记录里的值,必须一起判)。
	effMin, effMax := p.rec.MinMemMB, p.rec.MaxMemMB
	if patch.MinMemMB != nil {
		effMin = *patch.MinMemMB
	}
	if patch.MaxMemMB != nil {
		effMax = *patch.MaxMemMB
	}
	if effMin < 0 || effMax < 0 {
		m.mu.Unlock()
		return fmt.Errorf("内存不能为负数")
	}
	if effMax > 0 && effMin > effMax {
		m.mu.Unlock()
		return fmt.Errorf("最小内存不能大于最大内存")
	}
	if patch.JavaPath != "" {
		p.rec.JavaPath = patch.JavaPath
	}
	if patch.MinMemMB != nil {
		p.rec.MinMemMB = *patch.MinMemMB
	}
	if patch.MaxMemMB != nil {
		p.rec.MaxMemMB = *patch.MaxMemMB
	}
	if patch.OutputDecode != "" {
		p.rec.OutputDecode = patch.OutputDecode
	}
	if patch.InputEncode != "" {
		p.rec.InputEncode = patch.InputEncode
	}
	if patch.AutoRestart != nil {
		p.rec.AutoRestart = *patch.AutoRestart
	}
	if patch.CoreFile != "" {
		p.rec.CoreFile = patch.CoreFile
	}
	if patch.StopCommands != nil {
		p.rec.StopCommands = patch.StopCommands
	}
	if patch.Args != nil {
		p.rec.Args = patch.Args
	}
	if patch.CloudEnvironmentSource != nil {
		next := make(map[string]any, len(p.rec.ExtraData)+2)
		for key, value := range p.rec.ExtraData {
			next[key] = value
		}
		next["cloud_environment_source"] = patch.CloudEnvironmentSource
		if build, ok := patch.CloudEnvironmentSource["coreBuild"].(string); ok {
			next["core_version"] = build
		}
		p.rec.ExtraData = next
	}
	if patch.MemoryUnit != "" {
		p.rec.MemoryUnit = patch.MemoryUnit
	}
	if patch.Type != "" && strings.TrimSpace(p.rec.Type) == "" {
		p.rec.Type = patch.Type
	}
	if patch.Version != "" && strings.TrimSpace(p.rec.Version) == "" {
		p.rec.Version = patch.Version
	}
	// 更新设置时也**不**把"还没有核心文件"当错误(那是正常中间态),只做兜底采纳:
	// 目录里已经有核心 jar 就按文件名认下来;硬拦截留在启动时(preflight)。
	// 注意 patch.CoreFile 为空只表示"这次没换核心"(api.go 无法区分缺省与显式空串)。
	//
	// 兜底采纳要扫目录(文件 IO),按「文件 IO 不持锁」的纪律放到锁外做:目录在锁内
	// 按记录算(不能叫 m.Dir —— 它自己会加锁,持锁调用就是死锁),采纳到的文件名
	// 再回锁内写回记录。
	dir := m.recDir(p.rec)
	probe := p.rec
	m.mu.Unlock()

	if adopted := adoptCoreFile(&probe, dir); adopted != "" {
		m.mu.Lock()
		if cur, ok2 := m.servers[name]; ok2 && strings.TrimSpace(cur.rec.CoreFile) == "" {
			cur.rec.CoreFile = adopted
		}
		m.mu.Unlock()
	}

	// 落盘与每服留档只用锁内取的快照(锁外不许再读 p.rec)。
	m.mu.Lock()
	rec, ok := m.recordSnapshotLocked(name)
	m.mu.Unlock()
	m.saveRecords()
	if ok {
		m.syncPerServerConfig(rec)
	}
	return nil
}

// Shutdown 停止全部运行中的服务器(进程退出前调用,避免留下孤儿进程)。
func (m *Manager) Shutdown() {
	m.mu.Lock()
	if m.shutdownDone != nil {
		done := m.shutdownDone
		m.mu.Unlock()
		<-done
		return
	}
	m.shutdownDone = make(chan struct{})
	shutdownDone := m.shutdownDone
	defer close(shutdownDone)
	// 进程正在退出:不再启动任何服务器,并打断排队中的自动重启退避等待。
	m.closed = true
	if m.done != nil {
		select {
		case <-m.done:
		default:
			close(m.done)
		}
	}
	// 发送停止命令要用的「是否运行中 / PTY / 停止命令」都在锁内取快照:记录与进程字段
	// 受 m.mu 保护(pump 退出时会持锁改 p.rec.Running / p.ptyFile),锁外只做写 PTY 与杀进程。
	type shutdownTarget struct {
		p       *proc
		pty     *os.File
		stopCmd string
	}
	targets := make([]shutdownTarget, 0, len(m.servers))
	for _, p := range m.servers {
		p.stopping = true
		m.cancelAutoRestartLocked(p)
		t := shutdownTarget{p: p, stopCmd: "stop"}
		if p.rec.Running && p.ptyFile != nil {
			t.pty = p.ptyFile
			if len(p.rec.StopCommands) > 0 && p.rec.StopCommands[0] != "" {
				t.stopCmd = p.rec.StopCommands[0]
			}
		}
		targets = append(targets, t)
	}
	m.mu.Unlock()
	for _, t := range targets {
		if t.pty != nil {
			if b, ok := ctrlStopByte(t.stopCmd); ok {
				_, _ = t.pty.Write([]byte{b})
			} else {
				_, _ = io.WriteString(t.pty, t.stopCmd+"\n")
			}
		}
	}
	// No Add can cross the closed flag above. Wait without mu/createMu: pumps
	// and their monitoring callbacks need those locks to finish their tail work.
	pumpsDone := make(chan struct{})
	go func() { m.pumps.Wait(); close(pumpsDone) }()
	grace := time.NewTimer(500 * time.Millisecond)
	defer grace.Stop()
	select {
	case <-pumpsDone:
	case <-grace.C:
		for _, t := range targets {
			m.killProcess(t.p)
			// A descendant can still hold the PTY slave after the leader dies.
			// Closing this master releases Read; cmd.Wait and all tail writes still
			// have to finish. This is not a process-tree reclamation guarantee.
			if t.pty != nil {
				_ = t.pty.Close()
			}
		}
		<-pumpsDone
	}
	// Only the first Shutdown cleans configurations, after every registered pump
	// (including removed/stopped records) has finished persisting its last state.
	m.ClearNewServerConfigsOnExit()
}

// Subscribe 订阅控制台输出(阻塞读;取消用 ctx)。
func (m *Manager) Subscribe(ctx context.Context, name string) (<-chan []byte, []byte, bool) {
	m.mu.Lock()
	p, ok := m.servers[name]
	m.mu.Unlock()
	if !ok {
		return nil, nil, false
	}
	ch := make(chan []byte, 64)
	p.subsMu.Lock()
	p.subs[ch] = struct{}{}
	p.subsMu.Unlock()
	go func() {
		<-ctx.Done()
		p.subsMu.Lock()
		if _, open := p.subs[ch]; open {
			delete(p.subs, ch)
			close(ch)
		}
		p.subsMu.Unlock()
	}()
	return ch, p.out.Bytes(), true
}

// SubscribeAll 订阅**全部**服务器的控制台输出(GET /api/servers/events 用),
// 并返回每个已有输出的服务器当前控制台缓冲快照(连上先补历史,再收实时帧)。
//
// 一条全局流把「多窗口多连接」收敛成「整个浏览器一条连接」(前端 sharedEvents.ts
// 用 BroadcastChannel 选主后共享这一条),避免占满浏览器对同一主机的连接池。
//
// 帧语义(与 /api/servers/{name}/events 的单服务器流不同,见 api.go serversEvents):
//   - 实时帧:ProcOutput{Server: 服务器名, Data: 本次输出块}
//   - 快照:订阅时返回 []ProcOutput(每个有输出的服务器一项,Data 为整段历史缓冲)
func (m *Manager) SubscribeAll(ctx context.Context) (<-chan ProcOutput, []ProcOutput) {
	m.mu.Lock()
	ch := make(chan ProcOutput, 64)
	m.allSubs[ch] = struct{}{}
	names := make([]string, 0, len(m.servers))
	for name, p := range m.servers {
		if p.out != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	snap := make([]ProcOutput, 0, len(names))
	for _, name := range names {
		b := m.servers[name].out.Bytes()
		if len(b) == 0 {
			continue
		}
		snap = append(snap, ProcOutput{Server: name, Data: b})
	}
	m.mu.Unlock()
	go func() {
		<-ctx.Done()
		m.mu.Lock()
		if _, open := m.allSubs[ch]; open {
			delete(m.allSubs, ch)
		}
		m.mu.Unlock()
	}()
	return ch, snap
}

// LogTail 返回日志文件的尾部(供 analyze 工具);基岩版 BDS 无 latest.log,
// 回退到控制台环形缓冲。
func (m *Manager) LogTail(name string, maxBytes int) string {
	dir := m.Dir(name)
	path := filepath.Join(dir, "logs", "latest.log")
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		st, err := f.Stat()
		if err == nil {
			off := int64(0)
			if st.Size() > int64(maxBytes) {
				off = st.Size() - int64(maxBytes)
			}
			_, _ = f.Seek(off, 0)
			b, _ := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
			if len(b) > 0 {
				return string(b)
			}
		}
	}
	m.mu.Lock()
	p, ok := m.servers[name]
	m.mu.Unlock()
	if !ok || p.out == nil {
		return ""
	}
	b := p.out.Bytes()
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	return string(b)
}

// Runtime 返回运行状态快照:PID、在线玩家(从控制台缓冲解析)与控制台尾部。
// 供 MCP 工具 ccgsl.get_server_status 使用(与 Windows 版字段一致)。
func (m *Manager) Runtime(name string) (pid int, players []string, tail string, running bool) {
	// 运行中判定与 PID 都取自锁内快照(记录/进程字段受 m.mu 保护);控制台缓冲自带锁。
	m.mu.Lock()
	p, ok := m.servers[name]
	if ok {
		running = p.rec.Running
		if running && p.cmd != nil && p.cmd.Process != nil {
			pid = p.cmd.Process.Pid
		}
	}
	m.mu.Unlock()
	if !ok || !running {
		return 0, nil, "", false
	}
	b := p.out.Bytes()
	tail = string(b)
	players = onlinePlayers(tail)
	return pid, players, tail, true
}

var (
	joinRe = regexp.MustCompile(`\]: ([A-Za-z0-9_]{1,16}) joined the game`)
	leftRe = regexp.MustCompile(`\]: ([A-Za-z0-9_]{1,16}) left the game`)
)

// onlinePlayers 按控制台缓冲里的加入/离开事件推算当前在线玩家。
func onlinePlayers(log string) []string {
	seen := map[string]bool{}
	var order []string
	for _, line := range strings.Split(log, "\n") {
		if m := joinRe.FindStringSubmatch(line); m != nil {
			if !seen[m[1]] {
				seen[m[1]] = true
				order = append(order, m[1])
			}
			continue
		}
		if m := leftRe.FindStringSubmatch(line); m != nil {
			if seen[m[1]] {
				seen[m[1]] = false
				for i, n := range order {
					if n == m[1] {
						order = append(order[:i], order[i+1:]...)
						break
					}
				}
			}
		}
	}
	out := []string{}
	for _, n := range order {
		if seen[n] {
			out = append(out, n)
		}
	}
	return out
}

// Rename 重命名服务器(目录与记录一起改);运行中拒绝。
func (m *Manager) Rename(name, newName string) error {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	if newName == "" || strings.ContainsAny(newName, `/\`) || newName == "." || newName == ".." {
		return fmt.Errorf("服务器名无效: %s", newName)
	}
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if p.rec.Running {
		m.mu.Unlock()
		return fmt.Errorf("服务器运行中,请先停止再重命名")
	}
	if _, exists := m.servers[newName]; exists {
		m.mu.Unlock()
		return fmt.Errorf("已存在同名服务器: %s", newName)
	}
	// 目录与记录必须一起改,顺序是「先移目录、再改记录」:移失败就原样返回,记录不动
	// (先改记录会把服务器变成记录与目录对不上的孤儿)。目录一律按当前开服目录算,
	// 与 Create / Dir / recDir 同源(自定义 Server.serverDirectory 也要跟着改名)。
	// 导入的外部文件夹不是本面板管的目录:只改记录,不动用户的原文件夹。
	external := strings.TrimSpace(p.rec.ExternalDir) != ""
	dir := m.recDir(p.rec)
	oldDir := filepath.Join(m.cfg.ServerRoot(), name)
	newDir := filepath.Join(m.cfg.ServerRoot(), newName)
	m.mu.Unlock()
	if err := m.directoryIdleLocked(dir); err != nil {
		return err
	}
	if !external {
		if err := m.directoryIdleLocked(newDir); err != nil {
			return err
		}
	}
	if !external {
		// 记录与目录必须一致:目录不在就说明记录已经漂移,拒绝改名而不是继续漂。
		if st, err := os.Stat(oldDir); err != nil || !st.IsDir() {
			return fmt.Errorf("服务器目录不存在: %s,已拒绝重命名(记录与目录必须一致)", oldDir)
		}
		// 目标目录已存在(os.Rename 会覆盖空目录、与非空目录合并)⇒ 拒绝,绝不覆盖/合并用户数据。
		if _, err := os.Stat(newDir); err == nil {
			return fmt.Errorf("目标目录已存在: %s", newDir)
		}
		if err := os.Rename(oldDir, newDir); err != nil {
			return fmt.Errorf("重命名目录失败: %w", err)
		}
	}
	m.mu.Lock()
	delete(m.servers, name)
	p.rec.Name = newName
	m.servers[newName] = p
	rec := p.rec
	m.mu.Unlock()
	m.saveRecords()
	// 每服配置留档跟着改名:先清掉旧名的目录,再按当前开关写新名的。
	m.removePerServerConfig(name)
	m.syncPerServerConfig(rec)
	return nil
}
