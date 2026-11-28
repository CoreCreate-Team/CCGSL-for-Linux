package steam

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	tmodAppID         = "1281930"
	tmodGameKey       = "egg-tmodloader"
	tmodInstallDir    = ".ccgsl-tmodloader"
	tmodProgram       = tmodInstallDir + "/install/launch.sh"
	tmodVersionDir    = "install"
	tmodAssetName     = "tModLoader.zip"
	tmodGitHubAPI     = "https://api.github.com/repos/tModLoader/tModLoader/releases/"
	tmodGitHubRelease = "https://github.com/tModLoader/tModLoader/releases/download/"
	tmodArchiveLimit  = 160 << 20
	tmodExpandedLimit = 450 << 20
	tmodEntriesLimit  = 5000
)

var tmodVersionRE = regexp.MustCompile(`^v[1-9][0-9]*(\.[0-9]+){2,4}$`)

func tmodLoaderGame() Game {
	return Game{
		Key: tmodGameKey, AppID: tmodAppID, ClientAppID: tmodAppID, NameCN: "泰拉瑞亚模组服", NameEN: "tModLoader",
		DirectInstall: true, Anonymous: true, Program: tmodProgram, StopCommand: "exit", StartupDone: "Type 'help' for a list of commands",
		Ports: []int{7777}, Tip: "从 GitHub 官方发行版下载，自带私有 .NET 8。世界与模组保存在服务器目录。",
		Args: []string{"-ip", "{{SERVER_IP}}", "-port", "{{SERVER_PORT}}", "-noupnp", "-maxplayers", "{{MAX_PLAYERS}}",
			"-world", "../../../Worlds/{{WORLD_NAME}}.wld", "-worldname", "{{WORLD_NAME}}", "-autocreate", "{{WORLD_SIZE}}"},
		Variables: []EggVariable{
			{Name: "tModLoader 版本", EnvVariable: "VERSION", DefaultValue: "latest", Description: "latest 或 GitHub 发行标签，例如 v2026.09.3.1", UserViewable: true, UserEditable: true},
			{Name: "监听地址", EnvVariable: "SERVER_IP", DefaultValue: "0.0.0.0", Description: "仅本机访问可填 127.0.0.1", UserViewable: true, UserEditable: true},
			{Name: "服务器端口", EnvVariable: "SERVER_PORT", DefaultValue: "7777", UserViewable: true, UserEditable: true},
			{Name: "世界名称", EnvVariable: "WORLD_NAME", DefaultValue: "world", UserViewable: true, UserEditable: true},
			{Name: "世界大小", EnvVariable: "WORLD_SIZE", DefaultValue: "1", Description: "1 小型，2 中型，3 大型", UserViewable: true, UserEditable: true},
			{Name: "最大玩家数", EnvVariable: "MAX_PLAYERS", DefaultValue: "8", UserViewable: true, UserEditable: true},
		},
	}
}

func tmodVersion(requested string) string {
	if value := strings.TrimSpace(requested); value != "" {
		return value
	}
	return "latest"
}

// ValidateDirectInstall runs before the web API creates a server record.
func ValidateDirectInstall(game Game, branch string, vars map[string]string) error {
	if !game.DirectInstall {
		return nil
	}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return errors.New("独立 tModLoader 部署支持 Linux AMD64 和 ARM64")
	}
	return validateTmodVariables(branch, vars)
}

// MatchesDirectInstallRecord prevents a direct install into a differently registered server.
func MatchesDirectInstallRecord(game Game, kind, appid, program string) bool {
	return kind == "steam" && appid == game.AppID && sameProgram(program, game.Program)
}

func validateTmodVariables(branch string, vars map[string]string) error {
	version := tmodVersion(vars["VERSION"])
	if version != "latest" && !tmodVersionRE.MatchString(version) {
		return errors.New("tModLoader 版本应填写 latest 或 GitHub 发行标签，例如 v2026.09.3.1")
	}
	if strings.TrimSpace(branch) != "" {
		return errors.New("tModLoader 独立部署通过 VERSION 选择 GitHub 版本")
	}
	if s := vars["WORLD_NAME"]; s != "" && (s == "." || s == ".." || strings.TrimSpace(s) != s ||
		strings.HasPrefix(s, "-") || len([]rune(s)) > 48 || strings.ContainsAny(s, "/\\:*?\"<>|") || strings.IndexFunc(s, unicode.IsControl) >= 0) {
		return errors.New("tModLoader 世界名称须为 1 到 48 字的普通文件名")
	}
	if s := vars["SERVER_IP"]; s != "" && net.ParseIP(s) == nil {
		return errors.New("tModLoader 监听地址必须是 IP 地址")
	}
	for _, bound := range []struct {
		name string
		max  int
	}{{"SERVER_PORT", 65535}, {"MAX_PLAYERS", 255}, {"WORLD_SIZE", 3}} {
		if raw := vars[bound.name]; raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > bound.max || strconv.Itoa(n) != raw {
				return fmt.Errorf("%s 范围为 1 到 %d", bound.name, bound.max)
			}
		}
	}
	return nil
}

type tmodRelease struct {
	Tag  string `json:"tag"`
	SHA  string `json:"sha256"`
	URL  string `json:"-"`
	Size int64  `json:"size"`
}

func resolveTmodRelease(ctx context.Context, client *http.Client, api, requested string) (tmodRelease, error) {
	requested = tmodVersion(requested)
	if requested != "latest" && !tmodVersionRE.MatchString(requested) {
		return tmodRelease{}, errors.New("tModLoader 发行标签无效")
	}
	route := "latest"
	if requested != "latest" {
		route = "tags/" + requested
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+route, nil)
	if err != nil {
		return tmodRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "CCGSL-Linux")
	res, err := client.Do(req)
	if err != nil {
		return tmodRelease{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return tmodRelease{}, fmt.Errorf("读取 tModLoader 官方发行版失败 (HTTP %d)", res.StatusCode)
	}
	var release struct {
		Tag    string `json:"tag_name"`
		Draft  bool
		Assets []struct {
			Name   string
			Size   int64
			Digest string
			URL    string `json:"browser_download_url"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&release); err != nil {
		return tmodRelease{}, errors.New("GitHub tModLoader 发行信息无效")
	}
	if release.Draft || !tmodVersionRE.MatchString(release.Tag) || (requested != "latest" && release.Tag != requested) {
		return tmodRelease{}, errors.New("GitHub 返回的 tModLoader 发行版本不匹配")
	}
	expectedURL := tmodGitHubRelease + release.Tag + "/" + tmodAssetName
	for _, a := range release.Assets {
		if a.Name != tmodAssetName {
			continue
		}
		digest, ok := strings.CutPrefix(a.Digest, "sha256:")
		hash, err := hex.DecodeString(digest)
		if !ok || err != nil || len(hash) != sha256.Size || a.Size <= 0 || a.Size > tmodArchiveLimit || a.URL != expectedURL {
			continue
		}
		return tmodRelease{Tag: release.Tag, SHA: strings.ToLower(digest), URL: expectedURL, Size: a.Size}, nil
	}
	return tmodRelease{}, errors.New("发行版没有可核验的官方 tModLoader.zip")
}

func allowedTmodDownloadURL(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return false
	}
	switch u.Hostname() {
	case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	}
	return false
}

func downloadTmodZIP(ctx context.Context, client *http.Client, target string, release tmodRelease, progress func(float64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, release.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	res, err := client.Do(req)
	if err != nil {
		// Redirect URLs can contain signed query strings.
		return errors.New("GitHub tModLoader 压缩包下载连接失败")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || (res.ContentLength >= 0 && res.ContentLength != release.Size) {
		return fmt.Errorf("tModLoader 下载响应不符 (HTTP %d, %d 字节)", res.StatusCode, res.ContentLength)
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	writer := &dotnetProgressWriter{Writer: io.MultiWriter(out, hash), total: release.Size, report: progress}
	n, copyErr := io.Copy(writer, io.LimitReader(res.Body, release.Size+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	if n != release.Size || hex.EncodeToString(hash.Sum(nil)) != release.SHA {
		return errors.New("tModLoader 压缩包的大小或 SHA-256 不符")
	}
	return nil
}

func unpackTmodZIP(ctx context.Context, archive, dest string) error {
	zipFile, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zipFile.Close()
	if len(zipFile.File) > tmodEntriesLimit {
		return errors.New("tModLoader 压缩包条目过多")
	}
	var total uint64
	for _, entry := range zipFile.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.ContainsAny(name, "\\:\x00\r\n") {
			return errors.New("tModLoader 压缩包包含无效路径")
		}
		target := filepath.Join(dest, name)
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > tmodExpandedLimit-total {
			return errors.New("tModLoader 压缩包文件类型无效或解压大小超限")
		}
		total += entry.UncompressedSize64
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		// Do not mark packaged scripts executable. The verified DLL is the launch entry.
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		in, err := entry.Open()
		if err != nil {
			out.Close()
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(in, int64(entry.UncompressedSize64)+1))
		if err := errors.Join(copyErr, in.Close(), out.Close()); err != nil {
			return err
		}
		if n != int64(entry.UncompressedSize64) {
			return errors.New("tModLoader 压缩包文件大小不符")
		}
	}
	return nil
}

func tmodNativeLibraries(arch string) (directory, sdl string) {
	if arch == "arm64" {
		return "Libraries/Native/Linux-arm64", "libSDL2-2.0.so"
	}
	return "Libraries/Native/Linux", "libSDL2-2.0.so.0"
}

func prepareTmodSDLLinks(gameDir, arch string) error {
	nativeDir, sdl := tmodNativeLibraries(arch)
	for _, dir := range []string{"Libraries", "Libraries/Native", nativeDir} {
		if err := plainDotnetDir(filepath.Join(gameDir, dir)); err != nil {
			return err
		}
	}
	// Native libraries bundled for ARM64 link to the versioned SDL SONAME,
	// but the release uses an unversioned filename for that architecture.
	aliases := []string{"libSDL2.so"}
	if arch == "arm64" {
		aliases = append(aliases, "libSDL2-2.0.so.0")
	}
	for _, alias := range aliases {
		if err := os.Symlink(sdl, filepath.Join(gameDir, nativeDir, alias)); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return nil
}

func verifyTmodRuntimeConfig(gameDir, arch string) error {
	nativeDir, sdl := tmodNativeLibraries(arch)
	for _, path := range []string{"tModLoader.dll", "tModLoader.deps.json", "serverconfig.txt", nativeDir + "/" + sdl} {
		if info, err := os.Lstat(filepath.Join(gameDir, path)); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("tModLoader 发行包缺少 Linux %s 启动文件 %s", arch, path)
		}
	}
	file, err := os.Open(filepath.Join(gameDir, "tModLoader.runtimeconfig.json"))
	if err != nil {
		return err
	}
	defer file.Close()
	var cfg struct {
		Options struct {
			TFM       string
			Framework struct{ Name, Version string }
		} `json:"runtimeOptions"`
	}
	if err := json.NewDecoder(io.LimitReader(file, 64<<10)).Decode(&cfg); err != nil ||
		cfg.Options.TFM != "net8.0" || cfg.Options.Framework.Name != "Microsoft.NETCore.App" ||
		cfg.Options.Framework.Version != "8.0.0" {
		return errors.New("该 tModLoader 发行版不使用 .NET 8.0 启动格式，请选择兼容版本")
	}
	return nil
}

func makeTmodLauncher(arch string, dotnet privateDotnetAsset) string {
	return tmodLauncher(arch, dotnet, `${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}`)
}

func tmodLauncher(arch string, dotnet privateDotnetAsset, inheritedLibraryPath string) string {
	nativeDir, _ := tmodNativeLibraries(arch)
	return `#!/bin/sh
set -eu
cd -- "$(dirname -- "$0")/game"
mkdir -p -- ../../../Worlds ../../../Mods
DOTNET_ROOT="$PWD/../` + dotnet.dirName + `/runtime"
DOTNET_CLI_HOME="$PWD/../.dotnet-home"
DOTNET_ROLL_FORWARD=LatestPatch
DOTNET_CLI_TELEMETRY_OPTOUT=1
LD_LIBRARY_PATH="$PWD/` + nativeDir + inheritedLibraryPath + `"
export DOTNET_ROOT DOTNET_CLI_HOME DOTNET_ROLL_FORWARD DOTNET_CLI_TELEMETRY_OPTOUT LD_LIBRARY_PATH
exec "$DOTNET_ROOT/dotnet" tModLoader.dll -server -config serverconfig.txt -tmlsavedirectory ../../.. -modpath ../../../Mods -steamworkshopfolder none "$@"
`
}

func installTmodLoader(ctx context.Context, serverDir, requested string, progress func(float64), publish func(context.Context, string, string) error) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Minute)
	defer cancel()
	api := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	release, err := resolveTmodRelease(ctx, api, tmodGitHubAPI, requested)
	if err != nil {
		return err
	}
	dotnet := tmodDotnetAssets[runtime.GOARCH]
	dest := filepath.Join(serverDir, tmodInstallDir)
	if _, err := os.Lstat(dest); err == nil {
		return verifyExistingTmod(dest, release, dotnet)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := plainDotnetDir(serverDir); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(serverDir, ".tmod-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage) // Only this deployment's own created staging directory.
	prepared := filepath.Join(stage, "managed")
	installed := filepath.Join(prepared, tmodVersionDir)
	gameDir := filepath.Join(installed, "game")
	if err := os.MkdirAll(gameDir, 0o700); err != nil {
		return err
	}
	archive := filepath.Join(stage, tmodAssetName)
	client := &http.Client{Timeout: 20 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 || !allowedTmodDownloadURL(req.URL) {
			return errors.New("tModLoader 官方下载地址重定向无效")
		}
		return nil
	}}
	if err := downloadTmodZIP(ctx, client, archive, release, func(p float64) { progress(p * 0.55) }); err != nil {
		return err
	}
	if err := unpackTmodZIP(ctx, archive, gameDir); err != nil {
		return err
	}
	if err := verifyTmodRuntimeConfig(gameDir, runtime.GOARCH); err != nil {
		return err
	}
	if err := prepareTmodSDLLinks(gameDir, runtime.GOARCH); err != nil {
		return err
	}
	if err := preparePrivateDotnet(ctx, installed, dotnet, func(p float64) { progress(55 + p*0.4) }); err != nil {
		return err
	}
	marker, err := json.Marshal(release)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(installed, "release.json"), marker, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(installed, "launch.sh"), []byte(makeTmodLauncher(runtime.GOARCH, dotnet)), 0o700); err != nil {
		return err
	}
	progress(99)
	return publish(ctx, prepared, dest)
}

func verifyExistingTmod(dest string, release tmodRelease, dotnet privateDotnetAsset) error {
	if err := plainDotnetDir(dest); err != nil {
		return errors.New("已有 tModLoader 安装目录无效，原目录已保留")
	}
	root, err := os.OpenRoot(filepath.Join(dest, tmodVersionDir))
	if err != nil {
		return err
	}
	defer root.Close()
	if err := plainDotnetDir(filepath.Join(dest, tmodVersionDir)); err != nil {
		return errors.New("已有 tModLoader 安装目录无效，原目录已保留")
	}
	marker, err := openPlainDotnetFile(root, "release.json")
	if err != nil {
		return errors.New("已有 tModLoader 安装缺少版本记录，原目录已保留")
	}
	var installed tmodRelease
	err = json.NewDecoder(io.LimitReader(marker, 4096)).Decode(&installed)
	marker.Close()
	if err != nil || installed.Tag != release.Tag || installed.SHA != release.SHA || installed.Size != release.Size {
		return errors.New("此服务器已安装其他版本的 tModLoader，现有版本已保留。请使用新服务器目录安装新版本")
	}
	installedDir := filepath.Join(dest, tmodVersionDir)
	gameDir := filepath.Join(installedDir, "game")
	if err := plainDotnetDir(gameDir); err != nil {
		return err
	}
	if err := verifyTmodRuntimeConfig(gameDir, runtime.GOARCH); err != nil {
		return err
	}
	if err := privateDotnetReady(installedDir, dotnet); err != nil {
		return err
	}
	launcher, err := openPlainDotnetFile(root, "launch.sh")
	if err != nil {
		return err
	}
	actual, err := io.ReadAll(io.LimitReader(launcher, 4096))
	launcher.Close()
	if err != nil {
		return err
	}
	updated := makeTmodLauncher(runtime.GOARCH, dotnet)
	switch string(actual) {
	case updated:
		return prepareTmodSDLLinks(gameDir, runtime.GOARCH)
	case tmodLauncher(runtime.GOARCH, dotnet, ""):
		if err := prepareTmodSDLLinks(gameDir, runtime.GOARCH); err != nil {
			return err
		}
		return upgradeTmodGeneratedLauncher(installedDir, updated)
	default:
		return errors.New("已有 tModLoader 启动文件已修改，原目录已保留")
	}
}

func upgradeTmodGeneratedLauncher(dir, source string) error {
	file, err := os.CreateTemp(dir, ".launch-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := io.WriteString(file, source)
	modeErr := file.Chmod(0o700)
	if err := errors.Join(writeErr, modeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, "launch.sh"))
}

func (m *Manager) commitDirectInstall(ctx context.Context, prepared, dest string) error {
	m.mu.Lock()
	if m.canceled || ctx.Err() != nil {
		m.mu.Unlock()
		return context.Canceled
	}
	m.committingDirectInstall = true
	m.mu.Unlock()
	if err := publishSteamDirectory(prepared, dest); err != nil {
		return fmt.Errorf("无法提交 tModLoader，已有目标不会被覆盖: %w", err)
	}
	return nil
}
