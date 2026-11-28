// 特性路由:Steam 卡片图片代理。
//
// 卡片图直接指向 cdn.cloudflare.steamstatic.com 会遇到:专服 AppID 拼 header.jpg 得到
// 404(见 internal/steam/icon.go)、直连 Steam CDN 受网络/防盗链/Referer 影响而间歇性
// 超时、24 张卡片同时加载没有本地缓存与并发收敛。改为同源代理后由后端按桌面端的来源
// 顺序解析、落本地缓存并给出正确的 Content-Type;全链路失败返回 404,前端渲染
// 「首字母 + 游戏名」占位。
//
// 路由注册走 routes_features.go 的挂载点,不修改 api.go(避免与并行开发冲突)。
// pattern 已 grep 确认未在 api.go 注册过。
package api

import (
	"net/http"
	"strconv"
	"strings"
)

func steamExtraRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/steam/icon", h.steamIcon)
}

// steamIcon 代理 Steam 游戏卡片图。
//
//	GET /api/steam/icon?appid=<专服AppID>&client=<客户端AppID>&key=<游戏key>
//
// 返回图片字节;失败返回 404(前端用占位图,不显示破图)。
func (h *Handler) steamIcon(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	appid := strings.TrimSpace(q.Get("appid"))
	client := strings.TrimSpace(q.Get("client"))
	key := strings.TrimSpace(q.Get("key"))
	if appid == "" && client == "" && key == "" {
		writeErr(w, 400, "缺少 appid/client/key")
		return
	}
	// AppID 只允许数字,key 只允许注册表里的形态,避免被当成任意 URL 代理。
	if appid != "" && !isNumeric(appid) {
		writeErr(w, 400, "appid 必须是数字")
		return
	}
	if client != "" && !isNumeric(client) {
		writeErr(w, 400, "client 必须是数字")
		return
	}
	if len(key) > 128 || (!strings.HasPrefix(key, "egg-") &&
		!strings.Contains(key, "_") && !isAlphaNum(key)) {
		writeErr(w, 400, "非法的 key")
		return
	}

	res, err := h.steam.LoadIcon(r.Context(), appid, client, key)
	if err != nil {
		// 找不到图不是服务器错误:交给前端占位。
		writeErr(w, 404, "图标不可用")
		return
	}

	w.Header().Set("Content-Type", res.MIME)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	// 命中缓存时给出明确标识,便于用 curl -I 验证缓存生效。
	if res.Cached {
		w.Header().Set("X-CCGSL-Icon-Cache", "hit")
	} else {
		w.Header().Set("X-CCGSL-Icon-Cache", "miss")
	}
	w.Header().Set("X-CCGSL-Icon-Source", res.Source)
	w.Header().Set("Content-Length", strconv.Itoa(len(res.Bytes)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(res.Bytes)
}

// isAlphaNum 判断字符串是否只由字母数字与 _ - . 组成。
func isAlphaNum(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '-' || c == '.':
		default:
			return false
		}
	}
	return true
}
