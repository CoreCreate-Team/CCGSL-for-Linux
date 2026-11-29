// Package mods 实现模组/插件搜索与安装(Modrinth / Hangar)。
// 契约与 Windows 版 ModPage 对齐:按服务器版本过滤、客户端模组过滤、装进 mods/ 或 plugins/。
package mods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Addon struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Author      string `json:"author"`
	IconURL     string `json:"icon_url"`
	Downloads   int64  `json:"downloads"`
	Source      string `json:"source"` // modrinth / curseforge / hangar / mcmod
	ProjectURL  string `json:"project_url,omitempty"`
	Version     string `json:"version"`
	File        string `json:"file"`
	FileURL     string `json:"file_url"`
	FileName    string `json:"file_name"`
	// ProjectType 为上游项目类型(mod / plugin / modpack / …)。
	// 注意:类型过滤走服务端 facet,这里回传只作展示/排查用 —— 该字段与
	// facet 语义并不完全一致(project_type:plugin 会命中「可用作插件」的项目,
	// 其字段值可能仍是 mod),所以不能拿它做本地二次筛(会筛成空列表)。
	ProjectType string `json:"project_type,omitempty"`
	// ServerSide / ClientSide 为 Modrinth 的侧别标记(required/optional/unsupported)。
	ServerSide string `json:"server_side,omitempty"`
	ClientSide string `json:"client_side,omitempty"`
}

// 模组/插件上游地址。MCIM 镜像(设置页「MCIM 翻译/加速」指向的服务)的
// /modrinth/v2 前缀契约与 Modrinth 官方兼容,可互为备用。
const (
	// ModrinthAPI 是 Modrinth 官方接口。
	ModrinthAPI = "https://api.modrinth.com/v2"
	// MCIMAPI 是 MCIM 镜像里代理 Modrinth 的部分(路径结构与官方一致)。
	MCIMAPI = "https://mod.mcimirror.top/modrinth/v2"
	// CurseForgeAPI 与 HangarAPI 没有可用镜像,只做错误归类。
	CurseForgeAPI = "https://api.curseforge.com/v1"
	HangarAPI     = "https://hangar.papermc.io/api/v1"
)

// 上游地址做成变量,便于单测替换成 httptest 服务器。
var (
	modrinthBase   = ModrinthAPI
	mcimBase       = MCIMAPI
	hangarBase     = HangarAPI
	curseForgeBase = CurseForgeAPI
)

// 来源偏好:决定先请求哪个地址。空值表示「官方优先,失败回退镜像」。
const (
	PreferMirror = "mirror" // 镜像优先(勾选「MCIM 翻译/加速」)
	PreferAuto   = ""       // 官方优先,不可达时自动回退镜像
)

// errBadJSON 标记「上游可达但返回结构无法解析」,用于给出与网络故障不同的提示。
var errBadJSON = errors.New("上游返回结构无法解析")

// statusError 表示上游返回了非 200 状态码。
type statusError struct{ Code int }

func (e *statusError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// hostOf 取 URL 的主机名,用于把错误信息说清楚(「哪个接口不通」)。
func hostOf(base string) string {
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		return u.Host
	}
	return base
}

// upstreamReason 把底层错误翻译成界面可直接展示的中文原因,区分超时 / 网络不可达 /
// HTTP 状态码 / 返回结构变化四类。
func upstreamReason(base string, err error) string {
	host := hostOf(base)
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "请求已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("上游接口 %s 响应超时", host)
	}
	var se *statusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Sprintf("上游接口 %s 返回 HTTP %d(拒绝访问:可能需要 API Key 或已被限流)", host, se.Code)
		case http.StatusNotFound:
			return fmt.Sprintf("上游接口 %s 返回 HTTP 404(接口地址可能已变更)", host)
		case http.StatusTooManyRequests:
			return fmt.Sprintf("上游接口 %s 返回 HTTP 429(请求过于频繁,请稍后重试)", host)
		default:
			return fmt.Sprintf("上游接口 %s 返回 HTTP %d", host, se.Code)
		}
	}
	if errors.Is(err, errBadJSON) {
		return fmt.Sprintf("上游接口 %s 的返回结构无法解析(上游可能已改版)", host)
	}
	// 其余都是网络层错误:DNS 失败 / 连接被拒 / 连接被重置 / 被墙超时。
	return fmt.Sprintf("上游接口 %s 不可达(%s)", host, err.Error())
}

// SearchCurseForge 搜索 CurseForge(需要 API Key,与 Windows 设置页「整合包转换」同源)。
// classId 5 = Bukkit 插件,6 = 模组。
func SearchCurseForge(ctx context.Context, query, mcVersion, apiKey string, limit, offset int, plugins bool) ([]Addon, int, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, 0, fmt.Errorf("CurseForge 需要 API Key:请到「设置 → 整合包转换」填写后使用。")
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	classID := "6"
	projectType := "mod"
	if plugins {
		classID = "5"
		projectType = "plugin"
	}
	u := fmt.Sprintf("%s/mods/search?gameId=432&classId=%s&searchFilter=%s&pageSize=%d&index=%d&sortField=2&sortOrder=desc",
		curseForgeBase, classID, url.QueryEscape(query), limit, offset)
	if mcVersion != "" {
		u += "&gameVersion=" + url.QueryEscape(mcVersion)
	}
	var resp struct {
		Pagination struct {
			TotalCount int `json:"totalCount"`
		} `json:"pagination"`
		Data []struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Slug    string `json:"slug"`
			Summary string `json:"summary"`
			Links   struct {
				WebsiteURL string `json:"websiteUrl"`
			} `json:"links"`
			Authors []struct {
				Name string `json:"name"`
			} `json:"authors"`
			Logo struct {
				ThumbnailURL string `json:"thumbnailUrl"`
			} `json:"logo"`
			DownloadCount int64 `json:"downloadCount"`
			LatestFiles   []struct {
				DisplayName  string   `json:"displayName"`
				FileName     string   `json:"fileName"`
				DownloadURL  string   `json:"downloadUrl"`
				GameVersions []string `json:"gameVersions"`
			} `json:"latestFiles"`
		} `json:"data"`
	}
	if err := getJSON(ctx, u, map[string]string{"x-api-key": apiKey, "Accept": "application/json"}, &resp); err != nil {
		// 带 Key 仍被拒:多半是 Key 失效/额度用尽,必须说清楚而不是抛裸 HTTP 码。
		var se *statusError
		if errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusUnauthorized) {
			return nil, 0, fmt.Errorf("CurseForge 拒绝了请求(HTTP %d):请到「设置 → 整合包转换」检查 API Key 是否有效或额度是否用尽。", se.Code)
		}
		return nil, 0, fmt.Errorf("CurseForge 搜索失败:%s", upstreamReason(curseForgeBase, err))
	}
	out := make([]Addon, 0, len(resp.Data))
	for _, m := range resp.Data {
		a := Addon{
			ID: strconv.FormatInt(m.ID, 10), Slug: m.Slug, Title: m.Name,
			Description: m.Summary, IconURL: m.Logo.ThumbnailURL,
			Downloads: m.DownloadCount, Source: "curseforge",
			ProjectType: projectType, ProjectURL: curseForgeProjectURL(m.Links.WebsiteURL, m.Slug, plugins),
		}
		if len(m.Authors) > 0 {
			a.Author = m.Authors[0].Name
		}
		// 选第一个与目标 MC 版本匹配的文件(没有版本约束时取第一个)。
		for _, f := range m.LatestFiles {
			match := mcVersion == ""
			for _, gv := range f.GameVersions {
				if gv == mcVersion {
					match = true
					break
				}
			}
			if !match {
				continue
			}
			a.FileURL, a.FileName = f.DownloadURL, f.FileName
			break
		}
		if a.FileName == "" && len(m.LatestFiles) > 0 {
			a.FileURL, a.FileName = m.LatestFiles[0].DownloadURL, m.LatestFiles[0].FileName
		}
		out = append(out, a)
	}
	return out, resp.Pagination.TotalCount, nil
}

// GameVersions 返回某来源可用的 MC 版本列表(新的在前)。
func GameVersions(ctx context.Context, source, apiKey string) ([]string, error) {
	return GameVersionsVia(ctx, source, apiKey, PreferAuto)
}

// GameVersionsVia 同 GameVersions,prefer 控制 Modrinth 版本表走官方还是镜像。
func GameVersionsVia(ctx context.Context, source, apiKey, prefer string) ([]string, error) {
	switch source {
	case "curseforge":
		if strings.TrimSpace(apiKey) == "" {
			return nil, fmt.Errorf("CurseForge 需要 API Key:请到「设置 → 整合包转换」填写后使用。")
		}
		var resp struct {
			Data []struct {
				VersionString     string `json:"versionString"`
				GameVersionTypeID int    `json:"gameVersionTypeId"`
			} `json:"data"`
		}
		if err := getJSON(ctx, curseForgeBase+"/minecraft/version",
			map[string]string{"x-api-key": apiKey, "Accept": "application/json"}, &resp); err != nil {
			return nil, fmt.Errorf("读取 CurseForge 版本列表失败:%s", upstreamReason(curseForgeBase, err))
		}
		out := []string{}
		re := regexp.MustCompile(`^\d+\.\d+(\.\d+)?$`)
		for _, v := range resp.Data {
			if re.MatchString(v.VersionString) {
				out = append(out, v.VersionString)
			}
		}
		return out, nil
	default: // modrinth / hangar:都用 Modrinth 的版本标签表
		var resp []struct {
			Version     string `json:"version"`
			VersionType string `json:"version_type"`
		}
		var tried []string
		var errs []error
		for _, base := range modrinthBases(prefer) {
			resp = resp[:0]
			if err := getJSON(ctx, base+"/tag/game_version", nil, &resp); err != nil {
				tried = append(tried, base)
				errs = append(errs, err)
				continue
			}
			out := []string{}
			for _, v := range resp {
				if v.VersionType == "release" {
					out = append(out, v.Version)
				}
			}
			return out, nil
		}
		if len(errs) == 1 {
			return nil, fmt.Errorf("读取版本列表失败:Modrinth 上游不可用 —— %s", upstreamReason(tried[0], errs[0]))
		}
		return nil, fmt.Errorf("读取版本列表失败:%s", allFailedError(tried[0], errs[0], tried[1], errs[1]))
	}
}

// client 是访问 Modrinth/MCIM/Hangar/CurseForge 的共享客户端,
// 15s 是「一次请求」的超时(官方→镜像的两次尝试各算一次)。
var client = &http.Client{Timeout: 15 * time.Second}

func getJSON(ctx context.Context, url string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (server launcher)")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 带上状态码类型,便于 upstreamReason 给出「需要 API Key / 被限流」等提示。
		return &statusError{Code: resp.StatusCode}
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%w: %v", errBadJSON, err)
	}
	return nil
}

// modrinthBases 返回本轮要依次尝试的 Modrinth 地址:
// PreferMirror 时镜像优先,auto 时官方优先、不可达再回退镜像(两地址契约相同)。
func modrinthBases(prefer string) []string {
	if prefer == PreferMirror {
		return []string{mcimBase, modrinthBase}
	}
	return []string{modrinthBase, mcimBase}
}

func baseTag(base string) string {
	if base == mcimBase {
		return "mirror"
	}
	return "upstream"
}

// allFailedError 汇总「官方 + 镜像都失败」的原因,把两条链路各自的失败
// 理由都告诉用户,而不是只抛出最后一条原始错误。
func allFailedError(primary string, primaryErr error, fallback string, fallbackErr error) error {
	return fmt.Errorf("Modrinth 上游均不可用 —— %s;备用镜像 %s",
		upstreamReason(primary, primaryErr), upstreamReason(fallback, fallbackErr))
}

// SearchModrinth 搜索 Modrinth 项目并按 MC 版本过滤(与 Windows 版一致:
// 默认只做 versions / server_side facet,插件与模组都能搜到)。
// offset 用于服务端分页;serverOnly 为真时剔除「仅客户端」资源。
// query 允许为空:空关键词按相关性返回热门资源。
func SearchModrinth(ctx context.Context, query, mcVersion string, limit, offset int, serverOnly bool) ([]Addon, int, error) {
	list, total, _, err := SearchModrinthVia(ctx, query, mcVersion, limit, offset, serverOnly, "", PreferAuto)
	return list, total, err
}

// SearchModrinthVia 在 SearchModrinth 基础上增加来源与类型过滤:
//   - kind = "mod" / "plugin" 时用 project_type facet 在服务端过滤(其余值不过滤);
//     该 facet 与返回字段语义不同(project_type:plugin 会命中「可用作插件」的项目),
//     所以类型过滤必须在服务端做,不能拿返回字段在本地二次筛。
//   - prefer = PreferMirror 走 MCIM 镜像,否则官方优先、失败回退镜像。
//
// 第三个返回值 via 告诉前端本轮结果来自 "upstream" 还是 "mirror"。
func SearchModrinthVia(ctx context.Context, query, mcVersion string, limit, offset int, serverOnly bool, kind, prefer string) ([]Addon, int, string, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	facets := []string{}
	if mcVersion != "" {
		facets = append(facets, `["versions:`+mcVersion+`"]`)
	}
	if serverOnly {
		facets = append(facets, `["server_side:required","server_side:optional"]`)
	}
	switch kind {
	case "mod", "plugin":
		facets = append(facets, `["project_type:`+kind+`"]`)
	}
	path := fmt.Sprintf("/search?query=%s&limit=%d&offset=%d",
		url.QueryEscape(query), limit, offset)
	if len(facets) > 0 {
		path += "&facets=" + url.QueryEscape("["+strings.Join(facets, ",")+"]")
	}
	var v struct {
		TotalHits int `json:"total_hits"`
		Hits      []struct {
			ProjectID   string `json:"project_id"`
			ProjectType string `json:"project_type"`
			Slug        string `json:"slug"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Author      string `json:"author"`
			IconURL     string `json:"icon_url"`
			Downloads   int64  `json:"downloads"`
			ServerSide  string `json:"server_side"`
			ClientSide  string `json:"client_side"`
		} `json:"hits"`
	}
	bases := modrinthBases(prefer)
	var tried []string
	var errs []error
	for _, base := range bases {
		err := getJSON(ctx, base+path, nil, &v)
		if err != nil {
			tried = append(tried, base)
			errs = append(errs, err)
			continue
		}
		out := make([]Addon, 0, len(v.Hits))
		for _, h := range v.Hits {
			out = append(out, Addon{
				ID: h.ProjectID, Slug: h.Slug, Title: h.Title, Description: h.Description,
				Author: h.Author, IconURL: h.IconURL, Downloads: h.Downloads, Source: "modrinth",
				ProjectType: h.ProjectType, ProjectURL: modrinthProjectURL(h.Slug, h.ProjectID),
				ServerSide: h.ServerSide, ClientSide: h.ClientSide,
			})
		}
		return out, v.TotalHits, baseTag(base), nil
	}
	// 两个地址都失败:把每条链路的失败原因都说清楚。
	if len(errs) == 1 {
		return nil, 0, "", fmt.Errorf("Modrinth 上游不可用 —— %s", upstreamReason(tried[0], errs[0]))
	}
	return nil, 0, "", allFailedError(tried[0], errs[0], tried[1], errs[1])
}

// AddonVersion 是一条「项目发布版本」(前端「模组发布版本」下拉的一项)。
// Key 是安装时回传给 /api/addons/install 的 version_key。
type AddonVersion struct {
	Key           string   `json:"key"`
	Name          string   `json:"name"`
	VersionNumber string   `json:"version_number,omitempty"`
	GameVersions  []string `json:"game_versions,omitempty"`
	Loaders       []string `json:"loaders,omitempty"`
	Channel       string   `json:"channel,omitempty"`
	FileName      string   `json:"file_name,omitempty"`
	FileURL       string   `json:"file_url,omitempty"`
	PublishedAt   string   `json:"published_at,omitempty"`
	Downloads     int64    `json:"downloads,omitempty"`
}

// modrinthVersion 是 Modrinth /project/{id}/version 与 /version/{id} 的元素。
type modrinthVersion struct {
	ID            string         `json:"id"`
	ProjectID     string         `json:"project_id"`
	Name          string         `json:"name"`
	VersionNumber string         `json:"version_number"`
	VersionType   string         `json:"version_type"` // release / beta / alpha
	GameVersions  []string       `json:"game_versions"`
	Loaders       []string       `json:"loaders"`
	Environment   string         `json:"environment"`
	DatePublished string         `json:"date_published"`
	Downloads     int64          `json:"downloads"`
	Files         []modrinthFile `json:"files"`
	Dependencies  []struct {
		ProjectID string `json:"project_id"`
		VersionID string `json:"version_id"`
		FileName  string `json:"file_name"`
		Type      string `json:"dependency_type"`
	} `json:"dependencies"`
}

type modrinthFile struct {
	URL      string            `json:"url"`
	Filename string            `json:"filename"`
	Primary  bool              `json:"primary"`
	Hashes   map[string]string `json:"hashes"`
}

// primaryFile 优先取上游标记的 primary，否则取第一个有直链的文件。
func (v modrinthVersion) primaryFile() modrinthFile {
	for _, f := range v.Files {
		if f.Primary && f.URL != "" {
			return f
		}
	}
	for _, f := range v.Files {
		if f.URL != "" {
			return f
		}
	}
	return modrinthFile{}
}

func (v modrinthVersion) pickFile() (string, string) {
	f := v.primaryFile()
	return f.URL, f.Filename
}

// modrinthVersionPath 组装版本列表查询。loader/mc 为空时不加对应过滤。
func modrinthVersionPath(projectID, mcVersion, loader string) string {
	path := "/project/" + url.PathEscape(projectID) + "/version"
	q := url.Values{}
	if l := NormalizeLoader(loader); l != "" && IsModrinthLoader(l) {
		q.Set("loaders", `["`+l+`"]`)
	}
	if strings.TrimSpace(mcVersion) != "" {
		q.Set("game_versions", `["`+mcVersion+`"]`)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path
}

// ModrinthVersions 取项目的发布版本列表(可空 mc/loader 表示不过滤)。
// 返回的 via 说明结果来自 upstream(官方)还是 mirror(MCIM 镜像)。
func ModrinthVersions(ctx context.Context, projectID, mcVersion, loader, prefer string) ([]AddonVersion, string, error) {
	path := modrinthVersionPath(projectID, mcVersion, loader)
	var versions []modrinthVersion
	var tried []string
	var errs []error
	for _, base := range modrinthBases(prefer) {
		versions = versions[:0]
		if err := getJSON(ctx, base+path, nil, &versions); err != nil {
			tried = append(tried, base)
			errs = append(errs, err)
			continue
		}
		out := make([]AddonVersion, 0, len(versions))
		sortModrinthVersionsDesc(versions) // 上游排序不一致(官方新→旧 / 镜像旧→新)
		for _, v := range versions {
			fileURL, fileName := v.pickFile()
			name := v.VersionNumber
			if name == "" {
				name = v.Name
			}
			out = append(out, AddonVersion{
				Key: v.ID, Name: name, VersionNumber: v.VersionNumber,
				GameVersions: v.GameVersions, Loaders: v.Loaders, Channel: v.VersionType,
				FileName: fileName, FileURL: fileURL,
				PublishedAt: v.DatePublished, Downloads: v.Downloads,
			})
		}
		return out, baseTag(base), nil
	}
	if len(errs) == 1 {
		return nil, "", fmt.Errorf("读取发布版本列表失败:Modrinth 上游不可用 —— %s", upstreamReason(tried[0], errs[0]))
	}
	return nil, "", fmt.Errorf("读取发布版本列表失败:%s", allFailedError(tried[0], errs[0], tried[1], errs[1]))
}

// ModrinthFile 取项目在指定 MC 版本下的最新文件直链(不限定加载器,兼容旧调用方)。
func ModrinthFile(ctx context.Context, projectID, mcVersion string) (file string, fileName string, err error) {
	return ModrinthFileVia(ctx, projectID, mcVersion, PreferAuto)
}

// ModrinthFileVia 同 ModrinthFile,并可指定优先走镜像。
func ModrinthFileVia(ctx context.Context, projectID, mcVersion, prefer string) (file string, fileName string, err error) {
	return ModrinthFileFor(ctx, projectID, mcVersion, "", "", prefer)
}

// ModrinthFileFor 按「MC 版本 + 加载器 + 可选指定发布版本」挑文件。
//   - loader 非空且是 Modrinth 认识的加载器时,用 loaders facet 在服务端过滤;
//     为空时按 MC 版本取最新;
//   - versionKey 非空时按 release id 精确取(前端「模组发布版本」下拉选中项),
//     并校验它同时适配所给的 MC 版本与加载器,不匹配就报可读错误。
func ModrinthFileFor(ctx context.Context, projectID, mcVersion, loader, versionKey, prefer string) (string, string, error) {
	ver, err := modrinthSelectedVersion(ctx, projectID, mcVersion, loader, versionKey, prefer)
	if err != nil {
		return "", "", err
	}
	u, n := ver.pickFile()
	return u, n, nil
}

func modrinthSelectedVersion(ctx context.Context, projectID, mcVersion, loader, versionKey, prefer string) (modrinthVersion, error) {
	if key := strings.TrimSpace(versionKey); key != "" {
		return modrinthVersionByID(ctx, key, mcVersion, loader, prefer)
	}
	versions, err := modrinthCompatibleVersions(ctx, projectID, mcVersion, loader, prefer)
	if err != nil {
		return modrinthVersion{}, err
	}
	for _, ver := range versions {
		if ver.primaryFile().URL != "" {
			return ver, nil
		}
	}
	return modrinthVersion{}, noFileError(mcVersion, loader)
}

// modrinthCompatibleVersions returns upstream order normalized to newest first.
func modrinthCompatibleVersions(ctx context.Context, projectID, mcVersion, loader, prefer string) ([]modrinthVersion, error) {
	path := modrinthVersionPath(projectID, mcVersion, loader)
	bases := modrinthBases(prefer)
	primary, fallback := bases[0], bases[1]
	var versions []modrinthVersion
	firstErr := getJSON(ctx, primary+path, nil, &versions)
	if firstErr != nil {
		versions = nil
		if err := getJSON(ctx, fallback+path, nil, &versions); err != nil {
			return nil, fmt.Errorf("解析文件失败:%s", allFailedError(primary, firstErr, fallback, err))
		}
	}
	sortModrinthVersionsDesc(versions)
	return versions, nil
}

// modrinthVersionByID 按发布版本 id 精确取文件，并校验版本适配性。
func modrinthVersionByID(ctx context.Context, versionID, mcVersion, loader, prefer string) (modrinthVersion, error) {
	path := "/version/" + url.PathEscape(versionID)
	bases := modrinthBases(prefer)
	var ver modrinthVersion
	firstErr := getJSON(ctx, bases[0]+path, nil, &ver)
	if firstErr != nil {
		ver = modrinthVersion{}
		if err := getJSON(ctx, bases[1]+path, nil, &ver); err != nil {
			return modrinthVersion{}, fmt.Errorf("解析文件失败:%s", allFailedError(bases[0], firstErr, bases[1], err))
		}
	}
	if mc := strings.TrimSpace(mcVersion); mc != "" && !containsFold(ver.GameVersions, mc) {
		return modrinthVersion{}, fmt.Errorf("所选发布版本 %s 不支持游戏版本 %s(它支持:%s),请改用「智能安装」或更换发布版本。",
			versionName(ver), mc, strings.Join(ver.GameVersions, "/"))
	}
	if l := NormalizeLoader(loader); l != "" && IsModrinthLoader(l) && !containsFold(ver.Loaders, l) {
		return modrinthVersion{}, fmt.Errorf("所选发布版本 %s 不支持加载器 %s(它支持:%s),请改用「智能安装」或更换发布版本。",
			versionName(ver), l, strings.Join(ver.Loaders, "/"))
	}
	if ver.primaryFile().URL == "" {
		return modrinthVersion{}, fmt.Errorf("所选发布版本 %s 无可用文件。", versionName(ver))
	}
	return ver, nil
}

func versionName(v modrinthVersion) string {
	if v.VersionNumber != "" {
		return v.VersionNumber
	}
	if v.Name != "" {
		return v.Name
	}
	return v.ID
}

func containsFold(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

// newerFirst 按发布时间倒序排列(a 比 b 新)。
// 没有可解析时间的项视为最旧,并保持它们之间的原有相对顺序。
func newerFirst(a, b string) bool {
	ta, ea := time.Parse(time.RFC3339Nano, a)
	tb, eb := time.Parse(time.RFC3339Nano, b)
	switch {
	case ea == nil && eb == nil:
		return ta.After(tb)
	case ea == nil:
		return true
	case eb == nil:
		return false
	}
	return false
}

// sortModrinthVersionsDesc 把 Modrinth 版本列表排成新→旧。
func sortModrinthVersionsDesc(vs []modrinthVersion) {
	sort.SliceStable(vs, func(i, j int) bool {
		return newerFirst(vs[i].DatePublished, vs[j].DatePublished)
	})
}

// sortAddonVersionsDesc 同上,用于已归一化的列表(Hangar / CurseForge)。
func sortAddonVersionsDesc(vs []AddonVersion) {
	sort.SliceStable(vs, func(i, j int) bool {
		return newerFirst(vs[i].PublishedAt, vs[j].PublishedAt)
	})
}

// noFileError 组装「该 MC 版本 + 该加载器下没有文件」的可读错误。
// 文案里必须保留「无可用文件」四个字:ModsPage 的 looksIncompatible() 依赖它。
func noFileError(mcVersion, loader string) error {
	switch {
	case mcVersion != "" && loader != "":
		return fmt.Errorf("该游戏版本 %s 与加载器 %s 的组合下无可用文件:请更换加载器 / 游戏版本,或改用「自定义安装」。", mcVersion, loader)
	case loader != "":
		return fmt.Errorf("加载器 %s 下无可用文件:该资源可能不支持这个加载器,请更换加载器或改用「自定义安装」。", loader)
	case mcVersion != "":
		return fmt.Errorf("该游戏版本 %s 无可用文件。", mcVersion)
	default:
		return fmt.Errorf("该版本无可用文件")
	}
}

// SearchHangar 搜索 Hangar(Paper 系插件)。
func SearchHangar(ctx context.Context, query, mcVersion string, limit, offset int) ([]Addon, int, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	u := fmt.Sprintf("%s/projects?q=%s&limit=%d&offset=%d&platform=PAPER",
		hangarBase, url.QueryEscape(query), limit, offset)
	if mcVersion != "" {
		u += "&version=" + url.QueryEscape(mcVersion)
	}
	var v struct {
		Pagination struct {
			Count int `json:"count"`
		} `json:"pagination"`
		Result []struct {
			ID          int64  `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			AvatarURL   string `json:"avatarUrl"`
			Stats       struct {
				Downloads int64 `json:"downloads"`
			} `json:"stats"`
			Namespace struct {
				Owner string `json:"owner"`
				Slug  string `json:"slug"`
			} `json:"namespace"`
		} `json:"result"`
	}
	if err := getJSON(ctx, u, nil, &v); err != nil {
		return nil, 0, fmt.Errorf("Hangar 搜索失败:%s", upstreamReason(hangarBase, err))
	}
	out := make([]Addon, 0, len(v.Result))
	for _, h := range v.Result {
		owner := h.Namespace.Owner
		if owner == "" {
			owner = h.Namespace.Slug
		}
		out = append(out, Addon{
			ID: h.Namespace.Slug, Slug: h.Namespace.Slug, Title: h.Name, Description: h.Description,
			Author: owner, Source: "hangar", ProjectType: "plugin",
			IconURL: h.AvatarURL, Downloads: h.Stats.Downloads,
			ProjectURL: projectURL("https://hangar.papermc.io", h.Namespace.Owner, h.Namespace.Slug),
		})
	}
	return out, v.Pagination.Count, nil
}

// hangarPlatform 把加载器归一成 Hangar 的平台名(PAPER/WATERFALL/VELOCITY)。
func hangarPlatform(loader string) string {
	switch NormalizeLoader(loader) {
	case LoaderWaterfall:
		return "WATERFALL"
	case LoaderVelocity:
		return "VELOCITY"
	case LoaderPaper, LoaderPurpur, LoaderFolia, LoaderSpigot, LoaderBukkit, "":
		return "PAPER"
	}
	return "PAPER"
}

// hangarVersion 是 Hangar /projects/{slug}/versions 的元素。
type hangarVersion struct {
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
	Channel   struct {
		Name string `json:"name"`
	} `json:"channel"`
	Downloads map[string]struct {
		FileInfo struct {
			Name string `json:"name"`
		} `json:"fileInfo"`
		DownloadURL string `json:"downloadUrl"`
		ExternalURL string `json:"externalUrl"`
	} `json:"downloads"`
	PlatformDependencies map[string][]string `json:"platformDependencies"`
}

// platformEntry 取出该版本在指定平台下的下载项(键可能大小写不同,做一次兜底)。
func (v hangarVersion) platformEntry(platform string) (url string, name string, ok bool) {
	for _, key := range []string{platform, strings.ToLower(platform), strings.ToUpper(platform)} {
		d, found := v.Downloads[key]
		if !found {
			continue
		}
		u := d.DownloadURL
		if u == "" {
			u = d.ExternalURL
		}
		if u == "" {
			continue
		}
		n := d.FileInfo.Name
		if n == "" {
			if idx := strings.LastIndex(u, "/"); idx >= 0 && idx+1 < len(u) {
				n = u[idx+1:]
			}
		}
		// 从直链尾部推出来的名字可能没有扩展名(如 .../downloads/velocity),
		// 那样落盘的文件服务端不会加载,补上 .jar。
		if n != "" && !strings.Contains(n, ".") {
			n += ".jar"
		}
		return u, n, true
	}
	return "", "", false
}

// hangarVersionURL 组装 Hangar 版本列表地址。
func hangarVersionURL(slug, mcVersion, loader string, limit int) string {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", "0")
	q.Set("platform", hangarPlatform(loader))
	if strings.TrimSpace(mcVersion) != "" {
		q.Set("platformVersion", mcVersion)
	}
	return fmt.Sprintf("%s/projects/%s/versions?%s", hangarBase, url.PathEscape(slug), q.Encode())
}

// HangarVersions 取 Hangar 项目的发布版本列表。
func HangarVersions(ctx context.Context, slug, mcVersion, loader string) ([]AddonVersion, error) {
	var v struct {
		Result []hangarVersion `json:"result"`
	}
	if err := getJSON(ctx, hangarVersionURL(slug, mcVersion, loader, 25), nil, &v); err != nil {
		return nil, fmt.Errorf("读取发布版本列表失败:%s", upstreamReason(hangarBase, err))
	}
	platform := hangarPlatform(loader)
	out := make([]AddonVersion, 0, len(v.Result))
	for _, ver := range v.Result {
		item := AddonVersion{
			Key: ver.Name, Name: ver.Name, Channel: ver.Channel.Name,
			PublishedAt:  ver.CreatedAt,
			GameVersions: ver.PlatformDependencies[platform],
		}
		if item.GameVersions == nil {
			item.GameVersions = ver.PlatformDependencies[strings.ToLower(platform)]
		}
		if u, n, ok := ver.platformEntry(platform); ok {
			item.FileURL, item.FileName = u, n
		}
		out = append(out, item)
	}
	// 显式排成新→旧,避免上游改序后「自动取最新」失效。
	sortAddonVersionsDesc(out)
	return out, nil
}

// HangarFile 取 Hangar 项目最新版本直链(优先 downloadUrl,其次 externalUrl)。
func HangarFile(ctx context.Context, slug, mcVersion string) (file string, fileName string, err error) {
	return HangarFileFor(ctx, slug, mcVersion, "", "")
}

// HangarFileFor 按平台(PAPER/WATERFALL/VELOCITY)+ MC 版本 + 可选指定版本名取直链。
func HangarFileFor(ctx context.Context, slug, mcVersion, loader, versionKey string) (file string, fileName string, err error) {
	limit := 5
	if strings.TrimSpace(versionKey) != "" {
		limit = 25 // 指定版本名时要拉足够多才能命中
	}
	var v struct {
		Result []hangarVersion `json:"result"`
	}
	if err := getJSON(ctx, hangarVersionURL(slug, mcVersion, loader, limit), nil, &v); err != nil {
		return "", "", fmt.Errorf("解析文件失败:%s", upstreamReason(hangarBase, err))
	}
	platform := hangarPlatform(loader)
	want := strings.TrimSpace(versionKey)
	// 显式排成新→旧:不指定版本时,HangarFileFor 取的就是「最新一版」。
	sort.SliceStable(v.Result, func(i, j int) bool {
		return newerFirst(v.Result[i].CreatedAt, v.Result[j].CreatedAt)
	})
	found := false
	for _, ver := range v.Result {
		if want != "" && !strings.EqualFold(ver.Name, want) {
			continue
		}
		found = true
		if u, n, ok := ver.platformEntry(platform); ok {
			return u, n, nil
		}
	}
	if want != "" && !found {
		return "", "", fmt.Errorf("所选发布版本 %s 在该平台(%s)下无可用文件,请改用「智能安装」。", want, platform)
	}
	return "", "", noFileError(mcVersion, NormalizeLoader(loader))
}

// ---- CurseForge(独立分支) ----
// CurseForge 的项目 ID、文件接口、鉴权方式与 Modrinth 不同,需要设置页里的 CurseForge API Key。

// CurseForge 的 modLoaderType 枚举值(上游契约,见 developers.curseforge.com)。
const (
	cfModLoaderTypeForge    = 1
	cfModLoaderTypeFabric   = 4
	cfModLoaderTypeQuilt    = 5
	cfModLoaderTypeNeoForge = 6
)

// cfModLoaderType 把加载器映射成 CurseForge 的 modLoaderType 枚举。
// 0 表示不按加载器过滤(CF 只认识 Forge/Fabric/Quilt/NeoForge 四类)。
func cfModLoaderType(loader string) int {
	switch NormalizeLoader(loader) {
	case LoaderForge:
		return cfModLoaderTypeForge
	case LoaderFabric:
		return cfModLoaderTypeFabric
	case LoaderQuilt:
		return cfModLoaderTypeQuilt
	case LoaderNeoForge:
		return cfModLoaderTypeNeoForge
	}
	return 0
}

// cfFile 是 CurseForge /mods/{id}/files 的元素。
type cfFile struct {
	ID            int64    `json:"id"`
	DisplayName   string   `json:"displayName"`
	FileName      string   `json:"fileName"`
	FileDate      string   `json:"fileDate"`
	ReleaseType   int      `json:"releaseType"` // 1=release 2=beta 3=alpha
	DownloadURL   string   `json:"downloadUrl"`
	GameVersions  []string `json:"gameVersions"`
	DownloadCount int64    `json:"downloadCount"`
	Dependencies  []struct {
		ModID        int64 `json:"modId"`
		RelationType int   `json:"relationType"`
	} `json:"dependencies"`
	Hashes []struct {
		Value string `json:"value"`
		Algo  int    `json:"algo"`
	} `json:"hashes"`
	ModLoaders []struct {
		ID      string `json:"id"`
		Primary bool   `json:"primary"`
	} `json:"modLoaders"`
}

func (f cfFile) releaseChannel() string {
	switch f.ReleaseType {
	case 1:
		return "release"
	case 2:
		return "beta"
	case 3:
		return "alpha"
	}
	return ""
}

func (f cfFile) loaderNames() []string {
	out := make([]string, 0, len(f.ModLoaders))
	for _, l := range f.ModLoaders {
		out = append(out, l.ID)
	}
	return out
}

// curseForgeFiles 拉项目的文件列表(需要 API Key)。
func curseForgeFiles(ctx context.Context, projectID, mcVersion, loader, apiKey string) ([]cfFile, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("CurseForge 需要 API Key:请到「设置 → 整合包转换」填写后再从 CurseForge 安装(或改用 Modrinth / Hangar 来源)。")
	}
	q := url.Values{}
	q.Set("pageSize", "50")
	if strings.TrimSpace(mcVersion) != "" {
		q.Set("gameVersion", mcVersion)
	}
	if t := cfModLoaderType(loader); t > 0 {
		q.Set("modLoaderType", strconv.Itoa(t))
	}
	u := fmt.Sprintf("%s/mods/%s/files?%s", curseForgeBase, url.PathEscape(projectID), q.Encode())
	var resp struct {
		Data []cfFile `json:"data"`
	}
	if err := getJSON(ctx, u, map[string]string{"x-api-key": apiKey, "Accept": "application/json"}, &resp); err != nil {
		var se *statusError
		if errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusUnauthorized) {
			return nil, fmt.Errorf("CurseForge 拒绝了请求(HTTP %d):请到「设置 → 整合包转换」检查 API Key 是否有效或额度是否用尽。", se.Code)
		}
		return nil, fmt.Errorf("CurseForge 读取文件列表失败:%s", upstreamReason(curseForgeBase, err))
	}
	// 新→旧:CurseForgeFile 取「第一个有直链的文件」时才是最新的一版。
	sort.SliceStable(resp.Data, func(i, j int) bool {
		return newerFirst(resp.Data[i].FileDate, resp.Data[j].FileDate)
	})
	return resp.Data, nil
}

// CurseForgeVersions 取 CurseForge 项目的发布文件列表(退化成「文件列表」,
// 因为 CF 的 file 就是它的发布版本)。
func CurseForgeVersions(ctx context.Context, projectID, mcVersion, loader, apiKey string) ([]AddonVersion, error) {
	files, err := curseForgeFiles(ctx, projectID, mcVersion, loader, apiKey)
	if err != nil {
		return nil, err
	}
	out := make([]AddonVersion, 0, len(files))
	for _, f := range files {
		name := f.DisplayName
		if name == "" {
			name = f.FileName
		}
		out = append(out, AddonVersion{
			Key: strconv.FormatInt(f.ID, 10), Name: name,
			GameVersions: f.GameVersions, Loaders: f.loaderNames(),
			Channel: f.releaseChannel(), FileName: f.FileName, FileURL: f.DownloadURL,
			PublishedAt: f.FileDate, Downloads: f.DownloadCount,
		})
	}
	// 显式按发布时间倒序:CurseForgeFile 取「第一个有直链的文件」时才会拿到最新的一版。
	sortAddonVersionsDesc(out)
	return out, nil
}

// CurseForgeFile 取 CurseForge 项目文件的直链(独立分支,见上方说明)。
func CurseForgeFile(ctx context.Context, projectID, mcVersion, loader, versionKey, apiKey string) (file string, fileName string, err error) {
	f, err := curseForgeSelectedFile(ctx, projectID, mcVersion, loader, versionKey, apiKey)
	return f.DownloadURL, f.FileName, err
}

func curseForgeSelectedFile(ctx context.Context, projectID, mcVersion, loader, versionKey, apiKey string) (cfFile, error) {
	files, err := curseForgeFiles(ctx, projectID, mcVersion, loader, apiKey)
	if err != nil {
		return cfFile{}, err
	}
	want := strings.TrimSpace(versionKey)
	for _, f := range files {
		if want != "" && strconv.FormatInt(f.ID, 10) != want {
			continue
		}
		if f.DownloadURL == "" {
			continue
		}
		return f, nil
	}
	// CF API 对「作者未授权第三方下载」的文件返回 downloadUrl=null,这里给出可读原因。
	return cfFile{}, fmt.Errorf("CurseForge 未提供可直链下载的文件(项目 %s):该文件可能未开放第三方下载(作者未授权 API 直链),请到 CurseForge 官网手动下载后在「文件」页上传。",
		projectID)
}

// ServerLoader 根据服务器类型返回加载器目录(mods 或 plugins);
// 代理端(Velocity/Waterfall/BungeeCord)也放 plugins/。
func ServerLoader(serverType string) string {
	switch strings.ToLower(strings.TrimSpace(serverType)) {
	case LoaderPaper, LoaderPurpur, LoaderFolia, LoaderSpigot, LoaderBukkit,
		LoaderLeaves, LoaderLeaf, LoaderASPaper, LoaderPufferfish, LoaderCanvas,
		LoaderVelocity, LoaderWaterfall, LoaderBungeeCord:
		return "plugins"
	default:
		return "mods"
	}
}

// Install 下载插件/模组到服务器加载器目录。
func Install(ctx context.Context, serverDir, fileURL, fileName, serverType string) (string, error) {
	return InstallWithProgress(ctx, serverDir, fileURL, fileName, serverType, nil)
}

// InstallProgress 报告安装下载进度(received 已下载字节,total 总字节,<=0 表示未知)。
type InstallProgress func(received, total int64)

// InstallWithProgress 与 Install 相同,但支持进度回调,并在每块之后检查 ctx
// (任务中心可以用它取消下载,取消后删除半成品文件);目标目录由服务器类型推断,要按加载器精确落目录请用 InstallTo。
func InstallWithProgress(ctx context.Context, serverDir, fileURL, fileName, serverType string,
	progress InstallProgress) (string, error) {
	return InstallTo(ctx, serverDir, ServerLoader(serverType), fileURL, fileName, progress)
}

// InstallTo 与 InstallWithProgress 相同,但目标目录由调用方给出("mods" / "plugins"),
// 来源是 mods.DirForLoader(loader, serverType),使加载器同时决定文件名与落盘目录。
func InstallTo(ctx context.Context, serverDir, dirName, fileURL, fileName string,
	progress InstallProgress) (string, error) {
	if dirName == "" {
		dirName = "mods"
	}
	dir := filepath.Join(serverDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, fileName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (server launcher)")
	// 用 downloadClient 而不是 client:后者的 15s 是给 JSON 接口的"防卡死"超时,下文件会把慢源判死。
	resp, err := downloadClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载 %s 失败:%s", fileName, upstreamReason(hostOf(fileURL), err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	out, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	defer out.Close()
	if _, err := copyNProgress(ctx, out, resp, resp.ContentLength, progress); err != nil {
		_ = out.Close()
		_ = os.Remove(dest) // 半成品绝不能留在 mods/ 或 plugins/ 里
		if errors.Is(err, errDownloadStalled) {
			return "", err
		}
		return "", fmt.Errorf("下载 %s 失败:%s", fileName, upstreamReason(hostOf(fileURL), err))
	}
	return dest, nil
}

// copyNProgress 流式拷贝并按 150ms 节流上报进度;ctx 取消立即返回。
// 另带"停滞看门狗":连续 downloadStallTimeout 收不到任何字节就关闭响应体,
// 让阻塞的 Read 立刻返回(只要还在出数据就一直下,只有真正卡死的连接才被中止)。
func copyNProgress(ctx context.Context, out *os.File, resp *http.Response, total int64,
	progress InstallProgress) (int64, error) {
	buf := make([]byte, 128*1024)
	var got int64
	lastTick := time.Now()
	var lastByte atomic.Int64
	lastByte.Store(time.Now().UnixNano())
	var stalled atomic.Bool
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-t.C:
				idle := time.Since(time.Unix(0, lastByte.Load()))
				if idle >= downloadStallTimeout {
					stalled.Store(true)
					_ = resp.Body.Close() // 让阻塞中的 Read 立刻出错返回
					return
				}
			}
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return got, err
		}
		n, err := resp.Body.Read(buf)
		if n > 0 {
			lastByte.Store(time.Now().UnixNano())
			if _, werr := out.Write(buf[:n]); werr != nil {
				return got, werr
			}
			got += int64(n)
			if progress != nil && time.Since(lastTick) >= 150*time.Millisecond {
				progress(got, total)
				lastTick = time.Now()
			}
		}
		if err != nil {
			if stalled.Load() {
				return got, errDownloadStalled
			}
			if errors.Is(err, io.EOF) {
				if progress != nil {
					progress(got, total)
				}
				return got, nil
			}
			return got, err
		}
	}
}

// ListInstalled 列出服务器已装的插件/模组。
func ListInstalled(serverDir, serverType string) []string {
	dir := filepath.Join(serverDir, ServerLoader(serverType))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".jar") {
			out = append(out, e.Name())
		}
	}
	return out
}
