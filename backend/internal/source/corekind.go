// corekind.go —— 「Java 核心」与「基岩版核心」的边界(唯一判定点)。
//
// 为什么要单独一个文件:创云镜像的 API 在 openapi 1.7.2 起把基岩版核心
// 明确分到了自己的分类(/api/v1/types 的 types[].category == "基岩",
// category_en == "Bedrock",见 /api-docs),而两侧的**下载方式**与**安装方式**
// 完全不同:
//
//	              | Java 核心                     | 基岩版核心
//	--------------|-------------------------------|------------------------------
//	源接口         | /api/v1/types/{TYPE}/...      | 同左(同一个 BEDROCK 类型键)
//	产物           | *.jar(单文件)                 | *.zip(BDS 压缩包 / Endstone / LeviLamina)
//	下载落盘       | <服务器目录>/<core>.jar        | <服务器目录>/<core>.zip → 解压
//	安装           | 原样落地                       | 解压 + server.properties(BDS 风格)
//	启动           | java -jar <core>.jar          | ./bedrock_server(LD_LIBRARY_PATH=.)
//	Java 运行时    | 必需(按 MC 版本挑主版本)      | 不需要
//	eula.txt       | 必需                          | 无此文件
//	内存参数       | -Xms/-Xmx                     | 无(原生进程)
//
// 把这些差异收敛成一张 Plan 表 + 一个 CoreKindOf 判定,调用方只查表、不散写
// `if isBedrock`:新增基岩版核心(或新增一类服务端)时只改本文件。
package source

import (
	"path"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
)

// CoreKind 是核心的「下载/安装方式」分类(不是游戏版本分类)。
type CoreKind string

const (
	// KindJava 是 Java 版服务端核心:单 jar,靠 java 运行时启动。
	KindJava CoreKind = "java"
	// KindBedrock 是基岩版服务端核心:BDS/Endstone/LeviLamina 这一类,产物是
	// 压缩包,解压出原生可执行文件,不需要 Java。
	KindBedrock CoreKind = "bedrock"
)

// AllCoreKinds 列出全部取值(供测试枚举)。
var AllCoreKinds = []CoreKind{KindJava, KindBedrock}

// BedrockCategory / BedrockCategoryEN 是创云镜像新 API 给基岩版核心的分类值
// (types[].category / types[].category_en)。判定基岩版时**优先**看它 ——
// 它来自上游、不依赖我们内置的类型名清单。
const (
	BedrockCategory   = "基岩"
	BedrockCategoryEN = "Bedrock"
)

// bedrockTypes 是已知的基岩版核心类型键(category 字段缺失时的兜底:
// 老镜像、FastMirror 的条目、用户手填的记录都没有 category)。
var bedrockTypes = map[string]bool{
	"BEDROCK":    true,
	"ENDSTONE":   true,
	"LEVILAMINA": true,
	"POCKETMINE": true,
	"NUKKIT":     true,
	"CLOUDBURST": true,
	"BDS":        true,
}

// bedrockArtifactExts 是基岩版服务端产物的扩展名。BDS 与 Endstone/LeviLamina
// 都发 .zip;.mcpack/.mcaddon 是资源包/行为包(同样按基岩版那一侧处理)。
var bedrockArtifactExts = map[string]bool{
	".zip": true, ".mcpack": true, ".mcaddon": true,
}

// bedrockArtifactNames 是「产物名本身就是基岩版」的少量确切写法
// (解压后的 BDS 入口可执行文件就叫 bedrock_server,没有扩展名)。
var bedrockArtifactNames = map[string]bool{"bedrock_server": true, "bedrock-server": true}

// CoreKindOf 判定一个核心属于哪一侧。判定优先级(高 → 低):
//
//  1. 上游分类 category / category_en == 基岩 / Bedrock(新 API 权威字段);
//  2. 已知基岩版核心类型键(或类型键里含 "BEDROCK");
//  3. 产物是服务端压缩包,且**文件名不像任何 Java 侧核心**;
//  4. 产物名本身就是 BDS 入口(bedrock_server);
//  5. 其余一律按 Java 核心(默认侧,老记录与老配置都落这里)。
//
// 第 3 条的顺序是**踩过坑的**:创云镜像的 FORGE / NeoForge / Magma / Quilt 也发
// .zip(forge-26.2-65.1.3.zip 是服务端预装包),所以「是 zip 就归基岩版」会把
// 44 个 Java 服务端包全判错(线上实测:31 个核心的 309 个产物里 253 个 .jar /
// 56 个 .zip,其中只有 12 个 zip 属于 category=基岩 的 BEDROCK/ENDSTONE/LEVILAMINA)。
// 因此压缩包必须先排除 Java 侧的名字。
//
// 还要注意:detectCoreType 认不出来时的默认值是 "paper",所以**不能**把
// 「类型键是已知 Java 核心」当作否决基岩版的依据 —— BDS 的 zip 会被说成 paper。
// 判据只看「产物名里有没有 Java 侧关键字」,不看那个可能是默认值猜出来的类型键。
func CoreKindOf(category, coreType, artifactURL, file string) CoreKind {
	if isBedrockCategory(category) {
		return KindBedrock
	}
	typ := strings.ToUpper(strings.TrimSpace(coreType))
	if typ != "" && (bedrockTypes[typ] || strings.Contains(typ, "BEDROCK")) {
		return KindBedrock
	}
	name := artifactName(file, artifactURL)
	if bedrockArtifactNames[strings.ToLower(name)] {
		return KindBedrock
	}
	if isArchiveArtifact(name) && !looksLikeJavaCoreArtifact(name) {
		return KindBedrock
	}
	return KindJava
}

// artifactName 优先使用显式文件名，仅从 URL 推导时移除查询串和锚点。
func artifactName(file, artifactURL string) string {
	name := strings.TrimSpace(file)
	if name == "" {
		raw := strings.TrimSpace(artifactURL)
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			raw = raw[:i]
		}
		name = path.Base(raw)
	}
	if name == "." || name == "/" {
		return ""
	}
	return name
}

// isArchiveArtifact 报告产物是否是服务端压缩包(基岩版那一侧的产物形态)。
func isArchiveArtifact(name string) bool {
	return bedrockArtifactExts[strings.ToLower(path.Ext(strings.TrimSpace(name)))]
}

// looksLikeJavaCoreArtifact 报告产物名里是否出现了 Java 侧核心的关键字。
// 关键字取自 mods 的加载器清单(全仓唯一来源),不在这里重抄一份;
// 跳过 LoaderBedrock —— 名字里出现 "bedrock" 本来就该归基岩版。
func looksLikeJavaCoreArtifact(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, l := range mods.AllLoaders() {
		if l == mods.LoaderBedrock {
			continue
		}
		if strings.Contains(low, l) {
			return true
		}
	}
	// 原版服务端 jar 的两种固定写法(改名后与加载器名无关)。
	return strings.Contains(low, "minecraft_server") || strings.Contains(low, "-installer")
}

func isBedrockCategory(category string) bool {
	c := strings.TrimSpace(category)
	return c == BedrockCategory || strings.EqualFold(c, BedrockCategoryEN)
}

// Plan 描述某一侧核心「怎么下、怎么装、怎么起」。调用方只读这张表。
type Plan struct {
	Kind CoreKind

	// ---- 下载方式 ----

	// ArtifactExts 是这一侧可接受的产物扩展名(小写,含点)。Java 只有 .jar;
	// 基岩版是服务端压缩包。用于「下错平台的包」这类误用的可读报错。
	ArtifactExts []string
	// DownloadPath 是产物相对「服务器目录」的落盘位置(空串 = 服务器目录根)。
	// 两侧都落在服务器目录根,但**基岩版的压缩包会就地解压**,见 Extract。
	DownloadPath string
	// PicksHostArchive 报告这一侧的产物是否按平台分档(基岩版:BDS 同时提供
	// Windows版/Linux版,必须挑本机平台那一档;Java 核心不按平台分档)。
	PicksHostArchive bool

	// ---- 安装 / 启动方式 ----

	// Extract 为真时,下载完成后把压缩包就地解压到服务器目录(基岩版)。
	Extract bool
	// LaunchFile 是记录里 core_file 应该写的启动入口。空串表示「就是下载到的
	// 那个文件」(Java 核心)。
	LaunchFile string
	// NeedsJava / NeedsEULA / UsesMemoryFlags 决定写服务器记录时哪些字段有意义。
	// 基岩版三项全为 false:给它填 java_path / -Xmx / eula.txt 都是错的。
	NeedsJava       bool
	NeedsEULA       bool
	UsesMemoryFlags bool
	// ExtraFiles 是安装完要补写的文件(基岩版补 server.properties)。
	ExtraFiles []string
}

var javaPlan = Plan{
	Kind:             KindJava,
	ArtifactExts:     []string{".jar"},
	DownloadPath:     "",
	PicksHostArchive: false,
	Extract:          false,
	LaunchFile:       "",
	NeedsJava:        true,
	NeedsEULA:        true,
	UsesMemoryFlags:  true,
}

var bedrockPlan = Plan{
	Kind:             KindBedrock,
	ArtifactExts:     []string{".zip", ".mcpack", ".mcaddon"},
	DownloadPath:     "",
	PicksHostArchive: true,
	Extract:          true,
	LaunchFile:       "bedrock_server",
	NeedsJava:        false,
	NeedsEULA:        false,
	UsesMemoryFlags:  false,
	ExtraFiles:       []string{"server.properties"},
}

// PlanOf 返回某一侧的下载/安装方案(取值固定,不会为 nil)。
func PlanOf(k CoreKind) Plan {
	if k == KindBedrock {
		return bedrockPlan
	}
	return javaPlan
}

// CorePlan 按核心信息一步拿到方案(判定 + 查表的唯一入口)。
func CorePlan(category, coreType, artifactURL, file string) Plan {
	if _, _, ok := QuiltMirrorVersion(artifactURL, file); ok &&
		(strings.EqualFold(strings.TrimSpace(coreType), "quilt") || strings.TrimSpace(coreType) == "") {
		plan := javaPlan
		plan.ArtifactExts = []string{".zip"}
		return plan
	}
	return PlanOf(CoreKindOf(category, coreType, artifactURL, file))
}

// AcceptsArtifact 报告 fileName 是否是这一侧可接受的产物。
func (p Plan) AcceptsArtifact(fileName string) bool {
	name := strings.TrimSpace(fileName)
	ext := strings.ToLower(path.Ext(name))
	for _, e := range p.ArtifactExts {
		if ext == e {
			return true
		}
	}
	return false
}

// MismatchReason 在产物扩展名与这一侧不符时给出可读原因(两侧互串的守门文案),
// 相符时返回空串。
func (p Plan) MismatchReason(fileName string) string {
	if p.AcceptsArtifact(fileName) {
		return ""
	}
	want := strings.Join(p.ArtifactExts, " / ")
	if p.Kind == KindBedrock {
		return "基岩版核心需要服务端压缩包(" + want + "),当前产物 " + fileName +
			" 不是压缩包:请到「下载」页选「基岩版」分类下的核心,不要用 Java 核心的 jar。"
	}
	return "Java 核心需要 " + want + " 产物,当前文件 " + fileName +
		" 是服务端压缩包:请到「新建服务器 → 服务端压缩包」导入,或改选基岩版专区的核心。"
}
