// 本文件把 Pterodactyl egg 的 startup 字段解析成「启动程序 + 参数」。
//
// egg 的 startup 是一条**完整 shell 命令**,常用 `;`/`&&`/`||` 连接多条语句,通常只有
// 最后一条才真正拉起服务端。解析规则(对齐桌面端 CCGSLSteamEgg::findExecutableAndArgs):
//   - shlex 分词(引号/转义感知),与桌面端 shlexSplit 等价;跳过 wrapper 程序与
//     `KEY=value` 环境变量赋值(`KEY=` 形式还要吞掉下一个 token);
//   - 程序之后收集参数,遇到 shell 停止词(tail/grep/sed/…)、`--pid=`、新的 `./` 或容器
//     绝对路径、重定向符就停止;丢弃 `2>` `>` `>>` `<`;
//   - 跳过 shell 前导语句:函数定义 `name() { … }`、`cd`/`export`/`echo`/`rm`/`stty`/`trap`
//     等,以及 `if … fi` / `while … done` 块;
//   - 去掉 Pterodactyl 容器前缀 `/home/container/`、`/mnt/server/`,`$(pwd)` 视为当前目录;
//   - 目标是 `.exe/.bat/.cmd`(Windows 服务端)时**保留启动包装器**:Linux 上靠 proton/wine
//     才能跑,不能把程序解析成 `./X.exe`;
//   - 包装器分两类:保留型(wine/wine64/proton/mono)与剥除型(xvfb-run/xvfb/winetricks/
//     dbus-launch…)。剥除型不会成为程序名,它自己的 `-标志` 也不会漏进最终参数;
//   - 每条语句都算一个候选并打分,同分再比参数个数,最后比出现顺序,
//     于是"真正启动服务端的那一条"胜出(见 statementScore / pickEggCommand)。
package steam

import (
	"regexp"
	"strings"
)

// wrapperPrograms 是**保留型**启动包装器:它们自己不提供服务,后面跟的才是服务端;
// Linux 上跑 Windows 服务端必须靠它们,目标是 .exe/.bat/.cmd 时程序名取包装器、
// 目标放进参数(见 commandFromTokens)。
var wrapperPrograms = map[string]bool{
	"wine": true, "wine64": true, "proton": true, "mono": true,
}

// stripWrapperPrograms 是**剥除型**前导工具:只准备环境(X server、wine 前缀、图形/声音库…),
// 永远不是服务端本体,而且**它们自己的 `-标志` 属于它们自己**,不能跟着后面的程序走。
var stripWrapperPrograms = map[string]bool{
	"xvfb-run": true, "xvfb": true, "Xvfb": true, "winetricks": true,
	"dbus-launch": true, "dbus-run-session": true, "xauth": true,
	"xvfb-run.sh": true, "xpra": true,
}

// envToolPrograms 是"纯环境设置工具":整条语句只是准备工作,打分最低。
// 与 stripWrapperPrograms 刻意重叠:前者管"怎么跳过 token",这里管"候选打多低的分"。
var envToolPrograms = map[string]bool{
	"xvfb": true, "xvfb-run": true, "winetricks": true,
	"xdpyinfo": true, "xrandr": true, "xauth": true, "xset": true,
	"dbus-launch": true, "dbus-run-session": true, "xpra": true, "x11vnc": true,
	"fluxbox": true, "openbox": true, "icewm": true, "xterm": true,
	"wineserver": true, "wineboot": true, "winecfg": true, "winepath": true,
}

// shellStopwords 与桌面端 kShellStopwords 一致:出现在参数流里表示"进入下一条语句"。
var shellStopwords = map[string]bool{
	"tail": true, "grep": true, "sed": true,
	"awk": true, "sleep": true, "echo": true,
	"wait": true, "trap": true, "cat": true,
	"until": true, "while": true, "done": true,
	"do": true, "if": true, "fi": true,
	"then": true, "else": true, "elif": true,
	"coproc": true, "rmv": true, "mv": true,
	"cp": true, "chown": true, "chmod": true,
	"mkdir": true, "cd": true, "export": true,
	"stty": true, "apt": true, "apt-get": true,
	"curl": true, "wget": true, "tar": true,
	"touch": true, "printf": true, "rm": true,
}

// shellPreamble 是"整条语句只是准备工作、不是服务端程序"的命令:整条跳过。
var shellPreamble = map[string]bool{
	"cd": true, "export": true, "echo": true, "rm": true, "mkdir": true,
	"stty": true, "chmod": true, "chown": true, "cp": true, "mv": true,
	"touch": true, "tail": true, "printf": true, "grep": true, "sed": true,
	"awk": true, "cat": true, "sleep": true, "wait": true, "trap": true,
	"apt": true, "apt-get": true, "curl": true, "wget": true, "tar": true,
	"unset": true, "set": true, "source": true, "ulimit": true, "ln": true,
	"find": true, "kill": true, "pkill": true, "sync": true, "test": true,
	"true": true, "false": true, ":": true, "clear": true, "head": true,
	"wc": true, "tee": true, "read": true, "exit": true, "shift": true,
	"eval": true, "env": true, "which": true, "dirname": true,
	"[[": true, "]]": true, "[": true, "nc": true,
	"basename": true, "date": true, "hostname": true, "umask": true, "id": true,
	// coproc 之类的协程语句不是服务端本体。
	"coproc": true, "compgen": true,
}

// shellBlockStart / shellBlockEnd 用于整体跳过 if…fi、while…done、for…done 块。
var shellBlockStart = map[string]bool{"if": true, "while": true, "until": true, "for": true}
var shellBlockEnd = map[string]bool{"fi": true, "done": true, "esac": true}

var (
	// shellOperatorRe 匹配独立的 shell 操作符 token。
	shellOperatorRe = regexp.MustCompile(`^(;|;;|&|&&|\|\||\||>>|>|<<|<|2>>|2>&1|2>|&>|\(|\)|\{|\})$`)
	// identAssignRe 匹配 `KEY=…`(KEY 是合法标识符)。
	identAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// identOnlyRe 匹配纯标识符。
	identOnlyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// fnDefRe 匹配 shell 函数定义头 `name()`。
	fnDefRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\(\)$`)
	// windowsExeRe 判断是否为 Windows 服务端可执行文件。
	windowsExeRe = regexp.MustCompile(`(?i)\.(exe|bat|cmd)$`)
	// assignDollarRe / assignEmptyRe 对应桌面端 assign1/assign2(参数流里的赋值片段)。
	assignDollarRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\$`)
	assignEmptyRe  = regexp.MustCompile(`^[A-Za-z0-9_.\-]+=$`)
	// installerToolRe 命中"安装器/更新器"这类**不是服务端**的辅助程序名
	// (如 `./AlderonGamesCmd-Linux --install-dir ./server/`,它只是装/更新游戏)。
	installerToolRe = regexp.MustCompile(`(?i)(cmd|install|installer|update|updater|setup|patcher|download)([-_.]|$)`)
)

func isShellOperator(tok string) bool { return shellOperatorRe.MatchString(tok) }

// isFnDefTokens 判断 token 序列是否以 shell 函数定义头 `name` `(` `)` 开头。
// shlexSplit 会把 `()` 拆成独立 token,所以不能只看 toks[0]。
func isFnDefTokens(toks []string) bool {
	return len(toks) >= 3 && identOnlyRe.MatchString(toks[0]) && toks[1] == "(" && toks[2] == ")"
}

// allAssignments 判断一条语句是否只由环境变量赋值/操作符组成(如 `A=1 B=$C`)。
func allAssignments(toks []string) bool {
	for _, t := range toks {
		if isShellOperator(t) {
			continue
		}
		if !identAssignRe.MatchString(t) {
			return false
		}
	}
	return true
}

// countBraces 统计一条语句里的花括号净深度(用于跨语句跳过 `name() { … }` 函数体)。
func countBraces(toks []string) int {
	d := 0
	for _, t := range toks {
		if t == "{" {
			d++
		} else if t == "}" {
			d--
		}
	}
	return d
}

// splitShellStatements 按**未被引用/未被嵌套**的 `;` `&&` `||` `|` `&` 换行把命令切成语句,
// 跳过单双引号、反斜杠转义,以及 `$( … )` / `${ … }` / `( … )` 内部。
func splitShellStatements(s string) []string {
	out := []string{}
	var cur strings.Builder
	var quote byte
	escaped := false
	depth := 0
	flush := func() {
		out = append(out, cur.String())
		cur.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && quote != '\'' {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			cur.WriteByte(c)
			continue
		case '$':
			if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{') {
				depth++
				cur.WriteByte(c)
				cur.WriteByte(s[i+1])
				i++
				continue
			}
			cur.WriteByte(c)
			continue
		case '(':
			depth++
			cur.WriteByte(c)
			continue
		case ')', '}':
			if depth > 0 {
				depth--
			}
			cur.WriteByte(c)
			continue
		}
		if depth > 0 {
			cur.WriteByte(c)
			continue
		}
		if c == ';' || c == '&' || c == '|' || c == '\n' {
			flush()
			for i+1 < len(s) && (s[i+1] == '&' || s[i+1] == '|' || s[i+1] == ';') {
				i++
			}
			continue
		}
		cur.WriteByte(c)
	}
	flush()
	return out
}

// shlexSplit 与桌面端 shlexSplit 等价的简易分词:支持 "…" / '…' 引用与反斜杠转义,
// 并把 shell 操作符拆成独立 token。
func shlexSplit(text string) []string {
	toks := []string{}
	var cur strings.Builder
	var quote byte
	escaped := false
	emit := func() {
		if cur.Len() > 0 {
			toks = append(toks, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && quote != '\'' {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			continue
		case ' ', '\t', '\r', '\n':
			emit()
			continue
		case '{':
			// `{{VAR}}` 是一个整体(内置变量占位符会原样留在 startup 里等启动阶段
			// 填充),不能像普通 `{` 那样被拆成 `{` `{` `VAR` `}` `}`。
			if end := tmplTokenLen(text[i:]); end > 0 {
				cur.WriteString(text[i : i+end])
				i += end - 1
				continue
			}
		case ';', '&', '|', '>', '<', '(', ')', '}':
			emit()
			toks = append(toks, string(c))
			continue
		}
		cur.WriteByte(c)
	}
	if escaped {
		cur.WriteByte('\\')
	}
	emit()
	return compactOperators(toks)
}

// tmplTokenLen 判断 s 是否以 `{{NAME}}` 开头,返回它的字节长度(不是则 0)。
func tmplTokenLen(s string) int {
	if !strings.HasPrefix(s, "{{") {
		return 0
	}
	if m := tmplRe.FindString(s); m != "" && strings.HasPrefix(s, m) {
		return len(m)
	}
	return 0
}

// compactOperators 把相邻操作符合并(`&`+`&` → `&&`,`2`+`>` → `2>` 等)。
func compactOperators(toks []string) []string {
	out := make([]string, 0, len(toks))
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if i+1 < len(toks) {
			switch t + toks[i+1] {
			case "&&", "||", ">>", "<<", ";;", "2>":
				out = append(out, t+toks[i+1])
				i++
				continue
			}
			if t == "2" && toks[i+1] == ">>" {
				out = append(out, "2>>")
				i++
				continue
			}
		}
		out = append(out, t)
	}
	return out
}

func normalizeProgram(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "$(pwd)", ".")
	p = strings.ReplaceAll(p, "$PWD", ".")
	p = strings.TrimPrefix(p, "/home/container/")
	p = strings.TrimPrefix(p, "/mnt/server/")
	for strings.HasPrefix(p, "././") {
		p = p[2:]
	}
	return strings.TrimSpace(p)
}

type eggCommandResult struct {
	program string
	args    []string
	// order 是候选在 startup 里出现的次序(只在同分时用来保持稳定)。
	order int
	// needsXvfb 表示这条语句用了 xvfb-run/Xvfb/xpra(无头 X server)。
	needsXvfb bool
}

// eggLaunchInfo 是从 startup 里解析出的「启动方式」元信息,
// 供启动前的依赖自检使用(缺 wine/proton/xvfb 时给可执行的中文提示)。
type eggLaunchInfo struct {
	// Launcher 是保留型包装器(wine/wine64/proton/mono),空串表示原生程序。
	Launcher string
	// Target 是被包装器拉起的可执行文件(通常是 Windows 的 .exe)。
	Target string
	// NeedsXvfb 表示 startup 依赖 xvfb-run。
	NeedsXvfb bool
}

func containsXvfbTool(toks []string) bool {
	for _, t := range toks {
		switch strings.ToLower(t) {
		case "xvfb-run", "xvfb", "xvfb-run.sh", "xpra", "x11vnc":
			return true
		}
	}
	return false
}

// hasTargetArg 判断参数流里是否有"真正的目标程序"(Windows 可执行文件)。
// 保留型包装器只有拿到目标才算真的启动了服务端;否则它只是一条空包装语句。
func hasTargetArg(args []string) bool {
	for _, a := range args {
		if windowsExeRe.MatchString(a) {
			return true
		}
	}
	return false
}

// statementScore 给一条候选打分,越大越像"真正启动服务端的那一条":
// 保留型包装器 + 真实目标(`proton run ./X.exe …`)100,像服务端本体的程序 90,
// 其它普通程序 60,裸程序 40,安装器/更新器 30,纯环境工具 10;
// 同分时参数多的胜出(容器前缀已经剥掉,参数越多越可能是真正那一条)。
func statementScore(c eggCommandResult) int {
	low := strings.ToLower(strings.TrimSpace(c.program))
	base := 60
	switch {
	case wrapperPrograms[low]:
		if hasTargetArg(c.args) {
			base = 100
		} else {
			base = 20
		}
	case envToolPrograms[low]:
		base = 10
	case installerToolRe.MatchString(filepathBase(low)):
		base = 30
	case isServerLikeProgram(low):
		base = 90
	case len(c.args) == 0:
		base = 40
	}
	n := len(c.args)
	if n > 20 {
		n = 20
	}
	return base + n
}

// filepathBase 取路径最后一段(参数化程序名里可能带目录)。
func filepathBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// 同分时取**靠后**的那条:egg 的 startup 习惯是最后一条才真正拉起服务端
// (Factorio 先 `--create` 建存档、再 `--start-server` 开服)。
func pickEggCommand(cands []eggCommandResult) eggCommandResult {
	best := cands[0]
	bestScore := statementScore(best)
	for _, c := range cands[1:] {
		if s := statementScore(c); s >= bestScore {
			best, bestScore = c, s
		}
	}
	return best
}

// startup 应当已经完成 {{VAR}} 默认值替换(见 eggGames)。
func eggCommand(startup string, defaults map[string]string) (string, []string) {
	prog, args, _ := eggCommandInfo(startup, defaults)
	return prog, args
}

// eggCommandInfo 与 eggCommand 相同,额外返回启动方式元信息(包装器/目标/是否需要 xvfb)。
func eggCommandInfo(startup string, defaults map[string]string) (string, []string, eggLaunchInfo) {
	_ = defaults
	stmts := splitShellStatements(startup)
	candidates := []eggCommandResult{}
	blockDepth := 0
	// braceDepth>0 表示正处在 `name() { … }` 函数体内:函数体里的语句(通常是 rcon/tail
	// 之类的收尾动作)会被 `;` 切成多条独立语句,必须按花括号配对整块跳过。
	braceDepth := 0
	for _, stmt := range stmts {
		toks := shlexSplit(stmt)
		if len(toks) == 0 {
			continue
		}
		head := strings.ToLower(toks[0])
		if braceDepth > 0 {
			braceDepth += countBraces(toks)
			continue
		}
		if fnDefRe.MatchString(toks[0]) || isFnDefTokens(toks) {
			braceDepth += countBraces(toks)
			if braceDepth < 0 {
				braceDepth = 0
			}
			continue
		}
		if blockDepth > 0 {
			// 块内:只跟踪嵌套与结束
			if shellBlockStart[head] {
				blockDepth++
			} else if shellBlockEnd[head] {
				blockDepth--
			}
			continue
		}
		if shellBlockStart[head] {
			blockDepth++
			continue
		}
		if shellBlockEnd[head] {
			continue
		}
		if identAssignRe.MatchString(toks[0]) && allAssignments(toks) {
			continue // 整条语句只是环境变量赋值
		}
		if shellPreamble[head] { // 准备动作
			continue
		}
		prog, args := commandFromTokens(toks)
		if prog == "" {
			continue
		}
		prog = normalizeProgram(prog)
		if prog == "" {
			continue
		}
		candidates = append(candidates, eggCommandResult{
			program: prog, args: args, order: len(candidates),
			needsXvfb: containsXvfbTool(toks),
		})
	}
	if braceDepth > 0 && len(candidates) == 0 {
		return "", nil, eggLaunchInfo{}
	}
	if len(candidates) == 0 {
		return "", nil, eggLaunchInfo{}
	}
	best := pickEggCommand(candidates)
	info := eggLaunchInfo{NeedsXvfb: best.needsXvfb}
	if wrapperPrograms[strings.ToLower(best.program)] {
		info.Launcher = strings.ToLower(best.program)
		info.Target = firstWindowsExe(best.args)
	} else if isWindowsExe(best.program) {
		// 没有包装器的裸 .exe:Linux 上同样跑不起来(仍然算 Windows 服务端)。
		info.Target = best.program
	}
	return best.program, best.args, info
}

// isServerLikeProgram 判断候选程序是否像游戏服务端本体(排除 *Parser/rcon 这类辅助程序)。
func isServerLikeProgram(p string) bool {
	low := strings.ToLower(p)
	if strings.Contains(low, "configparser") || strings.HasSuffix(low, "parser") {
		return false
	}
	for _, kw := range []string{
		"shipping", "server", "dedicated", "srcds", "_server", "game",
		".x86_64", ".sh", "hlds", "bedrock", "terraria", "valheim", "rustdedicated",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// commandFromTokens 在**单条语句**里定位可执行程序与参数(桌面端 findExecutableAndArgs 的移植)。
// 包装器分两类:保留型(wine/wine64/proton/mono)在目标是 .exe/.bat/.cmd 时作为程序名返回,
// 它自己的 `-标志`(以及 `proton run`)进参数,**换一个包装器会把上一层的标志丢掉**;
// 剥除型(xvfb-run/xvfb/winetricks/…)整段跳过,连它的 `-标志` 一起丢。
func commandFromTokens(toks []string) (string, []string) {
	n := len(toks)
	i := 0
	skipNext := false
	wrapper := ""
	wrapperArgs := []string{}
	for ; i < n; i++ {
		tok := toks[i]
		if skipNext {
			skipNext = false
			continue
		}
		low := strings.ToLower(tok)
		if wrapperPrograms[low] {
			// 新的保留型包装器:上一层的标志属于外层包装器(如 xvfb-run),不能跟着走。
			wrapper = low
			wrapperArgs = wrapperArgs[:0]
			i++
			if low == "proton" && i < n && strings.ToLower(toks[i]) == "run" {
				wrapperArgs = append(wrapperArgs, toks[i])
				i++
			}
			for i < n && strings.HasPrefix(toks[i], "-") {
				wrapperArgs = append(wrapperArgs, toks[i])
				i++
			}
			i--
			continue
		}
		if stripWrapperPrograms[low] {
			// 纯前导工具:跳过它自己与它的标志,继续找真正的程序。
			i++
			for i < n && strings.HasPrefix(toks[i], "-") {
				i++
			}
			i--
			continue
		}
		if eq := strings.IndexByte(tok, '='); eq > 0 && identOnlyRe.MatchString(tok[:eq]) {
			if len(tok) == eq+1 {
				skipNext = true
			}
			continue
		}
		if isShellOperator(tok) {
			continue
		}
		// 未解析出来的命令替换(`$(…)`)不是程序名,跳过
		if strings.HasPrefix(tok, "$(") || strings.HasPrefix(tok, "${") || tok == "$" {
			continue
		}
		// Windows 可执行文件:保留 proton/wine 包装器,否则 Linux 上无从启动
		if wrapper != "" && windowsExeRe.MatchString(tok) {
			args := append([]string{}, wrapperArgs...)
			args = append(args, normalizeProgram(tok))
			args = append(args, collectArgs(toks, i+1)...)
			return wrapper, args
		}
		return tok, collectArgs(toks, i+1)
	}
	if wrapper != "" { // 只有 wrapper(如 `wine {{SERVER_EXECUTABLE}}`)
		return wrapper, append([]string{}, wrapperArgs...)
	}
	return "", nil
}

// collectArgs 与桌面端一致:遇到 shell 停止词 / 新命令 / 重定向就停止收集。
func collectArgs(toks []string, start int) []string {
	out := []string{}
	for j := start; j < len(toks); j++ {
		tok := toks[j]
		low := strings.ToLower(tok)
		if shellStopwords[low] || strings.HasPrefix(low, "--pid=") {
			break
		}
		// 新的 `./程序` 或容器绝对路径表示下一条命令;但若上一个 token 是不带 `=` 的
		// `-opt`(在等一个值),这里的 `./x` 其实是它的取值(如 `-logFile ./logs/current.log`)。
		if strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "/home/container") ||
			strings.HasPrefix(tok, "/mnt/server") {
			prev := ""
			if len(out) > 0 {
				prev = out[len(out)-1]
			}
			if !(strings.HasPrefix(prev, "-") && !strings.Contains(prev, "=")) {
				break
			}
		}
		if isShellOperator(tok) {
			break
		}
		if assignDollarRe.MatchString(tok) || assignEmptyRe.MatchString(tok) {
			continue
		}
		out = append(out, tok)
	}
	// 参数里以 `$` 结尾通常是 `$(…)` 被分词切断留下的残渣,去掉。
	if n := len(out); n > 0 && strings.HasSuffix(out[n-1], "$") {
		out[n-1] = strings.TrimSuffix(out[n-1], "$")
	}
	// 丢弃重定向残留(2> > >> <)
	cleaned := out[:0]
	for _, a := range out {
		switch a {
		case "2>", ">", ">>", "<", "2>&1", "&>", "2>>":
			continue
		}
		cleaned = append(cleaned, a)
	}
	return cleaned
}
