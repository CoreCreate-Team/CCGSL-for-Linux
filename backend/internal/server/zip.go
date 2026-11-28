package server

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// UnzipInto 把 zip 压缩包解压到 destDir。
// 若压缩包内只有一个顶层目录(常见的"压缩时多套了一层文件夹"),
// 会把该目录内的内容上移一层,保证核心 jar 落在 destDir 根目录。
func UnzipInto(zipPath, destDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("无法读取压缩包: %w", err)
	}
	defer r.Close()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	root := commonTopDir(r.File)
	for _, f := range r.File {
		name := f.Name
		if root != "" {
			name = strings.TrimPrefix(name, root)
			if name == "" {
				continue
			}
		}
		name = filepath.Clean(filepath.FromSlash(name))
		if name == "." || strings.HasPrefix(name, "..") {
			continue
		}
		target := filepath.Join(destDir, name)
		if !strings.HasPrefix(target, filepath.Clean(destDir)+string(os.PathSeparator)) {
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

// commonTopDir 返回所有条目共同的顶层目录名(如 "myserver/"),没有则返回空串。
func commonTopDir(files []*zip.File) string {
	top := ""
	for _, f := range files {
		name := strings.TrimPrefix(filepath.ToSlash(f.Name), "./")
		if name == "" {
			continue
		}
		idx := strings.Index(name, "/")
		if idx < 0 {
			// 根目录下直接有文件,说明没有统一顶层目录
			return ""
		}
		if top == "" {
			top = name[:idx+1]
		} else if top != name[:idx+1] {
			return ""
		}
	}
	return top
}
