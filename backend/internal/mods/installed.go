package mods

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 模组/插件的「禁用」语义与桌面端 core/CCGSLModInfo.cpp 一致:
//
//	禁用 = 把 x.jar 重命名为 x.jar.lock,启用 = 去掉 .lock。
//
// 服务端加载器只认 .jar/.zip,改名即等于不加载,不依赖任何外部配置;
// 只认 x.jar.lock / x.zip.lock,其余 *.lock 文件忽略。
const (
	lockSuffix = ".lock"
	// 可禁用的资源扩展名(与桌面端 enumerateServerResources 一致)。
	resExtJar = ".jar"
	resExtZip = ".zip"
	// 资源目录顺序与桌面端一致:先 mods(模组)再 plugins(插件)。
	resDirMods    = "mods"
	resDirPlugins = "plugins"
)

// Resource 是服务器 mods/plugins 目录里的一个模组或插件。
// 字段与桌面端 core/CCGSLModInfo.h 的 ModInfoEntry 对齐(见该文件注释)。
type Resource struct {
	// File 是磁盘上的真实文件名,含 .lock 后缀(重命名时要原样回传)。
	File string `json:"file"`
	// Path 是相对服务器目录的路径,如 mods/lithium.jar.lock(前端禁用/启用时回传它)。
	Path string `json:"path"`
	// Dir 是资源所在目录名:mods 或 plugins。
	Dir string `json:"dir"`
	// Name 是展示名:去掉 .lock 再去掉 .jar/.zip(与桌面端回退名规则一致)。
	Name string `json:"name"`
	// Version 预留:桌面端会读 jar 内元数据(plugin.yml/fabric.mod.json/mods.toml),
	// Linux 侧目前只按文件名展示,恒为空字符串。
	Version string `json:"version"`
	// IsMod 为 true 表示模组(mods/),false 表示插件(plugins/)。
	IsMod bool `json:"is_mod"`
	// Disabled 为 true 表示已被改名为 x.jar.lock(即"已禁用")。
	Disabled bool `json:"disabled"`
}

// ErrLockAlready 是"已经是目标状态"的哨兵错误(调用方可视为成功)。
var ErrLockAlready = errors.New("资源已经是该状态")

// resourceDirs 返回需要扫描的资源目录(与桌面端一致:mods 与 plugins 都扫)。
func resourceDirs() []struct {
	Name  string
	IsMod bool
} {
	return []struct {
		Name  string
		IsMod bool
	}{
		{resDirMods, true},
		{resDirPlugins, false},
	}
}

// classifyResource 判断文件名是否是可管理的资源,返回(是否已禁用, 是否合法):
// 扩展名 .jar/.zip 为启用态,.lock 且内层扩展名是 .jar/.zip 的为禁用态,其余忽略。
func classifyResource(fileName string) (disabled bool, ok bool) {
	ext := strings.ToLower(filepath.Ext(fileName))
	if ext == resExtJar || ext == resExtZip {
		return false, true
	}
	if ext != lockSuffix {
		return false, false
	}
	inner := strings.ToLower(filepath.Ext(strings.TrimSuffix(fileName, filepath.Ext(fileName))))
	if inner == resExtJar || inner == resExtZip {
		return true, true
	}
	return false, false
}

// displayName 返回展示名:x.jar.lock → x.jar → x(剥掉 .lock 与资源扩展名)。
func displayName(fileName string) string {
	name := fileName
	if strings.EqualFold(filepath.Ext(name), lockSuffix) {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	if _, ok := classifyResource(fileName); ok {
		ext := filepath.Ext(name)
		if strings.EqualFold(ext, resExtJar) || strings.EqualFold(ext, resExtZip) {
			name = strings.TrimSuffix(name, ext)
		}
	}
	return name
}

// ListResources 枚举服务器 mods/ 与 plugins/ 下的模组与插件。
//
// 排序是**全局**的:
//  1. 启用的在前、已禁用的排最后;
//  2. 同为启用/禁用时,模组(mods)在前、插件(plugins)在后;
//  3. 同组内按展示名不区分大小写排序(稳定,列表不会跳来跳去)。
func ListResources(serverDir string) []Resource {
	out := []Resource{}
	for _, kind := range resourceDirs() {
		dir := filepath.Join(serverDir, kind.Name)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue // 目录不存在 = 该服务器没有这类资源
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			disabled, ok := classifyResource(e.Name())
			if !ok {
				continue
			}
			out = append(out, Resource{
				File:     e.Name(),
				Path:     kind.Name + "/" + e.Name(),
				Dir:      kind.Name,
				Name:     displayName(e.Name()),
				IsMod:    kind.IsMod,
				Disabled: disabled,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Disabled != b.Disabled {
			return !a.Disabled // 全局:启用的在前,已禁用的排最后
		}
		if a.IsMod != b.IsMod {
			return a.IsMod // 同为启用/禁用时:模组在前
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return out
}

// normalizeResourcePath 把前端传来的 path/file 校验成安全的相对路径。
// 只允许 "mods/<file>" / "plugins/<file>" 或裸文件名(桌面端按 mods → plugins 依次查找)。
// 拒绝绝对路径、盘符、`..` 穿越、子目录与分隔符注入。
func normalizeResourcePath(rel string) (dir, file string, err error) {
	s := strings.TrimSpace(rel)
	if s == "" {
		return "", "", errors.New("缺少文件参数")
	}
	s = strings.ReplaceAll(s, "\\", "/")
	if strings.HasPrefix(s, "/") || strings.ContainsAny(s, ":\x00") {
		return "", "", errors.New("非法路径:只允许服务器目录内的相对路径")
	}
	parts := strings.Split(s, "/")
	switch len(parts) {
	case 1:
		file = parts[0]
	case 2:
		dir = strings.ToLower(parts[0])
		file = parts[1]
		if dir != resDirMods && dir != resDirPlugins {
			return "", "", errors.New("非法路径:只允许 mods/ 或 plugins/ 目录")
		}
	default:
		return "", "", errors.New("非法路径:资源必须位于 mods/ 或 plugins/ 根目录")
	}
	if file == "" || file == "." || file == ".." || strings.Contains(file, "..") ||
		strings.ContainsAny(file, "/\\") {
		return "", "", errors.New("非法路径:文件名不合法")
	}
	if _, ok := classifyResource(file); !ok {
		return "", "", errors.New("只支持对 .jar / .zip(及其 .lock)资源执行禁用/启用")
	}
	return dir, file, nil
}

// resolveResourceFile 按前端给的 path/file 定位磁盘上的真实文件。
// 返回:资源所在目录名、磁盘绝对路径、当前是否已禁用。
//
// 除精确名外还接受「改名前后」的另一种写法:x.jar 不存在但 x.jar.lock 在时按已禁用解析,
// 从而给出幂等结果(反向同理);精确名只要存在就一定优先。
func resolveResourceFile(serverDir, rel string) (dir, abs string, disabled bool, err error) {
	dirName, file, err := normalizeResourcePath(rel)
	if err != nil {
		return "", "", false, err
	}
	disabled, _ = classifyResource(file)
	names := []string{file}
	if strings.EqualFold(filepath.Ext(file), lockSuffix) {
		names = append(names, strings.TrimSuffix(file, filepath.Ext(file)))
	} else {
		names = append(names, file+lockSuffix)
	}
	dirs := []string{dirName}
	if dirName == "" {
		// 只给了文件名:与桌面端一致,mods → plugins 依次查找。
		dirs = []string{resDirMods, resDirPlugins}
	}
	for _, name := range names {
		for _, d := range dirs {
			cand := filepath.Join(serverDir, d, name)
			if _, serr := os.Lstat(cand); serr == nil {
				if state, ok := classifyResource(name); ok {
					disabled = state
				}
				return d, cand, disabled, nil
			}
		}
	}
	return "", "", disabled, errors.New("找不到文件: " + file + "(请刷新列表后重试)")
}

// lockedName 返回启用态文件名(去掉 .lock)。
func lockedName(file string) (string, bool) {
	if strings.EqualFold(filepath.Ext(file), lockSuffix) {
		return strings.TrimSuffix(file, filepath.Ext(file)), true
	}
	return file, false
}

// describeRenameError 把底层错误翻译成用户能看懂的中文原因(与桌面端 setResourceDisabled
// 的错误文案同源);单独抽出来是为了可测:合成错误即可覆盖各个分支。
func describeRenameError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case errors.Is(err, fs.ErrExist):
		return "同名文件已存在,请先处理已存在的文件"
	case errors.Is(err, fs.ErrNotExist):
		return "文件不存在(可能已被移动或删除),请刷新列表后重试"
	case errors.Is(err, fs.ErrPermission),
		strings.Contains(low, "permission denied"),
		strings.Contains(low, "operation not permitted"):
		return "权限不足:当前用户无权改名该文件(请检查文件属主与目录权限)"
	case strings.Contains(low, "read-only file system"),
		strings.Contains(low, "readonly"):
		return "文件系统只读:无法改名(请检查挂载选项是否 ro)"
	case strings.Contains(low, "busy"),
		strings.Contains(low, "being used"),
		strings.Contains(low, "used by another process"),
		strings.Contains(low, "sharing violation"):
		return "文件被占用:请先停止服务器再试"
	case strings.Contains(low, "no space"):
		return "磁盘空间不足,无法改名"
	}
	// 兜底:与桌面端同一句话,再附上系统原文,方便排查。
	return "重命名失败(可能服务器正在运行、文件被占用;请先停止服务器再试): " + msg
}

// SetResourceDisabled 启用/禁用单个资源(桌面端 ccgsl::setResourceDisabled 的等价实现)。
//
//	disabled=true  → x.jar  改名为 x.jar.lock
//	disabled=false → x.jar.lock 改回 x.jar
//
// 已经是目标状态时返回 ErrLockAlready(调用方通常视为成功)。
// 失败时返回的错误 message 可直接展示给用户(占用/权限/只读文件系统/重名)。
func SetResourceDisabled(serverDir, rel string, disabled bool) (Resource, error) {
	dirName, abs, currentlyDisabled, err := resolveResourceFile(serverDir, rel)
	if err != nil {
		return Resource{}, err
	}
	file := filepath.Base(abs)
	displayPath := dirName + "/" + file
	res := Resource{
		File:     file,
		Path:     displayPath,
		Dir:      dirName,
		Name:     displayName(file),
		IsMod:    dirName == resDirMods,
		Disabled: currentlyDisabled,
	}
	if disabled == currentlyDisabled {
		return res, ErrLockAlready
	}

	// 解析目标路径:禁用=追加 .lock;启用=删掉 .lock。
	target := abs
	if disabled {
		target = abs + lockSuffix
	} else {
		unlocked, ok := lockedName(abs)
		if !ok {
			return res, errors.New("文件不是 .lock 状态,无法启用")
		}
		target = unlocked
	}
	// 最终防线:目标必须仍在服务器的 mods/ 或 plugins/ 目录内(拒绝路径穿越)。
	root, rerr := filepath.Abs(filepath.Join(serverDir, dirName))
	targetAbs, terr := filepath.Abs(target)
	if rerr == nil && terr == nil {
		if rel2, err2 := filepath.Rel(root, targetAbs); err2 != nil ||
			rel2 == ".." || strings.HasPrefix(rel2, ".."+string(filepath.Separator)) {
			return res, errors.New("非法路径:目标不在服务器目录内")
		}
	}

	if st, serr := os.Lstat(abs); serr != nil {
		return res, errors.New("找不到文件: " + file + "(请刷新列表后重试)")
	} else if !st.Mode().IsRegular() {
		return res, errors.New("不是普通文件,无法禁用/启用: " + file)
	}
	if _, serr := os.Lstat(target); serr == nil {
		return res, errors.New("同名文件已存在: " + filepath.Base(target))
	}
	if rerr := os.Rename(abs, target); rerr != nil {
		return res, errors.New(describeRenameError(rerr))
	}
	res.Disabled = disabled
	res.File = filepath.Base(target)
	res.Path = dirName + "/" + res.File
	return res, nil
}

// Toggle 是 SetResourceDisabled 的便捷包装(按当前状态取反)。
func Toggle(serverDir, rel string) (Resource, error) {
	_, _, disabled, err := resolveResourceFile(serverDir, rel)
	if err != nil {
		return Resource{}, err
	}
	return SetResourceDisabled(serverDir, rel, !disabled)
}
