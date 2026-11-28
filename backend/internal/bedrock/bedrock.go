// Package bedrock 实现基岩版专用服务器(BDS)支持:版本列表、下载、
// server.properties 模板、行为包/资源包安装。
// 与 Windows 版 CCGSLBedrock 对齐:BDS 是 Mojang 原生可执行程序
// (Linux 版为 bedrock_server 二进制),无需 Java;zip 由 minecraft.net
// 提供,解压即用;版本列表抓 minecraft.wiki 并缓存 24h。
package bedrock

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

const (
	officialPrefix  = "https://www.minecraft.net/bedrockdedicatedserver/bin-linux/bedrock-server-"
	wikiAPI         = "https://minecraft.wiki/api.php"
	cacheTTL        = 24 * time.Hour
	minValidZipSize = 1024 * 1024
)

var client = &http.Client{Timeout: 30 * time.Minute}

var fallbackVersions = []string{"1.26.45.1", "1.26.44.3", "1.26.41.3", "1.26.33.1", "1.21.62.1"}

var versionRe = regexp.MustCompile(`bedrockdedicatedserver/bin-win/bedrock-server-([0-9.]+)\.zip`)

// VersionList 返回 {"versions": [...], "latest": "...", "source": ...}。
// 优先创云镜像 BEDROCK API(与 Java 核心同一契约);失败回退 minecraft.wiki
// (24h 缓存),再回退内置列表。
func VersionList(dataDir string) map[string]any {
	cachePath := filepath.Join(dataDir, "BedrockVersions.json")
	if cached := readCache(cachePath); cached != nil {
		fetched, _ := cached["fetched_at"].(float64)
		if time.Since(time.UnixMilli(int64(fetched))) < cacheTTL {
			return cached
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if vs, err := source.CoreYunVersions(ctx, "BEDROCK"); err == nil && len(vs) > 0 {
		cancel()
		out := map[string]any{
			"source":     "coreyun",
			"versions":   vs,
			"latest":     vs[0],
			"fetched_at": float64(time.Now().UnixMilli()),
		}
		if b, err := json.MarshalIndent(out, "", "  "); err == nil {
			_ = os.WriteFile(cachePath, b, 0o644)
		}
		return out
	}
	cancel()
	if fresh := fetchWiki(cachePath); fresh != nil {
		return fresh
	}
	if cached := readCache(cachePath); cached != nil {
		cached["source"] = "cache(stale)"
		return cached
	}
	out := map[string]any{"source": "fallback", "versions": []string{}}
	vs := make([]string, 0, len(fallbackVersions))
	vs = append(vs, fallbackVersions...)
	out["versions"] = vs
	out["latest"] = vs[0]
	return out
}

func readCache(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	if _, ok := v["versions"].([]any); !ok {
		return nil
	}
	return v
}

func fetchWiki(cachePath string) map[string]any {
	form := url.Values{}
	form.Set("action", "parse")
	form.Set("page", "Bedrock Dedicated Server")
	form.Set("prop", "wikitext")
	form.Set("format", "json")
	form.Set("formatversion", "2")
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wikiAPI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (server launcher)")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var doc struct {
		Parse struct {
			WikiText string `json:"wikitext"`
		} `json:"parse"`
	}
	if json.NewDecoder(resp.Body).Decode(&doc) != nil || doc.Parse.WikiText == "" {
		return nil
	}
	seen := map[string]bool{}
	var vs []string
	for _, m := range versionRe.FindAllStringSubmatch(doc.Parse.WikiText, -1) {
		v := m[1]
		if seen[v] {
			continue
		}
		seen[v] = true
		vs = append(vs, v)
	}
	if len(vs) == 0 {
		return nil
	}
	sort.SliceStable(vs, func(i, j int) bool { return source.VersionGreater(vs[i], vs[j]) })
	out := map[string]any{
		"source":     "wiki",
		"versions":   vs,
		"latest":     vs[0],
		"fetched_at": float64(time.Now().UnixMilli()),
	}
	if b, err := json.MarshalIndent(out, "", "  "); err == nil {
		_ = os.WriteFile(cachePath, b, 0o644)
	}
	return out
}

// Download 下载 BDS zip 到 <dataDir>/Downloads/bedrock-server-<ver>.zip。
// 已存在且 >1MB 时直接复用;source 缺省按配置 Bedrock.downloadSource
// (coreyun/official),所选源失败自动回退另一源。
func Download(ctx context.Context, dataDir, version, srcPref string) map[string]any {
	return DownloadWithProgress(ctx, dataDir, version, srcPref, nil)
}

// DownloadProgress 报告下载进度(received 已下载字节,total 总字节;total<=0 表示未知)。
// 由 API 层把它接到任务中心的进度条上。
type DownloadProgress func(received, total int64)

// DownloadPhase 报告「正在做什么」(解析下载地址 / 回退到备用源 / 下载完成)。
type DownloadPhase func(msg string)

// DownloadWithProgress 与 Download 相同,但支持进度与阶段回调(供任务中心展示)。
// onProgress 最快约 150ms 一次,total 未知时为 0。
func DownloadWithProgress(ctx context.Context, dataDir, version, srcPref string,
	onProgress DownloadProgress) map[string]any {
	return DownloadWithReporter(ctx, dataDir, version, srcPref, onProgress, nil)
}

// DownloadWithReporter 是 Download 的完整形态:进度 + 阶段文案回调。
func DownloadWithReporter(ctx context.Context, dataDir, version, srcPref string,
	onProgress DownloadProgress, onPhase DownloadPhase) map[string]any {
	report := func(msg string) {
		if onPhase != nil {
			onPhase(msg)
		}
	}
	if version == "" {
		return map[string]any{"ok": false, "error": "缺少 bedrock_version"}
	}
	report("正在解析基岩版版本号…")
	version = canonicalVersion(dataDir, version)
	file := "bedrock-server-" + version + ".zip"
	dest := filepath.Join(dataDir, "Downloads", file)
	if st, err := os.Stat(dest); err == nil && st.Size() > minValidZipSize {
		report("压缩包已存在,直接复用")
		return map[string]any{"ok": true, "file": file, "path": dest, "existed": true}
	}
	chosen := strings.ToLower(strings.TrimSpace(srcPref))
	if chosen == "" {
		chosen = "coreyun"
	}
	if chosen != "official" {
		chosen = "coreyun"
	}
	attempts := []string{chosen}
	if chosen == "coreyun" {
		attempts = append(attempts, "official")
	} else {
		attempts = append(attempts, "coreyun")
	}
	// errs 累积**每一个**源的失败原因,让用户看到完整链路而不是只剩最后一次。
	var errs []string
	for i, src := range attempts {
		if err := ctx.Err(); err != nil {
			return map[string]any{"ok": false, "error": err.Error(), "cancelled": true}
		}
		u := officialPrefix + version + ".zip"
		if src == "coreyun" {
			report("正在解析创云镜像下载地址…")
			// 创云镜像 BEDROCK 构建:选 Linux 版直链(与 Java 核心同一 API)。
			builds, berr := source.CoreYunBuilds(ctx, "BEDROCK", version)
			if berr != nil {
				// 如实记录失败原因,交给 attempts 里的官方源这一轮去试。
				errs = append(errs, fmt.Sprintf("创云镜像构建列表获取失败: %v", berr))
				report("创云镜像不可用,改用 Minecraft 官方源…")
				continue
			}
			nu := ""
			for _, b := range builds {
				if strings.Contains(b.Build, "Linux") && b.URL != "" {
					nu = b.URL
					break
				}
			}
			if nu == "" {
				errs = append(errs, fmt.Sprintf("创云镜像没有 %s 的 Linux 版 BDS 构建", version))
				report("创云镜像没有该版本的 Linux 构建,改用 Minecraft 官方源…")
				continue
			}
			u = nu
		} else {
			report("正在使用 Minecraft 官方源…")
		}
		if i > 0 {
			report(fmt.Sprintf("上一源失败,回退到 %s…", src))
		}
		if err := downloadTo(ctx, u, dest, onProgress); err != nil {
			if ctx.Err() != nil {
				_ = os.Remove(dest)
				return map[string]any{"ok": false, "error": err.Error(), "cancelled": true}
			}
			errs = append(errs, fmt.Sprintf("%s: %v", src, err))
			_ = os.Remove(dest)
			continue
		}
		return map[string]any{"ok": true, "file": file, "path": dest,
			"existed": false, "source_used": src, "url": u}
	}
	return map[string]any{"ok": false, "error": strings.Join(errs, "; ")}
}

// canonicalVersion 把用户给的版本规范化为官方名(补齐前导零,如
// 1.21.62.1 → 1.21.62.01);找不到匹配时原样返回。
func canonicalVersion(dataDir, version string) string {
	vl := VersionList(dataDir)
	vs := make([]string, 0)
	switch arr := vl["versions"].(type) {
	case []string:
		vs = arr
	case []any:
		for _, v := range arr {
			if s, ok := v.(string); ok {
				vs = append(vs, s)
			}
		}
	}
	for _, v := range vs {
		if v == version {
			return version
		}
	}
	for _, v := range vs {
		if !source.VersionGreater(version, v) && !source.VersionGreater(v, version) {
			return v
		}
	}
	return version
}

// Cached 报告某个版本的 BDS 压缩包是否已经在本地(>1MB 视为完整)。
// API 层用它决定「直接复用」还是「起一个后台下载任务」。
func Cached(dataDir, version string) (path string, ok bool) {
	if strings.TrimSpace(version) == "" {
		return "", false
	}
	version = canonicalVersion(dataDir, version)
	file := "bedrock-server-" + version + ".zip"
	dest := filepath.Join(dataDir, "Downloads", file)
	st, err := os.Stat(dest)
	if err != nil || st.Size() <= minValidZipSize {
		return "", false
	}
	return dest, true
}

// downloadTo 流式下载到 dest,并按 150ms 节流上报进度(ctx 取消即尽快返回)。
func downloadTo(ctx context.Context, url, dest string, onProgress DownloadProgress) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0 (Bedrock)")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	_ = os.MkdirAll(filepath.Dir(dest), 0o755)
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	buf := make([]byte, 256*1024)
	total := resp.ContentLength
	var received int64
	lastTick := time.Now()
	for {
		// ctx 取消(任务中心点「取消任务」)后尽快收尾。
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			received += int64(n)
			if onProgress != nil && time.Since(lastTick) >= 150*time.Millisecond {
				onProgress(received, total)
				lastTick = time.Now()
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				if onProgress != nil {
					onProgress(received, total)
				}
				return nil
			}
			return rerr
		}
	}
}

// DefaultProperties 生成 BDS 的 server.properties 模板。
func DefaultProperties() string {
	return "#Minecraft Bedrock Server Properties (CCGSL)\n" +
		"server-name=Dedicated Server\n" +
		"gamemode=survival\n" +
		"difficulty=easy\n" +
		"allow-cheats=false\n" +
		"max-players=10\n" +
		"online-mode=true\n" +
		"allow-list=false\n" +
		"server-port=19132\n" +
		"server-portv6=19133\n" +
		"view-distance=32\n" +
		"tick-distance=4\n" +
		"player-idle-timeout=30\n" +
		"max-threads=8\n" +
		"level-name=Bedrock level\n" +
		"level-seed=\n" +
		"default-player-permission-level=member\n" +
		"texturepack-required=false\n" +
		"content-log-file-enabled=false\n" +
		"compression-threshold=1\n" +
		"server-authoritative-movement=server-auth\n" +
		"player-movement-score-threshold=20\n" +
		"player-movement-action-direction-threshold=0.85\n" +
		"player-movement-distance-threshold=0.3\n" +
		"player-movement-duration-threshold-in-ms=500\n" +
		"correct-player-movement=false\n" +
		"server-authoritative-block-breaking=false\n"
}

// ExtractZip 解压 zip 到 destDir(保持可执行位)。
func ExtractZip(zipPath, destDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	for _, f := range zr.File {
		target := filepath.Join(destDir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(destDir)+string(os.PathSeparator)) && filepath.Clean(target) != filepath.Clean(destDir) {
			return fmt.Errorf("非法 zip 路径: %s", f.Name)
		}
		mode := f.Mode()
		if mode&0o111 != 0 {
			mode = 0o755
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, mode|0o700)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			rc.Close()
			return err
		}
		_, werr := io.Copy(out, rc)
		rc.Close()
		out.Close()
		if werr != nil {
			return werr
		}
	}
	return nil
}

// InstallPack 在服务器目录内安装行为包/资源包(本地 .mcpack/.mcaddon 文件)。
// world 为空时读 server.properties 的 level-name。返回 ok/error 与安装去向。
func InstallPack(serverDir, packPath, world string) map[string]any {
	if _, err := os.Stat(serverDir); err != nil {
		return map[string]any{"ok": false, "error": "服务器目录不存在"}
	}
	if _, err := os.Stat(packPath); err != nil {
		return map[string]any{"ok": false, "error": "安装包文件不存在"}
	}
	tmp, err := os.MkdirTemp("", "ccgsl-pack-")
	if err != nil {
		return map[string]any{"ok": false, "error": "临时目录创建失败"}
	}
	defer os.RemoveAll(tmp)
	if err := ExtractZip(packPath, tmp); err != nil {
		return map[string]any{"ok": false, "error": "安装包解压失败: " + err.Error()}
	}
	var manifests []string
	_ = filepath.Walk(tmp, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.EqualFold(info.Name(), "manifest.json") {
			manifests = append(manifests, path)
		}
		return nil
	})
	if len(manifests) == 0 {
		return map[string]any{"ok": false, "error": "安装包内未找到 manifest.json"}
	}
	targetWorld := strings.TrimSpace(world)
	if targetWorld == "" {
		targetWorld = "Bedrock level"
		if b, err := os.ReadFile(filepath.Join(serverDir, "server.properties")); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if eq := strings.Index(line, "="); eq >= 0 && strings.TrimSpace(line[:eq]) == "level-name" {
					if v := strings.TrimSpace(line[eq+1:]); v != "" {
						targetWorld = v
					}
					break
				}
			}
		}
	}
	var installed []map[string]any
	for _, m := range manifests {
		raw, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var manifest struct {
			Header struct {
				UUID string `json:"uuid"`
			} `json:"header"`
			Modules []struct {
				Type string `json:"type"`
			} `json:"modules"`
		}
		if json.Unmarshal(raw, &manifest) != nil || manifest.Header.UUID == "" {
			continue
		}
		hasBehavior := false
		for _, mod := range manifest.Modules {
			t := strings.ToLower(mod.Type)
			if strings.Contains(t, "behavior") || strings.Contains(t, "data") {
				hasBehavior = true
			}
		}
		kind := "resource"
		if hasBehavior {
			kind = "behavior"
		}
		packDir := filepath.Dir(m)
		destDir := filepath.Join(serverDir, kind+"_packs", manifest.Header.UUID)
		_ = os.RemoveAll(destDir)
		if err := copyDir(packDir, destDir); err != nil {
			return map[string]any{"ok": false, "error": "复制包失败: " + err.Error()}
		}
		// 世界启用清单。
		worldCfg := filepath.Join(serverDir, "worlds", targetWorld, "world_"+kind+"_packs.json")
		var wj []map[string]any
		if b, err := os.ReadFile(worldCfg); err == nil {
			_ = json.Unmarshal(b, &wj)
		}
		present := false
		for _, p := range wj {
			if pid, _ := p["pack_id"].(string); pid == manifest.Header.UUID {
				present = true
				break
			}
		}
		if !present {
			wj = append(wj, map[string]any{"pack_id": manifest.Header.UUID, "version": []int{1, 0, 0}})
			_ = os.MkdirAll(filepath.Dir(worldCfg), 0o755)
			if b, err := json.MarshalIndent(wj, "", "  "); err == nil {
				_ = os.WriteFile(worldCfg, b, 0o644)
			}
		}
		installed = append(installed, map[string]any{
			"uuid": manifest.Header.UUID, "kind": kind, "world": targetWorld,
			"dir": kind + "_packs/" + manifest.Header.UUID,
		})
	}
	if len(installed) == 0 {
		return map[string]any{"ok": false, "error": "安装包内没有可识别的包"}
	}
	return map[string]any{"ok": true, "installed": installed, "world": targetWorld}
}

// PrepareServerDir 下载 BDS zip 并解压到服务器目录,写入 server.properties。
// 返回 {"ok":true,"bedrock_version":...,"download_source":...} 或错误。
func PrepareServerDir(ctx context.Context, dataDir, serverDir, version, source string) (map[string]any, error) {
	return PrepareServerDirWithProgress(ctx, dataDir, serverDir, version, source, nil, nil)
}

// PrepareServerDirWithProgress 与 PrepareServerDir 相同,但把下载/解压进度回传
// (API 层用它把「基岩版开服」也投影进任务中心)。onPhase 收到阶段文案。
func PrepareServerDirWithProgress(ctx context.Context, dataDir, serverDir, version, source string,
	onProgress DownloadProgress, onPhase DownloadPhase) (map[string]any, error) {
	report := func(msg string) {
		if onPhase != nil {
			onPhase(msg)
		}
	}
	if strings.TrimSpace(version) == "" {
		vl := VersionList(dataDir)
		if s, ok := vl["latest"].(string); ok {
			version = s
		}
	}
	if version == "" {
		return nil, fmt.Errorf("无法确定基岩版版本,请指定 bedrock_version")
	}
	version = canonicalVersion(dataDir, version)
	dl := DownloadWithReporter(ctx, dataDir, version, source, onProgress, onPhase)
	if ok, _ := dl["ok"].(bool); !ok {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg, _ := dl["error"].(string)
		if msg == "" {
			msg = "基岩版服务端下载失败"
		}
		return nil, fmt.Errorf("%s", msg)
	}
	zipPath, _ := dl["path"].(string)
	if err := os.MkdirAll(serverDir, 0o755); err != nil {
		return nil, err
	}
	report("正在解压基岩版服务端…")
	if err := extractZipCtx(ctx, zipPath, serverDir, onProgress); err != nil {
		return nil, fmt.Errorf("解压失败: %w", err)
	}
	report("正在写入 server.properties…")
	_ = os.WriteFile(filepath.Join(serverDir, "server.properties"), []byte(DefaultProperties()), 0o644)
	res := map[string]any{"ok": true, "bedrock_version": version}
	if src, ok := dl["source_used"].(string); ok {
		res["download_source"] = src
	}
	return res, nil
}

// extractZipCtx 是 ExtractZip 的可取消版本,按已解压字节上报进度。
func extractZipCtx(ctx context.Context, zipPath, destDir string, onProgress DownloadProgress) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	var total int64
	for _, f := range zr.File {
		total += int64(f.UncompressedSize64)
	}
	var written int64
	buf := make([]byte, 256*1024)
	lastTick := time.Now()
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		target := filepath.Join(destDir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(destDir)+string(os.PathSeparator)) && filepath.Clean(target) != filepath.Clean(destDir) {
			return fmt.Errorf("非法 zip 路径: %s", f.Name)
		}
		mode := f.Mode()
		if mode&0o111 != 0 {
			mode = 0o755
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, mode|0o700)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			rc.Close()
			return err
		}
		for {
			n, rerr := rc.Read(buf)
			if n > 0 {
				if _, werr := out.Write(buf[:n]); werr != nil {
					rc.Close()
					out.Close()
					return werr
				}
				written += int64(n)
				if onProgress != nil && time.Since(lastTick) >= 150*time.Millisecond {
					onProgress(written, total)
					lastTick = time.Now()
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				rc.Close()
				out.Close()
				return rerr
			}
			if err := ctx.Err(); err != nil {
				rc.Close()
				out.Close()
				return err
			}
		}
		rc.Close()
		if err := out.Close(); err != nil {
			return err
		}
	}
	if onProgress != nil {
		onProgress(written, total)
	}
	return nil
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
