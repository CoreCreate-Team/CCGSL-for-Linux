// 特性路由:egg 清单(资源仓库 ccgsl-egg,按平台)的来源状态 + 打开 Steam 页即抓取。
//
// egg 仓库按平台分区(eggs/linux|macos|windows/,见 internal/steam/eggs_repo.go),
// 且「每次打开 Steam 游戏页面时都要从仓库抓取」。于是:
//
//	GET /api/steam/eggs/status
//	    返回清单来源/时间/失败原因(前端展示「清单:仓库(刚刚同步)」这类文案);
//	GET /api/steam/games?refresh=1
//	    在**后台**触发一次仓库抓取,然后立刻返回**当前(可能是缓存)的**清单。
//	    抓取完成后清单被整体替换,前端按 status.rev 变化再拉一次。
//
// 这里用 featureWrappers() 登记的特性中间件在 mux **外层**拦截该请求:先在后台启动抓取
// (零阻塞),再把 handler 的 JSON 响应补上清单来源字段。中间件运行在鉴权门禁之内,安全语义不变。
//
// pattern 已 grep 确认未在 api.go 注册过。
package api

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

// steamEggsRoutes 挂 egg 清单状态接口;中间件 wrapSteamGamesEggStatus 由
// routes_features.go 的 featureWrappers() 显式登记(见那里的说明)。
func steamEggsRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/steam/eggs/status", h.steamEggsStatus)
}

// steamEggsStatus 返回 egg 清单的来源与新鲜度。
//
//	GET /api/steam/eggs/status
//
// 不触发抓取(触发点在 /api/steam/games?refresh=1);不做缓存,但给 ETag,
// 前端按 rev 轮询,清单没变时是廉价的 304。
func (h *Handler) steamEggsStatus(w http.ResponseWriter, r *http.Request) {
	st := h.steam.EggStatus()
	etag := eggStatusETag(st)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, eggStatusPayload(st))
}

// eggStatusPayload 组装 /api/steam/eggs/status 的响应(名字与前端 SteamPage 一一对应)。
func eggStatusPayload(st steam.EggStatus) map[string]any {
	payload := map[string]any{}
	for k, v := range eggStatusFields(st) {
		payload[k] = v
	}
	// 只有这个「专用」接口可以占用 count/games 这种通用名字。
	payload["count"] = st.Count
	payload["games"] = st.Games
	return payload
}

// eggStatusFields 是清单状态字段表。
//
// 往 /api/steam/games 的响应里注入时**必须加 egg_ 前缀**:那个响应已经有
// games(游戏数组)/total/page/size 等键,直接合并会把游戏数组覆盖成数字。
func eggStatusFields(st steam.EggStatus) map[string]any {
	return map[string]any{
		"platform":   st.Platform,
		"source":     st.Source,
		"updated_at": eggTimeText(st.UpdatedAt),
		"synced_at":  eggTimeText(st.SyncedAt),
		"stale":      st.Stale,
		"syncing":    st.Syncing,
		"manifest":   st.Manifest,
		"note":       st.Note,
		"error":      st.Error,
		"rev":        st.Rev,
		"sha":        st.SHA,
		// 可观测性:覆盖率(拿到/预期)、沿用缓存数、耗时、抓取路径与降级原因。
		// 前端「清单:仓库(刚刚同步)」那一行直接读它们,不另造 UI。
		"coverage_got":  st.CoverageGot,
		"coverage_want": st.CoverageWant,
		"reused":        st.Reused,
		"elapsed_ms":    st.ElapsedMs,
		"path":          st.Path,
		"degraded":      st.Degraded,
	}
}

// eggTimeText 输出 RFC3339(空时间输出空串,前端不做二次判断)。
func eggTimeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// eggStatusETag:rev + 抓取中 + 来源 + 失败原因 任一变化都要让前端重新拿。
func eggStatusETag(st steam.EggStatus) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%d|%v|%v|%s|%s", st.Rev, st.Syncing, st.Stale, st.Error, st.Source)))
	return `W/"` + hex.EncodeToString(sum[:])[:20] + `"`
}

// wrapSteamGamesEggStatus 拦截 GET /api/steam/games。
//
//   - refresh=1 时:后台异步抓取,**不阻塞**本次响应(先返回缓存清单);
//   - 响应 JSON 里补上清单来源字段(note/source/updated_at/stale/syncing/…),
//     前端据此显示「清单:仓库(刚刚同步) / 缓存(时间)」与失败提示。
func wrapSteamGamesEggStatus(h *Handler, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.steam == nil || r.Method != http.MethodGet || r.URL.Path != "/api/steam/games" {
			next.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		// 打开 Steam 页(前端首屏)会带 refresh=1;翻页/搜索请求只读缓存,
		// 不会因为页面内的每次查询都把 gitee 打一遍。
		if q.Get("refresh") == "1" || q.Get("refresh") == "true" {
			h.steam.RefreshEggsAsync("steam 页面")
		}
		// 触发之后再读状态:真的启动了抓取时 syncing=true 会体现在本次响应里
		// (被去抖合并时状态不变),前端据此决定要不要轮询。
		st := h.steam.EggStatus()

		rec := &eggJSONWriter{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		rec.finish(st)
	})
}

// eggJSONWriter 捕获 handler 的 JSON 响应,补上清单来源字段后原样写出。
// 只在响应确实是 JSON **对象**且状态 200 时改写;其它情况(错误页/空体/数组)原样透传。
type eggJSONWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
	wrote  bool
}

func (w *eggJSONWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.status = code
	w.wrote = true
}

func (w *eggJSONWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.buf.Write(b)
}

// finish 把补充字段合并进 JSON 对象并写出。
func (w *eggJSONWriter) finish(st steam.EggStatus) {
	body := w.buf.Bytes()
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	var obj map[string]json.RawMessage
	if status == http.StatusOK && len(body) > 0 && json.Unmarshal(body, &obj) == nil && obj != nil {
		for k, v := range eggStatusFields(st) {
			key := "egg_" + k
			if _, exists := obj[key]; exists {
				continue // 绝不覆盖 handler 自己的字段
			}
			raw, err := json.Marshal(v)
			if err != nil {
				continue
			}
			obj[key] = raw
		}
		if merged, err := json.Marshal(obj); err == nil {
			body = merged
		}
	}
	// 清单来源随时间变化(同步中 → 已同步),不能让浏览器缓存这次响应。
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Del("ETag")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.ResponseWriter.WriteHeader(status)
	if len(body) > 0 {
		_, _ = w.ResponseWriter.Write(body)
	}
}
