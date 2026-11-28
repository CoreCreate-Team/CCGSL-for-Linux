// 本文件是「Linux 侧扩展参数」的说明账本(产品决定 2026-09-24)。
//
// 背景:commit 6da99c1 把 44 个共有工具的 inputSchema 对齐到 Windows 桌面目录
// (core/CCGSLMcpServerToolCatalog.cpp),广告面因此**收窄**成桌面那套参数名。但
// 处理器仍然认 Linux 侧的历史参数(服务器名别名、版本别名、版本钉选、来源选择、
// 下载上限……,见 install_addon_test.go 的 TestHandlersStillAcceptLinuxAliases):
// 能用的参数不让模型看见,等于能力静默消失。
//
// 规则(两条都不能破):
//  1. **Schema 逐字节不动** —— 广告面仍然等于桌面契约(tool_parity_test.go 钉住);
//  2. 只在 **Description 末尾**追加一句显式标记的说明(桌面原文保持在前,parity 意图
//     仍然可见):`<桌面原文> 本面板 additionally accepts: <扩展参数>`。
//
// 因此这里的每条 keys 都必须真的**不在** inputSchema 里(linux_extras_test.go 对账),
// 不能拿它当第二份参数表用。
package mcp

import "strings"

// linuxAddendumMarker 是附加说明的固定前缀(测试按它切分「桌面原文」与「附加句子」)。
const linuxAddendumMarker = " 本面板 additionally accepts: "

// linuxAddendum 是某个工具的一条附加说明。
//
//   - tool:注册表里的真实名(带 `ccgsl.` 前缀);
//   - keys:这条说明点名的扩展参数键(逐个必须不在该工具的 inputSchema 里,测试对账);
//   - text:追加到描述末尾的句子(不含前缀,前缀由 marker 提供)。
type linuxAddendum struct {
	tool string
	keys []string
	text string
}

// nameAliasAddendum 是「name ↔ server_name 别名」的通用句子:同一件事在生命周期/
// 日志/文件/设置类工具上重复出现,文案保持一致,避免十几份措辞各写各的。
//
// extra 是**多出来的那个别名**,base 是参数表里广告的那个名字 —— 注意方向要写对:
// start_server 广告的是 name,所以它的扩展名是 server_name(name 的别名);
// read_server_log 广告的是 server_name,扩展名才是 name(server_name 的别名)。
func nameAliasAddendum(extra, base string) string {
	return extra + "(" + base + " 的别名)。"
}

// linuxParamAddenda 逐条列出「桌面契约没广告、处理器仍然认」的扩展参数。
// 顺序按工具注册顺序,方便与 tools/list 对照。
var linuxParamAddenda = []linuxAddendum{
	{
		tool: "ccgsl.create_server",
		keys: []string{"server_type", "loader", "core_file_name", "min_memory", "max_memory",
			"server_name", "server", "game_version", "mc"},
		text: "server_type/loader(type 的别名)、core_file_name(core_file 的别名)、" +
			"min_memory/max_memory(与 min_memory_mb/max_memory_mb 同义)、" +
			"server_name/server(name 的别名)、game_version/mc(mc_version 的别名)。",
	},
	{
		tool: "ccgsl.start_server",
		keys: []string{"server_name"},
		text: nameAliasAddendum("server_name", "name"),
	},
	{
		tool: "ccgsl.stop_server",
		keys: []string{"server_name"},
		text: nameAliasAddendum("server_name", "name"),
	},
	{
		tool: "ccgsl.send_server_command",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.read_server_log",
		keys: []string{"name", "tail", "limit", "last_lines"},
		text: "name(server_name 的别名)、tail/limit/last_lines(lines 的别名)。",
	},
	{
		tool: "ccgsl.analyze_server_log",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.check_java",
		keys: []string{"game_version", "server_name", "name"},
		text: "game_version(mc_version 的别名)、server_name/name" +
			"(可以完全不给 mc_version:只给服务器名时按它记录里的版本判定)。",
	},
	{
		tool: "ccgsl.download_core",
		keys: []string{"server_name", "name", "loader", "server_type", "core_type",
			"game_version", "version", "build_number"},
		text: "server_name/name(只给服务器名时用记录里的类型与版本推断;" +
			"不给时下到数据目录 Downloads/)、loader/server_type/core_type(type 的别名)、" +
			"game_version/version(mc_version 的别名)、build_number(build 的别名)。",
	},
	{
		tool: "ccgsl.read_server_properties",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.write_server_file",
		keys: []string{"name", "file", "file_name", "filename", "relative_path", "target",
			"text", "data", "body", "value"},
		text: "name(server_name 的别名)、file/file_name/filename/relative_path/target" +
			"(path 的别名)、text/data/body/value(content 的别名)。",
	},
	{
		tool: "ccgsl.search_addons",
		keys: []string{"source", "category", "mc_version", "server_name"},
		text: "source(modrinth/hangar/all)、category(plugin/mod)、" +
			"mc_version(与 game_version 同义)、" +
			"server_name(按该服务器的版本与加载器填充过滤条件;name 亦可)。",
	},
	{
		tool: "ccgsl.install_addon",
		keys: []string{"id", "name_query", "source", "version_key", "version_id", "max_mb",
			"world", "name", "type", "server_type", "game_version",
			"project", "project_id", "project_slug"},
		text: "id(项目 slug/id,等同 slug)、name_query(项目名查询)、" +
			"source(modrinth/hangar/all,桌面版没有来源选择)、" +
			"version_key/version_id(版本钉选:Modrinth release id / Hangar 版本名,缺省取最新)、" +
			"max_mb(直链下载大小上限,MB,缺省 256)、world(基岩版附加包的目标世界)、" +
			"name(server_name 或插件/模组名的别名)、type/server_type(loader 的别名)、" +
			"game_version(mc_version 的别名)、project/project_id/project_slug(id 的别名);" +
			"category=bedrock_addon 与 mc_version 沿用参数表里的语义(与 url/file_name 直链配合)。",
	},
	{
		tool: "ccgsl.list_installed_addons",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.recommend_addons",
		keys: []string{"server_name", "name", "loader", "type", "server_type"},
		text: "server_name/name(按该服务器的类型推荐)、loader/type/server_type(core_type 的别名)。",
	},
	{
		tool: "ccgsl.list_scheduled_tasks",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.backup_server",
		keys: []string{"name"},
		text: "name(server_name 的别名);另外:给了 dest 时**正本仍留在数据目录 Backups/**" +
			"(面板的备份列表可见),返回里 backup_path/backup_name 是正本、dest 是交付路径、" +
			"delivery 说明交付方式(none/same/hardlink/copy)。",
	},
	{
		tool: "ccgsl.backup_server_saves",
		keys: []string{"name"},
		text: "name(server_name 的别名);另外:给了 dest 时**正本仍留在数据目录 Backups/**" +
			"(面板的备份列表可见),返回里 backup_path/backup_name 是正本、dest 是交付路径、" +
			"delivery 说明交付方式(none/same/hardlink/copy)。",
	},
	{
		tool: "ccgsl.create_steam_server",
		keys: []string{"server_name", "game", "game_key", "game_name", "app_id"},
		text: "server_name(name 的别名)、game/game_key/game_name(appid 也可给游戏名或内部键)、" +
			"app_id(appid 的别名)。",
	},
	{
		tool: "ccgsl.list_server_files",
		keys: []string{"name", "file", "dir", "file_name", "relative_path", "target"},
		text: "name(server_name 的别名)、file/dir/file_name/relative_path/target(path 的别名)。",
	},
	{
		tool: "ccgsl.read_server_file",
		keys: []string{"name", "file", "file_name", "filename", "relative_path", "target",
			"tail", "limit", "last_lines"},
		text: "name(server_name 的别名)、file/file_name/filename/relative_path/target" +
			"(path 的别名)、tail/limit/last_lines(lines 的别名)。",
	},
	{
		tool: "ccgsl.delete_server_file",
		keys: []string{"name", "file", "file_name", "filename", "relative_path", "target"},
		text: "name(server_name 的别名)、file/file_name/filename/relative_path/target(path 的别名)。",
	},
	{
		tool: "ccgsl.move_server_file",
		keys: []string{"name", "source", "src", "path", "target", "dest", "destination",
			"new_name", "new_path"},
		text: "name(server_name 的别名)、source/src/path(from 的别名)、" +
			"target/dest/destination/new_name/new_path(to 的别名)。",
	},
	{
		tool: "ccgsl.get_server_status",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.get_server_port",
		keys: []string{"name"},
		text: nameAliasAddendum("name", "server_name"),
	},
	{
		tool: "ccgsl.update_server_settings",
		keys: []string{"name", "properties", "props", "values", "reboot", "restart_server"},
		text: "name(server_name 的别名)、properties/props/values(settings 的别名)、" +
			"restart_server/reboot(restart 的别名)。",
	},
	{
		tool: "ccgsl.update_server",
		keys: []string{"loader", "mc_version", "core_file_name", "memory_mb", "output_decoding",
			"server_name"},
		text: "loader/type/server_type(服务器类型)、mc_version/game_version(游戏版本)、" +
			"core_file_name/core_file/core(核心文件名)、" +
			"memory_mb/memory/ram_mb(一次给出最小/最大内存)、" +
			"min_memory/max_memory(min_memory_mb/max_memory_mb 的别名)、output_decoding(控制台输出编码)、" +
			"server_name(name 的别名)、rename_to(new_name 的别名)。",
	},
	{
		tool: "ccgsl.delete_server",
		keys: []string{"server_name"},
		text: nameAliasAddendum("server_name", "name"),
	},
}

// applyLinuxParamAddenda 在注册表建好之后逐条追加说明。
//
// 只改 Description(末尾追加),**不动 Schema** —— 广告面必须继续等于桌面契约。
// 幂等:已经带过标记的描述不再重复追加(重复注册/多次调用都安全)。
func applyLinuxParamAddenda(tools []Tool) {
	for i := range tools {
		for _, ad := range linuxParamAddenda {
			if tools[i].Name != ad.tool {
				continue
			}
			if strings.Contains(tools[i].Description, linuxAddendumMarker) {
				break
			}
			tools[i].Description += linuxAddendumMarker + ad.text
			break
		}
	}
}
