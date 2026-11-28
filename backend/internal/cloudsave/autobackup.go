package cloudsave

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"
)

// 自动备份的**定时器**(桌面端 CloudScheduler,core/CCGSLCloudScheduler.cpp:1-537)。
//
// 本文件只做"什么时候该跑"这件事,一次真正的备份由调用方注入(deps.Run):
// 数据面本包不读用户配置、不拿凭据、不发网络请求 —— 与 sweep.go 同一条纪律。
// 面板侧的接线在 internal/api/cloudsave_routes.go(那里才有 coreyun 客户端与
// 流水线),所以"跑一台服务器 + 按 keepCount 轮转"永远只有一条实现。
//
// # 触发契约(B1 §6 冻结语义)
//
//   - **intervalMinutes > 0 ⇒ 以间隔为准**(即使 dailyAt 同时配着;**绝不**再走每日那条);
//     距上次运行 ≥ N 分钟就触发。首次启用(没有任何时间戳)不会立刻补跑。
//   - 否则按 `dailyAt "HH:MM"`:**当天还没跑过**且已过该时刻 ⇒ 触发;
//     首次启用会把"今天已跑"标记写成本日(否则 20:00 启用"每天 04:00"会立刻补跑,
//     用户没这个预期 —— 桌面端在 setConfig 里做的事,这里由**配置变化**观测承担)。
//   - `enabled=false` ⇒ 一个字节都不动(连时间戳都不写)。
//
// # 三条硬要求
//
//  1. **不可重入**:一次没跑完 ⇒ 下一次记 `skipped(running)`(CAS 闸门,不是锁等待);
//  2. **显式原因**(不静默):`skipped(not-logged-in)` / `skipped(no-servers)` / `skipped(running)`
//     写进本地历史的 `auto` 段(键名与桌面端逐字相同:`lastRunAtMs` / `lastRunText` /
//     `lastRunDailyDate`);
//  3. **成功后按 keepCount 轮转**:由调用方注入的 Rotate 承担,它**必须**调
//     EnforceKeepCount(本仓既有实现),不许另写一份删除逻辑。
//
// # 与面板既有调度约定的一致性
//
// 形态照 internal/sched:单条 goroutine + 固定周期 tick(可中断)+ `Close()` 幂等收尾 +
// 状态加锁 + **任何异常都不许逃逸**(tick 内 recover 落地成日志)。

// AutoBackupTickInterval 是判定周期(桌面端 kTickSleepMs × kTickSleeps = 200ms × 25 = 5s)。
const AutoBackupTickInterval = 5 * time.Second

// 自动备份运行记录的键名(桌面端 `auto` 段逐字:core/CCGSLCloudBackupStore.cpp)。
const (
	AutoStateKeyLastRunAtMs      = "lastRunAtMs"
	AutoStateKeyLastRunText      = "lastRunText"
	AutoStateKeyLastRunDailyDate = "lastRunDailyDate"
	// AutoDateLayout 是"当日标记"的日期形状(桌面端 dateText = %Y-%m-%d)。
	AutoDateLayout = "2006-01-02"
	// AutoTimeLayout 是摘要里的本地时间形状(桌面端 dateTimeText = %Y-%m-%d %H:%M)。
	AutoTimeLayout = "2006-01-02 15:04"
)

// 跳过的原因串(桌面端 persistLastRun 的原文;UI 与自测读同一句)。
const (
	AutoSkipNotLoggedIn = "skipped(not-logged-in)"
	AutoSkipNoServers   = "skipped(no-servers)"
	AutoSkipRunning     = "skipped(running)"
)

// AutoBackupState 是"上次跑成什么样"(桌面端 lastRunAtMs / lastRunText / lastRunDailyDate)。
type AutoBackupState struct {
	LastRunAtMs      int64  `json:"lastRunAtMs"`
	LastRunText      string `json:"lastRunText"`
	LastRunDailyDate string `json:"lastRunDailyDate"`
}

// AutoBackupRunResult 是一次单机备份的结果(由 deps.Run 交回)。
type AutoBackupRunResult struct {
	// OK=true ⇒ 这一台成功了(随后才会按 keepCount 轮转)。
	OK bool
	// Notes 是这一台的执行记录(如 "ok" / "failed(<原因>)";只含给人看的原因串)。
	Notes []string
	// Error 是失败原因(OK=false 时进摘要;不含凭据)。
	Error string
}

// AutoBackupDeps 是调度器需要的全部外部能力(注入;生产由 api 层提供)。
type AutoBackupDeps struct {
	// DataDir 是数据根:运行记录写进 <DataDir>/CCGSL/cloud_backups.json 的 `auto` 段。
	DataDir string
	// Config 每次判定时读一次配置(改配置立即生效,不必重启)。
	Config func() AutoBackupConfig
	// LoggedIn 报告云存档账号是否已登录(未登录 ⇒ skipped(not-logged-in))。
	LoggedIn func() bool
	// Run 真正跑一台服务器的备份。reason ∈ {"interval","daily"}。
	Run func(ctx context.Context, server, reason string) AutoBackupRunResult
	// Rotate 在一次**成功**之后执行 keepCount 轮转(实现必须调 EnforceKeepCount)。
	// nil ⇒ 不轮转(自测/未接线的形态)。
	Rotate func(ctx context.Context, server string, keepCount int) []string
	// Now 是时钟(nil ⇒ time.Now)。自测注入固定时钟,不做任何 sleep。
	Now func() time.Time
	// Logf 是日志(nil ⇒ log.Printf)。
	Logf func(format string, args ...any)
}

// AutoBackupScheduler 是自动备份的定时器。
type AutoBackupScheduler struct {
	deps AutoBackupDeps

	mu      sync.Mutex
	state   AutoBackupState
	running bool
	started bool
	stopped bool
	stop    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	// cfgFingerprint 是上次观测到的日程指纹:变了 ⇒ "刚启用/刚改日程" ⇒ 补记当日标记。
	cfgFingerprint string
	// lastDecision 是最近一次判定的结果(状态接口用;不参与判定)。
	lastDecision string
}

// NewAutoBackupScheduler 造一个调度器(**不**起 goroutine;Start 才起)。
func NewAutoBackupScheduler(deps AutoBackupDeps) *AutoBackupScheduler {
	s := &AutoBackupScheduler{deps: deps, stop: make(chan struct{})}
	s.state = LoadAutoBackupState(deps.DataDir)
	return s
}

func (s *AutoBackupScheduler) now() time.Time {
	if s.deps.Now != nil {
		return s.deps.Now()
	}
	return time.Now()
}

func (s *AutoBackupScheduler) logf(format string, args ...any) {
	if s.deps.Logf != nil {
		s.deps.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (s *AutoBackupScheduler) config() AutoBackupConfig {
	if s.deps.Config == nil {
		return DefaultAutoBackupConfig()
	}
	return s.deps.Config()
}

// Start 起**自己的** tick goroutine(幂等)。起之前先把"首次启用"的标记补好:
// 没有任何时间戳 ⇒ 记成本刻;这样"刚打开自动备份"不会立刻补跑一次。
//
// 面板里由**既有调度器**驱动(见 AttachTo):只有没有调度器可用时(单测/独立使用)
// 才走这条自带 goroutine 的形态。
func (s *AutoBackupScheduler) Start() {
	if !s.markStarted() {
		return
	}
	s.mu.Lock()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.mu.Unlock()
	s.primeFirstUse(s.now())
	go s.loop()
}

// AttachTo 是"由外部按周期调 Tick"的形态(面板既有调度器就是那个外部):
// 只做首次启用的补记并建立取消上下文,**不起自己的 goroutine**。
func (s *AutoBackupScheduler) AttachTo() {
	if !s.markStarted() {
		return
	}
	s.context()
	s.primeFirstUse(s.now())
}

func (s *AutoBackupScheduler) markStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return false
	}
	s.started = true
	return true
}

// Close 停 tick goroutine(幂等;进行中的一次运行会在下一台服务器前收尾)。
func (s *AutoBackupScheduler) Close() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	cancel := s.cancel
	stop := s.stop
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	close(stop)
}

// Started 报告调度器是否已起步(状态接口用)。
func (s *AutoBackupScheduler) Started() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// Running 报告当前是否有一次自动备份在跑(不可重入的证据)。
func (s *AutoBackupScheduler) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// State 返回运行记录(副本)。
func (s *AutoBackupScheduler) State() AutoBackupState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// LastDecision 返回最近一次判定的说明(纯诊断,不参与判定)。
func (s *AutoBackupScheduler) LastDecision() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastDecision
}

func (s *AutoBackupScheduler) context() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	return s.ctx
}

func (s *AutoBackupScheduler) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

func (s *AutoBackupScheduler) loop() {
	defer func() {
		if r := recover(); r != nil {
			s.logf("[CCGSL] 云存档自动备份 tick 异常(已接住,调度器继续): %v", r)
		}
	}()
	ticker := time.NewTicker(AutoBackupTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			func() {
				// 一条 tick 的任何异常都不许逃逸(桌面端同一条硬约束)。
				defer func() {
					if r := recover(); r != nil {
						s.logf("[CCGSL] 云存档自动备份 tick 异常(已接住): %v", r)
					}
				}()
				s.Tick(s.now())
			}()
		}
	}
}

// Tick 判定一次(now 由调用方给 ⇒ 自测注入时钟,不 sleep)。返回是否真的跑了一轮。
func (s *AutoBackupScheduler) Tick(now time.Time) bool {
	cfg := s.config()
	s.observeConfig(cfg, now)

	if !cfg.Enabled {
		s.setDecision("disabled")
		return false
	}

	st := s.State()
	if cfg.IntervalMinutes > 0 {
		// **间隔优先**:即使已过 dailyAt、即使今天还没跑,也只按间隔判。
		due := int64(cfg.IntervalMinutes) * 60 * 1000
		if st.LastRunAtMs == 0 || now.UnixMilli()-st.LastRunAtMs >= due {
			return s.runOnce(now, "interval", cfg)
		}
		s.setDecision("interval-not-due")
		return false
	}

	daily, ok := DailyAtMinutes(cfg.DailyAt)
	if !ok {
		// 时间格式不合法:配置页负责校验;这里**静默不动**,绝不猜用户想要几点。
		s.setDecision("bad-daily-at")
		return false
	}
	if st.LastRunDailyDate == now.Format(AutoDateLayout) {
		s.setDecision("daily-already-ran-today")
		return false
	}
	if now.Hour()*60+now.Minute() >= daily {
		return s.runOnce(now, "daily", cfg)
	}
	s.setDecision("daily-not-due")
	return false
}

// NextRunText 计算下次该跑的时刻(桌面端 nextRunText;没有下次 ⇒ 空串)。
func (s *AutoBackupScheduler) NextRunText() string {
	cfg := s.config()
	if !cfg.Enabled {
		return ""
	}
	now := s.now()
	st := s.State()
	if cfg.IntervalMinutes > 0 {
		base := st.LastRunAtMs
		if base == 0 {
			base = now.UnixMilli()
		}
		next := time.UnixMilli(base + int64(cfg.IntervalMinutes)*60*1000)
		return next.Format(AutoTimeLayout)
	}
	daily, ok := DailyAtMinutes(cfg.DailyAt)
	if !ok {
		return ""
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), daily/60, daily%60, 0, 0, now.Location())
	if now.Hour()*60+now.Minute() >= daily || st.LastRunDailyDate == now.Format(AutoDateLayout) {
		at = at.Add(24 * time.Hour) // 已过今天的点(或今天已跑)⇒ 下一次是明天
	}
	return at.Format(AutoTimeLayout)
}

// observeConfig 观测配置变化:刚启用/刚改日程 ⇒ 把"今天已跑"标记补成本日
// (桌面端 setConfig 的同一条语义;否则 20:00 启用"每天 04:00"会立刻补跑)。
func (s *AutoBackupScheduler) observeConfig(cfg AutoBackupConfig, now time.Time) {
	fp := configFingerprint(cfg)
	s.mu.Lock()
	changed := s.cfgFingerprint != "" && s.cfgFingerprint != fp
	s.cfgFingerprint = fp
	enabled := cfg.Enabled
	s.mu.Unlock()
	if !changed || !enabled {
		return // 关闭状态不做任何写入
	}
	// 改日程:补记当日标记(保留上次运行时间戳);间隔模式下若还没有时间戳也补一个。
	s.mu.Lock()
	needPersist := s.state.LastRunDailyDate != now.Format(AutoDateLayout)
	s.state.LastRunDailyDate = now.Format(AutoDateLayout)
	if cfg.IntervalMinutes > 0 && s.state.LastRunAtMs == 0 {
		s.state.LastRunAtMs = now.UnixMilli()
	}
	state := s.state
	s.mu.Unlock()
	if needPersist {
		s.persistState(state)
	}
}

// primeFirstUse 是 Start 时的一次性补记:这台机器**从来没有跑过**(两个标记都空)
// ⇒ 记成本刻,避免"刚打开自动备份就立刻补跑一次"(B1 §6「首次启用不会立刻补跑」)。
//
// ⚠ 与桌面端的差异:桌面端在 setConfig(用户保存设置)时刻补记,这里没有那个时刻,
// 所以用"两个标记都空"当作"这是首次启用"。已有历史(哪怕只跑过一次)时**不补记** ——
// 重启后的补跑语义与桌面端逐条一致(昨天 04:00 跑过、今天 05:00 重启 ⇒ 今天照跑)。
func (s *AutoBackupScheduler) primeFirstUse(now time.Time) {
	s.mu.Lock()
	cfg := AutoBackupConfig{}
	if s.deps.Config != nil {
		cfg = s.deps.Config()
	}
	if !cfg.Enabled {
		// 关闭状态 = 一个字节都不动(连标记都不写);等它被打开时由
		// observeConfig 的变化检测补记(即"刚启用"那一刻)。
		s.cfgFingerprint = configFingerprint(cfg)
		s.mu.Unlock()
		return
	}
	if s.state.LastRunAtMs != 0 || s.state.LastRunDailyDate != "" {
		s.mu.Unlock()
		return
	}
	s.state.LastRunAtMs = now.UnixMilli()
	s.state.LastRunDailyDate = now.Format(AutoDateLayout)
	s.cfgFingerprint = configFingerprint(cfg)
	state := s.state
	s.mu.Unlock()
	s.persistState(state)
}

func configFingerprint(cfg AutoBackupConfig) string {
	return cfg.DailyAt + "|" + strconv.FormatInt(int64(cfg.IntervalMinutes), 10) + "|" +
		boolText(cfg.Enabled) + "|" + EncodeStringList(cfg.Servers) + "|" +
		strconv.FormatInt(int64(cfg.KeepCount), 10)
}

func boolText(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// runOnce 执行一轮(调用方保证已满足触发条件)。
func (s *AutoBackupScheduler) runOnce(now time.Time, reason string, cfg AutoBackupConfig) bool {
	if !s.beginRun() {
		// 不可重入:**前一次没跑完** ⇒ 记原因(不排队、不等待)。
		// 与其它出口同形:persistLastRun 也把"今天已跑"标记写成本日(桌面端逐字)。
		// 去重:连续多次判定都撞上"还在跑"时不反复写同一行(一次长上传会撞很多次;
		// 用户要看到的是**原因**,不是同一行的 N 份副本)。
		if s.State().LastRunText != AutoSkipRunning {
			s.persistWithDaily(AutoSkipRunning, now)
		}
		s.setDecision("skipped-running")
		s.logf("[CCGSL] 云存档自动备份跳过:上一次还在跑")
		return false
	}
	defer s.endRun()

	ctx := s.context()
	if s.deps.LoggedIn == nil || !s.deps.LoggedIn() {
		s.persistWithDaily(AutoSkipNotLoggedIn, now)
		s.setDecision("skipped-not-logged-in")
		s.logf("[CCGSL] 云存档自动备份跳过:未登录云存档账号")
		return false
	}
	if len(cfg.Servers) == 0 {
		// servers 空 = **不跑**(桌面端语义;不是"全部服务器")。
		s.persistWithDaily(AutoSkipNoServers, now)
		s.setDecision("skipped-no-servers")
		return false
	}

	summary := now.Format(AutoTimeLayout) + " " + reason
	okCount, failCount := 0, 0
	for _, server := range cfg.Servers {
		if s.isStopped() {
			break // 退出中:不再开新的服务器
		}
		notes := []string{}
		res := AutoBackupRunResult{}
		if s.deps.Run != nil {
			res = s.deps.Run(ctx, server, reason)
		} else {
			res = AutoBackupRunResult{OK: false, Error: "没有接线(run 未注入)"}
		}
		if res.OK {
			okCount++
			notes = append(notes, "ok")
			if s.deps.Rotate != nil {
				notes = append(notes, s.deps.Rotate(ctx, server, cfg.KeepCount)...)
			}
		} else {
			failCount++
			errText := res.Error
			if errText == "" {
				errText = "未知原因"
			}
			notes = append(notes, "failed("+errText+")")
			s.logf("[CCGSL] 云存档自动备份失败 server=%s error=%s", server, errText)
		}
		notes = append(res.Notes, notes...)
		summary += " | " + server + ":" + joinNotes(notes)
	}
	summary += " | ok=" + strconv.Itoa(okCount) + " fail=" + strconv.Itoa(failCount)
	s.persistWithDaily(summary, now)
	s.setDecision("ran")
	s.logf("[CCGSL] 云存档自动备份结束 ok=%d fail=%d", okCount, failCount)
	return okCount > 0 && failCount == 0
}

func joinNotes(notes []string) string {
	out := ""
	for i, n := range notes {
		if i > 0 {
			out += ","
		}
		out += n
	}
	return out
}

// beginRun / endRun 是**不可重入**的 CAS 闸门(等价桌面端的 m_running.compare_exchange_strong)。
func (s *AutoBackupScheduler) beginRun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return false
	}
	s.running = true
	return true
}

func (s *AutoBackupScheduler) endRun() {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
}

// persistWithDaily 记一次运行并把"今天已跑"标记写成本日(桌面端 persistLastRun)。
func (s *AutoBackupScheduler) persistWithDaily(text string, now time.Time) {
	s.mu.Lock()
	s.state.LastRunAtMs = now.UnixMilli()
	s.state.LastRunText = text
	s.state.LastRunDailyDate = now.Format(AutoDateLayout)
	state := s.state
	s.mu.Unlock()
	s.persistState(state)
}

func (s *AutoBackupScheduler) persistState(state AutoBackupState) {
	if err := SaveAutoBackupState(s.deps.DataDir, state); err != nil {
		s.logf("[CCGSL] 云存档自动备份运行记录写入失败: %v", err)
	}
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
}

func (s *AutoBackupScheduler) setDecision(d string) {
	s.mu.Lock()
	s.lastDecision = d
	s.mu.Unlock()
}

// ---------------------------------------------------------------------------
// 运行记录(本地历史的 `auto` 段;键名与桌面端逐字相同)
// ---------------------------------------------------------------------------

// LoadAutoBackupState 从本地历史读运行记录;文件不存在/坏 ⇒ 零值(绝不抛)。
func LoadAutoBackupState(dataDir string) AutoBackupState {
	h := LoadHistory(dataDir)
	out := AutoBackupState{}
	if h.Auto == nil {
		return out
	}
	out.LastRunAtMs = int64FromJSON(h.Auto[AutoStateKeyLastRunAtMs])
	out.LastRunText = stringFromJSON(h.Auto[AutoStateKeyLastRunText])
	out.LastRunDailyDate = stringFromJSON(h.Auto[AutoStateKeyLastRunDailyDate])
	return out
}

// SaveAutoBackupState 把运行记录写回本地历史的 `auto` 段(**只改这三个键**,
// `auto` 里其它键与整份备份清单逐字保留 —— 与桌面端"读 → 改 → 写"同一条纪律)。
func SaveAutoBackupState(dataDir string, st AutoBackupState) error {
	if dataDir == "" {
		return nil
	}
	h := LoadHistory(dataDir)
	if h.Auto == nil {
		h.Auto = map[string]any{}
	}
	h.Auto[AutoStateKeyLastRunAtMs] = st.LastRunAtMs
	h.Auto[AutoStateKeyLastRunText] = st.LastRunText
	h.Auto[AutoStateKeyLastRunDailyDate] = st.LastRunDailyDate
	return h.Save(dataDir)
}
