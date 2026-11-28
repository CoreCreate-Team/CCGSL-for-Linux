package cloudsave

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// 凭据纪律(桌面端 core/CCGSLBackupFilter.cpp:487-1260;B1 §3.5):
//
//	① **只有一份清单**:敏感键表 + 形状判定只有这一处定义;收集期的**剥离**与打包后的
//	   **闸门**都调它(不许两处各写一套 —— 抄一份就漂)。
//	② **fail-closed**:闸门命中 / 读不开 ⇒ 删掉刚打好的包,一个上传请求都不发。
//	③ 用户可见文案**不含凭据原文**:只报"条目名 + 命中形状 + 第几行"。
//
// 威胁模型(两道,都是明文文本文件):
//   - Minecraft `server.properties` 的 `rcon.password`;
//   - Palworld `PalWorldSettings.ini` 的 `AdminPassword` / `ServerPassword`;
//   - ARK `serverconfig.xml` 的 `<ServerAdminPassword>` / `<ServerPassword>`(XML 形态)。
//
// Linux 端**没有**新增威胁面:`server.properties` 与 Palworld/ARK 的配置文件都在
// 服务器目录里,与本包的两棵树同源。

// 闸门的两条"读不开"形状(fail-closed:读不开也算命中,但不算"命中了某个凭据")。
const (
	// ShapeUnreadablePackage = 整个包打不开。
	ShapeUnreadablePackage = "unreadable_package"
	// ShapeUnreadableEntry = 包里某一条目读不开。
	ShapeUnreadableEntry = "unreadable_entry"
)

// CredentialBlockedPrefix 是闸门命中时的结构化前缀(UI/自测按它分派,
// 不靠中文子串猜;桌面端 core/CCGSLBackupFilter.cpp:522)。
const CredentialBlockedPrefix = "credential_blocked:"

// RestoreGuidanceRcon 是恢复侧**必须**显示的指引(桌面端逐字,
// core/CCGSLBackupFilter.cpp:523-528):剥离掉 rcon.password 之后服务器不会带着
// 一个空密码把 RCON 端口开起来(那等于远程无认证执行命令),代价是需要用户重设 ——
// 这句指引不许静默省略。
const RestoreGuidanceRcon = "恢复后的服务器没有 RCON 密码(备份里已剥离),RCON 已被关闭;" +
	"需要 RCON 的话请在 server.properties 里重设 rcon.password 并把 enable-rcon 改回 true" +
	"(Palworld 在 PalWorldSettings.ini 的 OptionSettings 里重设 AdminPassword;" +
	"用 CCGSL 启动时它会自动补一个新密码)。"

// RedactedPlaceholder 是"值已被隐藏"的**占位形态**(文档与消息里用它指代被隐藏的值;
// 扫描器也把它当作"已隐藏"认得)。**注意**:本仓写进副本的值是**空值**而不是这个占位符,
// 理由见 stripRules 的注释(桌面端 core/CCGSLBackupFilter.cpp:893-915 的裁定)。
const RedactedPlaceholder = "<redacted>"

// CredentialHit 是一次命中。**用户可见部分不含凭据原文** —— Entry 是条目名,
// Shape 是键/形状名,两者都不含值(桌面端 CredentialHit)。
type CredentialHit struct {
	Entry string `json:"entry"`
	Shape string `json:"shape"`
	Line  int64  `json:"line"`
}

// MaxCredentialHits 是闸门保留的命中上限(桌面端:B1 §3.5「命中上限 20 条」)。
const MaxCredentialHits = 20

// valueForm 决定"值"这一段怎么取边界(桌面端 enum class ValueForm)。
type valueForm int

const (
	// formKvEol = `Key=值`,值到行尾(一行一键:server.properties)。
	formKvEol valueForm = iota
	// formKvIni = `Key=值`,值以 ',' 或 ')' 或行尾终止(一行多键:Palworld 的 OptionSettings=(...))。
	formKvIni
	// formXmlElement = `<Key>值</Key>`(ARK 的 serverconfig.xml 是 XML,不是 key=value)。
	formXmlElement
)

// sensitiveKey 是一个「已知会承载明文凭据的键」。FileBase 是**文件末段名**
// (ASCII 小写、精确匹配);不写路径:同一份配置文件换个目录(插件自带副本)一样危险。
type sensitiveKey struct {
	fileBase   string
	key        string // 小写,ASCII;匹配时不区分大小写
	form       valueForm
	keyDisplay string // 命中形状(用户可见的键名/形状 token)
}

// sensitiveKeys 是敏感键表(桌面端 kSensitiveKeys,core/CCGSLBackupFilter.cpp:532-557)。
// 表里每一条都被自测遍历(TestSensitiveKeyTableStripsAndScans)。
var sensitiveKeys = []sensitiveKey{
	{"server.properties", "rcon.password", formKvEol, "rcon.password"},
	{"palworldsettings.ini", "adminpassword", formKvIni, "AdminPassword"},
	{"palworldsettings.ini", "serverpassword", formKvIni, "ServerPassword"},
	{"serverconfig.xml", "serveradminpassword", formXmlElement, "ServerAdminPassword"},
	{"serverconfig.xml", "serverpassword", formXmlElement, "ServerPassword"},
}

// anyFileKeys 是具名形状的"任意文件"回退(与本表同源:键名一模一样,只是文件名不限定)。
var anyFileKeys = [][2]string{
	{"rcon.password", "rcon.password"},
	{"adminpassword", "AdminPassword"},
	{"rconpassword", "RCONPassword"},
	{"serverpassword", "ServerPassword"},
	{"serveradminpassword", "ServerAdminPassword"},
}

// stripRule 是收集期的剥离规则(桌面端 kStripRules,
// core/CCGSLBackupFilter.cpp:893-915)。**值的处置有两个方向,都是有意的**:
//
//   - 凭据本身 ⇒ **清空**(不写占位符:写一个固定的占位符等于给每台恢复出来的服务器
//     配同一个众所周知的密码);
//   - 与之配套的 RCON 开关 ⇒ **关掉**(把"启用 RCON 但密码为空"这个更危险的中间态排除)。
//
// 只改**值**,键名与文件其它字节(CRLF / 编码 / BOM)一律原样保留。
type stripRule struct {
	fileBase    string
	key         string
	form        valueForm
	replacement string
	note        string
}

var stripRules = []stripRule{
	{"server.properties", "rcon.password", formKvEol, "",
		"已剥离 server.properties 的 rcon.password 值(RCON 密码,SPEC §A7.1 D-1)"},
	{"server.properties", "enable-rcon", formKvEol, "false",
		"并把 server.properties 的 enable-rcon 置为 false(避免「已启用 RCON 但密码为空」这种更危险的中间态)"},
	{"palworldsettings.ini", "adminpassword", formKvIni, "",
		"已剥离 PalWorldSettings.ini 的 AdminPassword 值(SPEC §A7.1 D-2)"},
	{"palworldsettings.ini", "serverpassword", formKvIni, "",
		"已剥离 PalWorldSettings.ini 的 ServerPassword 值"},
	{"palworldsettings.ini", "rconenabled", formKvIni, "False",
		"并把 PalWorldSettings.ini 的 RCONEnabled 置为 False(CCGSL 下次启动会自动补新密码)"},
	{"serverconfig.xml", "serveradminpassword", formXmlElement, "",
		"已剥离 serverconfig.xml 的 ServerAdminPassword 值"},
	{"serverconfig.xml", "serverpassword", formXmlElement, "",
		"已剥离 serverconfig.xml 的 ServerPassword 值"},
}

// RedactCredentialsInText 在**副本**上剥离已知敏感键的值。
// 返回 changed=true 表示内容确实被改过 ⇒ 调用方必须**写一个新文件**进 staging
// (不许硬链接,否则会改掉用户的原始文件)。
// notes 是"剥离了什么"的人话(不含凭据原文)。
func RedactCredentialsInText(relativePath string, text []byte, notes []string) (out []byte, changed bool, outNotes []string) {
	if len(text) == 0 || !IsCredentialBearingFile(relativePath) {
		return text, false, notes
	}
	base := asciiLower(lastSegment(relativePath))
	lines := splitLinesKeepEOL(text)
	for i, line := range lines {
		s := string(line)
		for _, rule := range stripRules {
			if base != rule.fileBase {
				continue
			}
			loc, ok := locateValue(s, rule.key, rule.form)
			if !ok {
				continue
			}
			current := s[loc.outerBegin:loc.outerEnd]
			if current == rule.replacement {
				continue // 已经是目标值(例如 enable-rcon=false):不算改动
			}
			if isHiddenValue(s[loc.outerBegin:loc.outerEnd]) && rule.replacement == "" {
				continue // 已经是空值/已隐藏:不算改动,也不写 note
			}
			// 带引号(ini 的 `Key="值"`)⇒ 只替换**引号内**的内容,保住 `Key=""` 的形状;
			// 不带引号 ⇒ 替换整段值。
			begin, end := loc.outerBegin, loc.outerEnd
			if loc.quoted {
				begin, end = loc.valBegin, loc.valEnd
			}
			s = s[:begin] + rule.replacement + s[end:]
			outNotes = append(outNotes, rule.note+" [条目 "+relativePath+"]")
			changed = true
			// **不 break**:Palworld 的整份配置就在一行
			// `OptionSettings=(RCONEnabled=…,AdminPassword="…",ServerPassword="…")` 里,
			// 一条规则只处理一个键 ⇒ 同行必须继续跑其余规则。
			// 每条规则都重新在**重建后**的行上定位,所以上一条规则改了长度不会串位。
		}
		lines[i] = []byte(s)
	}
	if !changed {
		return text, false, notes
	}
	return bytes.Join(lines, nil), true, outNotes
}

func splitLinesKeepEOL(text []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			out = append(out, text[start:i+1])
			start = i + 1
		}
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}

// valueLoc 记录一段值的边界:val = 值本身(不含引号),outer = 整段(含引号)。
type valueLoc struct {
	valBegin   int
	valEnd     int
	outerBegin int
	outerEnd   int
	quoted     bool
}

// locateValue 是统一的值定位入口(表里的 form 决定走哪条路)。
func locateValue(s, key string, form valueForm) (valueLoc, bool) {
	if form == formXmlElement {
		return findXMLElementValue(s, key)
	}
	terminators := ""
	if form == formKvIni {
		terminators = ",)"
	}
	return findKeyValue(s, key, "=:", terminators)
}

// findKeyValue 在 s 里找键 key(不区分大小写),要求它是"整键"(前一个字节不是**字母数字**、
// 后一个字节不是键名字符 —— 这样 `passwordx` 不命中,而 `MY_API_KEY` / `x.rcon.password` 命中),
// 然后允许空白 + 分隔符(seps 里的任一个)+ 空白,返回值的边界。
func findKeyValue(s, key, seps, terminators string) (valueLoc, bool) {
	var loc valueLoc
	klen := len(key)
	for from := 0; ; {
		idx := indexNoCase(s[from:], key)
		if idx < 0 {
			return loc, false
		}
		p := from + idx
		from = p + 1
		if p > 0 && isLetterOrDigit(s[p-1]) {
			continue
		}
		q := p + klen
		if q < len(s) && isKeyChar(s[q]) {
			continue
		}
		for q < len(s) && isSpaceByte(s[q]) {
			q++
		}
		if q >= len(s) || !strings.ContainsRune(seps, rune(s[q])) {
			continue
		}
		q++ // 吃掉分隔符
		for q < len(s) && isSpaceByte(s[q]) {
			q++
		}
		rawBegin := q
		rawEnd := len(s)
		innerBegin, innerEnd := rawBegin, rawEnd
		quoted := false
		if rawBegin < len(s) && (s[rawBegin] == '"' || s[rawBegin] == '\'') {
			// 带引号的值(ini 的 `Key="值"`):值的边界就是那一对引号,**不许**跑到行尾。
			// ⚠ 这是桌面端第 1 轮自测真红抓到的假阳性(Minecraft 的
			// `OptionSettings=(…,AdminPassword="",PublicPort=8211)`)。
			quote := s[rawBegin]
			closeIdx := rawBegin + 1
			for closeIdx < len(s) && s[closeIdx] != quote && s[closeIdx] != '\n' {
				closeIdx++
			}
			if closeIdx < len(s) && s[closeIdx] == quote {
				quoted = true
				innerBegin = rawBegin + 1
				innerEnd = closeIdx
				rawEnd = closeIdx + 1 // outer = 整个带引号的 token
			}
		}
		if !quoted {
			if terminators != "" {
				stop := rawBegin
				for stop < len(s) && !strings.ContainsRune(terminators, rune(s[stop])) {
					stop++
				}
				rawEnd = stop
			}
			for rawEnd > rawBegin && isSpaceByte(s[rawEnd-1]) {
				rawEnd--
			}
			innerBegin, innerEnd = rawBegin, rawEnd
		}
		loc.valBegin, loc.valEnd = innerBegin, innerEnd
		loc.outerBegin, loc.outerEnd = rawBegin, rawEnd
		loc.quoted = quoted
		return loc, true
	}
}

// findXMLElementValue 找 `<Key>值</Key>`(ARK 的 serverconfig.xml)。
// 值 = 开始标签的 '>' 到对应的 `</Key>` 之间;找不到配对收尾标签就不算命中
// (宁可漏也不误报:一个没有收尾标签的东西改写了会破坏 XML)。
func findXMLElementValue(s, key string) (valueLoc, bool) {
	var loc valueLoc
	klen := len(key)
	from := 0
	for {
		idx := indexNoCase(s[from:], key)
		if idx < 0 {
			return loc, false
		}
		p := from + idx
		from = p + 1
		startsTag := p > 0 && s[p-1] == '<' && p+klen <= len(s) &&
			(p+klen == len(s) || s[p+klen] == '>' || isSpaceByte(s[p+klen]))
		if !startsTag {
			continue
		}
		gt := p + klen
		for gt < len(s) && s[gt] != '>' && s[gt] != '\n' {
			gt++
		}
		if gt >= len(s) || s[gt] != '>' {
			return loc, false
		}
		vb := gt + 1 // 值从这里开始
		search := vb
		for search < len(s) {
			ci := indexNoCase(s[search:], key)
			if ci < 0 {
				break
			}
			abs := search + ci
			if abs > vb+1 && s[abs-1] == '/' && s[abs-2] == '<' {
				loc.valBegin, loc.valEnd = vb, abs-2
				loc.outerBegin, loc.outerEnd = vb, abs-2
				return loc, true
			}
			search = abs + 1
		}
		return loc, false // 有开始标签没有收尾标签:不改写(见上)
	}
}

// isHiddenValue 判定值是不是"已经隐藏了":空 / <已隐藏> / 已隐藏 / <redacted> /
// redacted / *** 及以上。扫描器据此不把"已剥离"当成命中(否则剥离与扫描会自相矛盾)。
func isHiddenValue(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return true // 空值:形状 `\S+` / `\S{6,}` 都要求至少一个非空白字符 ⇒ 不命中
	}
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	if v == "" {
		return true
	}
	if len(v) >= 3 && strings.Trim(v, "*") == "" {
		return true // ***…(SPEC 7b 的负向断言第一条)
	}
	switch v {
	case "<redacted>", "redacted", "<REDACTED>", "<已隐藏>", "已隐藏":
		return true
	}
	return false
}

// looksLikeSecret 判定值是不是"疑似凭据"(非空白字符数 ≥ minNonSpace,且不是已隐藏形态)。
func looksLikeSecret(v string, minNonSpace int) bool {
	if isHiddenValue(v) {
		return false
	}
	n := 0
	for i := 0; i < len(v); i++ {
		if !isSpaceByte(v[i]) {
			n++
		}
	}
	return n >= minNonSpace
}

func isSpaceByte(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '\v', '\f':
		return true
	}
	return false
}

func isKeyChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '_' || c == '.' || c == '-'
}

func isLetterOrDigit(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// indexNoCase 在 s 里不区分大小写地找 needle(全 ASCII);找不到返回 -1。
func indexNoCase(s, needle string) int {
	n := len(needle)
	if n == 0 || len(s) < n {
		return -1
	}
	for i := 0; i+n <= len(s); i++ {
		match := true
		for j := 0; j < n; j++ {
			if asciiLowerByte(s[i+j]) != asciiLowerByte(needle[j]) {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func asciiLowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// ---------------------------------------------------------------------------
// 形状扫描器(闸门):与剥离共用同一张敏感键表与同一套形状判定。
// ---------------------------------------------------------------------------

// 扫描器的分片常量(桌面端 core/CCGSLBackupFilter.cpp:1100-1110):
// 单行上限 1 MiB、跨片保留 64 字节尾巴、"看起来是二进制"的探测窗口 8 KiB。
const (
	maxScanLineBytes = 1024 * 1024
	scanLineOverlap  = 64
	binaryProbeBytes = 8 * 1024
)

// credentialScanner 是**流式**形状扫描器(块进块出,不整包进内存;桌面端
// CredentialScanner 同形):跨块的半行留在 pending 里,单行超过 1 MiB 就分片处理
// 并保留 64 字节尾巴(保证跨片的形状仍能被看见)。
type credentialScanner struct {
	entry   string
	base    string
	pending []byte
	line    int64
	binary  bool
	seen    int64
	hits    []CredentialHit
	max     int
}

func newCredentialScanner(entryName string, max int) *credentialScanner {
	return &credentialScanner{entry: entryName, base: asciiLower(lastSegment(entryName)), line: 1, max: max}
}

func (s *credentialScanner) feed(p []byte) {
	if len(p) == 0 || len(s.hits) >= s.max {
		return // 命中已满:不再往下算(大条目上的短路)
	}
	if !s.binary && s.seen < binaryProbeBytes {
		probe := p
		if int64(len(probe)) > binaryProbeBytes-s.seen {
			probe = probe[:binaryProbeBytes-s.seen]
		}
		if bytes.IndexByte(probe, 0) >= 0 {
			s.binary = true
		}
	}
	s.seen += int64(len(p))
	s.pending = append(s.pending, p...)
	s.flushPending(false)
}

func (s *credentialScanner) endEntry() { s.flushPending(true) }

func (s *credentialScanner) flushPending(eof bool) {
	start := 0
	for {
		nl := bytes.IndexByte(s.pending[start:], '\n')
		if nl < 0 {
			break
		}
		s.processLine(s.pending[start : start+nl])
		s.line++
		start += nl + 1
	}
	if start > 0 {
		s.pending = append(s.pending[:0], s.pending[start:]...)
	}
	for len(s.pending) > maxScanLineBytes {
		cut := len(s.pending) - scanLineOverlap
		s.processLine(s.pending[:cut])
		s.pending = append(s.pending[:0], s.pending[cut:]...)
		s.line++
	}
	if eof && len(s.pending) > 0 {
		s.processLine(s.pending)
		s.pending = s.pending[:0]
	}
}

func (s *credentialScanner) processLine(line []byte) {
	if len(line) == 0 || len(s.hits) >= s.max {
		return
	}
	text := string(line)
	shape := matchNamedKeys(s.base, text)
	if shape == "" {
		shape = matchPrivateKeyBlock(text)
	}
	if shape == "" {
		shape = matchBearer(text)
	}
	if shape == "" {
		shape = matchAPIKey(text)
	}
	if shape == "" {
		shape = matchClientSecret(text)
	}
	if shape == "" && !s.binary {
		shape = matchGenericPassword(text)
	}
	if shape != "" {
		s.hits = append(s.hits, CredentialHit{Entry: s.entry, Shape: shape, Line: s.line})
	}
}

// ScanTextForCredentials 对一段**条目内容**做形状扫描(内存版入口;
// 大条目请用 AssertNoCredentialsInPackage 的流式路径)。hits 会追加,
// 最多保留 MaxCredentialHits 条。
//
// 判定顺序(高 → 低;首个命中即出结论,这样报出来的是最贴切的那个形状):
//
//	具名键(限定文件) → 具名键(任意文件) → PRIVATE KEY → bearer → api_key →
//	client_secret → 通用 password(仅"看起来是文本"的条目)
//
// 二进制条目(开头 8 KiB 内有 0x00)不参与**通用**形状:备份包里必然有大量二进制
// (region 文件、mods/*.jar),第三方二进制里一句 `password=changeme` 会让备份永远
// 打不出来,而用户没有任何可行动的修法。具名形状对所有条目照常生效。
//
// 代价(明确写出来):藏在二进制里的凭据不会被这一层拦住。
func ScanTextForCredentials(entryName string, data []byte, hits []CredentialHit) []CredentialHit {
	sc := newCredentialScanner(entryName, MaxCredentialHits-len(hits))
	sc.feed(data)
	sc.endEntry()
	return append(hits, sc.hits...)
}

func appendHit(hits []CredentialHit, entry, shape string, line int64) []CredentialHit {
	if len(hits) >= MaxCredentialHits {
		return hits
	}
	return append(hits, CredentialHit{Entry: entry, Shape: shape, Line: line})
}

func matchNamedKeys(entryBase, line string) string {
	for _, k := range sensitiveKeys {
		if entryBase != k.fileBase {
			continue
		}
		if loc, ok := locateValue(line, k.key, k.form); ok && looksLikeSecret(line[loc.outerBegin:loc.outerEnd], 1) {
			return k.keyDisplay
		}
	}
	for _, pair := range anyFileKeys {
		if loc, ok := findKeyValue(line, pair[0], "=:", ""); ok &&
			looksLikeSecret(line[loc.outerBegin:loc.outerEnd], 1) {
			return pair[0] // 形状串就是键名本身(值不出现)
		}
	}
	return ""
}

func matchPrivateKeyBlock(line string) string {
	p := indexNoCase(line, "-----BEGIN ")
	if p < 0 {
		return ""
	}
	if indexNoCase(line[p:], "PRIVATE KEY-----") < 0 {
		return ""
	}
	return "-----BEGIN … PRIVATE KEY-----"
}

func matchBearer(line string) string {
	for from := 0; ; {
		idx := indexNoCase(line[from:], "bearer")
		if idx < 0 {
			return ""
		}
		p := from + idx
		from = p + 1
		if p > 0 && isKeyChar(line[p-1]) {
			continue
		}
		q := p + 6
		if q >= len(line) || !isSpaceByte(line[q]) {
			continue
		}
		for q < len(line) && isSpaceByte(line[q]) {
			q++
		}
		n := 0
		for r := q; r < len(line) && (isKeyChar(line[r]) || line[r] == '.'); r++ {
			n++
		}
		if n >= 20 {
			return "bearer " + RedactedPlaceholder
		}
	}
}

func matchAPIKey(line string) string {
	for _, key := range []string{"api_key", "apikey", "api-key"} {
		if loc, ok := findKeyValue(line, key, "=:", ""); ok {
			if loc.valEnd-loc.valBegin >= 16 {
				return "api_key=" + RedactedPlaceholder
			}
		}
	}
	return ""
}

func matchClientSecret(line string) string {
	if loc, ok := findKeyValue(line, "client_secret", "=:", ""); ok &&
		looksLikeSecret(line[loc.outerBegin:loc.outerEnd], 1) {
		return "client_secret=" + RedactedPlaceholder
	}
	return ""
}

// matchGenericPassword 是通用形状:`password` + 分隔符 + ≥6 个非空白字符
// (SPEC §B11-7b 的最后一条)。
func matchGenericPassword(line string) string {
	loc, ok := findKeyValue(line, "password", "=:", "")
	if !ok {
		return ""
	}
	if !looksLikeSecret(line[loc.outerBegin:loc.outerEnd], 6) {
		return ""
	}
	return "password=" + RedactedPlaceholder
}

// AssertNoCredentialsInPackage 是**打包后、上传前**的 fail-closed 闸门:
// 对打完的 zip 的**解压后字节**做流式形状扫描。
//
// 读不开(打不开 zip / 某条目读不动)也算命中 —— fail-closed:宁可不出包,
// 也不发一个没人看过的包。调用方拿到 hits 后必须删掉这个 zip 并**一个上传请求都不发**。
func AssertNoCredentialsInPackage(zipPath string) ([]CredentialHit, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return []CredentialHit{{Entry: zipPath, Shape: ShapeUnreadablePackage, Line: 0}},
			fmt.Errorf("读取打包结果失败:%w", err)
	}
	defer zr.Close()
	var hits []CredentialHit
	buf := make([]byte, 1<<20)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if len(hits) >= MaxCredentialHits {
			break
		}
		rc, oerr := f.Open()
		if oerr != nil {
			hits = appendHit(hits, f.Name, ShapeUnreadableEntry, 0)
			continue
		}
		sc := newCredentialScanner(f.Name, MaxCredentialHits-len(hits))
		for {
			n, rerr := rc.Read(buf)
			if n > 0 {
				sc.feed(buf[:n])
			}
			if len(hits)+len(sc.hits) >= MaxCredentialHits {
				break // 命中上限已到,不必再读
			}
			if rerr != nil {
				if rerr != io.EOF {
					sc.hits = appendHit(sc.hits, f.Name, ShapeUnreadableEntry, 0)
				}
				break
			}
		}
		sc.endEntry()
		_ = rc.Close()
		hits = append(hits, sc.hits...)
	}
	if len(hits) > 0 {
		return hits, fmt.Errorf("%s 检测到敏感内容(%d 处)", CredentialBlockedPrefix, len(hits))
	}
	return nil, nil
}

// CredentialBlockedMessage 是用户可见文案。三要素(缺一不可):
// ① 哪一项(**文件名 + 命中形状**) ② 已中止上传 ③ "不会被上传"的明确承诺;
// 且**不含凭据原文**(桌面端 credentialBlockedMessage 逐字)。
func CredentialBlockedMessage(hits []CredentialHit) string {
	// "读不开"的命中只说明"不能确认包里没有凭据",不指名某个键 —— 分开渲染,
	// 免得把 unreadable_package 当成一个"命中形状"报给用户。
	readable := make([]CredentialHit, 0, len(hits))
	for _, h := range hits {
		if h.Shape != ShapeUnreadablePackage && h.Shape != ShapeUnreadableEntry {
			readable = append(readable, h)
		}
	}
	var b strings.Builder
	b.WriteString(CredentialBlockedPrefix)
	b.WriteString(" 检测到敏感内容:")
	if len(readable) == 0 {
		b.WriteString("(无法读取打包结果)")
	}
	for i, h := range readable {
		if i >= 5 {
			break
		}
		if i != 0 {
			b.WriteString("、")
		}
		b.WriteString(h.Entry)
		b.WriteString(" 的 ")
		b.WriteString(h.Shape)
		b.WriteString("(第 " + itoa(h.Line) + " 行)")
	}
	if len(readable) > 5 {
		b.WriteString("等 " + itoa(int64(len(readable))) + " 处")
	}
	b.WriteString("。已中止上传 —— 这些凭据不会被上传。" +
		"请在该文件里清空这一项(或删掉该文件)后重新备份。")
	return b.String()
}

// HasReadableCredentialHits 判定命中里有没有"真的命中了某个形状"的项
// (false = 只因为读不开而 fail-closed)。
func HasReadableCredentialHits(hits []CredentialHit) bool {
	for _, h := range hits {
		if h.Shape != ShapeUnreadablePackage && h.Shape != ShapeUnreadableEntry {
			return true
		}
	}
	return false
}

// CredentialAbandonNote 是多卷命中闸门时的补充文案(整份放弃并删除)。
// cloudDeleted 是**真话参数**:云端删除失败时不许说"云端已一并删除"。
func CredentialAbandonNote(cloudDeleted bool) string {
	if cloudDeleted {
		return "本次备份已整份放弃:已上传的分卷与这次上传记录在云端已一并删除," +
			"本机的分卷临时文件与续传清单也已清除。"
	}
	return "本次备份已整份放弃(已中止上传)。本机的分卷临时文件与续传清单已清除;" +
		"但云端那次上传记录的删除**没有成功**,请在备份列表里对它点「放弃并删除」" +
		"以释放配额。"
}

// ---------------------------------------------------------------------------
// 清单 / 配置投影的凭据形状审计
// ---------------------------------------------------------------------------

// SecretScanResult 是"这份 JSON 里有没有凭据形状"的结果。violations **只写键名/路径**,
// 不回显值(值可能是凭据)。
type SecretScanResult struct {
	OK         bool
	Violations []string
}

// LookLikeSecretKeyName 判定键名是否命中凭据形状(桌面端 looksLikeSecretKeyName)。
func LookLikeSecretKeyName(keyName string) bool {
	k := asciiLower(keyName)
	for _, p := range []string{
		"password", "passwd", "token", "secret", "credential", "api_key", "apikey",
		"private_key", "cookie", "jwt", "session_key", "access_key", "auth_key",
	} {
		if strings.Contains(k, p) {
			return true
		}
	}
	return false
}

// LookLikeSecretValue 判定字符串值是否命中凭据形状(桌面端 looksLikeSecretValue)。
func LookLikeSecretValue(value string) bool {
	if value == "" {
		return false
	}
	lower := asciiLower(value)
	for _, p := range []string{
		"password=", "passwd=", "token=", "secret=", "api_key=", "apikey=",
		"credential=", "access_key=", "auth_key=",
	} {
		if strings.Contains(lower, p) {
			return true
		}
	}
	if strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "basic ") {
		return true
	}
	return looksLikeOpaqueBlob(value)
}

// looksLikeOpaqueBlob:≥40 字符、不含路径分隔符、同时含大小写与数字的"不透明串"(令牌/密钥)。
func looksLikeOpaqueBlob(s string) bool {
	if len(s) < 40 {
		return false
	}
	var hasUpper, hasLower, hasDigit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '/' || c == '\\':
			return false // 路径/URL:不走这条
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '+' || c == '=' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return hasUpper && hasLower && hasDigit
}

// ScanJSONForSecrets 递归检查一份 JSON 里有没有凭据形状(键名形状 + 值形状)。
// where 是路径前缀(给违规项定位,例如 "selection");不回显值。
func ScanJSONForSecrets(v any, where string) SecretScanResult {
	res := SecretScanResult{OK: true}
	walkJSON(v, where, &res)
	return res
}

func walkJSON(v any, where string, res *SecretScanResult) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			path := k
			if where != "" {
				path = where + "." + k
			}
			if LookLikeSecretKeyName(k) {
				res.OK = false
				res.Violations = append(res.Violations, path+"(键名形状)")
			}
			walkJSON(t[k], path, res)
		}
	case []any:
		for i, item := range t {
			walkJSON(item, where+"["+itoa(int64(i))+"]", res)
		}
	case string:
		if LookLikeSecretValue(t) {
			res.OK = false
			res.Violations = append(res.Violations, where+"(值形状)")
		}
	}
}

// AuditManifestForSecrets 是包内清单的负向断言:清单里**不许**出现令牌/口令形状的
// 键或值(桌面端 auditManifestForSecrets)。清单只承载"路径 + 字节数 + 布尔 + 选择项",
// 一个文件内容字节都不放 —— 这条审计是它的机器判据。
func AuditManifestForSecrets(manifestText string) SecretScanResult {
	var root any
	if err := json.Unmarshal([]byte(manifestText), &root); err != nil {
		return SecretScanResult{OK: false, Violations: []string{"清单不是合法 JSON:" + err.Error()}}
	}
	return ScanJSONForSecrets(root, "")
}
