// Package backup 实现服务器整包备份与恢复(存数据目录 Backups/)。
// 打包/解包都支持 context 取消与进度回调:API 层把它们做成任务中心里的后台任务。
package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Entry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Time int64  `json:"time"`
}

// Progress 报告打包/解包进度:done 已处理字节,total 总字节(<=0 表示未知),
// current 是当前处理的相对路径(可为空)。
type Progress func(done, total int64, current string)

// BackupName 生成备份文件名;API 层在启动后台任务前先用它算出最终文件名。
func BackupName(serverName string, saves bool, at time.Time) string {
	// Optional fractional seconds keep legacy zero-nanosecond names readable
	// while distinct request timestamps within one second do not collide.
	ts := at.Format("20060102-150405.999999999")
	if saves {
		return fmt.Sprintf("%s-saves-%s.zip", serverName, ts)
	}
	return fmt.Sprintf("%s-%s.zip", serverName, ts)
}

// Create 打包服务器目录(排除日志/缓存等易变目录)。
func Create(serverDir, dataDir, serverName string) (string, error) {
	return CreateAt(context.Background(), serverDir, dataDir, serverName, time.Now(), nil)
}

// CreateSaves 只打包世界存档(level-name / level-name_nether / level-name_the_end),
// 与 Windows 版「备份存档」语义一致。
func CreateSaves(serverDir, dataDir, serverName, levelName string) (string, error) {
	return CreateSavesAt(context.Background(), serverDir, dataDir, serverName, levelName, time.Now(), nil)
}

// Restore 事务式恢复备份，完整校验后替换内容；EULA 按备份原样恢复。
func Restore(serverDir, dataDir, backupName string) error {
	return RestoreCtx(context.Background(), serverDir, dataDir, backupName, nil)
}

// skipDirs 是整包备份时要跳过的易变/可重建目录。
var skipDirs = map[string]bool{"logs": true, "cache": true, ".cache": true, "crash-reports": true, "libraries": true}

// CreateAt 是 Create 的可取消、可上报进度版本(at 决定备份文件名里的时间戳)。
func CreateAt(ctx context.Context, serverDir, dataDir, serverName string, at time.Time, progress Progress) (string, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "Backups"), 0o755); err != nil {
		return "", err
	}
	name := BackupName(serverName, false, at)
	// 写侧与读侧同一个边界(名字来自服务器名,可能是手改过的 CCGSL_ServerList.json)。
	dest, err := BackupPath(dataDir, name)
	if err != nil {
		return "", err
	}
	// 根目录不可用时不能把 Walk 的错误当成单个文件失败,更不能覆盖已有备份。
	st, err := os.Stat(serverDir)
	if err != nil {
		return "", fmt.Errorf("读取服务器目录失败: %w", err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("服务器路径不是目录")
	}
	serverDir, err = filepath.EvalSymlinks(serverDir)
	if err != nil {
		return "", err
	}
	// 先扫一遍算出总字节数(进度百分比需要总量)。
	total := estimateBytes(serverDir, func(rel string) bool { return strings.Contains(rel, "Backups"+string(filepath.Separator)) })

	out, err := os.CreateTemp(filepath.Dir(dest), ".ccgsl-backup-")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	zw := zip.NewWriter(out)
	if err := setArchiveMetadata(zw, "full", ""); err != nil {
		out.Close()
		return "", err
	}
	var written int64
	buf := make([]byte, 256*1024)
	err = filepath.Walk(serverDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, err := filepath.Rel(serverDir, path)
		if err != nil {
			return nil
		}
		if rel == "." {
			return nil
		}
		if info.IsDir() {
			if skipDirs[strings.ToLower(info.Name())] {
				return filepath.SkipDir
			}
			_, err := archiveEntry(zw, rel, info)
			return err
		}
		// 跳过超大的旧备份(若备份目录在服务器目录内)。
		if strings.Contains(rel, "Backups"+string(filepath.Separator)) {
			return nil
		}
		w, err := archiveEntry(zw, rel, info)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, cerr := copyProgress(ctx, w, f, buf, func(n int64) {
			written += n
			if progress != nil {
				progress(written, total, rel)
			}
		})
		if closeErr := f.Close(); cerr == nil {
			cerr = closeErr
		}
		if cerr != nil {
			return cerr
		}
		return nil
	})
	closeErr := zw.Close()
	if err == nil {
		err = out.Sync()
	}
	fileErr := out.Close()
	if err == nil {
		if closeErr != nil {
			err = closeErr
		} else if fileErr != nil {
			err = fileErr
		}
	}
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Linking publishes a complete archive without overwriting an existing name.
	if err := os.Link(out.Name(), dest); err != nil {
		return "", fmt.Errorf("发布备份失败（同名旧备份保持不变）: %w", err)
	}
	if progress != nil {
		progress(written, total, "")
	}
	return dest, nil
}

// CreateSavesAt 是 CreateSaves 的可取消、可上报进度版本。
func CreateSavesAt(ctx context.Context, serverDir, dataDir, serverName, levelName string, at time.Time, progress Progress) (string, error) {
	if levelName == "" {
		levelName = "world"
	}
	_ = os.MkdirAll(filepath.Join(dataDir, "Backups"), 0o755)
	name := BackupName(serverName, true, at)
	// 写侧与读侧同一个边界(见 CreateAt)。
	dest, err := BackupPath(dataDir, name)
	if err != nil {
		return "", err
	}

	worlds := []string{levelName, levelName + "_nether", levelName + "_the_end"}
	// 没有存档目录时报错,且不留半成品文件。
	found := false
	var total int64
	for _, w := range worlds {
		dir := filepath.Join(serverDir, w)
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		found = true
		total += estimateDirBytes(dir)
	}
	if !found {
		return "", fmt.Errorf("未找到世界存档目录(level-name=%s)", levelName)
	}

	out, err := os.CreateTemp(filepath.Dir(dest), ".ccgsl-backup-")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	zw := zip.NewWriter(out)
	if err := setArchiveMetadata(zw, "saves", levelName); err != nil {
		out.Close()
		return "", err
	}
	var written int64
	buf := make([]byte, 256*1024)
	for _, w := range worlds {
		dir := filepath.Join(serverDir, w)
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		walkErr := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return err
			}
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			rel, err := filepath.Rel(serverDir, path)
			if err != nil {
				return nil
			}
			fw, err := archiveEntry(zw, rel, info)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			_, cerr := copyProgress(ctx, fw, f, buf, func(n int64) {
				written += n
				if progress != nil {
					progress(written, total, rel)
				}
			})
			if closeErr := f.Close(); cerr == nil {
				cerr = closeErr
			}
			if cerr != nil {
				return cerr
			}
			return nil
		})
		if walkErr != nil {
			err = walkErr
			break
		}
	}
	closeErr := zw.Close()
	if err == nil {
		err = out.Sync()
	}
	fileErr := out.Close()
	if err == nil {
		if closeErr != nil {
			err = closeErr
		} else if fileErr != nil {
			err = fileErr
		}
	}
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Linking publishes a complete archive without overwriting an existing name.
	if err := os.Link(out.Name(), dest); err != nil {
		return "", fmt.Errorf("发布备份失败（同名旧备份保持不变）: %w", err)
	}
	if progress != nil {
		progress(written, total, "")
	}
	return dest, nil
}

// LevelName 读取 server.properties 的 level-name(缺省 world)。
func LevelName(serverDir string) string {
	b, err := os.ReadFile(filepath.Join(serverDir, "server.properties"))
	if err != nil {
		return "world"
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "level-name") {
			if _, v, ok := strings.Cut(line, "="); ok {
				if v = strings.TrimSpace(v); v != "" {
					return v
				}
			}
		}
	}
	return "world"
}

// List 列出全部备份。
func List(dataDir string) []Entry {
	dir := filepath.Join(dataDir, "Backups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Entry
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".zip") {
			continue
		}
		if info, err := e.Info(); err == nil {
			out = append(out, Entry{Name: e.Name(), Size: info.Size(), Time: info.ModTime().Unix()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	return out
}

// RestoreCtx stages and verifies the backup before replacing a stopped server.
// Cancellation or failure before commit leaves the original directory intact.
func RestoreCtx(ctx context.Context, serverDir, dataDir, backupName string, progress Progress) error {
	return restoreTransaction(ctx, serverDir, dataDir, backupName, progress, restoreFileOps{})
}

// ErrBackupNotFound 表示备份文件不存在;API 层据此回 404,而不是 500 + 裸 os 错误。
var ErrBackupNotFound = errors.New("备份不存在")

// ErrInvalidPath 表示备份名越出了 Backups 目录。
var ErrInvalidPath = errors.New("路径非法")

// BackupPath 把备份名解析成 Backups 目录里的绝对路径。名字靠 `..` 折返出去、
// 或落到同前缀的兄弟目录(前缀不带分隔符时 `BackupsX` 能被字符串前缀放过)
// 一律 ErrInvalidPath;绝对路径形状会被 filepath.Join 收回 Backups 里,不算越界。
func BackupPath(dataDir, backupName string) (string, error) {
	base := filepath.Join(dataDir, "Backups")
	p := filepath.Join(base, backupName)
	if !strings.HasPrefix(p, base+string(os.PathSeparator)) {
		return "", ErrInvalidPath
	}
	return p, nil
}

func Delete(dataDir, backupName string) error {
	p, err := BackupPath(dataDir, backupName)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrBackupNotFound
		}
		return err
	}
	return nil
}

// copyProgress 拷贝数据并在每块之后回调字节数;ctx 取消立即返回 ctx.Err()。
func copyProgress(ctx context.Context, dst io.Writer, src io.Reader, buf []byte, onBytes func(int64)) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			written, werr := dst.Write(buf[:n])
			if werr != nil {
				return total, werr
			}
			if written != n {
				return total, io.ErrShortWrite
			}
			total += int64(n)
			if onBytes != nil {
				onBytes(int64(n))
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

// Keep executable permissions and empty directories. Legacy backups followed
// file symlinks and archived their contents; retain that regular-file behavior
// rather than emitting an invalid symlink header with a regular file payload.
func archiveEntry(zw *zip.Writer, rel string, info os.FileInfo) (io.Writer, error) {
	if !info.IsDir() && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return nil, fmt.Errorf("不支持备份特殊文件: %s", rel)
	}
	h, err := zip.FileInfoHeader(info)
	if err != nil {
		return nil, err
	}
	h.Name = strings.ReplaceAll(rel, "\\", "/")
	if info.IsDir() {
		h.Name += "/"
		h.Method = zip.Store
	} else {
		h.Method = zip.Deflate
		if info.Mode()&os.ModeSymlink != 0 {
			h.SetMode(0o644)
		}
	}
	return zw.CreateHeader(h)
}

// estimateBytes 预估整包备份的字节总量(skip 返回 true 的相对路径不计入)。
func estimateBytes(serverDir string, skip func(rel string) bool) int64 {
	var total int64
	_ = filepath.Walk(serverDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		rel, rerr := filepath.Rel(serverDir, path)
		if rerr != nil || rel == "." {
			return nil
		}
		if info.IsDir() {
			if skipDirs[strings.ToLower(info.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		if skip != nil && skip(rel) {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

func estimateDirBytes(dir string) int64 {
	var total int64
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}
