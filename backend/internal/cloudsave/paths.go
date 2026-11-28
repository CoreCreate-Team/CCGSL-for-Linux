package cloudsave

import "strings"

// analyzedPath 是路径规范化 + 安全检查的结果(桌面端 core/CCGSLBackupFilter.cpp:53-122
// 的 Analyzed)。key 只在 safe==true 时有效。
//
// 绝路项(SPEC 5:112「拒绝 '..'、绝对路径、控制字符」+ 空路径):
//   - 空串 / 规范化后为空(例如 "." 或 "./")
//   - '\\' 或 '/' 开头(绝对路径,也涵盖 \\server\share 与 \\?\C:\)
//   - 'X:' 盘符开头
//   - 任何一段是 ".."
//   - 任何字节 < 0x20 或 == 0x7F(控制字符)
//
// 只是噪音、不算拒绝项的:"." 段、重复分隔符、末尾分隔符、反斜杠。
type analyzedPath struct {
	key  string
	safe bool
}

// NormalizeRelPath 规范化一条备份条目相对路径,并给出它是否通过了安全闸。
// ok=false 表示该条目必须被排除(桌面端第 0 步,任何开关/用户清单都翻不动)。
//
// 规范化口径与桌面端逐条一致:'\'→'/'、折叠 '.' 段与重复/末尾分隔符、ASCII 小写。
// 小写是 Windows 语义,Linux 端**必须照样做** —— 否则同一份选择在两端给出不同的包
// (B1 §9.1「大小写不敏感比较」)。
func NormalizeRelPath(raw string) (key string, ok bool) {
	a := analyzePath(raw)
	return a.key, a.safe
}

func analyzePath(raw string) analyzedPath {
	var out analyzedPath
	if raw == "" {
		return out
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c < 0x20 || c == 0x7F {
			return out // 控制字符(SPEC 5:112)
		}
	}

	slashed := strings.ReplaceAll(raw, `\`, "/")
	// 绝对路径 / UNC:任何以分隔符开头的东西(比较必须在折叠分隔符之前做,
	// 否则 "/abs/path" 会被折叠成 "abs/path" 而丢掉"绝对"这个事实)。
	if slashed[0] == '/' {
		return out
	}
	if len(slashed) >= 2 && slashed[1] == ':' &&
		((slashed[0] >= 'a' && slashed[0] <= 'z') || (slashed[0] >= 'A' && slashed[0] <= 'Z')) {
		return out // 盘符路径
	}

	var b strings.Builder
	b.Grow(len(slashed))
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return out // '..' 一律拒绝,不做"抵消上一段"的聪明处理
		}
		if seg == "" || seg == "." {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('/')
		}
		b.WriteString(seg)
	}
	if b.Len() == 0 {
		return out // 例如 "." 或 "./"
	}
	out.key = asciiLower(b.String())
	out.safe = true
	return out
}

// asciiLower 只折叠 ASCII 大写。逐字节安全:UTF-8 多字节序列的每个字节都 >= 0x80,
// 不会被 'A'..'Z' 命中,所以「生存服」这类段不会被破坏。
func asciiLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// baseName 是 key 的末段("a/b/c" → "c")。
func baseName(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[i+1:]
	}
	return key
}

// underDir 判定 key 就是该目录本身,或在该目录里(按**段**比较:"logs2/x" 不命中 "logs")。
func underDir(key, dir string) bool {
	if key == dir {
		return true
	}
	return len(key) > len(dir) && strings.HasPrefix(key, dir) && key[len(dir)] == '/'
}

// firstSegmentStartsWith 判定 key 的**首段**以 prefix 开头(world* / world_nether / world_the_end)。
func firstSegmentStartsWith(key, prefix string) bool {
	first := key
	if i := strings.IndexByte(key, '/'); i >= 0 {
		first = key[:i]
	}
	return strings.HasPrefix(first, prefix)
}

// isRootJar 判定"服务器根目录下的 *.jar"(没有 '/' 且以 .jar 结尾)。
// key 已被 analyzePath 小写化,所以大小写不敏感是白拿的。
func isRootJar(key string) bool {
	return !strings.Contains(key, "/") && strings.HasSuffix(key, ".jar")
}
