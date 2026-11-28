package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

var errServerFileTooLarge = errors.New("文件超过可编辑大小上限")

// Hold a shared lease for the whole read/modify/write sequence. Restore reserves
// an exclusive lease, so checking a flag before opening the file is insufficient.
func (h *Handler) serverDirectoryOperation(w http.ResponseWriter, name, operation string) (string, func(), bool) {
	if _, ok := h.svc.Get(name); !ok {
		writeErr(w, http.StatusNotFound, "服务器不存在: "+name)
		return "", nil, false
	}
	dir, release, err := h.svc.AcquireDirectoryOperation(name, operation)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return "", nil, false
	}
	return dir, release, true
}

// Open relative to an anchored directory, so both leaf and parent symlinks
// are checked by the filesystem operation rather than only a string prefix.
func openServerFile(dir, rel string, flags int) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenFile(filepath.FromSlash(rel), flags, 0o644)
}

func readServerFile(dir, rel string) ([]byte, error) {
	f, err := openServerFile(dir, rel, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, fileGuardHardLimit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > fileGuardHardLimit {
		return nil, errServerFileTooLarge
	}
	return b, nil
}

func writeServerFile(dir, rel string, content []byte) error {
	f, err := openServerFile(dir, rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(content)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// Directory mutations also validate the existing path (or nearest existing
// parent for a new directory). Always return its resolved spelling.
func confinedServerPath(dir, rel string, allowRoot bool) (string, error) {
	rel = filepath.FromSlash(strings.TrimSpace(rel))
	if !filepath.IsLocal(rel) || (!allowRoot && filepath.Clean(rel) == ".") {
		return "", fmt.Errorf("非法路径")
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	current := root
	parts := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if os.IsNotExist(statErr) {
			current = filepath.Join(append([]string{current}, parts[i+1:]...)...)
			break
		}
		if statErr != nil {
			return "", statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			current, err = filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			local, relErr := filepath.Rel(root, current)
			if relErr != nil || !filepath.IsLocal(local) {
				return "", fmt.Errorf("路径必须位于服务器目录内")
			}
		}
	}
	local, err := filepath.Rel(root, current)
	if err != nil || !filepath.IsLocal(local) || (!allowRoot && local == ".") {
		return "", fmt.Errorf("路径必须位于服务器目录内")
	}
	return current, nil
}
