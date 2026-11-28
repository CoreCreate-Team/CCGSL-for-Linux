package ai

import "strings"

// 本文件是「工具名消毒 / 写操作门禁」的**单一实现**。
//
// 权威来源(只读):Windows 桌面 ccgsl @ d77b7d1
//   - core/CCGSLLocalAgent.cpp:558-602(出站 dsName、入站 dsRestore、四处消毒)
//   - core/CCGSLMcpTools.h:63-81(writeToolNames 14 条,含 F-175 补入的 create_server)
//
// ⚠ 桌面端**曾经**有一个"按主机名决定要不要消毒"的谓词(dsStyle = base 里含
// api.deepseek.com)。它在 commit 241b266(2026-09-23)被整段删除,原因实测:
// tools[] 挂在**每一个 round-0 请求**上,任何非 api.deepseek.com 的后端都会因为
// 工具名里的点号直接 HTTP 400(Invalid 'tools[0].function.name': string does not
// match pattern)。⇒ 这里**无条件**消毒,**不要**再引入主机白名单/条件谓词。

// ---- 1) 出站:模型侧安全名(. → _) ----

// wireToolName 把内部工具名(`ccgsl.foo`)换成模型侧安全名(`ccgsl_foo`)。
// OpenAI 兼容接口的 function name 只允许 ^[a-zA-Z0-9_-]+$,点号非法。
func wireToolName(name string) string {
	return strings.ReplaceAll(name, ".", "_")
}

// ---- 2) 入站:还原(ccgsl_ → ccgsl.,只换第 5 个字符) ----

// internalToolName 把模型侧(或操作卡里)的工具名还原成内部真实名。
//
// 与桌面端 dsRestore 逐字等价:只有 `ccgsl_` 前缀才还原,且**只**把那一个下划线换成点
// (工具名里其余下划线是名字的一部分,如 delete_server_file,绝不能全换)。
// 本函数在**门禁与分发之前**调用一次,因此:
//   - 写操作门禁看到的是真实名(isWriteTool 的表是点号名);
//   - MCP 注册表查得到(注册键是点号名);
//   - 步骤标题/动作名映射(toolAction)也拿到真实名 ⇒ 界面中文标签在消毒名下依然有效。
func internalToolName(name string) string {
	if !strings.HasPrefix(name, "ccgsl_") {
		return name
	}
	return "ccgsl." + name[len("ccgsl_"):]
}

// ---- 3)/4) 系统提示与历史消息内容:全局 ccgsl. → ccgsl_ ----

// scrubToolNames 把一段自由文本里的 `ccgsl.` 全部改写成 `ccgsl_`。
//
// 用途(与桌面端 regex_replace(R"(ccgsl\.)","ccgsl_") 同一件事):
//   - 系统提示里的工具示例(桌面 CCGSLLocalAgent.cpp:624);
//   - 回放给模型的历史消息内容(桌面 :628)。
//
// 目的:模型看到的**名字形式与 tools[] 里 advertised 的一致**,不会照抄示例里的点号名。
func scrubToolNames(s string) string {
	return strings.ReplaceAll(s, "ccgsl.", "ccgsl_")
}

// ---- 写操作门禁名单 ----

// desktopWriteToolNames 是桌面端**唯一**的写工具名单(14 条)。
//
// 顺序与 core/CCGSLMcpTools.h:63-81 的 writeToolNames() 一致;最后一条
// ccgsl.create_server 是 F-175 补进来的("创建服务器会写 serverconfig/<name>/ 与
// 服务器目录"),此前 13 条漏了它。
var desktopWriteToolNames = []string{
	"ccgsl.write_server_file",
	"ccgsl.send_server_command",
	"ccgsl.install_addon",
	"ccgsl.delete_server",
	"ccgsl.update_server_settings",
	"ccgsl.update_launcher_settings",
	"ccgsl.delete_server_file",
	"ccgsl.move_server_file",
	"ccgsl.backup_server",
	"ccgsl.backup_server_saves",
	"ccgsl.update_server",
	"ccgsl.update_scheduled_tasks",
	"ccgsl.create_steam_server",
	"ccgsl.create_server",
}

// linuxOnlyWriteToolNames 是**桌面端目录里没有对应工具**、但会写服务器目录的 Linux 工具。
//
// 只有 ccgsl.import_modpack(导入整合包 = 建服/下载/解包/写服务器目录,桌面端没有这个工具)。
// 桌面端 14 条里没有它,不是因为"它不算写",而是因为桌面端没有这个功能;照抄 14 条
// 会让它在 Linux 上变成**免同意直接执行**,那是在移植一个不存在的安全边界。
// 其余 Linux-only/桌面端非写工具(install_core、get_modpack_status)与桌面端的
// download_core 同类(download_core 不在桌面端写名单里)⇒ 不加进来。
var linuxOnlyWriteToolNames = []string{
	"ccgsl.import_modpack",
}

// aiWriteToolNames 是 AI 循环**实际**使用的写门禁名单 = 桌面端 14 条 + Linux-only 的补集。
// 导出给测试与报告对账用(报告里逐条列出与桌面端的差集)。
func aiWriteToolNames() []string {
	out := make([]string, 0, len(desktopWriteToolNames)+len(linuxOnlyWriteToolNames))
	out = append(out, desktopWriteToolNames...)
	out = append(out, linuxOnlyWriteToolNames...)
	return out
}

var aiWriteToolSet = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range aiWriteToolNames() {
		m[n] = true
	}
	return m
}()

// isWriteTool 判定一个工具名是否属于写门禁名单(桌面端 14 条 + Linux-only 补集)。
//
// 入参可以是消毒名(ccgsl_create_server)或真实名(ccgsl.create_server)——
// 调用点已统一在门禁之前还原,这里再兜一次底,避免"少还原一处 = 门禁静默失效"。
func isWriteTool(name string) bool {
	return aiWriteToolSet[internalToolName(name)]
}

// ---- 高风险「永远逐次确认」名单 ----
//
// 🚨 这张表是**安全边界**,不是"桌面端 parity"的一部分:桌面端只有一张 14 条写名单、
// 没有等级概念(A3 §9.6),所以移植版让命中同意词的一轮里"任何写工具"都能跑 —— 那正是
// 本次要收回的地方。产品决定:**高风险动作永远要一张单独点过的操作卡,同意词不算**。
//
// ⚠ 任何名字取反/消毒都要先 internalToolName 还原:门禁在链路里可能拿到 ccgsl_xxx
// (模型回下划线名)或 ccgsl.xxx(卡片/内部调用),两种形态必须同一裁决。
var alwaysConfirmToolNames = []string{
	// —— 一、移植前的 TrustConfirm 名单 ——
	//       70153b6 backend/internal/mcp/mcp.go:206-217 `destructiveTools`
	//       (同一份表在 70153b6:220-231 的 ToolTier 里判成 TrustConfirm)。
	"ccgsl.delete_server",            // 连目录文件一起删,不可恢复
	"ccgsl.delete_server_file",       // 删服务器目录里的文件
	"ccgsl.move_server_file",         // 可能覆盖/移动存档
	"ccgsl.write_server_file",        // 任意路径写文件
	"ccgsl.send_server_command",      // 下发任意控制台命令(op/ban/kick/…)
	"ccgsl.update_server_settings",   // 可改端口/视图距离等运行参数
	"ccgsl.update_launcher_settings", // 改启动器设置
	"ccgsl.update_scheduled_tasks",   // 改定时任务(定时重启/备份)
	"ccgsl.backup_server",            // 在用户磁盘上写大文件
	"ccgsl.backup_server_saves",      // 同上,存档维度
	// —— 二、产品决定(2026-09-24)从建设类收回的 5 条 ——
	//       移植前它们**故意**被判为建设类:70153b6 backend/internal/mcp/mcp.go:190-201
	//       `constructiveTools` 里逐条列着 start_server / stop_server / install_java /
	//       download_core / install_core,注释写的是"桌面端不在门禁里"。
	//       移植后因此变成**零授权**可执行(见 d851041 的 commit message 第六节自述),
	//       现在收回:它们与上面 10 条同级。
	"ccgsl.start_server",  // 拉起真实进程:占端口/吃内存
	"ccgsl.stop_server",   // 打断在线玩家:可能丢未保存数据
	"ccgsl.install_java",  // 往用户机器上装/下载 JDK
	"ccgsl.download_core", // 在用户磁盘上写大文件
	"ccgsl.install_core",  // 改写服务器目录:换/装核心
}

var alwaysConfirmToolSet = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range alwaysConfirmToolNames {
		m[n] = true
	}
	return m
}()

// isAlwaysConfirmTool 判定工具是否属于「永远逐次确认」的高风险名单。
// 两种名字形态(ccgsl.x / ccgsl_x)都命中。
func isAlwaysConfirmTool(name string) bool {
	return alwaysConfirmToolSet[internalToolName(name)]
}

// toolGate 是门禁对**单个工具调用**的裁决。
type toolGate int

const (
	// gateFree 不在门禁名单里:直接执行(只读工具)。
	gateFree toolGate = iota
	// gateConsent 构建类操作，显示列明工具范围的任务卡。
	gateConsent
	// gateAlwaysConfirm 高风险操作，显示逐项确认卡。
	gateAlwaysConfirm
)

// toolGateOf 是门禁的**唯一裁决入口**。两件事的顺序不能反:
//  1. 先判高风险名单(否则 write_server_file 这种既在写名单又在高风险名单里的会走错);
//  2. 再判写名单(桌面 14 条 + ccgsl.import_modpack)。
func toolGateOf(name string) toolGate {
	n := internalToolName(name)
	if isAlwaysConfirmTool(n) {
		return gateAlwaysConfirm
	}
	if isWriteTool(n) {
		return gateConsent
	}
	return gateFree
}
