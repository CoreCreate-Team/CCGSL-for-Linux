package server

// modpackrecord.go —— 「整合包转换产出的服务器记录」的唯一决策点。
//
// 为什么单独一份:界面导入(api/modpack.go)与 AI 导入(mcp/mcp.go)必须用**同一套**判据。
// 两处都曾按**核心文件名**判断类型:
//
//	if strings.HasSuffix(coreFile, "run.sh") { rec.Type = "steam" }
//
// 而 Forge/NeoForge 整合包转换出的核心恰好就是 run.sh(见 modpack.installForgeFamily
// 重写的启动脚本)→ 整合包服被误记成 Steam 游戏服,前端据此把「在线玩家 / 模组插件 /
// 配置概览」三块面板与「备份存档 / 备份服务器 / 生成启动脚本」三个按钮整块隐藏,
// 设置页隐藏 Java/内存/JVM/更换核心并改渲染 Steam egg 变量卡。核心文件名只说明
// 「怎么起」,**说明不了「是不是 Steam 游戏服」**,判据只能是加载器。
//
// 把决策收敛到这里是为了让界面导入与 AI 导入不可能再分叉(两处调用同一个函数)。

import "strings"

// ModpackServerType 由整合包清单声明的加载器决定 server_type。
//
//   - forge / neoforge → 同名 server_type:前端 isJava 判据是
//     `t !== 'bedrock' && t !== 'steam' && t !== 'custom' && t !== 'external'`,
//     天然相容;mods.LoaderForServerType / DirForLoader 也认这两个名字,
//     模组目录(mods/)与上游加载器过滤都对;
//   - fabric / quilt / 空 / 其它 → "java"(与修复前 Fabric 包的行为完全一致)。
//
// **绝不返回 "steam"**:整合包转换永远不会产出 Steam 游戏服(Steam 服的核心、
// 启动参数、egg 变量都来自 steam 包,与整合包无关)。认不出加载器时也只能退到
// "java" —— Java 版 MC 服的最保守记法(写 eula/server.properties、显示完整功能),
// 而不是把那三块面板连带隐藏掉。
func ModpackServerType(loader string) string {
	switch l := strings.ToLower(strings.TrimSpace(loader)); l {
	case "forge", "neoforge":
		return l
	default:
		return "java"
	}
}

// ModpackRecord 构造整合包转换完成后要落库的服务器记录(api 与 mcp 共用)。
//
// AcceptEULA 留空，由 Manager.Create 按「自动同意 Mojang EULA」设置写入。
func ModpackRecord(name, coreFile, loader, mcVersion, javaPath string, minMemMB, maxMemMB int) Record {
	return Record{
		Name: name, Type: ModpackServerType(loader), Version: mcVersion, CoreFile: coreFile,
		JavaPath: javaPath, MinMemMB: minMemMB, MaxMemMB: maxMemMB,
		OutputDecode: "utf-8", InputEncode: "follow",
	}
}
