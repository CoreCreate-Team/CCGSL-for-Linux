package server

// 本文件把「设置 → 终端设置 / 新建服务器设置」里的配置键接上真实语义。
//
// 已接线的键:
//   - Server.acceptAllMojangEula     → 建服时 eula.txt 的默认值(见 Create);
//   - Console.clearConsoleWhenStopServer → 服务器停止后清空控制台缓冲(见 clearConsoleOnStop);
//   - ConfigureServer.clearAllNewServerConfigInProgram → 退出时清空本次运行新建的
//     每服配置留档(见 ClearNewServerConfigsOnExit)。
//
// 仍未接线的键(在设置页有明确标注):
//   - Console.quickMenu:桌面端语义是「控制台快捷菜单」的显示开关,未接线;
//   - Download.forceParallelDownload:桌面端同样只写不读,分片并发由
//     Download.downloadThreads 控制,设置页已标注「当前版本暂无实现」。

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// acceptAllMojangEula 读取「自动同意 Mojang EULA」(Server.acceptAllMojangEula)。
func (m *Manager) acceptAllMojangEula() bool {
	if m.cfg == nil {
		return false
	}
	return m.cfg.Bool("Server", "acceptAllMojangEula", false)
}

// clearConsoleWhenStopServer 读取「停止时清空控制台」(Console.clearConsoleWhenStopServer)。
func (m *Manager) clearConsoleWhenStopServer() bool {
	if m.cfg == nil {
		return false
	}
	return m.cfg.Bool("Console", "clearConsoleWhenStopServer", false)
}

// clearConsoleOnStop 在服务器**停止之后**清空它的控制台缓冲。
//
// 桌面端语义(设置 → 终端设置 →「停止时清空控制台」):控制台内容由服务端 ring 缓冲提供
// (GET /api/servers/{name}/console 直接读 ring),所以在这里清 —— 前端无论何时重新拉取
// (含刷新/重连)看到的都是空控制台,不只糊了一层 UI。
func (m *Manager) clearConsoleOnStop(p *proc) {
	if p == nil || !m.clearConsoleWhenStopServer() {
		return
	}
	p.out.reset()
	// 名字是记录字段,受 m.mu 保护:本函数由 pump 在**锁外**调用(进程退出路径),
	// 所以名字必须在锁内取(与 Rename 持锁改 p.rec.Name 并发时不能裸读)。
	m.mu.Lock()
	name := p.rec.Name
	m.mu.Unlock()
	log.Printf("[CCGSL] 服务器 %s 已停止,按「停止时清空控制台」清空控制台缓冲", name)
}

// newConfigsThisRun 记录本次进程里写过的每服配置留档(「退出时清空新建配置」用)。
var newConfigsThisRun sync.Map // name -> struct{}

// noteNewServerConfig 在写每服留档时登记一下,供退出时清理。
func (m *Manager) noteNewServerConfig(name string) {
	if strings.TrimSpace(name) != "" {
		newConfigsThisRun.Store(name, struct{}{})
	}
}

// ClearNewServerConfigsOnExit 实现 ConfigureServer.clearAllNewServerConfigInProgram
// (「退出时清空新建配置」)。
//
// 启动器每新建一台服务器就会在 <数据目录>/serverconfig/<服务器名>/ 留档一份
// CCGSLServerConfig.json(只有「仅保存全局服务器配置」为关时才会写)。该开关打开时,
// 进程退出前把这些**本次运行新建**的留档清掉;服务器记录本身仍在 CCGSL_ServerList.json
// 里,不会丢服务器。由 Manager.Shutdown() 调用(见 main.go)。
func (m *Manager) ClearNewServerConfigsOnExit() int {
	if m.cfg == nil {
		return 0
	}
	if !m.cfg.Bool("ConfigureServer", "clearAllNewServerConfigInProgram", false) {
		return 0
	}
	n := 0
	newConfigsThisRun.Range(func(k, _ any) bool {
		name, _ := k.(string)
		if name == "" {
			return true
		}
		dir := filepath.Join(m.cfg.Dir, "serverconfig", name)
		if _, err := os.Stat(dir); err != nil {
			return true
		}
		if err := os.RemoveAll(dir); err == nil {
			n++
		}
		return true
	})
	if n > 0 {
		log.Printf("[CCGSL] 退出:已按「退出时清空新建配置」清空本次运行新建的 %d 份服务器配置留档", n)
	} else {
		log.Printf("[CCGSL] 退出:「退出时清空新建配置」已开启,本次运行没有新建配置留档需要清理")
	}
	return n
}
