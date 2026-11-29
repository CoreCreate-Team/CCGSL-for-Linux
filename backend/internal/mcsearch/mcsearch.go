// Package mcsearch 实现 mc-search 技能背后的聚合内容搜索:
// MC 百科(模组/物品/整合包)、Modrinth(模组/整合包/光影/材质)、
// Minecraft Wiki(原版/实体/生物群系/维度,中英双语),以及 CurseForge 项目查询。
// 与 Windows 版 CCGSLMcSearch.cpp / curseforgeLookup 行为对齐。
package mcsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36 CCGSL/1.0"
	maxResults   = 40
	descMaxRunes = 220
)

var client = &http.Client{Timeout: 20 * time.Second}

type Result struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Source      string `json:"source"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Slug        string `json:"slug,omitempty"`
	Author      string `json:"author,omitempty"`
	IconURL     string `json:"icon_url,omitempty"`
	Downloads   int64  `json:"downloads,omitempty"`
}

func getText(ctx context.Context, rawURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(b), "?")
}

var (
	tagRe = regexp.MustCompile(`<[^>]*>`)
	wsRe  = regexp.MustCompile(`\s+`)
)

var entities = strings.NewReplacer(
	"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`,
	"&#39;", "'", "&apos;", "'", "&nbsp;", " ",
)

func cleanHTMLText(s string) string {
	s = entities.Replace(s)
	s = tagRe.ReplaceAllString(s, "")
	s = wsRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func isCJK(s string) bool {
	for _, r := range s {
		if r >= 0x2E80 {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---- MC 百科 ----

var (
	mcmodModRe     = regexp.MustCompile(`href="(https://www\.mcmod\.cn/class/\d+\.html)"[^>]*>([^<]+)</a>`)
	mcmodItemRe    = regexp.MustCompile(`href="(https://www\.mcmod\.cn/item/\d+\.html)">([^<]+)</a>`)
	mcmodModpackRe = regexp.MustCompile(`href="(https://www\.mcmod\.cn/modpack/\d+\.html)">([^<]+)</a>`)
	mcmodTotalRe   = regexp.MustCompile(`找到(?:约)?\s*([0-9]+)\s*条结果`)
	emRe           = regexp.MustCompile(`<em[^>]*>|</em>`)
	bodyRe         = regexp.MustCompile(`(?s)<div class="body">(.*?)</div>`)
)

const MCModPageSize = 30

// SearchMCModMods returns one page of MCMod's own encyclopedia entries.
func SearchMCModMods(ctx context.Context, query string, page int) ([]Result, int, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, 0, nil
	}
	params := url.Values{"key": {query}, "filter": {"0"}, "page": {strconv.Itoa(page)}}
	raw := getText(ctx, "https://search.mcmod.cn/s?"+params.Encode())
	return mcmodModPage(raw)
}

func mcmodModPage(raw string) ([]Result, int, error) {
	if strings.Contains(raw, "搜索太频繁") {
		return nil, 0, fmt.Errorf("MC 百科搜索太频繁,请稍后重试")
	}
	if !strings.Contains(raw, "MC百科搜索") {
		return nil, 0, fmt.Errorf("MC 百科搜索暂不可用,请稍后重试")
	}
	results := mcmodSearchResults(raw, "mod", mcmodModRe, MCModPageSize)
	total := len(results)
	if m := mcmodTotalRe.FindStringSubmatch(raw); m != nil {
		if count, err := strconv.Atoi(m[1]); err == nil {
			total = max(count, len(results))
		}
	}
	return results, total, nil
}

func mcmodSearch(ctx context.Context, kw, ct string, max int) []Result {
	var filter string
	var pairRe *regexp.Regexp
	switch ct {
	case "mod":
		filter, pairRe = "0", mcmodModRe
	case "item":
		filter, pairRe = "3", mcmodItemRe
	default:
		filter, pairRe = "2", mcmodModpackRe
	}
	raw := getText(ctx, "https://search.mcmod.cn/s?key="+url.QueryEscape(kw)+"&filter="+filter)
	return mcmodSearchResults(raw, ct, pairRe, max)
}

func mcmodSearchResults(raw, ct string, pairRe *regexp.Regexp, max int) []Result {
	begin := strings.Index(raw, `class="search-result-list"`)
	if begin < 0 {
		return nil
	}
	section := raw[begin:]
	if p := strings.Index(section, `class="pagination`); p >= 0 {
		section = section[:p]
	}
	clean := emRe.ReplaceAllString(section, "")

	out := []Result{}
	seen := map[string]bool{}
	for _, item := range strings.Split(clean, `class="result-item"`)[1:] {
		if len(out) >= max {
			break
		}
		for _, m := range pairRe.FindAllStringSubmatch(item, -1) {
			link, name := m[1], cleanHTMLText(m[2])
			if name == "" || strings.HasPrefix(name, "www.") || seen[link] {
				continue
			}
			seen[link] = true
			desc := ""
			if bm := bodyRe.FindStringSubmatch(item); bm != nil {
				desc = truncate(cleanHTMLText(bm[1]), descMaxRunes)
			}
			out = append(out, Result{Name: name, URL: link, Source: "mcmod", Type: ct, Description: desc})
			break
		}
	}
	return out
}

// ---- Modrinth ----

func modrinthSearch(ctx context.Context, q, ct string, max int) []Result {
	facet := ""
	switch ct {
	case "mod":
		facet = `&facets=%5B%5B%22project_type%3Amod%22%5D%5D`
	case "modpack":
		facet = `&facets=%5B%5B%22project_type%3Amodpack%22%5D%5D`
	case "resourcepack":
		facet = `&facets=%5B%5B%22project_type%3Aresourcepack%22%5D%5D`
	case "shader":
		facet = `&facets=%5B%5B%22project_type%3Ashader%22%5D%5D`
	}
	body := getText(ctx, "https://api.modrinth.com/v2/search?query="+url.QueryEscape(q)+
		"&limit="+strconv.Itoa(max)+facet)
	if body == "" {
		return nil
	}
	var doc struct {
		Hits []struct {
			Title       string `json:"title"`
			Slug        string `json:"slug"`
			ProjectType string `json:"project_type"`
			Description string `json:"description"`
			Downloads   int64  `json:"downloads"`
			Author      string `json:"author"`
			IconURL     string `json:"icon_url"`
		} `json:"hits"`
	}
	if json.Unmarshal([]byte(body), &doc) != nil {
		return nil
	}
	out := make([]Result, 0, len(doc.Hits))
	for _, h := range doc.Hits {
		name := h.Title
		if name == "" {
			name = h.Slug
		}
		out = append(out, Result{
			Name: name, Slug: h.Slug, Source: "modrinth", Type: h.ProjectType,
			URL:         "https://modrinth.com/" + h.ProjectType + "/" + h.Slug,
			Description: truncate(h.Description, descMaxRunes),
			Downloads:   h.Downloads, Author: h.Author, IconURL: h.IconURL,
		})
	}
	return out
}

// ---- Minecraft Wiki ----

func wikiSearch(ctx context.Context, q, lang string, max int) []Result {
	base := "https://minecraft.wiki"
	if lang == "zh" {
		base = "https://zh.minecraft.wiki"
	}
	raw := getText(ctx, base+"/api.php?action=query&generator=search&gsrsearch="+
		url.QueryEscape(q)+"&gsrlimit="+strconv.Itoa(max)+
		"&prop=extracts&exintro=1&explaintext=1&redirects=1&format=json")
	if raw == "" {
		return nil
	}
	var doc struct {
		Query struct {
			Pages map[string]struct {
				Index   int    `json:"index"`
				Title   string `json:"title"`
				Extract string `json:"extract"`
			} `json:"pages"`
		} `json:"query"`
	}
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return nil
	}
	type page struct {
		Index   int
		Title   string
		Extract string
	}
	list := make([]page, 0, len(doc.Query.Pages))
	for _, p := range doc.Query.Pages {
		if p.Title != "" {
			list = append(list, page{p.Index, p.Title, p.Extract})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Index < list[j].Index })
	label := "minecraft.wiki en"
	if lang == "zh" {
		label = "minecraft.wiki zh"
	}
	out := []Result{}
	for _, p := range list {
		out = append(out, Result{
			Name: p.Title, URL: base + "/w/" + url.PathEscape(strings.ReplaceAll(p.Title, " ", "_")),
			Source: label, Type: "wiki", Description: truncate(cleanHTMLText(p.Extract), descMaxRunes),
		})
		if len(out) >= max {
			break
		}
	}
	return out
}

// ---- 聚合 ----

func dedupeFuse(results []Result) []Result {
	byName := map[string]int{}
	out := make([]Result, 0, len(results))
	for _, r := range results {
		key := strings.ToLower(r.Name)
		idx, ok := byName[key]
		if !ok {
			byName[key] = len(out)
			out = append(out, r)
			continue
		}
		base := &out[idx]
		if !strings.Contains(base.Source, r.Source) && !strings.Contains(r.Source, base.Source) {
			base.Source = base.Source + "|" + r.Source
		}
		if base.Downloads == 0 {
			base.Downloads = r.Downloads
		}
		if base.Description == "" {
			base.Description = r.Description
		}
		if base.Slug == "" {
			base.Slug = r.Slug
		}
		if base.Author == "" {
			base.Author = r.Author
		}
		if base.IconURL == "" {
			base.IconURL = r.IconURL
		}
	}
	return out
}

// Search 按内容类型路由到各平台并合并去重(与 Windows 版 mcSearch 一致)。
func Search(ctx context.Context, query, contentType string, maxPerSource int) (map[string]any, error) {
	if query == "" {
		return nil, fmt.Errorf("缺少 query")
	}
	if contentType == "" {
		contentType = "mod"
	}
	if maxPerSource <= 0 {
		maxPerSource = 5
	}
	if maxPerSource > 20 {
		maxPerSource = 20
	}
	results := []Result{}
	platformErrors := map[string]string{}

	run := func(platform, why string) {
		var part []Result
		switch platform {
		case "mcmod":
			part = mcmodSearch(ctx, query, contentType, maxPerSource)
		case "modrinth":
			part = modrinthSearch(ctx, query, contentType, maxPerSource)
		case "wiki-en":
			part = wikiSearch(ctx, query, "en", maxPerSource)
		default:
			part = wikiSearch(ctx, query, "zh", maxPerSource)
		}
		if len(part) == 0 {
			platformErrors[platform] = why
		}
		results = append(results, part...)
	}

	switch contentType {
	case "mod", "modpack":
		why := "MC百科无匹配结果"
		if contentType == "modpack" {
			why = "MC百科无匹配整合包"
		}
		run("mcmod", why)
		modrinthWhy := "Modrinth 无匹配结果"
		if isCJK(query) {
			modrinthWhy = "中文关键词 Modrinth 无结果(正常,MC百科已覆盖)"
		}
		run("modrinth", modrinthWhy)
	case "item":
		run("mcmod", "MC百科无匹配物品")
		run("modrinth", "Modrinth 无匹配结果")
		run("wiki-en", "英文 wiki 无匹配页面")
	case "shader", "resourcepack":
		run("modrinth", "Modrinth 无匹配结果")
	case "vanilla", "entity", "biome", "dimension":
		run("wiki-en", "英文 wiki 无匹配页面")
		run("wiki-zh", "中文 wiki 无匹配页面")
	default:
		return nil, fmt.Errorf("content_type 不支持: %s(可选 mod/item/modpack/shader/resourcepack/vanilla/entity/biome/dimension)", contentType)
	}

	results = dedupeFuse(results)
	if len(results) > maxResults {
		results = results[:maxResults]
	}
	return map[string]any{
		"query": query, "content_type": contentType,
		"results": results, "total": len(results),
		"platform_errors": platformErrors,
	}, nil
}

// ---- CurseForge(cfwidget 无 key 代理)----

// CFVersion 是 CurseForge 项目的一个可用文件。
type CFVersion struct {
	FileID   int64    `json:"file_id"`
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Type     string   `json:"type"`
	Versions []string `json:"versions"`
	Size     int64    `json:"size"`
	URL      string   `json:"url"`
}

// CurseforgeLookup 查询 CurseForge 项目文件(按 MC 版本与加载器过滤,release 优先)。
func CurseforgeLookup(ctx context.Context, slug, projectID, mc, loader string) (map[string]any, error) {
	if slug == "" && projectID == "" {
		return nil, fmt.Errorf("缺少 slug 或 cf_project_id(如 slug=ftb-chunks 或 cf_project_id=419699)")
	}
	rawURL := "https://api.cfwidget.com/" + url.PathEscape(projectID)
	if slug != "" {
		rawURL = "https://api.cfwidget.com/minecraft/mc-mods/" + url.PathEscape(slug)
	}
	body := getText(ctx, rawURL)
	if body == "" {
		return nil, fmt.Errorf("CurseForge 查询失败: 无响应")
	}
	var raw struct {
		Title     string `json:"title"`
		Downloads struct {
			Total int64 `json:"total"`
		} `json:"downloads"`
		Files []struct {
			ID       int64    `json:"id"`
			Name     string   `json:"name"`
			Version  string   `json:"version"`
			Type     string   `json:"type"`
			Filesize int64    `json:"filesize"`
			Versions []string `json:"versions"`
		} `json:"files"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return nil, fmt.Errorf("CurseForge 返回解析失败")
	}
	if raw.Error != "" {
		hint := ""
		if strings.Contains(raw.Error, "404") && slug != "" {
			hint = "。该 slug 在当前数据源不存在,可改用 cf_project_id 查询(项目页 URL 里 /mc-mods/ 后的数字)"
		}
		return nil, fmt.Errorf("CurseForge 查询失败: %s%s", raw.Error, hint)
	}
	if len(raw.Files) == 0 {
		return nil, fmt.Errorf("未找到 CurseForge 项目: %s%s", slug, projectID)
	}
	isLoaderWord := func(s string) bool {
		switch strings.ToLower(s) {
		case "forge", "neoforge", "fabric", "quilt":
			return true
		}
		return false
	}
	wantLoader := strings.ToLower(loader)
	versions := []CFVersion{}
	for _, f := range raw.Files {
		hasGame, hasLoader := mc == "", wantLoader == ""
		for _, v := range f.Versions {
			if v == "Client" || v == "Server" {
				continue
			}
			if mc != "" && v == mc {
				hasGame = true
			}
			if isLoaderWord(v) && (wantLoader == "" || strings.ToLower(v) == wantLoader) {
				hasLoader = true
			}
		}
		if !hasGame || !hasLoader {
			continue
		}
		versions = append(versions, CFVersion{
			FileID: f.ID, Name: f.Name, Version: f.Version, Type: f.Type,
			Versions: f.Versions, Size: f.Filesize,
			URL: "https://mediafilez.forgecdn.net/files/" + strconv.FormatInt(f.ID/1000, 10) +
				"/" + strconv.FormatInt(f.ID%1000, 10) + "/" + f.Name,
		})
		if len(versions) >= 12 {
			break
		}
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("CurseForge 项目 %s 没有适配 MC %s%s 的版本;请用 web_search 确认正确的项目 slug",
			slug, mc, func() string {
				if loader == "" {
					return ""
				}
				return " + " + loader
			}())
	}
	sort.SliceStable(versions, func(i, j int) bool {
		return versions[i].Type == "release" && versions[j].Type != "release"
	})
	return map[string]any{
		"ok": true, "slug": slug, "title": raw.Title,
		"downloads_total": raw.Downloads.Total, "versions": versions,
	}, nil
}
