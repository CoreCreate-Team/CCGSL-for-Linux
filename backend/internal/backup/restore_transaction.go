package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// RestoreCommitPhase is a progress marker outside the set of valid ZIP paths.
// Callers can atomically disable cancellation when this marker is observed.
const RestoreCommitPhase = "\x00ccgsl-restore-commit"

// RestoreError describes whether an unsuccessful restore kept the original
// directory in place. RecoveryPath is populated if an OS error prevented
// rollback; that private directory contains the original tree and is retained.
type RestoreError struct {
	Cause             error
	OriginalPreserved bool
	RecoveryPath      string
}

func (e *RestoreError) Error() string {
	if e.OriginalPreserved {
		return fmt.Sprintf("恢复未完成，原服务器目录完整保留: %v", e.Cause)
	}
	return fmt.Sprintf("恢复提交及回滚失败，原服务器目录保留在 %s，请停止操作并手工恢复: %v", e.RecoveryPath, e.Cause)
}

// A failed rollback must not be classified as ordinary cancellation by callers.
func (e *RestoreError) Unwrap() error {
	if e.OriginalPreserved {
		return e.Cause
	}
	return nil
}

func RestoreOriginalPreserved(err error) bool {
	var e *RestoreError
	return errors.As(err, &e) && e.OriginalPreserved
}

type restoreFileOps struct {
	rename    func(string, string) error
	removeAll func(string) error
}

func (o restoreFileOps) renamePath(a, b string) error {
	if o.rename != nil {
		return o.rename(a, b)
	}
	return os.Rename(a, b)
}
func (o restoreFileOps) removeTree(p string) error {
	if o.removeAll != nil {
		return o.removeAll(p)
	}
	return removeRestoreWork(p)
}

// Public callers outside the API also get serialization for the same canonical
// target. The API additionally reserves overlapping directory aliases.
var restoreLocks = struct {
	sync.Mutex
	paths map[string]*restoreLock
}{paths: map[string]*restoreLock{}}

type restoreLock struct {
	sync.Mutex
	users int
}

func lockRestorePath(p string) func() {
	restoreLocks.Lock()
	l := restoreLocks.paths[p]
	if l == nil {
		l = &restoreLock{}
		restoreLocks.paths[p] = l
	}
	l.users++
	restoreLocks.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		restoreLocks.Lock()
		l.users--
		if l.users == 0 {
			delete(restoreLocks.paths, p)
		}
		restoreLocks.Unlock()
	}
}

var savesBackupName = regexp.MustCompile(`-saves-[0-9]{8}-[0-9]{6}(\.[0-9]{1,9})?\.zip$`)

type restoreMember struct {
	file      *zip.File
	relative  string
	directory bool
}

func restoreTransaction(ctx context.Context, serverDir, dataDir, backupName string, progress Progress, ops restoreFileOps) (retErr error) {
	defer func() {
		if retErr != nil {
			var e *RestoreError
			if !errors.As(retErr, &e) {
				retErr = &RestoreError{Cause: retErr, OriginalPreserved: true}
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := BackupPath(dataDir, backupName)
	if err != nil {
		return err
	}
	if !strings.HasSuffix(strings.ToLower(src), ".zip") {
		return fmt.Errorf("备份名无效")
	}
	target, err := restoreTarget(serverDir)
	if err != nil {
		return err
	}
	unblock := lockRestorePath(target)
	defer unblock()
	// A whole-tree transaction cannot safely replace a tree containing its own
	// backup source or the application data directory.
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if resolved, e := filepath.EvalSymlinks(absData); e == nil {
		absData = resolved
	}
	if withinDirectory(target, absData) {
		return fmt.Errorf("恢复目标不能包含应用数据目录")
	}
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()
	members, total, err := validateRestoreMembers(zr.File)
	if err != nil {
		return err
	}
	info, err := os.Lstat(target)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if exists && !info.IsDir() {
		return fmt.Errorf("服务器路径不是目录")
	}
	mode := os.FileMode(0o755)
	if exists {
		mode = info.Mode().Perm()
	}
	saves, err := archiveIsSaves(zr.Comment, backupName, target)
	if err != nil {
		return err
	}
	var worlds []string
	if saves {
		worlds, err = restoreWorldRoots(target, members)
		if err != nil {
			return err
		}
	}
	work, err := os.MkdirTemp(filepath.Dir(target), ".ccgsl-restore-")
	if err != nil {
		return err
	}
	keepWork := false
	defer func() {
		if keepWork {
			return
		}
		if err := ops.removeTree(work); err != nil {
			if retErr == nil {
				log.Printf("[backup] 恢复已提交，旧目录清理失败并保留于 %s: %v", work, err)
			} else {
				retErr = &RestoreError{Cause: fmt.Errorf("%v；暂存目录清理失败(%s): %v", retErr, work, err), OriginalPreserved: true}
			}
		}
	}()
	stage := filepath.Join(work, "prepared")
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	if saves && exists {
		if err := cloneRestoreTree(ctx, target, stage); err != nil {
			return err
		}
		for _, w := range worlds {
			if err := checkRestoreParents(stage, w); err != nil {
				return err
			}
			if err := os.RemoveAll(filepath.Join(stage, w)); err != nil {
				return err
			}
		}
	}
	written, err := extractRestoreMembers(ctx, stage, members, total, progress)
	if err != nil {
		return err
	}
	if saves && exists {
		if err := preserveCloneDirectories(target, stage, worlds); err != nil {
			return err
		}
	}
	if err := os.Chmod(stage, mode); err != nil {
		return err
	}
	if progress != nil {
		progress(written, total, RestoreCommitPhase)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	old := filepath.Join(work, "original")
	if exists {
		current, err := os.Lstat(target)
		if err != nil {
			return err
		}
		if !os.SameFile(info, current) {
			return fmt.Errorf("服务器目录已被其他操作替换，已取消恢复")
		}
		if err := ops.renamePath(target, old); err != nil {
			return err
		}
	}
	rollback := func(cause error) error {
		if !exists {
			return cause
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			keepWork = true
			return &RestoreError{Cause: fmt.Errorf("%v；目标路径被占用，未覆盖新出现的目录", cause), RecoveryPath: old}
		}
		if err := ops.renamePath(old, target); err != nil {
			keepWork = true
			return &RestoreError{Cause: fmt.Errorf("%v；回滚失败: %v", cause, err), RecoveryPath: old}
		}
		return cause
	}
	if err := ctx.Err(); err != nil {
		return rollback(err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		return rollback(fmt.Errorf("恢复目标路径已被其他操作占用"))
	}
	if err := ops.renamePath(stage, target); err != nil {
		return rollback(err)
	}
	// Publish is the commit point. A cancellation arriving afterwards cannot turn
	// a completed replacement into a misleading cancelled/failed task.
	if progress != nil {
		progress(written, total, "")
	}
	return nil
}

func restoreTarget(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("服务器目录不能为空")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if resolved, e := filepath.EvalSymlinks(abs); e == nil {
		abs = resolved
	} else if !os.IsNotExist(e) {
		return "", e
	} else {
		parent, e := filepath.EvalSymlinks(filepath.Dir(abs))
		if e != nil {
			return "", e
		}
		abs = filepath.Join(parent, filepath.Base(abs))
	}
	if filepath.Dir(abs) == abs {
		return "", fmt.Errorf("不能恢复到文件系统根目录")
	}
	return filepath.Clean(abs), nil
}

func withinDirectory(root, p string) bool {
	rel, e := filepath.Rel(root, p)
	return e == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

func validateRestoreMembers(files []*zip.File) ([]restoreMember, int64, error) {
	var out []restoreMember
	var total int64
	seen := map[string]bool{}
	for _, f := range files {
		name := f.Name
		if name == "" || strings.ContainsAny(name, "\\\x00") || strings.HasPrefix(name, "/") {
			return nil, 0, fmt.Errorf("备份含非法路径")
		}
		for _, s := range strings.Split(name, "/") {
			if s == ".." {
				return nil, 0, fmt.Errorf("备份含越界路径")
			}
		}
		rel := path.Clean(name)
		if rel == "." && f.FileInfo().IsDir() {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(rel)) || strings.Contains(strings.Split(rel, "/")[0], ":") {
			return nil, 0, fmt.Errorf("备份含非法路径")
		}
		mode := f.Mode()
		directory := mode.IsDir()
		if directory && f.UncompressedSize64 != 0 {
			return nil, 0, fmt.Errorf("备份目录条目包含数据: %s", rel)
		}
		if !directory && !mode.IsRegular() {
			return nil, 0, fmt.Errorf("备份含不支持的文件类型: %s", rel)
		}
		if _, ok := seen[rel]; ok {
			return nil, 0, fmt.Errorf("备份含重复路径: %s", rel)
		}
		seen[rel] = directory
		if f.UncompressedSize64 > uint64(^uint64(0)>>1) || int64(f.UncompressedSize64) > int64(^uint64(0)>>1)-total {
			return nil, 0, fmt.Errorf("备份大小无效")
		}
		total += int64(f.UncompressedSize64)
		out = append(out, restoreMember{f, filepath.FromSlash(rel), directory})
	}
	for rel := range seen {
		for p := path.Dir(rel); p != "."; p = path.Dir(p) {
			if dir, ok := seen[p]; ok && !dir {
				return nil, 0, fmt.Errorf("备份路径存在文件/目录冲突: %s", rel)
			}
		}
	}
	return out, total, nil
}

func restoreWorldRoots(target string, members []restoreMember) ([]string, error) {
	level, err := canonicalWorldLevel(LevelName(target))
	if err != nil {
		return nil, err
	}
	candidates := []string{level, level + "_nether", level + "_the_end"}
	present := map[string]bool{}
	for _, m := range members {
		matched := false
		for _, w := range candidates {
			if m.relative == w || strings.HasPrefix(m.relative, w+string(filepath.Separator)) {
				if m.relative == w && !m.directory {
					return nil, fmt.Errorf("备份存档根不是目录")
				}
				present[w] = true
				matched = true
				break
			}
		}
		// Explicit parent directory entries are allowed for nested level names.
		if !matched && m.directory {
			for _, w := range candidates {
				if strings.HasPrefix(w, m.relative+string(filepath.Separator)) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return nil, fmt.Errorf("存档备份包含非世界路径，拒绝覆盖: %s", m.relative)
		}
	}
	var roots []string
	for _, w := range candidates {
		if present[w] {
			roots = append(roots, w)
		}
	}
	return roots, nil
}

func checkRestoreParents(root, rel string) error {
	parts := strings.Split(rel, string(filepath.Separator))
	p := root
	for _, s := range parts[:len(parts)-1] {
		p = filepath.Join(p, s)
		st, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("存档目录的上级不是普通目录")
		}
	}
	return nil
}

// Non-world regular files are linked, never written or chmod'ed. This preserves
// their metadata and avoids copying multi-gigabyte runtimes during saves-only
// restore. Every world root is unlinked from the private clone before extraction.
func cloneRestoreTree(ctx context.Context, src, dst string) error {
	var dirs []struct {
		p    string
		mode os.FileMode
		at   time.Time
	}
	err := filepath.Walk(src, func(p string, st os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case st.IsDir():
			if err := os.Mkdir(target, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, struct {
				p    string
				mode os.FileMode
				at   time.Time
			}{target, st.Mode().Perm(), st.ModTime()})
		case st.Mode().IsRegular():
			return os.Link(p, target)
		case st.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			return fmt.Errorf("原目录包含不支持复制的特殊文件: %s", rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Keep directories writable until extraction is complete. Their original
	// modes are applied by the caller after world replacements are prepared.
	for _, d := range dirs {
		if err := os.Chtimes(d.p, d.at, d.at); err != nil {
			return err
		}
	}
	return nil
}

func extractRestoreMembers(ctx context.Context, stage string, members []restoreMember, total int64, progress Progress) (int64, error) {
	var written int64
	buf := make([]byte, 256*1024)
	last := time.Time{}
	var dirs []restoreMember
	for _, m := range members {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		if err := checkRestoreParents(stage, m.relative); err != nil {
			return written, err
		}
		target := filepath.Join(stage, m.relative)
		if m.directory {
			r, err := m.file.Open()
			if err != nil {
				return written, err
			}
			_, readErr := io.Copy(io.Discard, r)
			closeErr := r.Close()
			if readErr != nil {
				return written, readErr
			}
			if closeErr != nil {
				return written, closeErr
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				return written, err
			}
			dirs = append(dirs, m)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return written, err
		}
		r, err := m.file.Open()
		if err != nil {
			return written, err
		}
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			r.Close()
			return written, err
		}
		_, copyErr := copyProgress(ctx, f, r, buf, func(n int64) {
			written += n
			if progress != nil && (last.IsZero() || time.Since(last) >= 150*time.Millisecond) {
				progress(written, total, m.relative)
				last = time.Now()
			}
		})
		if copyErr == nil {
			copyErr = f.Sync()
		}
		if copyErr == nil {
			copyErr = f.Chmod(m.file.Mode().Perm())
		}
		closeErr := f.Close()
		readErr := r.Close()
		if copyErr == nil {
			copyErr = closeErr
		}
		if copyErr == nil {
			copyErr = readErr
		}
		if copyErr != nil {
			return written, copyErr
		}
		if !m.file.Modified.IsZero() {
			if err := os.Chtimes(target, m.file.Modified, m.file.Modified); err != nil {
				return written, err
			}
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i].relative) > len(dirs[j].relative) })
	for _, m := range dirs {
		p := filepath.Join(stage, m.relative)
		if err := os.Chmod(p, m.file.Mode().Perm()); err != nil {
			return written, err
		}
		if !m.file.Modified.IsZero() {
			if err := os.Chtimes(p, m.file.Modified, m.file.Modified); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

// Preserve metadata of untouched directories after extraction. Regular files
// remain hard links and must never be chmod'ed or have timestamps rewritten.
func preserveCloneDirectories(src, dst string, worlds []string) error {
	var dirs []struct {
		p    string
		mode os.FileMode
		at   time.Time
	}
	err := filepath.Walk(src, func(p string, st os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		for _, w := range worlds {
			if rel == w || strings.HasPrefix(rel, w+string(filepath.Separator)) {
				if st.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if st.IsDir() {
			dirs = append(dirs, struct {
				p    string
				mode os.FileMode
				at   time.Time
			}{filepath.Join(dst, rel), st.Mode().Perm(), st.ModTime()})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := os.Chmod(d.p, d.mode); err != nil {
			return err
		}
		if err := os.Chtimes(d.p, d.at, d.at); err != nil {
			return err
		}
	}
	return nil
}

// Only called for this operation's private work tree. Directories are separate
// inodes even in a saves-only hard-link clone; never chmod regular files.
func removeRestoreWork(root string) error {
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			st, e := d.Info()
			if e != nil {
				return e
			}
			return os.Chmod(p, st.Mode().Perm()|0o700)
		}
		return nil
	}); err != nil {
		return err
	}
	return os.RemoveAll(root)
}
