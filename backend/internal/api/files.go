package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var serverFileMutationMu sync.Mutex

// 服务器目录内的文件操作:新建文件夹 / 重命名 / 删除。
// 与 Windows 版「编辑配置文件」一致,所有路径都限制在服务器目录内,
// 拒绝绝对路径、盘符与 `..` 穿越。
func (h *Handler) mutateServerFile(w http.ResponseWriter, r *http.Request) {
	serverFileMutationMu.Lock()
	defer serverFileMutationMu.Unlock()
	op := r.PathValue("op")
	dir, ok := h.serverDir(w, r.PathValue("name"))
	if !ok {
		return
	}
	var p struct {
		Path    string `json:"path"`
		NewName string `json:"new_name"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	rel := strings.TrimSpace(p.Path)
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") ||
		strings.ContainsAny(rel, ":\\") {
		writeErr(w, 400, "非法路径")
		return
	}
	if op != "mkdir" && op != "rename" && op != "delete" {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("不支持的文件操作: %s", op))
		return
	}
	dir, release, ok := h.serverDirectoryOperation(w, r.PathValue("name"), "修改服务器文件")
	if !ok {
		return
	}
	defer release()
	target, pathErr := confinedServerPath(dir, rel, false)
	if pathErr != nil {
		writeErr(w, 400, "路径必须位于服务器目录内，且不能操作根目录")
		return
	}
	if info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel))); err == nil && info.Mode()&os.ModeSymlink != 0 {
		parent, err := confinedServerPath(dir, filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel))), true)
		if err != nil {
			writeErr(w, 400, "路径必须位于服务器目录内")
			return
		}
		target = filepath.Join(parent, filepath.Base(filepath.FromSlash(rel)))
	}
	switch op {
	case "mkdir":
		if err := os.MkdirAll(target, 0o755); err != nil {
			writeErr(w, 500, "新建文件夹失败: "+err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": rel})
	case "rename":
		name := strings.TrimSpace(p.NewName)
		if name == "" || strings.ContainsAny(name, "/\\:*?\"<>|") || name == "." || name == ".." {
			writeErr(w, 400, "名称无效")
			return
		}
		if _, err := os.Stat(target); err != nil {
			writeErr(w, 404, "文件不存在: "+rel)
			return
		}
		renamed := filepath.Join(filepath.Dir(target), name)
		if renamed == target {
			writeJSON(w, map[string]any{"ok": true, "path": rel})
			return
		}
		if _, err := os.Lstat(renamed); err == nil {
			writeErr(w, 409, "目标名称已存在，请使用其他名称")
			return
		} else if !os.IsNotExist(err) {
			writeErr(w, 500, "无法检查目标名称")
			return
		}
		info, err := os.Lstat(target)
		if err != nil {
			writeErr(w, 404, "文件不存在")
			return
		}
		if info.IsDir() {
			err = os.Rename(target, renamed)
		} else {
			// Link reserves a new file name atomically without replacing a
			// destination created by another writer after the existence check.
			err = os.Link(target, renamed)
			if err == nil {
				err = os.Remove(target)
			}
		}
		if err != nil {
			if os.IsExist(err) {
				writeErr(w, 409, "目标名称已存在，请使用其他名称")
				return
			}
			writeErr(w, 500, "重命名失败: "+err.Error())
			return
		}
		out, _ := filepath.Rel(dir, renamed)
		writeJSON(w, map[string]any{"ok": true, "path": filepath.ToSlash(out)})
	case "delete":
		if _, err := os.Stat(target); err != nil {
			writeErr(w, 404, "文件不存在: "+rel)
			return
		}
		// 目录整体删除,文件直接删除。
		if err := os.RemoveAll(target); err != nil {
			writeErr(w, 500, "删除失败: "+err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "path": rel})
	default:
		writeErr(w, http.StatusNotFound, fmt.Sprintf("不支持的文件操作: %s", op))
	}
}
