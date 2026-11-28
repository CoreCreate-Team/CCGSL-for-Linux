// Package modpack 实现整合包导入转换(等价 Windows 版 CCGSLModpackConverter):
// 解析 Modrinth(modrinth.index.json)/CurseForge(manifest.json)整合包 zip,
// 提取 overrides、按 sha1/环境过滤下载模组、安装加载器(Fabric/Forge/NeoForge),
// 生成可启动的服务器。CurseForge 模组下载需配置 ModpackConverter.CurseForgeApiKey。
package modpack

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// PackFile 一个需要下载的模组文件。
type PackFile struct {
	Path      string `json:"path"`
	URL       string `json:"url"`
	SHA1      string `json:"sha1"`
	EnvClient string `json:"env_client"`
	EnvServer string `json:"env_server"`
	ProjectID int64  `json:"project_id,omitempty"`
	FileID    int64  `json:"file_id,omitempty"`
}

// Info 整合包元信息。
type Info struct {
	Source    string `json:"source"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	MCVersion string `json:"mc_version"`
	Loader    string `json:"loader"`
	LoaderVer string `json:"loader_version"`
	ModCount  int    `json:"mod_count"`
}

var client = &http.Client{Timeout: 30 * time.Minute}

// Parse 解析整合包 zip,返回元信息与需下载文件列表。
func Parse(zipPath string) (*Info, []PackFile, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, nil, fmt.Errorf("打开 zip 失败: %w", err)
	}
	defer zr.Close()
	var mrIndex, cfManifest []byte
	for _, f := range zr.File {
		switch f.Name {
		case "modrinth.index.json":
			mrIndex = readZipFile(f)
		case "manifest.json":
			cfManifest = readZipFile(f)
		}
	}
	if mrIndex != nil {
		info, files, err := parseModrinth(mrIndex)
		if err != nil {
			return nil, nil, err
		}
		if err := validateInfo(info); err != nil {
			return nil, nil, err
		}
		return info, files, nil
	}
	if cfManifest != nil {
		info, files, err := parseCurseForge(cfManifest)
		if err != nil {
			return nil, nil, err
		}
		if err := validateInfo(info); err != nil {
			return nil, nil, err
		}
		return info, files, nil
	}
	return nil, nil, fmt.Errorf("zip 内未找到 modrinth.index.json 或 manifest.json,不是有效的整合包")
}

// validateInfo 校验清单里必须声明的三项(MC 版本 / 加载器类型 / 加载器版本),
// 缺失时提前给出可读中文原因(与桌面端同款措辞)。
func validateInfo(info *Info) error {
	if info == nil {
		return fmt.Errorf("整合包清单解析失败")
	}
	if strings.TrimSpace(info.MCVersion) == "" {
		return fmt.Errorf("无法解析 Minecraft 版本(整合包清单里没有声明游戏版本)")
	}
	switch info.Loader {
	case "forge", "neoforge", "fabric":
	case "quilt":
		return fmt.Errorf("暂不支持 Quilt 加载器整合包(仅支持 forge / neoforge / fabric),请改用 Fabric 版整合包")
	case "":
		return fmt.Errorf("无法解析加载器类型(仅支持 forge / neoforge / fabric;该整合包可能没有声明模组加载器)")
	default:
		return fmt.Errorf("无法解析加载器类型(仅支持 forge / neoforge / fabric,整合包声明的是 %q)", info.Loader)
	}
	if strings.TrimSpace(info.LoaderVer) == "" {
		return fmt.Errorf("无法解析加载器版本(整合包清单里 %s 没有版本号)", info.Loader)
	}
	return nil
}

// Preflight 只读校验一个整合包能不能转换:文件存在、是可读 zip、清单可解析、必需字段齐全、
// CurseForge 包已配置 API Key;不写盘、不下载。导入接口在启动后台转换前先跑一遍,
// 把这些问题变成同步的可读中文错误(400)。
func Preflight(zipPath, apiKey string) (*Info, error) {
	zipPath = strings.TrimSpace(zipPath)
	if zipPath == "" {
		return nil, fmt.Errorf("缺少 zip 上传或 zip_path")
	}
	st, err := os.Stat(zipPath)
	if err != nil {
		return nil, fmt.Errorf("整合包文件不存在: %s", zipPath)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("整合包路径是文件夹而不是 zip 文件: %s", zipPath)
	}
	if st.Size() == 0 {
		return nil, fmt.Errorf("整合包文件是空的(0 字节),请重新下载或重新导出: %s", zipPath)
	}
	info, _, err := Parse(zipPath)
	if err != nil {
		return nil, err
	}
	if err := CheckCurseForgeKey(info, apiKey); err != nil {
		return nil, err
	}
	return info, nil
}

// CheckCurseForgeKey CurseForge 整合包的模组下载走官方 API,没有 Key 就给可读原因;
// 只在确实有模组要下载(ModCount > 0)时才要求 Key。
func CheckCurseForgeKey(info *Info, apiKey string) error {
	if info == nil || info.Source != "curseforge" || info.ModCount == 0 {
		return nil
	}
	if strings.TrimSpace(apiKey) == "" {
		return fmt.Errorf("CurseForge API Key 未配置,请在设置页「整合包转换」填写")
	}
	return nil
}

func readZipFile(f *zip.File) []byte {
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()
	b, _ := io.ReadAll(io.LimitReader(rc, 32<<20))
	return b
}

func parseModrinth(raw []byte) (*Info, []PackFile, error) {
	var doc struct {
		Name      string `json:"name"`
		VersionID string `json:"versionId"`
		Game      string `json:"game"`
		Files     []struct {
			Path      string   `json:"path"`
			Downloads []string `json:"downloads"`
			Env       struct {
				Client string `json:"client"`
				Server string `json:"server"`
			} `json:"env"`
			Hashes struct {
				SHA1 string `json:"sha1"`
			} `json:"hashes"`
		} `json:"files"`
		Dependencies map[string]string `json:"dependencies"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil, nil, fmt.Errorf("modrinth.index.json 解析失败")
	}
	info := &Info{Source: "modrinth", Name: doc.Name, Version: doc.VersionID,
		MCVersion: doc.Dependencies["minecraft"]}
	// 加载器按固定优先级取:dependencies 是 map,遍历顺序随机,不能依赖遍历结果。
	for _, dep := range []struct {
		key, loader string
	}{
		{"fabric-loader", "fabric"},
		{"forge", "forge"},
		{"neoforge", "neoforge"},
		{"quilt-loader", "quilt"},
	} {
		if v := doc.Dependencies[dep.key]; v != "" && info.Loader == "" {
			info.Loader, info.LoaderVer = dep.loader, v
		}
	}
	var files []PackFile
	for _, f := range doc.Files {
		pf := PackFile{Path: f.Path, EnvClient: f.Env.Client, EnvServer: f.Env.Server, SHA1: f.Hashes.SHA1}
		if len(f.Downloads) > 0 {
			pf.URL = f.Downloads[0]
		}
		files = append(files, pf)
	}
	info.ModCount = len(files)
	return info, files, nil
}

func parseCurseForge(raw []byte) (*Info, []PackFile, error) {
	var doc struct {
		Name         string `json:"name"`
		Version      string `json:"version"`
		ManifestType string `json:"manifestType"`
		Minecraft    struct {
			Version    string `json:"version"`
			ModLoaders []struct {
				ID string `json:"id"`
			} `json:"modLoaders"`
		} `json:"minecraft"`
		Files []struct {
			ProjectID int64 `json:"projectID"`
			FileID    int64 `json:"fileID"`
			Required  bool  `json:"required"`
		} `json:"files"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil, nil, fmt.Errorf("manifest.json 解析失败")
	}
	info := &Info{Source: "curseforge", Name: doc.Name, Version: doc.Version,
		MCVersion: doc.Minecraft.Version}
	if len(doc.Minecraft.ModLoaders) > 0 {
		id := doc.Minecraft.ModLoaders[0].ID
		if i := strings.Index(id, "-"); i >= 0 {
			info.Loader, info.LoaderVer = id[:i], id[i+1:]
		}
	}
	var files []PackFile
	for _, f := range doc.Files {
		files = append(files, PackFile{ProjectID: f.ProjectID, FileID: f.FileID})
	}
	info.ModCount = len(files)
	return info, files, nil
}

// ResolveCurseForge 用 API Key 解析 CurseForge fileID → {文件名, 下载地址}。
func ResolveCurseForge(ctx context.Context, fileIDs []int64, apiKey string) (map[int64][2]string, error) {
	body, _ := json.Marshal(map[string]any{"fileIds": fileIDs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.curseforge.com/v1/mods/files", strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (modpack)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 401/403(Key 无效或被风控拦截)与 404(文件已下架)给出可读原因。
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("CurseForge API 拒绝访问(HTTP %d):请检查「设置 → 整合包转换」里的 API Key 是否正确、是否已过期;若 Key 无误,可能是 CurseForge 侧的网络限制(风控/地区)", resp.StatusCode)
		case http.StatusNotFound:
			return nil, fmt.Errorf("CurseForge API 找不到这些模组文件(HTTP 404):整合包可能已被作者删除或下架")
		default:
			return nil, fmt.Errorf("CurseForge API 返回 HTTP %d", resp.StatusCode)
		}
	}
	var v struct {
		Data []struct {
			ID          int64  `json:"id"`
			DisplayName string `json:"displayName"`
			FileName    string `json:"fileName"`
			DownloadURL string `json:"downloadUrl"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil {
		return nil, fmt.Errorf("CurseForge API 响应解析失败")
	}
	out := map[int64][2]string{}
	for _, d := range v.Data {
		name := d.FileName
		if name == "" {
			name = d.DisplayName
		}
		out[d.ID] = [2]string{name, d.DownloadURL}
	}
	return out, nil
}

type State struct {
	Server  string `json:"server_name"`
	Status  string `json:"status"` // idle / converting / done / failed
	Info    *Info  `json:"info,omitempty"`
	LogTail string `json:"log_tail"`
	Error   string `json:"error,omitempty"`
}

type Manager struct {
	mu             sync.Mutex
	directoryGuard func(server, dir string) (release func(), err error)
	state          State
	logBuf         *ringBuf
	busy           bool
	cancel         context.CancelFunc
	// cfg 由 main.go 注入(SetConfig):读取整合包转换的镜像/过滤开关
	// (Download.useBMCLAPI* 与 ModpackConverter.Filter*/CommunityDbUrl)。
	cfg *config.Config
}

type ringBuf struct {
	mu  sync.Mutex
	buf []byte
}

func (r *ringBuf) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.buf = append(r.buf, p...)
	if len(r.buf) > 32*1024 {
		r.buf = r.buf[len(r.buf)-32*1024:]
	}
	r.mu.Unlock()
	return len(p), nil
}

func (r *ringBuf) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
}

func NewManager() *Manager { return &Manager{logBuf: &ringBuf{}} }

// SetConfig 注入配置:BMCLAPI 镜像开关与客户端模组过滤开关(设置 → 下载设置 / 整合包转换),
// 转换开始时读取一次,转换中不再变。
func (m *Manager) SetConfig(cfg *config.Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
}

func (m *Manager) convertOptions() convertOptions {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	return optionsFromConfig(cfg)
}

func (m *Manager) Status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.state
	st.LogTail = m.logBuf.String()
	return map[string]any{"convert": st}
}

// Convert 后台执行整合包转换(独立生命周期)。
func (m *Manager) Convert(zipPath, serverDir, serverName, javaPath, apiKey string,
	register func(coreFile string, loader string) error, onDone func(success bool, errMsg string)) error {
	release, err := m.acquireDirectory(serverName, serverDir)
	if err != nil {
		return err
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return fmt.Errorf("已有转换任务进行中")
	}
	m.busy = true
	m.logBuf.mu.Lock()
	m.logBuf.buf = nil
	m.logBuf.mu.Unlock()
	m.state = State{Server: serverName, Status: "converting"}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.mu.Unlock()

	transferred = true
	go func() {
		defer func() {
			release()
			m.mu.Lock()
			m.busy = false
			m.mu.Unlock()
		}()
		logf := func(format string, args ...any) {
			fmt.Fprintf(m.logBuf, format+"\n", args...)
		}
		coreFile, err := convert(ctx, zipPath, serverDir, javaPath, apiKey, m.convertOptions(), logf)
		m.mu.Lock()
		if ctx.Err() != nil {
			m.state.Status = "failed"
			m.state.Error = "已取消"
		} else if err != nil {
			m.state.Status = "failed"
			m.state.Error = err.Error()
		} else {
			m.state.Status = "done"
			if register != nil {
				if regErr := register(coreFile, loaderOf(coreFile)); regErr != nil {
					m.state.Status = "failed"
					m.state.Error = regErr.Error()
				}
			}
		}
		okFlag := m.state.Status == "done"
		errMsg := m.state.Error
		m.mu.Unlock()
		if onDone != nil {
			onDone(okFlag, errMsg)
		}
	}()
	return nil
}

// Cancel 取消进行中的转换;没有运行中的任务时它同时充当「清除转换记录」(状态机复位为
// idle 并清空日志),任务中心对 modpack-convert 的清除按钮复用的是同一个 POST /api/modpack/cancel。
func (m *Manager) Cancel() {
	m.mu.Lock()
	c := m.cancel
	if m.busy {
		// 转换仍在跑:只取消,不改状态机。
		m.mu.Unlock()
		if c != nil {
			c()
		}
		return
	}
	// busy==false 表示转换 goroutine 已收尾(终态已写好),复位安全。
	m.cancel = nil
	m.state = State{Status: "idle"}
	m.logBuf.mu.Lock()
	m.logBuf.buf = nil
	m.logBuf.mu.Unlock()
	m.mu.Unlock()
}

func loaderOf(coreFile string) string {
	base := filepath.Base(coreFile)
	if strings.HasPrefix(base, "fabric-server") {
		return "fabric"
	}
	return ""
}

func convert(ctx context.Context, zipPath, serverDir, javaPath, apiKey string, opts convertOptions,
	logf func(string, ...any)) (string, error) {
	info, files, err := Parse(zipPath)
	if err != nil {
		return "", err
	}
	logf("整合包: %s v%s (%s / %s-%s / %d 模组)", info.Name, info.Version,
		info.Source, info.Loader, info.MCVersion, info.ModCount)
	_ = os.MkdirAll(serverDir, 0o755)

	// 1. overrides 解包(CurseForge: overrides/ 前缀;Modrinth: overrides 目录)。
	if err := extractOverrides(zipPath, serverDir); err != nil {
		return "", err
	}

	// 2. 模组下载(客户端专用过滤)。
	modsDir := filepath.Join(serverDir, "mods")
	_ = os.MkdirAll(modsDir, 0o755)
	downloaded := 0
	if info.Source == "curseforge" {
		if err := CheckCurseForgeKey(info, apiKey); err != nil {
			return "", err
		}
		var ids []int64
		for _, f := range files {
			ids = append(ids, f.FileID)
		}
		if len(ids) > 0 {
			resolved, err := ResolveCurseForge(ctx, ids, apiKey)
			if err != nil {
				return "", err
			}
			for _, f := range files {
				pair, ok := resolved[f.FileID]
				if !ok {
					logf("警告: fileID %d 未解析,已跳过", f.FileID)
					continue
				}
				if err := downloadFile(ctx, pair[1], filepath.Join(modsDir, safeName(pair[0]))); err != nil {
					logf("警告: %s 下载失败: %v", pair[0], err)
					continue
				}
				downloaded++
			}
		}
	} else {
		for _, f := range files {
			// 客户端专用过滤:server=unsupported 且 client=required 的跳过。
			if f.EnvServer == "unsupported" && (f.EnvClient == "required" || f.EnvClient == "") {
				logf("跳过客户端专用: %s", filepath.Base(f.Path))
				continue
			}
			// 落盘保持整合包里的相对路径(与桌面端一致):mods/ 进 mods、resourcepacks/ 进
			// resourcepacks、shaderpacks/ 进 shaderpacks。
			rel, ok := safeRelPath(f.Path)
			if !ok {
				logf("警告: 跳过不安全的文件路径: %s", f.Path)
				continue
			}
			if isEULAPath(rel) {
				continue
			}
			url := f.URL
			if url == "" && f.SHA1 != "" {
				// 哈希→Modrinth 反查下载地址,受 ModpackConverter.FilterHashModrinth 开关控制。
				if opts.filterHashModrinth {
					if u, err := modrinthVersionFile(ctx, f.SHA1); err == nil {
						url = u
						logf("哈希匹配: %s → Modrinth 提供下载地址", filepath.Base(f.Path))
					}
				} else {
					logf("未启用「哈希 + Modrinth 匹配」,跳过按 sha1 反查下载地址: %s", filepath.Base(f.Path))
				}
			}
			if url == "" {
				logf("警告: %s 无下载地址,已跳过", f.Path)
				continue
			}
			target := filepath.Join(serverDir, filepath.FromSlash(rel))
			if err := downloadFile(ctx, url, target); err != nil {
				logf("警告: %s 下载失败: %v", f.Path, err)
				continue
			}
			downloaded++
		}
	}
	logf("模组下载完成: %d/%d", downloaded, len(files))

	// 2.5 下载后的四层客户端模组过滤(哈希+Modrinth / Mixin / MCmod / 社区数据库)。
	opts.filterClientMods(ctx, serverDir, logf)

	// 3. 加载器/服务端。
	if info.Loader == "fabric" {
		logf("%s 加载器: %s", strings.Title(info.Loader), opts.fabricMirrorNote())
		jar, err := installFabric(ctx, info.MCVersion, info.LoaderVer, serverDir, info.Loader)
		if err != nil {
			return "", err
		}
		logf("Fabric 服务端就绪: %s", jar)
		writeDefaultProperties(serverDir)
		return jar, nil
	}
	if info.Loader == "forge" || info.Loader == "neoforge" {
		if err := installForgeFamily(ctx, javaPath, info.Loader, info.MCVersion, info.LoaderVer,
			serverDir, opts, logf); err != nil {
			return "", err
		}
		logf("Forge/NeoForge 服务端就绪(启动脚本 run.sh)")
		writeDefaultProperties(serverDir)
		return "run.sh", nil
	}
	// 无加载器:Parse 已在 validateInfo 里拒绝,这里只是兜底(不可达)。
	return "", fmt.Errorf("无法解析加载器类型(仅支持 forge / neoforge / fabric)")
}

func writeDefaultProperties(dir string) {
	if _, err := os.Stat(filepath.Join(dir, "server.properties")); err != nil {
		_ = os.WriteFile(filepath.Join(dir, "server.properties"),
			[]byte("server-port=25565\nmotd=CCGSL Modpack Server\nonline-mode=true\n"), 0o644)
	}
}

// The server registration owns the root EULA. An archive cannot confer consent
// or change the EULA of an existing server.
func isEULAPath(path string) bool {
	root, _, _ := strings.Cut(filepath.ToSlash(filepath.Clean(filepath.FromSlash(path))), "/")
	return strings.EqualFold(root, "eula.txt")
}

func modrinthVersionFile(ctx context.Context, sha1 string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.modrinth.com/v2/version_file/"+sha1, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0 (modpack)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var v struct {
		URL string `json:"url"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil || v.URL == "" {
		return "", fmt.Errorf("version_file 解析失败")
	}
	return v.URL, nil
}

func installFabric(ctx context.Context, mcVersion, loaderVer, serverDir, loader string) (string, error) {
	if loaderVer == "" {
		return "", fmt.Errorf("整合包未声明 %s 加载器版本", loader)
	}
	jarName := fmt.Sprintf("fabric-server-mc.%s-loader.%s-launcher.1.0.1.jar", mcVersion, loaderVer)
	url := "https://meta.fabricmc.net/v2/versions/loader/" + mcVersion + "/" + loaderVer + "/1.0.1/server/jar"
	dest := filepath.Join(serverDir, jarName)
	if err := downloadFile(ctx, url, dest); err != nil {
		return "", fmt.Errorf("Fabric 服务端下载失败: %w", err)
	}
	return jarName, nil
}

func installForgeFamily(ctx context.Context, javaPath, loader, mcVersion, loaderVer, serverDir string,
	opts convertOptions, logf func(string, ...any)) error {
	if loaderVer == "" {
		return fmt.Errorf("整合包未声明 %s 加载器版本", loader)
	}
	urls := opts.forgeInstallerURLs(loader, mcVersion, loaderVer)
	logf("%s 安装器: %s", strings.Title(loader), opts.mirrorNoteFor(loader))
	installer := filepath.Join(serverDir, "installer.jar")
	if used, err := downloadFirst(ctx, urls, installer, logf); err != nil {
		return fmt.Errorf("%s 安装器下载失败: %w", strings.Title(loader), err)
	} else {
		logf("%s 安装器已下载: %s", strings.Title(loader), used)
	}
	defer os.Remove(installer)
	if javaPath == "" {
		javaPath = "java"
	}
	cmd := exec.CommandContext(ctx, javaPath, "-jar", "installer.jar", "--installServer")
	cmd.Dir = serverDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s 安装器执行失败: %v\n%s", strings.Title(loader), err, tailOf(string(out), 800))
	}
	logf("%s 安装器完成", strings.Title(loader))
	// 生成启动脚本(官方 run.sh 依赖用户输入,重写为直启)。
	// 参数文件必须扫出来,不能按 Forge 的 maven 路径硬拼:
	//   Forge     → libraries/net/minecraftforge/forge/<mc>-<ver>/unix_args.txt
	//   NeoForge  → libraries/net/neoforged/neoforge/<ver>/unix_args.txt
	userArgs := findArgFile(serverDir, "unix_args.txt")
	if userArgs == "" {
		userArgs = findArgFile(serverDir, "win_args.txt")
	}
	if userArgs == "" {
		// 找不到参数文件时退回按加载器拼路径。
		userArgs = forgeFamilyArgsPath(loader, mcVersion, loaderVer)
		logf("警告: 未找到 unix_args.txt,run.sh 按默认路径拼装: %s", userArgs)
	} else {
		logf("启动参数文件: %s", userArgs)
	}
	_ = os.WriteFile(filepath.Join(serverDir, "run.sh"),
		[]byte(fmt.Sprintf("#!/bin/sh\ncd \"$(dirname \"$0\")\"\nexec \"%s\" @user_jvm_args.txt @%s \"$@\"\n",
			javaPath, userArgs)), 0o755)
	_ = os.WriteFile(filepath.Join(serverDir, "user_jvm_args.txt"),
		[]byte("-Xmx4G -Xms1G\n"), 0o644)
	return nil
}

// forgeFamilyArgsPath 按加载器给出参数文件的默认相对路径(找不到实物时的兜底)。
func forgeFamilyArgsPath(loader, mcVersion, loaderVer string) string {
	if loader == "neoforge" {
		return fmt.Sprintf("libraries/net/neoforged/neoforge/%s/unix_args.txt", loaderVer)
	}
	return fmt.Sprintf("libraries/net/minecraftforge/forge/%s-%s/unix_args.txt", mcVersion, loaderVer)
}

// findArgFile 在 <dir>/libraries 下递归查找指定文件名,返回相对 dir 的 '/' 分隔路径。
func findArgFile(dir, fileName string) string {
	libs := filepath.Join(dir, "libraries")
	var found string
	_ = filepath.WalkDir(libs, func(p string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if d.IsDir() || d.Name() != fileName {
			return nil
		}
		if rel, rerr := filepath.Rel(dir, p); rerr == nil {
			found = filepath.ToSlash(rel)
		}
		return nil
	})
	return found
}

func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func safeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 {
			return -1
		}
		return r
	}, name)
	return name
}

// safeRelPath 校验并规范化清单里的相对路径:拒绝绝对路径、Windows 分隔符与任何 ".." 段,
// 返回 '/' 分隔的安全相对路径。
func safeRelPath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return p, true
}

func downloadFile(ctx context.Context, url, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0 (modpack)")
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
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
}

func extractOverrides(zipPath, serverDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	extracted := 0
	for _, f := range zr.File {
		name := strings.TrimPrefix(f.Name, "overrides/")
		if f.Name == name || strings.Contains(name, "..") || isEULAPath(name) {
			continue
		}
		target := filepath.Join(serverDir, filepath.FromSlash(name))
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(serverDir)+string(os.PathSeparator)) {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(target)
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
		extracted++
	}
	if extracted == 0 {
		// Modrinth 无 overrides 目录时不报错。
		return nil
	}
	return nil
}
