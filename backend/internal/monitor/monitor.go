// Package monitor 实现系统与服务器进程资源监控(等价 Windows 版
// CCGSLResourceMonitor):1s 采样内存(RSS)/CPU(差值)/网络(/proc 差值)。
// 纯 /proc 读取,零外部依赖。
package monitor

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProcessStats 单个服务器进程的资源采样。
type ProcessStats struct {
	Name       string  `json:"name"`
	PID        int     `json:"pid"`
	MemMB      float64 `json:"mem_mb"`
	MemPercent float64 `json:"mem_percent"`
	CPUPercent float64 `json:"cpu_percent"`
}

// SystemStats 整机资源采样。
type SystemStats struct {
	CPUPercents []float64 `json:"cpu_percents"`
	MemTotalMB  float64   `json:"mem_total_mb"`
	MemUsedMB   float64   `json:"mem_used_mb"`
	MemPercent  float64   `json:"mem_percent"`
	NetDownBps  float64   `json:"net_down_bps"`
	NetUpBps    float64   `json:"net_up_bps"`
	LoadAvg     []float64 `json:"load_avg"`
	UptimeSec   int64     `json:"uptime_sec"`
	Hostname    string    `json:"hostname"`
}

// Snapshot 一次完整采样。
type Snapshot struct {
	System    SystemStats    `json:"system"`
	Processes []ProcessStats `json:"processes"`
	At        int64          `json:"at"`
}

// HistoryPoint 一次历史采样(整机)。
type HistoryPoint struct {
	T      int64   `json:"t"`
	CPU    float64 `json:"cpu"`
	MemPct float64 `json:"mem_pct"`
	MemMB  float64 `json:"mem_mb"`
	Down   float64 `json:"down"`
	Up     float64 `json:"up"`
}

// ProcPoint 一次历史采样(单服务器进程)。
type ProcPoint struct {
	T      int64   `json:"t"`
	CPU    float64 `json:"cpu"`
	MemMB  float64 `json:"mem_mb"`
	MemPct float64 `json:"mem_pct"`
}

type Manager struct {
	mu       sync.Mutex
	procs    map[string]int // server name -> pid
	snapshot Snapshot
	// 历史环形缓冲:整机 600 点(约 10 分钟 @1s),进程按服务器分别保留。
	sysHist  []HistoryPoint
	procHist map[string][]ProcPoint

	prevNetIn   float64
	prevNetOut  float64
	prevNetTick time.Time
	netBaseline bool

	prevCPU     map[string][2]float64 // core -> {total, idle}
	prevCPUTick time.Time
	cpuBaseline bool

	prevProcCPU  map[int]float64
	prevProcTick float64
	procBaseline bool
}

// historyCap 历史采样上限(1s 采样 → 10 分钟)。
const historyCap = 600

func New() *Manager {
	m := &Manager{
		procs:       map[string]int{},
		prevProcCPU: map[int]float64{},
		prevCPU:     map[string][2]float64{},
		procHist:    map[string][]ProcPoint{},
	}
	m.snapshot.System.CPUPercents = []float64{0}
	m.snapshot.System.LoadAvg = []float64{0, 0, 0}
	host, _ := os.Hostname()
	m.snapshot.System.Hostname = host
	go m.loop()
	return m
}

// History 返回最近 seconds 秒的历史(整机与各服务器进程)。
func (m *Manager) History(seconds int) ([]HistoryPoint, map[string][]ProcPoint) {
	if seconds <= 0 || seconds > historyCap {
		seconds = historyCap
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cut := time.Now().Unix() - int64(seconds)
	sys := []HistoryPoint{}
	for _, p := range m.sysHist {
		if p.T >= cut {
			sys = append(sys, p)
		}
	}
	procs := map[string][]ProcPoint{}
	for name, list := range m.procHist {
		out := []ProcPoint{}
		for _, p := range list {
			if p.T >= cut {
				out = append(out, p)
			}
		}
		procs[name] = out
	}
	return sys, procs
}

// Attach 绑定服务器名与 PID(启动时调用)。
func (m *Manager) Attach(name string, pid int) {
	m.mu.Lock()
	m.procs[name] = pid
	m.mu.Unlock()
}

// Detach 解除绑定(进程退出)。
func (m *Manager) Detach(name string) {
	m.mu.Lock()
	delete(m.procs, name)
	m.mu.Unlock()
}

// Get 返回最近一次采样(不阻塞)。
func (m *Manager) Get() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshot
}

func (m *Manager) loop() {
	tick := time.NewTicker(1 * time.Second)
	defer tick.Stop()
	for range tick.C {
		m.sample()
	}
}

func (m *Manager) sample() {
	now := time.Now()
	s := Snapshot{At: now.Unix(), System: SystemStats{
		CPUPercents: []float64{0}, LoadAvg: []float64{0, 0, 0},
	}, Processes: []ProcessStats{}}
	host, _ := os.Hostname()
	s.System.Hostname = host

	// 内存
	memTotal, memAvail := readMeminfo()
	s.System.MemTotalMB = float64(memTotal) / 1024
	used := memTotal - memAvail
	s.System.MemUsedMB = float64(used) / 1024
	if memTotal > 0 {
		s.System.MemPercent = float64(used) / float64(memTotal) * 100
	}
	// 负载
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		f := strings.Fields(string(b))
		if len(f) >= 3 {
			v := make([]float64, 0, 3)
			for i := 0; i < 3; i++ {
				if n, err := strconv.ParseFloat(f[i], 64); err == nil {
					v = append(v, n)
				}
			}
			if len(v) == 3 {
				s.System.LoadAvg = v
			}
		}
	}
	// 运行时间
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if n, err := strconv.ParseFloat(f[0], 64); err == nil {
				s.System.UptimeSec = int64(n)
			}
		}
	}
	// 系统 CPU(每核百分比,基于逐秒差值)
	s.System.CPUPercents = m.sampleCPU(now)

	// 网络速率
	inB, outB := readNetBytes()
	if m.netBaseline {
		dt := now.Sub(m.prevNetTick).Seconds()
		if dt > 0 {
			s.System.NetDownBps = (inB - m.prevNetIn) / dt
			s.System.NetUpBps = (outB - m.prevNetOut) / dt
		}
	}
	m.prevNetIn, m.prevNetOut, m.prevNetTick, m.netBaseline = inB, outB, now, true

	// 服务器进程
	m.mu.Lock()
	names := make([]string, 0, len(m.procs))
	pids := make(map[string]int, len(m.procs))
	for n, p := range m.procs {
		names = append(names, n)
		pids[n] = p
	}
	m.mu.Unlock()
	nowJiffies := totalJiffies()
	for _, n := range names {
		pid := pids[n]
		st := readProcStat(pid)
		if st == nil {
			continue
		}
		ps := ProcessStats{Name: n, PID: pid, MemMB: st.rssMb}
		if memTotal > 0 {
			ps.MemPercent = st.rssMb / (float64(memTotal) / 1024) * 100
		}
		if m.procBaseline {
			if prev, ok := m.prevProcCPU[pid]; ok {
				dt := nowJiffies.total - m.prevProcTick
				if dt > 0 {
					ps.CPUPercent = (st.jiffies - prev) / dt * 100
				}
			}
		}
		m.prevProcCPU[pid] = st.jiffies
		s.Processes = append(s.Processes, ps)
	}
	m.prevProcTick = nowJiffies.total
	m.procBaseline = true

	m.mu.Lock()
	m.snapshot = s
	// 历史采样:整机 CPU 取各核平均。
	avgCPU := 0.0
	if len(s.System.CPUPercents) > 0 {
		sum := 0.0
		for _, v := range s.System.CPUPercents {
			sum += v
		}
		avgCPU = sum / float64(len(s.System.CPUPercents))
	}
	m.sysHist = append(m.sysHist, HistoryPoint{
		T: now.Unix(), CPU: avgCPU, MemPct: s.System.MemPercent,
		MemMB: s.System.MemUsedMB, Down: s.System.NetDownBps, Up: s.System.NetUpBps,
	})
	if len(m.sysHist) > historyCap {
		m.sysHist = m.sysHist[len(m.sysHist)-historyCap:]
	}
	alive := map[string]bool{}
	for _, ps := range s.Processes {
		alive[ps.Name] = true
		list := append(m.procHist[ps.Name], ProcPoint{
			T: now.Unix(), CPU: ps.CPUPercent, MemMB: ps.MemMB, MemPct: ps.MemPercent,
		})
		if len(list) > historyCap {
			list = list[len(list)-historyCap:]
		}
		m.procHist[ps.Name] = list
	}
	// 已停止服务器的历史保留(便于查看刚结束的曲线),仅清理超过上限的。
	m.mu.Unlock()
	_ = alive
}

func readMeminfo() (totalKB, availKB uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			totalKB = v
		case "MemAvailable:":
			availKB = v
		}
		if totalKB > 0 && availKB > 0 {
			return
		}
	}
	return
}

// procStatCPUFields 解析 /proc/stat 的一行,返回 CPU 行名(如 "cpu"/"cpu0")与
// 该行的 (total, idle) 累计值;jiffies 不足 5 段的 cpu 行按无效处理。
//
// /proc/stat 的第一行是**聚合**行 `cpu`(整机汇总),后面才是 `cpu0…cpuN` 每核行;
// 这里只认 f[0] != "cpu" 的行,保证「项数 = 核数」。
func procStatCPUFields(line string) (name string, total float64, idle float64, ok bool) {
	f := strings.Fields(line)
	if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") || f[0] == "cpu" {
		return "", 0, 0, false
	}
	for i := 1; i < len(f); i++ {
		v, _ := strconv.ParseFloat(f[i], 64)
		total += v
		if i == 4 { // idle
			idle = v
		}
	}
	return f[0], total, idle, true
}

// readCPUPercent 返回每核 CPU 的累计总量(第一次调用返回上一秒基线,可能为 0)。
// 跳过 /proc/stat 的聚合 `cpu` 行,保证项数 = 核数。
func readCPUPercent(now time.Time) []float64 {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return []float64{0}
	}
	lines := strings.Split(string(b), "\n")
	var per []float64
	for _, line := range lines {
		_, total, _, ok := procStatCPUFields(line)
		if !ok {
			continue
		}
		per = append(per, total)
	}
	// 每核聚合:这里返回简单的每核忙碌百分比需要基线,由调用方每 tick 维护。
	return per
}

// sampleCPU 基于差值计算每核 CPU 百分比(与 Windows 版 GetSystemTimes 差值法一致)。
// 跳过 /proc/stat 的聚合 `cpu` 行,项数 = 核数。
func (m *Manager) sampleCPU(now time.Time) []float64 {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return []float64{0}
	}
	cur := map[string][2]float64{}
	var order []string
	for _, line := range strings.Split(string(b), "\n") {
		core, total, idle, ok := procStatCPUFields(line)
		if !ok {
			continue
		}
		cur[core] = [2]float64{total, idle}
		order = append(order, core)
	}
	var out []float64
	if m.cpuBaseline {
		dt := now.Sub(m.prevCPUTick).Seconds()
		if dt > 0 {
			for _, core := range order {
				c := cur[core]
				if p, ok := m.prevCPU[core]; ok {
					dTotal := c[0] - p[0]
					if dTotal > 0 {
						out = append(out, (dTotal-(c[1]-p[1]))/dTotal*100)
					} else {
						out = append(out, 0)
					}
				} else {
					out = append(out, 0)
				}
			}
		}
	}
	if len(out) == 0 {
		out = make([]float64, len(order))
	}
	m.prevCPU = cur
	m.prevCPUTick = now
	m.cpuBaseline = true
	return out
}

type procStat struct {
	jiffies float64
	rssMb   float64
}

func readProcStat(pid int) *procStat {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil
	}
	s := string(b)
	// comm 可能含空格:找最后一个 ')'。
	idx := strings.LastIndex(s, ")")
	if idx < 0 {
		return nil
	}
	f := strings.Fields(s[idx+2:])
	// f: state(0) ppid(1) ... utime(11) stime(12) ... rss(21)
	if len(f) < 22 {
		return nil
	}
	utime, _ := strconv.ParseFloat(f[11], 64)
	stime, _ := strconv.ParseFloat(f[12], 64)
	rssPages, _ := strconv.ParseFloat(f[21], 64)
	return &procStat{jiffies: utime + stime, rssMb: rssPages * float64(os.Getpagesize()) / 1024 / 1024}
}

type cpuJiffies struct {
	total float64
}

func totalJiffies() cpuJiffies {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuJiffies{}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)
		var total float64
		for i := 1; i < len(f); i++ {
			v, _ := strconv.ParseFloat(f[i], 64)
			total += v
		}
		return cpuJiffies{total: total}
	}
	return cpuJiffies{}
}

func readNetBytes() (inB, outB float64) {
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		iface := strings.TrimSpace(line[:idx])
		if iface == "lo" {
			continue
		}
		f := strings.Fields(line[idx+1:])
		if len(f) < 9 {
			continue
		}
		rx, _ := strconv.ParseFloat(f[0], 64)
		tx, _ := strconv.ParseFloat(f[8], 64)
		inB += rx
		outB += tx
	}
	return
}
