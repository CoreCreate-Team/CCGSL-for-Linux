// Package config 管理 CCGSL Linux 版的配置与数据目录。
// 配置格式与 Windows 版 CCGSL_Config.json 保持一致(组/键同名),
// 便于同一份习惯与未来的配置互通。
package config

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

type Config struct {
	mu  sync.RWMutex
	Dir string
	// Root is retained for legacy callers. Use Snapshot for concurrent reads.
	Root      map[string]map[string]any
	loaded    fileSnapshot
	loadError error
}

func (c *Config) applyDefaults() {
	// 默认值与 Windows 版 CCGSLConfigManager 保持一致(组/键/默认值同名),便于两侧配置互通;
	// Linux 新增键放在末尾并注明。
	d := map[string]map[string]any{
		"Server": {
			"autoRunLastServer": false, "autoStartServers": "[]",
			"acceptAllMojangEula": false, "sendStopInsteadOfKill": true,
			"restartServerWhenCrashed": false, "dirPromptDone": false,
			"serverDirectory": "Servers",
		},
		"Steam": {"steamGridDbApiKey": "", "steamCmdPath": ""},
		"ConfigureServer": {
			"newServerType": "Default", "onlySaveGlobalServerConfig": false,
			"clearAllNewServerConfigInProgram": false,
		},
		"Download": {
			"downloadSource": "CoreYun", "useBMCLAPI": true,
			"useBMCLAPIForForge": true, "useBMCLAPIForNeoForge": true,
			"alwaysAskSaveDirectory": false, "saveSameFileException": "ask",
			"downloadThreads": 16, "forceParallelDownload": false,
		},
		"ModpackConverter": {
			"CurseForgeApiKey": "", "MirrorBmclapi": true, "FilterHashModrinth": true,
			"FilterMixin": true, "FilterMcmod": false, "FilterCommunityDb": false,
			"CommunityDbUrl": "",
		},
		"Console": {
			"outputDeEncoding": "ansi", "inputDeEncoding": "follow",
			"quickMenu": true, "clearConsoleWhenStopServer": false,
		},
		"QFluentWidgets": {"ThemeMode": 2, "ThemeColor": "#19e8a2"},
		"Software":       {"startOnStartup": false, "language": "zh_CN", "devMode": false},
		"Other": {
			"enableExperimentalFeatures": false, "lastServer": "",
			// updateRepo / updateBase 是**与桌面版共用的历史键**:Linux 版已把更新源
			// 内置写死(见 version 包与 updater.resolveSource),不读它们。
			// 这里仍然给新配置写上默认值,是为了不改变配置文件的结构(桌面版读同一份
			// 配置时行为一致),也避免"键没了"被误当成用户数据丢失。
			// 用户已有的自定义值一律**保留不动**(不读、不改、不删)。
			"oldExecuteable": "", "updateRepo": version.DefaultUpdateRepo,
			"updateBase": version.DefaultUpdateBase,
		},
		"MCP": {"enabled": true, "port": 8700, "token": ""},
		"AiDirect": {
			"baseUrl": "https://api.deepseek.com", "apiKey": "", "model": "deepseek-chat",
			"prompt": "", "officialTermsAccepted": false,
		},
		// 云存档 / 通行证(组名与键名与桌面版一致;读它们的是 internal/coreyun)。
		// 空串 = "用官方默认":coreyun.Resolve() 会兜到官方域名常量
		// (account.coreyun.net / saves.coreyun.net)。
		//
		// ⚠ Linux 端口与桌面端**唯一的有意差异**:桌面端已把"运行期配置"这一层删掉
		// (只认官方域 + 编译期注入),Linux 端口**保留并读取**这两个键 —— 因为这两个域名
		// 在公网 DNS 里是 NXDOMAIN(侦察报告 B2 §10.3),写死不可覆盖就没法做任何联调/验收。
		// 环境变量 CCGSL_CLOUD_BASE_URL / CCGSL_CLOUD_TRANSFER_BASE_URL 优先级更高。
		"Cloud": {
			"baseUrl":         "", // account 域(登录/会话/配额/备份管理/AI 凭据)
			"transferBaseUrl": "", // transfer 域(只做字节:上传/下载)
			"clientId":        "ccgsl-desktop",
			// appKey:桌面端保留键,**云存档的所有请求都不发它**(全仓无发送点);
			// 这里同样只维护键名,便于与桌面版共用同一份配置文件。
			"appKey": "",
			// ---- 自动备份(AutoBackupConfig;键名与桌面端 CCGSLConfigDefaults.cpp:126-132 逐字一致)----
			// 默认值就是契约值:关闭 / 每日 04:00 / 不按间隔 / 保留 7 份 / 服务器列表空(空 = 不跑)。
			// ⚠ 定时器本身属**后续切片**:本切片只保证这些键会被 materialise 并读出
			// (cloudsave.AutoBackupFromConfig),以及手动触发路径可用。
			"autoBackupEnabled": false,
			"dailyAt":           "04:00", // 每日备份时刻(HH:MM,本地时间)
			"intervalMinutes":   0,       // >0 时按间隔备份;与 dailyAt 同时生效
			"keepCount":         7,       // 保留份数(<=0 = 不限制)
			"servers":           "[]",    // 参与自动备份的服务器名 JSON 数组(空 = 全部)
			// ---- 备份内容选择(BackupSelection;8 开关默认值即契约值)----
			"includeWorlds":      true,
			"includeMods":        true,
			"includePlugins":     true,
			"includeConfig":      true,
			"includeLibraries":   false,
			"includeVersions":    false,
			"includeCoreJar":     false,
			"includeRunningData": false,
			// 额外包含/排除的相对路径(JSON 数组字符串,与 Server.autoStartServers 同约定)。
			"extraIncludes": "[]",
			"extraExcludes": "[]",
			// Linux 附加键(桌面端没有):登录等待上限(默认 180s)与小 JSON 请求超时(默认 30s)。
			"loginTimeoutSec": 180, "requestTimeoutSec": 30,
			// Linux 附加键:回环等待**超时之后**的"粘贴授权码"窗口长度(默认 300s)。
			// 只在浏览器不在面板主机上时才用得到(那时回环回调物理上到不了面板);
			// 服务端的授权码本身 TTL ≤ 60s,所以界面文案必须说清"要尽快粘"。
			"pasteLoginTimeoutSec": 300,
			// 允许把基址配成**非回环**的 http://(默认 false ⇒ 非回环必须 https)。
			// 回环地址(127.0.0.1/localhost)上的 http 永远允许,本地联调不需要改它。
			"allowInsecureHTTP": false,
		},
		// Linux 版新增(Windows 无对应键)。
		"Bedrock": {"downloadSource": "coreyun"},
	}
	for g, keys := range d {
		if c.Root[g] == nil {
			c.Root[g] = map[string]any{}
		}
		for k, v := range keys {
			if _, ok := c.Root[g][k]; !ok {
				c.Root[g][k] = v
			}
		}
	}
}

// Str 读取字符串配置:键缺失、类型不是字符串、或值是空串时,一律返回 def。
//
// 「空串按未配置处理」是有意为之:设置页输入即落盘,用户清空输入框会把 "" 写进配置,
// 若只判键存在,默认值就被绕过(如清空 AI 的 API 地址后请求 URL 退化成 "/chat/completions")。
func (c *Config) Str(group, key, def string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if g, ok := c.Root[group]; ok {
		if v, ok := g[key].(string); ok && v != "" {
			return v
		}
	}
	return def
}

func (c *Config) Bool(group, key string, def bool) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if g, ok := c.Root[group]; ok {
		if v, ok := g[key].(bool); ok {
			return v
		}
	}
	return def
}

// Num 读取整数配置;前端 WinNumberBox 可能写进 8 / 8.0 / "8",这里统一收口。
func (c *Config) Num(group, key string, def int) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	g, ok := c.Root[group]
	if !ok {
		return def
	}
	switch v := g[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// Path 返回数据目录下的相对路径。
func (c *Config) Path(rel ...string) string {
	return filepath.Join(append([]string{c.Dir}, rel...)...)
}

// ServerRoot 服务器根目录(相对数据目录)。
func (c *Config) ServerRoot() string {
	return c.Path(c.Str("Server", "serverDirectory", "Servers"))
}
