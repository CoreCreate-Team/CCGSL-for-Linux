// 芯创云 OpenList Java 下载源:与 Windows 版 JavaPageInstall.cpp 同一套 OpenList API。
// 按宿主 CPU 架构挑对应的 Linux JDK。
package java

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const openlistBase = "https://openlist.coreyun.net/api/fs"

// OpenlistVersion 是一个可安装的 OpenList Java 版本卡片。
type OpenlistVersion struct {
	Dir   string `json:"dir"`
	Major int    `json:"major"`
	Label string `json:"label"`
}

type openlistEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

type openlistResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Content []openlistEntry `json:"content"`
	} `json:"data"`
}

func openlistPost(ctx context.Context, endpoint string, body map[string]any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openlistBase+endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var wrapper struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wrapper); err != nil {
		return fmt.Errorf("响应解析失败")
	}
	if wrapper.Code != 200 {
		msg := wrapper.Message
		if msg == "" {
			msg = fmt.Sprintf("code %d", wrapper.Code)
		}
		return fmt.Errorf("%s", msg)
	}
	if out != nil {
		if err := json.Unmarshal(wrapper.Data, out); err != nil {
			return fmt.Errorf("响应解析失败")
		}
	}
	return nil
}

func openlistList(ctx context.Context, path string) ([]openlistEntry, error) {
	var data struct {
		Content []openlistEntry `json:"content"`
	}
	err := openlistPost(ctx, "/list", map[string]any{
		"path": path, "page": 1, "per_page": 200, "refresh": false,
	}, &data)
	return data.Content, err
}

var jdkVerRe = regexp.MustCompile(`(\d+)`)

// OpenlistVersions 列出 /JAVA-JDK 下的 JDK 版本(按版本号倒序)。
func OpenlistVersions(ctx context.Context) ([]OpenlistVersion, error) {
	entries, err := openlistList(ctx, "/JAVA-JDK")
	if err != nil {
		return nil, err
	}
	out := []OpenlistVersion{}
	for _, e := range entries {
		if !e.IsDir || !strings.HasPrefix(strings.ToLower(e.Name), "jdk") {
			continue
		}
		m := jdkVerRe.FindString(e.Name)
		major, _ := strconv.Atoi(m)
		if major <= 0 {
			continue
		}
		out = append(out, OpenlistVersion{Dir: e.Name, Major: major,
			Label: "Java " + strconv.Itoa(major)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Major > out[j].Major })
	return out, nil
}

// ExtractArchive 解压 .zip / .tar.gz 到 dest(zip 支持常见的一层目录展平)。
func ExtractArchive(archive, dest string) error {
	if strings.HasSuffix(strings.ToLower(archive), ".zip") {
		return extractZip(archive, dest)
	}
	return ExtractTarGz(archive, dest)
}

func extractZip(zipPath, dest string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	// 与 server.UnzipInto 一致:多套一层目录时上移一层。
	top := ""
	for _, f := range r.File {
		name := strings.TrimPrefix(filepath.ToSlash(f.Name), "./")
		if name == "" {
			continue
		}
		idx := strings.Index(name, "/")
		if idx < 0 {
			top = ""
			break
		}
		if top == "" {
			top = name[:idx+1]
		} else if top != name[:idx+1] {
			top = ""
			break
		}
	}
	for _, f := range r.File {
		name := strings.TrimPrefix(filepath.ToSlash(f.Name), "./")
		if top != "" {
			name = strings.TrimPrefix(name, top)
		}
		if name == "" {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(os.PathSeparator)) {
			continue
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			rc.Close()
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			rc.Close()
			return err
		}
		out.Close()
		rc.Close()
	}
	return nil
}

// OpenlistArchive 解析版本目录并返回本机架构的 Linux JDK 压缩包。
func OpenlistArchive(ctx context.Context, dirName string) (rawURL, fileName string, size int64, err error) {
	if !openlistFileName(dirName) || !strings.HasPrefix(strings.ToLower(dirName), "jdk") {
		return "", "", 0, fmt.Errorf("无效的 Java 版本目录")
	}
	verPath := "/JAVA-JDK/" + dirName
	entries, err := openlistList(ctx, verPath)
	if err != nil {
		return "", "", 0, err
	}
	platDir := openlistPlatformDir(entries, runtime.GOARCH)
	if platDir == "" {
		return "", "", 0, fmt.Errorf("未找到 Linux/%s 的 Java 压缩包，请选择其他下载源", runtime.GOARCH)
	}
	platPath := verPath + "/" + platDir
	files, err := openlistList(ctx, platPath)
	if err != nil {
		return "", "", 0, err
	}
	var archives []openlistEntry
	for _, f := range files {
		if f.IsDir || !openlistFileName(f.Name) {
			continue
		}
		low := strings.ToLower(f.Name)
		if strings.HasSuffix(low, ".zip") || strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") {
			archives = append(archives, f)
		}
	}
	pick := openlistEntry{}
	if len(archives) > 0 {
		sort.SliceStable(archives, func(i, j int) bool { return archives[i].Name < archives[j].Name })
		pick = archives[len(archives)-1]
	} else {
		return "", "", 0, fmt.Errorf("目录中没有可安装的 Java 压缩包，请选择其他下载源")
	}
	full := platPath + "/" + pick.Name
	var got struct {
		RawURL string `json:"raw_url"`
	}
	if err := openlistPost(ctx, "/get", map[string]any{"path": full, "password": ""}, &got); err != nil {
		return "", "", 0, err
	}
	if got.RawURL == "" {
		return "", "", 0, fmt.Errorf("未取得下载地址")
	}
	return got.RawURL, pick.Name, pick.Size, nil
}

func openlistFileName(name string) bool {
	return name != "." && filepath.IsLocal(name) && filepath.Base(name) == name &&
		!strings.ContainsAny(name, "\\\x00\r\n")
}

func openlistPlatformDir(entries []openlistEntry, arch string) string {
	var match string
	for _, e := range entries {
		if !e.IsDir || !openlistFileName(e.Name) {
			continue
		}
		name := strings.ToLower(e.Name)
		if !strings.Contains(name, "linux") {
			continue
		}
		amd64 := strings.Contains(name, "x64") || strings.Contains(name, "amd64") || strings.Contains(name, "x86_64")
		arm64 := strings.Contains(name, "aarch64") || strings.Contains(name, "arm64")
		if ((arch == "arm64" && arm64 && !amd64) || (arch == "amd64" && amd64 && !arm64)) &&
			(match == "" || e.Name < match) {
			match = e.Name
		}
	}
	return match
}
