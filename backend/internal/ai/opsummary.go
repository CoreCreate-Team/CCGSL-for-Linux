package ai

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
)

// 操作卡摘要:把写工具调用渲染成一句给用户看的中文。
//
// 为什么不能用 fmt.Sprintf("%v", args):map[string]any 的 %v 输出是 **Go 语法**
// (`map[mc_version:1.21.1 name:eq1]`)、切片是 `[a b]`,这些字符会原样出现在操作卡上,
// 用户看到的是一串代码而不是"要做什么"。这里按「动作 + 主要对象 +（细节）」渲染:
//
// 三条规则:
//  1. 动作名走 toolAction 的中文映射(与步骤列表、授权范围说明同一张表);
//  2. 主要对象(服务器名/插件名/搜索词…)放在动作后面,不叫"参数";
//  3. 其余键走「中文标签 值」,标签也认不出时**兜底**成「键=值」;
//     值的渲染(含数组/嵌套对象/长文本)在 opvalue.go —— 那里保证不会出现 Go 语法。

type opRender struct {
	tool       string
	args       map[string]any
	used       map[string]bool // 已经出现在摘要里的参数键(别名不重复展示)
	serverName map[string]bool // 已经展示过的服务器名(server_name / name 是同一个参数的别名)
	subjectKey string
	subject    string
}

func summarizeOps(ops []OpTool) string {
	parts := make([]string, 0, len(ops))
	for _, t := range ops {
		parts = append(parts, summarizeOp(t))
	}
	return strings.Join(parts, "; ")
}

// 保真:这里是**照原样**把各段拼起来,不做任何字符级改写 —— 用户将要执行的命令/文件内容
// 里合法出现的 `[ ] { } %v` 必须逐字符出现在卡面上(见 opvalue.go 的保真原则)。
// 「界面上不出现 Go 语法」由取值渲染层保证:数组/对象结构化摊平,只有 fmt 打印出来的
// 非容器值才可能带 Go 标记,并在那里被换成占位文本。
func summarizeOp(t OpTool) string {
	r := &opRender{tool: t.Name, args: t.Args, used: map[string]bool{}, serverName: map[string]bool{}}
	r.subjectKey, r.subject = r.pickSubject()
	head := toolAction(r.tool)
	if r.subject != "" {
		head += " " + r.subject
	}
	details := r.details()
	if len(details) == 0 {
		return head
	}
	return head + "（" + strings.Join(details, "，") + "）"
}

// 工具返回原文(detail)是**机器数据**:只用来抽出失败原因,不再直接贴给用户看(N3)。
type executedOp struct {
	tool   string
	args   map[string]any
	ok     bool
	detail string
}

func executedOpsText(ops []executedOp) string {
	lines := make([]string, 0, len(ops))
	for _, op := range ops {
		lines = append(lines, executedOpLine(op))
	}
	if len(lines) == 0 {
		return "已执行以下操作"
	}
	return "已执行以下操作:\n- " + strings.Join(lines, "\n- ")
}

func executedOpLine(op executedOp) string {
	line := summarizeOp(OpTool{Name: op.tool, Args: op.args})
	if op.ok {
		return line + "：已完成"
	}
	if note := opFailureNote(op.detail); note != "" {
		return line + "：失败(" + note + ")"
	}
	return line + "：失败"
}

func opFailureNote(detail string) string {
	var m map[string]any
	if json.Unmarshal([]byte(detail), &m) != nil {
		return ""
	}
	if e, ok := m["error"]; ok && !emptyArgValue(e) {
		return failureText(e)
	}
	return ""
}

func (r *opRender) pickSubject() (string, string) {
	for _, k := range opSubjectKeys(r.tool) {
		v, ok := r.args[k]
		if !ok || emptyArgValue(v) {
			continue
		}
		r.used[k] = true
		return k, subjectText(k, v)
	}
	return "", ""
}

func subjectText(key string, v any) string {
	s := humanValue(v)
	switch key {
	case "major":
		return "Java " + s
	case "query", "name_query", "command":
		return "「" + s + "」"
	case "server_name", "name", "new_name", "slug", "game", "path", "file",
		"file_name", "core_file_name", "core_file", "zip_path", "url":
		return s
	default:
		return key + "=" + s
	}
}

// 默认顺序覆盖大多数工具:`name` 在多数工具里是 server_name 的别名(见工具表描述),
// 所以它排在 server_name 之后;个别工具的主要对象不是服务器(如装插件时是插件名),
// 用 opSubjectOverrides 单独指定。
func opSubjectKeys(name string) []string {
	if ks, ok := opSubjectOverrides[name]; ok {
		return ks
	}
	return opDefaultSubjectKeys
}

var opDefaultSubjectKeys = []string{
	"server_name", "name", "new_name", "query", "name_query",
	"major", "id", "slug", "game", "command",
}

// opSubjectOverrides 是主要对象与默认顺序不同的工具。
var opSubjectOverrides = map[string][]string{
	// 建服:name 是"新服务器的名字"(不是别名)。
	"ccgsl.create_server":       {"name"},
	"ccgsl.install_addon":       {"query", "name_query", "id", "slug", "file_name", "url", "server_name", "name"},
	"ccgsl.search_addons":       {"query", "server_name", "name"},
	"ccgsl.mc_search":           {"query"},
	"ccgsl.curseforge_lookup":   {"slug", "cf_project_id", "query"},
	"ccgsl.install_java":        {"major"},
	"ccgsl.import_modpack":      {"zip_path", "server_name", "name"},
	"ccgsl.send_server_command": {"server_name", "name", "command"},
	"ccgsl.write_server_file":   {"server_name", "name", "path", "file"},
}

var serverNameAliases = map[string]bool{"server_name": true, "name": true}

func (r *opRender) details() []string {
	parts := []string{}
	if s := r.coreVersion(); s != "" {
		parts = append(parts, s)
	}
	if s := r.memory(); s != "" {
		parts = append(parts, s)
	}
	if s := r.move(); s != "" {
		parts = append(parts, s)
	}
	for _, k := range r.detailOrder() {
		if r.used[k] || emptyArgValue(r.args[k]) {
			continue
		}
		r.used[k] = true
		val := humanValue(r.args[k])
		// server_name 与 name 是同一参数的两个名字:值一样时只展示一次
		// (既包括与主要对象重复,也包括两个别名之间重复)。
		if serverNameAliases[k] && (val == r.subject || r.serverName[val]) {
			continue
		}
		if serverNameAliases[k] {
			r.serverName[val] = true
		}
		parts = append(parts, opKeyLabel(k)+" "+val)
	}
	return parts
}

// detailOrder 给出剩余参数的展示顺序:先按固定顺序(重要的靠前),
// 未列出的键按字典序兜底 —— 保证同一个调用每次渲染结果一致。
func (r *opRender) detailOrder() []string {
	out := make([]string, 0, len(r.args))
	seen := map[string]bool{}
	for _, k := range opDetailPreferred {
		if _, ok := r.args[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	rest := make([]string, 0, len(r.args))
	for k := range r.args {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

var opDetailPreferred = []string{
	"server_name", "name", "new_name", "id", "query", "name_query", "slug",
	"version_key", "version_id", "build", "major", "path", "file", "file_name",
	"core_file_name", "core_file", "from", "to", "url", "source", "category",
	"settings", "properties", "restart", "zip_path", "game", "appid",
	"type", "cron", "interval_seconds", "run_at", "action", "pattern",
	"command", "value",
	"world", "content", "java_path", "output_decoding", "accept_eula",
	"bedrock_version", "bedrock_download_source", "max_mb", "lines",
}

func (r *opRender) coreVersion() string {
	coreKeys := []string{"loader"}
	// type / server_type 只在"开服/核心"类工具里才是加载器的别名;
	// 在定时任务里 type 是 cron/pattern/interval,不能当成核心。
	if coreAliasTools[r.tool] {
		coreKeys = append(coreKeys, "server_type", "type")
	}
	verKeys := []string{"mc_version", "game_version"}
	core := r.takeFirst(coreKeys...)
	ver := r.takeFirst(verKeys...)
	if core == "" && ver == "" {
		return ""
	}
	r.markGroup(coreKeys...)
	r.markGroup(verKeys...)
	if core == "" {
		return "MC " + ver
	}
	if ver == "" {
		return prettyCore(core)
	}
	return prettyCore(core) + " " + ver
}

func (r *opRender) memory() string {
	lo := r.takeFirst("min_memory_mb", "min_memory")
	hi := r.takeFirst("max_memory_mb", "max_memory")
	one := r.takeFirst("memory_mb")
	r.markGroup("min_memory_mb", "max_memory_mb", "memory_mb", "min_memory", "max_memory")
	switch {
	case lo != "" && hi != "":
		return "内存 " + lo + "–" + hi + "MB"
	case hi != "":
		return "内存 " + hi + "MB"
	case lo != "":
		return "内存 " + lo + "MB"
	case one != "":
		return "内存 " + one + "MB"
	}
	return ""
}

func (r *opRender) move() string {
	if emptyArgValue(r.args["from"]) || emptyArgValue(r.args["to"]) {
		return ""
	}
	return "从 " + r.takeFirst("from") + " 到 " + r.takeFirst("to")
}

func (r *opRender) markGroup(keys ...string) {
	for _, k := range keys {
		if v, ok := r.args[k]; ok && !emptyArgValue(v) {
			r.used[k] = true
		}
	}
}

func (r *opRender) takeFirst(keys ...string) string {
	for _, k := range keys {
		v, ok := r.args[k]
		if !ok || emptyArgValue(v) {
			continue
		}
		r.used[k] = true
		return humanValue(v)
	}
	return ""
}

var coreAliasTools = map[string]bool{
	"ccgsl.create_server": true, "ccgsl.install_core": true,
	"ccgsl.download_core": true, "ccgsl.recommend_core": true,
	"ccgsl.list_core_builds": true, "ccgsl.list_core_versions": true,
}

var coreNames = map[string]string{
	"paper": "Paper", "purpur": "Purpur", "fabric": "Fabric", "forge": "Forge",
	"neoforge": "NeoForge", "quilt": "Quilt", "spigot": "Spigot", "bukkit": "Bukkit",
	"vanilla": "Vanilla", "default": "默认", "bedrock": "Bedrock", "bds": "Bedrock",
	"velocity": "Velocity", "bungeecord": "BungeeCord", "waterfall": "Waterfall",
	"sponge": "Sponge", "mohist": "Mohist", "arclight": "Arclight", "leaves": "Leaves",
	"folia": "Folia", "pufferfish": "Pufferfish", "paperspigot": "Paper",
}

func prettyCore(s string) string {
	lower := strings.ToLower(strings.TrimSpace(s))
	if n, ok := coreNames[lower]; ok {
		return n
	}
	r := []rune(s)
	if len(r) > 0 && unicode.IsLower(r[0]) {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}
