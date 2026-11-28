package api

// file_guard.go —— `GET/POST /api/servers/{name}/file` 的**服务端大小防护**。
//
// 背景:256KB 只读截断此前只在新接口 `GET /api/servers/{name}/file/preview` 与前端
// 成立,老接口完全没有防护:
//
//	GET  /api/servers/{n}/file  对 900KB 文件原样返回全量内容(无 truncated 字段);
//	POST /api/servers/{n}/file  用 22 字节正文就能把 900KB 文件覆盖成功并回 {"ok":true}。
//
// 即"只读截断"不是服务端强约束,脚本/旧前端/MCP 之类的调用方拿不到这层保护。
//
// 两个 handler 都在 api.go 里(并行开发中的公共文件),同一路径也无法再注册一次
// (Go 1.22 ServeMux 对同一 pattern 会 panic),所以在 mux **外层**包一层:只拦这两个
// 路径,其余请求原样透传 —— 接口路径与请求/响应语义对前端不变。
//
// 语义(与桌面端一致优先):
//   - GET :文件 > previewLimit(256KB)时改成 preview 的响应形状
//     {content(前 256KB), size, limit, truncated:true, readonly:true};
//     超过硬上限(2MB,与 api.go 原有的 413 一致)仍回 413 可读错误。
//   - POST:内容超过硬上限回 413;把**大文件**(>256KB)用明显更短的内容覆盖时,
//     必须带上 expected_size = 文件的当前字节数(乐观并发校验:只有"我看到的仍是
//     磁盘上这一版"才放行),否则 400 + 可读中文错误。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// fileGuardHardLimit 与 api.go 里 GET/POST /file 原有的 2MB 上限保持一致。
const fileGuardHardLimit = 2 << 20

// fileGuardWrapper 由 routes_features.go 的 featureWrappers() 显式登记。
func fileGuardWrapper(h *Handler, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, name := matchServerFileRoute(r.URL.Path)
		if kind == "" {
			next.ServeHTTP(w, r)
			return
		}
		dir := h.serverFilePath(name)
		if dir == "" {
			next.ServeHTTP(w, r) // 服务器不存在:交给原 handler 回它自己的 404
			return
		}
		if r.Method == http.MethodPost {
			guardServerFileWrite(h, next, w, r, dir, name)
			return
		}
		guardServerFileRead(next, w, r, dir, name)
	})
}

// matchServerFileRoute 判断路径是否命中 `/api/servers/<名>/file`(精确匹配,
// 不含 `/file/preview` 与 `/file/{op}`)。name 由请求路径解析 —— 外层中间件里
// ServeMux 还没匹配,`r.PathValue("name")` 是空的。
func matchServerFileRoute(p string) (kind, name string) {
	rest, ok := strings.CutPrefix(p, "/api/servers/")
	if !ok {
		return "", ""
	}
	i := strings.LastIndex(rest, "/")
	if i <= 0 || rest[i+1:] != "file" {
		return "", ""
	}
	raw, err := url.PathUnescape(rest[:i])
	if err != nil || raw == "" || strings.Contains(raw, "/") {
		return "", ""
	}
	return "file", raw
}

// serverFilePath 解析服务器目录(外部导入的服务器用 external_dir)。
func (h *Handler) serverFilePath(name string) string {
	rec, ok := h.svc.Get(name)
	if !ok {
		return ""
	}
	if ext := strings.TrimSpace(rec.ExternalDir); ext != "" {
		return ext
	}
	return h.svc.Dir(name)
}

// guardServerFileRead 给 GET /api/servers/{n}/file 补大小防护。
func guardServerFileRead(next http.Handler, w http.ResponseWriter, r *http.Request, dir, name string) {
	rel := strings.ReplaceAll(strings.TrimSpace(r.URL.Query().Get("path")), "\\", "/")
	if !safeTextPath(rel) {
		next.ServeHTTP(w, r) // 非法路径:交给原 handler 回它自己的 400
		return
	}
	f, err := openServerFile(dir, rel, os.O_RDONLY)
	if err != nil {
		next.ServeHTTP(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		next.ServeHTTP(w, r)
		return
	}
	size := st.Size()
	if size <= previewLimit {
		next.ServeHTTP(w, r)
		return
	}
	if size > fileGuardHardLimit {
		writeErr(w, http.StatusRequestEntityTooLarge,
			"文件过大(>"+strconv.Itoa(fileGuardHardLimit/(1<<20))+"MB),无法打开")
		return
	}
	buf := make([]byte, previewLimit)
	n, _ := io.ReadFull(f, buf)
	writeJSON(w, map[string]any{
		"server_name": name,
		"path":        rel,
		"content":     string(trimPartialRune(buf[:n])),
		"size":        size,
		"limit":       int64(previewLimit),
		"truncated":   true,
		"readonly":    true,
	})
}

// guardServerFileWrite 给 POST /api/servers/{n}/file 补大小防护。
//
// 必须**读出请求体**才能判断内容长度,读完原样送回去给原 handler 解析,
// 否则原 handler 会拿到空 body。
func guardServerFileWrite(h *Handler, next http.Handler, w http.ResponseWriter, r *http.Request, dir, name string) {
	serverFileMutationMu.Lock()
	defer serverFileMutationMu.Unlock()
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(fileGuardHardLimit)+1))
	_ = r.Body.Close()
	if err != nil {
		next.ServeHTTP(w, r)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if len(body) > fileGuardHardLimit {
		writeErr(w, http.StatusRequestEntityTooLarge,
			"内容过大(>"+strconv.Itoa(fileGuardHardLimit/(1<<20))+"MB)")
		return
	}
	var p struct {
		Path         string `json:"path"`
		Content      string `json:"content"`
		ExpectedSize *int64 `json:"expected_size"`
	}
	if json.Unmarshal(body, &p) != nil || !safeTextPath(strings.TrimSpace(p.Path)) {
		next.ServeHTTP(w, r) // 非法路径/参数:交给原 handler 回它自己的 400
		return
	}
	guardedDir, release, ok := h.serverDirectoryOperation(w, name, "保存服务器文件")
	if !ok {
		return
	}
	defer release()
	dir = guardedDir
	rel := strings.TrimSpace(p.Path)
	f, statErr := openServerFile(dir, rel, os.O_RDONLY)
	if statErr != nil {
		next.ServeHTTP(w, r)
		return
	}
	defer f.Close()
	st, statErr := f.Stat()
	if statErr != nil || st.IsDir() {
		next.ServeHTTP(w, r) // 文件不存在(新建文件)或不是文件:交给原 handler
		return
	}
	// 用截断/明显更短的内容覆盖大文件 = 毁文件,必须带 expected_size = 当前字节数:
	// 调用方自证的标志(如 force)不算确认 —— 服务端从不回发确认,那种标志谁都能写。
	if st.Size() > previewLimit && int64(len(p.Content)) < st.Size() {
		if p.ExpectedSize == nil || *p.ExpectedSize != st.Size() {
			writeErr(w, http.StatusBadRequest, "拒绝对大文件写入:"+rel+" 当前 "+
				strconv.FormatInt(st.Size(), 10)+" 字节,超过 "+
				strconv.Itoa(previewLimit/1024)+"KB 的只读预览上限;本次提交的内容只有 "+
				strconv.Itoa(len(p.Content))+" 字节,直接写入会把文件截断成残文件。"+
				"请改用「文件预览」(只读),或确实要整体覆盖时在请求里带上 expected_size = 当前字节数 "+
				strconv.FormatInt(st.Size(), 10)+"。")
			return
		}
	}
	next.ServeHTTP(w, r)
}
