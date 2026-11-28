package source

import (
	"context"
	"net/url"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// 本文件实现「下载源自动回退」的解析侧:
//   1. 从下载地址反解出 (源, 核心, 游戏版本, 构建号);
//   2. 到**另一个源**上找同名核心 + 同名游戏版本的构建,给出候选下载地址。
//
// 回退要求「同名游戏版本」:两源的版本命名空间并不一致(如 BungeeCord 在创云叫 latest、
// 在 FastMirror 叫 general),找不到就返回空,由调用方给出「所有源都失败」的可读提示。

// SourceLabel 把内部源标识转成界面/日志里用的名字。
func SourceLabel(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "fastmirror":
		return "FastMirror"
	case "coreyun", "":
		return "创云镜像"
	default:
		return src
	}
}

// Candidate 是同一核心构建在**其它源**上的候选下载地址。
type Candidate struct {
	Source string `json:"source"` // 展示名(创云镜像 / FastMirror)
	URL    string `json:"url"`
	File   string `json:"file"`
	Build  string `json:"build,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type CoreRef struct {
	Source      string // CoreYun / FastMirror
	CoreName    string // 展示名(Leaves);空表示无法确定(仅凭文件名猜测)
	MCVersion   string // 游戏版本(1.21.11)
	CoreVersion string // 构建号(#157 / 138-9331167)
	File        string // 文件名
	URL         string
}

// ParseCoreDownloadURL 识别已知镜像的下载地址形态:
//
//	创云      https://www.coremirrors.com/dl/{核心名}/{游戏版本}/{构建目录}/{文件名}
//	FastMirror https://download.fastmirror.net/download/{核心名}/{游戏版本}/{构建号}
//
// 不做正则穷举,只按 host + 首段匹配;不是已知形态就返回 false(自定义 URL 不参与回退)。
func ParseCoreDownloadURL(raw string) (CoreRef, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return CoreRef{}, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return CoreRef{}, false
	}
	host := strings.ToLower(u.Hostname())
	segs := splitPath(u.Path)
	switch {
	case host == CoreYunHost || host == legacyCoreYunHost:
		// 期望 /dl/{name}/{ver}/{folder}/{file}
		if len(segs) < 4 || !strings.EqualFold(segs[0], "dl") {
			return CoreRef{}, false
		}
		ref := CoreRef{Source: "CoreYun", URL: raw, File: segs[len(segs)-1]}
		if len(segs) >= 5 {
			ref.CoreName = segs[1]
			ref.MCVersion = segs[2]
			ref.CoreVersion = segs[3]
		} else {
			// 上游那种「第一段就是游戏版本」的坏形态:只能确定版本。
			ref.MCVersion = segs[1]
			ref.CoreVersion = segs[2]
		}
		if ref.CoreName == ref.MCVersion {
			ref.CoreName = "" // 坏形态:核心名待猜
		}
		return ref, true
	case strings.HasSuffix(host, "fastmirror.net"):
		if len(segs) < 4 || !strings.EqualFold(segs[0], "download") {
			return CoreRef{}, false
		}
		ref := CoreRef{Source: "FastMirror", URL: raw,
			CoreName: segs[1], MCVersion: segs[2], CoreVersion: segs[3]}
		if len(segs) >= 5 {
			ref.File = segs[4]
		}
		return ref, true
	}
	return CoreRef{}, false
}

func splitPath(p string) []string {
	out := []string{}
	for _, s := range strings.Split(p, "/") {
		if s == "" {
			continue
		}
		if dec, err := url.PathUnescape(s); err == nil {
			s = dec
		}
		out = append(out, s)
	}
	return out
}

// sourceCore 是某个源上的一个核心(带该源自己的查询键)。
type sourceCore struct {
	ID   string // 查询键:创云是 TYPE(LEAVES),FastMirror 是 name(Leaves)
	Name string // 展示名
}

// normCoreName 归一化核心名用于匹配:小写、去掉空格/下划线/连字符等分隔符。
// 这样 "Legacy Fabric" / "legacy_fabric" / "LegacyFabric" 视为同一个。
func normCoreName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case ' ', '_', '-', '.':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// guessCoreFromFile 从文件名里猜核心名(leaves-1.21.11-#157.jar → leaves)。
// 只在地址里没有核心名(上游坏形态)时用。
func guessCoreFromFile(file string) string {
	f := strings.ToLower(strings.TrimSpace(file))
	for _, sep := range []string{"-", "_", "."} {
		if i := strings.Index(f, sep); i > 0 {
			f = f[:i]
			break
		}
	}
	return f
}

// listSourceCores 列出某个源上的核心。与「核心下载」页共用同一份内存缓存与单飞
// (见 corelist.go:10 分钟新鲜窗口 + 过期先出旧值再后台刷新),回退路径上不必每次都打上游。
func listSourceCores(ctx context.Context, src string) []sourceCore {
	r := coreListFromSource(canonicalSource(src))
	out := make([]sourceCore, 0, len(r.cores))
	for _, c := range r.cores {
		out = append(out, sourceCore{ID: c.Type, Name: c.Name})
	}
	return out
}

// findSourceCore 在某个源上按名字找核心(先精确、再归一化;再退到按类型键匹配)。
func findSourceCore(ctx context.Context, src, want string) (sourceCore, bool) {
	if strings.TrimSpace(want) == "" {
		return sourceCore{}, false
	}
	cores := listSourceCores(ctx, src)
	nw := normCoreName(want)
	for _, c := range cores {
		if strings.EqualFold(c.Name, want) || strings.EqualFold(c.ID, want) {
			return c, true
		}
	}
	for _, c := range cores {
		if normCoreName(c.Name) == nw || normCoreName(c.ID) == nw {
			return c, true
		}
	}
	return sourceCore{}, false
}

// pickBuildFor 在一组构建里挑一条:优先构建号完全一致的,否则取上游第一条(新在前)。
func pickBuildFor(builds []Build, want string) (Build, bool) {
	if len(builds) == 0 {
		return Build{}, false
	}
	want = strings.TrimSpace(want)
	if want != "" {
		for _, b := range builds {
			if strings.EqualFold(b.Build, want) {
				return b, true
			}
		}
	}
	return builds[0], true
}

// FallbackCandidates 给出「同一核心 + 同一游戏版本」在其它源上的候选下载地址。
// 返回顺序即尝试顺序。查不到(或版本命名空间不同)就返回空切片 —— 不猜、不静默换版本。
func FallbackCandidates(ctx context.Context, ref CoreRef) []Candidate {
	type srcSpec struct{ id string }
	order := []srcSpec{{"FastMirror"}, {"CoreYun"}}
	out := []Candidate{}
	want := ref.CoreName
	if strings.TrimSpace(want) == "" {
		want = guessCoreFromFile(ref.File)
	}
	for _, s := range order {
		if strings.EqualFold(s.id, ref.Source) {
			continue
		}
		core, ok := findSourceCore(ctx, s.id, want)
		if !ok {
			config.Debugf("回退源 %s 上没有核心 %q,跳过", SourceLabel(s.id), want)
			continue
		}
		vers, err := sourceVersions(ctx, s.id, core.ID)
		if err != nil {
			config.Debugf("回退源 %s 版本列表失败: %v", SourceLabel(s.id), err)
			continue
		}
		ver := matchVersion(vers, ref.MCVersion)
		if ver == "" {
			config.Debugf("回退源 %s 的核心 %s 没有版本 %q,跳过(不自动改版本)",
				SourceLabel(s.id), core.Name, ref.MCVersion)
			continue
		}
		bs, err := sourceBuilds(ctx, s.id, core.ID, ver)
		if err != nil || len(bs) == 0 {
			continue
		}
		b, ok := pickBuildFor(bs, ref.CoreVersion)
		if !ok || strings.TrimSpace(b.URL) == "" {
			continue
		}
		out = append(out, Candidate{Source: SourceLabel(s.id), URL: b.URL, File: b.File,
			Build: b.Build, Size: b.Size})
	}
	return out
}

// matchVersion 在候选版本里找与目标等价的(精确 → 忽略大小写 → 归一化)。
func matchVersion(versions []string, want string) string {
	want = strings.TrimSpace(want)
	if want == "" {
		return ""
	}
	for _, v := range versions {
		if v == want {
			return v
		}
	}
	for _, v := range versions {
		if strings.EqualFold(v, want) {
			return v
		}
	}
	return ""
}

func sourceVersions(ctx context.Context, src, id string) ([]string, error) {
	if strings.EqualFold(src, "fastmirror") {
		return FastMirrorVersions(ctx, id)
	}
	return CoreYunVersions(ctx, id)
}

func sourceBuilds(ctx context.Context, src, id, ver string) ([]Build, error) {
	if strings.EqualFold(src, "fastmirror") {
		return FastMirrorBuilds(ctx, id, ver)
	}
	return CoreYunBuilds(ctx, id, ver)
}
