package updater

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

// ---- 清单(manifest)通道 ----
//
// 为什么需要它:Gitee 的匿名 REST API(`/api/v5/...`)在部分网络下会被 WAF 拦掉
// (`403 Forbidden (Rate Limit Exceeded)`,响应头带 BDWAF-Request-ID;按**出口 IP** 风控,
// 与 UA/请求头/协议/仓库无关);而**仓库内的原始文件**通道
// (`{base}/{owner}/{repo}/raw/{ref}/{path}`,匿名可用)不受影响。
//
// 所以更新检查**总是**先试仓库里的静态清单(releases/latest.json):版本号、附件名、
// 附件摘要都在里面,只经 raw 通道取。它与 releases API 是**并行**的两条通道,
// 取舍规则见 updater.go 的 Check:两条都可用时按版本号取较新,版本号相同才由清单胜出
// (它带 sha256 摘要),只有一条可用就用那一条。
//
// 清单是**纯数据**、只读,不含任何可执行内容;安装仍然走既有的校验链
// (附件 SHA-256 → 包内成员规则 → 必须重启),清单里的 sha256 只是把校验前移一步、
// 并且让"发行方给了摘要"这件事不依赖 API 与 .sha256 附件是否可达。

// manifestPath 是清单在发行仓库里的路径(相对仓库根)。
const manifestPath = "releases/latest.json"

// manifestSchema 是本程序认识的清单结构版本;清单里的 schema 更高时拒绝使用
// (宁可退回 API,也不要按旧结构去解释新语义的字段)。
const manifestSchema = 1

// manifestRefs 是读清单时依次尝试的 git ref:HEAD = 仓库默认分支(Gitee/GitHub 都支持),
// master 兜底给不支持 HEAD 的自建 Gitea/镜像站。
var manifestRefs = []string{"HEAD", "master"}

// manifestTimeout 是单次清单请求的上限。它比 API 的 15s 更短:两条通道并行、整体等待取
// 较慢的那条,而真实网络里 API 通常很快失败(403 立即返回),此时等待就落在清单这条上,
// 10s 比 15s 更早把可读错误交给界面(界面会一直转圈)。
const manifestTimeout = 10 * time.Second

// manifestDoc 是清单文件的结构。
//
// 未知字段被忽略(便于以后加字段);这里只解析更新检查与安装真正需要的部分。
type manifestDoc struct {
	Schema      int             `json:"schema"`
	Version     string          `json:"version"`
	Tag         string          `json:"tag"`
	PublishedAt string          `json:"published_at"`
	ReleaseURL  string          `json:"release_url"`
	Assets      []manifestAsset `json:"assets"`
}

// manifestAsset 是清单里的一个附件。提供大小时必须与实际下载字节数一致。
type manifestAsset struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// manifestURL 拼出某个 ref 下的清单地址。
//
// GitHub 的原始文件在 raw.githubusercontent.com(与 API 域名不同);其余(Gitee/自建
// Gitea/镜像)都按 `{base}/{repo}/raw/{ref}/{path}` 走 —— 这条路径会 302 到签名直链,
// 必须跟随重定向(Go 的 http.Client 默认跟随)。
func manifestURL(src source, ref string) string {
	if builtinGiteeSource(src) {
		endpoint := fmt.Sprintf("%s/api/v5/repos/%s/contents/%s", src.Base, src.Repo, manifestPath)
		if ref != "HEAD" {
			endpoint += "?ref=" + url.QueryEscape(ref)
		}
		return endpoint
	}
	if src.Kind == "github" {
		return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s", src.Repo, ref, manifestPath)
	}
	return fmt.Sprintf("%s/%s/raw/%s/%s", src.Base, src.Repo, ref, manifestPath)
}

func builtinGiteeSource(src source) bool {
	return src.Kind == "gitee" && src.Base == version.DefaultUpdateBase && src.Repo == version.DefaultUpdateRepo
}

// downloadURL 由「站点 + 仓库 + tag + 附件名」拼出附件直链。
//
// 刻意**不从清单里读地址**:清单只给名字,地址由内置更新源拼出来,这样清单里
// 混进一条外部地址也无法把下载引到别处去(地址只有可能在 site 常量被改动时变化)。
func downloadURL(src source, tag, name string) string {
	return fmt.Sprintf("%s/%s/releases/download/%s/%s", src.Base, src.Repo, url.PathEscape(tag), url.PathEscape(name))
}

// fetchManifest 取清单内容:依次尝试 manifestRefs,返回内容与成功的地址。
// 全部失败时返回一句可读原因(带最后一次失败的地址与状态码)。
func fetchManifest(ctx context.Context, src source) ([]byte, string, error) {
	var lastURL, lastWhy string
	for _, ref := range manifestRefs {
		u := manifestURL(src, ref)
		status, body, err := httpRequest(ctx, http.MethodGet, u, manifestTimeout,
			"application/json, text/plain, */*")
		if err != nil {
			lastURL, lastWhy = u, err.Error()
			continue
		}
		if status == http.StatusOK {
			if builtinGiteeSource(src) {
				body, err = decodeGiteeContent(body)
				if err != nil {
					return nil, u, err
				}
			}
			return body, u, nil
		}
		lastURL, lastWhy = u, fmt.Sprintf("HTTP %d", status)
	}
	return nil, lastURL, fmt.Errorf("发行清单读不到(%s:%s)", lastURL, lastWhy)
}

func decodeGiteeContent(body []byte) ([]byte, error) {
	var file struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(body, &file); err != nil || file.Type != "file" || file.Encoding != "base64" {
		return nil, fmt.Errorf("Gitee 发行清单没有返回 base64 文件内容")
	}
	return base64.StdEncoding.DecodeString(file.Content)
}

func parseManifest(body []byte) (manifestDoc, error) {
	var doc manifestDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return doc, fmt.Errorf("不是合法的 JSON(%v)", err)
	}
	if doc.Schema > manifestSchema {
		return doc, fmt.Errorf("结构版本 schema=%d 高于本程序认识的 %d", doc.Schema, manifestSchema)
	}
	if strings.TrimSpace(doc.Version) == "" {
		return doc, fmt.Errorf("没有版本号(version)")
	}
	return doc, nil
}

// manifestChannel 走清单通道:读清单 → 转成 Result(含附件与 sha256)→ 与 API 通道同样的收尾校验。
//
// 第二个返回值为 false 表示这条通道不可用,第 3 个参数是**不含**「检查更新失败: 」前缀的
// 可读原因(调用方会把它拼进最终错误文案)。
func manifestChannel(ctx context.Context, src source, base Result) (Result, bool, string) {
	out := base
	out.Via = "manifest"
	body, u, err := fetchManifest(ctx, src)
	if err != nil {
		return out, false, err.Error()
	}
	doc, perr := parseManifest(body)
	if perr != nil {
		return out, false, fmt.Sprintf("发行清单 %s %v", u, perr)
	}

	out.Latest = normTag(doc.Version)
	out.ReleaseURL = strings.TrimSpace(doc.ReleaseURL)
	out.PublishedAt = strings.TrimSpace(doc.PublishedAt)
	tag := strings.TrimSpace(doc.Tag)
	if tag == "" {
		// 清单没写 tag 时按项目约定补 v 前缀(发行 tag 形如 v1.4.0)。
		tag = "v" + out.Latest
	}
	for _, a := range doc.Assets {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		out.Assets = append(out.Assets, Asset{
			Name:   name,
			URL:    downloadURL(src, tag, name),
			SHA256: strings.ToLower(strings.TrimSpace(a.SHA256)),
			Size:   a.Size,
		})
	}

	// 与 API 通道同一道收尾:发行版必须真的带 Linux 发行包,否则不算"检出更新"。
	res := finishCheck(src, out)
	if !res.OK {
		return res, false, res.Error
	}
	return res, true, ""
}
