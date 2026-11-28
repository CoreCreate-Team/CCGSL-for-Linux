// 本文件提供 steam 型服务器的启动程序/参数自愈与运行依赖自检:
//
//	ResolveLaunch          —— 按**当前**游戏定义 + **实际部署目录**重新解析启动程序/参数;
//	CheckWindowsLaunchDeps —— Windows 服务端需要的 wine/proton/xvfb 依赖自检(只提示,不自动安装)。
//
// 自愈只在现记录确实起不来时才改(程序在目录与 PATH 上都找不到),用户自己填的可用程序
// 一律不动;解析落到真实文件上(支持 egg 通配写法 `*-Linux-Shipping`),并以同 AppID
// 的 egg 定义兜底(内置定义过期的第二条防线);解析不到时给出「需要重新部署」的明确文案。
package steam

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// LaunchPlan 是一次「启动程序解析」的结果(纯计算,不写盘)。
type LaunchPlan struct {
	AppID    string   `json:"appid"`
	GameKey  string   `json:"game_key,omitempty"`
	GameName string   `json:"game_name,omitempty"`
	Program  string   `json:"program"`
	Args     []string `json:"args"`
	// StopCommands 是停止命令(落盘到记录的 stop_commands),自愈时与启动程序一起
	// 同步;Pterodactyl egg 用 `^C` 表示 Ctrl-C。
	StopCommands []string `json:"stop_commands,omitempty"`
	// Launcher 是保留型包装器(wine/wine64/proton/mono),空串表示原生程序。
	Launcher string `json:"launcher,omitempty"`
	// NeedsXvfb 表示该 egg 的启动命令里用了 xvfb-run/Xvfb(无头 X server)。
	NeedsXvfb bool `json:"needs_xvfb,omitempty"`
	// WindowsServer 表示启动目标是 Windows 可执行文件(.exe/.bat/.cmd)。
	WindowsServer  bool `json:"windows_server,omitempty"`
	ProgramChanged bool `json:"program_changed"`
	ArgsChanged    bool `json:"args_changed"`
	StopChanged    bool `json:"stop_changed"`
	// MissingDeps 是缺失的运行依赖命令(wine/proton/xvfb-run…)。
	MissingDeps []string `json:"missing_deps,omitempty"`
	DepsHint    string   `json:"deps_hint,omitempty"`
	// NeedRedeploy 为 true 时表示按当前定义也找不到可执行产物,必须重新部署。
	NeedRedeploy bool   `json:"need_redeploy,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// Notes 是给用户看的中文说明(启动前会写进控制台)。
	Notes []string `json:"notes,omitempty"`
}

func (p LaunchPlan) Changed() bool { return p.ProgramChanged || p.ArgsChanged || p.StopChanged }

// ResolveLaunch 按当前游戏定义与实际部署目录重新解析启动程序与参数。
//
//	dir        服务器目录(部署目录)
//	appid      记录里的 Version 字段(steam 型即 Steam 专服 AppID)
//	curProgram 记录里的 core_file_name 现值
//	curArgs    记录里的 args 现值
//	curStop    记录里的 stop_commands 现值
func ResolveLaunch(dir, appid, curProgram string, curArgs, curStop []string) LaunchPlan {
	plan := LaunchPlan{
		AppID:        strings.TrimSpace(appid),
		Program:      strings.TrimSpace(curProgram),
		Args:         append([]string(nil), curArgs...),
		StopCommands: append([]string(nil), curStop...),
	}
	game, ok := GameByAppID(plan.AppID)
	if plan.AppID == cryofallAppID && (cryofallManagedRecord(plan.Program, plan.Args) ||
		(ok && cryofallStockDefinition(game) && cryofallStockLaunch(plan.Program, plan.Args))) {
		plan.GameKey, plan.GameName = game.Key, game.NameCN
		return resolveCryofallPrivateLaunch(dir, plan, curProgram, curArgs)
	}
	if !ok {
		// 自定义 AppID / 不在注册表里:不猜,保持原样(只做依赖检查)。
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"记录里的 AppID %q 不在内置/egg 注册表里,跳过启动程序自动修正(如启动失败请在「服务器设置」里核对启动程序)", plan.AppID))
		plan.MissingDeps, plan.DepsHint = missingLauncherDeps(plan.Program, false)
		return plan
	}
	plan.GameKey, plan.GameName = game.Key, game.NameCN
	if plan.AppID == deadMatterAppID {
		checkDeadMatterLaunch(dir, &plan)
		if plan.NeedRedeploy {
			return plan
		}
	}

	// 停止命令修复(**独立于**启动程序是否过期):当前定义是「发信号」型(控制字符,
	// `^C` = Ctrl-C)而记录里不是时同步。幸福工厂/幻兽帕鲁这类 UE 专服的控制台**不认**
	// `quit`/`shutdown` 文本停止命令,只能发信号;定义本身是文本停止命令时不动记录(用户可能自己改过)。
	if def := gameStopCommands(game); isControlStopCommand(def[0]) && !sameStringList(def, curStop) {
		plan.StopCommands = def
		plan.StopChanged = true
	}

	// (1) 现记录的程序还能用吗?能用就**一个字都不改**(用户自定义优先)。
	if programUsable(dir, plan.Program) {
		plan.Launcher = launcherOf(plan.Program)
		plan.NeedsXvfb = game.NeedsXvfb
		plan.WindowsServer = isWindowsExe(plan.Program) ||
			(plan.Launcher != "" && anyWindowsExe(plan.Args))
		// (1b) 记录参数为空(空列表是「卡片本身没写参数」的特征)且程序仍与当前定义
		// **完全一致**时采纳定义参数 —— 旧记录的程序可用,上面的分支会直接返回,不在这里
		// 补的话修好的参数永远落不到旧记录上。有任何自定义痕迹就一个字都不动。
		if len(nonEmptyArgs(plan.Args)) == 0 && sameProgram(plan.Program, game.Program) {
			if defArgs := ResolveArgs(game, nil); len(defArgs) > 0 {
				plan.Args = defArgs
				plan.ArgsChanged = true
				plan.Notes = append(plan.Notes, fmt.Sprintf(
					"启动参数为空,已按当前游戏定义补上默认参数(旧记录来自「卡片还没有默认参数」的旧版本):%s",
					displayArgs(defArgs)))
			}
		}
		plan.Notes = append(plan.Notes,
			fmt.Sprintf("启动程序已就绪: %s(%s)", plan.Program, plan.GameName))
		if plan.StopChanged {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"停止命令已按当前游戏定义修正(旧值: %s → 新值: %s);该游戏的控制台不认文本停止命令,需用 ^C 发送 Ctrl-C 信号",
				displayArgs(curStop), displayArgs(plan.StopCommands)))
		}
		plan.MissingDeps, plan.DepsHint = missingLauncherDeps(plan.Program, game.NeedsXvfb)
		return plan
	}

	// (2) 现记录的程序不可用:按当前游戏定义重新解析。
	cand, found := pickLaunchCandidate(dir, game)
	if !found {
		plan.NeedRedeploy = true
		plan.Reason = fmt.Sprintf(
			"启动程序 %q 在服务器目录里不存在,按当前游戏定义「%s」也没能定位到可执行产物"+
				"(期望 %s)。请在「Steam 游戏」页对这台服务器重新部署一次;"+
				"若文件其实已下载完整,也可以在「服务器设置」里手动填写启动程序",
			plan.Program, plan.GameName, describeCandidates(game))
		plan.Notes = append(plan.Notes, "自动修正失败: "+plan.Reason)
		return plan
	}

	plan.Program = cand.program
	plan.ProgramChanged = !sameProgram(plan.Program, curProgram)
	plan.Args = cand.args
	if !sameArgs(plan.Args, curArgs) {
		plan.ArgsChanged = true
	}
	plan.Launcher = launcherOf(cand.program)
	plan.NeedsXvfb = cand.needsXvfb
	plan.WindowsServer = isWindowsExe(cand.program) || (plan.Launcher != "" && anyWindowsExe(plan.Args))
	if plan.ProgramChanged {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"已按当前游戏定义自动修正启动程序: %s → %s(%s)", displayProgram(curProgram), plan.Program, plan.GameName))
	}
	if plan.ArgsChanged {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"启动参数已同步为当前游戏定义的默认值(旧值: %s);如需自定义请在「服务器设置」里重新填写",
			displayArgs(curArgs)))
	}
	if plan.StopChanged {
		plan.Notes = append(plan.Notes, fmt.Sprintf(
			"停止命令已同步为当前游戏定义(旧值: %s → 新值: %s)",
			displayArgs(curStop), displayArgs(plan.StopCommands)))
	}
	plan.MissingDeps, plan.DepsHint = missingLauncherDeps(plan.Program, game.NeedsXvfb, plan.Args)
	return plan
}

// CheckWindowsLaunchDeps 检查 Windows 服务端所需的运行依赖。
//
// 返回 nil 表示不需要(原生程序)或依赖齐全;否则返回**可执行**的中文提示。
// CCGSL 只检测与提示,**不自动安装**任何系统包。
func CheckWindowsLaunchDeps(program string, needsXvfb bool, args ...[]string) error {
	var programArgs []string
	if len(args) > 0 {
		programArgs = args[0]
	}
	missing, hint := missingLauncherDeps(program, needsXvfb, programArgs)
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%s", hint)
}

// missingLauncherDeps 报告启动所缺的命令,并给出可执行的安装提示。
func missingLauncherDeps(program string, needsXvfb bool, args ...[]string) ([]string, string) {
	low := launcherOf(program)
	if low == "" && isWindowsExe(program) {
		// 裸 .exe(egg 里没带包装器):Linux 上同样要靠 wine 才能跑。
		low = "wine"
	}
	var missing []string
	if low != "" {
		switch low {
		case "wine", "wine64":
			// wine / wine64 是同一套运行时,装哪个都行。
			if !commandAvailable("wine") && !commandAvailable("wine64") {
				missing = append(missing, "wine")
			}
		default:
			if !commandAvailable(low) {
				missing = append(missing, low)
			}
		}
	}
	// java / dotnet 这类「运行时宿主」:程序名本身就是解释器,系统必须提供它,
	// 否则会以 `exec: "dotnet": executable file not found in $PATH` 之类的英文错误收场。
	if host := runtimeHostOf(program); host != "" && !commandAvailable(host) {
		missing = append(missing, host)
	}
	if needsXvfb && !commandAvailable("xvfb-run") {
		missing = append(missing, "xvfb-run")
	}
	if len(missing) == 0 {
		return nil, ""
	}
	sort.Strings(missing)
	var targetArgs []string
	if len(args) > 0 {
		targetArgs = args[0]
	}
	return missing, windowsDepsHint(program, targetArgs, missing, needsXvfb)
}

// runtimeHostOf 返回「运行时宿主」命令名(java / dotnet):它就是最终程序,后面跟的是
// 类文件/程序集,必须由系统提供,缺了要给出可执行的安装提示。与 launcherOf 的区别:
// 后者返回**包装器**(wine/proton/mono,后面还要跟一个 Windows 目标程序)。
func runtimeHostOf(program string) string {
	base := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(program)), "./")
	switch base {
	case "java", "dotnet":
		return base
	}
	return ""
}

// runtimeHostHint 生成「缺 java/dotnet」的可执行中文提示。
func runtimeHostHint(host string, missing []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "该游戏需要 %s 才能运行,但当前系统缺少: %s。\n", host, strings.Join(missing, "、"))
	pkg, alt := "", ""
	switch host {
	case "java":
		pkg = "openjdk-17-jre-headless"
		alt = "dnf install java-17-openjdk-headless"
		b.WriteString("这款游戏的服务端是 Java 程序(server.jar),需要 JRE/JDK;" +
			"也可以改装 openjdk-21-jre-headless 或系统的 default-jre-headless,并在「服务器设置」里指定 java 路径。\n")
	case "dotnet":
		pkg = "dotnet-runtime-8.0"
		alt = "dnf install dotnet-runtime-8.0"
		b.WriteString("这款游戏的服务端是 .NET 程序(*.dll),需要 .NET 运行时;" +
			"Debian/Ubuntu 需要先按微软文档添加 Microsoft 软件源" +
			"(https://learn.microsoft.com/dotnet/core/install/linux-debian),再安装下面的包。\n")
	default:
		pkg = host
		alt = host
	}
	b.WriteString("请在服务器上以 root 执行(CCGSL 不会自动安装系统包):\n")
	fmt.Fprintf(&b, "  sudo apt-get update && sudo apt-get install -y %s\n", pkg)
	fmt.Fprintf(&b, "(Debian/Ubuntu;CentOS/RHEL 用 %s)\n", alt)
	b.WriteString("如果这款游戏另有自带运行时的 Linux 服务端,建议改用那个版本重新部署。")
	return b.String()
}

// windowsDepsHint 生成可执行的中文修复提示(含 Debian/Ubuntu 命令)。
func windowsDepsHint(program string, args []string, missing []string, needsXvfb bool) string {
	if host := runtimeHostOf(program); host != "" {
		return runtimeHostHint(host, missing)
	}
	pkgs := []string{}
	if containsString(missing, "wine") {
		pkgs = append(pkgs, "wine")
	}
	if containsString(missing, "xvfb-run") {
		pkgs = append(pkgs, "xvfb")
	}
	pkgList := strings.Join(pkgs, " ")
	target := firstWindowsExe(args)
	var b strings.Builder
	if target != "" {
		fmt.Fprintf(&b, "该游戏的服务端是 Windows 程序(%s),在 Linux 上必须借助 %s 运行,", target, orDefault(program, "wine"))
	} else {
		fmt.Fprintf(&b, "该游戏需要 %s 才能运行,", orDefault(program, "wine"))
	}
	fmt.Fprintf(&b, "但当前系统缺少: %s。\n", strings.Join(missing, "、"))
	b.WriteString("请在服务器上以 root 执行(CCGSL 不会自动安装系统包):\n")
	if pkgList != "" {
		fmt.Fprintf(&b, "  sudo apt-get update && sudo apt-get install -y %s\n", pkgList)
	} else {
		b.WriteString("  sudo apt-get update && sudo apt-get install -y wine xvfb\n")
	}
	if containsString(missing, "proton") {
		b.WriteString("(上面这条装的是 wine —— 可以把它当作 proton 的替代:在「服务器设置」里把启动程序改成 wine)\n")
	}
	// RHEL 那一行按**实际缺的包**给,不要无条件写 wine。
	rhel := []string{}
	if containsString(missing, "wine") {
		rhel = append(rhel, "wine")
	}
	if containsString(missing, "xvfb-run") {
		rhel = append(rhel, "xorg-x11-server-Xvfb")
	}
	if containsString(missing, "proton") {
		rhel = append(rhel, "wine")
	}
	if len(rhel) == 0 {
		rhel = append(rhel, missing...)
	}
	fmt.Fprintf(&b, "(Debian/Ubuntu;CentOS/RHEL 用 dnf install %s)\n", strings.Join(rhel, " "))
	if containsString(missing, "proton") {
		b.WriteString("proton 需要额外安装 Steam 客户端/Proton 运行时(或 GE-Proton),并把 proton 放进 PATH;" +
			"也可以改用 wine 启动(在「服务器设置」把启动程序改成 wine)\n")
	}
	if needsXvfb {
		b.WriteString("该游戏的服务端需要无头 X 环境(xvfb-run),只装 wine 还不够。\n")
	}
	b.WriteString("如果这款游戏另有 Linux 原生服务端,建议改用 Linux 版本重新部署(不要强制下载 Windows 版本)。")
	return b.String()
}

// launchCandidate 是一份「启动程序 + 参数」候选:程序与参数必须成对,不能混搭
// (内置定义的参数与 egg 的参数不是一回事)。
type launchCandidate struct {
	program   string
	args      []string
	needsXvfb bool
	source    string
}

// 顺序:内置定义 → 同 AppID 的 egg 定义(内置过期时的第二道防线)。每份定义先看真实
// 文件(含 `*` 通配),再看保留型包装器(proton/wine —— 缺的是**系统依赖**而非产物)。
func pickLaunchCandidate(dir string, game Game) (launchCandidate, bool) {
	cands := candidateLaunches(game)
	// 第一轮:能落到真实文件的候选(最可靠),把通配/相对写法**解析成真实路径**
	// (egg 里常见 `./Engine/Binaries/Linux/*-Linux-Shipping` 这类写法)。
	for _, c := range cands {
		if launcherOf(c.program) != "" {
			continue
		}
		if p, ok := locateProgram(dir, c.program); ok {
			c.program = p
			return c, true
		}
	}
	// 第二轮:包装器候选;目标 .exe 是相对路径时要求它确实已在目录里
	// (否则是「还没部署」而不是「程序名不对」)。
	for _, c := range cands {
		if launcherOf(c.program) == "" {
			continue
		}
		if target := firstWindowsExe(c.args); target != "" && !filepath.IsAbs(target) {
			if _, ok := locateProgram(dir, target); !ok {
				continue
			}
		}
		return c, true
	}
	return launchCandidate{}, false
}

// candidateLaunches 列出该游戏所有候选启动配置(内置定义 + 同 AppID 的 egg 定义)。
func candidateLaunches(game Game) []launchCandidate {
	out := []launchCandidate{{
		program: strings.TrimSpace(game.Program), args: ResolveArgs(game, nil),
		needsXvfb: game.NeedsXvfb, source: "内置定义",
	}}
	// 同 AppID 的 egg 定义兜底:内置定义过期时,egg 里通常是社区跟随游戏更新维护的产物名。
	if egg, ok := eggGameByAppID(game.AppID); ok {
		dup := false
		for _, c := range out {
			if sameProgram(c.program, egg.Program) && sameArgs(c.args, ResolveArgs(egg, nil)) {
				dup = true
			}
		}
		if !dup {
			out = append(out, launchCandidate{
				program: strings.TrimSpace(egg.Program), args: ResolveArgs(egg, nil),
				needsXvfb: egg.NeedsXvfb, source: egg.EggFile,
			})
		}
	}
	// 去掉 `./` 前缀的等价写法。
	for _, c := range append([]launchCandidate(nil), out...) {
		if trimmed := strings.TrimPrefix(c.program, "./"); trimmed != c.program {
			c.program = trimmed
			out = append(out, c)
		}
	}
	return out
}

// candidatePrograms 列出该游戏所有可能的启动程序写法(仅用于错误文案)。
func candidatePrograms(game Game) []string {
	out := []string{}
	for _, c := range candidateLaunches(game) {
		if strings.TrimSpace(c.program) == "" {
			continue
		}
		dup := false
		for _, e := range out {
			if sameProgram(e, c.program) {
				dup = true
			}
		}
		if !dup {
			out = append(out, c.program)
		}
	}
	return out
}

// describeCandidates 生成「期望的产物」说明(仅用于错误文案)。
func describeCandidates(game Game) string {
	cands := candidatePrograms(game)
	if len(cands) == 0 {
		return "未定义启动程序"
	}
	return strings.Join(cands, " / ")
}

// locateProgram 判断一个程序写法能否落到真实文件上,返回可用于启动的路径或写法
// (与 internal/server 的 resolveProgramPath 等价,那边用于启动期校验):
//   - 目录内的相对/绝对路径(支持 `*` 通配,egg 里常见 `*-Linux-Shipping`);
//   - 没有路径分隔符时回退 PATH(wine/proton/java/dotnet 这类包装器)。
func locateProgram(dir, bin string) (string, bool) {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return "", false
	}
	if strings.ContainsAny(bin, "*?[") {
		pattern := bin
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(dir, pattern)
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return "", false
		}
		sort.Strings(matches)
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && !st.IsDir() {
				rel, rerr := filepath.Rel(dir, m)
				if rerr == nil && !strings.HasPrefix(rel, "..") {
					return filepath.ToSlash(rel), true
				}
				return m, true
			}
		}
		return "", false
	}
	if filepath.IsAbs(bin) {
		if st, err := os.Stat(bin); err == nil && !st.IsDir() {
			return bin, true
		}
		return "", false
	}
	if st, err := os.Stat(filepath.Join(dir, bin)); err == nil && !st.IsDir() {
		return filepath.ToSlash(bin), true
	}
	if !strings.ContainsAny(bin, `/\`) {
		if p, err := exec.LookPath(bin); err == nil {
			return p, true
		}
	}
	return "", false
}

// programUsable 判断记录里现存的启动程序是否可用。
//
// 保留型包装器(wine/proton/mono)只要**定义正确**就算可用:它们缺的是系统依赖,
// 由 missingLauncherDeps 单独报告,不能判成「需要重新部署」。
func programUsable(dir, program string) bool {
	program = strings.TrimSpace(program)
	if program == "" {
		return false
	}
	if launcherOf(program) != "" {
		return true
	}
	_, ok := locateProgram(dir, program)
	return ok
}

// launcherOf 返回保留型包装器名(小写),不是包装器则返回空串。
func launcherOf(program string) string {
	low := strings.ToLower(strings.TrimSpace(program))
	low = strings.TrimPrefix(low, "./")
	if wrapperPrograms[low] {
		return low
	}
	return ""
}

// isWindowsExe 判断是否为 Windows 可执行文件。
func isWindowsExe(p string) bool { return windowsExeRe.MatchString(strings.TrimSpace(p)) }

// anyWindowsExe 判断参数流里是否有 Windows 可执行文件。
func anyWindowsExe(args []string) bool {
	for _, a := range args {
		if isWindowsExe(a) {
			return true
		}
	}
	return false
}

// firstWindowsExe 返回参数流里第一个 Windows 可执行文件(用于可读提示)。
func firstWindowsExe(args []string) string {
	for _, a := range args {
		if isWindowsExe(a) {
			return a
		}
	}
	return ""
}

// commandAvailable 判断命令是否在 PATH 上可执行。
func commandAvailable(name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// sameProgram 比较两个程序写法是否等价(忽略 ./ 前缀与大小写)。
func sameProgram(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimPrefix(s, "./")
		return filepath.ToSlash(s)
	}
	return norm(a) == norm(b)
}

// isControlStopCommand 判断停止命令是否是「发信号」型(`^C` / ctrl_c 等控制字符)。
func isControlStopCommand(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "ctrl-c", "ctrl_c", "ctrl+c", "^c":
		return true
	}
	// 通用 `^X` 写法
	return len(s) == 2 && s[0] == '^'
}

// gameStopCommands 取游戏定义里的停止命令列表(空定义时回落 quit)。
func gameStopCommands(g Game) []string {
	stop := strings.TrimSpace(g.StopCommand)
	if stop == "" {
		stop = "quit"
	}
	return []string{stop}
}

// sameStringList 逐项比较字符串切片。
func sameStringList(a, b []string) bool { return sameArgs(a, b) }

// sameArgs 逐项比较参数。
func sameArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// nonEmptyArgs 返回参数里非空白的项(用于判断「记录的参数是不是空的」):
// 只含空串/空白的参数列表在语义上就是空。
func nonEmptyArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.TrimSpace(a) != "" {
			out = append(out, a)
		}
	}
	return out
}

// displayProgram / displayArgs 生成日志里的「旧值」展示。
func displayProgram(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "(空)"
	}
	return p
}

func displayArgs(args []string) string {
	if len(args) == 0 {
		return "(空)"
	}
	if len(args) > 6 {
		return strings.Join(args[:6], " ") + fmt.Sprintf(" …(共 %d 项)", len(args))
	}
	return strings.Join(args, " ")
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
