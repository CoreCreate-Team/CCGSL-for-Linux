package cloudsave

import (
	"fmt"
	"strconv"
	"strings"
)

// Selection 是云存档的"备份内容选择"(桌面端 BackupSelection,
// core/CCGSLBackupFilter.h:60-75)。默认值就是契约值,不要改:
// worlds/mods/plugins/config 默认包含;libraries/versions/核心 jar/运行中数据默认不含。
type Selection struct {
	UploadMode         string
	IncludeWorlds      bool
	IncludeMods        bool
	IncludePlugins     bool
	IncludeConfig      bool
	IncludeLibraries   bool
	IncludeVersions    bool
	IncludeCoreJar     bool
	IncludeRunningData bool
	// 用户自定义的**相对路径**清单(无通配符):命中"该条目本身或它的后代"
	// (写目录名即含其整棵子树,末尾分隔符可有可无)。不合法的条目被忽略。
	ExtraIncludes []string
	ExtraExcludes []string
}

// SelectionForUploadMode applies this upload's choices without changing the
// server's saved selection. Full keeps the built-in exclusions and scanner.
func SelectionForUploadMode(mode string, custom Selection) Selection {
	sel := ContractDefaultSelection()
	switch mode {
	case UploadSmart:
		sel.ExtraIncludes = []string{
			"mods", "plugins", "config", "server.properties", "eula.txt", "ops.json",
			"whitelist.json", "banned-ips.json", "banned-players.json", "permissions.yml",
			"bukkit.yml", "spigot.yml", "paper.yml", "server-icon.png",
		}
	case UploadFull:
		sel.IncludeLibraries, sel.IncludeVersions, sel.IncludeCoreJar = true, true, true
	default:
		sel = custom.Clone()
	}
	sel.UploadMode = mode
	return sel
}

// ContractDefaultSelection 返回契约默认的 8 个开关值:T,T,T,T,F,F,F,F
// (桌面端 core/CCGSLBackupFilter.h:60-68 / B1 §8「8 开关默认值」)。
func ContractDefaultSelection() Selection {
	return Selection{
		IncludeWorlds:      true,
		IncludeMods:        true,
		IncludePlugins:     true,
		IncludeConfig:      true,
		IncludeLibraries:   false,
		IncludeVersions:    false,
		IncludeCoreJar:     false,
		IncludeRunningData: false,
	}
}

// Clone 复制一份(切片深拷贝)—— 收集阶段会在副本上补判 level-name。
func (s Selection) Clone() Selection {
	out := s
	out.ExtraIncludes = append([]string(nil), s.ExtraIncludes...)
	out.ExtraExcludes = append([]string(nil), s.ExtraExcludes...)
	return out
}

// SwitchKeys 是 8 个开关的**字面键名**(落盘 / 迁移 / 清单快照同一张表;
// 桌面端 core/CCGSLBackupFilter.cpp:1285-1291)。
var SwitchKeys = []string{
	"includeWorlds", "includeMods", "includePlugins", "includeConfig",
	"includeLibraries", "includeVersions", "includeCoreJar", "includeRunningData",
}

// SwitchSnapshot 返回 8 开关的 JSON 快照(map 的键序在编码时被 encoding/json 排序,
// 与桌面端 nlohmann std::map 的排序一致)。
func SwitchSnapshot(s Selection) map[string]bool {
	return map[string]bool{
		"includeWorlds":      s.IncludeWorlds,
		"includeMods":        s.IncludeMods,
		"includePlugins":     s.IncludePlugins,
		"includeConfig":      s.IncludeConfig,
		"includeLibraries":   s.IncludeLibraries,
		"includeVersions":    s.IncludeVersions,
		"includeCoreJar":     s.IncludeCoreJar,
		"includeRunningData": s.IncludeRunningData,
	}
}

// 判定优先级里各步的**原因串**。这些串是 UI 与自测的共同依据
// (桌面端 core/CCGSLBackupFilter.h:79:排除类原因一律以命中的规则形状开头)。
const (
	// ReasonUnsafePath 是第 0 步安全闸的原因(不可被任何开关或用户清单翻动)。
	ReasonUnsafePath = "不安全路径(空路径/绝对路径/'..'/控制字符):本层只接受服务器根目录下的相对路径;SPEC 5:112"
	// ReasonUserExclude 是第 1 步。
	ReasonUserExclude = "用户排除清单命中(自定义 extraExcludes;SPEC 11:188)"
	// ReasonUserInclude 是第 3 步。
	ReasonUserInclude = "用户包含清单命中(自定义 extraIncludes;SPEC 11:188)"
	// ReasonDefaultInclude 是第 5 步。
	ReasonDefaultInclude = "默认包含(SPEC 6:117:整个服务器目录)"
)

// ExclusionRule 是一条内置排除规则。Pattern 是 UI/摘要里显示的形状(与 SPEC 6:120
// 逐条同形),Reason 是显示给用户的原因(**以 Pattern 开头**)。
type ExclusionRule struct {
	// Kind 是形状种类(桌面端 core/CCGSLBackupFilter.cpp:167-174 的 RuleKind):
	// "dirPrefix" / "suffixOnName" / "baseName" / "baseAffix" / "shape" / "serverConfigFile"。
	Kind             string
	Pattern          string
	Reason           string
	RunningDataGated bool // 只有 session.lock 一条为 true

	a     string
	b     string
	shape []string
}

// exclusionRules 表序 = 判定顺序(首个命中即出结论)。与 SPEC 第 6 节的**集合**逐条一致,
// 只是把更具体的规则排在更宽的规则前面 —— 这样原因说的是最贴切的那条
// (hs_err_pid123.log 报 "hs_err_pid*.log",而不是笼统的 "*.log";
//
//	logs/latest.log 报 "logs/",而不是 "*.log")。
//
// 搬运自 core/CCGSLBackupFilter.cpp:200-254;条数由 TestExclusionRuleCount 钉住 = 13。
var exclusionRules = []ExclusionRule{
	{Kind: "dirPrefix", Pattern: "logs/", a: "logs",
		Reason: "logs/(服务器运行日志目录,每次启动重写)"},

	{Kind: "dirPrefix", Pattern: "crash-reports/", a: "crash-reports",
		Reason: "crash-reports/(服务端崩溃报告目录)"},

	{Kind: "baseAffix", Pattern: "hs_err_pid*.log", a: "hs_err_pid", b: ".log",
		Reason: "hs_err_pid*.log(JVM/HotSpot 致命错误日志)"},

	{Kind: "baseAffix", Pattern: "replay_pid*.log", a: "replay_pid", b: ".log",
		Reason: "replay_pid*.log(JVM 崩溃重放日志)"},

	{Kind: "suffixOnName", Pattern: "*.log.gz", a: ".log.gz",
		Reason: "*.log.gz(轮转压缩日志)"},

	{Kind: "suffixOnName", Pattern: "*.log", a: ".log",
		Reason: "*.log(日志文件)"},

	{Kind: "suffixOnName", Pattern: "*.dmp", a: ".dmp",
		Reason: "*.dmp(崩溃转储)"},

	{Kind: "baseName", Pattern: "session.lock", a: "session.lock",
		Reason:           "session.lock(服务器运行中持续改写的世界锁,拷进包里等于拷一个中间态)",
		RunningDataGated: true},

	{Kind: "baseName", Pattern: "usercache.json", a: "usercache.json",
		Reason: "usercache.json(可重建的玩家 UUID/名字缓存)"},

	{Kind: "baseName", Pattern: "usernamecache.json", a: "usernamecache.json",
		Reason: "usernamecache.json(可重建的玩家 UUID/名字缓存)"},

	{Kind: "serverConfigFile", Pattern: "serverconfig/<name>/ai_tasks.json",
		a:      "ai_tasks.json",
		Reason: "serverconfig/<name>/ai_tasks.json(AI 开服任务记录)"},

	{Kind: "serverConfigFile", Pattern: "serverconfig/<name>/scheduler_config.json",
		a:      "scheduler_config.json",
		Reason: "serverconfig/<name>/scheduler_config.json(计划任务配置)"},

	{Kind: "shape", Pattern: "*.tmp|*.old|*.bak|*.parts",
		shape:  []string{".tmp", ".old", ".bak", ".parts"},
		Reason: "*.tmp|*.old|*.bak|*.parts(临时文件/旧版残留/分片中间物)"},
}

// ExclusionRules 返回 13 条内置排除规则的**只读副本**(给 UI 显示「排除 13 类」、
// 给测试逐条断言用)。
func ExclusionRules() []ExclusionRule {
	out := make([]ExclusionRule, len(exclusionRules))
	copy(out, exclusionRules)
	return out
}

// ExclusionRuleCount 是内置排除规则的类数(= 13;SPEC 第 6 节「默认排除」的条数)。
// UI 的「当前排除 N 类文件」直接读它。
func ExclusionRuleCount() int { return len(exclusionRules) }

// Decision 是一个条目的判定结果。
type Decision struct {
	Include bool
	Reason  string
	// RulePattern 非空 = 命中的是内置排除规则(值是该规则的形状串)。
	// UI 与自测据此区分"被内置规则收紧的"还是"因为别的原因变了"。
	RulePattern string
	// traverseOnly permits visiting a disabled group's directory to reach explicit includes.
	traverseOnly bool
}

func ruleMatches(r ExclusionRule, key string) bool {
	switch r.Kind {
	case "dirPrefix":
		return underDir(key, r.a)
	case "suffixOnName":
		return strings.HasSuffix(key, r.a)
	case "baseName":
		return baseName(key) == r.a
	case "baseAffix":
		base := baseName(key)
		return strings.HasPrefix(base, r.a) && strings.HasSuffix(base, r.b)
	case "shape":
		for _, suffix := range r.shape {
			if strings.HasSuffix(key, suffix) {
				return true
			}
		}
		return false
	case "serverConfigFile":
		// 必须**恰好**是 serverconfig/<name>/<file> 三段:多一层(子目录)或
		// 少一层(serverconfig/<file>)都不是这份配置的权威位置。
		first := strings.IndexByte(key, '/')
		if first < 0 || key[:first] != "serverconfig" {
			return false
		}
		second := strings.IndexByte(key[first+1:], '/')
		if second < 0 {
			return false
		}
		second += first + 1
		if strings.IndexByte(key[second+1:], '/') >= 0 {
			return false
		}
		return key[second+1:] == r.a
	}
	return false
}

// builtinExclusionRule 返回首个命中的内置排除规则(nil = 没命中)。
// session.lock 是唯一带条件的规则:includeRunningData=true 时它不参与判定。
func builtinExclusionRule(key string, includeRunningData bool) *ExclusionRule {
	for i := range exclusionRules {
		r := &exclusionRules[i]
		if r.RunningDataGated && includeRunningData {
			continue
		}
		if ruleMatches(*r, key) {
			return r
		}
	}
	return nil
}

// BuiltinExcluded 判定该条目是否命中内置排除表(13 条;includeRunningData=true 时
// session.lock 那条不参与)。不安全路径(绝对路径/'..'/控制字符)返回 false ——
// 那是第 0 步的安全闸,不归内置排除表管(与桌面端 builtinExcluded 同语义)。
func BuiltinExcluded(relativePath string, includeRunningData bool) bool {
	in := analyzePath(relativePath)
	if !in.safe {
		return false
	}
	return builtinExclusionRule(in.key, includeRunningData) != nil
}

// ListedAsUserEntry 判定该条目是否命中**用户的显式清单**(ExtraIncludes/ExtraExcludes
// 语义:命中"该条目本身或它的后代",末尾分隔符可有可无,不做通配符)。
// 这是**单一实现**:判定优先级第 1/3 步与包内清单的 explicit 标记都走它。
func ListedAsUserEntry(list []string, relativePath string) bool {
	key, ok := NormalizeRelPath(relativePath)
	if !ok {
		return false
	}
	for _, raw := range list {
		extra := analyzePath(raw)
		if !extra.safe {
			continue // 非法条目(含 '..'/绝对路径)不可能命中已过安全闸的 key
		}
		if extra.key == key || underDir(key, extra.key) {
			return true
		}
	}
	return false
}

func hasExplicitDescendant(list []string, dir string) bool {
	for _, raw := range list {
		entry := analyzePath(raw)
		if entry.safe && entry.key != dir && underDir(entry.key, dir) {
			return true
		}
	}
	return false
}

// gateExclusion 判定"开关关着且命中该组"(桌面端 core/CCGSLBackupFilter.cpp:342-368)。
// 顺序照 SPEC 11:186-187 的字段序(worlds/mods/plugins/config/libraries/versions/coreJar),
// 这样多个开关同时关掉时显示的原因稳定可预期。返回空串 = 没命中。
func gateExclusion(key string, isDir bool, sel Selection) string {
	if !sel.IncludeWorlds && firstSegmentStartsWith(key, "world") {
		return "world*(未勾选「世界存档」;SPEC 6:122)"
	}
	if !sel.IncludeMods && underDir(key, "mods") {
		return "mods/(未勾选「模组」;SPEC 6:122)"
	}
	if !sel.IncludePlugins && underDir(key, "plugins") {
		return "plugins/(未勾选「插件」;SPEC 6:122)"
	}
	if !sel.IncludeConfig && underDir(key, "config") {
		return "config/(未勾选「服务器配置」;SPEC 6:122)"
	}
	if !sel.IncludeLibraries && underDir(key, "libraries") {
		return "libraries/(未勾选「依赖库」;默认不含,可从 Maven 重新拉取;SPEC 6:122)"
	}
	if !sel.IncludeVersions && underDir(key, "versions") {
		return "versions/(未勾选「核心版本文件」;默认不含,可重新下载;SPEC 6:122)"
	}
	// 核心 jar = 服务器根目录下的 *.jar。isDir 在这里唯一起作用:
	// 同名目录不是 jar 文件,不该被这条吞掉。
	if !sel.IncludeCoreJar && !isDir && isRootJar(key) {
		return "核心 jar *.jar(未勾选「核心 jar」;只指服务器根目录那一个;SPEC 6:122)"
	}
	return ""
}

// DecideEntry 判定一个条目(相对路径 + 是文件还是目录)进不进备份。
//
// 判定优先级(高 → 低,顺序即实现顺序;桌面端 decideEntry
// core/CCGSLBackupFilter.cpp:374-428 + §C-7 的收紧):
//
//  0. 安全闸:不是「安全的相对路径」⇒ 排除。任何开关/白名单都翻不动这条。
//  1. sel.ExtraExcludes 命中 ⇒ 排除(用户显式排除优先于用户显式包含)。
//  2. 13 条内置排除 ⇒ 排除。**这一条不可被用户包含清单覆盖**(§C-7)。
//  3. sel.ExtraIncludes 命中 ⇒ 包含(能盖第 4 步的开关,盖不动第 2 步)。
//  4. 对应开关关着 ⇒ 排除。
//  5. 其余 ⇒ 包含(SPEC 6:117「默认 = 整个服务器目录」)。
//
// 按组开关排除的目录仍可通往显式包含的后代。扫描器仍逐项判定，且不记录此目录。
func DecideEntry(relativePath string, isDir bool, sel Selection) Decision {
	in := analyzePath(relativePath)
	if !in.safe {
		return Decision{Include: false, Reason: ReasonUnsafePath}
	}
	key := in.key

	if ListedAsUserEntry(sel.ExtraExcludes, key) {
		return Decision{Include: false, Reason: ReasonUserExclude}
	}

	builtin := builtinExclusionRule(key, sel.IncludeRunningData)
	included := ListedAsUserEntry(sel.ExtraIncludes, key)

	if sel.UploadMode == UploadSmart && !included && !(isDir && hasExplicitDescendant(sel.ExtraIncludes, key)) {
		return Decision{Include: false, Reason: "智能备份不包含此项"}
	}

	if included {
		if builtin != nil {
			// 原因串仍是命中的那条内置规则的原文(以规则形状开头)——
			// 不另起一句,否则 UI/自测的「原因以规则形状开头」这条约定会破。
			return Decision{Include: false, Reason: builtin.Reason, RulePattern: builtin.Pattern}
		}
		return Decision{Include: true, Reason: ReasonUserInclude}
	}

	if builtin != nil {
		return Decision{Include: false, Reason: builtin.Reason, RulePattern: builtin.Pattern}
	}

	if reason := gateExclusion(key, isDir, sel); reason != "" {
		return Decision{Reason: reason, traverseOnly: isDir && hasExplicitDescendant(sel.ExtraIncludes, key)}
	}
	return Decision{Include: true, Reason: ReasonDefaultInclude}
}

// FilterSummary 生成一行的可读摘要(桌面端 filterSummary 的**逐字**格式;
// UI 与自测读同一句,B1 §5.0)。
func FilterSummary(sel Selection) string {
	var b strings.Builder
	b.WriteString("云存档备份内容:世界存档=")
	b.WriteString(onOff(sel.IncludeWorlds))
	b.WriteString(" 模组=")
	b.WriteString(onOff(sel.IncludeMods))
	b.WriteString(" 插件=")
	b.WriteString(onOff(sel.IncludePlugins))
	b.WriteString(" 服务器配置=")
	b.WriteString(onOff(sel.IncludeConfig))
	b.WriteString(" 依赖库=")
	b.WriteString(onOff(sel.IncludeLibraries))
	b.WriteString(" 核心版本=")
	b.WriteString(onOff(sel.IncludeVersions))
	b.WriteString(" 核心jar=")
	b.WriteString(onOff(sel.IncludeCoreJar))
	b.WriteString(" 运行中数据=")
	b.WriteString(onOff(sel.IncludeRunningData))

	b.WriteString(" | 排除 ")
	b.WriteString(strconv.Itoa(ExclusionRuleCount()))
	b.WriteString(" 类:")
	for i, r := range exclusionRules {
		if i != 0 {
			b.WriteString(", ")
		}
		b.WriteString(r.Pattern)
	}

	fmt.Fprintf(&b, " | 自定义 +%d/-%d", len(sel.ExtraIncludes), len(sel.ExtraExcludes))

	// SPEC 6:122 要求勾了「包含运行中的数据」时**提示可能不一致**;摘要自己带上这个提示,
	// UI 与自测读同一句话,不存在"UI 忘了提示"的可能。
	if sel.IncludeRunningData {
		b.WriteString(" | 警告:包含运行中数据(session.lock 等),恢复时可能不一致")
	} else {
		b.WriteString(" | 运行中数据已排除(session.lock 不打包)")
	}
	return b.String()
}

func onOff(v bool) string {
	if v {
		return "开"
	}
	return "关"
}
