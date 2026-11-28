package cloudsave

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// 每服务器配置的**三层补齐**(桌面端 core/CCGSLConfigWhitelist.cpp:500-720 的 Go 形态)。
//
//	第 0 层 保持默认 KeepDefault:包内没有这一项(或本机已有可用值)⇒ 不猜、不问、不写。
//	第 1 层 自动补齐 AutoFill  :**只覆盖"能用本机既有事实或建目录完成"的项**,每项留审计
//	                            (补齐了什么 / 依据是什么 / 原值是什么)。
//	第 2 层 用户重映射 UserRemap:需要用户决定的项 ⇒ 出**启动前清单**,逐项确认/改写;
//	                            `NeedsUserDecision` 必须为真(**不许**静默按默认处理)。
//
// 硬边界(spec Σ.9):核心游戏文件(核心 jar / `libraries/` / `versions/`)**不在**这三层里 ——
// 只做响亮报告 + 交给面板既有的「服务器安装/修复」流程,且**必须用户显式触发**,
// **绝不静默下载**,也**不许承诺"可以直接启动"**。

// RestoreLayer 是三层里的哪一层。
type RestoreLayer int

const (
	// LayerKeepDefault = 第 0 层:保持默认(不猜、不问、不写)。
	LayerKeepDefault RestoreLayer = iota
	// LayerAutoFill = 第 1 层:自动补齐(本机既有事实/建目录;留审计)。
	LayerAutoFill
	// LayerUserRemap = 第 2 层:用户重映射(启动前清单逐项确认/改写)。
	LayerUserRemap
)

// RestoreLayerName 是层的用户可见名字(人话)。
func RestoreLayerName(l RestoreLayer) string {
	switch l {
	case LayerAutoFill:
		return "第 1 层·自动补齐"
	case LayerUserRemap:
		return "第 2 层·需要你决定"
	}
	return "第 0 层·保持默认"
}

// ConfigLocalFacts 是本机既有事实(调用方喂;本层**不碰文件系统** ⇒ 可判据化)。
//
// 「本机既有信息」就是这一份:自动补齐只允许用这里的事实或"建目录"来完成,
// **不许猜**(猜出来的路径比缺失更难查)。
type ConfigLocalFacts struct {
	// TargetName 是本次恢复的目标服务器名(用户显式选定/新建时必须先过 ValidateName)。
	TargetName string
	// TargetNameExplicit = 目标名是**用户显式选择**的(面板的恢复请求一定带目标名)⇒
	// 包内名字与本机不同时,用户的显式选择**就是**那个决定(记审计,不再拦一次)。
	TargetNameExplicit bool
	// TargetIsNew = 这次是"恢复为新服务器"。
	TargetIsNew bool
	// LocalValues 是本机这台服务器每服配置里**已有的值**(面板键 → 值)。
	LocalValues map[string]any
	// ExistingPaths 是本机已存在的路径(文件或目录;用于判定"包内路径本机能不能用")。
	ExistingPaths []string
	// RegisteredJavaPath 是面板全局设置里登记的**本机** JDK 路径(空 = 没有这个事实)。
	RegisteredJavaPath string
	// ServerDirExists / ServerConfigDirExists(建目录是第 1 层允许的动作)。
	ServerDirExists       bool
	ServerConfigDirExists bool
	// LocalServerID = 本机这台服务器的 server_id(Linux 面板没有这个键 ⇒ 恒空,
	// 但保留字段让"不新造 id"这条判定与桌面端同形可判)。
	LocalServerID string
}

// localValueOf 读本机已有值。"" = 本机没有这一项。
func (f ConfigLocalFacts) localValueOf(linuxKey string) string {
	if f.LocalValues == nil {
		return ""
	}
	v, ok := f.LocalValues[linuxKey]
	if !ok {
		return ""
	}
	return valueToText(v)
}

func (f ConfigLocalFacts) pathExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	for _, e := range f.ExistingPaths {
		if e == p {
			return true
		}
	}
	// 归一比较:反斜杠 → 正斜杠、去尾随分隔符。
	want := strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	for _, e := range f.ExistingPaths {
		if strings.TrimRight(strings.ReplaceAll(e, `\`, "/"), "/") == want {
			return true
		}
	}
	return false
}

// ConfigRestoreItem 是一项的三层判定结果。
type ConfigRestoreItem struct {
	// KeyPath 是桌面端点分键路径(计划行的稳定标识,与白名单表同一份键名)。
	KeyPath string
	// LinuxKey 是实际要写的面板键("" = 面板没有对应键 ⇒ 无处可写)。
	LinuxKey          string
	Layer             RestoreLayer
	NeedsUserDecision bool
	// WritesValue = 真会写盘(层 1 自动;层 2 用户确认后)。
	WritesValue bool
	// PackagedValue / LocalValue / ProposedValue 都是**值的文本形态**(审计可读)。
	PackagedValue string
	LocalValue    string
	ProposedValue string
	// PackagedAny 是包内原值(保持 JSON 类型;写盘时按面板键做类型归一)。
	PackagedAny any
	// ProposedAny 是**实际要写的值**(保持 JSON 类型)。
	//
	// 为什么要与 PackagedAny 分开:"自动补齐"有两种来源 ——
	//   ① 包内的可携带值 ⇒ 写包内那份(= PackagedAny);
	//   ② **本机既有事实**(例如全局设置里登记的 JDK)⇒ 写的必须是与本机事实上致的那份,
	//      绝不能把包内那个**别的机器的路径**写进来(java_path 就是这一条)。
	ProposedAny any
	// Evidence:层 1 = 依据是什么;层 2 = 要用户决定什么。
	Evidence string
	// Decision = 用户在启动前清单上的最终决定(层 2;空 = 还没决定 ⇒ 闸门拦住启动)。
	Decision string
}

// ConfigRestorePlan 是三层的汇总计划。
type ConfigRestorePlan struct {
	Items          []ConfigRestoreItem
	AuditLines     []string // 层 1:自动补齐了什么(原值 → 新值 + 依据)
	ChecklistLines []string // 层 2:需要用户确认的项
	RejectedKeys   []string // 包内出现**非白名单**键 ⇒ 拒绝落地并响亮(键名级)
	SecretKeys     []string // 命中凭据形状的键 ⇒ fail-closed
}

// NeedsUserChecklist 是否还有需要用户确认的事项。
func (p ConfigRestorePlan) NeedsUserChecklist() bool { return len(p.ChecklistLines) > 0 }

// UndecidedCount 是还没决定的层 2 项数(启动闸门读它)。
func (p ConfigRestorePlan) UndecidedCount() int {
	n := 0
	for _, it := range p.Items {
		if it.Layer == LayerUserRemap && it.NeedsUserDecision && strings.TrimSpace(it.Decision) == "" {
			n++
		}
	}
	return n
}

// Find 按桌面端点分键路径取一项。
func (p ConfigRestorePlan) Find(keyPath string) (ConfigRestoreItem, bool) {
	for _, it := range p.Items {
		if it.KeyPath == keyPath {
			return it, true
		}
	}
	return ConfigRestoreItem{}, false
}

// packagedLookup 在包内配置里按两种形状找一项:"面板键" 与 "桌面端点分路径"。
func packagedLookup(packaged map[string]any, rule ConfigKeyRule) (any, bool) {
	if rule.KeyPath != "" && !strings.Contains(rule.KeyPath, ".") {
		if v, ok := packaged[rule.KeyPath]; ok {
			return v, true
		}
	}
	if rule.LinuxKey != "" {
		if v, ok := packaged[rule.LinuxKey]; ok {
			return v, true
		}
	}
	if rule.KeyPath == "" {
		return nil, false
	}
	dot := strings.Index(rule.KeyPath, ".")
	if dot < 0 {
		v, ok := packaged[rule.KeyPath]
		return v, ok
	}
	head, tail := rule.KeyPath[:dot], rule.KeyPath[dot+1:]
	sub, ok := packaged[head].(map[string]any)
	if !ok {
		return nil, false
	}
	v, ok := sub[tail]
	return v, ok
}

// PlanConfigRestore 把"包内投影 + 本机事实"分派成三层计划。
//
// 判定顺序与桌面端一致:
//  1. 先拒绝包内出现的**非白名单键**(白名单在恢复侧**再执行一遍**,防御纵深);
//  2. 再按"需要用户决定的键"→ 逐项特判(name / server_id / external_dir / java_path /
//     改名记账 / 停止指令 / 备份内容选择);
//  3. 其余白名单键都是"与本机无关的可携带值" ⇒ 包内有就第 1 层直接落地(留审计),
//     包内没有就第 0 层保持默认。
func PlanConfigRestore(packaged map[string]any, facts ConfigLocalFacts, table ConfigKeyTable) ConfigRestorePlan {
	var plan ConfigRestorePlan
	// ① 白名单在恢复侧再执行一遍:非白名单键 ⇒ 拒绝落地 + 响亮(键名级,不回显值)。
	for _, key := range sortedKeys(packaged) {
		if key == "extra_data" {
			sub, ok := packaged[key].(map[string]any)
			if !ok {
				plan.RejectedKeys = append(plan.RejectedKeys, key+"(不是对象)")
				continue
			}
			for _, sk := range sortedKeys(sub) {
				path := "extra_data." + sk
				if rule := table.Decision(path); rule.Decision != ConfigKeyBackUp {
					plan.RejectedKeys = append(plan.RejectedKeys, path)
				}
			}
			continue
		}
		rule, found := table.RuleForLinuxKey(key)
		if !found {
			rule = table.Decision(key)
		}
		if rule.Decision != ConfigKeyBackUp {
			plan.RejectedKeys = append(plan.RejectedKeys, key)
		}
	}
	// ② 逐行分派(表序 = 计划行序,稳定)。
	for _, rule := range table.Rules() {
		packagedAny, present := packagedLookup(packaged, rule)
		item := ConfigRestoreItem{
			KeyPath:       rule.KeyPath,
			LinuxKey:      rule.LinuxKey,
			PackagedAny:   packagedAny,
			PackagedValue: valueToTextOrEmpty(packagedAny, present),
		}
		if rule.LinuxKey != "" {
			item.LocalValue = facts.localValueOf(rule.LinuxKey)
		}
		decideConfigItem(&item, rule, facts, present)
		plan.Items = append(plan.Items, item)
		if item.Layer == LayerAutoFill && item.WritesValue {
			plan.AuditLines = append(plan.AuditLines, auditLineFor(item))
		}
		if item.Layer == LayerUserRemap && item.NeedsUserDecision {
			plan.ChecklistLines = append(plan.ChecklistLines, checklistLineFor(item))
		}
	}
	return plan
}

func auditLineFor(item ConfigRestoreItem) string {
	target := item.ProposedValue
	from := item.PackagedValue
	if from == "" {
		from = "无"
	}
	if item.LinuxKey == "" {
		return item.KeyPath + ":" + item.Evidence + "(包内原值:" + from + ";面板无对应键 ⇒ 不落盘)"
	}
	return item.LinuxKey + ":" + item.Evidence + "(包内原值:" + from + " → " + target + ")"
}

func checklistLineFor(item ConfigRestoreItem) string {
	s := item.KeyPath + ":" + item.Evidence
	if item.ProposedValue != "" {
		s += "(建议值:" + item.ProposedValue + ")"
	}
	return s
}

// decideConfigItem 是"该项该走哪层"的**单一判定**(planner 与 checker 都走它)。
func decideConfigItem(item *ConfigRestoreItem, rule ConfigKeyRule, facts ConfigLocalFacts, present bool) {
	switch rule.KeyPath {
	case "java_path":
		// 包内**从来不带** java_path(白名单 NeverBackUp):本机能用就保持,补不出来就问。
		// ⚠ 第一条分支只看**本机这台服务器已配的** java_path(桌面端 facts.localJavaPath 同口径);
		// 全局登记的那个 JDK 走第二条分支(第 1 层自动补齐 + 审计),不要把两件事混成一件。
		if local := item.LocalValue; local != "" && facts.pathExists(local) {
			item.Layer = LayerKeepDefault
			item.ProposedValue = local
			item.Evidence = "包内没有这一项,本机已有可用 JDK ⇒ 保持默认(不写)"
			return
		}
		if facts.RegisteredJavaPath != "" {
			item.Layer = LayerAutoFill
			item.WritesValue = true
			item.LinuxKey = rule.LinuxKey
			item.ProposedValue = facts.RegisteredJavaPath
			// 写的是**本机**登记的那个 JDK 路径;包内那个(别的机器的)一个字都不写。
			item.ProposedAny = facts.RegisteredJavaPath
			item.Evidence = "面板全局设置里登记的 JDK:" + facts.RegisteredJavaPath +
				"(包内原值:无 —— 白名单不带机器相关路径)⇒ 自动补齐"
			return
		}
		item.Layer = LayerUserRemap
		item.NeedsUserDecision = true
		item.Evidence = "本机没有可用 JDK,也没有登记过 ⇒ 请你选一个(或保持默认)"
		return
	case "extra_data.external_dir":
		if present && item.PackagedValue != "" {
			if facts.pathExists(item.PackagedValue) {
				item.Layer = LayerAutoFill
				item.WritesValue = true
				item.ProposedValue = item.PackagedValue
				item.ProposedAny = item.PackagedAny // 本机确实有这个目录 ⇒ 包内那份可用
				item.Evidence = "本机已存在这个目录(同一台机器/同一目录)⇒ 原值可用"
				return
			}
			item.Layer = LayerUserRemap
			item.NeedsUserDecision = true
			item.ProposedValue = item.PackagedValue
			item.Evidence = "外部目录是**机器相关路径**,本机不存在 " + item.PackagedValue +
				" ⇒ 请你重新映射到本机目录(或保持默认)"
			return
		}
		if item.LocalValue != "" && facts.pathExists(item.LocalValue) {
			item.Layer = LayerKeepDefault
			item.ProposedValue = item.LocalValue
			item.Evidence = "本机已经是外部目录模式 ⇒ 保持默认(不写)"
			return
		}
		if !facts.ServerDirExists {
			item.Layer = LayerUserRemap
			item.NeedsUserDecision = true
			item.Evidence = "本机没有这台服务器的目录(新机器/新目录):请你决定恢复到哪里" +
				"(普通模式新建目录,或指到一个已有的服务器文件夹);跨设备未验证"
			return
		}
		item.Layer = LayerKeepDefault
		item.Evidence = "包内没有这一项,本机也不是外部目录模式 ⇒ 保持默认(不猜)"
		return
	case "name":
		if !present {
			item.Layer = LayerKeepDefault
			item.ProposedValue = facts.TargetName
			item.Evidence = "包内没有这一项 ⇒ 保持本机名字(不猜)"
			return
		}
		// 面板的恢复请求**一定**带目标名(UI 让用户选定/新建)⇒ 用户的显式选择**就是**
		// 那个决定;不再拿同一件事问第二遍(问两次只会让用户以为没生效)。
		if facts.TargetNameExplicit && facts.TargetName != "" && item.PackagedValue != facts.TargetName {
			item.Layer = LayerAutoFill
			item.WritesValue = true
			item.ProposedValue = facts.TargetName
			item.Evidence = "包内名字 " + item.PackagedValue + " 与本次目标名 " + facts.TargetName +
				" 不同 ⇒ 按你显式选定的目标名映射(不静默覆盖)"
			return
		}
		if item.LocalValue == "" || item.LocalValue == item.PackagedValue {
			item.Layer = LayerAutoFill
			item.WritesValue = true
			item.ProposedValue = firstNonEmptyStr(item.PackagedValue, facts.TargetName)
			item.Evidence = "本机目标服务器名与包内一致(或本机还没有名字)⇒ 原值落地"
			return
		}
		item.Layer = LayerUserRemap
		item.NeedsUserDecision = true
		item.ProposedValue = item.PackagedValue
		item.Evidence = "包内名字 " + item.PackagedValue + " 与本机目标名 " + item.LocalValue +
			" 不同 ⇒ 请你决定是否改名/映射"
		return
	case "extra_data.server_id":
		if !present || item.PackagedValue == "" {
			item.Layer = LayerKeepDefault
			item.Evidence = "包内没登记 server_id ⇒ 不写(**不新造 id**)"
			return
		}
		if facts.LocalServerID == "" {
			item.Layer = LayerKeepDefault
			item.ProposedValue = item.PackagedValue
			item.Evidence = "面板的每服配置没有 server_id 键 ⇒ 只记审计、不落盘(**不新造 id**)"
			return
		}
		if facts.LocalServerID == item.PackagedValue {
			item.Layer = LayerKeepDefault
			item.ProposedValue = item.PackagedValue
			item.Evidence = "本机 server_id 与包内一致 ⇒ 已经一致,不写"
			return
		}
		item.Layer = LayerUserRemap
		item.NeedsUserDecision = true
		item.ProposedValue = item.PackagedValue
		item.Evidence = "包内 server_id 与本机登记的不同 ⇒ 这可能不是同一台服务器,请你确认"
		return
	case "extra_data.server_names":
		if !present {
			item.Layer = LayerKeepDefault
			item.Evidence = "包内没有这一项 ⇒ 保持本机的改名记账(白名单从不带它)"
			return
		}
		item.Layer = LayerKeepDefault
		item.ProposedValue = item.PackagedValue
		item.Evidence = "改名记账是本机目录现状(面板没有这个键)⇒ 只记审计、不落地"
		return
	case "extra_data.stop_command":
		if !present {
			item.Layer = LayerKeepDefault
			item.Evidence = "包内没有这一项 ⇒ 保持默认(由本机启动流程按核心事实重推)"
			return
		}
		item.Layer = LayerUserRemap
		item.NeedsUserDecision = true
		item.ProposedValue = item.PackagedValue
		item.Evidence = "停止指令会影响服务器怎么被停 ⇒ 请你确认(默认由本机启动流程按核心事实重推)"
		return
	case "extra_data.backup_content":
		if !present {
			item.Layer = LayerKeepDefault
			item.Evidence = "包内没有这一项(旧包)⇒ 保持本机的备份内容选择"
			return
		}
		item.Layer = LayerKeepDefault
		item.ProposedValue = item.PackagedValue
		item.Evidence = "恢复不覆盖本机的备份内容选择(它按服务器记在每服配置的 " +
			BackupContentKeyPath + ",由用户在云存档页维护)⇒ 只记审计、不落盘"
		return
	case "first_start_time":
		// 本机计时(第一次启动时刻):换机器无意义,**不参与三层分派**。
		item.Layer = LayerKeepDefault
		item.Evidence = "本机计时(第一次启动时刻):与机器绑定 ⇒ 保持默认(不写)"
		return
	}
	// 其余白名单键都是"与本机无关的可携带值" ⇒ 包内有就第 1 层直接落地(留审计)。
	if !present {
		item.Layer = LayerKeepDefault
		item.Evidence = "包内没有这一项 ⇒ 保持本机默认值(不猜)"
		return
	}
	if rule.LinuxKey == "" {
		// 桌面端有、面板没有对应键(icon / extra_data.* 等):只记审计,不落盘。
		item.Layer = LayerKeepDefault
		item.ProposedValue = item.PackagedValue
		item.Evidence = "包内有这一项,但面板的每服配置没有对应键 ⇒ 只记审计、不落盘"
		return
	}
	item.Layer = LayerAutoFill
	item.WritesValue = true
	item.ProposedValue = item.PackagedValue
	item.Evidence = "与本机无关联的可携带值 ⇒ 直接落地(值不依赖本机既有事实)"
}

// CheckNoSilentDefaultForUserDecisions 是会红的断言:需要用户决定的项**不许**被静默
// 按默认处理(凡 UserRemap ⇒ NeedsUserDecision=true 且必须有清单行)。
func CheckNoSilentDefaultForUserDecisions(plan ConfigRestorePlan, packaged map[string]any,
	facts ConfigLocalFacts, table ConfigKeyTable) string {
	for _, it := range plan.Items {
		rule := table.Decision(it.KeyPath)
		packagedAny, present := packagedLookup(packaged, rule)
		var probe ConfigRestoreItem
		probe.KeyPath = it.KeyPath
		probe.LinuxKey = it.LinuxKey
		probe.PackagedAny = packagedAny
		probe.PackagedValue = valueToTextOrEmpty(packagedAny, present)
		if it.LinuxKey != "" {
			probe.LocalValue = facts.localValueOf(it.LinuxKey)
		}
		decideConfigItem(&probe, rule, facts, present)
		if probe.Layer == LayerUserRemap && probe.NeedsUserDecision {
			if it.Layer != LayerUserRemap || !it.NeedsUserDecision {
				return "需要用户决定的项被静默处理了:" + it.KeyPath + "(应为 " +
					RestoreLayerName(LayerUserRemap) + ")"
			}
			found := false
			for _, line := range plan.ChecklistLines {
				if strings.HasPrefix(line, it.KeyPath+":") {
					found = true
					break
				}
			}
			if !found {
				return "需要用户决定的项没有出现在启动前清单里:" + it.KeyPath
			}
		}
	}
	return ""
}

// ConfigWrites 是三层计划折成的落盘动作。
type ConfigWrites struct {
	// NewServerValues 是"新建服务器"时随 Create 一起写进去的值(面板键 → 值)。
	NewServerValues map[string]any
	// ExistingServerValues 是"改已有服务器记录"时要写回的值(面板键 → 值)。
	ExistingServerValues map[string]any
	// Applied 是真正落地的项(键名级,审计用)。
	Applied []string
	// Skipped 是没落地的项(键名级 + 原因,响亮——**不许**写"已补齐"却什么都没写)。
	Skipped []string
}

// ConfigWritesFromPlan 把三层计划折成落盘动作。
//
//   - 只有 Layer==AutoFill && WritesValue 且 LinuxKey 非空的项才**真的**写;
//   - 层 2 的项只有 `Decisions[keyPath]` 给了值(用户在启动前清单上确认/改写)才写;
//   - `newServer=true` 时值走 NewServerValues(随 Create 一次写完),
//     否则走 ExistingServerValues(改记录)。
//
// decisions 是"用户在清单上逐项确认/改写"的结果(键路径 → 值文本);空串表示
// 用户明确选择"保持默认"(不写)。**用户的显式决定优先于第 1 层的自动补齐**
// (第 0 层的"保持默认"不接受覆盖 —— 那本来就是"不写"),且只有**计划里已有的键路径**
// 才可能被写(计划外的键一律忽略 ⇒ 不能借 decisions 塞入非白名单键)。
func ConfigWritesFromPlan(plan ConfigRestorePlan, decisions map[string]string, newServer bool) ConfigWrites {
	out := ConfigWrites{NewServerValues: map[string]any{}, ExistingServerValues: map[string]any{}}
	for _, it := range plan.Items {
		// 用户在这次恢复的启动前清单/确认页上**显式**给的值优先(键路径必须命中计划里的一项;
		// 计划外的键永远不会被写)。第 0 层(保持默认)不接受覆盖 —— 那是"不写"的意思。
		if it.Layer != LayerKeepDefault && it.LinuxKey != "" {
			if dec, ok := decisions[it.KeyPath]; ok {
				dec = strings.TrimSpace(dec)
				if dec == "" {
					out.Skipped = append(out.Skipped, it.KeyPath+"(用户选择保持默认 ⇒ 不写)")
					continue
				}
				if newServer {
					out.NewServerValues[it.LinuxKey] = dec
				} else {
					out.ExistingServerValues[it.LinuxKey] = dec
				}
				out.Applied = append(out.Applied, it.LinuxKey)
				continue
			}
		}
		write := false
		var chosen any
		switch it.Layer {
		case LayerAutoFill:
			if it.WritesValue && it.LinuxKey != "" {
				chosen, write = it.ProposedAny, true
				if chosen == nil {
					chosen = it.PackagedAny // 可携带值那一路:写的就是包内原值
				}
				if chosen == nil {
					chosen = it.ProposedValue
				}
			}
		case LayerUserRemap:
			if !it.NeedsUserDecision || it.LinuxKey == "" {
				continue
			}
			dec, ok := decisions[it.KeyPath]
			if !ok {
				out.Skipped = append(out.Skipped,
					it.KeyPath+"(还没决定 ⇒ 不写;启动前清单上逐项确认/改写)")
				continue
			}
			dec = strings.TrimSpace(dec)
			if dec == "" {
				out.Skipped = append(out.Skipped, it.KeyPath+"(用户选择保持默认 ⇒ 不写)")
				continue
			}
			chosen, write = dec, true
		default:
			continue
		}
		if !write {
			continue
		}
		if newServer {
			out.NewServerValues[it.LinuxKey] = chosen
		} else {
			out.ExistingServerValues[it.LinuxKey] = chosen
		}
		out.Applied = append(out.Applied, it.LinuxKey)
	}
	sort.Strings(out.Applied)
	sort.Strings(out.Skipped)
	return out
}

// ---------------------------------------------------------------------------
// 硬边界:核心游戏文件
// ---------------------------------------------------------------------------

// CoreGameFileHandoff 是"缺核心文件"的响亮报告 + 交接契约(桌面端 buildCoreFileHandoff)。
type CoreGameFileHandoff struct {
	Needed   bool
	Missing  []string
	Headline string
	// ActionLabel / NextStep 是交接入口的文案与下一步。
	ActionLabel string
	NextStep    string
	// 五条契约(缺一条判据就红)。
	RequiresExplicitUserTrigger bool
	VisibleAndCancellable       bool
	PreConfirmList              bool
	SilentDownload              bool // 恒 false:绝不静默下载
	ClaimsDirectStart           bool // 恒 false:不许承诺"可以直接启动"
	CrossDeviceUnverified       bool // 跨设备**未验证**(不许升格)
}

// ExistingInstallRepairFlowName 是面板既有安装/修复流程的名字(单一来源)。
func ExistingInstallRepairFlowName() string { return "服务器安装/修复" }

// CoreFileHandoffActionLabel 是交接入口的按钮文案(单一来源)。
func CoreFileHandoffActionLabel() string {
	return "交给「" + ExistingInstallRepairFlowName() + "」流程补齐(由你显式触发)"
}

// BuildCoreGameFileHandoff 由"缺哪些核心文件"造交接说明(空列表 ⇒ Needed=false)。
func BuildCoreGameFileHandoff(missing []string, coreFileName string) CoreGameFileHandoff {
	h := CoreGameFileHandoff{}
	if len(missing) == 0 {
		return h
	}
	h.Needed = true
	h.Missing = append([]string(nil), missing...)
	h.Headline = "缺失的核心游戏文件:" + strings.Join(missing, "、") +
		" —— 核心游戏文件**不在**\"自动补齐\"范围内,面板不会自动下载或安装任何东西。"
	h.ActionLabel = CoreFileHandoffActionLabel()
	h.NextStep = "下一步:点上面的入口,用面板既有的「" + ExistingInstallRepairFlowName() +
		"」流程补齐;该流程可见、可取消,并会先给你一份预确认清单。在此之前服务器**起不来**(核心文件不在本地)。"
	if coreFileName != "" {
		h.NextStep += "本机核心文件名:" + coreFileName + "。"
	}
	h.RequiresExplicitUserTrigger = true
	h.VisibleAndCancellable = true
	h.PreConfirmList = true
	h.SilentDownload = false       // 恒 false:绝不静默下载
	h.ClaimsDirectStart = false    // 恒 false:不许承诺"可以直接启动"
	h.CrossDeviceUnverified = true // 跨设备**未验证**(不许升格)
	return h
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// valueToText 把 JSON 值折成可读文本(审计/清单行用;不含凭据)。
func valueToText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case json.Number:
		return t.String()
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			parts = append(parts, valueToText(item))
		}
		return strings.Join(parts, ",")
	case []string:
		return strings.Join(t, ",")
	default:
		return fmt.Sprint(t)
	}
}

func valueToTextOrEmpty(v any, present bool) string {
	if !present {
		return ""
	}
	return valueToText(v)
}

// PathExistsOnDisk 是给调用方(api 层)用的本机事实采集助手:把盘上真实存在的路径
// 补进 facts.ExistingPaths(数据面本身不碰文件系统;这是显式的便利函数)。
func PathExistsOnDisk(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}
