// 本文件从 Pterodactyl egg(egg-*.json)构建游戏注册表:提取 AppID、启动程序与参数、
// 停止命令、连接端口与可编辑变量,与内置游戏卡片合并成 Steam 游戏服务器列表。
//
// 同一 AppID 出现两次时不丢弃 egg:内置卡片继承仓库 egg 的变量等元数据,
// 启动定义仍以内置卡片为准(取舍表见 mergeBuiltinWithEgg)。
//
// 清单在运行时从资源仓库按平台拉取(见 eggs_repo.go);
// 下面的 //go:embed all:eggs 只作为**仓库不可用时的兜底快照**保留。
package steam

import (
	"embed"
	"encoding/json"
	"io/fs"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

//go:embed all:eggs
var eggFS embed.FS

// EggVariable 是 Pterodactyl 风格的启动变量。
type EggVariable struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	EnvVariable  string   `json:"env_variable"`
	DefaultValue string   `json:"default_value"`
	UserViewable bool     `json:"user_viewable"`
	UserEditable bool     `json:"user_editable"`
	Rules        eggRules `json:"rules"`
}

// eggRules 兼容 egg 的 `rules` 字段既可能是字符串、也可能是字符串数组两种写法:
// 数组用 `|` 连成一个字符串。rules 目前只做展示,不参与任何逻辑。
type eggRules string

func (r *eggRules) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		var arr []string
		if err := json.Unmarshal(b, &arr); err != nil {
			return err
		}
		*r = eggRules(strings.Join(arr, "|"))
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*r = eggRules(s)
	return nil
}

type eggFile struct {
	Name        string        `json:"name"`
	Author      string        `json:"author"`
	Description string        `json:"description"`
	Startup     string        `json:"startup"`
	Variables   []EggVariable `json:"variables"`
	// CCGSL 是仓库维护者给 egg 打的补充标注,只带 appid:
	// 安装脚本不走 SteamCMD 的 egg 只能从这里拿 AppID,见 eggAppID。
	CCGSL struct {
		AppID string `json:"appid"`
	} `json:"ccgsl"`
	Config struct {
		Stop string `json:"stop"`
	} `json:"config"`
	Scripts struct {
		Installation struct {
			Script string `json:"script"`
		} `json:"installation"`
	} `json:"scripts"`
}

var (
	appIDRe    = regexp.MustCompile(`(?i)(?:app_update|SRCDS_APPID["'\s:=]+|APP_?ID["'\s:=]+)\s*"?(\d{3,8})`)
	tmplRe     = regexp.MustCompile(`\{\{([A-Z0-9_]+)\}\}`)
	portNameRe = regexp.MustCompile(`(?i)^(SERVER_?PORT|GAME_?PORT|PORT|QUERY_?PORT|BEACON_?PORT)$`)
)

// builtinEggVars 是 **Pterodactyl 内置变量**:面板(不是 egg 文件)在服务器创建时自动注入,
// 很多 egg 的 startup 直接用它们却从不声明。加载期**保留这些占位符**,
// 由启动阶段用运行时真实值填充(内存/端口/名字来自服务器记录,见 internal/server/expandBuiltinVars)。
var builtinEggVars = map[string]bool{
	"SERVER_MEMORY":     true, // 容器内存上限(MB)
	"SERVER_PORT":       true, // 主分配端口
	"SERVER_IP":         true, // 主分配 IP
	"SERVER_NAME":       true, // 服务器名(面板侧)
	"TZ":                true, // 时区
	"P_SERVER_LOCATION": true,
	"P_SERVER_UUID":     true,
}

// BuiltinVarName 判断一个 {{VAR}} 名字是否是 Pterodactyl 内置变量。
func BuiltinVarName(name string) bool {
	return builtinEggVars[strings.ToUpper(strings.TrimSpace(name))]
}

// builtinPlaceholderRe 用于识别"还没被填上的内置变量占位符"。
var builtinPlaceholderRe = regexp.MustCompile(`\{\{(SERVER_MEMORY|SERVER_PORT|SERVER_IP|SERVER_NAME|TZ|P_SERVER_LOCATION|P_SERVER_UUID)\}\}`)

// UnresolvedBuiltinVars 返回参数里仍然留着的内置变量占位符(去重,按出现顺序),供启动阶段生成可读警告。
func UnresolvedBuiltinVars(args []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, a := range args {
		for _, m := range builtinPlaceholderRe.FindAllStringSubmatch(a, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	return out
}

// FillBuiltinVars 用运行时真实值填充参数里的内置变量占位符。
// 值缺失(空)的**原样保留占位符** —— 绝不产出 `-XmxM` 这类非法参数。
func FillBuiltinVars(args []string, values map[string]string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		out = append(out, builtinPlaceholderRe.ReplaceAllStringFunc(a, func(m string) string {
			key := m[2 : len(m)-2]
			if v := strings.TrimSpace(values[key]); v != "" {
				return v
			}
			return m
		}))
	}
	return out
}

// malformedTmplRe 匹配**写坏的**模板:写成 `{{VAR}` 且后面不是 `}`(缺一个花括号),
// 例如 `{{SERVER_NAME}]`。这类笔误出自 egg 源文件,解析器只识别、忠实透传(见 MalformedTemplateVars)。
var malformedTmplRe = regexp.MustCompile(`\{\{[A-Za-z0-9_]+\}(?:[^}]|$)`)

// MalformedTemplateVars 返回 startup 里写坏(缺 `}}`)的模板占位符,供上层给出可读提示。
// 正常模板不会命中;命中说明该 egg 源文件有笔误,启动参数会原样带着这串字面量。
func MalformedTemplateVars(startup string) []string {
	out := []string{}
	for _, m := range malformedTmplRe.FindAllString(startup, -1) {
		out = append(out, strings.TrimSpace(m))
	}
	return out
}

// eggByFile 读取单个 egg 文件(文件名形如 "egg-foundry.json"),
// 供按 key 精确核对某款游戏的 startup/变量用(测试与排查)。
// 优先读**当前清单**(见 eggs_repo.go),没有该文件时退回内嵌快照。
func eggByFile(file string) (eggFile, bool) {
	if d := eggRegistryInstance().snapshot(); d != nil {
		if raw, ok := d.files[file]; ok {
			if egg, ok := parseEggFile(raw); ok {
				return egg, true
			}
		}
	}
	raw, err := fs.ReadFile(eggFS, "eggs/"+file)
	if err != nil {
		return eggFile{}, false
	}
	return parseEggFile(raw)
}

// parseEggFile 解析单个 egg:名字为空视为无效。
func parseEggFile(raw []byte) (eggFile, bool) {
	var egg eggFile
	if json.Unmarshal(raw, &egg) != nil || strings.TrimSpace(egg.Name) == "" {
		return eggFile{}, false
	}
	return egg, true
}

// eggGamesEmbedded 解析**内嵌**的全部 egg 文件(按 AppID 去重,按文件名排序),
// 是仓库不可用时的兜底快照;正常清单来自 eggs_repo.go 的注册表(eggs/<platform>/)。
func eggGamesEmbedded() []Game {
	files, err := eggEmbeddedFiles()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(files))
	for n := range files {
		if strings.HasSuffix(n, ".json") {
			names = append(names, n)
		}
	}
	sort.Strings(names)

	out := make([]Game, 0, len(names))
	seen := map[string]bool{}
	for _, fn := range names {
		egg, ok := parseEggFile(files[fn])
		if !ok {
			continue
		}
		appid := eggAppID(&egg)
		if appid == "" || seen[appid] {
			continue
		}
		seen[appid] = true
		out = append(out, eggGameFromFile(fn, egg, eggRepoPlatform(runtime.GOOS)))
	}
	return out
}

// eggGames 返回**当前清单**的 egg 游戏(注册表来源:仓库/缓存/内嵌,见 eggs_repo.go)。
func eggGames() []Game { return eggGamesFromRegistry() }

// eggAppID 从变量或启动命令/安装脚本中提取 Steam AppID。
func eggAppID(egg *eggFile) string {
	for _, v := range egg.Variables {
		if strings.EqualFold(v.EnvVariable, "SRCDS_APPID") && v.DefaultValue != "" {
			if m := appIDRe.FindStringSubmatch(v.DefaultValue); m != nil {
				return m[1]
			}
			if _, err := strconv.Atoi(v.DefaultValue); err == nil {
				return v.DefaultValue
			}
		}
	}
	if m := appIDRe.FindStringSubmatch(egg.Startup); m != nil {
		return m[1]
	}
	// 安装脚本里通常有 `+app_update ${SRCDS_APPID}` 或直接的数字。
	if m := appIDRe.FindStringSubmatch(egg.Scripts.Installation.Script); m != nil {
		return m[1]
	}
	// 最后才看仓库自己的 ccgsl 标注:不走 SteamCMD 的 egg(安装脚本从官网/网盘
	// 直接下载,连 SRCDS_APPID 变量都没有)只有这里有 AppID。
	if a := strings.TrimSpace(egg.CCGSL.AppID); a != "" {
		if _, err := strconv.Atoi(a); err == nil {
			return a
		}
		if m := appIDRe.FindStringSubmatch(a); m != nil {
			return m[1]
		}
	}
	return ""
}

// substituteVars 把 {{VAR}} 替换成变量默认值(没默认值且不是内置变量的替换为空串)。
// 名字**未被 egg 声明、但属于 Pterodactyl 内置变量**时占位符原样保留,交给启动阶段填充(见 FillBuiltinVars)。
func substituteVars(s string, defaults map[string]string) string {
	return tmplRe.ReplaceAllStringFunc(s, func(m string) string {
		key := m[2 : len(m)-2]
		if v, ok := defaults[key]; ok {
			return v
		}
		if builtinEggVars[strings.ToUpper(key)] {
			return m
		}
		return ""
	})
}

// ResolveArgs 用游戏变量默认值 + 用户填写值替换启动参数里的 {{VAR}}。
// 未被声明、也不是内置变量的名字替换为空串(与桌面端一致);内置变量拿不到值时
// **保留占位符**,由 internal/server 在启动时用服务器记录里的真实内存/端口/名字填充。
func ResolveArgs(g Game, userVars map[string]string) []string {
	defaults := map[string]string{}
	for _, v := range g.Variables {
		defaults[v.EnvVariable] = v.DefaultValue
	}
	for k, v := range userVars {
		if strings.TrimSpace(v) != "" {
			defaults[k] = v
		}
	}
	out := make([]string, 0, len(g.Args))
	for _, a := range g.Args {
		out = append(out, tmplRe.ReplaceAllStringFunc(a, func(m string) string {
			key := m[2 : len(m)-2]
			if v, ok := defaults[key]; ok {
				return v
			}
			if builtinEggVars[strings.ToUpper(key)] {
				return m // 保留占位符:启动时用运行时值填充
			}
			return ""
		}))
	}
	return out
}

// eggWindowsInstall 判断 egg 是否安装 Windows 服务端(proton/wine 启动):
// 判据是 egg 声明了 WINDOWS_INSTALL 变量且默认值为 1(与桌面端 windows_install 语义一致)。
func eggWindowsInstall(vars []EggVariable) bool {
	for _, v := range vars {
		if strings.EqualFold(strings.TrimSpace(v.EnvVariable), "WINDOWS_INSTALL") {
			return strings.TrimSpace(v.DefaultValue) == "1"
		}
	}
	return false
}

// eggPorts 从变量里收集游戏连接端口(排除 RCON/查询端口)。
func eggPorts(vars []EggVariable) []int {
	out := []int{}
	for _, v := range vars {
		if !portNameRe.MatchString(v.EnvVariable) {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(v.DefaultValue)); err == nil && n > 0 && n <= 65535 {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// eggGameByAppID 返回 egg 注册表里该 AppID 的定义,**即使它被内置定义遮蔽**:
// 内置启动程序过期时,用同 AppID 的 egg 定义作为第二候选兜底。
func eggGameByAppID(appid string) (Game, bool) {
	appid = strings.TrimSpace(appid)
	if appid == "" {
		return Game{}, false
	}
	for _, g := range eggGames() {
		if g.AppID == appid {
			return g, true
		}
	}
	return Game{}, false
}

// mergeBuiltinWithEgg 把同 AppID 的**仓库 egg** 的非启动类元数据并进**内置卡片**
// (内置卡片是 Go 硬编码结构体,见 LinuxGames,天生没有 variables)。
//
// 逐字段优先级(内置 = LinuxGames 卡片,egg = 仓库 egg):
//   - 标识与启动类(Key/NameCN/NameEN/Program/Args/StopCommand/StartupDone/
//     DefaultBranch/ClientAppID/Anonymous):取内置;
//   - Variables/Tip/Author/EggFile/Platform:内置无则取 egg;
//   - Ports:两边并集;
//   - Launcher/WindowsServer/WindowsInstall/NeedsXvfb:按**内置** program/args 重新判定。
//
// e 的 AppID 与 b 不一致(没有同 AppID 的 egg)时原样返回 b —— 内置定义不受影响。
func mergeBuiltinWithEgg(b, e Game) Game {
	if e.AppID == "" || e.AppID != b.AppID {
		return b
	}
	out := b
	// 变量:内置卡片没有 variables,继承 egg 的完整变量对象(含 user_viewable/
	// user_editable/rules —— 前端据此渲染与校验);复制切片以免与注册表共享底层数组。
	if len(out.Variables) == 0 {
		out.Variables = append([]EggVariable(nil), e.Variables...)
	}
	out.Ports = unionPorts(out.Ports, e.Ports)
	if strings.TrimSpace(out.Tip) == "" {
		out.Tip = e.Tip
	}
	if strings.TrimSpace(out.Author) == "" {
		out.Author = e.Author
	}
	if strings.TrimSpace(out.EggFile) == "" {
		out.EggFile = e.EggFile
	}
	if strings.TrimSpace(out.Platform) == "" {
		out.Platform = e.Platform
	}
	// 启动派生字段:只看内置的 program/args(egg 的同类字段一律不继承)。
	out.Launcher = launcherOf(out.Program)
	out.WindowsServer = isWindowsExe(out.Program) || (out.Launcher != "" && anyWindowsExe(out.Args))
	if out.WindowsServer || out.Launcher != "" {
		out.WindowsInstall = true
	}
	return out
}

// unionPorts 合并两边的端口(去重、升序)。
// egg 端口只是 egg 自己声明的那部分(多数 egg 直接用 Pterodactyl 注入的 {{SERVER_PORT}}),
// 取并集保证两边都不丢。
func unionPorts(a, b []int) []int {
	if len(b) == 0 {
		return a
	}
	seen := make(map[int]bool, len(a)+len(b))
	out := make([]int, 0, len(a)+len(b))
	for _, p := range append(append([]int{}, a...), b...) {
		if p <= 0 || p > 65535 || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

// allGames 返回内置 + egg 的完整注册表(按 AppID 去重)。
// 同 AppID 时不丢弃 egg:启动定义(program/args/stop)以内置卡片为准,
// 变量/端口等元数据继承 egg,见 mergeBuiltinWithEgg。
func allGames() []Game {
	builtin := LinuxGames()
	eggs := eggGames()
	byAppID := make(map[string]Game, len(eggs))
	for _, g := range eggs {
		if _, ok := byAppID[g.AppID]; !ok {
			byAppID[g.AppID] = g
		}
	}
	seen := make(map[string]bool, len(builtin)+len(eggs))
	out := make([]Game, 0, len(builtin)+len(eggs))
	for _, g := range builtin {
		seen[g.AppID] = true
		out = append(out, mergeBuiltinWithEgg(g, byAppID[g.AppID]))
	}
	for _, g := range eggs {
		if seen[g.AppID] {
			continue
		}
		seen[g.AppID] = true
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].NameCN < out[j].NameCN })
	return out
}

// GameByAppID 按 AppID 查找游戏(自定义 AppID 部署用)。
func GameByAppID(appid string) (Game, bool) {
	for _, g := range allGames() {
		if g.AppID == appid {
			return g, true
		}
	}
	return Game{}, false
}

// SearchGames 按关键字过滤(名称/AppID),分页返回。
func SearchGames(q string, page, size int) ([]Game, int) {
	all := allGames()
	if q = strings.TrimSpace(strings.ToLower(q)); q != "" {
		filtered := make([]Game, 0, len(all))
		for _, g := range all {
			if strings.Contains(strings.ToLower(g.NameCN), q) ||
				strings.Contains(strings.ToLower(g.NameEN), q) ||
				strings.Contains(g.AppID, q) {
				filtered = append(filtered, g)
			}
		}
		all = filtered
	}
	total := len(all)
	if size <= 0 {
		size = 24
	}
	if page < 1 {
		page = 1
	}
	start := (page - 1) * size
	if start >= total {
		return []Game{}, total
	}
	end := start + size
	if end > total {
		end = total
	}
	return all[start:end], total
}
