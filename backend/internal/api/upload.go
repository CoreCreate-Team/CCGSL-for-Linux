package api

// upload.go 实现「本地文件上传」:把用户本机文件搬到服务器主机上,
// 再把服务器上的绝对路径回给前端,填进那些需要路径的输入框
// (桌面版可以弹系统文件选择框,Web 版只能这样)。
//
// 三条硬规则:
//  1. 四个接口都挂在 auth 门禁之后,handler 里再兜底校验一次登录 ——
//     未登录必须在读 multipart body、建目录之前就 401 返回,不留任何痕迹;
//  2. 写操作(上传/解压/删除)再做同源校验:带 Origin 且与请求 Host 不一致就 403,
//     防止第三方页面借浏览器里的会话 Cookie 提交上传(CSRF);
//  3. 落盘固定在 <数据目录>/uploads/<id>/,id、文件名、压缩包条目名全部严格校验,
//     杜绝目录穿越(zip slip)。

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
)

const (
	// uploadsDirName 是数据目录下存放上传内容的一级目录。
	uploadsDirName = "uploads"
	// uploadMaxBytes 单个上传文件的大小上限:512 MB。
	// 前端会先提示一次,但上限必须由服务端说了算,所以这里再兜底拦一次。
	uploadMaxBytes = int64(512) << 20
	// uploadMultipartSlack 是 multipart 包头/boundary 的体积余量。
	// Content-Length 预检靠它区分「文件本身超限」和「协议开销超限」,
	// 免得一个刚好 512 MB 的文件因为几百字节边界被误判成 413。
	uploadMultipartSlack = int64(1) << 20
	// uploadExtractMaxBytes 压缩包解压后的总字节上限:2 GB(防解压炸弹)。
	uploadExtractMaxBytes = int64(2) << 30
	// uploadExtractMaxEntries 压缩包条目数上限:20000(防海量小文件刷爆 inode)。
	uploadExtractMaxEntries = 20000
	// uploadFolderMaxFiles 是文件夹上传的文件数上限(一次拖一整个目录,条数要收着点)。
	uploadFolderMaxFiles = 2000
	// uploadFolderMaxBytes 是文件夹上传的总字节上限:2 GB(单文件仍受 uploadMaxBytes 约束)。
	uploadFolderMaxBytes = int64(2) << 30
	// uploadFolderPathsMaxBytes 是 paths 字段的文本上限:2000 条路径 × 每条几百字节足够,
	// 同时避免有人拿超长字段打内存。
	uploadFolderPathsMaxBytes = 1 << 20
	// uploadFolderPartPrefix 是文件夹上传落盘过程中的临时文件名前缀(<id>/.part-0 等),
	// 校验全部通过后才改名到最终位置,避免半成品被当成有效内容。
	uploadFolderPartPrefix = ".part-"
	// uploadPartName 是落盘过程中的临时文件名:写完、校验通过才改名,
	// 保证列表里不会出现半截文件。
	uploadPartName = ".upload.part"
	// uploadMetaExt 是每个上传的元数据后缀(<id>.json,与 <id>/ 同级)。
	uploadMetaExt = ".json"
	// uploadFallbackName 是文件名清洗后为空时的兜底名。
	uploadFallbackName = "upload.bin"
	// uploadFallbackDir 是解压目录名清洗后为空时的兜底名。
	uploadFallbackDir = "upload"
	// uploadFallbackFolder 是文件夹上传根目录名的兜底名(契约里写死的 folder)。
	uploadFallbackFolder = "folder"
	// uploadMaxNameBytes 是名字长度上限(按字节截断,保留 UTF-8 边界)。
	uploadMaxNameBytes = 180
)

// uploadIDRe 限定上传 ID(随机 ID 只含 [A-Za-z0-9_-])。
// ID 会参与路径拼接,不过这一关就无法保证 DELETE 删的是 <uploads>/<id>。
var uploadIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var (
	// errUploadNoFile 表单里没有 file 字段。
	errUploadNoFile = errors.New("缺少 file 字段")
	// errUploadTooLarge 单个上传文件超过 uploadMaxBytes。
	errUploadTooLarge = errors.New("上传文件超过大小上限")
	// errArchiveUnsafeEntry 压缩包含路径穿越条目或链接,必须整体拒绝。
	errArchiveUnsafeEntry = errors.New("压缩包含有非法条目")
	// errArchiveTooLarge 解压后超过 uploadExtractMaxBytes。
	errArchiveTooLarge = errors.New("解压后超过大小上限")
	// errArchiveTooManyEntries 条目数超过 uploadExtractMaxEntries。
	errArchiveTooManyEntries = errors.New("压缩包条目数超过上限")
)

// uploadRecord 是一个上传的元数据(落盘为 <数据目录>/uploads/<id>.json),
// 字段名与前端契约一致:文件上传带 sha256,解压上传带 dir/entries。
type uploadRecord struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
	Kind      string `json:"kind"`
	IsDir     bool   `json:"is_dir"`
	Dir       string `json:"dir,omitempty"`     // 仅解压上传:与 path 相同
	Entries   int    `json:"entries,omitempty"` // 仅解压上传:条目数
	CreatedAt int64  `json:"created_at"`
}

// uploadArchiveResult 是解压上传的响应:在通用字段之外固定带上 dir 与 entries
// (元数据里 entries 用 omitempty,但契约要求响应里空压缩包也要回 "entries":0)。
type uploadArchiveResult struct {
	uploadRecord
	Dir     string `json:"dir"`
	Entries int    `json:"entries"`
}

// ---------- 门禁:同源 + 登录兜底 ----------

// uploadGuard 是所有写接口(上传/解压/删除)的第一道门。
// 顺序很重要:先同源(403),再登录兜底(401),两者都在读 body、建目录之前返回。
func uploadGuard(w http.ResponseWriter, r *http.Request) bool {
	if !sameOriginRequest(r) {
		writeErr(w, http.StatusForbidden, "跨源请求被拒绝")
		return false
	}
	return requireLogin(w, r)
}

// requireLogin 兜底登录校验:即便路由被单独挂载,未登录时也一定在读 multipart
// body / 建目录之前返回 401。
func requireLogin(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := auth.UserFrom(r); !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return false
	}
	return true
}

// sameOriginRequest 同源保护:带 Origin 头,且其 host 与请求 Host 不一致时拒绝。
// 浏览器发起的跨站表单/脚本一定带 Origin,这层专门堵 CSRF;
// 没有 Origin 头(curl、服务端调用)放行,方便测试与本地工具。
func sameOriginRequest(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// ---------- 路由处理 ----------

// uploadFile 处理 POST /api/upload:单个文件落到 <数据目录>/uploads/<id>/<文件名>。
func (h *Handler) uploadFile(w http.ResponseWriter, r *http.Request) {
	if !uploadGuard(w, r) {
		return
	}
	// Content-Length 已知且明显超限:一个字节都不读就回 413。
	// 配合客户端的 Expect: 100-continue,调用方直接看到 413,不必真把几百 MB 传完。
	if r.ContentLength > uploadMaxBytes+uploadMultipartSlack {
		writeErr(w, http.StatusRequestEntityTooLarge, uploadTooLargeMsg())
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请求需要 multipart/form-data 表单")
		return
	}

	id := newUploadID()
	if id == "" {
		writeErr(w, http.StatusInternalServerError, "生成上传 ID 失败")
		return
	}
	dir := h.cfg.Path(uploadsDirName, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建上传目录失败: "+err.Error())
		return
	}
	// 任何一步失败都整目录清掉:宁可不落盘,也不留半截上传让列表出现坏条目。
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(dir)
		}
	}()

	var parts uploadParts
	switch err = saveUploadFile(mr, filepath.Join(dir, uploadPartName), &parts); {
	case errors.Is(err, errUploadNoFile):
		writeErr(w, http.StatusBadRequest, "缺少 file 字段")
		return
	case errors.Is(err, errUploadTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, uploadTooLargeMsg())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	kind, exts, ok := uploadKindMatched(parts.Kind)
	if !ok {
		writeErr(w, http.StatusBadRequest, "kind 非法: "+strings.TrimSpace(parts.Kind))
		return
	}
	raw := parts.Name
	if raw == "" {
		raw = parts.FileName
	}
	name, err := sanitizeUploadName(raw, uploadFallbackName)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "文件名非法: "+err.Error())
		return
	}
	if ext := strings.ToLower(filepath.Ext(name)); !uploadExtAllowed(ext, exts) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("kind=%s 只允许 %s 文件", kind, strings.Join(exts, "/")))
		return
	}
	target := filepath.Join(dir, name)
	// 目录以 id 唯一,同名不会撞;这里的改名只是把半成品变成正式文件。
	if err := os.Rename(filepath.Join(dir, uploadPartName), target); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存上传文件失败: "+err.Error())
		return
	}
	rec := uploadRecord{
		ID: id, Name: name, Path: target, Size: parts.Size, SHA256: parts.SHA256,
		Kind: kind, IsDir: false, CreatedAt: time.Now().Unix(),
	}
	if err := h.writeUploadMeta(rec); err != nil {
		writeErr(w, http.StatusInternalServerError, "写入上传记录失败: "+err.Error())
		return
	}
	committed = true
	writeJSON(w, rec)
}

// uploadArchive 处理 POST /api/upload/archive:压缩包解压成一个目录。
// 支持 .zip / .tar / .tar.gz / .tgz;防 zip slip(绝对路径、`..` 段、
// 目标目录之外的条目、符号链接一律拒绝),并限制解压后的总大小与条目数。
func (h *Handler) uploadArchive(w http.ResponseWriter, r *http.Request) {
	if !uploadGuard(w, r) {
		return
	}
	if r.ContentLength > uploadMaxBytes+uploadMultipartSlack {
		writeErr(w, http.StatusRequestEntityTooLarge, uploadTooLargeMsg())
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请求需要 multipart/form-data 表单")
		return
	}

	id := newUploadID()
	if id == "" {
		writeErr(w, http.StatusInternalServerError, "生成上传 ID 失败")
		return
	}
	dir := h.cfg.Path(uploadsDirName, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建上传目录失败: "+err.Error())
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(dir)
		}
	}()

	var parts uploadParts
	switch err = saveUploadFile(mr, filepath.Join(dir, uploadPartName), &parts); {
	case errors.Is(err, errUploadNoFile):
		writeErr(w, http.StatusBadRequest, "缺少 file 字段")
		return
	case errors.Is(err, errUploadTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, uploadTooLargeMsg())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	kind := strings.ToLower(strings.TrimSpace(parts.Kind))
	if kind == "" {
		kind = "folder"
	}
	if kind != "folder" && kind != "pack" {
		writeErr(w, http.StatusBadRequest, "kind 非法: "+kind)
		return
	}
	archPath := filepath.Join(dir, uploadPartName)
	format, ok := detectArchiveFormat(archPath, parts.FileName)
	if !ok {
		writeErr(w, http.StatusBadRequest, "只支持 .zip / .tar / .tar.gz / .tgz 压缩包")
		return
	}
	// name 字段给的是「解压后的目录名」,只在没给时才从压缩包文件名推导。
	rawName := parts.Name
	if rawName == "" {
		rawName = archiveDirName(parts.FileName)
	}
	dirName, err := sanitizeUploadName(rawName, uploadFallbackDir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "文件名非法: "+err.Error())
		return
	}
	root := filepath.Join(dir, dirName)
	if err := os.MkdirAll(root, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建解压目录失败: "+err.Error())
		return
	}
	budget := &extractBudget{}
	entries, total, err := extractArchive(archPath, format, root, budget)
	if err != nil {
		code, msg := extractErrStatus(err)
		writeErr(w, code, msg)
		return
	}
	// 契约里 path 只指解压目录,所以解压成功后删掉临时压缩包,避免磁盘双倍占用。
	if err := os.Remove(archPath); err != nil {
		writeErr(w, http.StatusInternalServerError, "清理压缩包失败: "+err.Error())
		return
	}
	rec := uploadRecord{
		ID: id, Name: dirName, Path: root, Size: total, Kind: kind, IsDir: true,
		Dir: root, Entries: entries, CreatedAt: time.Now().Unix(),
	}
	if err := h.writeUploadMeta(rec); err != nil {
		writeErr(w, http.StatusInternalServerError, "写入上传记录失败: "+err.Error())
		return
	}
	committed = true
	writeJSON(w, uploadArchiveResult{uploadRecord: rec, Dir: root, Entries: entries})
}

// uploadFolder 处理 POST /api/upload/folder:一次上传多个文件成一个目录
// (配合浏览器的 input[webkitdirectory],每个文件都带自己的相对路径)。
//
// 目录布局规则:
//   - 目标根目录名取 name(可选覆盖),否则取 paths[0] 的第一段(用户选中的文件夹名),
//     再回退 folder;
//   - 每个文件的落点 = 它的相对路径【去掉与 paths[0] 相同的那一层文件夹名】,
//     于是 <根目录>/a.txt、<根目录>/sub/b.txt 就是用户在浏览器里看到的结构;
//   - paths 缺失、不是数组、或长度与 files 对不上时,整体回退用每个文件自己的
//     filename(那种情况下只能平铺在根目录下,浏览器一般不会走到这里)。
//
// 安全:paths 每一条都按 safeRelativePath 校验,任何一条非法就整体 400,
// 且此时只写了临时文件,整个 <id>/ 目录由 defer 清掉。
func (h *Handler) uploadFolder(w http.ResponseWriter, r *http.Request) {
	if !uploadGuard(w, r) {
		return
	}
	// Content-Length 已知且明显超限:不读 body 直接 413(同单文件上传)。
	if r.ContentLength > uploadFolderMaxBytes+uploadMultipartSlack {
		writeErr(w, http.StatusRequestEntityTooLarge, uploadFolderTooLargeMsg())
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请求需要 multipart/form-data 表单")
		return
	}
	id := newUploadID()
	if id == "" {
		writeErr(w, http.StatusInternalServerError, "生成上传 ID 失败")
		return
	}
	dir := h.cfg.Path(uploadsDirName, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建上传目录失败: "+err.Error())
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(dir)
		}
	}()

	var (
		fileNames []string // 每个 files 分片自带的文件名(回退用)
		staged    []string // 与 fileNames 一一对应的临时文件
		total     int64    // 累计字节数
		rawPaths  string   // paths 字段原文(JSON 数组)
		nameField string   // name 字段(目标根目录名)
	)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "上传数据不完整: "+err.Error())
			return
		}
		switch part.FormName() {
		case "files":
			if len(fileNames) >= uploadFolderMaxFiles {
				_ = part.Close()
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("文件数超过上限(%d)", uploadFolderMaxFiles))
				return
			}
			// 先落到临时文件:paths 可能出现在 files 后面,校验要等字段读齐才做。
			tmp := filepath.Join(dir, fmt.Sprintf("%s%d", uploadFolderPartPrefix, len(fileNames)))
			name := part.FileName()
			n, err := copyPartToFile(part, tmp, uploadMaxBytes, nil)
			if errors.Is(err, errUploadTooLarge) {
				writeErr(w, http.StatusRequestEntityTooLarge, uploadTooLargeMsg())
				return
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if total+n > uploadFolderMaxBytes {
				writeErr(w, http.StatusRequestEntityTooLarge, uploadFolderTooLargeMsg())
				return
			}
			fileNames = append(fileNames, name)
			staged = append(staged, tmp)
			total += n
		case "paths":
			rawPaths = readPartText(part, uploadFolderPathsMaxBytes)
		case "name":
			nameField = readPartText(part, 4<<10)
		default:
			_ = part.Close()
		}
	}
	if len(fileNames) == 0 {
		writeErr(w, http.StatusBadRequest, "缺少 files 字段")
		return
	}
	// paths 必须是 JSON 字符串数组;格式坏掉属于调用方 bug,直接 400 而不是静默忽略,
	// 免得目录结构和预期不一致却看不出来。
	var paths []string
	if s := strings.TrimSpace(rawPaths); s != "" {
		if json.Unmarshal([]byte(s), &paths) != nil {
			writeErr(w, http.StatusBadRequest, "paths 不是合法的 JSON 字符串数组")
			return
		}
	}
	usePaths := len(paths) == len(fileNames)
	// 每条 paths 都要校验:即使长度对不上、最终不采用它们,也不能让非法路径悄悄过掉。
	for _, p := range paths {
		if _, ok := safeRelativePath(p); !ok {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("文件路径非法: %q", p))
			return
		}
	}

	// 目标根目录名:name > paths[0] 的第一段 > folder。
	srcSeg := ""
	if len(paths) > 0 {
		srcSeg = firstPathSegment(paths[0])
	}
	dirName := strings.TrimSpace(nameField)
	if dirName == "" {
		dirName = srcSeg
	}
	dirName, err = sanitizeUploadName(dirName, uploadFallbackFolder)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "文件名非法: "+err.Error())
		return
	}
	root := filepath.Join(dir, dirName)

	// 先把所有相对路径校验完,再统一改名落盘:任何一条非法都不写正式文件。
	rels := make([]string, len(fileNames))
	for i := range fileNames {
		raw := fileNames[i]
		if usePaths {
			raw = paths[i]
		}
		rel, ok := safeRelativePath(raw)
		if !ok {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("文件路径非法: %q", raw))
			return
		}
		relSlash := filepath.ToSlash(rel)
		// 去掉"文件夹名"那一层:用户选中的是 myserver 目录,落盘后根目录就是它的内容。
		if srcSeg != "" {
			if head, tail, found := strings.Cut(relSlash, "/"); found && head == srcSeg {
				relSlash = tail
			}
		}
		relSlash = strings.TrimSpace(relSlash)
		if relSlash == "" || !pathWithin(root, filepath.Join(root, filepath.FromSlash(relSlash))) {
			writeErr(w, http.StatusBadRequest, "文件路径非法: "+raw)
			return
		}
		rels[i] = filepath.FromSlash(relSlash)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建上传目录失败: "+err.Error())
		return
	}
	for i, rel := range rels {
		target := filepath.Join(root, rel)
		if dir := filepath.Dir(target); dir != root {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				writeErr(w, http.StatusInternalServerError, "创建目录失败: "+err.Error())
				return
			}
		}
		if err := os.Rename(staged[i], target); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存上传文件失败: "+err.Error())
			return
		}
	}
	rec := uploadRecord{
		ID: id, Name: dirName, Path: root, Size: total, Kind: "folder", IsDir: true,
		Dir: root, Entries: len(fileNames), CreatedAt: time.Now().Unix(),
	}
	if err := h.writeUploadMeta(rec); err != nil {
		writeErr(w, http.StatusInternalServerError, "写入上传记录失败: "+err.Error())
		return
	}
	committed = true
	writeJSON(w, uploadArchiveResult{uploadRecord: rec, Dir: root, Entries: len(fileNames)})
}

// firstPathSegment 取相对路径的第一段(文件夹上传里它就是用户选中的文件夹名)。
func firstPathSegment(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// uploadFolderTooLargeMsg 是文件夹上传总量超限的 413 文案。
func uploadFolderTooLargeMsg() string {
	return fmt.Sprintf("目录超过大小上限(%d MB)", uploadFolderMaxBytes>>20)
}

// listUploads 处理 GET /api/uploads:按 created_at 倒序列出已有上传。
// 只读接口,不做同源校验(GET 无副作用),但仍要求登录。
func (h *Handler) listUploads(w http.ResponseWriter, r *http.Request) {
	if !requireLogin(w, r) {
		return
	}
	root := h.cfg.Path(uploadsDirName)
	ents, err := os.ReadDir(root)
	if err != nil {
		// 一次都没上传过时目录还不存在,这是正常状态,不该报错也不该顺手建目录。
		if os.IsNotExist(err) {
			writeJSON(w, map[string]any{"items": []uploadRecord{}})
			return
		}
		writeErr(w, http.StatusInternalServerError, "读取上传目录失败: "+err.Error())
		return
	}
	items := make([]uploadRecord, 0, len(ents))
	for _, e := range ents {
		if !e.IsDir() || !uploadIDRe.MatchString(e.Name()) {
			continue
		}
		rec, ok := h.readUploadMeta(e.Name())
		if !ok {
			rec = h.synthUploadRecord(e.Name())
		}
		items = append(items, rec)
	}
	// 倒序:新的在前。created_at 相同(同秒)时用 id 兜底,保证顺序稳定。
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt > items[j].CreatedAt
		}
		return items[i].ID > items[j].ID
	})
	writeJSON(w, map[string]any{"items": items})
}

// deleteUpload 处理 DELETE /api/uploads/{id}:删掉整个上传目录。
func (h *Handler) deleteUpload(w http.ResponseWriter, r *http.Request) {
	if !uploadGuard(w, r) {
		return
	}
	id := r.PathValue("id")
	// id 直接参与路径拼接,必须先校验,否则 DELETE 会变成任意路径删除。
	if !uploadIDRe.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "上传 ID 非法")
		return
	}
	root := h.cfg.Path(uploadsDirName)
	dir := filepath.Join(root, id)
	if _, err := os.Stat(dir); err != nil {
		writeErr(w, http.StatusNotFound, "上传不存在")
		return
	}
	// 先删元数据再删目录:中途失败时列表会退回「按目录现状推断」,
	// 不会留下"记录还在、文件没了"的幽灵条目。
	if err := os.Remove(filepath.Join(root, id+uploadMetaExt)); err != nil && !os.IsNotExist(err) {
		writeErr(w, http.StatusInternalServerError, "删除上传记录失败: "+err.Error())
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		writeErr(w, http.StatusInternalServerError, "删除上传失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// ---------- multipart 读取 ----------

// uploadParts 保存从 multipart 表单读到的字段(值都来自客户端,不可信)。
type uploadParts struct {
	File     bool   // 是否出现了 file 字段
	FileName string // file 字段自带的文件名
	Kind     string // kind 字段原始值
	Name     string // name 字段原始值(可覆盖落盘名)
	Size     int64  // file 实际写入字节数
	SHA256   string // file 的 sha256(十六进制)
}

// saveUploadFile 把表单里的 file 字段流式写入 dstPath,同时统计大小与 sha256。
// 字段顺序不固定(浏览器和 curl 都可能把文件放最前或最后),所以这里只负责
// 把文件落成临时路径,命名与扩展名校验留给调用方。
func saveUploadFile(mr *multipart.Reader, dstPath string, parts *uploadParts) error {
	sum := sha256.New()
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("上传数据不完整: %w", err)
		}
		if part.FormName() != "file" {
			collectUploadField(part, parts)
			continue
		}
		// 只认第一个 file 字段:后面重复出现的忽略,免得哈希与实际落盘内容对不上。
		if parts.File {
			_ = part.Close()
			continue
		}
		parts.File = true
		parts.FileName = part.FileName()
		n, err := copyPartToFile(part, dstPath, uploadMaxBytes, sum)
		if err != nil {
			// 超限时这里不 Close:那会把剩余几百 MB 读完再拒绝;直接让上层回 413,
			// 由 net/http 关闭连接(客户端通常带着 Expect: 100-continue,
			// 预检阶段就已经被挡住了)。
			return err
		}
		if err := part.Close(); err != nil {
			return fmt.Errorf("上传数据不完整: %w", err)
		}
		parts.Size = n
	}
	if !parts.File {
		return errUploadNoFile
	}
	parts.SHA256 = hex.EncodeToString(sum.Sum(nil))
	return nil
}

// copyPartToFile 把一个 multipart 分片流式写入 dst,返回写入字节数。
// limit 是字节上限,超过返回 errUploadTooLarge(多读 1 字节即可判断);
// tee 非空时同步写入(单个文件上传用它算 sha256)。失败时删掉半截的 dst。
func copyPartToFile(part *multipart.Part, dst string, limit int64, tee io.Writer) (int64, error) {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return 0, fmt.Errorf("创建上传临时文件失败: %w", err)
	}
	// 成功与失败路径都显式 Close 过一次,这里只兜底,避免出错时泄露 fd。
	defer func() { _ = f.Close() }()
	var w io.Writer = f
	if tee != nil {
		w = io.MultiWriter(f, tee)
	}
	n, err := io.Copy(w, io.LimitReader(part, limit+1))
	if err != nil {
		_ = os.Remove(dst)
		return n, fmt.Errorf("写入上传文件失败: %w", err)
	}
	if n > limit {
		_ = os.Remove(dst)
		return n, errUploadTooLarge
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dst)
		return n, fmt.Errorf("写入上传文件失败: %w", err)
	}
	return n, nil
}

// readPartText 读取一个普通字段的文本值(长度受限,避免超长字段打内存)。
func readPartText(part *multipart.Part, maxBytes int64) string {
	defer func() { _ = part.Close() }()
	b, _ := io.ReadAll(io.LimitReader(part, maxBytes))
	return strings.TrimSpace(string(b))
}

// collectUploadField 读取普通字段(kind / name)。长度做硬限制,
// 避免有人塞几十 MB 的 name 把内存打满。
func collectUploadField(part *multipart.Part, parts *uploadParts) {
	field := part.FormName()
	if field != "kind" && field != "name" {
		_ = part.Close() // 其余字段交给 NextPart 自动丢弃
		return
	}
	v := readPartText(part, 4<<10)
	if field == "kind" {
		parts.Kind = v
	} else {
		parts.Name = v
	}
}

// ---------- kind / 名字 / 扩展名 ----------

// uploadKindMatched 解析并校验 kind,返回规范化后的 kind 与允许的扩展名(空表示不限)。
func uploadKindMatched(raw string) (string, []string, bool) {
	kind := strings.ToLower(strings.TrimSpace(raw))
	if kind == "" {
		kind = "any"
	}
	switch kind {
	case "core", "jar":
		return kind, []string{".jar"}, true
	case "zip":
		return kind, []string{".zip"}, true
	case "pack":
		return kind, []string{".zip", ".mrpack"}, true
	case "script":
		return kind, []string{".sh", ".bat"}, true
	case "folder", "any":
		return kind, nil, true
	}
	return "", nil, false
}

// uploadExtAllowed 判断扩展名是否在白名单内(白名单为空表示不限)。
func uploadExtAllowed(ext string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if ext == a {
			return true
		}
	}
	return false
}

// sanitizeUploadName 清洗客户端给的名字(文件名或解压目录名):
//   - 只取最后一段路径:浏览器可能给 "C:\fakepath\x.jar",客户端也可能给 "../x.jar";
//   - 名字里出现 `..`、只有 "." / ".."、含控制字符,判非法(上层转 400 文件名非法);
//   - 去掉 Windows 非法字符与结尾的点/空格,中文原样保留;
//   - 清洗后为空则回退到 fallback(空名不是攻击,不该 400)。
func sanitizeUploadName(raw, fallback string) (string, error) {
	s := strings.ReplaceAll(raw, "\\", "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback, nil
	}
	if s == "." || s == ".." || strings.Contains(s, "..") {
		return "", errors.New("名字包含 ..")
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return "", errors.New("名字包含控制字符")
		}
	}
	s = strings.Map(func(c rune) rune {
		if strings.ContainsRune(`<>:"|?*`, c) {
			return '_'
		}
		return c
	}, s)
	// Windows 下以点或空格结尾的名字不合法,顺手去掉,免得同一份上传两侧表现不一致。
	s = strings.TrimRight(s, " .")
	if s == "" {
		return fallback, nil
	}
	if len(s) > uploadMaxNameBytes {
		s = truncateName(s, uploadMaxNameBytes)
	}
	return s, nil
}

// truncateName 按 UTF-8 边界截断名字,尽量保留扩展名(截断不能把中文切成半个字符)。
func truncateName(name string, limit int) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	keep := limit - len(ext)
	if keep < 1 {
		ext, keep = "", limit
	}
	for len(base) > keep {
		_, size := utf8.DecodeLastRuneInString(base)
		if size <= 0 {
			break
		}
		base = base[:len(base)-size]
	}
	if out := base + ext; out != "" {
		return out
	}
	return uploadFallbackName
}

// archiveDirName 从压缩包文件名推导解压目录名(pack.tar.gz → pack)。
func archiveDirName(fileName string) string {
	n := strings.TrimSpace(fileName)
	lower := strings.ToLower(n)
	for _, suffix := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tgz", ".zip", ".tar"} {
		if strings.HasSuffix(lower, suffix) {
			n = n[:len(n)-len(suffix)]
			break
		}
	}
	if n == "" {
		return uploadFallbackDir
	}
	return n
}

// uploadTooLargeMsg 是 413 的固定文案(前端按这个提示用户)。
func uploadTooLargeMsg() string {
	return fmt.Sprintf("文件超过大小上限(%d MB)", uploadMaxBytes>>20)
}

// newUploadID 生成上传 ID(16 字节随机数的十六进制,天然满足 uploadIDRe)。
// 随机源不可用时返回空串,由调用方 500 —— 绝不退化成可预测的 ID。
func newUploadID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// ---------- 元数据 ----------

// writeUploadMeta 把上传记录写到 <数据目录>/uploads/<id>.json。
// 放在 <id>/ 外面的原因:文件上传的产物直接落在 <id>/ 里,
// 元数据文件名有可能被用户上传的文件名撞上,分开存最稳。
func (h *Handler) writeUploadMeta(rec uploadRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	root := h.cfg.Path(uploadsDirName)
	tmp := filepath.Join(root, rec.ID+uploadMetaExt+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, rec.ID+uploadMetaExt))
}

// readUploadMeta 读取上传记录。path/dir 按当前数据目录重新拼接:
// 数据目录被整体搬走时,记录里的旧绝对路径会失效,重拼能自动跟上。
func (h *Handler) readUploadMeta(id string) (uploadRecord, bool) {
	b, err := os.ReadFile(h.cfg.Path(uploadsDirName, id+uploadMetaExt))
	if err != nil {
		return uploadRecord{}, false
	}
	var rec uploadRecord
	if json.Unmarshal(b, &rec) != nil {
		return uploadRecord{}, false
	}
	rec.ID = id
	rec.Path = filepath.Join(h.cfg.Path(uploadsDirName), id, rec.Name)
	if rec.IsDir {
		rec.Dir = rec.Path
	}
	return rec, true
}

// synthUploadRecord 在缺少元数据文件时(例如手工拷进来的目录)按目录现状补一条,
// 保证列表不会因为缺一个 json 就漏掉已经落盘的内容。
func (h *Handler) synthUploadRecord(id string) uploadRecord {
	full := h.cfg.Path(uploadsDirName, id)
	rec := uploadRecord{ID: id, Name: id, Path: full, Kind: "folder", IsDir: true, CreatedAt: time.Now().Unix()}
	if fi, err := os.Stat(full); err == nil {
		rec.CreatedAt = fi.ModTime().Unix()
	}
	ents, err := os.ReadDir(full)
	if err != nil {
		return rec
	}
	// 正常的 <id>/ 里只放一个产物:一个文件或一个解压目录。
	if len(ents) == 1 {
		e := ents[0]
		rec.Name = e.Name()
		rec.Path = filepath.Join(full, e.Name())
		rec.IsDir = e.IsDir()
		if rec.IsDir {
			rec.Dir = rec.Path
			rec.Size = dirTotalSize(rec.Path)
		} else {
			rec.Kind = "any"
			if fi, err := e.Info(); err == nil {
				rec.Size = fi.Size()
			}
		}
		return rec
	}
	rec.Size = dirTotalSize(full)
	return rec
}

// dirTotalSize 统计目录内普通文件的总字节数(仅用于缺元数据时的兜底展示)。
func dirTotalSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// ---------- 压缩包解压 ----------

// archiveFormat 压缩包类型。
type archiveFormat int

const (
	archiveUnknown archiveFormat = iota
	archiveZip
	archiveTar
	archiveTarGz
)

// extractBudget 记录解压过程中的累计用量,防止解压炸弹。
type extractBudget struct {
	entries int
	bytes   int64
}

// reserveEntry 为一条条目记账,超过条目数上限就整体失败。
func (b *extractBudget) reserveEntry() error {
	if b.entries >= uploadExtractMaxEntries {
		return errArchiveTooManyEntries
	}
	b.entries++
	return nil
}

// detectArchiveFormat 先按文件名后缀判断(前端正常都会带扩展名),
// 后缀认不出来时再看魔术字节,免得调用方换个文件名就直接 400。
func detectArchiveFormat(filePath, fileName string) (archiveFormat, bool) {
	lower := strings.ToLower(strings.TrimSpace(fileName))
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return archiveZip, true
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return archiveTarGz, true
	case strings.HasSuffix(lower, ".tar"):
		return archiveTar, true
	}
	f, err := os.Open(filePath)
	if err != nil {
		return archiveUnknown, false
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if len(head) >= 4 && head[0] == 'P' && head[1] == 'K' {
		return archiveZip, true
	}
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		return archiveTarGz, true
	}
	if len(head) >= 262+5 && string(head[257:262]) == "ustar" {
		return archiveTar, true
	}
	return archiveUnknown, false
}

// extractArchive 按类型解压到 root,返回(条目数, 总字节数)。
func extractArchive(archPath string, format archiveFormat, root string, budget *extractBudget) (int, int64, error) {
	switch format {
	case archiveZip:
		return extractZipArchive(archPath, root, budget)
	case archiveTar, archiveTarGz:
		f, err := os.Open(archPath)
		if err != nil {
			return 0, 0, err
		}
		defer func() { _ = f.Close() }()
		var src io.Reader = f
		if format == archiveTarGz {
			gz, err := gzip.NewReader(f)
			if err != nil {
				return 0, 0, fmt.Errorf("压缩包不是有效的 gzip: %w", err)
			}
			defer func() { _ = gz.Close() }()
			src = gz
		}
		return extractTarArchive(src, root, budget)
	}
	return 0, 0, errors.New("不支持的压缩包格式")
}

// extractZipArchive 解压 zip(archive/zip)。
func extractZipArchive(archPath, root string, b *extractBudget) (int, int64, error) {
	zr, err := zip.OpenReader(archPath)
	if err != nil {
		return 0, 0, fmt.Errorf("压缩包无法解析: %w", err)
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if err := b.reserveEntry(); err != nil {
			return 0, 0, err
		}
		rel, ok := safeRelativePath(f.Name)
		if !ok {
			return 0, 0, fmt.Errorf("%w: %s", errArchiveUnsafeEntry, f.Name)
		}
		// 符号链接会把解压结果指到目标目录之外,一律拒绝。
		if f.Mode()&os.ModeSymlink != 0 {
			return 0, 0, fmt.Errorf("%w: %s", errArchiveUnsafeEntry, f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
				return 0, 0, err
			}
			continue
		}
		if !f.Mode().IsRegular() {
			return 0, 0, fmt.Errorf("%w: %s", errArchiveUnsafeEntry, f.Name)
		}
		// 先按声明大小预判一次(防"几 KB 压缩包解出几十 GB"),
		// 真实字节数仍以实际写入量记账 —— 声明值不可信。
		if f.UncompressedSize64 > uint64(uploadExtractMaxBytes-b.bytes) {
			return 0, 0, errArchiveTooLarge
		}
		rc, err := f.Open()
		if err != nil {
			return 0, 0, err
		}
		_, err = writeExtractedFile(filepath.Join(root, rel), root, rc, b)
		_ = rc.Close()
		if err != nil {
			return 0, 0, err
		}
	}
	return b.entries, b.bytes, nil
}

// extractTarArchive 解压 tar / tar.gz(archive/tar + compress/gzip)。
func extractTarArchive(src io.Reader, root string, b *extractBudget) (int, int64, error) {
	tr := tar.NewReader(src)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, 0, fmt.Errorf("压缩包无法解析: %w", err)
		}
		if err := b.reserveEntry(); err != nil {
			return 0, 0, err
		}
		rel, ok := safeRelativePath(hdr.Name)
		if !ok {
			return 0, 0, fmt.Errorf("%w: %s", errArchiveUnsafeEntry, hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
				return 0, 0, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size > uploadExtractMaxBytes-b.bytes {
				return 0, 0, errArchiveTooLarge
			}
			if _, err := writeExtractedFile(filepath.Join(root, rel), root, tr, b); err != nil {
				return 0, 0, err
			}
		default:
			// 符号链接、硬链接、设备、FIFO 等一律拒绝。
			return 0, 0, fmt.Errorf("%w: %s", errArchiveUnsafeEntry, hdr.Name)
		}
	}
	return b.entries, b.bytes, nil
}

// safeRelativePath 校验一条「客户端给的相对路径」(压缩包条目名、文件夹上传的相对路径),
// 返回相对写入根目录的安全路径。
// 拒绝:空名、NUL、绝对路径、盘符、`..` 段,以及 clean 之后仍然逃逸的名字(zip slip)。
func safeRelativePath(name string) (string, bool) {
	if name == "" || strings.ContainsRune(name, 0) {
		return "", false
	}
	n := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(n, "/") {
		return "", false
	}
	if len(n) >= 2 && n[1] == ':' { // Windows 盘符: C:/...
		return "", false
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == ".." {
			return "", false
		}
	}
	clean := path.Clean(n)
	if clean == "." || clean == ".." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return filepath.FromSlash(clean), true
}

// writeExtractedFile 把一条条目写进 target,并按实际写入量记账。
// root 用于二次确认目标仍在解压根目录内(safeRelativePath 已经查过一遍,这是兜底)。
func writeExtractedFile(target, root string, src io.Reader, b *extractBudget) (int64, error) {
	if !pathWithin(root, target) {
		return 0, fmt.Errorf("%w: %s", errArchiveUnsafeEntry, target)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, err
	}
	// 压缩包里的权限位不可信(可能是 setuid 之类),统一按 0644 落盘。
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	defer func() { _ = out.Close() }()
	// 多读 1 字节:够判断超限即可。
	n, err := io.Copy(out, io.LimitReader(src, uploadExtractMaxBytes-b.bytes+1))
	if err != nil {
		return n, err
	}
	if b.bytes+n > uploadExtractMaxBytes {
		return n, errArchiveTooLarge
	}
	b.bytes += n
	if err := out.Close(); err != nil {
		return n, err
	}
	return n, nil
}

// pathWithin 判断 child 是否落在 parent 目录内(两边都取绝对路径再比较)。
func pathWithin(parent, child string) bool {
	p, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	c, err := filepath.Abs(child)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(p, c)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// extractErrStatus 把解压错误映射成 HTTP 状态码与中文原因。
// 除"超过解压上限"按 413 返回外,其余都算内容问题(400),文案里带上原始错误便于定位。
func extractErrStatus(err error) (int, string) {
	switch {
	case errors.Is(err, errArchiveUnsafeEntry):
		return http.StatusBadRequest, "压缩包包含非法条目(路径穿越或符号链接)"
	case errors.Is(err, errArchiveTooManyEntries):
		return http.StatusBadRequest, fmt.Sprintf("压缩包条目数超过上限(%d)", uploadExtractMaxEntries)
	case errors.Is(err, errArchiveTooLarge):
		return http.StatusRequestEntityTooLarge, fmt.Sprintf("解压后超过大小上限(%d MB)", uploadExtractMaxBytes>>20)
	default:
		return http.StatusBadRequest, "解压失败: " + err.Error()
	}
}
