// Package skills 提供内置技能知识库(mc-search 聚合搜索 + minecraft-agent-skills,
// 与 Windows 版 skills/ 目录同源,均 MIT 许可)。
// 内容随二进制嵌入;数据目录下存在同名技能时优先读磁盘版本,便于用户扩充或覆盖。
package skills

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

//go:embed all:skills
var builtin embed.FS

// 技能文件大小上限(与 Windows 版一致)。
const fileCap = 192 * 1024

type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// 索引条目:描述与 Windows 版 CCGSLSkills.cpp 的 kSkills 保持一致。
var catalog = []Skill{
	{"mc-search",
		"Minecraft 内容聚合搜索(模组/整合包/光影/材质/MC百科/Modrinth/原版wiki);" +
			"用户询问 Minecraft 内容时用 ccgsl.mc_search 工具,不要用通用 web 搜索。"},
	{"minecraft-bedrock-ops",
		"基岩版(BDS)服务器运维:与 Java 版差异(免 Java/UDP 19132/allowlist/行为包)、" +
			"创建参数、附加包安装、常用命令;处理基岩版服务器前先读此技能。"},
	{"minecraft-server-admin",
		"搭建、运维、调优与排障 Minecraft Java 服务器(Paper/Purpur/Fabric/Forge 等);" +
			"涉及启动参数、性能、权限、备份、迁移时先读此技能。"},
	{"minecraft-plugin-dev",
		"开发与调试 Paper/Bukkit 服务端插件(Java):项目结构、API 用法、构建与发布。"},
	{"minecraft-modding",
		"开发、修改、调试与迁移 NeoForge/Fabric/Forge 模组(Java):Gradle、注册表、" +
			"数据生成、常见坑。"},
	{"minecraft-multiloader",
		"用 Architectury 构建同时支持 NeoForge/Fabric 的多加载器模组(单一代码库)。"},
	{"minecraft-datapack",
		"创建、编辑与调试原版数据包:函数/进度/配方/战利品表/谓词/标签等 JSON 结构。"},
	{"minecraft-commands-scripting",
		"编写与调试 Minecraft 命令/execute 链/选择器/记分板/NBT 与 RCON 指令。"},
	{"minecraft-resource-pack",
		"创建与调试资源包:pack.mcmeta、纹理、模型、方块状态、字体、音效等。"},
	{"minecraft-world-generation",
		"创建与调试世界生成:数据包维度/生物群系,或 NeoForge/Fabric 的生成 API。"},
	{"minecraft-worldedit-ops",
		"安全操作 WorldEdit:选区、区域编辑、蒙版、示意图、笔刷与常用指令。"},
	{"minecraft-essentials-ops",
		"运维 EssentialsX:配置、权限、经济、kit、传送、聊天格式等。"},
	{"minecraft-testing",
		"为模组/插件设计自动化测试:JUnit、MockBukkit、GameTest 与测试布局。"},
	{"minecraft-imagegen",
		"生成/编辑 Minecraft 位图资产:包图标、宣传图、概念纹理、缩略图、横幅。"},
	{"minecraft-ci-release",
		"配置 CI、产物发布、版本管理与发布治理(Minecraft 模组/插件项目)。"},
}

func Index() []Skill {
	out := make([]Skill, len(catalog))
	copy(out, catalog)
	return out
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Match 把用户/模型给的各种写法归一成技能名:
//   - 忽略大小写,空格/下划线/点/斜杠一律当连字符("Minecraft Server Admin" →
//     minecraft-server-admin);
//   - 允许省略 minecraft- 前缀("server-admin" → minecraft-server-admin);
//   - 最后按描述做唯一关键词命中(命中多个时返回空串,绝不猜)。
//
// 找不到(或有歧义)时返回空串,由调用方列出可用技能名。
func Match(input string) string {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.NewReplacer(" ", "-", "_", "-", ".", "-", "/", "-", "　", "-").Replace(s)
		for strings.Contains(s, "--") {
			s = strings.ReplaceAll(s, "--", "-")
		}
		return strings.Trim(s, "-")
	}
	want := norm(input)
	if want == "" {
		return ""
	}
	for _, sk := range catalog {
		if norm(sk.Name) == want {
			return sk.Name
		}
	}
	shortWant := strings.TrimPrefix(want, "minecraft-")
	for _, sk := range catalog {
		if strings.TrimPrefix(norm(sk.Name), "minecraft-") == shortWant {
			return sk.Name
		}
	}
	var hit string
	for _, sk := range catalog {
		if strings.Contains(strings.ToLower(sk.Description), want) {
			if hit != "" {
				return "" // 有歧义:让调用方列出全部技能名
			}
			hit = sk.Name
		}
	}
	return hit
}

// Read 读取技能文件内容。file 省略时读 SKILL.md,只允许 SKILL.md 与 references/*.md。
// dataDir 非空且磁盘上存在同名技能时优先使用磁盘内容。
func Read(dataDir, name, file string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("技能名不合法: %s", name)
	}
	rel := file
	if rel == "" {
		rel = "SKILL.md"
	}
	okFile := rel == "SKILL.md" ||
		(strings.HasPrefix(rel, "references/") && strings.HasSuffix(rel, ".md") && len(rel) > len("references/")+3)
	if !okFile || strings.Contains(rel, "..") || strings.Contains(rel, `\`) || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("技能文件路径不合法: %s", rel)
	}

	var content []byte
	var err error
	if dataDir != "" {
		content, err = os.ReadFile(filepath.Join(dataDir, "skills", name, filepath.FromSlash(rel)))
		if err != nil {
			content = nil
		}
	}
	if content == nil {
		content, err = fs.ReadFile(builtin, "skills/"+name+"/"+rel)
		if err != nil {
			return "", fmt.Errorf("技能文件不存在或为空: %s/%s", name, rel)
		}
	}
	if len(content) == 0 {
		return "", fmt.Errorf("技能文件不存在或为空: %s/%s", name, rel)
	}
	text := string(content)
	if len(text) > fileCap {
		cut := fileCap
		for cut > 0 && content[cut]&0xC0 == 0x80 {
			cut--
		}
		text = text[:cut] + "\n…(内容过长,已截断)"
	}
	return text, nil
}

// Names 返回全部内置技能名(排序后),用于自检。
func Names() []string {
	out := make([]string, 0, len(catalog))
	for _, s := range catalog {
		out = append(out, s.Name)
	}
	sort.Strings(out)
	return out
}
