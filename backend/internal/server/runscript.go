package server

// Forge 和 NeoForge 通过记录类型和实际参数文件识别。生成 start.sh 时保留安装器的 run.sh。

import (
	"path/filepath"
	"strings"
)

// argFileVarName 是生成脚本里保存参数文件路径的变量名(已知路径与运行时现找都写进它)。
const argFileVarName = "ARGS_FILE"

// forgeArgFileGlobs 是运行时现找参数文件的两种安装布局(Forge / NeoForge)。
// 已知实物时脚本里写死相对路径;未知时用这两个 glob 现找,不硬拼版本号。
var forgeArgFileGlobs = []string{
	"libraries/net/minecraftforge/forge/*/unix_args.txt",
	"libraries/net/neoforged/neoforge/*/unix_args.txt",
}

// ForgeFamilyArgsFile 返回服务器目录里 Forge/NeoForge 参数文件的**相对**路径
// (libraries/**/unix_args.txt,找不到返回空串)。与 manager.buildCmd 用同一个探测函数,
// 保证「生成的脚本」和「点启动服务器」看到的是同一份产物。
func ForgeFamilyArgsFile(dir string) string { return forgeArgsFile(dir) }

// IsForgeFamilyServer 判断这台服务器是不是「Forge/NeoForge 直启型」。
//
// 判据(不出现"核心名是不是 run.sh"这类字符串判断):
//   - server_type ∈ {forge, neoforge}(整合包转换登记的类型,见 ModpackServerType)→ 是;
//   - server_type ∈ {steam, bedrock, custom, external}:这几类在 manager.buildCmd 里
//     各有自己的启动语义(egg 程序 / BDS 可执行文件 / 用户自带脚本),一律**不是** ——
//     真 Steam 服哪怕核心恰好叫 run.sh,也保持原有的「自带启动脚本」保护不变;
//   - 其余(java):按**服务器目录实际产物**判断 —— 目录里有 libraries/**/unix_args.txt
//     就是 Forge/NeoForge 布局(预装包 / 手工放进去的),看不到就不算。
func IsForgeFamilyServer(rec Record, dir string) bool {
	typ := strings.ToLower(strings.TrimSpace(rec.Type))
	switch typ {
	case "steam", "bedrock", "custom", "external":
		return false
	}
	return isForgeType(typ) || (strings.TrimSpace(dir) != "" && forgeArgsFile(dir) != "")
}

func isForgeType(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "forge", "neoforge":
		return true
	}
	return false
}

// ForgeFamilyScripts 生成 Forge/NeoForge 的 start.sh / start.bat 正文。
//
// 命令行与 manager.buildCmd 的 Java 分支**逐项一致**(解锁实验性 JVM 参数 → 内存 →
// 记录里的 JVM 参数 → @unix_args.txt → nogui),因此「用生成的脚本起服」与
// 「点 CCGSL 的启动服务器」等效;run.sh 与安装器附带的 user_jvm_args.txt 都不参与
// (后者会覆盖记录里的内存设置,CCGSL 自己的启动路径也不读它)。
//
// 找不到 unix_args.txt(类型已登记为 forge/neoforge 但转换没跑完 / 产物被删)时
// **不硬拼版本号**:脚本在运行时按两种安装布局现找一次,找不到就给出可读原因退出。
func ForgeFamilyScripts(rec Record, dir string) (sh, bat string) {
	java := strings.TrimSpace(rec.JavaPath)
	if java == "" {
		java = "java"
	}
	argFile := launchArgsFile(rec, dir)
	if argFile == "" && !hasJavaEntryPoint(jvmArgsOf(rec.Args)) && !strings.EqualFold(filepath.Ext(rec.CoreFile), ".jar") {
		// 非 JAR 记录需要安装产生的参数文件。脚本可在安装完成后重新查找。
		argFile = argFileVarPlaceholder
	}
	argv := javaLaunchArgs(rec, argFile, isForgeType(rec.Type))
	return renderForgeSh(java, argv, argFile), renderForgeBat(java, argv, argFile)
}

// argFileVarPlaceholder 是 argv 里「参数文件路径写在脚本变量 $ARGS_FILE 中」的占位标记。
// 它只在本文件的渲染阶段出现,永远不会成为最终脚本里的字面量。
const argFileVarPlaceholder = "\x00ARGS_FILE\x00"

// renderForgeSh 渲染 start.sh:bash + set -euo pipefail + cd 到脚本所在目录(可移植)。
func renderForgeSh(java string, argv []string, argRef string) string {
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("# CCGSL 生成的 Forge/NeoForge 启动脚本(直启:不依赖安装器附带的 run.sh)\n")
	b.WriteString("#\n")
	b.WriteString("# 命令行与 CCGSL 的「启动服务器」一致:\n")
	b.WriteString("#   <java> -XX:+UnlockExperimentalVMOptions <内存/JVM 参数> @<unix_args.txt> nogui\n")
	b.WriteString("# 内存/JVM 参数取自 CCGSL 里这台服务器的设置;安装器附带的 run.sh 会改读\n")
	b.WriteString("# user_jvm_args.txt,本脚本不读它 —— 两者不要混用(改内存请改服务器设置后重新生成)。\n")
	b.WriteString("#\n")
	b.WriteString("# 用法: ./start.sh [额外程序参数]  (额外参数追加在 nogui 之后)\n")
	b.WriteString("set -euo pipefail\n\n")
	b.WriteString("# 切到脚本所在目录(=服务器目录):从任意路径调用都能跑,脚本里全是相对路径。\n")
	b.WriteString("cd -- \"$(cd -- \"$(dirname -- \"${BASH_SOURCE[0]}\")\" && pwd)\"\n\n")
	b.WriteString("JAVA=" + shQuote(java) + "\n")
	if argRef != "" {
		b.WriteString(forgeArgFileBlock(argRef))
	}
	b.WriteString("\nexec \"$JAVA\" " + joinShArgs(argv, argRef) + " \"$@\"\n")
	return b.String()
}

// forgeArgFileBlock 渲染「参数文件路径」的赋值 + 存在性检查(bash 段)。
func forgeArgFileBlock(argFile string) string {
	var b strings.Builder
	if argFile != argFileVarPlaceholder {
		b.WriteString(argFileVarName + "=" + shQuote(argFile) + "\n")
		b.WriteString("if [ ! -f \"$" + argFileVarName + "\" ]; then\n")
		b.WriteString("  echo \"找不到 Forge/NeoForge 启动参数文件: $" + argFileVarName + "\" >&2\n")
		b.WriteString("  echo \"服务器可能还没安装完成:请先在 CCGSL 里完成整合包转换 / 服务端安装\" >&2\n")
		b.WriteString("  exit 1\n")
		b.WriteString("fi\n")
		return b.String()
	}
	// 未知:运行时按两种安装布局现找(不硬拼版本号,升级/换加载器也不用重生成)。
	b.WriteString("shopt -s nullglob\n")
	b.WriteString(argFileVarName + "_FILES=(" + strings.Join(forgeArgFileGlobs, " ") + ")\n")
	b.WriteString("if [ ${#" + argFileVarName + "_FILES[@]} -eq 0 ]; then\n")
	b.WriteString("  echo \"找不到 Forge/NeoForge 启动参数文件(libraries/ 下没有 unix_args.txt)\" >&2\n")
	b.WriteString("  echo \"服务器可能还没安装完成:请先在 CCGSL 里完成整合包转换 / 服务端安装\" >&2\n")
	b.WriteString("  exit 1\n")
	b.WriteString("fi\n")
	b.WriteString(argFileVarName + "=\"${" + argFileVarName + "_FILES[0]}\"\n")
	return b.String()
}

// renderForgeBat 渲染 start.bat(与 start.sh 同一条命令行;path 分隔符换成 '\')。
func renderForgeBat(java string, argv []string, argRef string) string {
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("rem CCGSL 生成的 Forge/NeoForge 启动脚本(直启:不依赖安装器附带的 run.sh)\r\n")
	b.WriteString("cd /d %~dp0\r\n")
	if argRef != "" && argRef != argFileVarPlaceholder {
		b.WriteString("set \"" + argFileVarName + "=" + windowsArgFilePath(argRef) + "\"\r\n")
		b.WriteString("if not exist \"%" + argFileVarName + "%\" (\r\n")
		b.WriteString("  echo 找不到 Forge/NeoForge 启动参数文件: %" + argFileVarName + "% 1>&2\r\n")
		b.WriteString("  exit /b 1\r\n")
		b.WriteString(")\r\n")
	} else if argRef == argFileVarPlaceholder {
		b.WriteString("set \"" + argFileVarName + "=\"\r\n")
		b.WriteString("for %%f in (" + windowsGlobList() + ") do if not defined " + argFileVarName + " set \"" +
			argFileVarName + "=%%~ff\"\r\n")
		b.WriteString("if not defined " + argFileVarName + " (\r\n")
		b.WriteString("  echo 找不到 Forge/NeoForge 启动参数文件(unix_args.txt) 1>&2\r\n")
		b.WriteString("  exit /b 1\r\n")
		b.WriteString(")\r\n")
	}
	b.WriteString("\"" + java + "\" " + joinBatArgs(argv, argRef) + " %*\r\n")
	return b.String()
}

// windowsGlobList 把两种安装布局的 glob 转成 cmd 的 for 列表(反斜杠分隔)。
func windowsGlobList() string {
	out := make([]string, 0, len(forgeArgFileGlobs))
	for _, g := range forgeArgFileGlobs {
		out = append(out, `"`+windowsArgFilePath(g)+`"`)
	}
	return strings.Join(out, " ")
}

// windowsArgFilePath 把相对参数文件路径的 '/' 换成 Windows 的 '\'。
func windowsArgFilePath(p string) string { return strings.ReplaceAll(p, "/", `\`) }

// joinShArgs 把 argv 渲染成 sh 的实参:一律单引号引用,参数文件那一项引用脚本变量。
func joinShArgs(argv []string, argRef string) string {
	out := make([]string, 0, len(argv))
	for _, a := range argv {
		if a == "@"+argRef {
			out = append(out, "\"@$"+argFileVarName+"\"")
			continue
		}
		out = append(out, shQuote(a))
	}
	return strings.Join(out, " ")
}

// joinBatArgs 把 argv 渲染成 bat 的实参(参数文件那一项引用 cmd 变量)。
func joinBatArgs(argv []string, argRef string) string {
	out := make([]string, 0, len(argv))
	for _, a := range argv {
		if a == "@"+argRef {
			out = append(out, "\"@%"+argFileVarName+"%\"")
			continue
		}
		out = append(out, "\""+strings.ReplaceAll(a, `"`, `""`)+"\"")
	}
	return strings.Join(out, " ")
}

// shQuote 单引号引用一个实参(把内部的单引号按 POSIX 规则转义)。
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
