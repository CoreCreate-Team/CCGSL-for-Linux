// Package source 封装各核心下载源的版本/构建查询。
// 契约与 Windows 版 CCGSL 一致:构建列表分页合并、版本按语义排序(新在前)。
package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	neturl "net/url"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

const (
	CoreYunHost    = "www.coremirrors.com"
	CoreYunBase    = "https://" + CoreYunHost + "/api/v1"
	FastMirrorBase = "https://download.fastmirror.net/api/v3"
	// 下载目录与 API 目录前缀不同(创云 /dl/、FastMirror /download/),用于上游没给可用 URL 时自行拼接。
	CoreYunDownloadBase    = "https://" + CoreYunHost + "/dl"
	FastMirrorDownloadBase = "https://download.fastmirror.net/download"
	legacyCoreYunHost      = "mirrors.coreyun.net"
)

// 下面四个变量是常量地址的可替换副本,单测把它们指向 httptest.Server。
var (
	coreYunBase            = CoreYunBase
	fastMirrorBase         = FastMirrorBase
	coreYunDownloadBase    = CoreYunDownloadBase
	fastMirrorDownloadBase = FastMirrorDownloadBase
)

// 上游接口的连接级超时(与 mods/downloadClient 同一套做法):
//
// 只设总超时是不够的 —— 上游 DNS 给出死 IP 时(例如创云 mirrors.coreyun.net 在
// 1.1.1.1 上解析到的 47.246.23.189),TCP 建连会一直悬挂,每个请求都要耗尽 15s
// 总超时;构建列表是「取核心显示名 + 取第一页」两次串行请求,就是 30s,界面长时间
// 停在骨架屏。连接/握手/响应头各自设上限后,这类失败在秒级返回可读错误。
var (
	sourceDialTimeout           = 5 * time.Second
	sourceTLSHandshakeTimeout   = 5 * time.Second
	sourceResponseHeaderTimeout = 8 * time.Second
)

// newSourceTransport 用默认传输的副本加连接级超时(保留默认的代理/连接池/HTTP2 行为)。
func newSourceTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: sourceDialTimeout, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = sourceTLSHandshakeTimeout
	tr.ResponseHeaderTimeout = sourceResponseHeaderTimeout
	return tr
}

// httpClient 是单次请求的总超时;分页拉全量构建时每页各算一次。
var httpClient = &http.Client{Timeout: 15 * time.Second, Transport: newSourceTransport()}

func getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ---- 版本比较 ----
// 与 Windows 版 core/CCGSLVersion.h 的 versionKey/compareVersion 对齐:
// 归一成「主.次.补丁.附加」四元组,非数字段记 0,预发布段映射成负数,故 正式版 > rc(-1000+n) > pre/beta(-2000+n)。

// versionSpecials 是 Windows 版的特殊版本名映射(没有 . - _ 分隔符时按名字查表)。
var versionSpecials = map[string][4]int{
	"horn": {1, 19, 2, 0}, "greathorn": {1, 19, 3, 0}, "executions": {1, 19, 4, 0},
	"trials": {1, 20, 1, 0}, "net": {1, 20, 2, 0}, "whisper": {1, 20, 4, 0},
}

// snapshotRe 匹配周快照版本名 24w31a / 26w14a。
// 周快照不参与 VersionKey(与未知名字同档 {0,0,0,0}),此正则仅供 IsWeekSnapshot 与测试使用。
var snapshotRe = regexp.MustCompile(`(?i)^(\d+)w(\d+)([a-z])$`)

// IsWeekSnapshot 报告版本名是否是 Mojang 周快照形态(26w14a)。
func IsWeekSnapshot(v string) bool { return snapshotRe.MatchString(strings.TrimSpace(v)) }

// 与 Windows 版逐字对齐:rc→c 的缩写映射发生在分词之前,pre/beta 段保留标记。
var (
	rcRe         = regexp.MustCompile(`(?i)rc`)
	preReleaseRe = regexp.MustCompile(`(?i)\s*pre[- ]?release\s*`)
	sepRe        = regexp.MustCompile(`[-_]`)
)

// safeToInt 与 Windows 版 version_detail::safeToInt 一致:非纯数字段记 0,超大值钳制。
func safeToInt(s string) int {
	v := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		v = v*10 + int(r-'0')
		if v > 1000000000 {
			return 1000000000
		}
	}
	return v
}

// VersionKey 把版本字符串归一成四元组(移植自 CCGSLVersion.h 的 versionKey)。
// 周快照(24w31a / 26w14a)与其它未知名字同档,返回 {0,0,0,0},排在最后。
func VersionKey(raw string) [4]int {
	v := strings.TrimSpace(raw)
	if v == "" {
		return [4]int{}
	}
	low := strings.ToLower(v)
	if !strings.ContainsAny(low, ".-_") {
		if k, ok := versionSpecials[low]; ok {
			return k
		}
		// 周快照(24w31a)与其它未知名字同档。
		return [4]int{}
	}
	v2 := low
	if strings.HasPrefix(v2, "v") {
		v2 = v2[1:]
	}
	v2 = sepRe.ReplaceAllString(v2, ".")
	v2 = rcRe.ReplaceAllString(v2, "c")
	v2 = preReleaseRe.ReplaceAllString(v2, ".pre")
	// snapshot 段映射成 0(它不是版本号,不能当数字段参与比较)。
	v2 = strings.ReplaceAll(v2, "snapshot", "0")
	parts := strings.Split(v2, ".")
	var nums [4]int
	// 段内再 ++i 表示「这一段的数字在下一段里,已被一起消费」(与 C++ 版一致)。
	for i, seg := 0, 0; seg < 4 && i < len(parts); i, seg = i+1, seg+1 {
		p := parts[i]
		// rc 候选段(-1000 + 数字),保证正式版排在其后。
		if p == "c" || (len(p) > 1 && p[0] == 'c') {
			next := 0
			if i+1 < len(parts) {
				next = safeToInt(parts[i+1])
			}
			n := next
			if n <= 0 {
				n = safeToInt(p[1:]) // 数字直接跟在段里,如 rc3 → c3
			}
			nums[seg] = -1000 + n
			if next > 0 {
				i++ // 跳过独立数字段(如 rc-3 里的 3)
			}
			continue
		}
		// pre/beta 段(-2000 + 数字),保证 rc 与正式版都排在其前。
		if strings.HasPrefix(p, "pre") || strings.HasPrefix(p, "beta") {
			next := 0
			if i+1 < len(parts) {
				next = safeToInt(parts[i+1])
			}
			n := next
			if n <= 0 {
				tail := p[3:]
				if strings.HasPrefix(p, "beta") {
					tail = p[4:]
				}
				n = safeToInt(tail)
			}
			nums[seg] = -2000 + n
			if next > 0 {
				i++
			}
			continue
		}
		nums[seg] = safeToInt(p)
	}
	return nums
}

// lowerByte 只处理 ASCII 字母(版本号里不出现非 ASCII 后缀)。
func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// CompareVersion 返回 a 相对 b 的大小:1 = a 更新,-1 = a 更旧,0 = 等价。
func CompareVersion(a, b string) int {
	ta, tb := VersionKey(a), VersionKey(b)
	switch {
	case ta == tb:
		return 0
	case ta[0] != tb[0]:
		return sign(ta[0] - tb[0])
	case ta[1] != tb[1]:
		return sign(ta[1] - tb[1])
	case ta[2] != tb[2]:
		return sign(ta[2] - tb[2])
	default:
		return sign(ta[3] - tb[3])
	}
}

func sign(v int) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	default:
		return 0
	}
}

// VersionGreater 返回 a 是否比 b 新(与 Windows 版 versionGreater 同语义)。
func VersionGreater(a, b string) bool {
	return CompareVersion(a, b) > 0
}

func SortVersionsDesc(vs []string) {
	sort.SliceStable(vs, func(i, j int) bool { return VersionGreater(vs[i], vs[j]) })
}

// ---- 创云镜像 ----

type Core struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Homepage    string `json:"homepage"`
	Icon        string `json:"icon"`
	Category    string `json:"category"`
	Deprecated  bool   `json:"deprecated"`

	// 下面是创云镜像 openapi 1.7.2 起 types[] 新增的字段(旧版缺失时为零值)。
	//
	// CategoryEN 与 Category 同口径的英文分类(Plugins/Mods/Hybrid/Bedrock/Other);
	// Categories 是上游原始的分类数组(如 ["official"]),原样透传;
	// Experimental 标记实验性核心(如 QUILT);
	// SiteBuilds 允许为 null(BEDROCK 就是 null),故用指针 —— 用 int64 会把
	// 「上游没给」和「真的是 0」混成一个值;
	// LocalBuilds 是本站磁盘上的实际构建数。
	CategoryEN   string   `json:"category_en,omitempty"`
	Categories   []string `json:"categories,omitempty"`
	Experimental bool     `json:"experimental,omitempty"`
	SiteBuilds   *int64   `json:"site_builds,omitempty"`
	LocalBuilds  int64    `json:"local_builds,omitempty"`

	// Kind 是派生字段(不是上游 JSON):由 CoreKindOf 按 category/类型/产物判定,
	// 供前端与安装侧区分「Java 核心」与「基岩版核心」。
	Kind CoreKind `json:"kind"`
	// DiskDir 是上游下载路径里的核心目录名(≠ 显示名,如 "Legacy Fabric" →
	// "Legacy-Fabric"),见 coreYunDiskDir。
	DiskDir string `json:"disk_dir,omitempty"`
}

func CoreYunTypes(ctx context.Context) ([]Core, error) {
	var v struct {
		Types []struct {
			Type         string   `json:"type"`
			Name         string   `json:"name"`
			Description  string   `json:"description"`
			Homepage     string   `json:"homepage"`
			Icon         string   `json:"icon"`
			Category     string   `json:"category"`
			CategoryEN   string   `json:"category_en"`
			Categories   []string `json:"categories"`
			Deprecated   bool     `json:"deprecated"`
			Experimental bool     `json:"experimental"`
			SiteBuilds   *int64   `json:"site_builds"`
			LocalBuilds  int64    `json:"local_builds"`
		} `json:"types"`
	}
	if err := getJSON(ctx, coreYunBase+"/types", &v); err != nil {
		return nil, err
	}
	out := make([]Core, 0, len(v.Types))
	for _, t := range v.Types {
		if t.Name == "" {
			continue
		}
		c := Core{
			Name: t.Name, Type: t.Type, Description: t.Description, Homepage: t.Homepage,
			Icon: t.Icon, Category: t.Category, Deprecated: t.Deprecated,
			CategoryEN: t.CategoryEN, Categories: t.Categories, Experimental: t.Experimental,
			SiteBuilds: t.SiteBuilds, LocalBuilds: t.LocalBuilds,
		}
		c.DiskDir = coreYunDiskDir(c)
		// 基岩版判定优先用上游 category(权威),类型名/产物形态兜底。
		c.Kind = CoreKindOf(c.Category, c.Type, c.DiskDir, "")
		out = append(out, c)
	}
	return out, nil
}

// coreYunDiskDir 返回核心在创云镜像 /dl/ 树上的**目录名**(下载直链的第一段)。
//
// 新 API 文档明确:「直链首段是磁盘上的核心目录名, 不是显示名: 显示名
// Legacy Fabric 对应 /dl/Legacy-Fabric/...」。所以任何「拿显示名去拼/改下载
// 地址」的老逻辑都是错的,必须用这个目录名。
//
// 取值优先级(都来自上游,不做猜测):
//  1. icon 字段中的 /dl/<目录名>-ICON/icon.png;
//  2. 显示名把空格换成 '-'(Legacy Fabric → Legacy-Fabric,与 ① 逐条实测一致,
//     31/31 个核心全部吻合)。
func coreYunDiskDir(c Core) string {
	if d := diskDirFromIcon(c.Icon); d != "" {
		return d
	}
	return strings.ReplaceAll(strings.TrimSpace(c.Name), " ", "-")
}

// diskDirFromIcon 从 icon 直链里取出核心目录名(…/dl/<目录名>-ICON/icon.<ext>)。
func diskDirFromIcon(icon string) string {
	raw := strings.TrimSpace(icon)
	if raw == "" {
		return ""
	}
	u, err := neturl.Parse(raw)
	if err != nil {
		return ""
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	// 期望 ['dl', '<目录名>-ICON', 'icon.png']
	if len(segs) < 2 || !strings.EqualFold(segs[0], "dl") {
		return ""
	}
	name, err := neturl.PathUnescape(segs[1])
	if err != nil {
		name = segs[1]
	}
	if !strings.HasSuffix(strings.ToUpper(name), "-ICON") {
		return ""
	}
	return name[:len(name)-len("-ICON")]
}

func CoreYunVersions(ctx context.Context, typ string) ([]string, error) {
	var v struct {
		GameVersions []string `json:"game_versions"`
	}
	if err := getJSON(ctx, coreYunBase+"/types/"+typ+"/versions", &v); err != nil {
		return nil, err
	}
	SortVersionsDesc(v.GameVersions)
	return v.GameVersions, nil
}

type Build struct {
	Build string `json:"build"`
	File  string `json:"file"`
	Size  int64  `json:"size"`
	URL   string `json:"url"`
	// SHA256 / Kind 是 openapi 1.7.2 起 files[] 新增的字段(kind 可能为空串),
	// 用于校验与区分产物用途;旧版缺失时为零值。
	SHA256 string `json:"sha256,omitempty"`
	Kind   string `json:"kind,omitempty"`
	// Arch 是本机平台标记(派生字段,不是上游 JSON):基岩版核心的构建按平台
	// 分档(BDS 的 build 名是 "Windows版" / "Linux版"),排在最前的那一档就是
	// 本机可用的;Java 核心不按平台分档,留空。
	Arch string `json:"arch,omitempty"`
}

type coreYunFile struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Kind   string `json:"kind"`
}

// coreYunBuild 是上游构建(一个版本可以有多个构建,一个构建可以有多个文件)。
type coreYunBuild struct {
	Build  string        `json:"build"`
	Folder string        `json:"folder"`
	Files  []coreYunFile `json:"files"`
}

// coreYunURLFix 把上游给的下载地址修成可用形态。
//
// 新 API(openapi 1.7.2)明确:「/dl/{core}/… 路径各段均为磁盘目录名({core} 是
// 核心磁盘目录名, 不是显示名;显示名 Legacy Fabric 对应 /dl/Legacy-Fabric/…)」。
// 因此第一段**必须是 disk**(coreYunDiskDir 的结果),不是显示名 name ——
// 拿显示名去替换会把 "Legacy Fabric" 写成带空格的 "Legacy%20Fabric",直链 404。
//
// 只有在「第一段既不是磁盘目录名、又正好等于本次请求的游戏版本」时才修
// (那是上游历史上把游戏版本填错位置的形态);其它形态一律原样返回,不猜。
func coreYunURLFix(raw, disk, gameVer string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.TrimSpace(disk) == "" {
		return raw
	}
	u, err := neturl.Parse(raw)
	if err != nil {
		return raw
	}
	segs := strings.Split(u.Path, "/")
	// 期望 ['', 'dl', 第一段, 游戏版本, 构建目录, 文件名…]
	if len(segs) < 5 || !strings.EqualFold(segs[1], "dl") {
		return raw
	}
	first, err := neturl.PathUnescape(segs[2])
	if err != nil {
		first = segs[2]
	}
	if strings.EqualFold(strings.TrimSpace(first), strings.TrimSpace(disk)) {
		return raw // 已经是可用形态
	}
	if gameVer == "" || !strings.EqualFold(strings.TrimSpace(first), strings.TrimSpace(gameVer)) {
		return raw // 不是那处已知的填错:不动
	}
	segs[2] = disk
	u.Path = strings.Join(segs, "/")
	u.RawPath = "" // 让 URL.String() 用 u.Path 重新转义(磁盘目录名里可能有空格)
	return u.String()
}

// coreYunCoreRef 是一个核心在创云镜像上的两个名字,带 10 分钟缓存:
// name 是显示名(界面用),disk 是磁盘目录名(拼/改下载地址用)。
// 取不到时两者都为空,调用方按上游 URL 原样透传。
type coreYunCoreRef struct {
	name string
	disk string
}

func coreYunTypeRef(ctx context.Context, typ string) coreYunCoreRef {
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return coreYunCoreRef{}
	}
	coreYunNameCacheMu.Lock()
	if e, ok := coreYunNameCache[strings.ToUpper(typ)]; ok && time.Since(e.at) < 10*time.Minute {
		coreYunNameCacheMu.Unlock()
		return coreYunCoreRef{name: e.name, disk: e.disk}
	}
	coreYunNameCacheMu.Unlock()

	var v struct {
		Name string `json:"name"`
		Icon string `json:"icon"`
	}
	if err := getJSON(ctx, coreYunBase+"/types/"+neturl.PathEscape(typ), &v); err != nil {
		config.Debugf("创云核心 %s 目录名获取失败(下载地址将按上游原样透传): %v", typ, err)
		return coreYunCoreRef{}
	}
	ref := coreYunCoreRef{name: strings.TrimSpace(v.Name)}
	ref.disk = diskDirFromIcon(v.Icon)
	if ref.disk == "" {
		ref.disk = strings.ReplaceAll(ref.name, " ", "-")
	}
	if ref.name != "" || ref.disk != "" {
		coreYunNameCacheMu.Lock()
		coreYunNameCache[strings.ToUpper(typ)] = coreYunNameEntry{name: ref.name, disk: ref.disk, at: time.Now()}
		coreYunNameCacheMu.Unlock()
	}
	return ref
}

type coreYunNameEntry struct {
	name string
	disk string
	at   time.Time
}

var (
	coreYunNameCacheMu sync.Mutex
	coreYunNameCache   = map[string]coreYunNameEntry{}
)

// pickBuildFile 在一个构建的多个产物里挑真正的核心文件,优先级:
//  1. 文件名里带该核心类型关键字(forge/neoforge/paper/…,含不带下划线的写法);
//  2. 请求的不是 VANILLA 时,minecraft_server.* / server.jar 这类原版服务端 jar 降级;
//  3. URL 为空的一律排除;
//  4. 同分时保持上游顺序(稳定、可复现)。
func pickBuildFile(typ string, files []coreYunFile) (coreYunFile, bool) {
	keys := typeKeywords(typ)
	best := -1
	bestScore := -1 << 30
	for i, f := range files {
		if strings.TrimSpace(f.URL) == "" {
			continue
		}
		low := strings.ToLower(f.File)
		score := 0
		for _, k := range keys {
			if k != "" && strings.Contains(low, k) {
				score += 100
				break
			}
		}
		if strings.EqualFold(strings.TrimSpace(typ), "VANILLA") {
			// 原版:minecraft_server.* 就是正主,给一点加权即可。
			if strings.HasPrefix(low, "minecraft_server") || low == "server.jar" {
				score += 10
			}
		} else if strings.HasPrefix(low, "minecraft_server") || low == "server.jar" || low == "server.zip" {
			// 核心包旁附带的原版服务端:降级。
			score -= 50
		}
		// 平台偏好:上游会把多平台产物并排放在一个构建下,有 Linux 产物时优先选它。
		if hostOS() != "windows" {
			switch {
			// Windows 标记先判:如 endstone-win_amd64 同时含 "amd64"。
			case strings.Contains(low, "win64"), strings.Contains(low, "win32"),
				strings.Contains(low, "windows"), strings.Contains(low, "-win_"), strings.Contains(low, "-win."):
				score -= 20
			case strings.Contains(low, "linux"), strings.Contains(low, "amd64"),
				strings.Contains(low, "x86_64"), strings.Contains(low, "-x64"):
				score += 20
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return coreYunFile{}, false
	}
	return files[best], true
}

// hostOS 独立成函数,方便测试替换(runtime.GOOS 在测试里改不了)。
var hostOS = func() string { return runtime.GOOS }

// typeKeywords 把核心类型拆成可用于文件名匹配的关键字(小写、去下划线)。
//
//	FORGE          → [forge]                  (文件名 forge-1.16.5-36.2.42.zip)
//	NEOFORGE       → [neoforge]               (neoforge-21.1.250.zip)
//	LEGACY_FABRIC  → [legacyfabric, fabric]   (legacy-fabric-server-…)
//	VELOCITY_CTD   → [velocityctd, velocity]
func typeKeywords(typ string) []string {
	t := strings.ToLower(strings.TrimSpace(typ))
	if t == "" {
		return nil
	}
	out := []string{strings.ReplaceAll(t, "_", "")}
	if i := strings.Index(t, "_"); i > 0 {
		out = append(out, t[i+1:]) // NEOFORGE 风格的前缀:取后缀再试一次
		out = append(out, t[:i])
	}
	return out
}

// CoreYunBuilds 分页拉全量构建(单页 25,与 Windows 版契约一致)。
// 返回的 URL 已经过 coreYunURLFix 修正;基岩版核心的构建会按本机平台排序
// (见 orderBuildsForHost)。
func CoreYunBuilds(ctx context.Context, typ, ver string) ([]Build, error) {
	// 下载地址的第一段是**磁盘目录名**(不是显示名);取不到也不报错,只是不改写 URL。
	ref := coreYunTypeRef(ctx, typ)
	var all []Build
	offset := 0
	for {
		var page struct {
			Count  int64          `json:"count"`
			Builds []coreYunBuild `json:"builds"`
		}
		url := fmt.Sprintf("%s/types/%s/versions/%s?offset=%d&limit=25", coreYunBase, typ, ver, offset)
		if err := getJSON(ctx, url, &page); err != nil {
			if offset == 0 {
				return nil, err
			}
			break // 后续页失败:用已拉到的部分
		}
		for _, b := range page.Builds {
			if len(b.Files) == 0 {
				continue
			}
			f, ok := pickBuildFile(typ, b.Files)
			if !ok {
				continue
			}
			name := b.Build
			if name == "" {
				name = b.Folder
			}
			dl := coreYunURLFix(f.URL, ref.disk, ver)
			// 上游连 url 字段都没给(或给了个空串)时自行拼:
			// /dl/{磁盘目录名}/{游戏版本}/{构建目录}/{文件名}
			if strings.TrimSpace(dl) == "" && ref.disk != "" {
				folder := b.Folder
				if folder == "" {
					folder = b.Build
				}
				dl = strings.TrimRight(coreYunDownloadBase, "/") + "/" +
					neturl.PathEscape(ref.disk) + "/" + neturl.PathEscape(ver) + "/" +
					neturl.PathEscape(folder) + "/" + neturl.PathEscape(f.File)
			}
			all = append(all, Build{Build: name, File: f.File, Size: f.Size, URL: dl,
				SHA256: f.SHA256, Kind: f.Kind, Arch: hostArchiveTag(name)})
		}
		offset += len(page.Builds)
		if len(page.Builds) == 0 || (page.Count > 0 && int64(offset) >= page.Count) {
			break
		}
	}
	// 基岩版核心的构建按平台分档(BDS 同时给 Windows版/Linux版 两个同名 zip),
	// 必须把本机平台那一档排在最前,否则在 Linux 上会把 Windows 包排第一。
	orderBuildsForHost(all, CoreKindOf("", typ, "", ""))
	return all, nil
}

// hostArchiveTag 把上游的构建标签(基岩版 BDS 的 "Windows版" / "Linux版",
// 或 Endstone/LeviLamina 的 "…-linux-x86_64")归一成平台标记;认不出返回空串。
func hostArchiveTag(label string) string {
	low := strings.ToLower(label)
	switch {
	case strings.Contains(low, "linux"):
		return "linux"
	case strings.Contains(low, "windows"), strings.Contains(low, "win版"), strings.Contains(low, "win64"),
		strings.Contains(low, "win32"):
		return "windows"
	case strings.Contains(low, "mac"), strings.Contains(low, "darwin"), strings.Contains(low, "osx"):
		return "darwin"
	}
	return ""
}

// orderBuildsForHost 把与本机平台相符的构建稳定地排到前面(其余保持上游顺序)。
// 只在基岩版那一侧生效:Java 核心的构建不按平台分档,乱排会打乱「新→旧」的顺序。
func orderBuildsForHost(bs []Build, kind CoreKind) {
	if kind != KindBedrock || len(bs) < 2 {
		return
	}
	want := hostOS()
	sort.SliceStable(bs, func(i, j int) bool {
		return hostRank(bs[i].Arch, want) < hostRank(bs[j].Arch, want)
	})
}

// hostRank 越小越靠前:本机平台 = 0,未知平台 = 1,其它平台 = 2。
func hostRank(arch, want string) int {
	switch {
	case arch == "":
		return 1
	case arch == want:
		return 0
	default:
		return 2
	}
}

// ---- FastMirror(同一分页契约) ----

// FastMirrorTypes 列出 FastMirror 支持的核心。
func FastMirrorTypes(ctx context.Context) ([]Core, error) {
	var v struct {
		Success bool `json:"success"`
		Data    []struct {
			Name       string   `json:"name"`
			Tag        string   `json:"tag"`
			Homepage   string   `json:"homepage"`
			MCVersions []string `json:"mc_versions"`
		} `json:"data"`
	}
	if err := getJSON(ctx, fastMirrorBase, &v); err != nil {
		return nil, err
	}
	out := make([]Core, 0, len(v.Data))
	for _, c := range v.Data {
		if c.Name == "" {
			continue
		}
		desc := c.Homepage
		if len(c.MCVersions) > 0 {
			desc = fmt.Sprintf("%s · 支持 %d 个版本", c.Homepage, len(c.MCVersions))
		}
		out = append(out, Core{Type: c.Name, Name: c.Name, Description: desc,
			// FastMirror 不提供 category;类型名/产物形态兜底。
			Kind: CoreKindOf("", c.Name, "", ""), DiskDir: strings.ReplaceAll(c.Name, " ", "-")})
	}
	return out, nil
}

func FastMirrorVersions(ctx context.Context, name string) ([]string, error) {
	var v struct {
		Success bool `json:"success"`
		Data    struct {
			Versions   []string `json:"versions"`
			MCVersions []string `json:"mc_versions"`
		} `json:"data"`
	}
	if err := getJSON(ctx, fastMirrorBase+"/"+neturl.PathEscape(name), &v); err != nil {
		return nil, err
	}
	vs := v.Data.Versions
	if len(vs) == 0 {
		vs = v.Data.MCVersions
	}
	SortVersionsDesc(vs)
	return vs, nil
}

// fastMirrorBuild 覆盖 FastMirror API v3 的当前字段与历史等价字段。
// 构建列表字段:name / mc_version / core_version / update_time / sha1(无 url/file/size);
// 单构建端点 api/v3/{name}/{ver}/{core_version} 另带 filename + download_url。
// 归一规则:构建号取 core_version → build → sha1 前 12 位;
// 文件名取 filename → file → {name}-{mc_version}-{core_version}.jar;
// 下载地址取 download_url → url → 按 /download/{name}/{mc_version}/{core_version} 拼;
// size 缺失留 0(界面显示「—」),不因此丢弃该构建。
type fastMirrorBuild struct {
	Name        string `json:"name"`
	MCVersion   string `json:"mc_version"`
	CoreVersion string `json:"core_version"`
	UpdateTime  string `json:"update_time"`
	SHA1        string `json:"sha1"`

	// 兼容字段(上游历史版本 / 其它镜像实现):
	Build       string `json:"build"`
	File        string `json:"file"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
	DownloadURL string `json:"download_url"`
	Filename    string `json:"filename"`
}

// resolve 把一条上游构建归一成 Build(永不返回「空 URL」)。
func (b fastMirrorBuild) resolve(coreName, reqVer string) Build {
	name := firstNonEmpty(b.Name, coreName)
	mc := firstNonEmpty(b.MCVersion, reqVer)
	core := firstNonEmpty(b.CoreVersion, b.Build)
	if core == "" && len(b.SHA1) >= 12 {
		core = b.SHA1[:12]
	}
	file := firstNonEmpty(b.Filename, b.File)
	if file == "" && name != "" && mc != "" && core != "" {
		file = name + "-" + mc + "-" + core + ".jar"
	}
	dl := firstNonEmpty(b.DownloadURL, b.URL)
	if strings.TrimSpace(dl) == "" && name != "" && mc != "" && core != "" {
		dl = strings.TrimRight(fastMirrorDownloadBase, "/") + "/" +
			neturl.PathEscape(name) + "/" + neturl.PathEscape(mc) + "/" + neturl.PathEscape(core)
	}
	if strings.TrimSpace(dl) == "" {
		// 连 name 都没有:用请求参数兜底拼一个,仍然不丢弃。
		dl = strings.TrimRight(fastMirrorDownloadBase, "/") + "/" +
			neturl.PathEscape(coreName) + "/" + neturl.PathEscape(reqVer) + "/" + neturl.PathEscape(core)
	}
	return Build{Build: core, File: file, Size: b.Size, URL: dl}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func FastMirrorBuilds(ctx context.Context, name, ver string) ([]Build, error) {
	var all []Build
	offset := 0
	for {
		var page struct {
			Success bool `json:"success"`
			Data    struct {
				Count  int64           `json:"count"`
				Builds json.RawMessage `json:"builds"`
			} `json:"data"`
		}
		url := fmt.Sprintf("%s/%s/%s?offset=%d&limit=25", fastMirrorBase,
			neturl.PathEscape(name), neturl.PathEscape(ver), offset)
		if err := getJSON(ctx, url, &page); err != nil {
			if offset == 0 {
				return nil, err
			}
			break
		}
		var builds []fastMirrorBuild
		_ = json.Unmarshal(page.Data.Builds, &builds)
		for _, b := range builds {
			all = append(all, b.resolve(name, ver))
		}
		offset += len(builds)
		if len(builds) == 0 || (page.Data.Count > 0 && int64(offset) >= page.Data.Count) {
			break
		}
	}
	return all, nil
}
