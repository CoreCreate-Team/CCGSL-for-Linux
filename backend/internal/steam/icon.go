// Steam 游戏卡片图片源。
//
// 解析顺序:仓库 SteamIcons/egg-<key>.jpg → Steam CDN;CDN 优先用 client_appid,
// 因为商店美术资源只对**客户端 AppID** 存在,专服 AppID 大多没有 header.jpg。
// 取到的图片缓存到 <数据目录>/SteamIcons/,全链路失败返回 404 由前端渲染占位。
package steam

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// assetRepoRawBase 是 Gitee 资源仓库基址。
const assetRepoRawBase = "https://gitee.com/shanghai-xinchuang-and-network/ccgsl-egg/raw/master/"

type iconSource struct {
	url  string
	kind string // repo=资源仓库(egg-<key>.jpg) / cdn=Steam CDN
}

// eggKeyRe 判断 key 是否是 egg 文件名去掉 .json 后的形式(仓库 SteamIcons 的命名规则)。
var eggKeyRe = regexp.MustCompile(`^egg-[A-Za-z0-9._-]+$`)

// iconCandidates 按优先级给出候选地址。
//
// appid/serverAppID 是**专服** AppID(可能没有商店美术),clientAppID 是**客户端**
// AppID(商店美术齐全)。key 是游戏注册表里的 key(egg 游戏形如 egg-ark)。
func iconCandidates(appid, clientAppID, key string) []iconSource {
	out := []iconSource{}
	seen := map[string]bool{}
	add := func(u, kind string) {
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, iconSource{url: u, kind: kind})
	}
	// 1) 资源仓库:命名规则 egg-<key>.jpg
	if k := strings.TrimSpace(key); k != "" && eggKeyRe.MatchString(k) {
		add(assetRepoRawBase+"SteamIcons/"+k+".jpg", "repo")
	}
	// 2) Steam CDN:客户端 AppID 优先,再退回专服 AppID
	for _, id := range dedupeIDs(clientAppID, appid) {
		add("https://cdn.cloudflare.steamstatic.com/steam/apps/"+id+"/header.jpg", "cdn")
	}
	// 3) 仍然没有时试竖版库图/胶囊图
	for _, id := range dedupeIDs(clientAppID, appid) {
		add("https://cdn.cloudflare.steamstatic.com/steam/apps/"+id+"/library_600x900_2x.jpg", "cdn")
		add("https://cdn.cloudflare.steamstatic.com/steam/apps/"+id+"/capsule_616x353.jpg", "cdn")
	}
	return out
}

func dedupeIDs(ids ...string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

type IconResult struct {
	Bytes  []byte
	MIME   string
	Source string // 命中的来源地址(便于排查/统计)
	Cached bool   // 是否命中本地缓存
}

// IconsDir 是图标缓存目录(跟随数据目录,不污染服务器目录)。
func (m *Manager) IconsDir() string { return filepath.Join(m.dataDir, "SteamIcons") }

// iconHTTPClient 单张图片的下载客户端(超时较短:卡片图加载失败不能拖慢页面)。
var iconHTTPClient = &http.Client{Timeout: 8 * time.Second}

// iconInflight 合并同一张图片的并发请求(一页 24 张卡片会同时打进来)。
var (
	iconInflightMu sync.Mutex
	iconInflight   = map[string]*iconCall{}
)

type iconCall struct {
	done chan struct{}
	res  IconResult
	err  error
}

const (
	// iconMaxBytes 单张图片上限(头图约 30~200KB,给足余量防异常大文件)。
	iconMaxBytes = 4 << 20
	// iconNegativeTTL 负结果(所有来源都失败)的内存缓存时长,避免反复打远端。
	iconNegativeTTL = 10 * time.Minute
)

var (
	iconNegMu sync.Mutex
	iconNeg   = map[string]time.Time{}
)

func iconCacheKey(appid, clientAppID, key string) string {
	sum := sha1.Sum([]byte(appid + "|" + clientAppID + "|" + key))
	return hex.EncodeToString(sum[:])[:24]
}

func iconCachePaths(dir, key string) (data, mime string) {
	return filepath.Join(dir, key+".img"), filepath.Join(dir, key+".mime")
}

// LoadIcon 解析一张卡片图:先查本地缓存,再按候选链下载并落缓存。
// 全部失败返回错误,调用方应当返回 404,由前端渲染占位。
func (m *Manager) LoadIcon(ctx context.Context, appid, clientAppID, key string) (IconResult, error) {
	dir := m.IconsDir()
	ck := iconCacheKey(appid, clientAppID, key)
	dataPath, mimePath := iconCachePaths(dir, ck)

	// 1) 本地缓存(第二次访问不再联网)
	if b, err := os.ReadFile(dataPath); err == nil && len(b) > 0 {
		mime := "image/jpeg"
		if mb, err := os.ReadFile(mimePath); err == nil && len(mb) > 0 {
			mime = strings.TrimSpace(string(mb))
		}
		return IconResult{Bytes: b, MIME: mime, Source: "cache", Cached: true}, nil
	}

	// 2) 负结果短期缓存:同一页里不会反复重试注定失败的图
	iconNegMu.Lock()
	if until, ok := iconNeg[ck]; ok && time.Now().Before(until) {
		iconNegMu.Unlock()
		return IconResult{}, fmt.Errorf("图标不可用(已缓存失败结果)")
	}
	iconNegMu.Unlock()

	// 3) 合并并发(24 张卡片同时请求时不会打出 24 份重复流量)
	iconInflightMu.Lock()
	if call, ok := iconInflight[ck]; ok {
		iconInflightMu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return IconResult{}, call.err
			}
			res := call.res
			res.Cached = true
			return res, nil
		case <-ctx.Done():
			return IconResult{}, ctx.Err()
		}
	}
	call := &iconCall{done: make(chan struct{})}
	iconInflight[ck] = call
	iconInflightMu.Unlock()

	res, err := m.fetchIcon(ctx, appid, clientAppID, key)
	call.res, call.err = res, err
	close(call.done)
	iconInflightMu.Lock()
	delete(iconInflight, ck)
	iconInflightMu.Unlock()

	if err != nil {
		iconNegMu.Lock()
		iconNeg[ck] = time.Now().Add(iconNegativeTTL)
		iconNegMu.Unlock()
		return IconResult{}, err
	}
	return res, nil
}

// fetchIcon 依次尝试候选地址,成功即落盘。
func (m *Manager) fetchIcon(ctx context.Context, appid, clientAppID, key string) (IconResult, error) {
	var lastErr error
	for _, src := range iconCandidates(appid, clientAppID, key) {
		b, mime, err := fetchImage(ctx, src.url)
		if err != nil {
			lastErr = err
			continue
		}
		m.storeIcon(appid, clientAppID, key, b, mime)
		return IconResult{Bytes: b, MIME: mime, Source: src.url}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的图标来源")
	}
	return IconResult{}, lastErr
}

// storeIcon 把图片写入缓存(写失败不影响本次返回)。
func (m *Manager) storeIcon(appid, clientAppID, key string, b []byte, mime string) {
	dir := m.IconsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	dataPath, mimePath := iconCachePaths(dir, iconCacheKey(appid, clientAppID, key))
	tmp := dataPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, dataPath); err != nil {
		_ = os.Remove(tmp)
		return
	}
	_ = os.WriteFile(mimePath, []byte(mime), 0o644)
}

// fetchImage 下载一张图片并判定内容类型。
// 只接受真实的图片响应(防盗链返回的 HTML 错误页会被挡掉,MIME 用内容嗅探而非头)。
func fetchImage(ctx context.Context, url string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	// 部分 CDN 对空 UA/怪异 Referer 会拒绝,用常规 UA。
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0 (Steam)")
	req.Header.Set("Accept", "image/*,*/*;q=0.8")
	resp, err := iconHTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, iconMaxBytes))
	if err != nil {
		return nil, "", err
	}
	if len(b) == 0 {
		return nil, "", fmt.Errorf("空响应")
	}
	mime := sniffImageMIME(b)
	if mime == "" {
		return nil, "", fmt.Errorf("响应不是图片(可能是防盗链错误页)")
	}
	return b, mime, nil
}

// sniffImageMIME 按文件头判定图片类型(不信任 Content-Type)。
func sniffImageMIME(b []byte) string {
	if len(b) < 12 {
		return ""
	}
	switch {
	case b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return "image/jpeg"
	case string(b[0:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case string(b[0:6]) == "GIF87a" || string(b[0:6]) == "GIF89a":
		return "image/gif"
	case string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	// SVG:文本形式,允许前面有 XML 声明/BOM
	head := strings.TrimSpace(string(b[:min(len(b), 256)]))
	if strings.HasPrefix(head, "<svg") || strings.HasPrefix(head, "<?xml") && strings.Contains(head, "<svg") ||
		strings.HasPrefix(head, "\ufeff<svg") {
		return "image/svg+xml"
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
