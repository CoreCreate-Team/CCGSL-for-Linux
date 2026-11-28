package cloudsave

import (
	"encoding/json"
	"regexp"
	"strings"
)

// 云存档的设置(桌面端 `Cloud` 组;键名逐字相同 —— core/CCGSLConfigDefaults.cpp:104-145)。
//
// 本切片只做两件事:
//  1. **配置形状**:自动备份配置对象(AutoBackupConfig)+ 8 个选择开关 + 额外清单;
//  2. **手动触发路径**:配置由 api 层读出来喂给上传流水线(定时器本身属后续切片)。
//
// 刻意**不**引入 config 包依赖:本包只要求一个最小读口(ConfigReader),`*config.Config`
// 天然满足它(Str/Bool/Num 三个方法)。这样 cloudsave 依旧是"不读用户配置的纯库",
// 谁决定把哪一份配置喂进来,是调用方的事。

// ConfigReader 是本包需要的最小配置读口。
type ConfigReader interface {
	Str(group, key, def string) string
	Bool(group, key string, def bool) bool
	Num(group, key string, def int) int
}

// CloudConfigGroup 是桌面端那两个组名之一(云存档的全部键都在 `Cloud` 组下)。
const CloudConfigGroup = "Cloud"

// AutoBackupConfig 是自动备份配置(桌面端 AutoBackupConfig,core/CCGSLCloudScheduler.h:36-43)。
//
// 默认值即契约值:**enabled=false / dailyAt="04:00" / intervalMinutes=0 / keepCount=7 /
// servers 空(空 = 不跑)**。
type AutoBackupConfig struct {
	Enabled         bool     `json:"enabled"`
	DailyAt         string   `json:"dailyAt"`
	IntervalMinutes int      `json:"intervalMinutes"`
	KeepCount       int      `json:"keepCount"`
	Servers         []string `json:"servers"`
	// Selection 是兜底选择:只在读不出该服务器的 backup_content 时最后回退
	// (权威顺序见 B1:backup_content → 旧全局 auto.sel → 契约默认值)。
	Selection Selection `json:"-"`
}

// DefaultAutoBackupConfig 返回契约默认值。
func DefaultAutoBackupConfig() AutoBackupConfig {
	return AutoBackupConfig{
		Enabled: false, DailyAt: "04:00", IntervalMinutes: 0, KeepCount: 7,
		Servers: []string{}, Selection: ContractDefaultSelection(),
	}
}

// AutoBackupFromConfig 从 `Cloud` 组读出自动备份配置(键缺失/类型不对 ⇒ 契约默认值)。
func AutoBackupFromConfig(c ConfigReader) AutoBackupConfig {
	out := DefaultAutoBackupConfig()
	if c == nil {
		return out
	}
	out.Enabled = c.Bool(CloudConfigGroup, "autoBackupEnabled", false)
	out.DailyAt = NormalizeDailyAt(c.Str(CloudConfigGroup, "dailyAt", "04:00"))
	out.IntervalMinutes = c.Num(CloudConfigGroup, "intervalMinutes", 0)
	out.KeepCount = c.Num(CloudConfigGroup, "keepCount", 7)
	out.Servers = ParseStringList(c.Str(CloudConfigGroup, "servers", "[]"))
	out.Selection = SelectionFromConfig(c)
	return out
}

// SelectionFromConfig 读出 8 个开关 + extraIncludes/extraExcludes(默认 = 契约值)。
func SelectionFromConfig(c ConfigReader) Selection {
	sel := ContractDefaultSelection()
	if c == nil {
		return sel
	}
	sel.IncludeWorlds = c.Bool(CloudConfigGroup, "includeWorlds", true)
	sel.IncludeMods = c.Bool(CloudConfigGroup, "includeMods", true)
	sel.IncludePlugins = c.Bool(CloudConfigGroup, "includePlugins", true)
	sel.IncludeConfig = c.Bool(CloudConfigGroup, "includeConfig", true)
	sel.IncludeLibraries = c.Bool(CloudConfigGroup, "includeLibraries", false)
	sel.IncludeVersions = c.Bool(CloudConfigGroup, "includeVersions", false)
	sel.IncludeCoreJar = c.Bool(CloudConfigGroup, "includeCoreJar", false)
	sel.IncludeRunningData = c.Bool(CloudConfigGroup, "includeRunningData", false)
	sel.ExtraIncludes = ParseStringList(c.Str(CloudConfigGroup, "extraIncludes", "[]"))
	sel.ExtraExcludes = ParseStringList(c.Str(CloudConfigGroup, "extraExcludes", "[]"))
	return sel
}

// ParseStringList 解析"JSON 数组字符串"形态的配置值(与 Server.autoStartServers 同约定)。
// 不是 JSON 数组 ⇒ 回空表(绝不抛)。
func ParseStringList(raw string) []string {
	out := []string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	var arr []string
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return out
	}
	return append(out, arr...)
}

// EncodeStringList 是 ParseStringList 的反向(写回配置用)。
func EncodeStringList(list []string) string {
	if list == nil {
		list = []string{}
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

var dailyAtRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)

// NormalizeDailyAt 校验 `HH:MM`(24 小时制、本地时间);不合法 ⇒ 回契约默认 `04:00`。
// **不做**自由解析:桌面端 UI 只接受这一个形状,配置里出现别的形状说明被手改过,
// 静默用默认值比"猜用户想要几点"安全。
func NormalizeDailyAt(s string) string {
	s = strings.TrimSpace(s)
	if dailyAtRe.MatchString(s) {
		return s
	}
	return "04:00"
}

// DailyAtMinutes 把 `HH:MM` 折成"自 00:00 起的分钟数";不合法 ⇒ ok=false。
// 与桌面端 parseDailyMinutes(core/CCGSLCloudScheduler.cpp:60-76)同一张形状约束
// (恰好 5 字符、第 3 位是冒号、其余都是数字、h<=23、m<=59)。
func DailyAtMinutes(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	if !isDigit(s[0]) || !isDigit(s[1]) || !isDigit(s[3]) || !isDigit(s[4]) {
		return 0, false
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	m := int(s[3]-'0')*10 + int(s[4]-'0')
	if h > 23 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// AutoBackupServersOrDefault 返回本次该备份的服务器列表:配置里为空 ⇒ 用传入的全部服务器
// (桌面端语义:servers 空 = 不跑;但 UI 的"立即上传"是手动路径,由调用方决定)。
func (a AutoBackupConfig) AutoBackupServersOrDefault(all []string) []string {
	if len(a.Servers) > 0 {
		return append([]string(nil), a.Servers...)
	}
	return append([]string(nil), all...)
}
