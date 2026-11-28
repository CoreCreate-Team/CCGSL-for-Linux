// 本文件是安装类工具的公共辅助:服务器名提示、直链文件名推断、
// 以及「名字 → slug」解析的兜底路径。
package mcp

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

func (s *Server) serverNameHint() string {
	list := s.svc.List()
	if len(list) == 0 {
		return ";当前还没有任何服务器,请先用 ccgsl.create_server 建一台"
	}
	names := make([]string, 0, len(list))
	for _, r := range list {
		names = append(names, r.Name)
	}
	return ";现有服务器:" + strings.Join(names, "、") + "(用 ccgsl.list_servers 可查看详情)"
}

// 推不出"像文件名"的结果时返回空串,由调用方要求显式给 file_name —— 不猜。
func fileNameFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	if !strings.Contains(base, ".") {
		return ""
	}
	return base
}

// addonSlugFallback 是「名字 → slug」解析失败后的第二次尝试:
// 走另一条搜索路径(resolveAddonSlug 按 loader 推断出 project_type facet,
// 与 mods.ResolveAddon 的候选顺序不同),两条路径的命中面不完全重合。
// 仍然失败时返回空串,由调用方给出完整的可读报错。
func addonSlugFallback(ctx context.Context, ref, mcVersion, loader, source string) string {
	if strings.TrimSpace(ref) == "" {
		return ""
	}
	slug, err := resolveAddonSlug(ctx, ref, mcVersion, loader, source)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(slug)
}

// resolveSteamGame 的入参兼容:内部键 / 中文名 / 英文名 / AppID 都要认
// (只认内部键会把模型给的 "Rust"/"258550" 判成「未知游戏」)。
// 命中多个候选时**不猜**:列出候选让模型给更准确的名字或 AppID。
func resolveSteamGame(arg string) (steam.Game, error) {
	s := strings.TrimSpace(arg)
	if g, ok := steam.GameByKey(s); ok {
		return g, nil
	}
	if g, ok := steam.GameByAppID(s); ok {
		return g, nil
	}
	list, _ := steam.SearchGames(s, 1, 5)
	if len(list) == 0 {
		return steam.Game{}, fmt.Errorf("没有找到游戏「%s」:game 可以填内部键、中文名、英文名或 AppID;"+
			"可用 ccgsl.list_steam_games 查看全部可部署游戏", s)
	}
	lower := strings.ToLower(s)
	for _, g := range list {
		if strings.ToLower(g.Key) == lower || strings.ToLower(g.NameCN) == lower ||
			strings.ToLower(g.NameEN) == lower || g.AppID == lower {
			return g, nil
		}
	}
	if len(list) > 1 {
		names := make([]string, 0, len(list))
		for _, g := range list {
			names = append(names, fmt.Sprintf("%s/%s(%s)", g.NameCN, g.NameEN, g.AppID))
		}
		return steam.Game{}, fmt.Errorf("「%s」匹配到多个游戏:%s;请给更准确的名字或直接给 AppID",
			s, strings.Join(names, "、"))
	}
	return list[0], nil
}
