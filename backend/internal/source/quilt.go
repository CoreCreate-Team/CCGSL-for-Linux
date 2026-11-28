package source

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
)

const quiltLauncherClass = "org.quiltmc.loader.impl.launch.server.QuiltServerLauncher"
const quiltProperties = "quilt-server-launcher.properties"

var quiltVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`)
var quiltSHA = regexp.MustCompile(`^[a-f0-9]{64}$`)
var quiltPathComponent = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]*$`)
var quiltIntermediary = regexp.MustCompile(`^libraries/net/fabricmc/intermediary/([^/]+)/intermediary-([^/]+)\.jar$`)
var quiltLoader = regexp.MustCompile(`^libraries/org/quiltmc/quilt-loader/([^/]+)/quilt-loader-([^/]+)\.jar$`)

// QuiltDistribution contains both exact artifacts for an installed Quilt build.
type QuiltDistribution struct {
	MCVersion    string
	Distribution Build
	Minecraft    Build
}

func quiltURL(mc, build, file string) string {
	return strings.TrimRight(coreYunDownloadBase, "/") + "/Quilt/" + mc + "/" + build + "/" + file
}

func quiltArchive(mc, build string) string { return "quilt-" + mc + "-" + build + ".zip" }

// InspectQuiltArchive recognizes a mirror distribution from its packaged
// dependencies, so an imported archive can have any local filename.
func InspectQuiltArchive(archive string) (mc, build string, recognized bool, err error) {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return "", "", false, err
	}
	defer z.Close()
	for _, f := range z.File {
		if f.Name == quiltProperties {
			recognized = true
			break
		}
	}
	if !recognized {
		return "", "", false, nil
	}
	for _, f := range z.File {
		if m := quiltIntermediary.FindStringSubmatch(f.Name); m != nil && m[1] == m[2] && mc == "" {
			mc = m[1]
		}
		if m := quiltLoader.FindStringSubmatch(f.Name); m != nil && m[1] == m[2] && build == "" {
			build = m[1]
		}
	}
	if !quiltVersion.MatchString(mc) || !quiltVersion.MatchString(build) {
		return "", "", true, fmt.Errorf("Quilt 服务端包缺少游戏版本或加载器")
	}
	_, err = quiltLayout(z.File, mc, build)
	return mc, build, true, err
}

// QuiltMirrorVersion validates a downloaded archive's identity against its fixed mirror URL.
func QuiltMirrorVersion(rawURL, file string) (mc, build string, ok bool) {
	value, found := strings.CutPrefix(rawURL, strings.TrimRight(coreYunDownloadBase, "/")+"/Quilt/")
	if !found {
		// Older clients can still submit the old URL. Creation resolves the
		// same version and build through the current mirror catalog.
		value, found = strings.CutPrefix(rawURL, "https://"+legacyCoreYunHost+"/dl/Quilt/")
	}
	parts := strings.Split(value, "/")
	if !found || len(parts) != 3 || !quiltVersion.MatchString(parts[0]) || !quiltVersion.MatchString(parts[1]) ||
		parts[2] != file || quiltArchive(parts[0], parts[1]) != file {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// ResolveQuiltDistribution resolves a pinned Quilt build and its vanilla server JAR.
func ResolveQuiltDistribution(ctx context.Context, mcVersion, build string) (QuiltDistribution, error) {
	if !quiltVersion.MatchString(mcVersion) || !quiltVersion.MatchString(build) {
		return QuiltDistribution{}, fmt.Errorf("Quilt 游戏版本或构建号无效")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for page, offset := 0, 0; page < 32; page++ {
		var result struct {
			Count  int            `json:"count"`
			Builds []coreYunBuild `json:"builds"`
		}
		endpoint := fmt.Sprintf("%s/types/QUILT/versions/%s?offset=%d&limit=25", coreYunBase, mcVersion, offset)
		if err := getJSON(ctx, endpoint, &result); err != nil {
			return QuiltDistribution{}, fmt.Errorf("读取 Quilt 镜像构建失败: %w", err)
		}
		if len(result.Builds) > 25 {
			return QuiltDistribution{}, fmt.Errorf("Quilt 镜像构建分页无效")
		}
		var match *coreYunBuild
		for i := range result.Builds {
			b := &result.Builds[i]
			if b.Build != build && (b.Build != "" || b.Folder != build) {
				continue
			}
			if match != nil {
				return QuiltDistribution{}, fmt.Errorf("Quilt 镜像构建 %s 重复", build)
			}
			match = b
		}
		if match != nil {
			return quiltArtifacts(mcVersion, build, match.Files)
		}
		offset += len(result.Builds)
		if len(result.Builds) == 0 || (result.Count > 0 && offset >= result.Count) {
			break
		}
	}
	return QuiltDistribution{}, fmt.Errorf("Quilt 镜像没有 %s 的构建 %s", mcVersion, build)
}

func quiltArtifacts(mc, build string, files []coreYunFile) (QuiltDistribution, error) {
	out := QuiltDistribution{MCVersion: mc}
	for _, file := range files {
		var target *Build
		switch file.File {
		case quiltArchive(mc, build):
			target = &out.Distribution
		case "minecraft.jar":
			target = &out.Minecraft
		default:
			continue
		}
		if target.File != "" || !validQuiltArtifact(mc, build, Build{File: file.File, URL: file.URL, Size: file.Size, SHA256: file.SHA256}) {
			return QuiltDistribution{}, fmt.Errorf("Quilt 镜像文件 %s 的校验信息无效", file.File)
		}
		*target = Build{Build: build, File: file.File, URL: file.URL, Size: file.Size, SHA256: file.SHA256, Kind: file.Kind}
	}
	if out.Distribution.File == "" || out.Minecraft.File == "" {
		return QuiltDistribution{}, fmt.Errorf("Quilt 镜像缺少构建 %s 的完整产物", build)
	}
	return out, nil
}

func validQuiltArtifact(mc, build string, file Build) bool {
	return file.URL == quiltURL(mc, build, file.File) && file.Size > 0 && file.Size <= 256<<20 && quiltSHA.MatchString(file.SHA256)
}

// PrepareQuiltDistribution validates both mirror artifacts and prepares a new
// server tree in a caller-owned empty directory. It does not execute Java.
func PrepareQuiltDistribution(ctx context.Context, resolved QuiltDistribution, archive, stage string) (int, error) {
	mc, loader := resolved.MCVersion, resolved.Distribution.Build
	if !quiltVersion.MatchString(mc) || !quiltVersion.MatchString(loader) || resolved.Distribution.File != quiltArchive(mc, loader) ||
		resolved.Minecraft.File != "minecraft.jar" || !validQuiltArtifact(mc, loader, resolved.Distribution) ||
		!validQuiltArtifact(mc, loader, resolved.Minecraft) {
		return 0, fmt.Errorf("Quilt 镜像产物校验信息无效")
	}
	info, err := os.Lstat(stage)
	if err != nil || !info.IsDir() {
		return 0, fmt.Errorf("Quilt 暂存目录不可用")
	}
	if entries, err := os.ReadDir(stage); err != nil || len(entries) != 0 {
		return 0, fmt.Errorf("Quilt 暂存目录必须为空")
	}
	var r *os.File
	if archive == "" {
		r, err = os.CreateTemp(filepath.Dir(stage), ".ccgsl-quilt-archive-*")
		if err == nil {
			defer os.Remove(r.Name())
			defer r.Close()
			err = downloadQuiltArtifact(ctx, resolved.Distribution, r)
		}
	} else {
		r, err = os.Open(archive)
		if err == nil {
			defer r.Close()
			info, statErr := r.Stat()
			if statErr != nil || !info.Mode().IsRegular() || info.Size() != resolved.Distribution.Size {
				return 0, fmt.Errorf("Quilt 本地压缩包不是预期大小的普通文件")
			}
			copy, err := os.CreateTemp(filepath.Dir(stage), ".ccgsl-quilt-archive-*")
			if err != nil {
				return 0, err
			}
			defer os.Remove(copy.Name())
			defer copy.Close()
			if err := copyQuiltArtifact(ctx, resolved.Distribution, r, copy); err != nil {
				return 0, err
			}
			r = copy
		}
	}
	if err != nil {
		return 0, err
	}
	zipReader, err := zip.NewReader(r, resolved.Distribution.Size)
	if err != nil {
		return 0, fmt.Errorf("Quilt 服务端包无效: %w", err)
	}
	files, err := quiltLayout(zipReader.File, mc, loader)
	if err != nil {
		return 0, err
	}
	for name, file := range files {
		if err := copyQuiltEntry(ctx, stage, name, file); err != nil {
			return 0, err
		}
	}
	if err := verifyQuiltLauncher(stage, files); err != nil {
		return 0, err
	}
	loaderJar := filepath.Join(stage, quiltLoaderPath(loader))
	major := java.JarClassMinimum(loaderJar, strings.ReplaceAll(quiltLauncherClass, ".", "/")+".class")
	if major == 0 {
		return 0, fmt.Errorf("Quilt 加载器缺少可执行类")
	}
	vanilla := filepath.Join(stage, resolved.Minecraft.File)
	if files[resolved.Minecraft.File] != nil {
		f, err := os.Open(vanilla)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		if err := verifyQuiltArtifact(ctx, resolved.Minecraft, f); err != nil {
			return 0, err
		}
	} else {
		f, err := os.OpenFile(vanilla, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		if err := downloadQuiltArtifact(ctx, resolved.Minecraft, f); err != nil {
			return 0, err
		}
		if err := f.Close(); err != nil {
			return 0, err
		}
	}
	return max(major, java.MinMajorForMcVersion(mc)), nil
}

func verifyQuiltArtifact(ctx context.Context, artifact Build, r io.Reader) error {
	return copyQuiltArtifact(ctx, artifact, r, io.Discard)
}

func downloadQuiltArtifact(ctx context.Context, artifact Build, dst io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, artifact.URL, nil)
	if err != nil {
		return err
	}
	client := *httpClient
	client.Timeout = 0
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载 Quilt 文件 %s 失败: %w", artifact.File, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载 Quilt 文件 %s 失败: HTTP %d", artifact.File, resp.StatusCode)
	}
	return copyQuiltArtifact(ctx, artifact, resp.Body, dst)
}

func copyQuiltArtifact(ctx context.Context, artifact Build, r io.Reader, w io.Writer) error {
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, hash), io.LimitReader(quiltContextReader{ctx, r}, artifact.Size+1))
	if err != nil {
		return err
	}
	if n != artifact.Size || hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return fmt.Errorf("Quilt 文件 %s 的大小或 SHA256 校验失败", artifact.File)
	}
	return nil
}

type quiltContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r quiltContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func quiltLoaderPath(loader string) string {
	return "libraries/org/quiltmc/quilt-loader/" + loader + "/quilt-loader-" + loader + ".jar"
}

func quiltSafePath(name string) bool {
	if len(name) > 512 || path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !quiltPathComponent.MatchString(part) {
			return false
		}
	}
	return true
}

func quiltLayout(entries []*zip.File, mc, loader string) (map[string]*zip.File, error) {
	if len(entries) > 512 {
		return nil, fmt.Errorf("Quilt 服务端包文件过多")
	}
	files := make(map[string]*zip.File)
	seen := make(map[string]bool)
	var total uint64
	for _, f := range entries {
		mode := f.Mode()
		name := f.Name
		if mode.IsDir() {
			name = strings.TrimSuffix(name, "/")
		}
		key := strings.ToLower(name)
		if !quiltSafePath(name) || seen[key] {
			return nil, fmt.Errorf("Quilt 服务端包有非法或重复路径")
		}
		seen[key] = true
		if mode.IsDir() && (name == "libraries" || strings.HasPrefix(name, "libraries/")) {
			continue
		}
		if !mode.IsRegular() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > 128<<20 {
			return nil, fmt.Errorf("Quilt 服务端包有无效文件")
		}
		if name != "server.jar" && name != "minecraft.jar" && name != quiltProperties &&
			!(strings.HasPrefix(name, "libraries/") && strings.HasSuffix(name, ".jar")) {
			return nil, fmt.Errorf("Quilt 服务端包有未知文件")
		}
		total += f.UncompressedSize64
		if total > 256<<20 {
			return nil, fmt.Errorf("Quilt 服务端包解压后过大")
		}
		files[name] = f
	}
	if f := files["server.jar"]; f == nil || f.UncompressedSize64 > 64<<10 {
		return nil, fmt.Errorf("Quilt 服务端包缺少有效启动 JAR")
	}
	if f := files[quiltProperties]; f == nil || f.UncompressedSize64 > 4096 {
		return nil, fmt.Errorf("Quilt 服务端包缺少有效启动器配置")
	}
	loaderFile := quiltLoaderPath(loader)
	intermediary := "libraries/net/fabricmc/intermediary/" + mc + "/intermediary-" + mc + ".jar"
	hashed := "libraries/org/quiltmc/hashed/" + mc + "/hashed-" + mc + ".jar"
	for name := range files {
		if (strings.HasPrefix(name, "libraries/org/quiltmc/quilt-loader/") && name != loaderFile) ||
			(strings.HasPrefix(name, "libraries/net/fabricmc/intermediary/") && name != intermediary) ||
			(strings.HasPrefix(name, "libraries/org/quiltmc/hashed/") && name != hashed) {
			return nil, fmt.Errorf("Quilt 包内加载器或游戏版本不符")
		}
	}
	if files[loaderFile] == nil || files[intermediary] == nil || files[hashed] == nil {
		return nil, fmt.Errorf("Quilt 服务端包缺少构建所需依赖")
	}
	return files, nil
}

func copyQuiltEntry(ctx context.Context, stage, name string, file *zip.File) error {
	target := filepath.Join(stage, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	r, err := file.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(quiltContextReader{ctx, r}, int64(file.UncompressedSize64)+1))
	closeErr := w.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if uint64(n) != file.UncompressedSize64 {
		return fmt.Errorf("Quilt 包内文件大小不符")
	}
	return nil
}

func verifyQuiltLauncher(stage string, files map[string]*zip.File) error {
	properties, err := os.ReadFile(filepath.Join(stage, quiltProperties))
	if err != nil {
		return err
	}
	serverKeys := 0
	for line := range strings.SplitSeq(string(properties), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		if line != "serverJar=minecraft.jar" {
			return fmt.Errorf("Quilt 启动器配置有意外内容")
		}
		serverKeys++
	}
	if serverKeys != 1 || strings.ContainsRune(string(properties), 0) {
		return fmt.Errorf("Quilt 启动器配置不唯一")
	}
	launcher, err := zip.OpenReader(filepath.Join(stage, "server.jar"))
	if err != nil {
		return err
	}
	defer launcher.Close()
	var manifest []byte
	for _, f := range launcher.File {
		if f.Name != "META-INF/MANIFEST.MF" {
			continue
		}
		if manifest != nil || !f.Mode().IsRegular() || f.UncompressedSize64 > 64<<10 {
			return fmt.Errorf("Quilt 启动 JAR 清单无效")
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		manifest, err = io.ReadAll(io.LimitReader(r, (64<<10)+1))
		r.Close()
		if err != nil || len(manifest) > 64<<10 || strings.ContainsRune(string(manifest), 0) {
			return fmt.Errorf("Quilt 启动 JAR 清单无法读取")
		}
	}
	return verifyQuiltManifest(string(manifest), files)
}

func verifyQuiltManifest(manifest string, files map[string]*zip.File) error {
	manifest = strings.ReplaceAll(manifest, "\r\n", "\n")
	manifest = strings.ReplaceAll(manifest, "\n ", "")
	var main, classPath string
	seenMain, seenClassPath := false, false
	for line := range strings.SplitSeq(manifest, "\n") {
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			return fmt.Errorf("Quilt 启动 JAR 清单格式无效")
		}
		switch strings.ToLower(name) {
		case "main-class":
			if seenMain {
				return fmt.Errorf("Quilt 启动 JAR 主类重复")
			}
			main, seenMain = value, true
		case "class-path":
			if seenClassPath {
				return fmt.Errorf("Quilt 启动 JAR 类路径重复")
			}
			classPath, seenClassPath = value, true
		}
	}
	if main != quiltLauncherClass || classPath == "" {
		return fmt.Errorf("Quilt 启动 JAR 缺少启动器或依赖配置")
	}
	seen := make(map[string]bool)
	for _, entry := range strings.Fields(classPath) {
		if !strings.HasPrefix(entry, "libraries/") || files[entry] == nil || seen[entry] {
			return fmt.Errorf("Quilt 启动 JAR 的类路径不匹配")
		}
		seen[entry] = true
	}
	for name := range files {
		if strings.HasPrefix(name, "libraries/") && !seen[name] {
			return fmt.Errorf("Quilt 启动 JAR 缺少已打包的依赖")
		}
	}
	return nil
}
