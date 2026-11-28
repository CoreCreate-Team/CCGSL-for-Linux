package api

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

// downloadSource 解析下载源:显式 query 优先,否则取配置(Download.downloadSource)。
func (h *Handler) downloadSource(r *http.Request) string {
	if s := strings.TrimSpace(r.URL.Query().Get("source")); s != "" {
		return s
	}
	return h.cfg.Str("Download", "downloadSource", "CoreYun")
}

func (h *Handler) listCores(w http.ResponseWriter, r *http.Request) {
	src := h.downloadSource(r)
	res, err := source.ListCores(r.Context(), src)
	if err != nil {
		writeErr(w, 502, "获取核心列表失败: "+err.Error())
		return
	}
	// cores/count/source 是前端既有契约(前端只读 cores,见 DownloadPage.vue:618);
	// served_source/cached/stale 是附加字段,供日志/排查看清这次是否走的缓存。
	// served_source 恒等于归一化后的请求源:后端**不再**用另一个源的列表顶替请求源,
	// 否则界面会在「A 源被选中」的状态下渲染 B 源的核心列表,而 /api/versions、/api/builds
	// 仍按 A 源查 —— 两个源的名字集不同,用户点任何卡片都会失败。请求源失败时这里返回
	// 502,由前端的既有回退逻辑做**可见**的切换(DownloadPage.vue:624-646)。
	writeJSON(w, map[string]any{
		"count": len(res.Cores), "cores": res.Cores, "source": src,
		"served_source": res.Source, "cached": res.Cached, "stale": res.Stale,
	})
}

func (h *Handler) listVersions(w http.ResponseWriter, r *http.Request) {
	typ := r.PathValue("type")
	src := h.downloadSource(r)
	var vs []string
	var err error
	if strings.EqualFold(src, "fastmirror") {
		vs, err = source.FastMirrorVersions(r.Context(), typ)
	} else {
		vs, err = source.CoreYunVersions(r.Context(), typ)
	}
	if err != nil {
		writeErr(w, 502, "获取版本列表失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"type": typ, "versions": vs, "source": src})
}

func (h *Handler) listBuilds(w http.ResponseWriter, r *http.Request) {
	typ, ver := r.PathValue("type"), r.PathValue("ver")
	src := h.downloadSource(r)
	var bs []source.Build
	var err error
	if strings.EqualFold(src, "fastmirror") {
		bs, err = source.FastMirrorBuilds(r.Context(), typ, ver)
	} else {
		bs, err = source.CoreYunBuilds(r.Context(), typ, ver)
	}
	if err != nil {
		writeErr(w, 502, "获取构建列表失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"type": typ, "mc_version": ver, "builds": bs, "source": src})
}

// coreTypeHints 是核心类型的判定顺序(对齐 Windows detectCoreType):
// 先认 Bukkit 系核心(Purpur/Folia/Paper/Spigot),再认模组加载器。
// 关键词与加载器名的对应关系来自 mods(唯一来源),这里只表达优先级。
var coreTypeHints = []mods.LoaderHint{
	{Keywords: []string{mods.LoaderASPaper}, Loader: mods.LoaderASPaper},
	{Keywords: []string{mods.LoaderLeaf}, Loader: mods.LoaderLeaf},
	{Keywords: []string{mods.LoaderPurpur}, Loader: mods.LoaderPurpur},
	{Keywords: []string{mods.LoaderFolia}, Loader: mods.LoaderFolia},
	{Keywords: []string{mods.LoaderPaper}, Loader: mods.LoaderPaper},
	{Keywords: []string{mods.LoaderSpigot}, Loader: mods.LoaderSpigot},
	{Keywords: []string{mods.LoaderNeoForge}, Loader: mods.LoaderNeoForge},
	{Keywords: []string{mods.LoaderForge}, Loader: mods.LoaderForge},
	{Keywords: []string{mods.LoaderQuilt}, Loader: mods.LoaderQuilt},
	{Keywords: []string{mods.LoaderFabric}, Loader: mods.LoaderFabric},
	{Keywords: []string{mods.LoaderVelocity}, Loader: mods.LoaderVelocity},
	{Keywords: []string{mods.LoaderWaterfall}, Loader: mods.LoaderWaterfall},
	{Keywords: []string{mods.LoaderBungeeCord}, Loader: mods.LoaderBungeeCord},
	{Keywords: []string{mods.LoaderMohist}, Loader: mods.LoaderMohist},
	{Keywords: []string{mods.LoaderArclight}, Loader: mods.LoaderArclight},
	{Keywords: []string{mods.LoaderLeaves}, Loader: mods.LoaderLeaves},
	{Keywords: []string{mods.LoaderPufferfish}, Loader: mods.LoaderPufferfish},
}

// detectCoreType 从下载地址/文件名推断核心类型(对齐 Windows detectCoreType)。
// 认不出来时按 paper 处理(与修复前一致)。
func detectCoreType(url, file string) string {
	return mods.FirstLoaderHint(strings.ToLower(url+" "+file), coreTypeHints, mods.LoaderPaper)
}

// downloadedCores 已下载的核心:扫描下载目录里的服务端核心文件(「已下载的核心」区域)。
func (h *Handler) downloadedCores(w http.ResponseWriter, r *http.Request) {
	dir := h.cfg.Path("Downloads")
	entries, err := os.ReadDir(dir)
	if err != nil {
		writeJSON(w, map[string]any{"items": []any{}, "dir": dir})
		return
	}
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".jar") && !strings.HasSuffix(lower, ".zip") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		coreName, mcVer, build := parseCoreFileName(name)
		items = append(items, map[string]any{
			"file": name, "path": filepath.Join(dir, name), "size": info.Size(),
			"core_name": coreName, "mc_version": mcVer, "build": build,
			"mtime": info.ModTime().Unix(),
		})
	}
	// 新的在前
	sort.Slice(items, func(i, j int) bool {
		return items[i]["mtime"].(int64) > items[j]["mtime"].(int64)
	})
	writeJSON(w, map[string]any{"items": items, "dir": dir})
}

// coreMCVersionRe 匹配核心文件名里的游戏版本(1.21.1 / 1.21 / 26.2 / 1.26.45.1)。
// 允许第四段:基岩版 BDS 的版本号是四段(bedrock-server-1.26.45.1.zip),
// 只匹配三段会把它显示成「游戏版本 1.26.45 · 构建版本 1」。
var coreMCVersionRe = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?(?:\.\d+)?`)

// coreNumberRe 取「尾部数字段」:构建号。
var coreNumberRe = regexp.MustCompile(`\d+`)

// corePreReleaseRe 匹配构建号之前的预发布段:rc / pre / beta(可带编号,
// 如 rc1 / pre-2 / -rc-2-),连同分隔符与它自己的编号一起剥掉。
var corePreReleaseRe = regexp.MustCompile(`(?i)^[-_]?(rc|pre|beta)[-_]?\d*[-_]?`)

// coreSnapshotRe 只剥 snapshot 这个词本身,不吃后面的数字 ——
// velocity-3.4.0-SNAPSHOT-450.jar 里的 450 是构建号,不是快照编号。
var coreSnapshotRe = regexp.MustCompile(`(?i)^[-_]?snapshot[-_]?`)

// coreDottedBuildRe 整段都是「数字+点」时,整段就是构建号/版本号
// (arclight-forge-1.20.1-1.0.1.jar 的构建号是 1.0.1,不是最后一个 1)。
var coreDottedBuildRe = regexp.MustCompile(`^[-_ ]*[\d][\d.]*$`)

// coreRevisionRe 匹配 Spigot/BuildTools 的修订号 R0.1(-SNAPSHOT 是修饰词,不是版本)。
var coreRevisionRe = regexp.MustCompile(`(?i)^[-_ ]*(r\d+(?:\.\d+)?)(?:[-_ ]*snapshot)?$`)

// fabricServerRe 匹配 Fabric 官方服务端包名:
// fabric-server-mc.1.21.1-loader.0.16.5-launcher.1.0.1.jar
// (这里真正的「构建」是 loader 版本,而不是 launcher 的尾号)。
var fabricServerRe = regexp.MustCompile(`(?i)fabric-server-mc[._]([0-9.]+)[-_]loader[._]([0-9.]+)`)

// parseCoreFileName 从核心文件名推断核心名 / 游戏版本 / 构建号,
// 例如 paper-1.21.1-133.jar → (paper, 1.21.1, 133)。
//
// 先剥掉 -rc/-pre/-beta/-snapshot 段(含它们自己的编号),再取构建号 ——
// 直接用 `^\d+` 匹配剩余部分的话,paper-26.2-rc-2-2.jar 这种名字取不到构建号。
func parseCoreFileName(name string) (core, mcVersion, build string) {
	base := strings.TrimSuffix(strings.TrimSuffix(name, ".jar"), ".zip")
	// Fabric 服务端包:mc 与 loader 都在名字里,单独处理。
	if m := fabricServerRe.FindStringSubmatch(base); m != nil {
		return mods.LoaderFabric, m[1], m[2]
	}
	// 核心名 = 第一个分隔符(- _ .)之前的部分。
	// vanilla 的官方包名是 minecraft_server.1.21.1.jar,统一显示成 vanilla。
	head := base
	for _, sep := range []string{"-", "_", "."} {
		if i := strings.Index(base, sep); i > 0 && i < len(head) {
			head = base[:i]
		}
	}
	if strings.HasPrefix(strings.ToLower(base), "minecraft_server") {
		core = mods.LoaderVanilla
	} else {
		core = head
	}
	m := coreMCVersionRe.FindString(base)
	if m == "" {
		return core, "", ""
	}
	mcVersion = m
	rest := base[strings.Index(base, m)+len(m):]
	// 剥掉前导分隔符与预发布段(可能连续多段,如 26.2-rc-2-pre1-7)。
	// 注意 pre/beta/rc 后面跟的数字是「预发布编号」,不是构建号:
	// paper-26.2-rc-2-2.jar 里第一个 2 是 rc 编号,构建号是最后一个 2。
	for {
		trimmed := strings.TrimLeft(rest, "-_ ")
		if loc := corePreReleaseRe.FindStringIndex(trimmed); loc != nil && loc[0] == 0 {
			rest = trimmed[loc[1]:]
			continue
		}
		if loc := coreSnapshotRe.FindStringIndex(trimmed); loc != nil && loc[0] == 0 {
			rest = trimmed[loc[1]:]
			continue
		}
		rest = trimmed
		break
	}
	switch {
	case coreRevisionRe.MatchString(rest):
		// spigot-1.21.1-R0.1-SNAPSHOT.jar → 构建 R0.1
		build = coreRevisionRe.FindStringSubmatch(rest)[1]
	case coreDottedBuildRe.MatchString(rest):
		build = strings.Trim(rest, "-_ ")
	default:
		if nums := coreNumberRe.FindAllString(rest, -1); len(nums) > 0 {
			build = nums[len(nums)-1]
		}
	}
	return core, mcVersion, build
}
