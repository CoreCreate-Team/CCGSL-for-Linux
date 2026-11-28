package ai

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// stepDetailMaxRunes 是步骤详情的整行上限(**字符**数,不是字节),与前端
// frontend/src/components/ai/stepDetail.ts 的 STEP_DETAIL_MAX_RUNES 对齐。
const stepDetailMaxRunes = 200

// stepDetailNoContent / stepDetailNoResult / stepDetailNull 是"JSON 里没有可展示内容"的
// 三种兜底文案(与前端 stepDetail.ts 的「（无内容）」「（空结果）」「无结果」同一套读法)。
const (
	stepDetailNoContent = "（无内容）"
	stepDetailNoResult  = "（空结果）"
	stepDetailNull      = "无结果"
)

// stepMaxListItems 是数组/清单类值的元素上限:再读下去只是噪音,超出折成「…等 N 项」。
// 与前端 stepDetail.ts 的 MAX_LIST_ITEMS 一致。
const stepMaxListItems = 8

// stepKeyLabels 是工具**返回**字段的中文标签。整张表与前端
// frontend/src/components/ai/stepDetail.ts 的 STEP_KEY_LABELS **逐条一致**(前端那份是
// 这张表的子集),"结果侧"几条是后端按真实返回的字段频率补出来的。
var stepKeyLabels = map[string]string{
	// —— 结果侧(成败 / 状态 / 说明) ——
	"ok": "结果", "error": "错误", "status": "状态", "message": "消息", "warning": "提示",
	// —— 操作对象(与 opvalue.go 的 opKeyLabels 同表) ——
	"server_name": "服务器", "name": "服务器", "new_name": "改名为",
	"query": "搜索", "name_query": "名称", "slug": "slug",
	"loader": "加载器", "server_type": "类型", "type": "类型",
	"mc_version": "MC 版本", "game_version": "游戏版本",
	"version_key": "版本", "version_id": "版本",
	"major": "Java 版本", "build": "构建号", "java_path": "Java 路径",
	"path": "路径", "file": "文件", "file_name": "文件名",
	"core_file_name": "核心文件", "core_file": "核心文件",
	"dir": "目录", "dest": "目标", "from": "源文件", "to": "目标",
	"zip_path": "整合包", "url": "下载地址", "source": "来源", "category": "分类",
	"game": "游戏", "appid": "AppID", "world": "存档", "content": "内容",
	// —— 度量 ——
	"updated": "修改", "count": "数量", "total": "总数", "bytes": "大小", "size": "大小",
	"min_memory_mb": "最小内存", "max_memory_mb": "最大内存", "memory_mb": "内存",
	// —— 其余(定时 / 设置 / 清单 / id…) ——
	"id": "id", "settings": "设置项", "properties": "设置项", "applied": "已应用",
	"restart": "改完重启", "restarted": "改完重启",
	"cron": "cron", "interval_seconds": "间隔(秒)", "run_at": "执行时间",
	"action": "动作", "pattern": "匹配", "command": "命令", "value": "值",
	"output_decoding": "输出编码", "accept_eula": "同意 EULA",
	"bedrock_version": "基岩版版本", "bedrock_download_source": "基岩版下载源",
	"max_mb": "大小上限(MB)", "lines": "行数",
	"files": "文件", "servers": "服务器", "tasks": "任务",
	"items": "条目", "entries": "条目", "installed": "已安装", "reused": "复用",
	// —— 后端按真实返回频率补的"结果侧"字段(前端未标注时按原键名兜底,仍是人话) ——
	"versions": "版本列表", "cores": "核心列表", "builds": "构建列表",
	"port": "端口", "protocol": "协议", "pid": "进程号",
	"latest": "最新版本", "current": "当前版本", "has_update": "有更新", "repo": "仓库",
	"release_url": "发布地址", "download_source": "下载源", "fetched_at": "抓取时间",
	"notes": "备注", "hint": "提示", "title": "标题", "project_id": "项目 id",
	"addons": "插件/模组", "games": "游戏列表", "skills": "技能",
	"backup": "备份", "existed": "已存在", "cancelled": "已取消",
	"core_installed": "核心已安装", "core_size": "核心大小", "core_type": "核心类型",
	"steamcmd_installed": "SteamCMD 已装", "build_count": "构建数", "java": "Java",
	"log_tail": "日志尾部", "console_tail": "日志尾部", "online_players": "在线玩家",
	"resolved": "已解析", "available": "可用", "satisfied": "满足",
	"best_java": "推荐 Java", "required_major": "需要的 Java", "findings": "发现",
	"files_removed": "文件已删除", "source_used": "实际来源", "assets": "资源",
}

// stepKeyOrder 是字段的展示顺序:先「结果」(成败/状态 —— 排在头上,截断时不会被切掉),
// 再「操作对象」(与 opsummary.go 的 opDetailPreferred 同一套次序),再「度量」,其余按
// 字典序兜底 —— 同一次调用每次渲染结果都一致。与前端 stepDetail.ts 的 STEP_KEY_ORDER 同表;
// 表外的键(上面按频率补的那些)落到字典序尾巴里,与前端 orderKeys 的行为一致。
var stepKeyOrder = []string{
	"ok", "error", "status", "message", "warning",
	"server_name", "name", "new_name", "query", "name_query", "slug",
	"loader", "server_type", "type", "mc_version", "game_version", "version_key", "version_id",
	"major", "build", "java_path",
	"path", "file", "file_name", "core_file_name", "core_file", "dir", "dest", "from", "to",
	"zip_path", "url", "source", "category", "game", "appid", "world", "content",
	"updated", "count", "total", "bytes", "size",
	"id", "settings", "properties", "applied", "restart", "restarted", "cron", "interval_seconds", "run_at",
	"action", "pattern", "command", "value", "output_decoding", "accept_eula",
	"bedrock_version", "bedrock_download_source", "max_mb", "lines",
	"files", "servers", "tasks", "items", "entries", "installed", "reused",
}

// 读法与前端 stepDetail.ts **同一套规则**(后端是事实标准):error 非空优先只给失败原因,
// 其余字段按「中文标签 值」用「，」连起来,整行按**字符**截到 200。
func stepDetail(text string) string {
	var m map[string]any
	if json.Unmarshal([]byte(text), &m) == nil {
		if m == nil {
			return stepDetailNull
		}
		if e, ok := m["error"]; ok && !emptyArgValue(e) {
			return stepLine(failureText(e))
		}
		if s := stepObjectPairs(m); s != "" {
			return stepLine(s)
		}
		return stepDetailNoContent
	}
	// 顶层不是对象的合法 JSON(数组 / 字符串 / 数字 / 布尔):同样读成人话,不回退成原始 JSON。
	var v any
	if json.Unmarshal([]byte(text), &v) == nil {
		switch x := v.(type) {
		case nil:
			return stepDetailNull
		case []any:
			if len(x) == 0 {
				return stepDetailNoResult
			}
			return stepLine(stepValue(x))
		default:
			if s := stepValue(x); s != "" {
				return stepLine(s)
			}
		}
	}
	return truncate(strings.TrimSpace(text), stepDetailMaxRunes)
}

// stepLine 收尾:先抹掉 UTF-8 被按字节切断后留下的替换字符(乱码残渣,前端
// stepDetail.ts 的 dropReplacementChars 同款),再按字符截断 —— 绝不产生 U+FFFD。
func stepLine(s string) string {
	return truncate(strings.ReplaceAll(s, "\uFFFD", ""), stepDetailMaxRunes)
}

func stepObjectPairs(m map[string]any) string {
	parts := make([]string, 0, len(m))
	for _, k := range stepOrderKeys(m) {
		v := m[k]
		if emptyArgValue(v) {
			continue
		}
		parts = append(parts, stepKeyLabel(k)+" "+stepFieldValue(k, v))
	}
	return strings.Join(parts, "，")
}

func stepKeyLabel(k string) string {
	if l, ok := stepKeyLabels[k]; ok {
		return l
	}
	return k
}

func stepOrderKeys(m map[string]any) []string {
	seen := make(map[string]bool, len(stepKeyOrder))
	out := make([]string, 0, len(m))
	for _, k := range stepKeyOrder {
		if _, ok := m[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	rest := make([]string, 0, len(m))
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// stepFieldValue 是字段值的读法:ok 说「成功/失败」、bytes/size 走既有字节格式化、
// count/total/updated 加单位「项」,其余交给 stepValue(与前端 resultFieldValue 一致)。
func stepFieldValue(key string, v any) string {
	if b, ok := v.(bool); ok && key == "ok" {
		if b {
			return "成功"
		}
		return "失败"
	}
	if n, ok := stepNumber(v); ok {
		switch key {
		case "bytes", "size":
			return stepFormatBytes(n)
		case "updated", "count", "total":
			return strconv.FormatFloat(n, 'f', -1, 64) + " 项"
		}
	}
	return stepValue(v)
}

// stepValue 渲染工具返回里的一个值(与前端 humanResultValue 同规则):
// 字符串压成一行、超长留头尾;布尔说「是/否」;数组摊平成「a、b」且**不超过 8 项**;
// 嵌套对象用**原始键 + k=v**(不套中文标签,与 opvalue.go 的 humanValue 完全一致)。
func stepValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return compactText(x)
	case bool:
		return humanValue(x)
	case []any:
		return stepJoin(stepValues(x))
	case map[string]any:
		return stepJoin(stepEntries(x))
	}
	switch x := v.(type) {
	case float64, float32, json.Number,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return humanValue(x)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		items := make([]any, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			items = append(items, rv.Index(i).Interface())
		}
		return stepJoin(stepValues(items))
	case reflect.Map:
		out := make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			val := rv.MapIndex(k).Interface()
			if emptyArgValue(val) {
				continue
			}
			out = append(out, fmt.Sprint(k.Interface())+"="+stepValue(val))
		}
		sort.Strings(out)
		return stepJoin(out)
	case reflect.Ptr, reflect.Interface:
		if rv.IsNil() {
			return ""
		}
		return stepValue(rv.Elem().Interface())
	}
	return sanitizeGoPrint(compactText(fmt.Sprint(v)))
}

func stepValues(items []any) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s := stepValue(it); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func stepEntries(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if emptyArgValue(m[k]) {
			continue
		}
		out = append(out, k+"="+stepValue(m[k]))
	}
	return out
}

// stepJoin 用「、」连接,超过 8 项折成「…等 N 项」(与前端 stepDetail.ts 的 joinItems 一致)。
func stepJoin(items []string) string {
	if len(items) == 0 {
		return ""
	}
	if len(items) <= stepMaxListItems {
		return strings.Join(items, "、")
	}
	return strings.Join(items[:stepMaxListItems], "、") + "…等 " + strconv.Itoa(len(items)) + " 项"
}

// stepNumber 取数值(int 与 JSON 解出的 float64 都要认)。
func stepNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	}
	return 0, false
}

// stepFormatBytes 与前端 components/server/serverFormat.ts 的 fmtBytes **同规则**。
func stepFormatBytes(n float64) string {
	switch {
	case n >= 1024*1024:
		return strconv.FormatFloat(n/1024/1024, 'f', 1, 64) + " MB"
	case n >= 1024:
		return strconv.FormatFloat(math.Round(n/1024), 'f', 0, 64) + " KB"
	default:
		return strconv.FormatFloat(n, 'f', -1, 64) + " B"
	}
}

// toolResultFailed 判定工具返回是否算失败(统一口径:err 非空 / ok=false / error 非空)。
func toolResultFailed(text string) bool {
	var m map[string]any
	if json.Unmarshal([]byte(text), &m) != nil {
		return false
	}
	if v, ok := m["ok"].(bool); ok && !v {
		return true
	}
	if e, ok := m["error"].(string); ok && strings.TrimSpace(e) != "" {
		return true
	}
	return false
}

//   - 全是**可放行**的写操作(gateConsent)→ "task":卡上的这几步可以连续执行完
//     (与桌面端"同意一次就把这批工具做完"对齐)。
//   - 含任意高风险写操作(isAlwaysConfirmTool,或压根不是可放行写工具的)→ "confirm"。
//
// ⚠ 两种 kind 的**授权范围都是"卡里列出的这几步"**(Scope/ScopeTools 逐条对应
// card.Tools),而且是一次性的:跑完 consumeGrant。kind 只影响标题/按钮文案,
// **不再**表示"同意后本轮写工具全放行"(那是移植引入的扩大授权,已收回)。
//
// 判据用 toolGateOf 而不是 mcp.ToolTier:门禁的名单必须与"什么被真正放行"同源。
//
// 📌 已知前端文案滞后(本仓库 frontend/** 不在本次改动范围内,留给前端同事):
// frontend/src/pages/AiPage.vue 的 cardHint 对非 confirm 卡仍写着"同意后,本任务内的
// 建服 / 装核心 / 装 Java / 装插件 / 启停服务器会自动连续执行,不再逐步询问"。实际上
// 现在只有卡里列出的那几步会被执行;后续步骤会再弹卡。
func (s *Session) cardKind(ops []OpTool) (string, []string, []string) {
	allGrantable := len(ops) > 0
	for _, o := range ops {
		if toolGateOf(o.Name) != gateConsent {
			allGrantable = false
			break
		}
	}
	scope := make([]string, 0, len(ops))
	names := make([]string, 0, len(ops))
	for _, o := range ops {
		// 名字先还原成真实名:卡上的 ScopeTools 会被 ApproveOp 直接当授权键用,
		// 消毒名混进来会让后面的门禁查不到(见 internalToolName)。
		n := internalToolName(o.Name)
		scope = append(scope, toolAction(n))
		names = append(names, n)
	}
	if allGrantable {
		sort.Strings(scope)
		return "task", scope, names
	}
	return "confirm", scope, names
}

func cardTitle(kind string, ops []OpTool) string {
	if kind == "task" {
		return "AI 请求授权:开服任务(" + strconv.Itoa(len(ops)) + " 步起步)"
	}
	return "AI 请求执行高风险操作(" + strconv.Itoa(len(ops)) + " 步)"
}

// toolAction 把工具名翻译成给人看的中文动作(桌面端 core/CCGSLLocalAgent.cpp:154-192
// 的 toolAction 是同一张表),用于步骤列表、授权范围说明与 "tool" 进度事件。
//
// ⚠ 入参可能是**消毒名**(ccgsl_install_addon —— 模型与操作卡里都是这个形态):
// 先还原成内部真实名再查表,否则界面会退化成显示原始工具名(桌面端的 fallback 就是
// 原样返回入参)。这正是"消毒不能把 UI 映射弄坏"的那一处。
func toolAction(name string) string {
	name = internalToolName(name)
	if a, ok := toolActions[name]; ok {
		return a
	}
	// 兜底:桌面端在这里**原样返回**工具名;Linux 侧多去掉命名空间前缀
	// (未注册/新加工具时界面上是 "not_registered_yet" 而不是 "ccgsl.not_registered_yet")。
	return strings.TrimPrefix(name, "ccgsl.")
}

// toolActions 与桌面端 kMap **逐条一致**(37 条,标签逐字)。
//
// 桌面端只给这 37 个工具写了标签;其余工具(mc_search / recommend_core /
// recommend_addons / list_bedrock_versions / list_skills / read_skill / check_update)
// 走"原样返回工具名"的兜底。Linux 这几个 + 三个 Linux-only 工具
// (install_core / import_modpack / get_modpack_status)另有中文标签 —— 保留它们是
// 纯增益(桌面端在 fallback 里显示的是内部名),而**共有名字的标签一律以桌面端为准**。
var toolActions = map[string]string{
	// ---- 与桌面端逐字一致的 37 条 ----
	"ccgsl.list_cores":               "查询可用服务端核心",
	"ccgsl.list_core_versions":       "查询核心支持的游戏版本",
	"ccgsl.list_core_builds":         "查询核心构建列表",
	"ccgsl.download_core":            "下载服务端核心",
	"ccgsl.check_java":               "检测 Java 环境",
	"ccgsl.install_java":             "下载安装 Java(需要几分钟)",
	"ccgsl.list_servers":             "读取服务器列表",
	"ccgsl.create_server":            "创建服务器",
	"ccgsl.start_server":             "启动服务器",
	"ccgsl.stop_server":              "停止服务器",
	"ccgsl.get_server_status":        "读取服务器运行状态",
	"ccgsl.read_server_log":          "读取服务器日志",
	"ccgsl.analyze_server_log":       "分析服务器日志",
	"ccgsl.read_server_properties":   "读取服务器配置",
	"ccgsl.get_server_port":          "读取服务器端口",
	"ccgsl.read_server_file":         "读取服务器文件",
	"ccgsl.write_server_file":        "写入服务器文件",
	"ccgsl.send_server_command":      "发送控制台命令",
	"ccgsl.search_addons":            "搜索插件/模组",
	"ccgsl.curseforge_lookup":        "查询 CurseForge 版本",
	"ccgsl.install_addon":            "下载安装插件/模组",
	"ccgsl.list_installed_addons":    "列出已装插件/模组",
	"ccgsl.backup_server":            "备份服务器(打包)",
	"ccgsl.backup_server_saves":      "备份服务器存档",
	"ccgsl.list_server_files":        "浏览服务器文件",
	"ccgsl.delete_server_file":       "删除服务器文件",
	"ccgsl.move_server_file":         "移动服务器文件",
	"ccgsl.update_server_settings":   "更新服务器设置",
	"ccgsl.list_scheduled_tasks":     "读取定时任务",
	"ccgsl.update_scheduled_tasks":   "更新定时任务",
	"ccgsl.get_launcher_settings":    "读取启动器设置",
	"ccgsl.update_launcher_settings": "更新启动器设置",
	"ccgsl.update_server":            "修改服务器配置",
	"ccgsl.delete_server":            "删除服务器",
	"ccgsl.list_steam_games":         "查询 Steam 游戏列表",
	"ccgsl.create_steam_server":      "创建 Steam 服务器",
	"ccgsl.get_steam_deploy_status":  "查询 Steam 部署进度",
	// ---- Linux 侧补的中文标签(桌面端对这些名字没有标签,走原样返回) ----
	"ccgsl.recommend_core":        "解析核心推荐",
	"ccgsl.recommend_addons":      "推荐插件/模组",
	"ccgsl.mc_search":             "搜索模组/整合包",
	"ccgsl.list_bedrock_versions": "查看基岩版版本",
	"ccgsl.list_skills":           "查看已装技能",
	"ccgsl.read_skill":            "读取技能内容",
	"ccgsl.check_update":          "检查启动器更新",
	"ccgsl.install_core":          "安装服务端核心",
	"ccgsl.import_modpack":        "导入整合包",
	"ccgsl.get_modpack_status":    "查看整合包转换状态",
}

// histMsgs 把会话历史转成协议消息。
//
// 与桌面端一致(CCGSLLocalAgent.cpp:626-631):每条消息先消毒,再把内容里的
// `ccgsl.` 全局改写成 `ccgsl_`(模型看到的工具名形式必须与 tools[] advertised 的一致),
// 非 assistant 的角色一律按 user 处理。
func histMsgs(h []Msg) []openaiMsg {
	out := make([]openaiMsg, 0, len(h))
	for _, m := range h {
		role := "user"
		if m.Role == "assistant" {
			role = "assistant"
		}
		out = append(out, openaiMsg{Role: role, Content: scrubToolNames(m.Content)})
	}
	return out
}

// wireToolCalls 复制一份 tool_calls 并把工具名换成"模型侧安全名"
// (点号换下划线):回填 assistant 消息时必须与请求里 advertised 的工具名一致,
// 否则严格校验的服务商会回 400。
func wireToolCalls(calls []openaiToolCall) []openaiToolCall {
	out := make([]openaiToolCall, 0, len(calls))
	for _, tc := range calls {
		cp := tc
		cp.Type = "function"
		cp.Function.Name = wireToolName(tc.Function.Name)
		if cp.ID == "" {
			cp.ID = fmt.Sprintf("call-%d", time.Now().UnixNano())
		}
		out = append(out, cp)
	}
	return out
}

// canonArgs 把工具参数规范化成可比较的字符串(键排序,避免 map 迭代顺序导致误判)。
func canonArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, _ := json.Marshal(args[k])
		sb.Write(kb)
		sb.WriteByte(':')
		sb.Write(vb)
	}
	sb.WriteByte('}')
	return sb.String()
}

// summarizeOps(操作卡摘要)在 opsummary.go:按中文「动作 + 对象 +（细节）」渲染,
// 不再用 %v 直接打印参数 map(那会把 map[...] / [a b] 这类 Go 语法搬到界面上)。

// 进程内调用返回的是 Go 原生 int(而非 JSON 解出的 float64),需容忍各种数值类型。
func toolInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int8:
		return int(n)
	case int16:
		return int(n)
	case int32:
		return int(n)
	case int64:
		return int(n)
	case uint:
		return int(n)
	case uint8:
		return int(n)
	case uint16:
		return int(n)
	case uint32:
		return int(n)
	case uint64:
		return int(n)
	case float32:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return 0
}
