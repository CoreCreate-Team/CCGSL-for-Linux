package server

// 本文件实现「崩溃后自动重启」(等价 Windows 版 CCGSLServerProcess.cpp 的
// `!rs.expectExit && code != 0 && boolValue("Server","restartServerWhenCrashed")`)。
//
// 桌面端语义是「重启次数无上限,固定 sleep 3 秒后直接 startServer」;Linux 版在此之上
// 加了防崩溃循环的退避与放弃:5s / 10s / 20s / 40s / 60s(上限 60s),连续 5 次仍然
// 异常退出就放弃,并把原因写进运行状态(runtime.reason)与控制台缓冲;进程稳定运行达到
// autoRestartStableUptime 后重新计数。

import (
	"fmt"
	"log"
	"time"
)

const (
	// autoRestartBaseDelay 第一次重启前的等待(桌面端固定 3 秒,这里从 5 秒起步做指数退避)。
	autoRestartBaseDelay = 5 * time.Second
	// autoRestartMaxDelay 退避上限(60s)。
	autoRestartMaxDelay = 60 * time.Second
	// autoRestartMaxTries 连续自动重启次数上限。
	autoRestartMaxTries = 5
	// autoRestartStableUptime 运行满这么久后崩溃,连续计数清零(视为新故障)。
	autoRestartStableUptime = 10 * time.Minute
)

// restartBaseDelay/restartDelayCap/restartTries 允许测试缩短退避(生产用默认值)。
func (m *Manager) restartBaseDelay() time.Duration {
	if m.restartBase <= 0 {
		return autoRestartBaseDelay
	}
	return m.restartBase
}

func (m *Manager) restartDelayCap() time.Duration {
	if m.restartDelayMax <= 0 {
		return autoRestartMaxDelay
	}
	return m.restartDelayMax
}

func (m *Manager) restartMaxTries() int {
	if m.restartTries <= 0 {
		return autoRestartMaxTries
	}
	return m.restartTries
}

// autoRestartEnabledLocked 判断某台服务器是否配置了「崩溃后自动重启」。
//
// 两个来源取或:服务器记录里的每服开关(restart_when_crashed)与设置页的全局开关
// (Server.restartServerWhenCrashed)。调用方须持有 m.mu。
func (m *Manager) autoRestartEnabledLocked(p *proc) bool {
	if p.rec.AutoRestart {
		return true
	}
	return m.cfg != nil && m.cfg.Bool("Server", "restartServerWhenCrashed", false)
}

// autoRestartBackoff 第 attempt 次重启前的等待:base * 2^(attempt-1),上限 cap。
func (m *Manager) autoRestartBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := m.restartBaseDelay()
	for i := 1; i < attempt; i++ {
		if d >= m.restartDelayCap() {
			break
		}
		d *= 2
	}
	if cap := m.restartDelayCap(); d > cap {
		d = cap
	}
	return d
}

// planAutoRestartLocked 在进程异常退出后决定是否排队重启。
//
// 返回 exitAt(本次退出的时间戳,用于识别「排队期间状态又变了」)、退避时长与第几次尝试;
// 不重启时 exitAt 为零值。额外的说明会追加到 p.reason(前端「服务器设置/概览」直接展示)。
// 调用方须持有 m.mu。
func (m *Manager) planAutoRestartLocked(p *proc, uptime time.Duration) (time.Time, time.Duration, int) {
	if m.closed || !m.autoRestartEnabledLocked(p) {
		return time.Time{}, 0, 0
	}
	if p.restartCount >= m.restartMaxTries() {
		note := fmt.Sprintf(";已连续自动重启 %d 次仍异常退出,已放弃自动重启"+
			"(手动启动,或关闭再打开「崩溃后自动重启」后可重新计数)", p.restartCount)
		p.reason += note
		p.restartNote = note
		return time.Time{}, 0, 0
	}
	if uptime >= autoRestartStableUptime && p.restartCount > 0 {
		p.restartCount = 0
	}
	p.restartCount++
	delay := m.autoRestartBackoff(p.restartCount)
	note := fmt.Sprintf(";将在 %s 后自动重启(第 %d/%d 次)", delay, p.restartCount, m.restartMaxTries())
	p.reason += note
	p.restartNote = note
	p.restartPending = true
	return p.exitedAt, delay, p.restartCount
}

// autoRestartAfter 等待退避时长后把服务器重新拉起(独立 goroutine,不持有任何锁)。
func (m *Manager) autoRestartAfter(name string, p *proc, exitAt time.Time, delay time.Duration, attempt int) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if done := m.done; done != nil {
		select {
		case <-timer.C:
		case <-done:
			return // 程序正在退出:不要再拉起
		}
	} else {
		<-timer.C
	}

	m.mu.Lock()
	cur, ok := m.servers[name]
	// 排队期间状态已变(被手动启动/被「停止」/被删除/又崩了一次) → 放弃本次重启。
	if !ok || cur != p || m.closed || cur.rec.Running || cur.stopping || !cur.exitedAt.Equal(exitAt) {
		if ok && cur == p {
			cur.restartPending = false
		}
		m.mu.Unlock()
		return
	}
	cur.restartPending = false
	m.mu.Unlock()

	log.Printf("[CCGSL] 服务器 %s 异常退出,正在自动重启(第 %d/%d 次)", name, attempt, m.restartMaxTries())
	note := []byte(fmt.Sprintf("\n[CCGSL | 提示]: 正在自动重启(第 %d/%d 次)…\n", attempt, m.restartMaxTries()))
	_, _ = p.out.Write(note)
	m.broadcast(name, p, note)

	if err := m.start(name, true); err != nil {
		log.Printf("[CCGSL] 服务器 %s 自动重启失败(第 %d/%d 次): %v", name, attempt, m.restartMaxTries(), err)
		m.mu.Lock()
		if cur, ok := m.servers[name]; ok && cur == p {
			cur.state = "failed"
			cur.reason = fmt.Sprintf("自动重启失败(第 %d/%d 次): %v", attempt, m.restartMaxTries(), err)
			cur.restartNote = ""
		}
		m.mu.Unlock()
		msg := []byte("\n[CCGSL | 错误]: 自动重启失败: " + err.Error() + "\n")
		_, _ = p.out.Write(msg)
		m.broadcast(name, p, msg)
	}
}

// cancelAutoRestartLocked 取消排队中的自动重启(用户点「停止」时调用)。
// 调用方须持有 m.mu。
func (m *Manager) cancelAutoRestartLocked(p *proc) {
	if !p.restartPending {
		return
	}
	p.restartPending = false
	if p.restartNote != "" {
		p.reason = p.reason[:len(p.reason)-len(p.restartNote)]
		p.restartNote = ""
	}
	p.reason += ";已取消自动重启(用户主动停止)"
}

// autoRestartStateLocked 供运行状态查询:是否正在等待重启、已连续重启次数。
// 调用方须持有 m.mu。
func (p *proc) autoRestartStateLocked() (pending bool, count int) {
	return p.restartPending, p.restartCount
}
