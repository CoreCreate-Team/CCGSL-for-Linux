package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrDirectoryBusy means an exclusive restore conflicts with another directory
// operation. Callers may present a conflict instead of treating it as an I/O error.
var ErrDirectoryBusy = errors.New("服务器目录正忙")

// canonicalDirectory also identifies external records pointing through symlinks
// to the same world. These are application lifecycle guards, not a filesystem
// sandbox against an actor replacing symlinks outside the application.
func canonicalDirectory(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	// A download may reserve a destination which has not been created yet.
	// Resolve its nearest existing ancestor too, including symlinked parents.
	for parent := dir; ; parent = filepath.Dir(parent) {
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			rel, relErr := filepath.Rel(parent, dir)
			if relErr == nil {
				dir = filepath.Join(resolved, rel)
			}
			break
		} else if !os.IsNotExist(err) {
			break
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	return filepath.Clean(dir)
}

func directoriesOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) ||
		strings.HasPrefix(b, a+string(filepath.Separator)) || a == string(filepath.Separator) || b == string(filepath.Separator)
}

// directoryAvailableLocked requires createMu, so the check stays atomic with
// Create/Delete/Rename/Start and reservation of a background restore.
func (m *Manager) directoryAvailableLocked(dir string) error {
	raw, _ := filepath.Abs(dir)
	dir = canonicalDirectory(dir)
	for reserved, operation := range m.directoryOps {
		if directoriesOverlap(dir, reserved) || directoriesOverlap(filepath.Clean(raw), reserved) {
			return fmt.Errorf("%w,正在%s,请等待任务完成", ErrDirectoryBusy, operation)
		}
	}
	return nil
}

// Moving or deleting a tree would change the identity of an outstanding shared
// lease. Wait for those operations before changing its path, just as for restore.
func (m *Manager) directoryIdleLocked(dir string) error {
	if err := m.directoryAvailableLocked(dir); err != nil {
		return err
	}
	canonical := canonicalDirectory(dir)
	raw, _ := filepath.Abs(dir)
	for reserved, operations := range m.directoryAccess {
		if !directoriesOverlap(canonical, reserved) && !directoriesOverlap(filepath.Clean(raw), reserved) {
			continue
		}
		for operation, count := range operations {
			if count > 0 {
				return fmt.Errorf("%w,正在%s,请等待任务完成", ErrDirectoryBusy, operation)
			}
		}
	}
	return nil
}

// AcquireDirectoryOperation protects the entire I/O lifetime of an ordinary
// file operation or backup against restore. Shared operations remain compatible
// with each other and with a running game. Reserve before doing any file I/O and
// release only when the asynchronous worker has actually finished.
func (m *Manager) AcquireDirectoryOperation(name, operation string) (dir string, release func(), err error) {
	if err := ValidateName(name); err != nil {
		return "", nil, err
	}
	m.createMu.Lock()
	defer m.createMu.Unlock()
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return "", nil, fmt.Errorf("服务器不存在: %s", name)
	}
	if m.closed {
		m.mu.Unlock()
		return "", nil, fmt.Errorf("程序正在退出,无法操作服务器目录")
	}
	dir = m.recDir(p.rec)
	m.mu.Unlock()
	return m.acquireDirectoryOperationLocked(dir, operation)
}

// AcquireDirectoryPathOperation is the path form for downloads and installers
// whose destination may be a registered server even when no name was supplied.
// It never creates the destination. Relative paths are resolved once on acquire.
func (m *Manager) AcquireDirectoryPathOperation(dir, operation string) (string, func(), error) {
	if strings.TrimSpace(dir) == "" || strings.ContainsRune(dir, '\x00') {
		return "", nil, fmt.Errorf("目录路径无效")
	}
	m.createMu.Lock()
	defer m.createMu.Unlock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return "", nil, fmt.Errorf("程序正在退出,无法操作服务器目录")
	}
	return m.acquireDirectoryOperationLocked(dir, operation)
}

func (m *Manager) acquireDirectoryOperationLocked(dir, operation string) (string, func(), error) {
	if err := m.directoryAvailableLocked(dir); err != nil {
		return "", nil, err
	}
	canonical := canonicalDirectory(dir)
	keys := map[string]bool{canonical: true}
	if raw, err := filepath.Abs(dir); err == nil {
		keys[filepath.Clean(raw)] = true
	}
	if m.directoryAccess == nil {
		m.directoryAccess = make(map[string]map[string]int)
	}
	for key := range keys {
		if m.directoryAccess[key] == nil {
			m.directoryAccess[key] = make(map[string]int)
		}
		m.directoryAccess[key][operation]++
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			m.createMu.Lock()
			defer m.createMu.Unlock()
			for key := range keys {
				operations := m.directoryAccess[key]
				operations[operation]--
				if operations[operation] <= 0 {
					delete(operations, operation)
				}
				if len(operations) == 0 {
					delete(m.directoryAccess, key)
				}
			}
		})
	}
	return canonical, release, nil
}

// AcquireStoppedDirectory reserves a stopped server's actual directory until
// release is called. It rejects running or queued-for-restart aliases as well
// as overlapping restores. Callers must release on every success/error/cancel
// path; release is idempotent and may run in a background worker.
func (m *Manager) AcquireStoppedDirectory(name, operation string) (dir string, release func(), err error) {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	m.mu.Lock()
	p, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return "", nil, fmt.Errorf("服务器不存在: %s", name)
	}
	if m.closed {
		m.mu.Unlock()
		return "", nil, fmt.Errorf("程序正在退出,无法操作服务器目录")
	}
	dir = m.recDir(p.rec)
	// Snapshot first: resolving directory aliases performs filesystem I/O.
	type directoryState struct {
		rec    Record
		active bool
	}
	records := make([]directoryState, 0, len(m.servers))
	for _, current := range m.servers {
		records = append(records, directoryState{current.rec, current.rec.Running || current.restartPending})
	}
	m.mu.Unlock()
	if err := m.directoryIdleLocked(dir); err != nil {
		return "", nil, err
	}
	key := canonicalDirectory(dir)
	keys := map[string]bool{key: true}
	for _, state := range records {
		recordDir := m.recDir(state.rec)
		if directoriesOverlap(key, canonicalDirectory(recordDir)) {
			if state.active {
				return "", nil, fmt.Errorf("服务器运行中或正在等待自动重启,请先停止再%s", operation)
			}
			// Restore replaces its root directory. Remember lexical aliases too,
			// so a temporarily dangling symlink cannot escape the reservation.
			if raw, err := filepath.Abs(recordDir); err == nil {
				keys[filepath.Clean(raw)] = true
			}
		}
	}
	if m.directoryOps == nil {
		m.directoryOps = make(map[string]string)
	}
	for key := range keys {
		m.directoryOps[key] = operation
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			m.createMu.Lock()
			for key := range keys {
				delete(m.directoryOps, key)
			}
			m.createMu.Unlock()
		})
	}
	// Give the worker the stable target, preserving an imported symlink itself.
	return key, release, nil
}
