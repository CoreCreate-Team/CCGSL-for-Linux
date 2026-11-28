package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// 每服务器配置的**键白名单表**(云存档/恢复三层合并的单一真相)。
//
// # 为什么这张表在这个包
//
// 面板存"每服务器配置"的地方就在这里:`<data>/serverconfig/<name>/CCGSLServerConfig.json`
// 是 `Record` 的逐字段副本(见 perserverconfig.go,与桌面版同名同结构)。
// 桌面端把白名单表放在 `core/CCGSLConfigWhitelist.{h,cpp}`,表行的 **KeyPath 是
// 桌面端的点分键路径**;Linux 面板的键集与桌面端不同(B1 §8 末列:"未登记键不进包"的判定
// 要按 Linux 自己的键表重做)⇒ 这里给出**同一张 17 行表**(键名级一致,便于逐条对账),
// 每行额外带一个 `LinuxKey`,指向面板配置文件里的对应键。
//
// # 三条硬语义(与桌面端逐条一致)
//
//  1. **白名单 = 默认拒绝**:表里没有的键一律不进包(并记审计,不静默)。
//  2. `NeverBackUp` 的键(机器相关路径 / 本机记账 / 运行期状态):既不进包,
//     恢复侧也**不许**被包内同名键覆盖。
//  3. 凭据形状另有一条形状级兜底(实现在 internal/cloudsave 的投影里)。
//
// 表行的顺序 = 桌面端 kTable 的顺序(12 条 BackUp 在前、5 条 NeverBackUp 在后)。
// `LinuxKey == ""` 表示面板没有对应键:包内允许出现这一项(键名在表里 ⇒ 不是"未登记"),
// 但**落地时无处可写**,只记审计(见 cloudsave 的三层计划)。

// ConfigKeyDecision 是白名单判定。
type ConfigKeyDecision int

const (
	// ConfigKeyBackUp = 进包(每一条都写清"为什么它是可携带的")。
	ConfigKeyBackUp ConfigKeyDecision = iota
	// ConfigKeyNeverBackUp = 绝不进包(机器相关路径 / 本机记账 / 运行期状态 / 凭据类)。
	ConfigKeyNeverBackUp
)

// ConfigKeyRule 是白名单表的一行。
type ConfigKeyRule struct {
	// KeyPath 是**桌面端点分路径**(与 core/CCGSLConfigWhitelist.cpp 的 kTable 逐字一致)。
	KeyPath string
	// LinuxKey 是面板每服配置(`Record` JSON)里的对应键;"" = 面板没有对应键。
	LinuxKey string
	Decision ConfigKeyDecision
	// Reason 是人话依据(可显示;不含凭据)。
	Reason string
	// Source 是依据出处(代码事实优先)。
	Source string
}

// ServerConfigKeyTable 返回 17 行白名单(顺序固定;判据钉住行数与键名)。
//
// 12 条 BackUp + 5 条 NeverBackUp = 17(桌面端 d63d26a 的"白名单 17 条")。
func ServerConfigKeyTable() []ConfigKeyRule {
	return []ConfigKeyRule{
		// ---- 要备份:与本机无关联的可携带配置 ----
		{KeyPath: "name", LinuxKey: "name", Decision: ConfigKeyBackUp,
			Reason: "服务器标识:恢复时按它映射回服务器目录名", Source: "桌面端 kTable;Linux 面板 Record.Name"},
		{KeyPath: "server_type", LinuxKey: "server_type", Decision: ConfigKeyBackUp,
			Reason: "玩法/核心类型(forge/fabric/paper…):与本机无关", Source: "桌面端 kTable;Linux Record.Type"},
		{KeyPath: "core_file_name", LinuxKey: "core_file_name", Decision: ConfigKeyBackUp,
			Reason: "核心文件名:恢复时用于报告\"缺哪个核心文件\",不是核心文件本体",
			Source: "桌面端 kTable;Linux Record.CoreFile"},
		{KeyPath: "min_memory", LinuxKey: "min_memory", Decision: ConfigKeyBackUp,
			Reason: "用户内存设置(下界):与本机无关", Source: "桌面端 kTable;Linux Record.MinMemMB"},
		{KeyPath: "max_memory", LinuxKey: "max_memory", Decision: ConfigKeyBackUp,
			Reason: "用户内存设置(上界):与本机无关", Source: "桌面端 kTable;Linux Record.MaxMemMB"},
		{KeyPath: "memory_unit", LinuxKey: "memory_unit", Decision: ConfigKeyBackUp,
			Reason: "内存单位(M/G):与本机无关", Source: "桌面端 kTable;Linux Record.MemoryUnit"},
		{KeyPath: "jvm_arg", LinuxKey: "args", Decision: ConfigKeyBackUp,
			Reason: "用户 JVM/启动参数:与本机无关(不含凭据)",
			Source: "桌面端 kTable(jvm_arg 是单个字符串);Linux Record.Args 是整条 argv ⇒ 同一条可携带语义"},
		{KeyPath: "output_decoding", LinuxKey: "output_decoding", Decision: ConfigKeyBackUp,
			Reason: "终端输出解码偏好", Source: "桌面端 kTable;Linux Record.OutputDecode"},
		{KeyPath: "input_encoding", LinuxKey: "input_encoding", Decision: ConfigKeyBackUp,
			Reason: "终端输入编码偏好", Source: "桌面端 kTable;Linux Record.InputEncode"},
		{KeyPath: "icon", LinuxKey: "", Decision: ConfigKeyBackUp,
			Reason: "图标(纯显示):面板的每服配置没有对应键 ⇒ 只记审计、不落地",
			Source: "桌面端 kTable;Linux Record 无 icon 字段"},
		{KeyPath: "extra_data.backup_content", LinuxKey: "extra_data.backup_content", Decision: ConfigKeyBackUp,
			Reason: "备份内容选择:按服务器记在每服配置的 extra_data.backup_content(与桌面端同位置)⇒ " +
				"随备份上云、换设备自动回来;读/写的唯一实现在 internal/cloudsave(content.go)",
			Source: "桌面端 kTable;Linux Record.ExtraData[backup_content]"},
		{KeyPath: "extra_data.server_id", LinuxKey: "", Decision: ConfigKeyBackUp,
			Reason: "既有服务器 id:清单归属与\"是不是同一台\"的核对依据(不新造 id);面板每服配置无此键",
			Source: "桌面端 kTable;Linux Record 无 server_id"},

		// ---- 绝不备份:机器相关路径 ----
		{KeyPath: "java_path", LinuxKey: "java_path", Decision: ConfigKeyNeverBackUp,
			Reason: "机器相关路径:本机 JDK 绝对路径,换机器必然错(走第 1/2 层补齐)",
			Source: "桌面端 kTable;Linux Record.JavaPath"},
		{KeyPath: "extra_data.external_dir", LinuxKey: "external_dir", Decision: ConfigKeyNeverBackUp,
			Reason: "机器相关路径:外部目录,换机器必然错(走第 1/2 层补齐)",
			Source: "桌面端 kTable;Linux Record.ExternalDir"},

		// ---- 绝不备份:本机记账 / 运行期状态 ----
		{KeyPath: "extra_data.server_names", LinuxKey: "", Decision: ConfigKeyNeverBackUp,
			Reason: "本机改名记账(旧名→新名映射):属于本机目录现状,不是可携带配置;面板每服配置无此键",
			Source: "桌面端 kTable;Linux Record 无曾用名表"},
		{KeyPath: "extra_data.stop_command", LinuxKey: "stop_commands", Decision: ConfigKeyNeverBackUp,
			Reason: "运行期指令:本机启动/停止流程按核心事实重推,不由备份覆盖",
			Source: "桌面端 kTable;Linux Record.StopCommands"},
		{KeyPath: "first_start_time", LinuxKey: "first_start_time", Decision: ConfigKeyNeverBackUp,
			Reason: "本机计时(第一次启动时刻):换机器无意义", Source: "桌面端 kTable;Linux Record.CreatedAt"},
	}
}

// ServerConfigKeyDecision 按**桌面端点分键路径**查判定。
// 表里没有 ⇒ NeverBackUp + "未登记键(白名单默认拒绝)"。
func ServerConfigKeyDecision(keyPath string) ConfigKeyRule {
	for _, r := range ServerConfigKeyTable() {
		if r.KeyPath == keyPath {
			return r
		}
	}
	return ConfigKeyRule{KeyPath: keyPath, Decision: ConfigKeyNeverBackUp,
		Reason: "未登记键(白名单默认拒绝:没写进表就不进包)",
		Source: "internal/server ServerConfigKeyTable"}
}

// ServerConfigLinuxKeyDecision 按**面板键**查判定(打包投影要按面板键查)。
func ServerConfigLinuxKeyDecision(linuxKey string) (ConfigKeyRule, bool) {
	for _, r := range ServerConfigKeyTable() {
		if r.LinuxKey != "" && r.LinuxKey == linuxKey {
			return r, true
		}
	}
	return ConfigKeyRule{}, false
}

// ServerConfigNeverBackUpKeys 是"绝不进包"的**面板键**列表(审计/U I 展示用;稳定序)。
func ServerConfigNeverBackUpKeys() []string {
	out := []string{}
	for _, r := range ServerConfigKeyTable() {
		if r.Decision == ConfigKeyNeverBackUp && r.LinuxKey != "" {
			out = append(out, r.LinuxKey)
		}
	}
	return out
}

// Preflight 是**只做启动前置校验、不启动**的导出入口(与 Start 的校验同源,
// 云存档恢复流程的"阶段 9:启动前置校验并启动"读它)。
//
// 返回的 error 文本与「启动」按钮同一句可读中文 ⇒ 恢复流程不会另写一套判定
// (本仓纪律:"抄一份的下场是两处漂")。
func (m *Manager) Preflight(name string) error {
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("服务器不存在: %s", name)
	}
	rec := p.rec
	m.mu.Unlock()
	if rec.Running {
		return fmt.Errorf("服务器已在运行: %s", name)
	}
	return m.preflight(rec, m.Dir(name))
}

// LocalConfigOf 读本机这台服务器的每服配置留档(**原始 JSON 对象**)。
//
// 用途:云存档恢复的第 0/1 层分派要"本机已有值是什么";文件不存在 ⇒ ok=false
// (不是错误:面板设置"只保存全局服务器配置"时本来就不写留档)。
func (m *Manager) LocalConfigOf(name string) (map[string]any, bool) {
	if m.cfg == nil {
		return nil, false
	}
	path := m.perServerConfigPath(name)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, false
	}
	return out, true
}

// ConfigExists 每服配置留档在不在(硬约束 2 的证据之一)。
func (m *Manager) ConfigExists(name string) bool {
	if m.cfg == nil {
		return false
	}
	if m.onlyGlobalConfig() {
		return false
	}
	_, err := os.Stat(m.perServerConfigPath(name))
	return err == nil
}

// OnlyGlobalConfig 面板是否启用「仅保存全局服务器配置」(开了就没有每服留档)。
func (m *Manager) OnlyGlobalConfig() bool { return m.onlyGlobalConfig() }

// ConfigDirOf 目标的每服配置目录(<data>/serverconfig/<name>)。
func (m *Manager) ConfigDirOf(name string) string {
	if m.cfg == nil {
		return ""
	}
	return m.perServerConfigDir(name)
}

// ---------------------------------------------------------------------------
// 每服务器配置的 extra_data(云存档的「备份内容选择」落点)
// ---------------------------------------------------------------------------

const (
	// ExtraDataKey 是每服配置里那个自由 JSON 对象(桌面端 ServerConfig::extra_data 同形)。
	ExtraDataKey = "extra_data"
	// BackupContentKey 是 extra_data 下的云存档「备份内容选择」键(桌面端 kBackupContentKey)。
	BackupContentKey = "backup_content"
	// BackupContentKeyPath 是**桌面端点分键路径**(白名单表按它查判定)。
	BackupContentKeyPath = ExtraDataKey + "." + BackupContentKey
)

// ErrPerServerConfigDisabled 表示面板开着「仅保存全局服务器配置」:
// 每服配置留档根本不落盘 ⇒ 云存档的每服务器选择**无处可写**(绝不偷偷塞进别的地方)。
var ErrPerServerConfigDisabled = errors.New(
	"面板已开启「仅保存全局服务器配置」:每台服务器不会写 serverconfig/<名>/CCGSLServerConfig.json," +
		"云存档的每服务器备份内容选择无处可存(请在「设置 → 新建服务器设置」里关掉它,或直接改全局 Cloud 组的选择)")

// ServerConfigRawOf 返回该服务器每服配置的**原文对象**(读 → 改 → 写的"读"这一步)。
//
//   - 优先**磁盘上那份**(serverconfig/<name>/CCGSLServerConfig.json)——每服设置的落点;
//   - 文件不在/读不出来 ⇒ 回退到内存记录折出来的同一份(桌面端 readServerConfigEx 的回退同形);
//   - 两处都拿不到(没有这台服务器)⇒ ok=false。
//
// ⚠ 形状判定(backup_content 在不在、值是不是对象)**不在这里做** —— 那是
// internal/cloudsave.ReadBackupContent 的唯一职责(抄一份规则的下场是两处漂)。
func (m *Manager) ServerConfigRawOf(name string) (map[string]any, bool) {
	if raw, ok := m.LocalConfigOf(name); ok {
		return raw, true
	}
	m.mu.Lock()
	p, ok := m.servers[name]
	var rec Record
	if ok {
		rec = p.rec
	}
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, false
	}
	return out, true
}

// BackupContentRawOf 返回该服务器配置里 `extra_data.backup_content` 的**原文值**。
//
// ok=false ⇒ 没有这一项(调用方必须走"旧全局选择 → 契约默认值"的兜底,**不是"全不选"**);
// 值不是对象(形状坏)也照样把原文返回 —— 由调用方按"有这一项但坏了"处置
// (可按兜底跑,但**绝不回写覆盖**原始文件)。
func (m *Manager) BackupContentRawOf(name string) (any, bool) {
	cfg, ok := m.ServerConfigRawOf(name)
	if !ok {
		return nil, false
	}
	extra, isObj := cfg[ExtraDataKey].(map[string]any)
	if !isObj {
		return nil, false
	}
	v, has := extra[BackupContentKey]
	if !has {
		return nil, false
	}
	return v, true
}

// SetBackupContent 把一份选择写进该服务器的每服配置。
//
// 走的是**与其它每服设置同一条落盘路径**:Record(内存模型)→ saveRecords(全局列表)
// → syncPerServerConfig(serverconfig/<name>/CCGSLServerConfig.json)。绝不另造一个 store。
//
// 三条纪律:
//  1. **读 → 改 → 写**:先把磁盘上那份 extra_data 里我们不认识的键并进来(手工加过的键
//     不因为这次写入而丢),再只改 backup_content 这一项;
//  2. 「仅保存全局服务器配置」开着 ⇒ 拒绝写(ErrPerServerConfigDisabled),不偷偷换落点;
//  3. 内容与磁盘上一致 ⇒ 不写(**幂等**:两次同样的选择落盘字节相同)。
func (m *Manager) SetBackupContent(name string, content map[string]any) error {
	// 记录字段(ExtraData)受 m.mu 保护:先在锁内拷一份当前值(锁外读改 p.rec 会与
	// 崩溃泵的锁内快照/设置保存并发撞车,见 manager.go saveRecords 注释)。
	m.mu.Lock()
	p, ok := m.servers[name]
	var extra map[string]any
	if ok {
		extra = make(map[string]any, len(p.rec.ExtraData))
		for k, v := range p.rec.ExtraData {
			extra[k] = v
		}
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if m.onlyGlobalConfig() {
		return ErrPerServerConfigDisabled
	}
	// 读 → :磁盘上那份 extra_data 的其它键整份带过来(只在内存记录里没有时补)。
	if raw, ok := m.LocalConfigOf(name); ok {
		if disk, isObj := raw[ExtraDataKey].(map[string]any); isObj {
			for k, v := range disk {
				if _, has := extra[k]; !has {
					extra[k] = v
				}
			}
		}
	}
	// → 改:只动 backup_content 这一项。空 map 视为"删除这一项"(保持默认)。
	if content == nil {
		delete(extra, BackupContentKey)
	} else {
		extra[BackupContentKey] = content
	}
	// → 写:回锁内比对与赋值,并取一份落盘用的快照(文件 IO 在锁外做)。
	m.mu.Lock()
	cur, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		// 期间被删掉了:记录已不存在,不再为它写每服留档。
		return fmt.Errorf("服务器不存在: %s", name)
	}
	if sameJSONMap(cur.rec.ExtraData, extra) {
		m.mu.Unlock()
		return nil // 幂等
	}
	cur.rec.ExtraData = extra
	rec := cur.rec
	m.mu.Unlock()
	m.saveRecords()
	m.syncPerServerConfig(rec)
	return nil
}

// ClearBackupContent 删掉该服务器的这一项(恢复"没有自己的意见" ⇒ 走兜底)。
func (m *Manager) ClearBackupContent(name string) error {
	return m.SetBackupContent(name, nil)
}

// sameJSONMap 判两个 map 的 JSON 语义是否相等(nil 与空 map 等价)。
func sameJSONMap(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return string(ab) == string(bb)
}
