// Package java 提供 JDK 检测与一键安装(Adoptium Temurin,免管理员)。
// 安装物放在数据目录 JDK/ 下,服务器启动时经 JavaPath 直接使用。
package java

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Detection struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Major   int    `json:"major"`
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

// Detect 扫描系统已装 JDK:java 命令 + 数据目录 JDK/ + /usr/lib/jvm。
func Detect(dataDir string) []Detection {
	var out []Detection
	add := func(path string) {
		if path == "" {
			return
		}
		ver, major := versionOf(path)
		if ver == "" {
			return
		}
		for _, d := range out {
			if d.Path == path {
				return
			}
		}
		out = append(out, Detection{path, ver, major})
	}

	if p, err := exec.LookPath("java"); err == nil {
		add(p)
	}
	// 数据目录下的 JDK:旧版本解压到 JDK/,当前解压到 Java/,两处都要扫。
	for _, root := range []string{"JDK", "Java"} {
		jdkRoot := filepath.Join(dataDir, root)
		entries, err := os.ReadDir(jdkRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(jdkRoot, e.Name())
			// 压缩包多套一层目录时,真正的 JDK 在下一级。
			add(filepath.Join(dir, "bin", "java"))
			if subs, err := os.ReadDir(dir); err == nil {
				for _, s := range subs {
					if s.IsDir() {
						add(filepath.Join(dir, s.Name(), "bin", "java"))
					}
				}
			}
		}
	}
	// 系统包管理器安装的 JDK。
	if entries, err := os.ReadDir("/usr/lib/jvm"); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				add(filepath.Join("/usr/lib/jvm", e.Name(), "bin", "java"))
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Major > out[j].Major })
	return out
}

func versionOf(javaExe string) (string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, javaExe, "-version")
	cmd.WaitDelay = time.Second
	b, err := cmd.CombinedOutput()
	if err != nil {
		return "", 0
	}
	text := string(b)
	idx := strings.Index(text, `"`)
	if idx < 0 {
		return "", 0
	}
	rest := text[idx+1:]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return "", 0
	}
	ver := rest[:end]
	major := MajorOf(ver)
	return ver, major
}

// MajorAt reports the version of a selected local Java executable.
func MajorAt(path string) int {
	_, major := versionOf(path)
	return major
}

// MajorOf 从版本串(如 1.8.0_402 / 21.0.3)提取主版本号。
func MajorOf(ver string) int {
	parts := strings.Split(ver, ".")
	if len(parts) == 0 {
		return 0
	}
	if parts[0] == "1" && len(parts) > 1 {
		if n, err := strconv.Atoi(parts[1]); err == nil {
			return n
		}
	}
	if n, err := strconv.Atoi(parts[0]); err == nil {
		return n
	}
	return 0
}

// MinMajorForMcVersion 按 MC 版本映射最低 Java 主版本(与 Windows 版一致);
// 兼容两段式 1.21 与三段式 1.21.1,以及年号版本(26.x 需 Java 25)。
func MinMajorForMcVersion(mc string) int {
	if mc == "" {
		return 8
	}
	nums := []int{}
	for _, p := range strings.Split(mc, ".") {
		if n, err := strconv.Atoi(p); err == nil {
			nums = append(nums, n)
		} else {
			break
		}
	}
	if len(nums) == 0 {
		return 8
	}
	maj := nums[0]
	minor, patch := 0, 0
	if len(nums) > 1 {
		minor = nums[1]
	}
	if len(nums) > 2 {
		patch = nums[2]
	}
	if maj >= 2 {
		// 年号版本(2025 起):26.x 需要 Java 25,其余按 21。
		if maj >= 26 {
			return 25
		}
		return 21
	}
	if maj == 1 {
		switch {
		case minor >= 21:
			return 21
		case minor == 20 && patch >= 5:
			return 21
		case minor >= 18:
			return 17
		case minor == 17:
			return 16
		}
	}
	return 8
}

// PickDetectionForMajor 选择「满足最低主版本」的 Java,并返回完整检测结果。
//
// 规则(与 Windows 版 CCGSLJavaDetector::pickJavaExeForMajor 的
// `m >= minMajor && (best.empty() || m < bestMajor)` 一致):在满足 Major >= need
// 的候选里取**主版本最小**的那个 —— 即同 major 优先,没有同 major 时才退到刚好够用的更高 major。
// 同 major 有多个候选时取 dets 中先出现的那个;dets 的顺序只用于展示,这里不依赖它。
func PickDetectionForMajor(dets []Detection, need int) (Detection, bool) {
	var best Detection
	found := false
	for _, d := range dets {
		if d.Major < need {
			continue
		}
		if !found || d.Major < best.Major {
			best, found = d, true
		}
	}
	return best, found
}

// PickForMajor 选择满足最低主版本的 Java 路径;没有可用版本时返回空串
// (调用方据此走真实下载安装分支)。
func PickForMajor(dets []Detection, need int) string {
	d, ok := PickDetectionForMajor(dets, need)
	if !ok {
		return ""
	}
	return d.Path
}

// PickExactMajor 只认**主版本完全相同**的候选,用于「用户明确要装某个 Java」的场景
// (POST /api/java/install):装的是 Java 8 就必须给 Java 8。
//
// 不能用 PickDetectionForMajor 近似复用:它在 Major >= need 里取最小,机器上只要有
// JDK 21,请求 Java 8 就会被复用成 21,而 MC ≤1.16.5 的 Java 8 核心在 21 上会拒绝启动。
// 「挑最接近版本」的语义只保留在**为服务器挑 Java** 的路径上(PickForMajor)。
func PickExactMajor(dets []Detection, major int) (Detection, bool) {
	for _, d := range dets {
		if d.Major == major {
			return d, true
		}
	}
	return Detection{}, false
}

// AdoptiumAsset 查询 Adoptium API 对应平台架构的 tar.gz 下载地址。
func AdoptiumAsset(ctx context.Context, major int) (url string, name string, err error) {
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	api := fmt.Sprintf("https://api.adoptium.net/v3/assets/latest/%d/hotspot?architecture=%s&image_type=jdk&os=linux&vendor=eclipse", major, arch)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, api, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var assets []struct {
		Binary struct {
			Package struct {
				Link string `json:"link"`
				Name string `json:"name"`
			} `json:"package"`
		} `json:"binary"`
	}
	if json.NewDecoder(resp.Body).Decode(&assets) != nil || len(assets) == 0 {
		return "", "", fmt.Errorf("Adoptium 无此版本 (%d)", major)
	}
	return assets[0].Binary.Package.Link, assets[0].Binary.Package.Name, nil
}

// MicrosoftAsset 返回 Microsoft OpenJDK 的下载地址(aka.ms 永久链接,自动指向最新补丁)。
// Microsoft 目前提供 11/17/21/25;其余版本不支持。
func MicrosoftAsset(major int) (url string, name string, err error) {
	switch major {
	case 11, 17, 21, 25:
	default:
		return "", "", fmt.Errorf("Microsoft OpenJDK 不提供 Java %d(可选 11/17/21/25)", major)
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	name = fmt.Sprintf("microsoft-jdk-%d-linux-%s.tar.gz", major, arch)
	url = fmt.Sprintf("https://aka.ms/download-jdk/microsoft-jdk-%d-linux-%s.tar.gz", major, arch)
	return url, name, nil
}

// ExtractTarGz 解压 JDK tar.gz 到 dest(取顶层目录)。
func ExtractTarGz(tarGz, dest string) error {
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
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		rel := filepath.Clean(hdr.Name)
		if rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		target := filepath.Join(dest, rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			out, err := OpenTarEntryForWrite(target, hdr)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			_ = out.Close()
		}
	}
	return nil
}

// OpenTarEntryForWrite 为 tar 的**常规文件**条目在 target 处创建落地文件,
// 是全仓唯一一份「从 tar 头推导目标文件权限」的实现:
//   - 先建父目录(0755);
//   - 权限从 0644 起步,只要 tar 头里带任一可执行位就提升成 0755 ——
//     JDK 的 bin/java 等必须可执行,丢了这一位装出来的 Java 跑不起来。
//
// 调用方负责写入内容并 Close。检测链路(java.ExtractTarGz)与安装链路
// (api 的 JDK tar 解包)共用它,规则改动只需改这里一处(smell-check F-298)。
func OpenTarEntryForWrite(target string, hdr *tar.Header) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, err
	}
	// 保留可执行位(JDK 的 bin/java 等必须可执行)。
	mode := os.FileMode(0o644)
	if hdr.FileInfo().Mode().Perm()&0o111 != 0 {
		mode = 0o755
	}
	return os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
}
