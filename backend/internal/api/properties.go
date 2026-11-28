package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ---- 服务器属性/文件编辑(与 Windows 版文件白名单对齐) ----

var textExts = map[string]bool{
	".txt": true, ".properties": true, ".yml": true, ".yaml": true, ".json": true,
	".toml": true, ".ini": true, ".cfg": true, ".conf": true,
	".xml": true, ".log": true, ".sh": true, ".mcmeta": true,
	".env": true, ".md": true, ".ps1": true, ".bat": true, ".cmd": true,
	".mcfunction": true, ".lock": true,
}

// safeTextPath 校验相对文本文件路径(无绝对路径、无 .. 穿越、扩展名白名单)。
func safeTextPath(rel string) bool {
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.HasPrefix(rel, "/") {
		return false
	}
	if strings.Contains(rel, "..") {
		return false
	}
	return textExts[strings.ToLower(filepath.Ext(rel))]
}

func (h *Handler) serverDir(w http.ResponseWriter, name string) (string, bool) {
	rec, ok := h.svc.Get(name)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return "", false
	}
	_ = rec
	return h.svc.Dir(name), true
}

func (h *Handler) getServerProperties(w http.ResponseWriter, r *http.Request) {
	dir, ok := h.serverDir(w, r.PathValue("name"))
	if !ok {
		return
	}
	b, err := readServerFile(dir, "server.properties")
	if err != nil {
		writeErr(w, 404, "server.properties 不存在")
		return
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			props[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	writeJSON(w, map[string]any{"server_name": r.PathValue("name"), "properties": props})
}

func (h *Handler) setServerProperties(w http.ResponseWriter, r *http.Request) {
	serverFileMutationMu.Lock()
	defer serverFileMutationMu.Unlock()
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	var p struct {
		Properties map[string]string `json:"properties"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || p.Properties == nil {
		writeErr(w, 400, "参数缺失")
		return
	}
	dir, release, ok := h.serverDirectoryOperation(w, name, "编辑服务器属性")
	if !ok {
		return
	}
	defer release()
	path := "server.properties"
	var lines []string
	if b, err := readServerFile(dir, path); err == nil {
		lines = strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	} else if !errors.Is(err, os.ErrNotExist) {
		writeErr(w, 400, "无法完整读取原配置，未保存更改；请检查文件大小与访问权限")
		return
	}
	updated := map[string]bool{}
	out := make([]string, 0, len(lines)+len(p.Properties))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out = append(out, line)
			continue
		}
		if k, _, ok := strings.Cut(trimmed, "="); ok {
			k = strings.TrimSpace(k)
			if v, exists := p.Properties[k]; exists {
				out = append(out, k+"="+v)
				updated[k] = true
				continue
			}
		}
		out = append(out, line)
	}
	for k, v := range p.Properties {
		if !updated[k] {
			out = append(out, k+"="+v)
		}
	}
	if err := writeServerFile(dir, path, []byte(strings.Join(out, "\n")+"\n")); err != nil {
		writeErr(w, 500, "写入失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) listServerFiles(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	rel := r.URL.Query().Get("path")
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = strings.Trim(rel, "/")
	if strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") {
		writeErr(w, 400, "非法路径")
		return
	}
	base := dir
	if rel != "" {
		base = filepath.Join(dir, filepath.FromSlash(rel))
	}
	resolved, pathErr := confinedServerPath(dir, filepath.ToSlash(strings.TrimPrefix(base, dir+string(filepath.Separator))), true)
	if base == dir {
		resolved, pathErr = confinedServerPath(dir, ".", true)
	}
	if pathErr != nil {
		writeErr(w, 400, "路径必须位于服务器目录内")
		return
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		writeErr(w, 404, "目录不存在: "+rel)
		return
	}
	type fileEntry struct {
		Name     string `json:"name"`
		Dir      bool   `json:"dir"`
		Size     int64  `json:"size"`
		Path     string `json:"path"`
		Editable bool   `json:"editable"`
	}
	out := make([]fileEntry, 0, len(entries))
	for _, e := range entries {
		info, _ := e.Info()
		fe := fileEntry{Name: e.Name(), Dir: e.IsDir(), Path: strings.TrimSuffix(rel, "/") + "/" + e.Name()}
		if fe.Path == "/"+e.Name() {
			fe.Path = e.Name()
		}
		if !e.IsDir() && info != nil {
			fe.Size = info.Size()
			fe.Editable = textExts[strings.ToLower(filepath.Ext(e.Name()))]
		}
		out = append(out, fe)
	}
	writeJSON(w, map[string]any{"server_name": name, "path": rel, "files": out})
}

func (h *Handler) getServerFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	rel := r.URL.Query().Get("path")
	if !safeTextPath(rel) {
		writeErr(w, 400, "仅允许编辑文本文件(白名单扩展名)")
		return
	}
	b, err := readServerFile(dir, rel)
	if err != nil {
		writeErr(w, 404, "文件不存在")
		return
	}
	if len(b) > 2<<20 {
		writeErr(w, 413, "文件过大(>2MB)")
		return
	}
	writeJSON(w, map[string]any{"server_name": name, "path": rel, "content": string(b)})
}

func (h *Handler) setServerFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	var p struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || !safeTextPath(p.Path) {
		writeErr(w, 400, "非法路径或参数")
		return
	}
	// 缺 content 键与 content:"" 必须区分开:前者是坏请求(不能把文件截断成 0 字节),
	// 后者是「新建/清空文件」的合法写法。
	if p.Content == nil {
		writeErr(w, 400, "缺少 content")
		return
	}
	if len(*p.Content) > 2<<20 {
		writeErr(w, 413, "内容过大(>2MB)")
		return
	}
	dir, release, ok := h.serverDirectoryOperation(w, name, "编辑服务器文件")
	if !ok {
		return
	}
	defer release()
	if _, err := confinedServerPath(dir, p.Path, false); err != nil {
		writeErr(w, 400, "路径必须位于服务器目录内")
		return
	}
	if err := writeServerFile(dir, p.Path, []byte(*p.Content)); err != nil {
		writeErr(w, 500, "写入失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
