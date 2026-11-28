// Package updater 检查启动器自身更新(发行版仓库的 Releases)。
//
// 更新源固定为 version 包指定的 Gitee 仓库。私有仓库可使用服务器上的专用令牌文件。
// 见 version.DefaultUpdateBase / version.DefaultUpdateRepo 与 resolveSource。
//
// 历史配置键 Other.updateBase / Other.updateRepo / Other.updateToken 仍保留在配置文件里
// (不读、不改、不删):本包**一律不读**它们 —— 用户不再需要、也无法通过配置换源。
//
// 更新源访问不到时,Check 返回的 Error 是一句**可读的中文原因**(界面直接展示它),
// 不会把"已是最新"或裸 404 丢给用户。
package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

type Asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// SHA256 是附件(发行包)的摘要,来自发行仓库里的清单(releases/latest.json)。
	// 为空表示清单没给,此时按既有规则去取 <附件名>.sha256 校验文件。
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type Result struct {
	OK         bool    `json:"ok"`
	Current    string  `json:"current"`
	Latest     string  `json:"latest"`
	HasUpdate  bool    `json:"has_update"`
	Repo       string  `json:"repo"`
	Source     string  `json:"source,omitempty"` // 更新源站点
	ReleaseURL string  `json:"release_url,omitempty"`
	Assets     []Asset `json:"assets,omitempty"`
	Error      string  `json:"error,omitempty"`
	// Via 说明这个结果是哪条通道给出的:manifest(仓库内清单)/ gitee-api / github-api。
	// 只用于排障与界面提示,不参与判断。
	Via string `json:"via,omitempty"`
	// PublishedAt 是清单里写的发行日期(仅清单通道有;API 不返回时留空)。
	PublishedAt string `json:"published_at,omitempty"`
	// Builtin 说明这次检查用的是**程序内置**的更新源(不读任何配置项)。
	//
	// 它**不是写死的 true**:由 builtinSourceInUse 依据真实状态推导(没有注入替身、
	// 且结果逐字段等于内置常量)。正常运行时为 true;一旦源不再是内置的(有替身
	// 注入 / 常量被改 / 配置真的生效),它就如实变成 false。
	Builtin bool `json:"builtin"`
}

// ---- 更新源解析(内置,写死在代码里) ----

type source struct {
	Kind string // gitee / github
	Base string // 站点地址,无尾斜杠
	Repo string // owner/name
}

// sourceOverride 仅供本包单元测试注入一个"假更新源"(指向 httptest 服务器),
// 手法与 selfExePath 一致:生产代码从不给它赋值,恒为 nil。
var sourceOverride *source

// resolveSource 返回本次要用的更新源 —— 永远是内置的那一个。
//
// 说明:这里**不读** Other.updateBase / updateRepo / updateToken(见包注释)。
// 格式自检:内置常量被误改时必须立刻暴露成可读错误,而不是拼出一个打不通的地址。
func resolveSource() (source, error) {
	base := strings.TrimRight(strings.TrimSpace(version.DefaultUpdateBase), "/")
	repo := strings.Trim(strings.TrimSpace(version.DefaultUpdateRepo), "/")

	if repo == "" || repo == "." || repo == ".." || strings.Count(repo, "/") != 1 ||
		strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		return source{}, fmt.Errorf("内置更新源仓库「%s」无效:应当形如 owner/仓库名", version.DefaultUpdateRepo)
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return source{}, fmt.Errorf("内置更新源地址「%s」无效:必须以 http:// 或 https:// 开头", version.DefaultUpdateBase)
	}
	src := source{Base: base, Repo: repo, Kind: sourceKind(base)}
	return src, nil
}

// sourceKind 判断站点按哪套 API 走:只有 GitHub 是特例(API 路径不同),
// 其余一律按 Gitee 的 v5 API(与桌面版 CCGSL 一致,也兼容自建 Gitea/镜像站)。
func sourceKind(base string) string {
	if strings.Contains(strings.ToLower(base), "github") {
		return "github"
	}
	return "gitee"
}

// builtinSource 是 resolveSource 去掉错误分支的版本,供界面/接口展示内置源用
// (常量合法时不会失败;真失败了也在 Check 里如实报错)。
func builtinSource() source {
	src, err := resolveSource()
	if err != nil {
		return source{Kind: sourceKind(version.DefaultUpdateBase), Base: version.DefaultUpdateBase, Repo: version.DefaultUpdateRepo}
	}
	return src
}

// BuiltinSourceLabel 返回内置更新源的一行展示文字(设置页只读展示用),
// 形如 “gitee.com/shanghai-xinchuang-and-network/ccgsl-for-linux”。
//
// 去掉协议前缀:整串由 version 里的常量拼出来,界面文字与实际请求的地址**不可能不一致**。
func BuiltinSourceLabel() string {
	src := builtinSource()
	return strings.TrimPrefix(strings.TrimPrefix(src.Base, "https://"), "http://") + "/" + src.Repo
}

// currentSource 是 Check 实际使用的更新源:生产恒为内置源,单元测试可注入替身。
func currentSource() (source, error) {
	if o := sourceOverride; o != nil {
		return *o, nil
	}
	return resolveSource()
}

// builtinSourceInUse 报告一次检查是不是真的走了**内置**源 —— 它是 Result.Builtin 的唯一来源。
//
// 判定全部依据真实状态,没有写死的常量:
//   - 本次解析没有使用测试替身(sourceOverride,生产恒为 nil);
//   - 解析成功,且结果的站点/仓库逐字段等于内置常量 —— 常量被改、或被任何外部输入
//     (配置 / 环境变量)带偏时,这个字段会立刻如实变成 false。
func builtinSourceInUse(src source, resolveErr error) bool {
	if resolveErr != nil || sourceOverride != nil {
		return false
	}
	return src.Base == version.DefaultUpdateBase && src.Repo == version.DefaultUpdateRepo
}

// Check 查询更新源上的 releases 并与当前版本比较。
//
// 更新源是内置的(见包注释与 resolveSource):用户配置不了,所以这里没有
// "未配置更新源"这种状态 —— 唯一的失败模式是**读不到**。
//
// 两条通道都会尝试(并行,耗时取决于慢的那条):
//
//  1. **清单通道**读取 releases/latest.json。发行清单包含附件的 SHA-256。
//  2. **API 通道**:{base}/api/v5/repos/{repo}/releases(Gitee)或 GitHub REST。
//
// 内置 Gitee 以实际发布的发行版和附件为准，同版本清单用于补充 SHA-256。
// 其他来源两条通道都可用时的取舍:
//   - 版本号不同 → 取**较新**的那条(避免清单忘了更新导致少报新版本);
//   - 版本号相同 → 用清单(它带 sha256 摘要,校验链更强);
//   - 只有一条可用 → 就用那一条。
//
// 两条都失败才报错,且错误文案里两条通道的原因都写清楚(界面直接展示这段话)。
//
// 任何失败都返回 OK=false + 一句可读的中文 Error(界面只展示这句话),
// 且 Latest 留空 —— 绝不能在最前面就把 Latest 填成当前版本,那样界面会谎报
// "已是最新版本"。
func Check(ctx context.Context) Result {
	out := Result{OK: true, Current: version.Version}
	src, err := currentSource()
	// Builtin 从**真实状态**推导(见 builtinSourceInUse),不是写死的常量:
	// 源一旦不再是内置常量(注入替身 / 常量被改 / 配置真的生效),这里就是 false。
	out.Builtin = builtinSourceInUse(src, err)
	if err != nil {
		out.OK, out.Error = false, "检查更新失败: "+err.Error()
		return out
	}
	out.Repo, out.Source = src.Repo, src.Base

	// 两条通道并行:清单失败不该等 API 慢超时,API 403 也不该拖慢清单。
	manCh := make(chan chanOutcome, 1)
	go func() {
		res, ok, why := manifestChannel(ctx, src, out)
		manCh <- chanOutcome{res: res, ok: ok, why: why}
	}()
	api := apiChannel(ctx, src, out)
	man := <-manCh
	if builtinGiteeSource(src) {
		// Git 镜像会先收到清单，发行附件由 Gitee Release 独立发布。
		// 用已发布的附件判定可下载版本，同版本清单只用于补充校验值。
		if !api.ok {
			out.OK, out.Error = false, api.why
			return out
		}
		if man.ok && man.res.Latest == api.res.Latest {
			for i, asset := range api.res.Assets {
				for _, listed := range man.res.Assets {
					if asset.Name == listed.Name {
						api.res.Assets[i].SHA256 = listed.SHA256
						if listed.Size > 0 {
							api.res.Assets[i].Size = listed.Size
						}
						break
					}
				}
			}
			api.res.PublishedAt = man.res.PublishedAt
		}
		return api.res
	}

	if man.ok && api.ok {
		// 版本号较新者优先;版本相同(含都是当前版本)时用清单。
		if SemverLess(man.res.Latest, api.res.Latest) {
			return api.res
		}
		return man.res
	}
	if man.ok {
		return man.res
	}
	if api.ok {
		return api.res
	}
	out.OK, out.Latest = false, ""
	out.Error = fmt.Sprintf("检查更新失败: 更新源 %s/%s 的两条通道都读不到。发行清单:%s;releases 接口:%s。"+
		"先确认本机能访问 %s(代理/防火墙);若接口只是匿名访问被限流(HTTP 403),只要仓库里的 %s 保持最新,"+
		"更新检查仍可正常使用",
		src.Base, src.Repo, trimErrPrefix(man.why), trimErrPrefix(api.why), src.Base, manifestPath)
	return out
}

type chanOutcome struct {
	res Result
	ok  bool   // 这条通道是否给出了可用的结果
	why string // 不可用原因(可读,已带「检查更新失败: 」前缀或本身就是一句中文)
}

// trimErrPrefix 去掉 describeSourceError 给出的统一前缀,便于把多条通道的原因拼进一句话。
func trimErrPrefix(s string) string {
	return strings.TrimPrefix(s, "检查更新失败: ")
}

// apiChannel 走发行源的 releases API(Gitee v5 / GitHub REST)。
func apiChannel(ctx context.Context, src source, base Result) chanOutcome {
	var res Result
	if src.Kind == "gitee" {
		res = checkGitee(ctx, src, base)
		res.Via = "gitee-api"
	} else {
		res = checkGitHub(ctx, src, base)
		res.Via = "github-api"
	}
	if res.OK {
		// 与清单通道同一道收尾:必须真的带 Linux 发行包才算检出更新。
		// 这里再跑一遍是必要的 —— checkGitee 在"列表拿到了、详情拿不到"时会带着空附件列表
		// 提前返回(那时并没有经过 finishCheck),那种结果会把一个装不上的版本号报成"发现新版本"。
		res = finishCheck(src, res)
	}
	if !res.OK {
		if res.Error == "" {
			res.Error = fmt.Sprintf("检查更新失败: 更新源 %s/%s 没有给出可用的发行版信息", src.Base, src.Repo)
		}
		return chanOutcome{res: res, ok: false, why: res.Error}
	}
	return chanOutcome{res: res, ok: true}
}

// httpGet 读取发行接口并返回状态码与响应体。
func httpGet(ctx context.Context, url string) (int, []byte, error) {
	return httpRequest(ctx, http.MethodGet, url, 15*time.Second, "application/vnd.github+json")
}

// httpRequest 是 httpGet / 清单请求共用的实现(timeout 与 Accept 由调用方给)。
func httpRequest(ctx context.Context, method, url string, timeout time.Duration, accept string) (int, []byte, error) {
	req, err := newUpdateRequest(ctx, method, url)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", accept)
	resp, err := newUpdateClient(timeout).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, nil
}

// describeSourceError 把"更新源拿不到数据"翻译成用户能照着做的中文提示。
//
// 私有 GitHub 仓库可由有权限的账号登录查看发行版。
func describeSourceError(src source, status int, err error) string {
	if err != nil {
		return fmt.Sprintf("检查更新失败: 无法连接更新源 %s(请检查本机网络/代理是否可用): %v", src.Base, err)
	}
	switch {
	case builtinGiteeSource(src) && (status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound):
		return fmt.Sprintf("检查更新失败: 私有 Gitee 更新源返回 HTTP %d。请确认服务器已通过 %s 配置有仓库读取权限的令牌，且 Gitee 已发布 Linux 发行包", status, giteeUpdateTokenFileEnv)
	case src.Kind == "github" && (status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound):
		return fmt.Sprintf("检查更新失败: GitHub 匿名访问返回 HTTP %d。请用有仓库访问权限的 GitHub 账号登录 %s/%s/releases，下载 Linux 安装包后核对 SHA-256",
			status, src.Base, src.Repo)
	case status == http.StatusNotFound:
		return fmt.Sprintf("检查更新失败: 内置更新源上没有可访问的发行仓库(HTTP 404:%s/%s)。"+
			"仓库不存在、未公开发布 releases,或它是私有仓库而当前没有访问凭据。"+
			"更新源写死在程序里、界面上改不了,请到反馈页报告这一问题",
			src.Base, src.Repo)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// Gitee 会按**出口 IP** 对匿名 /api/v5 请求做风控(部分网络回 403
		// `403 Forbidden (Rate Limit Exceeded)`,与 UA/请求头无关),所以不能说"换源"或
		// "填令牌"(内置源不给令牌、用户也改不了),要说清这条接口被限流、还有一条
		// 不经过它的清单通道。
		return fmt.Sprintf("检查更新失败: 更新源拒绝访问(HTTP %d)。"+
			"Gitee 的匿名 releases 接口会按出口 IP 风控(与 UA、请求头无关),"+
			"本机当前网络被限流了;检查更新还有一条不经过这个接口的清单通道(%s),"+
			"清单可用时这条接口被限流不影响检查更新 —— "+
			"若两条通道都失败,请检查本机网络/代理,或到反馈页报告",
			status, manifestPath)
	case status == http.StatusTooManyRequests:
		return fmt.Sprintf("检查更新失败: 更新源请求过于频繁(HTTP 429),请稍后重试(%s)", src.Base)
	case status >= 500:
		return fmt.Sprintf("检查更新失败: 更新源服务故障(HTTP %d),请稍后重试", status)
	default:
		return fmt.Sprintf("检查更新失败: 更新源返回 HTTP %d(%s/%s)", status, src.Base, src.Repo)
	}
}

// checkGitee 走 Gitee 的 v5 API:
//
//	GET {base}/api/v5/repos/{owner}/{repo}/releases?per_page=100&page=1
//	GET {base}/api/v5/repos/{owner}/{repo}/releases/{id}   → 取附件
func checkGitee(ctx context.Context, src source, out Result) Result {
	listURL := fmt.Sprintf("%s/api/v5/repos/%s/releases?per_page=100&page=1", src.Base, src.Repo)
	status, body, err := httpGet(ctx, listURL)
	if err != nil || status != http.StatusOK {
		out.OK, out.Error = false, describeSourceError(src, status, err)
		return out
	}
	var list []struct {
		ID      int64  `json:"id"`
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		out.OK, out.Error = false, fmt.Sprintf("检查更新失败: 更新源返回的数据无法解析(不是预期的 releases 列表),"+
			"内置更新源 %s/%s 可能不是发行版仓库(这是程序缺陷,请到反馈页报告)", src.Base, src.Repo)
		return out
	}
	if len(list) == 0 {
		out.OK, out.Error = false, fmt.Sprintf("检查更新失败: 发行版仓库 %s/%s 还没有发布任何版本",
			src.Base, src.Repo)
		return out
	}
	bestTag, releaseTag, bestID := "", "", int64(0)
	for _, r := range list {
		tag := normTag(r.TagName)
		if tag == "" {
			continue
		}
		// 归一化后再比(去掉 v 前缀),避免 "v1.3" 与 "1.2" 被当成 0.0 比较。
		if bestTag == "" || SemverLess(bestTag, tag) {
			bestTag, releaseTag, bestID = tag, r.TagName, r.ID
		}
	}
	if bestTag == "" {
		out.OK, out.Error = false, "检查更新失败: 更新源的发行版列表里没有可识别的版本号"
		return out
	}
	out.Latest = bestTag
	out.HasUpdate = SemverLess(out.Current, out.Latest)

	// 附件要按发行版 id 取详情(Gitee 的列表接口不带 assets)。
	detailURL := fmt.Sprintf("%s/api/v5/repos/%s/releases/%d", src.Base, src.Repo, bestID)
	status, body, err = httpGet(ctx, detailURL)
	if err != nil || status != http.StatusOK {
		// 版本号已经拿到了,详情拿不到不影响"有没有更新"的判断,只是没法自动下载;
		// 不把 Error 写出去(否则界面会把一次成功的检查显示成失败)。
		return out
	}
	var detail struct {
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name        string `json:"name"`
			DownloadURL string `json:"browser_download_url"`
			URL         string `json:"url"`
			Size        int64  `json:"size"`
		} `json:"assets"`
	}
	if json.Unmarshal(body, &detail) != nil {
		out.OK, out.Error = false, fmt.Sprintf("检查更新失败: 更新源返回的发行版详情无法解析(%s/%s 的 %s)",
			src.Base, src.Repo, bestTag)
		return out
	}
	out.ReleaseURL = detail.HTMLURL
	if builtinGiteeSource(src) {
		out.ReleaseURL = fmt.Sprintf("%s/%s/releases/tag/%s", src.Base, src.Repo, url.PathEscape(releaseTag))
	}
	for _, a := range detail.Assets {
		assetURL := a.DownloadURL
		if assetURL == "" {
			assetURL = a.URL
		}
		if builtinGiteeSource(src) && assetURL != "" {
			assetURL = downloadURL(src, releaseTag, a.Name)
		}
		out.Assets = append(out.Assets, Asset{Name: a.Name, URL: assetURL, Size: a.Size})
	}
	return finishCheck(src, out)
}

// normTag 去掉版本号前缀(如 v1.2.1 → 1.2.1)与首尾空白。
func normTag(tag string) string {
	t := strings.TrimSpace(tag)
	t = strings.TrimPrefix(t, "v")
	t = strings.TrimPrefix(t, "V")
	return strings.TrimSpace(t)
}

// checkGitHub 通过 GitHub Releases API 匿名获取发行版和附件。
func checkGitHub(ctx context.Context, src source, out Result) Result {
	apiBase := "https://api.github.com"
	status, body, err := httpGet(ctx, fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, src.Repo))
	if err != nil || status != http.StatusOK {
		out.OK, out.Error = false, describeSourceError(src, status, err)
		return out
	}
	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		out.OK, out.Error = false, "检查更新失败: 更新源返回的数据无法解析"
		return out
	}
	out.Latest = normTag(rel.TagName)
	out.ReleaseURL = rel.HTMLURL
	for _, a := range rel.Assets {
		out.Assets = append(out.Assets, Asset{Name: a.Name, URL: a.URL, Size: a.Size})
	}
	if out.Latest == "" {
		out.OK, out.Error = false, fmt.Sprintf("检查更新失败: 更新源 %s 的最新发行版没有版本号(tag)",
			src.Repo)
		return out
	}
	return finishCheck(src, out)
}

// looksLikeLinuxBundle 判断附件名是不是 Linux 版发行包(tar.gz 归档)。
//
// 显式排掉同名校验文件(如 ccgsl-linux-9.9.9.tar.gz.sha256),否则"退化匹配"会把
// 几十字节的校验文件当成发行包;只认 ccgsl-linux 前缀,Windows 包(CCGSL-<版本>-x64.zip)不选。
func looksLikeLinuxBundle(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	for _, skip := range []string{".sha256", ".sha1", ".md5", ".asc", ".sig", ".txt", ".json"} {
		if strings.HasSuffix(n, skip) {
			return false
		}
	}
	if !strings.HasPrefix(n, "ccgsl-linux") {
		return false
	}
	return strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tgz")
}

// linuxAsset 从附件里挑出 Linux 版发行包(与 Apply 用同一套规则)。优先级:
//  1. 约定名 ccgsl-linux-<版本>.tar.gz;
//  2. 版本号对得上、但命名带 v 前缀或平台后缀的(tag 是 v9.9.9 而附件叫
//     ccgsl-linux-v9.9.9.tar.gz,或 Makefile 的 dist 产出 ccgsl-linux-<版本>-linux-x64.tar.gz);
//  3. 任何以 ccgsl-linux 开头、看起来像发行包的附件;
//  4. 裸二进制 ccgsl-linux(无扩展名)。
func linuxAsset(assets []Asset, wantVersion string) (Asset, bool) {
	if wantVersion != "" {
		want := "ccgsl-linux-" + wantVersion + ".tar.gz"
		for _, a := range assets {
			if a.Name == want && a.URL != "" {
				return a, true
			}
		}
		for _, a := range assets {
			if a.URL != "" && looksLikeLinuxBundle(a.Name) && strings.Contains(a.Name, wantVersion) {
				return a, true
			}
		}
	}
	for _, a := range assets {
		if a.URL != "" && looksLikeLinuxBundle(a.Name) {
			return a, true
		}
	}
	for _, a := range assets {
		if a.URL != "" && strings.EqualFold(strings.TrimSpace(a.Name), "ccgsl-linux") {
			return a, true
		}
	}
	return Asset{}, false
}

// finishCheck 在拿到版本号与附件后收尾:先确认这个发行版**确实带 Linux 发行包**,
// 再比较版本号。
//
// 卡这一道是必要的:只看版本号的话,Linux 版会把 Windows 发行仓库里的
// 桌面版版本号当成自己的"最新版本"报给用户,甚至让「立即更新」去下载一个 Windows 包。
func finishCheck(src source, out Result) Result {
	asset, ok := linuxAsset(out.Assets, out.Latest)
	if !ok {
		out.OK, out.HasUpdate = false, false
		out.Error = fmt.Sprintf("检查更新失败: 更新源 %s/%s 的最新发行版 %s 没有适用于 Linux 版的发行包"+
			"(只找到:%s)。Linux 版需要名为 ccgsl-linux-%s.tar.gz 的附件(也接受 ccgsl-linux 开头、"+
			"名字里带这个版本号的 tar.gz,例如 ccgsl-linux-%s-linux-x64.tar.gz)。"+
			"更新源是内置的、界面上改不了;这是发行方漏了附件,请到反馈页报告",
			src.Base, src.Repo, out.Latest, assetNames(out.Assets, 4), out.Latest, out.Latest)
		out.Latest = ""
		return out
	}
	_ = asset
	out.OK = true
	out.Error = ""
	out.HasUpdate = SemverLess(out.Current, out.Latest)
	return out
}

// assetNames 把附件名拼成一句可读的话(最多 n 个,避免刷屏)。
func assetNames(assets []Asset, n int) string {
	names := make([]string, 0, len(assets))
	for _, a := range assets {
		if a.Name == "" {
			continue
		}
		names = append(names, a.Name)
	}
	if len(names) == 0 {
		return "没有任何附件"
	}
	if len(names) > n {
		names = append(names[:n], fmt.Sprintf("等 %d 个", len(names)))
	}
	return strings.Join(names, "、")
}

// SemverLess 比较形如 1.2.3 的版本号(a < b)。
func SemverLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var na, nb int
		if i < len(pa) {
			na, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			nb, _ = strconv.Atoi(pb[i])
		}
		if na != nb {
			return na < nb
		}
	}
	return false
}

// backupSuffix / newSuffix 是替换阶段的两个同目录后缀:备份与暂存文件都按
// 「规范安装路径 + 后缀」取名,不另开目录。
const (
	backupSuffix = ".old"
	newSuffix    = ".new"
)

// selfExePath 返回当前可执行文件的规范路径。
// 做成变量是为了让测试能把它指向临时文件,从而真跑一遍「下载 → 解包 → 校验 → 替换」。
var selfExePath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("无法确定当前程序路径(/proc/self/exe 读取失败): %w", err)
	}
	return canonicalExePath(exe)
}

// canonicalExePath 把 /proc/self/exe 给出的路径解析成规范路径(EvalSymlinks)。
//
// 解析失败必须报错(替换目标由这个路径拼出来):空路径会让调用方拿着 ".old" 这种相对路径去改名,
// 最终只剩一句「替换失败: rename  .old: no such file or directory」——既改不动程序,
// 也看不出原因(运行中的程序被删掉/改名后,/proc/self/exe 就是这种悬空状态)。
func canonicalExePath(exe string) (string, error) {
	if strings.TrimSpace(exe) == "" {
		return "", fmt.Errorf("无法确定当前程序路径(/proc/self/exe 解析结果为空)")
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("无法确定当前程序路径(/proc/self/exe 指向的 %q 解析失败): %w", exe, err)
	}
	return resolved, nil
}

// pendingRestartExe 判断当前进程是不是"上一轮更新后还没有重启"的旧程序。
//
// 判据:进程的 exe 路径以更新器自己的备份后缀 .old 结尾。这个后缀只可能由 Apply 的替换
// 阶段产生(规范安装路径不会带它),所以它出现在 exe 上就说明:规范路径已经是上一轮换好的
// 新版本,而本进程只是那一轮的备份 —— 即"已更新,待重启"。
// 返回规范安装路径(去掉 .old)与是否处于该状态。
func pendingRestartExe(exe string) (string, bool) {
	if !strings.HasSuffix(exe, backupSuffix) || exe == backupSuffix {
		return "", false
	}
	return strings.TrimSuffix(exe, backupSuffix), true
}

// RestartTarget 返回「重启时应当 exec 的规范可执行文件路径」,以及当前进程是否正处在
// 「已更新、尚未重启」的状态(即以 .old 备份的身份在跑)。
//
// 不能直接用 os.Executable():Apply 的替换阶段把**新**二进制放到规范路径、把**旧**二进制留在
// <规范路径>.old 上,而运行中的进程映像正是那个 .old —— exec 当前 exe 只会把旧程序又跑一遍。
// 判据与「已更新未重启就不能再更新」用的是同一份(pendingRestartExe):两处必须同进同退。
func RestartTarget() (string, bool, error) {
	exe, err := selfExePath()
	if err != nil {
		return "", false, err
	}
	if canonical, pending := pendingRestartExe(exe); pending {
		return canonical, true, nil
	}
	return exe, false, nil
}

// Apply 下载最新发行包并就地替换当前可执行文件,替换后需重启 CCGSL 生效。
// progress 会收到 0-100 的百分比与阶段文案。
func Apply(ctx context.Context, progress func(pct int, msg string)) (string, error) {
	// 先把当前进程的可执行文件定下来:解析失败要给可读原因,且这一步就能认出"上一轮更新后
	// 还没重启"的状态(那时替换目标会算错,不如在下载之前就拒绝)。
	exe, err := selfExePath()
	if err != nil {
		return "", err
	}
	if canonical, pending := pendingRestartExe(exe); pending {
		// 已更新未重启时再替换,备份与替换都会作用在 .old 上,界面却报"已更新到 x" —— 全是假的。
		// 选择拒绝并提示重启:规范路径只能靠去掉 .old 反推,反推错会写坏真实文件;而未重启
		// 就再更新本就是用户可自解的一步操作,明确拒绝不损坏任何东西。
		return "", fmt.Errorf("已更新但尚未重启:当前进程仍在运行更新前的程序(%s),"+
			"规范安装路径 %s 已经是上一轮更新换好的新版本。此时再更新只会把新版本写进备份文件、"+
			"规范路径不变(还会多出 .old.old)。请先重启 CCGSL(启动 %s),重启后再更新",
			exe, canonical, canonical)
	}
	res := Check(ctx)
	if !res.OK {
		return "", fmt.Errorf("%s", res.Error)
	}
	if !res.HasUpdate {
		return "", fmt.Errorf("已是最新版本(%s)", res.Current)
	}
	asset, ok := linuxAsset(res.Assets, res.Latest)
	if !ok {
		return "", fmt.Errorf("最新版本 %s 没有可用的 Linux 发行包(%s 里需要一个名为 ccgsl-linux-%s.tar.gz"+
			" 或 ccgsl-linux 开头的 tar.gz 附件)", res.Latest, res.Repo, res.Latest)
	}
	assetURL, assetName := asset.URL, asset.Name
	progress(2, "正在下载 "+assetName)

	req, err := newUpdateRequest(ctx, http.MethodGet, assetURL)
	if err != nil {
		return "", err
	}
	resp, err := newUpdateClient(0).Do(req)
	if err != nil {
		return "", fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp("", "ccgsl-update-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	total := resp.ContentLength
	var got int64
	buf := make([]byte, 64*1024)
	lastPct := -1
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				tmp.Close()
				return "", werr
			}
			got += int64(n)
			if total > 0 {
				pct := int(got * 90 / total)
				if pct != lastPct {
					lastPct = pct
					progress(pct, fmt.Sprintf("已下载 %d%%", pct))
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			tmp.Close()
			return "", rerr
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if asset.Size > 0 && got != asset.Size {
		return "", fmt.Errorf("发行包大小与发行信息不一致(应为 %d 字节,实际 %d 字节);已放弃安装,当前程序保持不变", asset.Size, got)
	}

	// 校验的第一步:比下载到的**发行包本身**的摘要。
	//
	// 约定:发行包旁边放一个 <附件名>.sha256,里面是 sha256sum 的产出(即 tar.gz 的摘要),所以必须先比发行包。
	//
	// 摘要来源有两种,优先级如下:
	//
	//  0. **发行清单里写的 sha256**(releases/latest.json,见 manifest.go)——最直接:
	//     不依赖 API、也不依赖 .sha256 附件是否可达。清单里的摘要存在但不是 64 位
	//     十六进制 → 硬失败(发布方既然写了摘要,格式不对只能是清单坏了/被改过,
	//     绝不能退化成"没有校验"而放行);
	//  1. 发行包旁边同名的 <附件名>.sha256 校验文件 → 必须校验通过才安装;
	//  2. 发行方没有提供校验文件(没有地址，或该地址 404/410)→ 内置更新源拒绝安装。
	//     其他来源允许安装，完成文案标注「未校验」(见 installDoneMessage)；
	//  3. 校验文件**存在但不可用**(内容不是 sha256、空文件、取不到)→ 硬失败、拒绝安装。
	//     第 3 条是 fail-closed:校验文件的存在本身说明发布方打算提供校验,内容不合格式只能
	//     是"文件坏了/被换掉了/地址取错了",绝不允许退化成第 2 条而静默放行。
	var expected string
	unverifiedInstall := false
	digestFromManifest := false
	if d := strings.TrimSpace(asset.SHA256); d != "" {
		if !isHexDigest(d) {
			return "", fmt.Errorf("校验失败:发行清单里的发行包 SHA-256 不是 64 位十六进制(实际 %q);"+
				"已放弃安装,当前程序保持不变", preview(d, 64))
		}
		expected, digestFromManifest = strings.ToLower(d), true
	} else {
		checksumRef := checksumURL(asset, res.Assets)
		var cerr error
		expected, cerr = fetchSHA256(ctx, checksumRef)
		switch {
		case cerr == nil:
		case errors.Is(cerr, errNoChecksumFile):
			if res.Builtin {
				return "", fmt.Errorf("校验失败: 发行版没有提供 SHA-256 摘要，已放弃安装")
			}
			unverifiedInstall = true
		default:
			return "", fmt.Errorf("%w;已放弃安装,当前程序保持不变", cerr)
		}
	}
	var archiveHash string
	if expected != "" {
		if archiveHash, err = fileSHA256(tmpPath); err != nil {
			return "", err
		}
	}
	archiveOK := expected != "" && strings.EqualFold(expected, archiveHash)

	newBin := exe + newSuffix
	defer os.Remove(newBin)
	if lower := strings.ToLower(assetName); strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
		progress(92, "正在解压发行包")
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := extractBinary(tmpPath, newBin); err != nil {
			return "", err
		}
	} else {
		if err := copyFile(tmpPath, newBin); err != nil {
			return "", err
		}
	}
	if err := os.Chmod(newBin, 0o755); err != nil {
		return "", err
	}
	if !archiveOK {
		// 发行包摘要对不上(或者发布方给的是**包内二进制**的摘要):解包后再比一次,
		// 两种摘要任一相符都算通过,都不符才放弃安装。
		binHash, herr := fileSHA256(newBin)
		if herr != nil {
			return "", herr
		}
		if err := verifyChecksum(expected, archiveHash, binHash); err != nil {
			_ = os.Remove(newBin)
			if digestFromManifest {
				// 指明摘要来源:用户看到"清单里的摘要对不上"时知道该改哪个文件。
				return "", fmt.Errorf("%w(摘要来自仓库里的 %s)", err, manifestPath)
			}
			return "", err
		}
	}
	if err := validateLinuxExecutable(newBin); err != nil {
		return "", fmt.Errorf("发行包不可用于当前系统: %w;已放弃安装,当前程序保持不变", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	progress(96, "正在替换可执行文件")
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 运行中的二进制可以直接被改名(进程仍持有旧 inode),再放入新文件。
	backup := exe + backupSuffix
	if err := os.Rename(exe, backup); err != nil {
		_ = os.Remove(newBin)
		return "", fmt.Errorf("替换失败: %w", err)
	}
	if err := os.Rename(newBin, exe); err != nil {
		_ = os.Rename(backup, exe) // 回滚
		return "", fmt.Errorf("替换失败: %w", err)
	}
	progress(100, installDoneMessage(res.Latest, unverifiedInstall))
	return exe, nil
}

// installDoneMessage 是安装完成时的状态文案(界面与 GET /api/update/status 都直接展示它)。
// 发行方没有提供校验文件时必须写明「未校验」—— 不能笼统说一句"已更新到 x"让人以为校验过了。
func installDoneMessage(ver string, unverified bool) string {
	if unverified {
		return fmt.Sprintf("已更新到 %s(未校验:发行方没有提供校验文件),请重启 CCGSL", ver)
	}
	return fmt.Sprintf("已更新到 %s(已校验 SHA-256),请重启 CCGSL", ver)
}

// extractBinary 从 tar.gz 中取出名为 ccgsl-linux 的可执行文件。
func extractBinary(tarPath, dst string) error {
	f, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) != "ccgsl-linux" {
			continue
		}
		if found {
			return fmt.Errorf("发行包内有多个 ccgsl-linux,无法确定安装目标")
		}
		found = true
		out, err := os.Create(dst)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
	}
	// tar 的结尾早于 gzip 的校验尾;必须读到 gzip EOF 才能发现 CRC/长度损坏。
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return fmt.Errorf("发行包压缩校验失败: %w", err)
	}
	if found {
		return nil
	}
	return fmt.Errorf("发行包内未找到 ccgsl-linux")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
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

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// errNoChecksumFile 表示"这个发行版根本没有提供校验文件"(没有可用地址,或地址返回
// 404/410)。它是唯一允许"未校验安装"的形态,调用方要据此在状态里标注「未校验」;
// 校验文件**存在但不可用**一律返回其它错误,调用方必须硬失败。
var errNoChecksumFile = errors.New("发行方没有提供校验文件")

// fetchSHA256 取校验文件里的 sha256 摘要。
//
//   - (摘要, nil):拿到了合法摘要,可以校验;
//   - ("", errNoChecksumFile):发行方没有提供校验文件(404/410 或没有地址);
//   - ("", 其它 error):校验文件存在但不可用(空文件、内容不是 sha256、取不到)——
func fetchSHA256(ctx context.Context, url string) (string, error) {
	if url == "" {
		return "", errNoChecksumFile
	}
	req, err := newUpdateRequest(ctx, http.MethodGet, url)
	if err != nil {
		return "", err
	}
	resp, err := newUpdateClient(15 * time.Second).Do(req)
	if err != nil {
		return "", fmt.Errorf("校验文件 %s 取不到: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return "", errNoChecksumFile
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("校验文件 %s 取不到: HTTP %d", url, resp.StatusCode)
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return "", fmt.Errorf("校验文件 %s 是空文件(发行方既然给了校验文件,就不能当作「没有校验」跳过)", url)
	}
	// 校验文件里的第一个字段必须是 64 位十六进制摘要 sha256sum 的产出形如
	// "<摘要>  <文件名>",所以取首字段;不是摘要就说明这个文件不是校验文件(或已损坏)。
	if !isHexDigest(fields[0]) {
		return "", fmt.Errorf("校验文件 %s 的内容不是 sha256 摘要(首字段 %q 不是 64 位十六进制;"+
			"完整内容 %s)", url, preview(fields[0], 64), preview(strings.TrimSpace(string(b)), 120))
	}
	return strings.ToLower(fields[0]), nil
}

// preview 截断过长的文本,避免把整个响应体塞进给用户看的错误文案。
func preview(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// isHexDigest 判断 s 是不是 64 位十六进制(sha256 摘要)。
func isHexDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// checksumURL 求某个发行包对应的校验文件地址。
//
// 优先用发行版里**同名的 <附件名>.sha256 附件**(地址由仓库给出,也支持校验文件与
// 发行包不在同一个路径下的源);没有这个附件时才退化为在 URL 的**路径**末尾追加 .sha256。
// 不能直接拼 `assetURL + ".sha256"`:附件地址可能带查询串,拼接后路径仍是发行包本身。
func checksumURL(asset Asset, assets []Asset) string {
	if asset.URL == "" {
		return ""
	}
	want := asset.Name + ".sha256"
	for _, a := range assets {
		if a.Name == want && a.URL != "" {
			return a.URL
		}
	}
	u, err := url.Parse(asset.URL)
	if err != nil || u.Path == "" {
		return asset.URL + ".sha256"
	}
	u.Path += ".sha256"
	return u.String()
}

// shortHash 只取摘要前 12 位,够用户对比又不刷屏。
func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// verifyChecksum 判断发布方给出的摘要是否与"发行包(tar.gz)本身"或"包内二进制"
// 的摘要之一相符 —— 不同发布方发布的是不同对象的摘要,两种都认。
//
// expected 为空 = 发行方压根没有提供摘要(404/没有地址,见 errNoChecksumFile):
// 这种"未校验安装"由 Apply 在状态文案里标注,不算更新失败。
// 注意:"摘要存在但内容非法"不会走到这里 —— fetchSHA256 与 Apply 已把它变成硬失败。
func verifyChecksum(expected, archiveHash, binHash string) error {
	if expected == "" {
		return nil
	}
	if strings.EqualFold(expected, archiveHash) || strings.EqualFold(expected, binHash) {
		return nil
	}
	return fmt.Errorf("校验失败:发行包 SHA-256 与发布方给出的摘要不一致(摘要 %s…,发行包实际 %s…,包内二进制实际 %s…);"+
		"已放弃安装,当前程序保持不变",
		shortHash(expected), shortHash(archiveHash), shortHash(binHash))
}
