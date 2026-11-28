// 本文件集中放「宽容入参」的小工具。
//
// 规则收拢在这几个可测的小函数里,各工具统一使用:
//   - 键名别名(桌面版 ↔ Linux 版、单复数、常见同义词);
//   - 类型宽容(数字写成字符串、布尔写成 "true"/"是"/1);
//   - 路径宽容(相对/绝对、file/file_name/target 等键名,仍严格拒绝越界)。
package mcp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

func strAny(a map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(str(a, k)); v != "" {
			return v
		}
	}
	return ""
}

// numArg 宽容解析整数:接受 Go 原生整数、JSON float64、数字字符串("21"、"21.0")。
// 返回 (值, 是否解析成功);键不存在或无法解析时 ok=false。
func numArg(a map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		raw, has := a[k]
		if !has {
			continue
		}
		if n, ok := intValue(raw); ok {
			return n, true
		}
		if s, ok := raw.(string); ok {
			if n, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
				return int(n), true
			}
		}
	}
	return 0, false
}

func intArg(a map[string]any, keys []string, def int) int {
	if n, ok := numArg(a, keys...); ok {
		return n
	}
	return def
}

// boolArg 宽容解析布尔:true / "true" / "1" / 1 / "yes" / "是" / "on"。
func boolArg(a map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		raw, has := a[k]
		if !has {
			continue
		}
		switch v := raw.(type) {
		case bool:
			return v, true
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true", "1", "yes", "y", "on", "是", "真":
				return true, true
			case "false", "0", "no", "n", "off", "否", "假", "":
				return false, true
			}
		default:
			if n, ok := intValue(raw); ok {
				return n != 0, true
			}
		}
	}
	return false, false
}

// versionArg 取游戏版本(桌面版叫 game_version,Linux 版叫 mc_version,
// 模型也常直接写 version)。
func versionArg(a map[string]any) string {
	return strAny(a, "mc_version", "game_version", "minecraft_version", "version", "mc")
}

// loaderArg 取加载器/核心类型(桌面版 type、Linux 版 loader、方案里的 loader、
// 以及镜像页面的 core_type/core)。
func loaderArg(a map[string]any) string {
	return strAny(a, "loader", "type", "server_type", "core_type", "core", "mod_loader")
}

// argEchoMax 是回显值的最大字符数(报错文案要短,超长参数只给个开头)。
const argEchoMax = 60

// 只用值渲染,不用 fmt.Sprint(参数表):后者是 Go 的 map[major:99] 语法,
// 用户看不懂(例如 install_java 的非法 major 报错)。
func argEcho(a map[string]any, keys ...string) string {
	for _, k := range keys {
		raw, has := a[k]
		if !has {
			continue
		}
		if s := echoValue(raw); s != "" {
			return s
		}
	}
	return ""
}

func echoValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return echoClip(strings.TrimSpace(t))
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64, json.Number:
		return echoClip(fmt.Sprint(t))
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return ""
		}
		return echoClip(string(b))
	}
}

// echoClip 把回显文本限长(按字符,避免截断多字节字符)。
func echoClip(s string) string {
	r := []rune(s)
	if len(r) <= argEchoMax {
		return s
	}
	return string(r[:argEchoMax]) + "…"
}

// javaMajorArg 宽容解析 Java 主版本号:
// 21 / "21" / "Java 21" / "jdk-21" / "temurin 21" / 21.0.2 / "1.8.0_402" → 21/21/8。
// 解析不出来返回 0,由调用方给出可读报错(绝不静默退化成默认值)。
func javaMajorArg(a map[string]any) int {
	if n, ok := numArg(a, "major", "java_version", "version", "java", "major_version", "jdk"); ok && n >= 8 {
		return n
	}
	raw := strAny(a, "major", "java_version", "version", "java", "major_version", "jdk")
	if raw == "" {
		return 0
	}
	// "1.8.0_402" / "java 1.8" 是 Java 8 的老写法,先特判。
	low := strings.ToLower(raw)
	if strings.Contains(low, "1.8") || strings.Contains(low, "jdk8") || strings.Contains(low, "java8") {
		return 8
	}
	for _, field := range strings.FieldsFunc(raw, func(r rune) bool {
		return r < '0' || r > '9'
	}) {
		n, err := strconv.Atoi(field)
		if err != nil {
			continue
		}
		switch {
		case n >= 8 && n <= 30:
			return n
		case n == 1:
			continue
		}
	}
	return 0
}

// serverRelPath 宽容解析「服务器目录内的相对路径」:
//   - 键名认 path / file / file_name / relative_path / target / name;
//   - 允许模型给**服务器目录内的绝对路径**(自动折算成相对路径);
//   - 仍然严格拒绝 .. 穿越与目录外的路径。
func serverRelPath(serverDir string, a map[string]any) (string, error) {
	raw := strAny(a, "path", "file", "file_name", "filename", "relative_path", "target", "name")
	if raw == "" {
		return "", fmt.Errorf("缺少 path:请给服务器目录内的相对路径(例如 \"server.properties\"、" +
			"\"plugins/LuckPerms.jar\")")
	}
	clean := filepath.Clean(strings.ReplaceAll(raw, "\\", "/"))
	dir := filepath.Clean(serverDir)
	if filepath.IsAbs(clean) {
		rel, err := filepath.Rel(dir, clean)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("路径不在该服务器目录内:%s(请给相对路径,例如 \"server.properties\")", raw)
		}
		clean = rel
	}
	rel, err := safeRel(clean)
	if err != nil {
		return "", err
	}
	return rel, nil
}
