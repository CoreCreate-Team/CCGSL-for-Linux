package server

// 本文件实现「仅保存全局服务器配置」(ConfigureServer.onlySaveGlobalServerConfig)。
//
// 语义(与桌面端一致):服务器配置始终写进全局列表(CCGSL_ServerList.json);此外每台
// 服务器各写一份 CCGSLServerConfig.json 到 <数据目录>/serverconfig/<服务器名>/
// (与桌面版同名同结构,便于备份/迁移与配置互通)。勾上「仅保存全局服务器配置」时只保留
// 全局列表,并清理掉已有的每服留档(它们是全局记录的副本,关掉开关后会立刻重新生成)。

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/snapshotfile"
)

func (m *Manager) onlyGlobalConfig() bool {
	if m.cfg == nil {
		return false
	}
	return m.cfg.Bool("ConfigureServer", "onlySaveGlobalServerConfig", false)
}

// perServerConfigDir 每服配置的目录(<数据目录>/serverconfig/<服务器名>)。
func (m *Manager) perServerConfigDir(name string) string {
	return filepath.Join(m.cfg.Dir, "serverconfig", name)
}

// perServerConfigPath 每服配置文件(与桌面端 kPerServerConfigName 同名)。
func (m *Manager) perServerConfigPath(name string) string {
	return filepath.Join(m.perServerConfigDir(name), "CCGSLServerConfig.json")
}

// syncPerServerConfig 按开关决定「写 / 删」某台服务器的每服配置留档。
// 返回是否真的写了文件(供调用方与测试判断开关是否生效)。
func (m *Manager) syncPerServerConfig(rec Record) bool {
	if m.cfg == nil {
		return false
	}
	if m.onlyGlobalConfig() {
		m.removePerServerConfig(rec.Name)
		return false
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return false
	}
	dir := m.perServerConfigDir(rec.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[CCGSL] 写入每服配置失败(%s): %v", dir, err)
		return false
	}
	if err := snapshotfile.Write(m.perServerConfigPath(rec.Name), b, 0o600); err != nil {
		log.Printf("[CCGSL] 写入每服配置失败(%s): %v", m.perServerConfigPath(rec.Name), err)
		return false
	}
	return true
}

// removePerServerConfig 删除某台服务器的每服配置留档(开关打开或服务器被删除时)。
func (m *Manager) removePerServerConfig(name string) {
	if name == "" {
		return
	}
	dir := m.perServerConfigDir(name)
	if _, err := os.Stat(dir); err != nil {
		return
	}
	if err := os.RemoveAll(dir); err == nil {
		log.Printf("[CCGSL] 已删除每服配置留档 %s(设置 → 新建服务器设置 →「仅保存全局服务器配置」已开启)", dir)
	}
}

// syncAllPerServerConfigs 启动时对齐一次:开关关闭则补齐每服留档,开启则清理旧的。
// 由 NewManager 调用(与桌面端启动时 ensureServersConfigDir 的位置对应)。
func (m *Manager) syncAllPerServerConfigs() {
	if m.cfg == nil {
		return
	}
	m.mu.Lock()
	recs := make([]Record, 0, len(m.servers))
	for _, p := range m.servers {
		recs = append(recs, p.rec)
	}
	m.mu.Unlock()
	if m.onlyGlobalConfig() {
		log.Printf("「仅保存全局服务器配置」已开启:不再写入 serverconfig/<服务器>/CCGSLServerConfig.json" +
			"(服务器记录仍保存在 CCGSL_ServerList.json)")
		for _, rec := range recs {
			m.removePerServerConfig(rec.Name)
		}
		return
	}
	log.Printf("「仅保存全局服务器配置」已关闭:每台服务器的配置会同时留档到 " +
		"serverconfig/<服务器>/CCGSLServerConfig.json(与桌面版一致)")
	for _, rec := range recs {
		m.syncPerServerConfig(rec)
	}
}

// perServerConfigExists 报告某台服务器的每服配置留档是否存在(测试/诊断用)。
func (m *Manager) perServerConfigExists(name string) bool {
	_, err := os.Stat(m.perServerConfigPath(name))
	return err == nil
}
