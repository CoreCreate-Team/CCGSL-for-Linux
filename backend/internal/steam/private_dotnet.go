package steam

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type privateDotnetAsset struct {
	dirName, url, sha512 string
	bytes, expandedBytes int64
	files                []privateDotnetFile
}

type privateDotnetFile struct {
	path, sha256 string
}

const privateDotnetMarker = ".ccgsl-archive.sha512"

func privateDotnetProgram(runtimeParent string, spec privateDotnetAsset) string {
	return filepath.Join(runtimeParent, spec.dirName, "runtime", "dotnet")
}

func privateDotnetReady(runtimeParent string, spec privateDotnetAsset) error {
	for _, dir := range []string{runtimeParent, filepath.Join(runtimeParent, spec.dirName)} {
		if err := plainDotnetDir(dir); err != nil {
			return err
		}
	}
	return verifyPrivateDotnet(filepath.Dir(privateDotnetProgram(runtimeParent, spec)), spec)
}

func plainDotnetDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil && !info.IsDir() {
		return fmt.Errorf("运行时路径不是普通目录: %s", filepath.Base(dir))
	}
	return err
}

// openPlainDotnetFile checks each component before opening the ordinary file.
// os.Root anchors the checks and the read to the selected private directory.
func openPlainDotnetFile(root *os.Root, name string) (*os.File, error) {
	var parent string
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		parent = filepath.Join(parent, part)
		if info, err := root.Lstat(parent); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("运行时目录无效: %s", parent)
		}
	}
	initial, err := root.Lstat(name)
	if err != nil || !initial.Mode().IsRegular() {
		return nil, fmt.Errorf("运行时文件无效: %s", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !os.SameFile(initial, info) {
		file.Close()
		return nil, fmt.Errorf("运行时文件发生变化: %s", name)
	}
	return file, nil
}

func verifyPrivateDotnet(dir string, spec privateDotnetAsset) error {
	if err := plainDotnetDir(dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	marker, err := openPlainDotnetFile(root, privateDotnetMarker)
	if err != nil {
		return err
	}
	marked, err := io.ReadAll(io.LimitReader(marker, 130))
	marker.Close()
	if err != nil || string(marked) != spec.sha512+"\n" {
		return errors.New(".NET 运行时校验标记不匹配")
	}
	for _, pin := range spec.files {
		file, err := openPlainDotnetFile(root, pin.path)
		if err != nil {
			return err
		}
		info, statErr := file.Stat()
		if statErr != nil || info.Size() <= 0 || info.Size() > spec.expandedBytes || (pin.path == "dotnet" && info.Mode()&0o100 == 0) {
			file.Close()
			return fmt.Errorf(".NET 运行时文件大小或权限无效: %s", pin.path)
		}
		hash := sha256.New()
		n, readErr := io.Copy(hash, io.LimitReader(file, info.Size()+1))
		file.Close()
		if readErr != nil || n != info.Size() || hex.EncodeToString(hash.Sum(nil)) != pin.sha256 {
			return fmt.Errorf(".NET 运行时文件校验失败: %s", pin.path)
		}
	}
	return nil
}

func preparePrivateDotnet(ctx context.Context, runtimeParent string, spec privateDotnetAsset, progress func(float64)) error {
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse // Official pinned build URL is the payload endpoint.
	}}
	return installPrivateDotnet(ctx, client, runtimeParent, spec, progress)
}

func installPrivateDotnet(ctx context.Context, client *http.Client, runtimeParent string, spec privateDotnetAsset, progress func(float64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(runtimeParent, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := plainDotnetDir(runtimeParent); err != nil {
		return err
	}
	dest := filepath.Join(runtimeParent, spec.dirName)
	if _, err := os.Lstat(dest); err == nil {
		if err := privateDotnetReady(runtimeParent, spec); err != nil {
			return fmt.Errorf("已有 .NET 运行时校验失败，原目录已保留: %w", err)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	stage, err := os.MkdirTemp(runtimeParent, ".dotnet-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage) // Only the staging directory created by this call.
	archive := filepath.Join(stage, "dotnet.tar.gz")
	if err := downloadPrivateDotnet(ctx, client, archive, spec, progress); err != nil {
		return err
	}
	prepared := filepath.Join(stage, "managed")
	payload := filepath.Join(prepared, "runtime")
	if err := os.MkdirAll(payload, 0o700); err != nil {
		return err
	}
	if err := unpackPrivateDotnet(ctx, archive, payload, spec.expandedBytes); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(payload, privateDotnetMarker), []byte(spec.sha512+"\n"), 0o600); err != nil {
		return err
	}
	if err := verifyPrivateDotnet(payload, spec); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publishSteamDirectory(prepared, dest)
}

func downloadPrivateDotnet(ctx context.Context, client *http.Client, target string, spec privateDotnetAsset, progress func(float64)) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || (res.ContentLength >= 0 && res.ContentLength != spec.bytes) {
		return fmt.Errorf(".NET 下载响应不符 (HTTP %d, %d 字节)", res.StatusCode, res.ContentLength)
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	hash := sha512.New()
	writer := &dotnetProgressWriter{Writer: io.MultiWriter(out, hash), total: spec.bytes, report: progress}
	n, copyErr := io.Copy(writer, io.LimitReader(res.Body, spec.bytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		return errors.Join(copyErr, closeErr)
	}
	if n != spec.bytes || hex.EncodeToString(hash.Sum(nil)) != spec.sha512 {
		return errors.New(".NET 运行时下载大小或 SHA-512 不符")
	}
	return nil
}

type dotnetProgressWriter struct {
	io.Writer
	total, received int64
	report          func(float64)
	last            time.Time
}

func (w *dotnetProgressWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.received += int64(n)
	if w.report != nil && (w.received == w.total || time.Since(w.last) >= 250*time.Millisecond) {
		w.last = time.Now()
		w.report(math.Min(100, float64(w.received)*100/float64(w.total)))
	}
	return n, err
}

func unpackPrivateDotnet(ctx context.Context, archive, stage string, expandedBytes int64) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gz.Close()
	tarReader := tar.NewReader(gz)
	var expanded int64
	for entries := 0; ; entries++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil || entries >= 1024 {
			return errors.New(".NET 运行时归档无效或文件过多")
		}
		if (header.Name == "." || header.Name == "./") && header.Typeflag == tar.TypeDir {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(header.Name, "./"), "/")
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.ContainsAny(name, "\\:\x00\r\n") || name == privateDotnetMarker {
			return errors.New(".NET 运行时归档路径无效")
		}
		target := filepath.Join(stage, name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if header.Size < 0 || header.Size > expandedBytes-expanded {
				return errors.New(".NET 运行时解压大小不符")
			}
			expanded += header.Size
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			mode := os.FileMode(0o600 | (header.Mode & 0o100))
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, cpErr := io.CopyN(out, tarReader, header.Size)
			if err := errors.Join(cpErr, out.Close()); err != nil {
				return err
			}
		default:
			return errors.New(".NET 运行时归档包含非普通文件")
		}
	}
	padding, err := io.Copy(io.Discard, io.LimitReader(gz, 1<<20)) // Verify the gzip trailer.
	if err != nil || padding == 1<<20 || expanded != expandedBytes {
		return errors.New(".NET 运行时归档尾部或解压大小无效")
	}
	return ctx.Err()
}
