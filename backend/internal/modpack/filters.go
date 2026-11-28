package modpack

// 本文件实现整合包转换的「客户端模组过滤」四层判定,对应设置页的
// ModpackConverter.FilterHashModrinth / FilterMixin / FilterMcmod / FilterCommunityDb + CommunityDbUrl。
//
// 四层叠加判定(先命中的层胜出),优先级 hash+Modrinth > Mixin > MCmod > 社区数据库,
// 开关关闭的层直接跳过;判定为客户端专属的 jar 移到 <服务器目录>/client-mods/ 并逐条打日志。

import (
	"archive/zip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// modrinthAPIBase 可被测试替换(modrinth 官方 API 前缀)。
var modrinthAPIBase = "https://api.modrinth.com/v2"

// mcmodSearchBase 可被测试替换(mcmod.cn 站内搜索)。
var mcmodSearchBase = "https://search.mcmod.cn/s"

// 判定结果的三种取值(与桌面端一致)。
const (
	verdictUnknown = 0
	verdictClient  = 1
	verdictServer  = 2
)

// jarMeta 一个 jar 的判定素材(等价桌面端 extractJarMeta)。
type jarMeta struct {
	path       string
	fileName   string
	modID      string
	hasMixin   bool
	mixinSrv   bool
	mixinCom   bool
	mixinCli   bool
	mixinRatio float64
}

// clientNamespaces 客户端专属类命名空间。
var clientNamespaces = []string{
	"net/minecraft/client", "net/optifine", "shadersmod",
	"net/coderbot/iris", "net/irisshaders/iris", "me/jellysquid",
}

// filterSummary 是一次过滤的可读结果(写进转换日志)。
type filterSummary struct {
	scanned int
	moved   int
	kept    int
	layers  []string
}

// filterClientMods 按开关执行四层判定,把客户端专属模组移到 client-mods/。
// logf 为转换日志回调(会出现在任务中心/转换日志里)。
func (o convertOptions) filterClientMods(ctx context.Context, serverDir string,
	logf func(string, ...any)) filterSummary {
	sum := filterSummary{}
	modsDir := filepath.Join(serverDir, "mods")
	entries, err := os.ReadDir(modsDir)
	if err != nil {
		return sum
	}
	var jars []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".jar") {
			continue
		}
		jars = append(jars, filepath.Join(modsDir, e.Name()))
	}
	sum.scanned = len(jars)
	if len(jars) == 0 {
		return sum
	}
	if o.filterHashModrinth {
		sum.layers = append(sum.layers, "哈希+Modrinth")
	}
	if o.filterMixin {
		sum.layers = append(sum.layers, "Mixin 分析")
	}
	if o.filterMcmod {
		sum.layers = append(sum.layers, "MCmod")
	}
	if o.filterCommunityDb {
		if o.communityDbURL == "" {
			// 开关打开但没配 URL:明确说明这一层被跳过。
			logf("客户端模组过滤:社区数据库开关已开启,但「社区数据库地址」为空,该层跳过")
		} else {
			sum.layers = append(sum.layers, "社区数据库")
		}
	}
	if len(sum.layers) == 0 {
		// 四层全关:只有下载阶段的 env 过滤生效。
		logf("客户端模组过滤:哈希/Mixin/MCmod/社区数据库四项判定均已关闭,本步跳过(仅按整合包声明的运行环境过滤)")
		return sum
	}
	logf("客户端模组过滤: 启用判定层 %s", strings.Join(sum.layers, " > "))

	metas := make([]jarMeta, len(jars))
	for i, j := range jars {
		metas[i] = extractJarMeta(j)
	}
	verdicts := make([]int, len(jars))
	reasons := make([]string, len(jars))

	if o.filterHashModrinth {
		// 4 路并发(网络等待为主)。
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i := range jars {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				v, why := verdictHashModrinth(ctx, jars[i])
				if v != verdictUnknown {
					verdicts[i], reasons[i] = v, why
				}
			}(i)
		}
		wg.Wait()
		if ctx.Err() != nil {
			return sum
		}
	}
	if o.filterMixin {
		for i := range jars {
			if verdicts[i] != verdictUnknown {
				continue
			}
			if v, why := verdictMixin(&metas[i]); v != verdictUnknown {
				verdicts[i], reasons[i] = v, why
			}
		}
	}
	if o.filterMcmod {
		for i := range jars {
			if ctx.Err() != nil {
				return sum
			}
			if verdicts[i] != verdictUnknown {
				continue
			}
			if v, why := verdictMcmod(ctx, metas[i].modID); v != verdictUnknown {
				verdicts[i], reasons[i] = v, why
			}
		}
	}
	if o.filterCommunityDb && o.communityDbURL != "" {
		var ids []string
		for i := range jars {
			if verdicts[i] == verdictUnknown && metas[i].modID != "" {
				ids = append(ids, metas[i].modID)
			}
		}
		db := queryCommunityDb(ctx, o.communityDbURL, ids, logf)
		for i := range jars {
			if verdicts[i] != verdictUnknown {
				continue
			}
			if isClient, ok := db[metas[i].modID]; ok && isClient {
				verdicts[i] = verdictClient
				reasons[i] = "社区数据库判定为客户端专属"
			}
		}
	}

	clientDir := filepath.Join(serverDir, "client-mods")
	for i := range jars {
		if ctx.Err() != nil {
			return sum
		}
		if verdicts[i] != verdictClient {
			sum.kept++
			continue
		}
		if sum.moved == 0 {
			_ = os.MkdirAll(clientDir, 0o755)
		}
		dest := filepath.Join(clientDir, metas[i].fileName)
		if err := os.Rename(jars[i], dest); err != nil {
			// 跨设备/权限问题时退回复制+删除。
			if cpErr := copyFile(jars[i], dest); cpErr != nil {
				logf("警告: 客户端模组移出失败 %s: %v", metas[i].fileName, cpErr)
				sum.kept++
				continue
			}
			_ = os.Remove(jars[i])
		}
		logf("移出客户端模组: %s(依据: %s)", metas[i].fileName, reasons[i])
		sum.moved++
	}
	logf("客户端模组过滤完成: 扫描 %d 个,移出 %d 个到 client-mods/,保留 %d 个",
		sum.scanned, sum.moved, sum.kept)
	return sum
}

// extractJarMeta 读取 jar 里的 modId 与 mixin 配置。
func extractJarMeta(jarPath string) jarMeta {
	meta := jarMeta{path: jarPath, fileName: filepath.Base(jarPath)}
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return meta
	}
	defer zr.Close()
	var mixinEntries []string
	for _, f := range zr.File {
		switch {
		case f.Name == "fabric.mod.json":
			if b, err := readZipEntry(f); err == nil {
				var doc struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(b, &doc) == nil {
					meta.modID = doc.ID
				}
			}
		case f.Name == "META-INF/mods.toml" || f.Name == "META-INF/neoforge.mods.toml":
			if meta.modID == "" {
				if b, err := readZipEntry(f); err == nil {
					meta.modID = firstModIDFromToml(string(b))
				}
			}
		}
		if strings.HasPrefix(f.Name, "META-INF/") && strings.HasSuffix(strings.ToLower(f.Name), ".mixins.json") {
			mixinEntries = append(mixinEntries, f.Name)
		}
	}
	var classes []string
	for _, name := range mixinEntries {
		f, err := zr.Open(name)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(f, 4<<20))
		f.Close()
		var mx struct {
			Server []string `json:"server"`
			Common []string `json:"mixins"`
			Client []string `json:"client"`
		}
		if json.Unmarshal(b, &mx) != nil {
			continue
		}
		meta.hasMixin = true
		if len(mx.Server) > 0 {
			meta.mixinSrv = true
		}
		if len(mx.Common) > 0 {
			meta.mixinCom = true
		}
		if len(mx.Client) > 0 {
			meta.mixinCli = true
		}
		classes = append(classes, mx.Server...)
		classes = append(classes, mx.Common...)
		classes = append(classes, mx.Client...)
	}
	if len(classes) > 0 {
		clientCount := 0
		for _, c := range classes {
			if isClientNamespace(c) {
				clientCount++
			}
		}
		meta.mixinRatio = float64(clientCount) / float64(len(classes))
	}
	return meta
}

var tomlModIDRe = regexp.MustCompile(`(?m)^\s*modId\s*=\s*"([^"]+)"`)

// firstModIDFromToml 取 mods.toml 里第一个 modId。
func firstModIDFromToml(toml string) string {
	if m := tomlModIDRe.FindStringSubmatch(toml); m != nil {
		return m[1]
	}
	return ""
}

func isClientNamespace(className string) bool {
	n := strings.ReplaceAll(className, ".", "/")
	for _, ns := range clientNamespaces {
		if strings.HasPrefix(n, ns) {
			return true
		}
	}
	return false
}

// verdictHashModrinth 用文件 sha1 查 Modrinth,判定是否客户端专属。
func verdictHashModrinth(ctx context.Context, jarPath string) (int, string) {
	sum, err := fileSHA1(jarPath)
	if err != nil || sum == "" {
		return verdictUnknown, ""
	}
	var vf struct {
		ProjectID string `json:"project_id"`
	}
	if !getJSON(ctx, modrinthAPIBase+"/version_file/"+sum+"?algorithm=sha1", &vf) || vf.ProjectID == "" {
		return verdictUnknown, ""
	}
	// 限速,避免连续两次请求被 Modrinth 限流。
	select {
	case <-time.After(200 * time.Millisecond):
	case <-ctx.Done():
		return verdictUnknown, ""
	}
	var project struct {
		ClientSide string `json:"client_side"`
		ServerSide string `json:"server_side"`
	}
	if !getJSON(ctx, modrinthAPIBase+"/project/"+vf.ProjectID, &project) {
		return verdictUnknown, ""
	}
	if project.ClientSide == "required" && project.ServerSide == "unsupported" {
		return verdictClient, "Modrinth: client_side=required 且 server_side=unsupported"
	}
	return verdictServer, "Modrinth: 服务端可用(client_side=" + project.ClientSide + ")"
}

// verdictMixin 用 mixin 配置判定。
func verdictMixin(meta *jarMeta) (int, string) {
	if !meta.hasMixin {
		return verdictUnknown, ""
	}
	if meta.mixinSrv || meta.mixinCom {
		return verdictServer, "Mixin: 含 server/common 段"
	}
	if meta.mixinCli {
		return verdictClient, "Mixin: 只有 client 段"
	}
	if meta.mixinRatio >= 0.8 {
		return verdictClient, fmt.Sprintf("Mixin: %.0f%% 的注入类在客户端命名空间", meta.mixinRatio*100)
	}
	return verdictUnknown, ""
}

// verdictMcmod 用 mcmod.cn 的「运行环境」判定。
func verdictMcmod(ctx context.Context, modID string) (int, string) {
	if modID == "" {
		return verdictUnknown, ""
	}
	body, ok := getString(ctx, mcmodSearchBase+"?key="+url.QueryEscape(modID))
	if !ok {
		return verdictUnknown, ""
	}
	detail := ""
	for _, marker := range []string{"/class/", "/item/"} {
		pos := strings.Index(body, marker)
		if pos < 0 {
			continue
		}
		start := pos
		if href := strings.LastIndex(body[:pos], `href="`); href >= 0 {
			start = href + 6
		}
		end := strings.Index(body[start:], `"`)
		if end < 0 {
			continue
		}
		detail = body[start : start+end]
		break
	}
	if detail == "" {
		return verdictUnknown, ""
	}
	if !strings.HasPrefix(detail, "http") {
		detail = "https://www.mcmod.cn" + detail
	}
	page, ok := getString(ctx, detail)
	if !ok {
		return verdictUnknown, ""
	}
	pos := strings.Index(page, "运行环境")
	if pos < 0 {
		return verdictUnknown, ""
	}
	win := page[pos:]
	if len(win) > 2048 {
		win = win[:2048]
	}
	hasClient := strings.Contains(win, "客户端")
	hasServer := strings.Contains(win, "服务端")
	if hasClient && !hasServer {
		return verdictClient, "MCmod: 运行环境只标注客户端"
	}
	return verdictUnknown, ""
}

// queryCommunityDb 批量查询社区客户端模组数据库:POST {"modids":[...]},
// 响应 {modId: bool}(true = 客户端专属);失败静默跳过。
func queryCommunityDb(ctx context.Context, dbURL string, modIDs []string, logf func(string, ...any)) map[string]bool {
	out := map[string]bool{}
	if dbURL == "" || len(modIDs) == 0 {
		return out
	}
	body, _ := json.Marshal(map[string]any{"modids": modIDs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dbURL, strings.NewReader(string(body)))
	if err != nil {
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (modpack)")
	resp, err := client.Do(req)
	if err != nil {
		logf("警告: 社区数据库查询失败(%v),该层跳过", err)
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logf("警告: 社区数据库返回 HTTP %d,该层跳过", resp.StatusCode)
		return out
	}
	var doc map[string]any
	if json.NewDecoder(resp.Body).Decode(&doc) != nil {
		logf("警告: 社区数据库响应解析失败,该层跳过")
		return out
	}
	for _, id := range modIDs {
		if v, ok := doc[id].(bool); ok {
			out[id] = v
		}
	}
	config.Debugf("社区数据库返回 %d 条判定(查询 %d 个 modId)", len(out), len(modIDs))
	return out
}

// fileSHA1 计算文件 sha1(十六进制小写)。
func fileSHA1(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readZipEntry(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 4<<20))
}

func getJSON(ctx context.Context, url string, out any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (modpack)")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	return json.NewDecoder(resp.Body).Decode(out) == nil
}

func getString(ctx context.Context, url string) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0 (modpack)")
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", false
	}
	return string(b), true
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
