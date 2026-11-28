package cloudsave

import (
	"encoding/json"
	"sort"
	"strings"
)

// 每服务器「备份内容选择」:落盘形状 + 解析 + 两级兜底的**权威排序**(唯一实现)。
//
// 权威 = 桌面端 core/CCGSLBackupFilter.h:236-400(形状与合并)与
// core/CCGSLBackupFilter.cpp:1459-1830(读/判/写/迁移),落点见
// core/CCGSLBackupContentStore.h:1-140。
//
// **落点**:`serverconfig/<name>/CCGSLServerConfig.json` 的 `extra_data.backup_content`
// (桌面端逐字同位置)。为什么是这里(SPEC §B8.3 的三条代码事实):
//  1. 它天然是「每服务器」的,而且**已经在备份范围内**(serverconfig 树)⇒ 选择自己会随
//     备份上云,换设备后自动回来;
//  2. `extra_data` 是自由 JSON 对象,面板的每服配置对它整体透传 ⇒ 加一个键不用改任何
//     序列化代码;
//  3. 不会被别的写者冲掉 —— 但**有一条不变量**:任何写每服配置的路径都必须"读 → 改 → 写",
//     不许从零构造(那会整份替换 extra_data,用户的选择与其它键一起丢)。
//
// **权威排序**(§B8.6,唯一实现在 ResolveSelection):
//
//	① `extra_data.backup_content`(该服务器自己的意见,**权威**)
//	② 旧全局选择(`auto.sel`;**只在 ① 缺失或形状坏时兜底**)
//	③ 契约默认值(SPEC 第 11 节的冻结值;**不是「全不选」**)
//
// 三条硬语义:
//   - **缺字段不是「全不选」**:读不到 backup_content 时 Present=false,调用方必须走兜底;
//   - **形状坏 = 只读**:Present=true 但 WellFormed=false ⇒ 可按兜底跑,但**绝不回写覆盖**
//     (留着原文给人查,也绝不把看不懂的选择静默替换掉);
//   - **空值不写键**:migratedFrom / updatedAt 为空 ⇒ 不写那个键(两次迁移字节相同,幂等可验)。

const (
	// ExtraDataKey 是每服配置里那个自由 JSON 对象(面板键名,与桌面端逐字一致)。
	ExtraDataKey = "extra_data"
	// BackupContentKey 是 extra_data 下的一级键(桌面端 kBackupContentKey)。
	BackupContentKey = "backup_content"
	// BackupContentKeyPath 是**桌面端点分键路径**(白名单表按它查判定)。
	BackupContentKeyPath = ExtraDataKey + "." + BackupContentKey
	// BackupContentVersion 是 backup_content 的版本(桌面端 kBackupContentVersion)。
	BackupContentVersion = 1
	// BackupContentModeDirs 是目录模式(不认识的 mode 也按它处理:前向兼容)。
	BackupContentModeDirs = "dirs"
	// BackupContentMigratedFromAutoSel 是一次性迁移标记(§C-6:只在 backup_content 缺失时迁移)。
	BackupContentMigratedFromAutoSel = "auto.sel"
)

// BackupContent 是一次读的结果(桌面端 struct BackupContent 的 Go 形态)。
type BackupContent struct {
	// Present=false 表示"json 里没有这一项" —— 调用方必须走兜底默认值,绝不是"全不选"。
	Present bool
	// WellFormed=false ⇒ 形状坏:可按兜底判定,但**不许回写覆盖**。
	WellFormed bool
	Version    int
	Mode       string
	Include    []string
	Exclude    []string
	// HasSwitches=true 时 Switches 是**权威**(迁移产物与面板写入都带它);
	// false 时开关走目录模式基线(见 DirModeSwitchBaseline)。
	HasSwitches  bool
	Switches     Selection
	MigratedFrom string
	UpdatedAt    string
	// Raw 是原文对象:未认识的键原样留着,回写时以它为基础(不做"只认这几个键"的解析器)。
	Raw map[string]any
}

// BackupContentShapeError 是形状损坏的原因串前缀(桌面端 shapeErrorText 逐字)。
func BackupContentShapeError(what string) string {
	return "extra_data.backup_content 形状损坏(" + what + "):已按兜底判定,且不回写覆盖"
}

// DirModeSwitchBaseline 是 dirs 模式的开关基线(桌面端 dirsModeSwitchBaseline):
// **只有 includeWorlds 保持 true**,其余可选组一律关。
//
// 为什么不能沿用契约默认值(桌面端已核对的偏离,照抄理由):目录模式下用户勾的 world/
// 必须进来,而 level-name 缺口机制按 includeWorlds 决定往 include 还是 extraExcludes 里塞
// 世界目录;若 includeMods/plugins/config 保持 true,没勾的 config/ 等会从"第 5 步默认包含"
// 漏进包里 —— 与"只备份我勾的那些"正面冲突。
func DirModeSwitchBaseline() Selection {
	sel := ContractDefaultSelection()
	sel.IncludeMods = false
	sel.IncludePlugins = false
	sel.IncludeConfig = false
	return sel
}

// ReadBackupContent 读 extra_data 下的 backup_content(桌面端 readBackupContent)。
// 返回的 error 串非空 ⇒ 形状坏(调用方要显示出来),且**不许回写**。
func ReadBackupContent(extraData map[string]any) (BackupContent, string) {
	out := BackupContent{Version: BackupContentVersion, Mode: BackupContentModeDirs}
	if extraData == nil {
		return out, ""
	}
	rawAny, ok := extraData[BackupContentKey]
	if !ok {
		return out, "" // 缺这一项 = "这台服务器还没有自己的意见" ⇒ Present=false
	}
	raw, isObj := rawAny.(map[string]any)
	if !isObj {
		// 键在、值形状不对:Present 仍然为 true —— "有内容但坏了",
		// 不许当成"没有这一项"(否则迁移会把看不懂的选择静默覆盖掉)。
		out.Present, out.WellFormed = true, false
		return out, BackupContentShapeError("不是对象")
	}
	out.Present, out.WellFormed = true, true
	out.Raw = raw // 未认识的键原样留着:回写时以它为基础
	if n := intFromJSON(raw["version"]); n != 0 {
		out.Version = n
	}
	if s := stringFromJSON(raw["mode"]); s != "" {
		out.Mode = s
	} else {
		out.Mode = BackupContentModeDirs // 前向兼容:缺失/不认识的 mode 都当目录模式
	}
	out.MigratedFrom = stringFromJSON(raw["migratedFrom"])
	out.UpdatedAt = stringFromJSON(raw["updatedAt"])

	malformed := false
	if v, ok := raw["include"]; ok {
		list, isArr, bad := stringListOf(v)
		out.Include = list
		malformed = malformed || bad || !isArr
	}
	if v, ok := raw["exclude"]; ok {
		list, isArr, bad := stringListOf(v)
		out.Exclude = list
		malformed = malformed || bad || !isArr
	}
	if v, ok := raw["switches"]; ok {
		sw, isObj := switchMapOf(v)
		if !isObj {
			malformed = true
		} else {
			// 缺的键用**契约默认值**;非布尔的键 ⇒ 形状坏(桌面端同口径)。
			out.HasSwitches = true
			out.Switches = ContractDefaultSelection()
			for _, key := range SwitchKeys {
				val, present := sw[key]
				if !present {
					continue
				}
				b, isBool := val.(bool)
				if !isBool {
					malformed = true
					continue
				}
				setSwitchKey(&out.Switches, key, b)
			}
		}
	}
	if malformed {
		out.WellFormed = false
		return out, BackupContentShapeError("include/exclude/switches 的类型不对")
	}
	return out, ""
}

// ReadBackupContentFromServerConfig 读整份每服配置(extra_data 缺失/不是对象 ⇒ Present=false)。
func ReadBackupContentFromServerConfig(serverConfig map[string]any) (BackupContent, string) {
	if serverConfig == nil {
		return BackupContent{Version: BackupContentVersion, Mode: BackupContentModeDirs}, ""
	}
	extra, ok := serverConfig[ExtraDataKey].(map[string]any)
	if !ok {
		return BackupContent{Version: BackupContentVersion, Mode: BackupContentModeDirs}, ""
	}
	return ReadBackupContent(extra)
}

// SelectionFromBackupContent 把内容折成"直接喂 DecideEntry"的那一份选择
// (桌面端 selectionFromBackupContent,**唯一实现**,§B8.5 的合并)。
//
// ⚠ Present=false(没有这一项)⇒ 返回**契约默认值**,不是"全不选":任何调用方都不可能
// 因为"忘了判 Present"把用户的选择清成空。
func SelectionFromBackupContent(c BackupContent) Selection {
	if !c.Present {
		return ContractDefaultSelection()
	}
	sel := DirModeSwitchBaseline()
	if c.HasSwitches {
		sel = c.Switches.Clone()
	}
	sel.ExtraIncludes = append([]string(nil), c.Include...)
	sel.ExtraExcludes = append([]string(nil), c.Exclude...)
	if sel.ExtraIncludes == nil {
		sel.ExtraIncludes = []string{}
	}
	if sel.ExtraExcludes == nil {
		sel.ExtraExcludes = []string{}
	}
	return sel
}

// BackupContentToJSON 序列化这一项(桌面端 backupContentToJson):
// 未认识的键原样保留;switches 只在 HasSwitches 时写;migratedFrom/updatedAt 为空**不写键**。
func BackupContentToJSON(c BackupContent) map[string]any {
	out := map[string]any{}
	for k, v := range c.Raw {
		out[k] = v
	}
	version := c.Version
	if version == 0 {
		version = BackupContentVersion
	}
	mode := c.Mode
	if mode == "" {
		mode = BackupContentModeDirs
	}
	out["version"] = version
	out["mode"] = mode
	out["include"] = cloneStrings(c.Include)
	out["exclude"] = cloneStrings(c.Exclude)
	if c.HasSwitches {
		out["switches"] = SwitchSnapshot(c.Switches)
	} else {
		delete(out, "switches")
	}
	if c.MigratedFrom == "" {
		delete(out, "migratedFrom")
	} else {
		out["migratedFrom"] = c.MigratedFrom
	}
	if c.UpdatedAt == "" {
		delete(out, "updatedAt")
	} else {
		out["updatedAt"] = c.UpdatedAt
	}
	return out
}

// BackupContentForSelection 把一份选择折成 **BackupContent 结构体**(落盘/迁移/清单投影共用):
// switches 原样带上 —— 它是**权威**:展开成 include/exclude 表达不了两件事
// (① 根 `*.jar` 是通配而用户清单不支持通配;② 开关为"关"时展开只能靠"不加进 include"
// 来表达)。include 里的世界目录家族是给目录树 UI 读的**可读投影**。
//
// worldDirs 为空 ⇒ 用 Minecraft 默认的 {world, world_nether, world_the_end}(桌面端同口径)。
// migratedFrom 为空 ⇒ 不写那个键(面板显式写入的选择不是"迁移")。
func BackupContentForSelection(sel Selection, worldDirs []string, migratedFrom string) BackupContent {
	content := BackupContent{
		Present:      true,
		WellFormed:   true,
		Version:      BackupContentVersion,
		Mode:         BackupContentModeDirs,
		HasSwitches:  true,
		Switches:     sel.Clone(),
		MigratedFrom: migratedFrom,
	}
	include := append([]string(nil), sel.ExtraIncludes...)
	if sel.IncludeWorlds {
		// level-name 缺口补判:世界目录家族塞进 include(桌面端 applyWorldNameGap 同形)。
		dirs := worldDirs
		if len(dirs) == 0 {
			dirs = WorldDirNames(DefaultLevelName)
		}
		for _, d := range dirs {
			include = pushUniqueString(include, d)
		}
	}
	content.Include = include
	content.Exclude = append([]string(nil), sel.ExtraExcludes...)
	return content
}

// BackupContentFromSelection 是上面的 JSON 形态(直接落进每服配置的那一份)。
func BackupContentFromSelection(sel Selection, worldDirs []string, migratedFrom string) map[string]any {
	return BackupContentToJSON(BackupContentForSelection(sel, worldDirs, migratedFrom))
}

// ServerConfigFingerprintWithoutBackupContent 是「除 backup_content 外」的规范化 JSON
// (桌面端 serverConfigFingerprintWithoutBackupContent):两次调用相等 ⇒ 其余字段一字未变。
func ServerConfigFingerprintWithoutBackupContent(serverConfig map[string]any) string {
	copyCfg := make(map[string]any, len(serverConfig))
	for k, v := range serverConfig {
		if k == ExtraDataKey {
			if sub, ok := v.(map[string]any); ok {
				inner := make(map[string]any, len(sub))
				for sk, sv := range sub {
					if sk == BackupContentKey {
						continue
					}
					inner[sk] = sv
				}
				copyCfg[k] = inner
				continue
			}
		}
		copyCfg[k] = v
	}
	raw, err := json.Marshal(copyCfg) // Go 的 map 编码按键排序 ⇒ 键序归一
	if err != nil {
		return ""
	}
	return string(raw)
}

// ExtraDataPreserved 是"改配置不许丢 extra_data"的不变量(桌面端 extraDataPreserved,
// core/CCGSLBackupFilter.cpp:1593-1616):before 里的每个键在 after 里都必须在且相等;
// 返回 (ok, lost) —— lost 只含**键名**。
//
// ⚠ 与桌面端的一处**有意差异**(已在报告里点名):桌面端那份不比较"本次要改的那个键",
// 于是"第二次改选择"会被它自己判成违规(它给调用方的语义是"只许新增,不许修改");
// 本实现把"这次有意改动的键"作为可变参数排掉 —— 保留它真正要保护的东西
// (**extra_data 的其它键一个字都不许丢**),而不是把正常写入也判死。
func ExtraDataPreserved(before, after map[string]any, changedKeys ...string) (bool, string) {
	beforeExtra := extraDataOf(before)
	if len(beforeExtra) == 0 {
		return true, "" // 本来就没有 extra_data:没有可丢的东西
	}
	skip := map[string]bool{}
	for _, k := range changedKeys {
		skip[k] = true
	}
	afterExtra := extraDataOf(after)
	lost := []string{}
	for _, k := range sortedKeys(beforeExtra) {
		if skip[k] {
			continue // 本次有意改动的键:改了不算"丢"
		}
		v, ok := afterExtra[k]
		if !ok {
			lost = append(lost, k)
			continue
		}
		beforeJSON, _ := json.Marshal(beforeExtra[k])
		afterJSON, _ := json.Marshal(v)
		if string(beforeJSON) != string(afterJSON) {
			lost = append(lost, k)
		}
	}
	if len(lost) == 0 {
		return true, ""
	}
	return false, strings.Join(lost, ", ")
}

// ApplyBackupContentToServerConfig 是"读 → 改 → 写"的**纯 map 形态**(桌面端
// applyBackupContentToServerConfig):只改 extra_data.backup_content 这一项,
// extra_data 的其它键逐字不动。返回 true = 真的改了(false = 内容本来一致 ⇒ 不要落盘)。
func ApplyBackupContentToServerConfig(serverConfig map[string]any, content BackupContent) bool {
	if serverConfig == nil {
		return false
	}
	extra := extraDataOf(serverConfig)
	if extra == nil {
		extra = map[string]any{}
	}
	current, hasCurrent := extra[BackupContentKey]
	next := BackupContentToJSON(content)
	if hasCurrent {
		curJSON, _ := json.Marshal(current)
		nextJSON, _ := json.Marshal(next)
		if string(curJSON) == string(nextJSON) {
			return false // 幂等
		}
	}
	extra[BackupContentKey] = next
	serverConfig[ExtraDataKey] = extra
	return true
}

func extraDataOf(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}
	sub, _ := cfg[ExtraDataKey].(map[string]any)
	return sub
}

// ---------------------------------------------------------------------------
// 旧全局选择(auto.sel)与权威排序
// ---------------------------------------------------------------------------

// LegacySelectionState 是旧全局选择的状态(桌面端 LegacyAutoSelState)。
type LegacySelectionState int

const (
	// LegacySelMissing = 旧文件不存在(没有旧数据要迁)。
	LegacySelMissing LegacySelectionState = iota
	// LegacySelNoSelection = 文件在、根是对象,但没有 sel 对象(没有选择可迁)。
	LegacySelNoSelection
	// LegacySelUnreadable = 文件在但解析不了/形状坏 ⇒ **响亮**:不许用默认值覆盖任何每服配置。
	LegacySelUnreadable
	// LegacySelReadable = 有 sel:按它兜底(旧用户既有选择)。
	LegacySelReadable
)

// LegacyAutoSelectionOf 从本地历史(`<data>/CCGSL/cloud_backups.json`,桌面端字面位置)里
// 读旧全局选择:**auto.sel 优先,根级 sel 也认**(历史上手写/手工改过的文件)。
//
// 语义与桌面端 readLegacyAutoSelection 逐条一致:缺键用契约默认值、非字符串元素跳过 ——
// 兜底产物必须与"旧调度器当时读到的东西"逐条一致。
func LegacyAutoSelectionOf(h *BackupHistory) (Selection, LegacySelectionState, string) {
	if h == nil {
		return ContractDefaultSelection(), LegacySelMissing, ""
	}
	// 旧选择的位置:**auto.sel 优先,根级 sel 也认**(历史上有手写/手工改过的文件)。
	var selAny any
	found := false
	ownerName := "auto.sel"
	if v, ok := h.Auto["sel"]; ok {
		selAny, found = v, true
	}
	if !found {
		if raw, ok := h.Extra["sel"]; ok {
			var m any
			if json.Unmarshal(raw, &m) == nil {
				selAny, found, ownerName = m, true, "sel"
			} else {
				// 根级 sel 都解不开 ⇒ 与原文字节一起当成"坏"(响亮,不静默清空用户选择)。
				return ContractDefaultSelection(), LegacySelUnreadable,
					"旧云备份配置(CCGSL/cloud_backups.json)的 sel 解析失败"
			}
		}
	}
	if !found {
		// 文件在但没有 sel:旧调度器当时也是用契约默认值 ⇒ 无选择可迁。
		return ContractDefaultSelection(), LegacySelNoSelection, ""
	}
	selObj, isObj := selAny.(map[string]any)
	if !isObj {
		return ContractDefaultSelection(), LegacySelUnreadable,
			"旧云备份配置的 " + ownerName + " 不是对象"
	}
	sel := ContractDefaultSelection()
	// 8 开关:缺键用契约默认值、非布尔跳过(不因此判为坏 —— 与旧调度器读到的逐条一致)。
	for _, key := range SwitchKeys {
		if b, isBool := selObj[key].(bool); isBool {
			setSwitchKey(&sel, key, b)
		}
	}
	// 只有"确实是数组"才替换;非字符串元素跳过(与桌面端 readLegacyAutoSelection 一致)。
	if v, has := selObj["extraIncludes"]; has {
		if list, isArr, _ := stringListOf(v); isArr {
			sel.ExtraIncludes = list
		}
	}
	if v, has := selObj["extraExcludes"]; has {
		if list, isArr, _ := stringListOf(v); isArr {
			sel.ExtraExcludes = list
		}
	}
	if sel.ExtraIncludes == nil {
		sel.ExtraIncludes = []string{}
	}
	if sel.ExtraExcludes == nil {
		sel.ExtraExcludes = []string{}
	}
	return sel, LegacySelReadable, ""
}

// SelectionInputs 是一次"该用哪份选择"判定的全部输入(由调用方从面板读出来)。
type SelectionInputs struct {
	// ServerConfig 是 serverconfig/<name>/CCGSLServerConfig.json 的**原文对象**
	// (nil = 文件不存在/读不出来 ⇒ 第 ① 层视为"没有这一项")。
	ServerConfig map[string]any
	// Legacy 是旧全局选择(**只在 ① 缺失或形状坏时兜底**);nil = 那一层不存在。
	Legacy *Selection
	// LegacyState 说明 Legacy 的来源状态(只为把原因写清楚;判定的唯一依据是 Legacy 是否为 nil)。
	LegacyState LegacySelectionState
	// WorldDirs 是 level-name 家族(仅用于把旧选择迁成 content 时的**可读投影**;
	// 空 ⇒ 用 Minecraft 默认的三个目录名)。
	WorldDirs []string
}

// SelectionResolution 是一次判定的结果。
type SelectionResolution struct {
	// Selection 是**本次真正生效**的选择(直接喂 DecideEntry / 进清单的 selection 段)。
	Selection Selection
	// Source ∈ SourceBackupContent / SourceLegacyAutoSel / SourceContractDefaults。
	Source string
	// Content 是 backup_content 的**原文投影**(nil ⇒ 清单里不写 content 键)。
	Content map[string]any
	// ContentPresent/ContentCorrupt 把"有没有这一项 / 形状坏不坏"如实交出去
	// (形状坏 ⇒ 只读:**绝不回写覆盖**)。
	ContentPresent bool
	ContentCorrupt bool
	// NeedsPersist=true ⇒ 调用方可以按需把 Content 落进该服务器的每服配置(一次性迁移,§C-6)。
	NeedsPersist bool
	// Detail 是人话原因(形状坏/旧文件坏;不含任何值)。
	Detail string
}

// ResolveSelection 是**权威排序的唯一实现**:
//
//	① backup_content(present && wellFormed)⇒ SourceBackupContent
//	② 旧全局选择(可读)⇒ SourceLegacyAutoSel + 迁出 content(缺失 ⇒ NeedsPersist)
//	③ 契约默认值 ⇒ SourceContractDefaults(**不是「全不选」**)
func ResolveSelection(in SelectionInputs) SelectionResolution {
	out := SelectionResolution{Selection: ContractDefaultSelection(), Source: SourceContractDefaults}
	content, contentErr := ReadBackupContentFromServerConfig(in.ServerConfig)

	// ① 该服务器自己的选择 = 权威。用户改过之后**永远不会**被旧的全局选择覆盖回去。
	if content.Present && content.WellFormed {
		out.Selection = SelectionFromBackupContent(content)
		out.Source = SourceBackupContent
		out.Content = content.Raw
		out.ContentPresent = true
		return out
	}

	// ② 旧全局选择:只在 backup_content 缺失(旧用户没迁过)或形状坏时兜底。
	if in.Legacy != nil {
		corrupt := content.Present && !content.WellFormed
		// 迁出的 content 与桌面端 backupContentFromSelection 同形:
		// 8 开关原样带走(权威),include 是"用户清单 + 世界目录家族"的可读投影。
		migrated := BackupContentForSelection(in.Legacy.Clone(), in.WorldDirs,
			BackupContentMigratedFromAutoSel)
		out.Selection = SelectionFromBackupContent(migrated)
		out.Source = SourceLegacyAutoSel
		out.Content = BackupContentToJSON(migrated)
		out.ContentPresent = true
		// 缺失 ⇒ 一次性迁移(§C-6(a));**形状坏 ⇒ 不回写**(留着原文给人查)。
		out.NeedsPersist = !content.Present
		out.ContentCorrupt = corrupt
		if corrupt {
			out.Detail = contentErr
		} else if in.LegacyState == LegacySelUnreadable {
			out.Detail = "旧全局选择读不出来:已按兜底判定"
		}
		return out
	}

	// ③ 两层都不可用 ⇒ 契约默认值 + 响亮原因(不静默)。
	if content.Present && !content.WellFormed {
		out.ContentPresent, out.ContentCorrupt = true, true
		out.Detail = contentErr
		return out
	}
	// NoSelection/Missing 是**正常状态**(新装机器就是这样)⇒ 不喊;
	// 只有"文件在但坏了"才响亮(桌面端同口径:绝不静默清空用户选择)。
	if in.LegacyState == LegacySelUnreadable {
		out.Detail = "旧云备份配置(CCGSL/cloud_backups.json)读不出来:已按契约默认值判定,且不写任何每服配置"
	}
	return out
}

// SameSelection 判两份选择是否等价(开关 + 两张清单;**nil 与空切片等价**)。
// 用途:面板判"用户到底有没有给过全局选择"(全等于契约值 ⇒ 报契约默认值那一路)。
func SameSelection(a, b Selection) bool {
	if a.IncludeWorlds != b.IncludeWorlds || a.IncludeMods != b.IncludeMods ||
		a.IncludePlugins != b.IncludePlugins || a.IncludeConfig != b.IncludeConfig ||
		a.IncludeLibraries != b.IncludeLibraries || a.IncludeVersions != b.IncludeVersions ||
		a.IncludeCoreJar != b.IncludeCoreJar || a.IncludeRunningData != b.IncludeRunningData {
		return false
	}
	return sameStringSet(a.ExtraIncludes, b.ExtraIncludes) && sameStringSet(a.ExtraExcludes, b.ExtraExcludes)
}

func sameStringSet(a, b []string) bool {
	na, nb := normalizeStrings(a), normalizeStrings(b)
	if len(na) != len(nb) {
		return false
	}
	for i := range na {
		if na[i] != nb[i] {
			return false
		}
	}
	return true
}

func normalizeStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

// setSwitchKey 按 SwitchKeys 里的键名改一个开关(SwitchKeys 是唯一的键名表)。
func setSwitchKey(sel *Selection, key string, v bool) {
	switch key {
	case "includeWorlds":
		sel.IncludeWorlds = v
	case "includeMods":
		sel.IncludeMods = v
	case "includePlugins":
		sel.IncludePlugins = v
	case "includeConfig":
		sel.IncludeConfig = v
	case "includeLibraries":
		sel.IncludeLibraries = v
	case "includeVersions":
		sel.IncludeVersions = v
	case "includeCoreJar":
		sel.IncludeCoreJar = v
	case "includeRunningData":
		sel.IncludeRunningData = v
	}
}

// switchMapOf 读 switches 段:既认 json 解出来的 map[string]any,
// 也认本包自己写出来的内存形状 SwitchSnapshot(map[string]bool)。
func switchMapOf(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case map[string]bool:
		out := make(map[string]any, len(t))
		for k, b := range t {
			out[k] = b
		}
		return out, true
	}
	return nil, false
}

// stringListOf 读一个字符串数组:返回 (元素, 确实是数组, 含非字符串元素)。
// 三个返回值刻意分开 —— "不是数组"(形状坏)与"数组里有非字符串元素"(跳过即可)
// 是两件事,调用方的处置不同。
func stringListOf(v any) ([]string, bool, bool) {
	switch t := v.(type) {
	case []string:
		// 本包自己写出来的内存形状(BackupContentToJSON 用的是 []string)。
		return append([]string{}, t...), true, false
	case []any:
		out := make([]string, 0, len(t))
		bad := false
		for _, item := range t {
			s, isStr := item.(string)
			if !isStr {
				bad = true
				continue
			}
			out = append(out, s)
		}
		return out, true, bad
	}
	return nil, false, true
}

// cloneStrings 复制一份字符串表,**恒返回非 nil 切片**(空 ⇒ 空数组,不是 null)。
//
// ⚠ 为什么必须如此:BackupContentToJSON 用它写 include/exclude,而读回侧
// (ReadBackupContent)把 `null` 当**形状损坏**(`!isArr` ⇒ WellFormed=false ⇒
// ResolveSelection 回落到契约默认值)。`append([]string(nil), 空...)` 会返回 nil ⇒
// 写出去是 `null` ⇒ 读回来被判损坏:一次"读→写"往返就把用户显式给的空清单弄丢
// (审计实测:{"include":[],"exclude":[]} 往返后被自己判成"形状损坏")。
// 读回侧保持严格(null 仍然响亮报损坏),修在**写**这一侧。
func cloneStrings(in []string) []string {
	out := make([]string, 0, len(in))
	return append(out, in...)
}

func pushUniqueString(list []string, v string) []string {
	for _, s := range list {
		if s == v {
			return list
		}
	}
	return append(list, v)
}
