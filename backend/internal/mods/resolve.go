// 本文件实现「按人话名 / slug / 项目 id 安装附加包」的解析链路:
//
//	id / slug / 人话名 → 上游搜索(Modrinth + Hangar)→ 挑最匹配的项目
//	→ 校验「该 MC 版本 + 该加载器」下确实有文件(必要时按同族加载器或
//	  上游未声明的兼容范围放宽,并显式告知)→ 回填 slug / 文件名 / 目录。
//
// 选不到时不抛「缺少 id」这类工具语言,而是给出:试过什么、有哪些候选、下一步该调哪个工具。
package mods

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- 请求 / 结果 ----

type AddonRequest struct {
	Ref        string // 人话名 / slug / 项目 id(模型给的 id、query、name 都归到这里)
	Source     string // "" 自动 / modrinth / hangar / official(官方渠道)
	Category   string // plugin / mod / 空(按服务器类型推断)
	MCVersion  string
	Loader     string
	ServerType string // 服务器记录里的类型,用于推断加载器与目标目录
	VersionKey string // 指定发布版本(Modrinth release id / Hangar 版本名)
	Prefer     string // PreferMirror / PreferAuto
}

type AddonResolution struct {
	Source     string
	ProjectID  string
	Slug       string
	Title      string
	FileURL    string
	FileName   string
	Loader     string
	MCVersion  string
	VersionKey string
	Dir        string // plugins / mods
	Resolved   string // 「把「LuckPerms」解析成了 luckperms(Modrinth)」——给人和模型核对
	Notes      []string
}

// NormalizeCategory 归一附加包类别(插件 / 模组 / 基岩附加包)。
// 模型可能写 plugins、Bukkit、mods、resource_pack 等各种说法。
func NormalizeCategory(cat string) string {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "", "auto":
		return ""
	case "plugin", "plugins", "bukkit", "spigot", "paper", "purpur", "folia":
		return "plugin"
	case "mod", "mods", "forge", "fabric", "neoforge", "quilt", "modpack-mod":
		return "mod"
	case "bedrock_addon", "bedrock", "addon", "behavior_pack", "resource_pack", "mcpack", "mcaddon":
		return "bedrock_addon"
	}
	return strings.ToLower(strings.TrimSpace(cat))
}

// DirForCategory 由类别与加载器决定落盘目录(plugins/ 或 mods/)。
func DirForCategory(cat, loader, serverType string) string {
	if dir := DirForLoader(loader, serverType); dir != "" {
		switch NormalizeLoader(loader) {
		case "", "unknown":
			// 加载器不认识:按类别兜底,避免插件被塞进 mods/。
			if NormalizeCategory(cat) == "plugin" {
				return "plugins"
			}
			if NormalizeCategory(cat) == "mod" {
				return "mods"
			}
		}
		return dir
	}
	if NormalizeCategory(cat) == "plugin" {
		return "plugins"
	}
	return "mods"
}

// ---- 官方发布渠道 ----
//
// 有些插件不在 Modrinth/Hangar 上架对应平台的包(典型:spark 的 Paper 版只在官方 CI),
// 表里每条都写明来源,不猜、不搜野仓库。
type officialChannel struct {
	Names  []string // 人话名(归一后比较,忽略大小写/空格/连字符/下划线)
	Slug   string
	Title  string
	Source string // official:<job>
	Job    string // Jenkins job 路径
	Note   string
}

var officialChannels = []officialChannel{
	{
		Names: []string{"spark", "sparkprofiler", "spark性能分析"}, Slug: "spark", Title: "spark",
		Source: "official:spark", Job: "spark",
		Note: "spark 的 Paper/Bukkit 版只在官方 CI 发布(Modrinth 上只有 Fabric/Forge/NeoForge);" +
			"另注:Paper 1.21 及以上的核心已内置 spark,这个插件版属于可选。",
	},
}

// ciBase 是官方 CI(Jenkins)地址,做成变量便于单测替换。
var ciBase = "https://ci.lucko.me"

// ---- 解析入口 ----

// ResolveAddon 把「名字 / slug / id」解析成一条可下载的安装方案。
//
// 返回的错误是给人和模型看的:说清试过哪些候选、为什么不行、下一步调什么工具。
func ResolveAddon(ctx context.Context, req AddonRequest) (*AddonResolution, error) {
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		return nil, fmt.Errorf("缺少 id/query:请给出要安装的插件/模组名字(如 LuckPerms)、" +
			"Modrinth slug/项目 id,或用 url + file_name 直接给下载地址")
	}
	cat := NormalizeCategory(req.Category)
	loader := NormalizeLoader(req.Loader)
	if loader == "" {
		loader = LoaderForServerType(req.ServerType)
	}
	mc := strings.TrimSpace(req.MCVersion)
	dirName := DirForCategory(cat, loader, req.ServerType)

	cands := proposeCandidates(ctx, ref, cat, mc, loader, req)
	if len(cands) == 0 {
		return nil, resolveFailedError(ref, mc, loader, cat, nil, nil)
	}

	var tried []string
	var notes []string
	for _, c := range cands {
		fileURL, fileName, extra, err := resolveCandidateFile(ctx, c, mc, loader, cat, req.VersionKey, req.Prefer)
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s(%s): %v", c.Source, c.Slug, err))
			continue
		}
		notes = append(notes, extra...)
		if c.Note != "" {
			notes = append(notes, c.Note)
		}
		title := c.Title
		if title == "" {
			title = c.Slug
		}
		out := &AddonResolution{
			Source: c.Source, ProjectID: c.ProjectID, Slug: c.Slug, Title: title,
			FileURL: fileURL, FileName: fileName, Loader: loader, MCVersion: mc,
			VersionKey: req.VersionKey, Dir: dirName,
			Resolved: fmt.Sprintf("把「%s」解析成了 %s(%s)", ref, c.Slug, sourceLabel(c.Source)),
			Notes:    notes,
		}
		// 直试 slug 成功的路径上还没有项目元数据:补一次项目查询,把规范 slug/项目 id
		// 回填给模型(它下一轮可能直接用这个 id 调用,免得再解析一次)。
		if c.Source == "modrinth" && c.ProjectID == "" {
			if p, err := ModrinthProject(ctx, c.Slug, req.Prefer); err == nil {
				if p.Slug != "" {
					out.Slug = p.Slug
				}
				if p.ID != "" {
					out.ProjectID = p.ID
				}
				if p.Title != "" {
					out.Title = p.Title
				}
				out.Resolved = fmt.Sprintf("把「%s」解析成了 %s(%s)", ref, out.Slug, sourceLabel(c.Source))
			}
		}
		return out, nil
	}
	return nil, resolveFailedError(ref, mc, loader, cat, cands, tried)
}

// allowHangar 判断是否该去 Hangar 找:那里只有 Paper/BungeeCord/Velocity 插件。
func allowHangar(cat, loader string) bool {
	if cat == "mod" {
		return false
	}
	if cat == "" {
		switch NormalizeLoader(loader) {
		case "fabric", "quilt", "forge", "neoforge", "mohist", "arclight", "banner", "magma":
			return false
		}
	}
	return true
}

// ---- 候选生成 ----

type addonCandidate struct {
	Source    string
	Slug      string
	ProjectID string
	Title     string
	Score     int
	Downloads int64
	Note      string
}

// proposeCandidates 按「越精确越先试」的顺序给出候选项目:
//  1. 官方渠道表(精确名字命中,如 spark);
//  2. 直接按 slug/id 试(模型给 id/slug 时一次命中,不做多余搜索);
//  3. 上游搜索(Modrinth + Hangar),按名字相似度挑最匹配的。
func proposeCandidates(ctx context.Context, ref, cat, mc, loader string, req AddonRequest) []addonCandidate {
	var out []addonCandidate
	seen := map[string]bool{}
	add := func(c addonCandidate) {
		key := c.Source + "|" + strings.ToLower(c.Slug)
		if c.Slug == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, c)
	}

	src := strings.ToLower(strings.TrimSpace(req.Source))
	switch src {
	case "official", "official-ci", "ci":
		for _, ch := range officialChannels {
			if channelMatches(ch, ref) {
				add(addonCandidate{Source: ch.Source, Slug: ch.Slug, Title: ch.Title, Score: 130, Note: ch.Note})
			}
		}
		return out
	case "modrinth", "hangar":
		// 指定来源时:先按 slug/id 直试,再用**同一来源**的搜索兜底
		// (模型给了来源但给的是人话名的情况)。
		add(addonCandidate{Source: src, Slug: ref, Score: 120})
		if lower := strings.ToLower(ref); lower != ref {
			add(addonCandidate{Source: src, Slug: lower, Score: 118})
		}
		for _, h := range searchCandidates(ctx, ref, cat, mc, loader, req.Prefer) {
			if h.Source == src {
				add(h)
			}
		}
		return out
	}

	for _, ch := range officialChannels {
		if channelMatches(ch, ref) {
			add(addonCandidate{Source: ch.Source, Slug: ch.Slug, Title: ch.Title, Score: 130, Note: ch.Note})
		}
	}
	// 先直试 slug/id(失败会继续走搜索);大小写各试一次:Modrinth 的 slug 是小写。
	add(addonCandidate{Source: "modrinth", Slug: ref, Score: 110})
	if lower := strings.ToLower(ref); lower != ref {
		add(addonCandidate{Source: "modrinth", Slug: lower, Score: 108})
	}
	// Hangar 只托管插件:模组(或模组加载器)不去 Hangar 找,免得装错目录。
	if allowHangar(cat, loader) {
		add(addonCandidate{Source: "hangar", Slug: ref, Score: 100})
		if lower := strings.ToLower(ref); lower != ref {
			add(addonCandidate{Source: "hangar", Slug: lower, Score: 98})
		}
	}

	// 搜索补位:人话名(带空格/大小写差异/上游 slug 与标题不一致)靠这一步兜住。
	hits := searchCandidates(ctx, ref, cat, mc, loader, req.Prefer)
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Downloads > hits[j].Downloads
	})
	for i, h := range hits {
		if i >= 6 {
			break
		}
		add(h)
	}
	return out
}

func channelMatches(ch officialChannel, ref string) bool {
	n := normalizeName(ref)
	for _, want := range ch.Names {
		if n == normalizeName(want) {
			return true
		}
	}
	return false
}

// searchCandidates 在 Modrinth 与 Hangar 上按名字搜索,只保留与名字相关的项目。
func searchCandidates(ctx context.Context, ref, cat, mc, loader, prefer string) []addonCandidate {
	var out []addonCandidate
	kind := ""
	switch cat {
	case "plugin":
		kind = "plugin"
	case "mod":
		kind = "mod"
	}
	serverOnly := cat == "mod" // 服主装模组要的是服务端可用的,客户端独占的给出来只会装错
	list, _, _, err := SearchModrinthVia(ctx, ref, mc, 10, 0, serverOnly, kind, prefer)
	if err != nil || len(list) == 0 {
		// 带 facet 搜不到时(上游常常没声明)退化成不带 facet 的搜索,
		// 以便区分「项目存在但没声明该版本」与「项目根本不存在」。
		if alt, _, _, aerr := SearchModrinthVia(ctx, ref, "", 10, 0, false, kind, prefer); aerr == nil && len(alt) > 0 {
			list = alt
		}
	}
	for _, a := range list {
		if sc := addonNameScore(ref, a); sc > 0 {
			out = append(out, addonCandidate{Source: "modrinth", Slug: a.Slug, ProjectID: a.ID,
				Title: a.Title, Score: sc, Downloads: a.Downloads,
				Note: fmt.Sprintf("候选来自 Modrinth 搜索:%s(%s)", a.Title, a.Slug)})
		}
	}
	if allowHangar(cat, loader) {
		if hList, _, herr := SearchHangar(ctx, ref, mc, 10, 0); herr == nil {
			for _, a := range hList {
				if sc := addonNameScore(ref, a); sc > 0 {
					out = append(out, addonCandidate{Source: "hangar", Slug: a.Slug, ProjectID: a.ID,
						Title: a.Title, Score: sc, Downloads: a.Downloads,
						Note: fmt.Sprintf("候选来自 Hangar 搜索:%s(%s)", a.Title, a.Slug)})
				}
			}
		}
	}
	_ = loader
	return out
}

// ModrinthProject 读项目元数据(slug/id → 规范 slug、项目 id、标题)。
// 用于把"直接按 slug 试成功"的结果补成可核对的规范名字,回给模型复用。
func ModrinthProject(ctx context.Context, idOrSlug, prefer string) (Addon, error) {
	var v struct {
		ID          string `json:"id"`
		Slug        string `json:"slug"`
		Title       string `json:"title"`
		Description string `json:"description"`
		ProjectType string `json:"project_type"`
	}
	var lastErr error
	for _, base := range modrinthBases(prefer) {
		if err := getJSON(ctx, base+"/project/"+url.PathEscape(idOrSlug), nil, &v); err != nil {
			lastErr = err
			continue
		}
		return Addon{ID: v.ID, Slug: v.Slug, Title: v.Title, Description: v.Description,
			ProjectType: v.ProjectType, Source: "modrinth"}, nil
	}
	if lastErr != nil {
		return Addon{}, lastErr
	}
	return Addon{}, fmt.Errorf("项目不存在: %s", idOrSlug)
}

// addonNameScore 给「搜索结果与用户所给名字」的匹配度打分(0 = 不相关,直接丢弃):
// 精确同名 > 前缀 > 包含;分数低的不给候选,免得把「Spark Login」当成 spark。
func addonNameScore(query string, a Addon) int {
	q := normalizeName(query)
	if q == "" {
		return 0
	}
	slug := normalizeName(a.Slug)
	title := normalizeName(a.Title)
	switch {
	case q == slug:
		return 100
	case q == title:
		return 95
	case strings.HasPrefix(slug, q) || strings.HasPrefix(title, q):
		return 70
	case strings.Contains(title, q) || strings.Contains(slug, q):
		return 40
	}
	return 0
}

// normalizeName 归一名字用于比较:小写、去掉空格/连字符/下划线/点。
func normalizeName(s string) string {
	r := strings.NewReplacer(" ", "", "-", "", "_", "", ".", "", "·", "", "　", "")
	return r.Replace(strings.ToLower(strings.TrimSpace(s)))
}

// ---- 文件解析(带放宽阶梯)----

// resolveCandidateFile 在某个候选项目上解析出可下载文件。
// 阶梯:严格(MC 版本 + 加载器)→ 同族加载器 → 插件按上游声明的兼容范围放宽版本。
// 每次放宽都会在 notes 里说明,让用户/模型能核对。
func resolveCandidateFile(ctx context.Context, c addonCandidate, mc, loader, cat, versionKey, prefer string) (
	fileURL, fileName string, notes []string, err error) {
	src := strings.ToLower(strings.TrimSpace(c.Source))
	switch {
	case strings.HasPrefix(src, "official:"):
		u, n, oerr := officialChannelFile(ctx, c.Slug, loader)
		return u, n, nil, oerr
	case src == "hangar":
		return resolveHangarFile(ctx, c.Slug, mc, loader, versionKey)
	default:
		return resolveModrinthFile(ctx, c.Slug, mc, loader, cat, versionKey, prefer)
	}
}

// resolveModrinthFile 解析 Modrinth 项目的文件(带放宽阶梯)。
func resolveModrinthFile(ctx context.Context, slug, mc, loader, cat, versionKey, prefer string) (
	fileURL, fileName string, notes []string, err error) {
	u, n, err := ModrinthFileFor(ctx, slug, mc, loader, versionKey, prefer)
	if err == nil {
		return u, n, nil, nil
	}
	firstErr := err
	if strings.TrimSpace(versionKey) != "" {
		return "", "", nil, firstErr // 指定了发布版本:不替用户改版本
	}
	// 放宽 1:同族加载器 —— 上游常把同一个 jar 标在 bukkit/spigot 下,按 paper 过滤会漏。
	for _, alt := range loaderFamily(loader) {
		if alt == NormalizeLoader(loader) {
			continue
		}
		if u2, n2, e2 := ModrinthFileFor(ctx, slug, mc, alt, "", prefer); e2 == nil {
			return u2, n2, []string{fmt.Sprintf(
				"上游没有把 %s 的文件标在 %s 加载器下,已按同族加载器 %s 选择(同样的 jar)", mc, loader, alt)}, nil
		}
	}
	// 放宽 2:插件类上游常常只声明少数几个 game_versions,严格按目标版本过滤会得到空列表;
	// 改用「声明范围覆盖目标版本」判定,并在 notes 里写清选了什么。
	if cat != "mod" {
		if u3, n3, note, e3 := modrinthRelaxedVersionFile(ctx, slug, mc, loader, prefer); e3 == nil {
			return u3, n3, []string{note}, nil
		}
	}
	return "", "", nil, firstErr
}

// modrinthRelaxedVersionFile 在「不带 MC 版本过滤」的版本列表里挑一版并给出说明。
func modrinthRelaxedVersionFile(ctx context.Context, slug, mc, loader, prefer string) (
	fileURL, fileName, note string, err error) {
	vs, _, err := ModrinthVersions(ctx, slug, "", loader, prefer)
	if err != nil {
		return "", "", "", err
	}
	if len(vs) == 0 {
		return "", "", "", noFileError(mc, NormalizeLoader(loader))
	}
	pick, why, ok := pickRelaxedVersion(mc, vs)
	if !ok || pick.FileURL == "" {
		return "", "", "", noFileError(mc, NormalizeLoader(loader))
	}
	sortAddonVersionsDesc(vs)
	return pick.FileURL, pick.FileName, fmt.Sprintf(
		"上游没有声明 %s 的发布版本,%s,已选择 %s(文件名 %s);装好后请留意服务器控制台是否有版本告警",
		mc, why, pick.Name, pick.FileName), nil
}

// pickRelaxedVersion 在放宽 MC 版本过滤后挑一版:
//  1. 最新的 release,且它声明的游戏版本范围覆盖目标版本(上游"支持区间"语义);
//  2. 否则最新的 release,且它声明的最高版本不高于目标版本(就近取旧版);
//  3. 再不行就最新的 release(由调用方在返回里说清楚)。
func pickRelaxedVersion(mc string, vs []AddonVersion) (AddonVersion, string, bool) {
	sorted := append([]AddonVersion(nil), vs...)
	sortAddonVersionsDesc(sorted)
	pick := func(want func(AddonVersion) bool) (AddonVersion, bool) {
		for i := range sorted {
			if sorted[i].FileURL == "" {
				continue
			}
			if want(sorted[i]) {
				return sorted[i], true
			}
		}
		return AddonVersion{}, false
	}
	release := func(v AddonVersion) bool { return v.Channel == "" || strings.EqualFold(v.Channel, "release") }
	if v, ok := coveringBest(mc, sorted); ok {
		return v, "已按上游声明的兼容区间匹配(取最贴近该游戏版本的发布)", true
	}
	if v, ok := pick(func(v AddonVersion) bool {
		return release(v) && declaredMaxLE(mc, v.GameVersions)
	}); ok {
		return v, "已选该目标版本之前的最新一版", true
	}
	if v, ok := pick(func(v AddonVersion) bool { return release(v) }); ok {
		return v, "上游没有任何版本声明支持该游戏版本,已按最新一版尝试", true
	}
	if v, ok := pick(func(AddonVersion) bool { return true }); ok {
		return v, "上游没有任何版本声明支持该游戏版本,已按最新一版尝试", true
	}
	return AddonVersion{}, "", false
}

// resolveHangarFile 解析 Hangar 项目的文件(带放宽阶梯)。
func resolveHangarFile(ctx context.Context, slug, mc, loader, versionKey string) (
	fileURL, fileName string, notes []string, err error) {
	u, n, err := HangarFileFor(ctx, slug, mc, loader, versionKey)
	if err == nil {
		return u, n, nil, nil
	}
	firstErr := err
	if strings.TrimSpace(versionKey) != "" {
		return "", "", nil, firstErr
	}
	if u2, n2, e2 := HangarFileFor(ctx, slug, "", loader, ""); e2 == nil {
		return u2, n2, []string{fmt.Sprintf(
			"Hangar 上该项目没有声明 %s,已按平台(%s)最新一版选择,请核对兼容性",
			mc, hangarPlatform(loader))}, nil
	}
	return "", "", nil, firstErr
}

// ---- 官方 CI(Jenkins)----

type ciArtifact struct {
	FileName     string `json:"fileName"`
	RelativePath string `json:"relativePath"`
}

func officialChannelFile(ctx context.Context, slug, loader string) (string, string, error) {
	var ch *officialChannel
	for i := range officialChannels {
		if officialChannels[i].Slug == slug {
			ch = &officialChannels[i]
			break
		}
	}
	if ch == nil {
		return "", "", fmt.Errorf("未知的官方渠道:%s", slug)
	}
	api := fmt.Sprintf("%s/job/%s/lastSuccessfulBuild/api/json?tree=artifacts[fileName,relativePath]",
		ciBase, url.PathEscape(ch.Job))
	var v struct {
		Artifacts []ciArtifact `json:"artifacts"`
	}
	if err := getJSON(ctx, api, nil, &v); err != nil {
		return "", "", fmt.Errorf("官方渠道 %s 不可用:%s;可到 %s 手动下载后,用 url + file_name 安装",
			slug, upstreamReason(ciBase, err), ciBase+"/job/"+ch.Job+"/")
	}
	suffix := ciPlatformSuffix(loader)
	for _, a := range v.Artifacts {
		if strings.HasSuffix(strings.ToLower(a.FileName), suffix) {
			return ciBase + "/job/" + url.PathEscape(ch.Job) + "/lastSuccessfulBuild/artifact/" + escapePath(a.RelativePath),
				a.FileName, nil
		}
	}
	return "", "", fmt.Errorf("官方渠道里没有适配 %s 的文件(可用:%s)", loader, ciArtifactNames(v.Artifacts))
}

// ciPlatformSuffix 按加载器给出官方 CI 里对应的文件后缀;
// Bukkit 包同时适用于 Paper/Spigot/Purpur/Folia。
func ciPlatformSuffix(loader string) string {
	switch NormalizeLoader(loader) {
	case "velocity":
		return "-velocity.jar"
	case "waterfall", "bungeecord":
		return "-bungeecord.jar"
	case "fabric":
		return "-fabric.jar"
	case "forge":
		return "-forge.jar"
	case "neoforge":
		return "-neoforge.jar"
	default:
		return "-bukkit.jar"
	}
}

func ciArtifactNames(list []ciArtifact) string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.FileName)
	}
	if len(out) == 0 {
		return "(空)"
	}
	return strings.Join(out, "、")
}

// escapePath 逐段转义相对路径(不能把 / 也转义掉)。
func escapePath(rel string) string {
	parts := strings.Split(rel, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// ---- 加载器同族 / 版本比较 ----

// loaderFamily 返回「可以和 loader 互换」的加载器(同族插件包通用)。
func loaderFamily(loader string) []string {
	switch NormalizeLoader(loader) {
	case "paper", "purpur", "folia", "spigot", "bukkit", "leaves", "pufferfish", "canvas":
		return []string{"paper", "purpur", "folia", "bukkit", "spigot"}
	case "velocity":
		return []string{"velocity", "waterfall", "bungeecord"}
	case "waterfall", "bungeecord":
		return []string{"waterfall", "bungeecord", "velocity"}
	case "fabric":
		return []string{"fabric", "quilt"}
	case "quilt":
		return []string{"quilt", "fabric"}
	case "neoforge":
		return []string{"neoforge", "forge"}
	case "forge":
		return []string{"forge", "neoforge"}
	}
	return []string{NormalizeLoader(loader)}
}

type mcVersion struct{ parts []int }

func parseMCVersion(s string) (mcVersion, bool) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "v"))
	if s == "" {
		return mcVersion{}, false
	}
	fields := strings.Split(s, ".")
	parts := make([]int, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil {
			return mcVersion{}, false
		}
		parts = append(parts, n)
	}
	return mcVersion{parts: parts}, len(parts) > 0
}

func compareMC(a, b mcVersion) int {
	n := len(a.parts)
	if len(b.parts) > n {
		n = len(b.parts)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(a.parts) {
			av = a.parts[i]
		}
		if i < len(b.parts) {
			bv = b.parts[i]
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}

// versionCovers 判断目标 MC 版本是否落在「上游声明的版本集合」区间内
// (集合的最小值 ≤ 目标 ≤ 最大值);Bukkit 系插件的 game_versions 往往只列少数几个"测试过"的版本。
func versionCovers(target string, declared []string) bool {
	t, ok := parseMCVersion(target)
	if !ok {
		return false
	}
	lo, hi, have := mcVersion{}, mcVersion{}, false
	for _, d := range declared {
		v, ok := parseMCVersion(d)
		if !ok {
			continue
		}
		if !have {
			lo, hi, have = v, v, true
			continue
		}
		if compareMC(v, lo) < 0 {
			lo = v
		}
		if compareMC(v, hi) > 0 {
			hi = v
		}
	}
	if !have {
		return false
	}
	return compareMC(lo, t) <= 0 && compareMC(t, hi) <= 0
}

// coveringBest 在「声明区间覆盖目标版本」的 release 里挑最贴近的一版:
// 取"声明的最高版本"最小的那个(同高版本时取更新的那一版)。
// 上游的 game_versions 是"测试过的版本"清单,最新一版常常只声明支持比目标更高的 MC,
// 所以调用方始终附带一句「装好后请留意服务器控制台是否有版本告警」。
func coveringBest(mc string, sorted []AddonVersion) (AddonVersion, bool) {
	var best AddonVersion
	var bestMax mcVersion
	found := false
	for _, v := range sorted {
		if v.FileURL == "" || !(v.Channel == "" || strings.EqualFold(v.Channel, "release")) {
			continue
		}
		if !versionCovers(mc, v.GameVersions) {
			continue
		}
		hi, ok := declaredMax(v.GameVersions)
		if !ok {
			continue
		}
		if !found || compareMC(hi, bestMax) < 0 {
			best, bestMax, found = v, hi, true
		}
	}
	return best, found
}

func declaredMax(declared []string) (mcVersion, bool) {
	hi, have := mcVersion{}, false
	for _, d := range declared {
		v, ok := parseMCVersion(d)
		if !ok {
			continue
		}
		if !have || compareMC(v, hi) > 0 {
			hi, have = v, true
		}
	}
	return hi, have
}

func declaredMaxLE(target string, declared []string) bool {
	t, ok := parseMCVersion(target)
	if !ok {
		return false
	}
	hi, have := declaredMax(declared)
	return have && compareMC(hi, t) <= 0
}

// ---- 直链安装(url + file_name)----
//
// 直链是用户/模型给的任意地址:只允许 http(s) 与单个文件名(拒绝路径穿越),
// 并有硬性大小上限;失败必须说清是协议/状态码/超限哪一类。

// MaxAddonBytes 是单个附加包的大小上限(256MB:足够放绝大多数整合包里的单文件)。
const MaxAddonBytes = 256 << 20

// downloadClient 用于下载文件本体(插件/模组/附加包)。
// 不能复用 client 的 15s 整体超时(那是给 JSON 接口的);这里只给连接与响应头设上限,
// 传输阶段交给 ctx 取消。
var downloadClient = &http.Client{
	Timeout: 30 * time.Minute,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ForceAttemptHTTP2:     true,
	},
}

// allowedAddonExt 是允许落盘的文件类型(插件/模组 jar、整合包 zip、基岩附加包)。
var allowedAddonExt = []string{".jar", ".zip", ".mcpack", ".mcaddon"}

// SafeAddonFileName 校验落盘文件名:必须是单个文件名,且是受支持的扩展名。
func SafeAddonFileName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", fmt.Errorf("缺少 file_name:请给出要保存的文件名(例如 \"LuckPerms-Bukkit-5.5.71.jar\")")
	}
	if strings.ContainsAny(n, `/\`) {
		return "", fmt.Errorf("file_name 只能是文件名本身,不能包含路径分隔符:%q", name)
	}
	if n == "." || n == ".." || strings.HasPrefix(n, ".") || strings.Contains(n, "\x00") {
		return "", fmt.Errorf("file_name 非法:%q", name)
	}
	lower := strings.ToLower(n)
	for _, ext := range allowedAddonExt {
		if strings.HasSuffix(lower, ext) {
			return n, nil
		}
	}
	return "", fmt.Errorf("不支持的附加包类型:%q(只支持 %s)", name, strings.Join(allowedAddonExt, " / "))
}

// InstallAddonFromURL 按直链把附加包装进服务器目录。
func InstallAddonFromURL(ctx context.Context, serverDir, dirName, fileURL, fileName string,
	maxBytes int64, progress InstallProgress) (string, error) {
	raw := strings.TrimSpace(fileURL)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("下载地址必须是以 http:// 或 https:// 开头的完整地址,收到 %q。"+
			"请核对直链(常见错误:漏了协议头、把网页地址当成文件地址)", fileURL)
	}
	fname, err := SafeAddonFileName(fileName)
	if err != nil {
		return "", err
	}
	if maxBytes <= 0 {
		maxBytes = MaxAddonBytes
	}
	if strings.TrimSpace(dirName) == "" {
		dirName = "mods"
	}
	dir := filepath.Join(serverDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, fname)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (server launcher)")
	resp, err := downloadClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载失败:%s", upstreamReason(u.Host, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载失败:%s;请确认这个地址能直接下载到文件", upstreamReason(u.Host, &statusError{Code: resp.StatusCode}))
	}
	if resp.ContentLength > maxBytes {
		return "", fmt.Errorf("文件过大(%.1f MB),超过 %d MB 上限:请核对地址是否指向了一个大包",
			float64(resp.ContentLength)/(1<<20), maxBytes/(1<<20))
	}
	out, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	written, err := copyNProgress(ctx, out, resp, resp.ContentLength, progress)
	cerr := out.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && written > maxBytes {
		err = fmt.Errorf("文件过大(%.1f MB),超过 %d MB 上限", float64(written)/(1<<20), maxBytes/(1<<20))
	}
	if err != nil {
		_ = os.Remove(dest) // 半成品文件绝不能留在 plugins/ 里
		return "", fmt.Errorf("下载 %s 失败:%w", fname, err)
	}
	return dest, nil
}

// ---- 失败文案 ----

func sourceLabel(src string) string {
	switch {
	case strings.HasPrefix(src, "official:"):
		return "官方发布渠道"
	case src == "hangar":
		return "Hangar"
	case src == "modrinth":
		return "Modrinth"
	}
	return src
}

// resolveFailedError 组装「选不到项目/文件」的可读错误:
// 试过什么 + 有哪些候选 + 下一步调哪个工具(模型能直接照做)。
func resolveFailedError(ref, mc, loader, cat string, cands []addonCandidate, tried []string) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, "没能在上游找到「%s」在 %s 版本、%s 加载器下可用的文件。", ref, orUnknown(mc), orUnknown(loader))
	if len(cands) > 0 {
		names := make([]string, 0, len(cands))
		for _, c := range cands {
			label := c.Slug
			if c.Title != "" && !strings.EqualFold(c.Title, c.Slug) {
				label = c.Title + "(" + c.Slug + ")"
			}
			names = append(names, label+" ["+sourceLabel(c.Source)+"]")
		}
		sb.WriteString(" 找到的候选:" + strings.Join(names, "、") + "。")
	}
	if len(tried) > 0 {
		sb.WriteString(" 各候选失败原因:" + strings.Join(tried, ";") + "。")
	}
	kind := "插件/模组"
	if cat == "plugin" {
		kind = "插件"
	} else if cat == "mod" {
		kind = "模组"
	}
	fmt.Fprintf(&sb, " 下一步:1) 先调 ccgsl.search_addons(query=\"%s\", mc_version=\"%s\", loader=\"%s\") 确认%s的准确 id/slug,",
		ref, orUnknown(mc), orUnknown(loader), kind)
	sb.WriteString("再调 ccgsl.install_addon(source=\"modrinth\" 或 \"hangar\", id=\"<上面的 slug>\", server_name=\"<服务器名>\");")
	sb.WriteString("2) 或者调用 ccgsl.recommend_addons(server_name=\"<服务器名>\") 取知识库里的 slug;")
	sb.WriteString("3) 上游没有的项目(如只在官方 CI 发布的)请用 url + file_name 直接给下载地址。")
	return fmt.Errorf("%s", sb.String())
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "未知"
	}
	return s
}

// SortAddonsByRelevance 把搜索结果按"与关键词的匹配度"排序(精确同名 → 前缀 → 包含),
// 同分时下载量高者优先;就地排序,不改变元素内容。
func SortAddonsByRelevance(query string, list []Addon) {
	sort.SliceStable(list, func(i, j int) bool {
		si, sj := addonNameScore(query, list[i]), addonNameScore(query, list[j])
		if si != sj {
			return si > sj
		}
		return list[i].Downloads > list[j].Downloads
	})
}

// downloadStallTimeout 是"下载停滞"的判定阈值:连续这么久收不到任何字节就中止。
// 做成变量便于单测把它调小(否则要跑满 60s)。
var downloadStallTimeout = 60 * time.Second

// errDownloadStalled 是"上游过慢/卡死"的可读错误(不是裸的 context deadline)。
var errDownloadStalled = errors.New("下载停滞:60 秒内没有收到任何数据(上游过慢或被限速),请稍后重试或换一个下载源")
