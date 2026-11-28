package mods

// loader.go —— 加载器(loader)名的**唯一来源**。
//
// 加载器名在 REST、MCP、模组搜索、整合包导入、服务器类型推断里被反复比较与分派
// (全仓 121 处字面量)。同一份知识被复制成多份判定链时,漏改一处就出现
// 「REST 认得、MCP 不认得」这种静默不一致(smell-check F-69)。这个文件收敛三样东西:
//
//  1. 名字常量(Loader*)与全量清单(AllLoaders)—— 唯一一份「有哪些加载器」;
//  2. 归一化(NormalizeLoader)与匹配(IsModrinthLoader / DirForLoader /
//     LoaderForServerType)—— 前端/上游传来的写法差异只在这里处理;
//  3. 「从字符串猜加载器」的可复用判定(LoaderHint / FirstLoaderHint / HintsFromString)
//     —— 只统一「哪个词对应哪个加载器」,各调用方自己的**优先级顺序**仍留在调用方,
//     因为它们的优先级本来就不同(detectCoreType 先认 Bukkit 系,MCP 推荐先认
//     NeoForge/Forge)。

import "strings"

// 加载器名(对外契约:进 JSON、进上游查询参数、进目录归属判定,只能加不能改)。
const (
	LoaderForge      = "forge"
	LoaderNeoForge   = "neoforge"
	LoaderFabric     = "fabric"
	LoaderQuilt      = "quilt"
	LoaderPaper      = "paper"
	LoaderPurpur     = "purpur"
	LoaderFolia      = "folia"
	LoaderSpigot     = "spigot"
	LoaderBukkit     = "bukkit"
	LoaderLeaves     = "leaves"
	LoaderLeaf       = "leaf"
	LoaderASPaper    = "aspaper"
	LoaderPufferfish = "pufferfish"
	LoaderCanvas     = "canvas"
	LoaderMohist     = "mohist"
	LoaderArclight   = "arclight"
	LoaderBanner     = "banner"
	LoaderMagma      = "magma"
	LoaderVelocity   = "velocity"
	LoaderWaterfall  = "waterfall"
	LoaderBungeeCord = "bungeecord"
	// 下面几个只作为核心名/服务器类型出现(没有对应的模组安装目录)。
	LoaderBedrock = "bedrock"
	LoaderVanilla = "vanilla"
)

// allLoaders 是全部已知加载器名(顺序固定:先模组加载器,再 Bukkit 系与代理端)。
// 注意 neoforge 必须排在 forge 之前 —— "neoforge" 含有 "forge",按顺序取第一个命中
// 才能得到 NeoForge。
var allLoaders = []string{
	LoaderFabric, LoaderQuilt, LoaderNeoForge, LoaderForge,
	LoaderPaper, LoaderPurpur, LoaderFolia, LoaderSpigot, LoaderBukkit,
	LoaderLeaves, LoaderLeaf, LoaderASPaper, LoaderPufferfish, LoaderCanvas,
	LoaderMohist, LoaderArclight, LoaderBanner, LoaderMagma,
	LoaderVelocity, LoaderWaterfall, LoaderBungeeCord,
	LoaderBedrock, LoaderVanilla,
}

// AllLoaders 返回全部已知加载器名的副本(调用方不该改这个清单)。
func AllLoaders() []string {
	out := make([]string, len(allLoaders))
	copy(out, allLoaders)
	return out
}

// LoaderHint 是一条「字符串里出现哪个关键词 → 判成哪个加载器」的判定规则。
type LoaderHint struct {
	// Keywords 是判定关键词,任一命中即算命中(例如 bukkit 与 craftbukkit 同为 bukkit)。
	Keywords []string
	// Loader 是命中后返回的加载器名,取值来自上面的 Loader* 常量。
	Loader string
}

// FirstLoaderHint 按 hints 给出的顺序(= 优先级)返回第一个命中的加载器名;
// 都不命中返回 fallback。low 必须是**已小写**的字符串(调用方自己 ToLower,
// 避免每次判定都重复转换)。
func FirstLoaderHint(low string, hints []LoaderHint, fallback string) string {
	for _, h := range hints {
		for _, kw := range h.Keywords {
			if matchesLoaderHint(low, kw) {
				return h.Loader
			}
		}
	}
	return fallback
}

// HintsFromString 返回 s 里提及的全部加载器名(大小写不敏感,按 allLoaders 顺序去重)。
// 用于「这句话可能说的是哪个加载器」这类需要**候选集**的场景;只要一个答案时用
// FirstLoaderHint 并显式给出优先级。
func HintsFromString(s string) []string {
	low := strings.ToLower(s)
	out := []string{}
	for _, l := range allLoaders {
		if matchesLoaderHint(low, l) {
			out = append(out, l)
		}
	}
	return out
}

func matchesLoaderHint(low, keyword string) bool {
	if keyword != LoaderLeaf {
		return strings.Contains(low, keyword)
	}
	// Leaf is a distinct mirror product. Match the full token in filenames,
	// URLs and descriptions so unrelated names such as "cloverleaf" stay unknown.
	for _, token := range strings.FieldsFunc(low, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		if token == keyword {
			return true
		}
	}
	return false
}

// loaderByServerType 把服务器类型(server.Record.Type / 核心名)映射成上游 Modrinth
// 认识的加载器名;查不到返回空字符串(不做加载器过滤),目录归属仍按 ServerLoader 决定。
var loaderByServerType = map[string]string{
	LoaderPaper: LoaderPaper, LoaderPurpur: LoaderPurpur, LoaderFolia: LoaderFolia,
	LoaderSpigot: LoaderSpigot, LoaderBukkit: LoaderBukkit,
	LoaderLeaves: LoaderPaper, LoaderLeaf: LoaderPaper, LoaderASPaper: LoaderPaper,
	LoaderPufferfish: LoaderPaper, LoaderCanvas: LoaderFolia,
	LoaderFabric: LoaderFabric, LoaderQuilt: LoaderQuilt,
	LoaderForge: LoaderForge, LoaderNeoForge: LoaderNeoForge,
	LoaderMohist: LoaderForge, LoaderArclight: LoaderForge,
	LoaderBanner: LoaderForge, LoaderMagma: LoaderForge,
	LoaderVelocity: LoaderVelocity, LoaderWaterfall: LoaderWaterfall,
	LoaderBungeeCord: LoaderBungeeCord,
}

// NormalizeLoader 归一前端/服务器传来的加载器名(小写去空格),
// 并把 CurseForge 的 modLoaderType 数字(1=Forge/4=Fabric/5=Quilt/6=NeoForge)翻译成名字。
func NormalizeLoader(loader string) string {
	v := strings.ToLower(strings.TrimSpace(loader))
	switch v {
	case "1":
		return LoaderForge
	case "4":
		return LoaderFabric
	case "5":
		return LoaderQuilt
	case "6":
		return LoaderNeoForge
	}
	return v
}

// LoaderForServerType 由服务器类型推断加载器(前端没传 loader 时的兜底)。
func LoaderForServerType(serverType string) string {
	return loaderByServerType[NormalizeLoader(serverType)]
}

// IsModrinthLoader 判断是否为 Modrinth 认识的加载器名
// (不认识的杂项不能当 loaders facet 发给上游,否则恒返回空列表)。
func IsModrinthLoader(loader string) bool {
	switch NormalizeLoader(loader) {
	case LoaderFabric, LoaderQuilt, LoaderForge, LoaderNeoForge,
		LoaderPaper, LoaderSpigot, LoaderPurpur, LoaderBukkit, LoaderFolia,
		LoaderVelocity, LoaderWaterfall, LoaderBungeeCord,
		"datapack", "iris", "optifine", "liteloader", "modloader", "rift",
		LoaderCanvas, "sponge":
		return true
	}
	return false
}

// DirForLoader 返回安装目标目录名(mods/ 或 plugins/)。
// loader 为空或不认识时回退到服务器类型的规则(ServerLoader)。
func DirForLoader(loader, serverType string) string {
	switch NormalizeLoader(loader) {
	case LoaderPaper, LoaderPurpur, LoaderFolia, LoaderSpigot, LoaderBukkit,
		LoaderLeaves, LoaderLeaf, LoaderASPaper, LoaderPufferfish, LoaderCanvas,
		LoaderVelocity, LoaderWaterfall, LoaderBungeeCord:
		return "plugins"
	case LoaderFabric, LoaderQuilt, LoaderForge, LoaderNeoForge,
		LoaderMohist, LoaderArclight:
		return "mods"
	}
	return ServerLoader(serverType)
}
