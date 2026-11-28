// Package download 实现下载任务队列:进度、取消、SSE 广播。
// 与 Windows 版下载中心行为对齐:下载进数据目录 Downloads/,可指定目标服务器目录。
//
// 设置项:
//   - Download.downloadThreads:分片线程数;服务端支持 HTTP Range 时按该值并发分段,
//     否则回退单连接。
//   - Download.saveSameFileException:同名文件策略(ask / overwrite / stop)。
package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// maxDownloadThreads 分片数上限(防止设置里填一个大数把连接/句柄打满)。
const maxDownloadThreads = 64

// minSegmentBytes 小于这个大小就不值得分段(每片至少要有点内容)。
const minSegmentBytes = 1 << 20

// 连接级超时与「卡住」看门狗。存在的理由和 source 包 newSourceTransport 完全一样,
// 但这是**下载数据通路**,代价更高:没有它们时,上游 TCP 建连成功却永不回响应头
// (被墙/透明代理劫持/镜像挂死的典型形态),http.Client{Timeout: 0} 会一直等下去 ——
// 任务永远停在 queued(界面显示「等待中」),既不报错、也不触发换源回退。
// 变量而不是常量:单测要把它们调小到毫秒级。
var (
	// downloadDialTimeout 建连上限。
	downloadDialTimeout = 20 * time.Second
	// downloadTLSHandshakeTimeout TLS 握手上限。
	downloadTLSHandshakeTimeout = 15 * time.Second
	// downloadResponseHeaderTimeout 发出请求后等响应头的上限(prepareRange/streamOnce 共用)。
	downloadResponseHeaderTimeout = 30 * time.Second
	// downloadStallTimeout body 连续无新字节的上限:超过就判定「连接被挂起」并放弃这次请求,
	// 让既有的换源回退接管。定时器在有新字节时重置,所以慢而稳定的下载不受影响。
	downloadStallTimeout = 90 * time.Second
)

// newDownloadTransport 用默认传输的副本加连接级超时(保留默认代理/连接池/HTTP2 行为)。
func newDownloadTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: downloadDialTimeout, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = downloadTLSHandshakeTimeout
	tr.ResponseHeaderTimeout = downloadResponseHeaderTimeout
	return tr
}

// newDownloadClient 返回一个带连接级超时的下载客户端。
// timeout<=0 表示「不限制整次传输的总时长」—— 大文件本来就要慢慢下;
// 防挂起靠 newDownloadTransport 的响应头超时 + stallTimer 的无字节看门狗,
// 而不是一个会把慢速大文件误杀的粗暴总超时。
func newDownloadClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: newDownloadTransport()}
}

// errStalled 是「上游连上了但长时间一个字节都不给」的哨兵错误:可回退的失败。
var errStalled = errors.New("上游长时间无数据,连接像是被挂起(网络被劫持或镜像不可达)")

// stallTimer 是「body 连续无新字节」看门狗:到点就取消本次请求的 context,
// 让阻塞中的 resp.Body.Read 立刻返回,从而把「永远等下去」变成一个可回退的错误。
//
// 暂停(pause)时必须停表:挂闸门等「继续」是正常的用户行为,不能算上游卡住。
// 停表只是两道防线之一 —— 已经堵在 resp.Body.Read 里的那一次读没法被停表打断,
// 所以到点回调 fire() 还会再问一次 isPaused:任务确实处于暂停态就重新计时。
type stallTimer struct {
	d        time.Duration
	cancel   context.CancelFunc
	isPaused func() bool
	mu       sync.Mutex
	t        *time.Timer
	armed    bool
	off      bool // 暂停期间为真:停表且不接受 tick
}

func newStallTimer(d time.Duration, cancel context.CancelFunc, isPaused func() bool) *stallTimer {
	s := &stallTimer{d: d, cancel: cancel, isPaused: isPaused}
	if d > 0 {
		s.t = time.AfterFunc(d, s.fire)
		s.armed = true
	}
	return s
}

// fire 是到点回调:任务被暂停时不算「上游卡住」,重新计时;否则取消本次请求。
// 锁序固定为 s.mu → m.mu(isPaused 取 Manager 锁),反向不存在。
func (s *stallTimer) fire() {
	s.mu.Lock()
	if s.off || (s.isPaused != nil && s.isPaused()) {
		s.t.Reset(s.d)
		s.mu.Unlock()
		return
	}
	s.armed = false
	s.mu.Unlock()
	s.cancel()
}

// tick 报告「刚读到新字节」,把计时重新拉满。
func (s *stallTimer) tick() {
	if s == nil || s.t == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.off {
		s.t.Reset(s.d)
		s.armed = true
	}
}

// pause/resume 包住挂闸门(任务被暂停)的等待:期间停表。
func (s *stallTimer) pause() {
	if s == nil || s.t == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.off = true
	if s.armed {
		s.t.Stop()
		s.armed = false
	}
}

func (s *stallTimer) resume() {
	if s == nil || s.t == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.off = false
	s.t.Reset(s.d)
	s.armed = true
}

func (s *stallTimer) stop() {
	if s == nil || s.t == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.armed {
		s.t.Stop()
		s.armed = false
	}
}

// stalledError 在「请求 context 被看门狗取消」时把裸的 context.Canceled 换成可读原因;
// 用户主动取消(ctx 已 Done)不在此列,仍走 errCancelled。
func stalledError(ctx, sctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	if sctx.Err() != nil {
		return errStalled
	}
	return err
}

type Task struct {
	ID        string     `json:"id"`
	URL       string     `json:"url"`
	File      string     `json:"file"`
	Server    string     `json:"server,omitempty"`
	Size      int64      `json:"size"`
	Received  int64      `json:"received"`
	Status    TaskStatus `json:"status"` // 取值集合见 status.go(queued/downloading/paused/done/failed/cancelled)
	Error     string     `json:"error,omitempty"`
	Speed     int64      `json:"speed"`
	CreatedAt int64      `json:"created_at"`
	// Notice 是一次性界面提示(同名文件策略等,见 Manager.sameFilePolicy)。
	Notice string `json:"notice,omitempty"`
	// FinishedAt 为进入终态的时间(0 表示仍在进行)。
	FinishedAt int64 `json:"finished_at,omitempty"`
	// Threads 为本次实际使用的分片数(1 = 单连接)。
	Threads int `json:"threads,omitempty"`
	// Label 是任务中心里显示的名字(见 Manager.SetLabel):由发起下载的那条流程
	// 挂上(如 AI 的「Java 21 安装」),留空时任务中心按文件名 File 显示。
	Label string `json:"label,omitempty"`
}

// Record 是已结束下载的历史记录(「下载记录」弹窗用)。
type Record struct {
	File       string     `json:"file"`
	URL        string     `json:"url"`
	Size       int64      `json:"size"`
	Received   int64      `json:"received"`
	Status     TaskStatus `json:"status"`
	Error      string     `json:"error,omitempty"`
	FinishedAt int64      `json:"finished_at"`
}

const maxRecords = 200

type Manager struct {
	mu             sync.Mutex
	directoryGuard func(server, dir string) (release func(), err error)
	tasks          map[string]*Task
	subs           map[string]map[chan Task]struct{}
	cancels        map[string]context.CancelFunc
	// allSubs 是「全部任务」订阅者(GET /api/downloads/events 用):一条 SSE 覆盖所有
	// 下载任务,而不是每个任务一条连接(GET /api/downloads/{id}/events)。
	allSubs map[chan Task]struct{}
	// gates 为暂停闸门:存在即表示该任务被暂停,继续时关闭 channel 放行。
	gates map[string]chan struct{}
	// destinations 记录每个任务的目标绝对路径,供幂等去重比较(只比 (url, 目标) 二元组)。
	destinations map[string]string
	// installs 记录每个任务的「下载完怎么落地」回调(见 install.go);没有条目 = 原样落地。
	installs map[string]InstallFunc
	records  []Record
	dataDir  string
	nextID   int64
	// workers 记录每个下载 worker goroutine 的存活(见 StartWithInstall 的 Add/Done)。
	// 生产路径只做 Add/Done,不改变任何下载行为;它存在的理由是收尾必须能**确定地**等到
	// worker 退出:任务被取消后 worker 仍会走 finish() → saveRecordsLocked() 往数据目录里写
	// download_records.json、并清 .part,而数据目录的删除(t.TempDir() 的 RemoveAll)如果与
	// 这次写并发,就会报「unlinkat … directory not empty」。
	workers sync.WaitGroup
	// cfg 由 main.go 注入(SetConfig):downloadThreads / saveSameFileException。
	cfg *config.Config
}

func New(dataDir string) *Manager {
	_ = os.MkdirAll(filepath.Join(dataDir, "Downloads"), 0o755)
	m := &Manager{
		tasks:        map[string]*Task{},
		subs:         map[string]map[chan Task]struct{}{},
		cancels:      map[string]context.CancelFunc{},
		allSubs:      map[chan Task]struct{}{},
		gates:        map[string]chan struct{}{},
		destinations: map[string]string{},
		installs:     map[string]InstallFunc{},
		dataDir:      dataDir,
	}
	m.loadRecords()
	return m
}

// SetConfig 注入配置(downloadThreads / saveSameFileException);读当前值,设置改完即生效。
func (m *Manager) SetConfig(cfg *config.Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
}

// threads 返回分片线程数(Download.downloadThreads,默认 16;夹在 1..maxDownloadThreads)。
func (m *Manager) threads() int {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	n := 16
	if cfg != nil {
		n = cfg.Num("Download", "downloadThreads", 16)
	}
	if n < 1 {
		n = 1
	}
	if n > maxDownloadThreads {
		n = maxDownloadThreads
	}
	return n
}

// sameFilePolicy 返回同名文件策略(Download.saveSameFileException):ask / overwrite / stop。
func (m *Manager) sameFilePolicy() string {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	if cfg == nil {
		return "ask"
	}
	switch p := strings.ToLower(strings.TrimSpace(cfg.Str("Download", "saveSameFileException", "ask"))); p {
	case "ask", "overwrite", "stop":
		return p
	default:
		return "ask"
	}
}

func (m *Manager) recordsPath() string {
	return filepath.Join(m.dataDir, "download_records.json")
}

func (m *Manager) loadRecords() {
	b, err := os.ReadFile(m.recordsPath())
	if err != nil {
		return
	}
	var recs []Record
	if json.Unmarshal(b, &recs) != nil {
		return
	}
	m.records = recs
}

// saveRecordsLocked 需持有 m.mu。
func (m *Manager) saveRecordsLocked() {
	b, err := json.MarshalIndent(m.records, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(m.recordsPath(), b, 0o644)
}

// Records 返回历史记录(新的在前)。
func (m *Manager) Records() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Record, len(m.records))
	copy(out, m.records)
	return out
}

// ClearRecords 清空历史记录。
func (m *Manager) ClearRecords() {
	m.mu.Lock()
	m.records = nil
	m.saveRecordsLocked()
	m.mu.Unlock()
}

// Pause 暂停下载。
func (m *Manager) Pause(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return fmt.Errorf("任务不存在: %s", id)
	}
	if t.Status != StatusDownloading && t.Status != StatusQueued {
		return fmt.Errorf("当前状态无法暂停")
	}
	if _, ok := m.gates[id]; !ok {
		m.gates[id] = make(chan struct{})
	}
	t.Status = StatusPaused
	t.Speed = 0
	m.publishLocked(*t)
	return nil
}

// Resume 继续下载。
func (m *Manager) Resume(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return fmt.Errorf("任务不存在: %s", id)
	}
	if t.Status != StatusPaused {
		return fmt.Errorf("当前状态无法继续")
	}
	if g, ok := m.gates[id]; ok {
		close(g)
		delete(m.gates, id)
	}
	t.Status = StatusDownloading
	m.publishLocked(*t)
	return nil
}

// waitGate 在任务被暂停时阻塞,直到继续或取消。
func (m *Manager) waitGate(ctx context.Context, id string) bool {
	m.mu.Lock()
	g, paused := m.gates[id]
	m.mu.Unlock()
	if !paused {
		return true
	}
	select {
	case <-g:
		return true
	case <-ctx.Done():
		return false
	}
}

// isPaused 报告任务是否正挂在暂停闸门上(看门狗据此区分「用户暂停」与「上游卡住」)。
func (m *Manager) isPaused(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, paused := m.gates[id]
	return paused
}

func (m *Manager) List() []Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, *t)
	}
	return out
}

func (m *Manager) Get(id string) (Task, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return Task{}, false
	}
	return *t, true
}

// SetLabel 给一个下载任务挂上展示用名字(任务中心把它当标题,见 api/tasks.go);
// 返回是否命中任务。下载页仍然按文件名展示,Label 只影响任务中心。
//
// 典型用途:AI 的一键装 Java 走的是普通下载任务,任务中心里显示
// 「Java 21 安装」比裸的 JDK 压缩包文件名好懂得多(见 mcp 的 install_java)。
func (m *Manager) SetLabel(id, label string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return false
	}
	t.Label = label
	return true
}

func (m *Manager) publish(t Task) {
	m.mu.Lock()
	// publish 用新副本覆盖任务结构体(进度/状态),显式挂过的 Label 必须一起带过来,
	// 否则下载每推进一步就把任务中心的显示名退回成裸文件名。
	if old, ok := m.tasks[t.ID]; ok && old.Label != "" {
		t.Label = old.Label
	}
	m.tasks[t.ID] = &t
	m.publishAllLocked(t)
	chans := m.subs[t.ID]
	m.mu.Unlock()
	if chans == nil {
		return
	}
	for ch := range chans {
		select {
		case ch <- t:
		default:
		}
	}
}

// publishAllLocked 通知「全部任务」订阅者(单条 SSE),需持有 m.mu;通道带缓冲,满则丢帧。
func (m *Manager) publishAllLocked(t Task) {
	for ch := range m.allSubs {
		select {
		case ch <- t:
		default:
		}
	}
}

// Start 发起下载(异步);destDir 为空时下载进 Downloads/。
//
// 同名文件策略(Download.saveSameFileException):
//   - stop:目标已存在同名文件 → 直接拒绝(不建任务);
//   - overwrite:覆盖旧文件(不额外提示);
//   - ask(默认):无弹窗入口,按覆盖继续并在任务 Notice 里说明。
//
// 幂等:同一 (url, 目标目录 + 文件名) 已有未结束任务时直接返回其 id,不再建第二条;
// 终态(done/failed/cancelled)任务不参与去重。
func (m *Manager) Start(url, file, server string, size int64, destDir string) (string, error) {
	return m.StartWithInstall(url, file, server, size, destDir, nil)
}

// StartWithInstall 与 Start 相同,但额外挂一个「下载成功后怎么落地」的回调
// (见 install.go):基岩版的 zip 要就地解压,Java 核心传 nil 表示原样落地。
func (m *Manager) StartWithInstall(url, file, server string, size int64, destDir string,
	install InstallFunc) (string, error) {
	if file == "" {
		return "", fmt.Errorf("缺少文件名")
	}
	// 下载名只决定目标目录中的一个文件,不能携带目录或回退到父目录。
	// 两种分隔符都收敛,以兼容从 Windows 传来的核心文件名。
	if strings.IndexFunc(file, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("文件名无效")
	}
	file = strings.ReplaceAll(file, "\\", "/")
	if strings.HasSuffix(file, "/") {
		return "", fmt.Errorf("文件名无效")
	}
	file = filepath.Base(file)
	if file == "." || file == ".." || strings.TrimSpace(file) == "" {
		return "", fmt.Errorf("文件名无效")
	}
	if destDir == "" {
		destDir = filepath.Join(m.dataDir, "Downloads")
	}
	dest := filepath.Join(destDir, file)

	if id, ok := m.findInFlight(url, dest); ok {
		config.Debugf("下载幂等命中: %s → 复用进行中的任务 %s(未新建)", url, id)
		return id, nil
	}
	release, err := m.acquireDirectory(server, destDir)
	if err != nil {
		return "", err
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()

	notice := ""
	if st, err := os.Stat(dest); err == nil && !st.IsDir() {
		switch m.sameFilePolicy() {
		case "stop":
			return "", fmt.Errorf("同名文件已存在: %s(设置 → 下载设置 →「遇到同名文件」当前为「停止」;"+
				"要覆盖请改为「覆盖」,或先删除该文件)", dest)
		case "ask":
			notice = "目标目录已有同名文件,已按「询问」策略继续下载并覆盖旧文件" +
				"(Web 版没有弹窗入口,可在 设置 → 下载设置 →「遇到同名文件」里改为「停止」或「覆盖」):" + dest
			config.Debugf("下载同名文件(策略 ask,按覆盖继续): %s", dest)
		default:
			config.Debugf("下载同名文件(策略 overwrite,覆盖): %s", dest)
		}
	}

	m.mu.Lock()
	// 锁内再查一次(findInFlight 在锁外判断过),避免并发提交各建一个任务。
	for _, t := range m.tasks {
		if t.URL == url && taskDest(m, t) == dest && !IsTerminalStatus(t.Status) {
			id := t.ID
			m.mu.Unlock()
			config.Debugf("下载幂等命中(并发提交): %s → 复用进行中的任务 %s", url, id)
			return id, nil
		}
	}
	id := "dl-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	m.nextID++
	t := Task{ID: id, URL: url, File: file, Server: server, Size: size,
		Status: StatusQueued, CreatedAt: time.Now().Unix(), Notice: notice}
	m.tasks[id] = &t
	m.destinations[id] = dest
	if install != nil {
		m.installs[id] = install
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancels[id] = cancel
	m.publishAllLocked(t)
	m.mu.Unlock()

	m.workers.Add(1)
	transferred = true
	go func() {
		defer m.workers.Done()
		defer release()
		m.run(ctx, id, url, file, size, destDir)
	}()
	return id, nil
}

// findInFlight 查是否已有同一 (url, 目标路径) 的未结束任务。
func (m *Manager) findInFlight(url, dest string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tasks {
		if t.URL == url && m.destinations[t.ID] == dest && !IsTerminalStatus(t.Status) {
			return t.ID, true
		}
	}
	return "", false
}

// taskDest 兼容「目标目录记在 destinations 表里」的写法;表里没有时退回 Downloads/。
func taskDest(m *Manager, t *Task) string {
	if d, ok := m.destinations[t.ID]; ok {
		return d
	}
	return filepath.Join(m.dataDir, "Downloads", t.File)
}

func (m *Manager) run(ctx context.Context, id, url, file string, size int64, destDir string) {
	if destDir == "" {
		destDir = filepath.Join(m.dataDir, "Downloads")
	}
	_ = os.MkdirAll(destDir, 0o755)
	dest := filepath.Join(destDir, file)

	// 队列诚实:worker 一启动就离开 queued。
	//
	// 之前只有「分段探测成功」和「拿到响应头」两处置位 downloading,于是上游
	// TCP 建连成功却不回响应头时,任务永远停在 queued —— 界面显示「等待中」,
	// 既没有错误也没有换源回退(根因见 downloadStallTimeout 的注释)。
	// 现在:排队 = 还没轮到 worker;一旦开跑就是 downloading。
	//
	// 例外(用户意图优先):用户在 queued 时按了暂停(Pause 接受 queued),
	// 这次置位必须让位 —— 否则界面从「已暂停」跳回「下载中」,而 worker 挂在闸门上。
	m.markDownloading(id, nil)

	// 下载到临时文件,完成后再改名,避免半成品。
	tmp := dest + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		m.finish(id, StatusFailed, err.Error())
		return
	}
	defer func() {
		_ = out.Close()
		_ = os.Remove(tmp)
	}()

	total := size
	// 分段下载(Download.downloadThreads):先探测服务端是否支持 HTTP Range;
	// 不支持或总大小未知/太小则回退单连接流式下载。
	threads := m.threads()
	if threads > 1 {
		if n, ok := m.probeRange(ctx, url); ok && n >= 2*minSegmentBytes {
			if total <= 0 {
				total = n
			}
			m.markDownloading(id, func(t *Task) { t.Size = total; t.Threads = threads })
			prog := &progress{m: m, id: id, total: total, lastTick: time.Now()}
			config.Debugf("下载 %s 使用 %d 分片(共 %d 字节)", file, threads, n)
			received, err := m.downloadSegmented(ctx, id, url, out, n, threads, prog)
			if err == nil {
				prog.report(received, true)
				m.complete(ctx, id, out, tmp, dest, received, total)
				return
			}
			if ctx.Err() != nil {
				m.finish(id, StatusCancelled, "")
				return
			}
			// 分段失败(服务端不支持/中途出错):回到单连接再试一次。
			config.Debugf("下载 %s 分片失败,回退单连接: %v", file, err)
			if terr := out.Truncate(0); terr != nil {
				m.finish(id, StatusFailed, terr.Error())
				return
			}
			if _, serr := out.Seek(0, io.SeekStart); serr != nil {
				m.finish(id, StatusFailed, serr.Error())
				return
			}
		}
	}

	// 单连接(或分片失败后的兜底)下载,带下载源自动回退:第一次失败后向 source 包要
	// 「同一核心 + 同一游戏版本在其它源上的地址」逐个重试,换源事实写进任务 Notice 与运行日志。
	type attempt struct{ label, url string }
	attempts := []attempt{{label: sourceLabelOf(url), url: url}}
	tried := []string{}
	switched := false
	for i := 0; i < len(attempts); i++ {
		cur := attempts[i]
		if i > 0 {
			// 重试前清空临时文件,避免上一轮的半截内容混进新下载。
			if terr := out.Truncate(0); terr != nil {
				m.finish(id, StatusFailed, terr.Error())
				return
			}
			if _, serr := out.Seek(0, io.SeekStart); serr != nil {
				m.finish(id, StatusFailed, serr.Error())
				return
			}
		}
		received, got, err := m.streamOnce(ctx, id, cur.url, file, out, size)
		if err == nil {
			m.complete(ctx, id, out, tmp, dest, received, got)
			return
		}
		if errors.Is(err, errCancelled) {
			m.finish(id, StatusCancelled, "")
			return
		}
		tried = append(tried, cur.label+" 失败("+err.Error()+")")
		if ctx.Err() != nil {
			m.finish(id, StatusCancelled, "")
			return
		}
		if i == 0 && !switched {
			switched = true
			fromLabel, cands := mirrorFallback(ctx, cur.url, file)
			if fromLabel != "" {
				// 回退解析认得这个地址属于哪个源:用它改写第一次尝试的标签。
				attempts[0].label = fromLabel
				if len(tried) > 0 {
					tried[0] = strings.Replace(tried[0], cur.label+" 失败(", fromLabel+" 失败(", 1)
				}
			} else {
				fromLabel = cur.label
			}
			for _, c := range cands {
				attempts = append(attempts, attempt{label: c.Source, url: c.URL})
			}
			if len(cands) == 0 && fromLabel != "" {
				// 认得出源但无候选:必须写进失败原因,否则看起来只试了一个源。
				tried = append(tried, otherSourceLabel(fromLabel)+" 没有找到同一核心/版本(该源不可达或上游未提供)")
			}
			if len(cands) > 0 {
				notice := switchNotice(fromLabel, cands)
				logSwitch(file, fromLabel, cur.url, cands[0].Source, cands[0].URL)
				newURL := cands[0].URL
				m.set(id, func(t *Task) {
					t.URL = newURL
					t.Notice = joinNotice(t.Notice, notice)
				})
			}
		}
	}
	m.finish(id, StatusFailed, allSourcesFailedMessage(tried))
}

// errCancelled 是用户取消/暂停的哨兵错误:不触发换源重试。
var errCancelled = errors.New("cancelled")

// httpStatusErr 是上游返回非 200 的错误(404/403/5xx 都算可回退的失败)。
type httpStatusErr struct {
	code   int
	status string
}

func (e httpStatusErr) Error() string {
	// resp.Status 形如 "404 Not Found";已带状态码前缀时不重复拼接。
	if e.status != "" && strings.HasPrefix(e.status, strconv.Itoa(e.code)) {
		return "HTTP " + e.status
	}
	if e.status != "" {
		return "HTTP " + strconv.Itoa(e.code) + " " + e.status
	}
	return "HTTP " + strconv.Itoa(e.code)
}

// streamOnce 用单连接把 url 流式写入 out。
// 返回值:received(已写字节)、total(总大小,未知为 0)、err(nil 表示成功读到 EOF)。
func (m *Manager) streamOnce(ctx context.Context, id, url, file string, out *os.File, size int64) (int64, int64, error) {
	// 看门狗只管本次请求:它取消的是 sctx,不是任务的 ctx(任务仍可继续换源重试)。
	sctx, cancelStall := context.WithCancel(ctx)
	defer cancelStall()

	req, err := http.NewRequestWithContext(sctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0")
	client := newDownloadClient(0)
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, 0, errCancelled
		}
		return 0, 0, stalledError(ctx, sctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, httpStatusErr{code: resp.StatusCode, status: strings.TrimSpace(resp.Status)}
	}
	total := size
	if total <= 0 && resp.ContentLength > 0 {
		total = resp.ContentLength
	}

	// 响应头已到:连接确实是活的,这时才把任务置为 downloading。
	// 反过来(在发起请求前就置 downloading)会让「连不上」看起来像在下载;
	// 而 run() 已经先置过一次,所以任务不会停在 queued。
	//
	// 但**用户意图优先**:用户在响应头到达之前按了暂停时,状态必须留在 paused
	// (闸门已关上),否则界面又显示「下载中」而实际一个字节都不会来。
	// 大小/分片数照常补齐(它们是元数据,不是状态)。
	m.markDownloading(id, func(t *Task) { t.Size = total; t.Threads = 1 })

	stall := newStallTimer(downloadStallTimeout, cancelStall, func() bool { return m.isPaused(id) })
	defer stall.stop()

	buf := make([]byte, 128*1024)
	var received int64
	lastTick := time.Now()
	lastRecv := int64(0)
	for {
		if ctx.Err() != nil {
			return received, total, errCancelled
		}
		// 暂停:挂在闸门上等待「继续」(取消则退出)。挂闸门期间停表 ——
		// 用户主动暂停不是上游卡住。
		stall.pause()
		gated := m.waitGate(ctx, id)
		stall.resume()
		if !gated {
			return received, total, errCancelled
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return received, total, werr
			}
			received += int64(n)
			stall.tick()
			now := time.Now()
			if now.Sub(lastTick) >= time.Second {
				speed := received - lastRecv
				recv := received
				m.set(id, func(t *Task) { t.Received = recv; t.Speed = speed })
				lastTick = now
				lastRecv = recv
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return received, total, stalledError(ctx, sctx, rerr)
		}
	}
	return received, total, nil
}

// complete 收尾一次成功的下载:关文件、改名、跑安装回调、写实际大小、进 done 终态。
// 进终态必须走 finish():它置 Status/FinishedAt、释放闸门与取消句柄,
// 并把这一条写进下载记录(download_records.json)。
// 记录的 Size/Received 以实际落盘字节数为准;下载为空(0 字节)时保留请求里带的 size。
//
// 改名之后、done 之前是**安装步骤**(见 install.go):基岩版的 zip 在这里解压成
// ./bedrock_server。安装失败进 failed 而不是 done —— 否则界面会显示「已完成」,
// 而服务器目录里根本没有能启动的东西。
func (m *Manager) complete(ctx context.Context, id string, out *os.File, tmp, dest string, received, total int64) {
	if err := out.Close(); err != nil {
		m.finish(id, StatusFailed, err.Error())
		return
	}
	if err := os.Rename(tmp, dest); err != nil {
		m.finish(id, StatusFailed, err.Error())
		return
	}
	if err := m.runInstall(ctx, id, dest, filepath.Dir(dest)); err != nil {
		if errors.Is(err, errCancelled) {
			m.finish(id, StatusCancelled, "")
			return
		}
		m.finish(id, StatusFailed, installFailureMessage(err))
		return
	}
	m.set(id, func(t *Task) {
		if received > 0 {
			t.Received = received
			t.Size = received
		} else if total > 0 {
			t.Received = total
		}
	})
	m.finish(id, StatusDone, "")
}

// progress 是分段下载的进度/速度上报器(每秒最多上报一次)。
type progress struct {
	m        *Manager
	id       string
	total    int64
	mu       sync.Mutex
	received int64
	lastTick time.Time
	lastRecv int64
}

func (p *progress) add(n int) {
	p.mu.Lock()
	p.received += int64(n)
	now := time.Now()
	if now.Sub(p.lastTick) < time.Second {
		p.mu.Unlock()
		return
	}
	recv := p.received
	speed := recv - p.lastRecv
	p.lastTick, p.lastRecv = now, recv
	p.mu.Unlock()
	p.m.set(p.id, func(t *Task) { t.Received = recv; t.Speed = speed })
}

func (p *progress) report(received int64, force bool) {
	p.mu.Lock()
	if !force && received-p.lastRecv == 0 {
		p.mu.Unlock()
		return
	}
	p.lastRecv = received
	p.mu.Unlock()
	p.m.set(p.id, func(t *Task) { t.Received = received; t.Speed = 0 })
}

// probeRange 探测服务端是否支持分段下载:GET + `Range: bytes=0-0`,
// 只有返回 206 且 Content-Range 里带总长度才算支持。
func (m *Manager) probeRange(ctx context.Context, url string) (int64, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0")
	req.Header.Set("Range", "bytes=0-0")
	client := newDownloadClient(downloadResponseHeaderTimeout + 5*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		config.Debugf("分段探测失败(%s),改用单连接: %v", url, err)
		return 0, false
	}
	// 只看响应头、不读正文:探测必须瞬时完成,阻塞型源发完响应头就不发正文。
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		config.Debugf("服务端不支持分段下载(HTTP %d): %s", resp.StatusCode, url)
		return 0, false
	}
	cr := resp.Header.Get("Content-Range")
	i := strings.LastIndex(cr, "/")
	if i < 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// downloadSegmented 并发分段下载到 out(按偏移 WriteAt),任意分段失败即整体失败。
func (m *Manager) downloadSegmented(ctx context.Context, id, url string, out *os.File,
	total int64, threads int, prog *progress) (int64, error) {
	seg := (total + int64(threads) - 1) / int64(threads)
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	client := newDownloadClient(0)
	var wg sync.WaitGroup
	errCh := make(chan error, threads)
	for i := 0; i < threads; i++ {
		start := int64(i) * seg
		if start >= total {
			break
		}
		end := start + seg - 1
		if end >= total {
			end = total - 1
		}
		wg.Add(1)
		go func(start, end int64) {
			defer wg.Done()
			if err := m.downloadSegment(sctx, id, client, url, out, start, end, prog); err != nil {
				select {
				case errCh <- err:
				default:
				}
				cancel()
			}
		}(start, end)
	}
	wg.Wait()
	select {
	case err := <-errCh:
		return 0, err
	default:
	}
	return total, nil
}

// downloadSegment 下载 [start, end] 这一段并写到文件对应偏移。
// 参数 ctx 是 downloadSegmented 的**整批** context(任一段失败即取消全部)。
func (m *Manager) downloadSegment(batchCtx context.Context, id string, client *http.Client, url string,
	out *os.File, start, end int64, prog *progress) error {
	// 本段自己的 context:看门狗取消它,只影响这一段;整批的取消由 batchCtx 传递。
	ctx, cancelSeg := context.WithCancel(batchCtx)
	defer cancelSeg()
	stall := newStallTimer(downloadStallTimeout, cancelSeg, func() bool { return m.isPaused(id) })
	defer stall.stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := client.Do(req)
	if err != nil {
		return stalledError(batchCtx, ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("分段请求被拒(HTTP %d)", resp.StatusCode)
	}
	buf := make([]byte, 128*1024)
	off := start
	for {
		if batchCtx.Err() != nil {
			return batchCtx.Err()
		}
		// 暂停:与单连接路径一致,挂在闸门上等「继续」。
		stall.pause()
		gated := m.waitGate(batchCtx, id)
		stall.resume()
		if !gated {
			return batchCtx.Err()
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.WriteAt(buf[:n], off); werr != nil {
				return werr
			}
			off += int64(n)
			stall.tick()
			prog.add(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return stalledError(batchCtx, ctx, rerr)
		}
	}
	if off != end+1 {
		return fmt.Errorf("分段不完整(%d/%d 字节)", off-start, end-start+1)
	}
	return nil
}

func (m *Manager) set(id string, fn func(*Task)) {
	m.mu.Lock()
	if t, ok := m.tasks[id]; ok {
		fn(t)
		m.publishLocked(*t)
	}
	m.mu.Unlock()
}

// canEnterDownloading 报告「此刻把任务置为 downloading 是否正确」。
//
// 状态机(见 status.go)里允许进入 downloading 的来源只有两个:
// queued(run() 刚开跑 / worker 还没轮到)与 downloading(重复置位)。
// **用户意图态与终态一律不许被内部推进覆盖**:
//   - paused:用户抢在上游响应头到达之前按了暂停,闸门(m.gates)已经关上。这时再置
//     downloading,界面就显示「下载中」,而 worker 其实挂在闸门上 —— 一个字节都不会来;
//   - cancelled:任务已被取消(终态),迟到的响应头不许把它复活。
//
// 这里刻意用白名单而不是黑名单:将来新增状态时默认「不许被覆盖」,
// 而不是悄悄允许内部推进改写它。
func canEnterDownloading(cur TaskStatus) bool {
	return cur == StatusQueued || cur == StatusDownloading
}

// markDownloading 是「内部推进把任务置为 downloading」的唯一入口:
// 只在当前状态仍允许进入 downloading 时改状态,同时更新本次请求附带的大小/分片数
// (元数据与状态在同一次 set 里写入,所以握手帧一旦发出就带着完整信息)。
// fn 只许填 Size/Threads 等元数据,不许改 Status。
func (m *Manager) markDownloading(id string, fn func(*Task)) {
	m.set(id, func(t *Task) {
		if fn != nil {
			fn(t)
		}
		if canEnterDownloading(t.Status) {
			t.Status = StatusDownloading
		}
	})
}

func (m *Manager) publishLocked(t Task) {
	if chans, ok := m.subs[t.ID]; ok {
		for ch := range chans {
			select {
			case ch <- t:
			default:
			}
		}
	}
	m.publishAllLocked(t)
}

func (m *Manager) finish(id string, status TaskStatus, errMsg string) {
	m.mu.Lock()
	if t, ok := m.tasks[id]; ok {
		t.Status = status
		t.Error = errMsg
		t.FinishedAt = time.Now().Unix()
		m.publishLocked(*t)
		m.records = append([]Record{{
			File: t.File, URL: t.URL, Size: t.Size, Received: t.Received,
			Status: status, Error: errMsg, FinishedAt: time.Now().Unix(),
		}}, m.records...)
		if len(m.records) > maxRecords {
			m.records = m.records[:maxRecords]
		}
		m.saveRecordsLocked()
	}
	if g, ok := m.gates[id]; ok {
		close(g)
		delete(m.gates, id)
	}
	if c, ok := m.cancels[id]; ok {
		delete(m.cancels, id)
		_ = c
	}
	delete(m.installs, id)
	m.mu.Unlock()
}

// Cancel 取消下载。
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	c, ok := m.cancels[id]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("任务不存在或已结束: %s", id)
	}
	c()
	return nil
}

// Remove 从任务列表移除(运行中的先取消)。任务中心的「清除记录」用。
func (m *Manager) Remove(id string) error {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("任务不存在: %s", id)
	}
	if c, ok := m.cancels[id]; ok {
		c()
		delete(m.cancels, id)
	}
	if g, ok := m.gates[id]; ok {
		close(g)
		delete(m.gates, id)
	}
	// 未进入终态就移除时补一条「已取消」记录(此后 finish() 找不到任务,不会再写)。
	if !IsTerminalStatus(t.Status) {
		m.records = append([]Record{{
			File: t.File, URL: t.URL, Size: t.Size, Received: t.Received,
			Status: StatusCancelled, FinishedAt: time.Now().Unix(),
		}}, m.records...)
		if len(m.records) > maxRecords {
			m.records = m.records[:maxRecords]
		}
		m.saveRecordsLocked()
	}
	delete(m.tasks, id)
	delete(m.installs, id)
	// 关掉这个任务的订阅通道:任务已删除,等它的调用方(Wait,如 ccgsl.download_core /
	// ccgsl.install_java / ccgsl.install_core)必须立刻拿到结果,而不是等到超时。
	if ss, ok := m.subs[id]; ok {
		for ch := range ss {
			close(ch)
		}
		delete(m.subs, id)
	}
	m.mu.Unlock()
	return nil
}

// Subscribe 订阅任务进度(SSE 用)。
func (m *Manager) Subscribe(ctx context.Context, id string) (<-chan Task, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[id]; !ok {
		return nil, false
	}
	ch := make(chan Task, 32)
	if m.subs[id] == nil {
		m.subs[id] = map[chan Task]struct{}{}
	}
	m.subs[id][ch] = struct{}{}
	go func() {
		<-ctx.Done()
		m.mu.Lock()
		if ss, ok := m.subs[id]; ok {
			delete(ss, ch)
			if len(ss) == 0 {
				delete(m.subs, id)
			}
		}
		m.mu.Unlock()
	}()
	return ch, true
}

// SubscribeAll 订阅全部下载任务的更新(GET /api/downloads/events 用),并返回当前任务快照
// (连上先发一份,前端不必再拉一次 /api/downloads)。
func (m *Manager) SubscribeAll(ctx context.Context) (<-chan Task, []Task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan Task, 64)
	m.allSubs[ch] = struct{}{}
	snap := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		snap = append(snap, *t)
	}
	go func() {
		<-ctx.Done()
		m.mu.Lock()
		delete(m.allSubs, ch)
		m.mu.Unlock()
	}()
	return ch, snap
}

// Wait 阻塞等待任务进入终态(done/failed/cancelled),带超时。
func (m *Manager) Wait(ctx context.Context, id string, timeout time.Duration) (Task, error) {
	ch, ok := m.Subscribe(ctx, id)
	if !ok {
		return Task{}, fmt.Errorf("任务不存在: %s", id)
	}
	if t, ok := m.Get(id); ok && IsTerminalStatus(t.Status) {
		return t, nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return Task{}, ctx.Err()
		case <-timer.C:
			return Task{}, fmt.Errorf("下载超时")
		case t, open := <-ch:
			if !open {
				last, ok := m.Get(id)
				if !ok {
					// 任务被移除:必须给可读原因,否则调用方只会拿到空结果。
					return Task{}, fmt.Errorf("下载任务已被取消")
				}
				return last, nil
			}
			if IsTerminalStatus(t.Status) {
				return t, nil
			}
		}
	}
}
