package api

// Java 安装走「后台任务 + 进度查询」:POST 立即返回,GET 轮询进度,POST cancel 取消
// (与 updateState 同一写法,前端按 500ms 轮询 /api/java/install/status)。

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
)

const (
	javaBusyMsg   = "已有 Java 正在下载安装,请稍候…"
	javaNotFound  = "当前没有正在进行的 Java 下载安装任务"
	javaIdleMsg   = "空闲"
	javaCancelMsg = "正在取消…"
	// javaTaskID 是任务中心(/api/tasks)里 Java 安装任务的固定 ID
	// (状态机同时只允许一个安装任务,所以 ID 恒定)。
	javaTaskID = "java-install"

	// javaAssetResolveTimeout 是「向 Adoptium 问下载地址」的超时:只是取一个 asset 列表,
	// 上游卡住时不能让用户一直等(下载与解压另有各自的 ctx)。
	javaAssetResolveTimeout = 45 * time.Second
	// javaProgressSampleEvery 是进度采样(算速率/推送阶段)的最小间隔:更快只是无谓的
	// 状态机加锁与前端刷新(前端按 500ms 轮询进度)。
	javaProgressSampleEvery = 150 * time.Millisecond
	// javaDownloadBufSize 是下载的读缓冲(128KB:大文件下系统调用次数与内存的折中)。
	javaDownloadBufSize   = 128 * 1024
	javaArchiveMaxBytes   = 1 << 30
	javaExtractMaxBytes   = 4 << 30
	javaExtractMaxEntries = 50000
)

// javaInstallState 是 Java 安装任务的共享状态(idle/running/done/failed/cancelled)。
type javaInstallState struct {
	sync.Mutex
	Status   string
	Pct      int
	Received int64
	Total    int64
	Message  string
	Error    string
	JavaPath string
	JavaExe  string
	// Speed 为最近一次采样的速度(字节/秒),仅下载阶段有意义。
	Speed  int64
	Source string
	Major  int
	// Name 是本次任务的显示名(Adoptium/Microsoft 为压缩包文件名,芯创云为版本目录名),
	// 任务中心与前端提示行用它拼「下载安装 Java XX」这类标题。
	Name  string
	Start time.Time
	// Finished 为进入终态的时间(零值表示仍在进行/尚未跑过)。
	Finished time.Time

	// cancel 非空即表示有安装任务在进行(并可用于中断 worker)。
	cancel     context.CancelFunc
	ctx        context.Context
	committing bool
}

func newJavaInstallState() *javaInstallState {
	return &javaInstallState{Status: "idle", Message: javaIdleMsg}
}

// errJavaCancelled 表示安装被用户取消(worker 用它区分取消与真实错误)。
var errJavaCancelled = errors.New("java install cancelled")

// snapshot 返回一份不含内部字段的副本(可直接 JSON 序列化)。
func (s *javaInstallState) snapshot() map[string]any {
	s.Lock()
	defer s.Unlock()
	return map[string]any{
		"status":          s.Status,
		"pct":             s.Pct,
		"received":        s.Received,
		"total":           s.Total,
		"speed":           s.Speed,
		"message":         s.Message,
		"error":           s.Error,
		"java":            s.JavaPath,
		"java_executable": s.JavaExe,
		"source":          s.Source,
		"major":           s.Major,
		"name":            s.Name,
	}
}

// begin 进入 running;已有任务在跑时返回 false(并发安装直接拒绝)。
// name 是显示名(压缩包文件名 / 芯创云版本目录名),用于任务中心与前端标题。
func (s *javaInstallState) begin(source string, major int, name, msg string) bool {
	s.Lock()
	defer s.Unlock()
	if s.cancel != nil {
		return false
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.committing = false
	s.Status, s.Pct, s.Received, s.Total, s.Speed = "running", 0, 0, 0, 0
	s.Message, s.Error, s.JavaPath, s.JavaExe = msg, "", "", ""
	s.Source, s.Major, s.Name, s.Start = source, major, name, time.Now()
	s.Finished = time.Time{}
	return true
}

// phase 更新阶段文案与进度;pct<0 表示不确定态,received/total<0 表示不更新。
func (s *javaInstallState) phase(msg string, pct int, received, total int64) {
	s.Lock()
	defer s.Unlock()
	if s.Status != "running" {
		return
	}
	s.Message = msg
	if pct >= 0 {
		s.Pct = pct
	}
	if received >= 0 {
		s.Received = received
	}
	if total >= 0 {
		s.Total = total
	}
}

func (s *javaInstallState) setSpeed(v int64) {
	s.Lock()
	s.Speed = v
	s.Unlock()
}

// finish 结束任务并释放占位,允许下一次安装。
func (s *javaInstallState) finish(status, javaPath, errMsg string) {
	s.Lock()
	defer s.Unlock()
	s.Status = status
	s.Error = errMsg
	s.Finished = time.Now()
	switch status {
	case "done":
		s.Pct, s.Speed = 100, 0
		s.JavaPath = javaPath
		s.JavaExe = filepath.Join(javaPath, "bin", "java")
		s.Message = "安装完成"
	case "failed":
		s.Pct, s.Speed = 0, 0
		s.Message = "安装失败: " + errMsg
	case "cancelled":
		s.Pct, s.Speed = 0, 0
		s.Message = "已取消安装"
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
		s.ctx = nil
	}
}

// taskView 把当前 Java 安装状态投影成任务中心视图。
// 没有跑过任何任务时返回 ok=false;跑完的任务保留在终态,因此「进行中」和「已结束」都能看到。
func (s *javaInstallState) taskView() (TaskView, bool) {
	s.Lock()
	defer s.Unlock()
	if s.Status == "" || s.Status == "idle" {
		return TaskView{}, false
	}
	title := "下载安装 Java"
	switch {
	case s.Major > 0:
		title = fmt.Sprintf("下载安装 Java %d", s.Major)
	case s.Name != "":
		title = "下载安装 " + s.Name
	}
	progress := -1.0
	detail := s.Message
	switch s.Status {
	case "running":
		// 解压阶段总量不可比(压缩包大小 ≠ 解压后大小),一律按不确定态展示。
		if s.Total > 0 && !javaExtractPhase(s.Message) {
			progress = float64(s.Received) * 100 / float64(s.Total)
			if progress > 100 {
				progress = 100
			}
			detail = fmt.Sprintf("%s · 已下载 %s / %s", s.Message, humanMB(s.Received), humanMB(s.Total))
		}
		if s.Speed > 0 && !javaExtractPhase(s.Message) {
			detail += " · " + humanRate(s.Speed)
		}
	case "done":
		progress = 100
		if s.JavaPath != "" {
			detail = "安装完成: " + s.JavaPath
		}
	case "failed":
		if s.Error != "" {
			detail = s.Error
		}
	}
	v := TaskView{
		ID: javaTaskID, Kind: "install", Title: title,
		Progress: progress, Status: mapGenericStatus(s.Status), Detail: detail,
		Created: s.Start.Unix(),
		Cancel:  s.Status == "running" && !s.committing,
	}
	if !s.Finished.IsZero() {
		v.Finished = s.Finished.Unix()
	}
	return v, true
}

// javaExtractPhase 判断阶段文案是否属于解压/校验(此时不能用下载字节数算百分比)。
func javaExtractPhase(msg string) bool {
	return strings.Contains(msg, "解压") || strings.Contains(msg, "校验")
}

// cancelRun 取消正在进行的安装,返回是否确实取消了。
func (s *javaInstallState) cancelRun() bool {
	s.Lock()
	defer s.Unlock()
	if s.cancel == nil || s.committing {
		return false
	}
	s.cancel()
	return true
}

func (s *javaInstallState) running() bool {
	s.Lock()
	defer s.Unlock()
	return s.cancel != nil
}

// ---- HTTP ----

// javaInstallStatus 返回安装任务的实时进度(前端 500ms 轮询)。
func (h *Handler) javaInstallStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.javaInstall.snapshot())
}

// javaInstallCancel 取消正在进行的安装。
func (h *Handler) javaInstallCancel(w http.ResponseWriter, r *http.Request) {
	if !h.javaInstall.cancelRun() {
		writeErr(w, 400, javaNotFound)
		return
	}
	h.javaInstall.Lock()
	if h.javaInstall.Status == "running" {
		h.javaInstall.Message = javaCancelMsg
	}
	h.javaInstall.Unlock()
	writeJSON(w, map[string]any{"ok": true, "cancelling": true})
}

// installJava 发起 Adoptium / Microsoft 的 JDK 安装。
// 同步阶段只解析下载地址(失败可立即报错),下载+解压交给后台任务并立即返回 started。
func (h *Handler) installJava(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Major  int    `json:"major"`
		Source string `json:"source"` // adoptium(默认) / microsoft
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.Major < 8 || p.Major > 30 {
		writeErr(w, 400, "major 无效(8~30)")
		return
	}
	// 已装了**同一个 major** 才复用(老前端兼容:仍然返回 ok/reused/java)。
	//
	// 已装了**同一个 major** 才复用(老前端兼容:仍然返回 ok/reused/java);
	// 不能挑"比需求更高的版本" —— MC ≤1.16.5 的 Java 8 核心在 Java 21 上会拒绝启动。
	// 响应里始终带上真实版本(前端文案必须写实际版本);「挑最接近版本」的语义保留在
	// **为服务器挑 Java** 的路径上(java.PickForMajor)。
	if d, ok := java.PickExactMajor(java.Detect(h.cfg.Dir), p.Major); ok {
		writeJSON(w, map[string]any{
			"ok": true, "reused": true, "java": d.Path,
			"major": d.Major, "version": d.Version, "requested_major": p.Major,
		})
		return
	}
	// 并发安装直接拒绝(中文明确提示)。
	if h.javaInstall.running() {
		writeErr(w, 400, javaBusyMsg)
		return
	}
	src := strings.ToLower(strings.TrimSpace(p.Source))
	if src != "microsoft" {
		src = "adoptium"
	}
	ctx, cancel := context.WithTimeout(context.Background(), javaAssetResolveTimeout)
	defer cancel()
	var url, name string
	var err error
	if src == "microsoft" {
		url, name, err = java.MicrosoftAsset(p.Major)
	} else {
		url, name, err = java.AdoptiumAsset(ctx, p.Major)
	}
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if !h.javaInstall.begin(src, p.Major, name, "正在连接下载源…") {
		writeErr(w, 400, javaBusyMsg)
		return
	}
	go h.runJavaInstall(h.javaInstall, name, func(context.Context) (string, string, int64, error) {
		return url, name, 0, nil
	})
	writeJSON(w, map[string]any{"ok": true, "started": true, "file": name})
}

// javaOpenlistInstall 发起芯创云 OpenList 上的 JDK 安装。
// 解析 raw_url / 下载 / 解压三段都走同一套状态机,解析阶段先给「正在解析下载地址…」。
func (h *Handler) javaOpenlistInstall(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Dir string `json:"dir"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || strings.TrimSpace(p.Dir) == "" {
		writeErr(w, 400, "缺少 dir")
		return
	}
	if h.javaInstall.running() {
		writeErr(w, 400, javaBusyMsg)
		return
	}
	dir := strings.TrimSpace(p.Dir)
	major := openlistMajorOf(dir)
	if major == 0 || !validJavaInstallName(dir) || !strings.HasPrefix(strings.ToLower(dir), "jdk") {
		writeErr(w, 400, "无效的 Java 版本目录")
		return
	}
	if !h.javaInstall.begin("openlist", major, dir, "正在解析下载地址…") {
		writeErr(w, 400, javaBusyMsg)
		return
	}
	go h.runJavaInstall(h.javaInstall, dir, func(ctx context.Context) (string, string, int64, error) {
		return java.OpenlistArchive(ctx, dir)
	})
	writeJSON(w, map[string]any{"ok": true, "started": true, "dir": dir})
}

// openlistMajorOf 从版本目录名(如 jdk-21.0.1)提取主版本号,失败返回 0。
func openlistMajorOf(dir string) int {
	for _, part := range strings.FieldsFunc(dir, func(c rune) bool { return c < '0' || c > '9' }) {
		if v, err := strconv.Atoi(part); err == nil && v >= 8 && v <= 30 {
			return v
		}
	}
	return 0
}

// runJavaInstall 是后台安装 worker:解析(可选)→ 下载 → 解压 → 记录最终 Java 路径。
// resolve 返回真实下载地址、压缩包文件名和已知大小。
func (h *Handler) runJavaInstall(st *javaInstallState, displayName string, resolve func(context.Context) (string, string, int64, error)) {
	st.Lock()
	ctx, major := st.ctx, st.Major
	st.Unlock()
	path, err := h.prepareJavaInstall(ctx, st, displayName, major, resolve)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, errJavaCancelled) {
			st.finish("cancelled", "", "")
		} else {
			st.finish("failed", "", err.Error())
		}
		return
	}
	h.cfg.Set("Software", "installedJavaMajor", major)
	st.finish("done", path, "")
}

func (h *Handler) prepareJavaInstall(ctx context.Context, st *javaInstallState, displayName string, major int,
	resolve func(context.Context) (string, string, int64, error)) (string, error) {
	st.phase("正在解析下载地址…", 0, 0, 0)
	raw, archiveName, total, err := resolve(ctx)
	if err != nil {
		return "", err
	}
	if !validJavaInstallName(archiveName) || javaArchiveStem(archiveName) == archiveName || !validJavaInstallName(displayName) {
		return "", errors.New("下载源没有提供有效的 JDK 压缩包文件名")
	}
	dst := h.cfg.Path("Java")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return "", fmt.Errorf("创建 Java 目录失败: %w", err)
	}
	if info, err := os.Lstat(dst); err != nil || !info.IsDir() {
		return "", errors.New("Java 安装目录不是普通目录")
	}
	target := filepath.Join(dst, javaArchiveStem(displayName))
	if _, err := os.Lstat(target); err == nil {
		home, err := verifiedJavaHome(target, major)
		if err == nil && ctx.Err() != nil {
			return "", errJavaCancelled
		}
		return home, err
	} else if !os.IsNotExist(err) {
		return "", err
	}
	stageRoot := filepath.Join(dst, ".ccgsl-java-staging")
	if err := os.Mkdir(stageRoot, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if info, err := os.Lstat(stageRoot); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("Java 暂存目录不安全")
	}
	stage, err := os.MkdirTemp(stageRoot, "install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "archive-"+archiveName)

	st.phase("正在下载…", 0, 0, max(0, total))
	if err := javaDownloadToFile(ctx, st, raw, tmp, total); err != nil {
		return "", fmt.Errorf("下载失败: %w", err)
	}

	st.phase("正在解压…", -1, -1, -1)
	unpacked := filepath.Join(stage, "unpacked")
	if err := javaExtractArchive(ctx, st, tmp, unpacked); err != nil {
		return "", fmt.Errorf("解压失败: %w", err)
	}
	st.phase("正在校验 Java…", -1, -1, -1)
	home, err := verifiedJavaHome(unpacked, major)
	if err != nil {
		return "", err
	}
	st.Lock()
	if ctx.Err() != nil {
		st.Unlock()
		return "", errJavaCancelled
	}
	st.committing = true
	st.Unlock()
	// Reserve the destination without replacing even an empty existing folder.
	// Publish the validated JDK as one rename inside the owned reservation.
	if err := os.Mkdir(target, 0o700); err != nil {
		return "", fmt.Errorf("Java 安装目标已存在或无法创建: %w", err)
	}
	finalHome := filepath.Join(target, "jdk")
	if err := os.Rename(home, finalHome); err != nil {
		_ = os.Remove(target)
		return "", fmt.Errorf("无法发布已校验的 Java: %w", err)
	}
	return finalHome, nil
}

func validJavaInstallName(name string) bool {
	return name != "." && filepath.IsLocal(name) && filepath.Base(name) == name &&
		!strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "\\\x00\r\n")
}

func javaArchiveStem(name string) string {
	for _, ext := range []string{".tar.gz", ".tgz", ".zip"} {
		if strings.HasSuffix(strings.ToLower(name), ext) {
			return name[:len(name)-len(ext)]
		}
	}
	return name
}

func verifiedJavaHome(root string, major int) (string, error) {
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return "", errors.New("Java 安装目录不是普通目录")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	candidates := []string{root}
	for _, d := range dirs {
		if d.IsDir() {
			candidates = append(candidates, filepath.Join(root, d.Name()))
		}
	}
	var home string
	for _, dir := range candidates {
		exe := filepath.Join(dir, "bin", "java")
		real, err := filepath.EvalSymlinks(exe)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(dir, real)
		info, statErr := os.Stat(real)
		if err != nil || !filepath.IsLocal(rel) || statErr != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		if home != "" {
			return "", errors.New("安装包内有多个 Java 执行入口")
		}
		home = dir
	}
	if home == "" || java.MajorAt(filepath.Join(home, "bin", "java")) != major {
		return "", fmt.Errorf("没有找到可执行的本机 Java %d，已保留现有安装", major)
	}
	return home, nil
}

// javaDownloadToFile 流式下载并按字节上报进度(总量未知时给出已下载字节与不确定态)。
func javaDownloadToFile(ctx context.Context, st *javaInstallState, raw, dst string, knownTotal int64) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0")
	resp, err := (&http.Client{Timeout: 0}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	total := knownTotal
	if total <= 0 && resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	if total > javaArchiveMaxBytes || (knownTotal > 0 && resp.ContentLength >= 0 && knownTotal != resp.ContentLength) {
		return errors.New("JDK 下载大小超限或与源文件不符")
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	buf := make([]byte, javaDownloadBufSize)
	var received int64
	lastRecv, lastTick := int64(0), time.Now()
	for {
		if ctx.Err() != nil {
			return errJavaCancelled
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if received+int64(n) > javaArchiveMaxBytes || (total > 0 && received+int64(n) > total) {
				return errors.New("JDK 下载大小超限或与源文件不符")
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			received += int64(n)
			if now := time.Now(); now.Sub(lastTick) >= javaProgressSampleEvery {
				elapsed := now.Sub(lastTick).Seconds()
				if elapsed > 0 {
					st.setSpeed(int64(float64(received-lastRecv) / elapsed))
				}
				pct := 0
				msg := fmt.Sprintf("正在下载… 已下载 %s", humanMB(received))
				if total > 0 {
					pct = int(received * 100 / total)
					if pct > 100 {
						pct = 100
					}
					msg = fmt.Sprintf("正在下载… %d%%", pct)
				}
				st.phase(msg, pct, received, total)
				lastRecv, lastTick = received, now
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if received == 0 || (total > 0 && received != total) {
		return errors.New("JDK 下载不完整")
	}
	if err := out.Close(); err != nil {
		return err
	}
	pct := 100
	if total > 0 && received < total {
		pct = int(received * 100 / total)
	}
	st.setSpeed(0)
	st.phase(fmt.Sprintf("下载完成 %s,正在解压…", humanMB(received)), pct, received, total)
	return nil
}

// javaExtractArchive 按扩展名选择 zip / tar.gz 解压。
func javaExtractArchive(ctx context.Context, st *javaInstallState, archive, dest string) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if strings.HasSuffix(strings.ToLower(archive), ".zip") {
		return javaExtractZip(ctx, archive, dest)
	}
	return javaExtractTarGz(ctx, st, archive, dest)
}

func javaExtractZip(ctx context.Context, archive, dest string) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer z.Close()
	if len(z.File) > javaExtractMaxEntries {
		return errors.New("JDK 压缩包条目过多")
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	var total uint64
	for _, entry := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := filepath.Clean(entry.Name)
		if !safeJavaEntry(entry.Name, name) {
			return errors.New("JDK 压缩包含有非法文件路径")
		}
		if entry.Mode().IsDir() {
			if err := makeJavaEntryDirs(root, name); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > javaExtractMaxBytes-total {
			return errors.New("JDK 压缩包包含无效文件或解压大小超限")
		}
		total += entry.UncompressedSize64
		in, err := entry.Open()
		if err != nil {
			return err
		}
		err = writeJavaEntry(ctx, root, name, entry.Mode(), in, int64(entry.UncompressedSize64))
		in.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// javaExtractTarGz 是 java.ExtractTarGz 的可取消版本,按已解压字节更新阶段文案。
func javaExtractTarGz(ctx context.Context, st *javaInstallState, tarGz, dest string) error {
	f, err := os.Open(tarGz)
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
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	type symlink struct{ path, target string }
	var links []symlink
	var written, files int64
	entries := 0
	lastTick := time.Now()
	for {
		if ctx.Err() != nil {
			return errJavaCancelled
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		entries++
		if entries > javaExtractMaxEntries {
			return errors.New("JDK 压缩包条目过多")
		}
		rel := filepath.Clean(hdr.Name)
		if rel == "." && hdr.Typeflag == tar.TypeDir {
			continue
		}
		if !safeJavaEntry(hdr.Name, rel) {
			return errors.New("JDK 压缩包含有非法文件路径")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := makeJavaEntryDirs(root, rel); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > javaExtractMaxBytes-written {
				return errors.New("JDK 压缩包解压大小超限")
			}
			if err := writeJavaEntry(ctx, root, rel, hdr.FileInfo().Mode(), tr, hdr.Size); err != nil {
				return err
			}
			written += hdr.Size
			if now := time.Now(); now.Sub(lastTick) >= javaProgressSampleEvery {
				st.phase(fmt.Sprintf("正在解压… 已解压 %s", humanMB(written)), -1, -1, -1)
				lastTick = now
			}
			files++
		case tar.TypeSymlink:
			link := hdr.Linkname
			if filepath.IsAbs(link) || !safeJavaEntry(link, filepath.Join(filepath.Dir(rel), link)) {
				return errors.New("JDK 压缩包含有越界链接")
			}
			links = append(links, symlink{rel, link})
		default:
			return errors.New("JDK 压缩包包含不支持的文件类型")
		}
	}
	// Consume the gzip footer so a bad CRC fails before publication.
	if extra, err := io.Copy(io.Discard, io.LimitReader(javaInstallReader{ctx, gz}, 1<<20)); err != nil || extra == 1<<20 {
		return errors.New("JDK 压缩包尾部无效")
	}
	for _, link := range links {
		if err := makeJavaEntryDirs(root, filepath.Dir(link.path)); err != nil {
			return err
		}
		// No links are present while archive file contents are being written.
		if err := os.Symlink(link.target, filepath.Join(dest, link.path)); err != nil {
			return err
		}
	}
	st.phase(fmt.Sprintf("解压完成(%d 个文件),正在校验…", files), -1, -1, -1)
	return nil
}

func safeJavaEntry(original, clean string) bool {
	return clean != "." && filepath.IsLocal(clean) && !strings.ContainsAny(original, "\\\x00\r\n")
}

func writeJavaEntry(ctx context.Context, root *os.Root, name string, mode os.FileMode, in io.Reader, size int64) error {
	if err := makeJavaEntryDirs(root, filepath.Dir(name)); err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(javaInstallReader{ctx, in}, size+1))
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if n != size {
		return errors.New("JDK 压缩包条目大小不符")
	}
	return closeErr
}

func makeJavaEntryDirs(root *os.Root, rel string) error {
	if rel == "." {
		return nil
	}
	dir := ""
	for part := range strings.SplitSeq(rel, string(os.PathSeparator)) {
		dir = filepath.Join(dir, part)
		if err := root.Mkdir(dir, 0o755); err != nil {
			info, statErr := root.Lstat(dir)
			if !os.IsExist(err) || statErr != nil || !info.IsDir() {
				return err
			}
		}
	}
	return nil
}

type javaInstallReader struct {
	ctx context.Context
	io.Reader
}

func (r javaInstallReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buf)
}

// humanMB 把字节数格式化为人类可读的大小(阶段文案用;前端仍按字节数自行显示)。
func humanMB(n int64) string {
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/1024/1024)
}

// ---- 任务中心:清除记录(追加实现) ----

// javaInstallClear 清除 Java 安装任务的记录(任务中心「清除记录」):只有在没有安装
// 任务运行时才允许,把状态机重置回 idle,条目随即从任务中心消失。
func (h *Handler) javaInstallClear(w http.ResponseWriter, r *http.Request) {
	s := h.javaInstall
	s.Lock()
	defer s.Unlock()
	if s.cancel != nil || s.Status == "running" {
		writeErr(w, 400, "Java 安装正在进行中,无法清除记录")
		return
	}
	if s.Status == "" || s.Status == "idle" {
		writeErr(w, 400, javaNotFound)
		return
	}
	s.Status, s.Pct, s.Received, s.Total, s.Speed = "idle", 0, 0, 0, 0
	s.Message, s.Error, s.JavaPath, s.JavaExe = javaIdleMsg, "", "", ""
	s.Source, s.Name, s.Major = "", "", 0
	s.Start, s.Finished = time.Time{}, time.Time{}
	writeJSON(w, map[string]any{"ok": true, "task_id": javaTaskID})
}

// javaInstallTaskView 供任务中心附加 cancel_url / clear_url(与 tasks_async.go 的
// 注册表任务保持同一套前端契约:按钮只认后端给的端点)。
func (s *javaInstallState) listURLs(v *TaskView) {
	if v.Status == "running" {
		v.CancelURL = "/api/java/install/cancel"
		return
	}
	v.ClearURL = "/api/java/install/clear"
}
