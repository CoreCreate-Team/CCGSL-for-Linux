package cloudsave

import (
	"os"
	"path/filepath"
	"strings"
)

// DefaultLevelName 是 Minecraft 的默认世界目录名,也是读不到 server.properties 时的兜底
// (桌面端 core/CCGSLCloudBackup.cpp:136 / core/CCGSLCloudParts.cpp:520)。
const DefaultLevelName = "world"

// WorldDirNames 返回 level-name 缺口补判的三个目录名:{level, level+"_nether", level+"_the_end"}
// (桌面端 core/CCGSLCloudBackup.cpp:135-160)。
func WorldDirNames(level string) []string {
	if level == "" {
		level = DefaultLevelName
	}
	return []string{level, level + "_nether", level + "_the_end"}
}

// ReadLevelName 读 <serverDir>/server.properties 的 level-name。
// 读不到 / 没这一项 / 值为空 ⇒ 返回 DefaultLevelName。
//
// 与桌面端 core/CCGSLCloudParts.cpp:519-541 同语义(按行找 `level-name=`,
// 值到行尾并去掉尾部空白);额外把整行前导空白与注释行(# / !)当噪音 ——
// 对格式良好的 server.properties 与桌面端结果逐字相同,对注释掉的行更保守。
func ReadLevelName(serverDir string) string {
	b, err := os.ReadFile(filepath.Join(serverDir, "server.properties"))
	if err != nil {
		return DefaultLevelName
	}
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		if !strings.HasPrefix(line, "level-name") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "level-name" {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" {
			return value
		}
	}
	return DefaultLevelName
}

// WorldNameGap 执行 level-name 缺口补判(桌面端 applyWorldNameGap,
// core/CCGSLCloudBackup.cpp:135-160;多卷路径的同形副本在 core/CCGSLCloudParts.cpp:542-548)。
//
// 为什么需要它:判定层只看相对路径、不读 properties(SPEC 6:128 的已知缺口),
// 所以中文世界名(如「生存服」)这类不以 world 开头的目录:
//   - includeWorlds=true ⇒ 塞进 ExtraIncludes(这样它也能进包);
//   - includeWorlds=false ⇒ 塞进 ExtraExcludes(反向也要排除干净)。
//
// 返回**副本**,不改写入参(与桌面端 sel2 同语义)。
func WorldNameGap(sel Selection, level string) Selection {
	out := sel.Clone()
	for _, d := range WorldDirNames(level) {
		if sel.IncludeWorlds {
			out.ExtraIncludes = append(out.ExtraIncludes, d)
		} else {
			out.ExtraExcludes = append(out.ExtraExcludes, d)
		}
	}
	return out
}
