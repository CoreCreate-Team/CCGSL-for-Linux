// 本文件实现 steam 型服务器的「启动前自愈」:按当前游戏定义与实际部署目录重新解析
// 启动程序/参数,修掉旧记录(stale core_file_name / shell 片段参数),并在需要时落盘:
//
//	幸福工厂: Engine/Binaries/Linux/UnrealServer-Linux-Shipping(不存在)
//	          → FactoryServer.sh(官方脚本,实际存在)
//	ARK:SA:   core_file_name="rmv()" + 104 段 shell 参数(旧解析缺陷)
//
// 判定原则见 internal/steam/launch.go:只在现记录确实起不来时才改,用户自己填的可用
// 程序一律不动;解析不到时给出「需要重新部署」的明确文案。
package server

import (
	"fmt"
	"log"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

// SteamHealResult 描述一次自愈前后状态(供 API 与日志/报告展示)。
type SteamHealResult struct {
	Name     string           `json:"name"`
	AppID    string           `json:"appid"`
	GameName string           `json:"game_name,omitempty"`
	Changed  bool             `json:"changed"`
	Before   SteamLaunchBrief `json:"before"`
	After    SteamLaunchBrief `json:"after"`
	// NeedsXvfb 表示该游戏需要 xvfb-run(无头 X),启动依赖自检会一并检查。
	NeedsXvfb    bool     `json:"needs_xvfb,omitempty"`
	Notes        []string `json:"notes"`
	MissingDeps  []string `json:"missing_deps,omitempty"`
	DepsHint     string   `json:"deps_hint,omitempty"`
	NeedRedeploy bool     `json:"need_redeploy,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

// SteamLaunchBrief 是启动程序/参数的简要快照。
type SteamLaunchBrief struct {
	Program      string   `json:"program"`
	Args         []string `json:"args"`
	StopCommands []string `json:"stop_commands,omitempty"`
}

// SteamLaunchPlan 只读地给出「按当前游戏定义解析这台 steam 服务器」的结果,
// 不修改任何记录(供诊断接口使用)。
func (m *Manager) SteamLaunchPlan(name string) (steam.LaunchPlan, error) {
	rec, ok := m.Get(name)
	if !ok {
		return steam.LaunchPlan{}, fmt.Errorf("服务器不存在: %s", name)
	}
	if !strings.EqualFold(rec.Type, "steam") {
		return steam.LaunchPlan{}, fmt.Errorf("服务器 %s 不是 Steam 类型(type=%s),无需解析启动程序", name, rec.Type)
	}
	dir := m.Dir(name)
	if strings.TrimSpace(rec.ExternalDir) != "" {
		dir = rec.ExternalDir
	}
	return steam.ResolveLaunch(dir, rec.Version, rec.CoreFile, rec.Args, rec.StopCommands), nil
}

// HealSteamServer 按当前游戏定义与部署目录修正一台 steam 服务器的启动程序/参数。
//
// 需要修改时更新记录并落盘(CCGSL_ServerList.json + 每服留档),可读说明写进控制台
// 环形缓冲;解析不到可执行产物时返回 need_redeploy=true 与可读 error,由调用方透传给用户。
func (m *Manager) HealSteamServer(name string) (SteamHealResult, error) {
	res := SteamHealResult{Name: name, Notes: []string{}}
	// 记录字段受 m.mu 保护:判定与展示只用锁内取的快照;需要改记录时再回锁内写。
	// 目录按记录算(recDir),**不能**叫 m.Dir —— 它自己会加锁,持锁调用就是死锁。
	m.mu.Lock()
	p, ok := m.servers[name]
	var recSnap Record
	if ok {
		recSnap = p.rec
	}
	m.mu.Unlock()
	if !ok {
		return res, fmt.Errorf("服务器不存在: %s", name)
	}
	if !strings.EqualFold(recSnap.Type, "steam") {
		return res, fmt.Errorf("服务器 %s 不是 Steam 类型(type=%s),无需修正启动程序", name, recSnap.Type)
	}
	dir := m.recDir(recSnap)
	if strings.TrimSpace(recSnap.ExternalDir) != "" {
		dir = recSnap.ExternalDir
	}
	before := SteamLaunchBrief{Program: recSnap.CoreFile, Args: append([]string(nil), recSnap.Args...),
		StopCommands: append([]string(nil), recSnap.StopCommands...)}

	plan := steam.ResolveLaunch(dir, recSnap.Version, recSnap.CoreFile, recSnap.Args, recSnap.StopCommands)

	res.AppID = plan.AppID
	res.GameName = plan.GameName
	res.Before = before
	res.After = SteamLaunchBrief{Program: plan.Program, Args: append([]string(nil), plan.Args...),
		StopCommands: append([]string(nil), plan.StopCommands...)}
	res.Notes = plan.Notes
	res.MissingDeps = plan.MissingDeps
	res.DepsHint = plan.DepsHint
	res.NeedsXvfb = plan.NeedsXvfb
	res.NeedRedeploy = plan.NeedRedeploy
	res.Reason = plan.Reason

	// 控制台留痕:无论改没改都写一行,便于用户/技术支持核对自愈行为。
	note := fmt.Sprintf("[CCGSL | Steam]: 启动程序自检: %s(appid %s)", plan.Program, plan.AppID)
	if plan.Changed() {
		note = fmt.Sprintf("[CCGSL | Steam]: 已按当前游戏定义修正启动配置: %s → %s",
			describeLaunch(before), describeLaunch(res.After))
		if plan.StopChanged {
			note += fmt.Sprintf(";停止命令 %s → %s", describeArgs(before.StopCommands), describeArgs(res.After.StopCommands))
		}
	}
	if plan.NeedRedeploy {
		note = "[CCGSL | 错误]: " + plan.Reason
	}
	_, _ = p.out.Write([]byte(note + "\n"))
	m.broadcast(name, p, []byte(note+"\n"))

	if plan.Changed() {
		m.mu.Lock()
		if cur, ok2 := m.servers[name]; ok2 {
			cur.rec.CoreFile = plan.Program
			cur.rec.Args = plan.Args
			if plan.StopChanged {
				cur.rec.StopCommands = plan.StopCommands
			}
			p = cur
			recSnap = cur.rec // 锁内快照:锁外的落盘/每服留档只用它
		}
		m.mu.Unlock()
		m.saveRecords()
		m.syncPerServerConfig(recSnap)
		res.Changed = true
		for _, n := range plan.Notes {
			log.Printf("[CCGSL] Steam 启动配置自愈(%s): %s", name, n)
			line := "[CCGSL | 提示]: " + n + "\n"
			_, _ = p.out.Write([]byte(line))
			m.broadcast(name, p, []byte(line))
		}
	}
	if plan.NeedRedeploy {
		return res, fmt.Errorf("%s", plan.Reason)
	}
	return res, nil
}

// describeArgs 渲染参数/停止命令列表(空时给 "(空)")。
func describeArgs(list []string) string {
	if len(list) == 0 {
		return "(空)"
	}
	return strings.Join(list, " ")
}

// describeLaunch 渲染启动配置(程序 + 参数概要)用于日志。
func describeLaunch(b SteamLaunchBrief) string {
	prog := strings.TrimSpace(b.Program)
	if prog == "" {
		prog = "(空)"
	}
	if len(b.Args) == 0 {
		return prog
	}
	args := strings.Join(b.Args, " ")
	if len(b.Args) > 4 {
		args = strings.Join(b.Args[:4], " ") + fmt.Sprintf(" …(共 %d 项)", len(b.Args))
	}
	return prog + " " + args
}
