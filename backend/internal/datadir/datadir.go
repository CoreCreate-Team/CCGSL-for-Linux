// Package datadir 管理「数据目录」的首次选择与引导文件。
//
// 数据目录是**进程启动参数**(`--data <目录>`),进程起来后无法自换,因此界面上的选择分两步:
// 先把用户选定的绝对路径写进引导文件,重启服务时若无显式 --data 就用引导文件里的值。
//
// 引导文件位置:`$XDG_CONFIG_HOME/ccgsl/data-dir`(未设置 XDG_CONFIG_HOME 时用
// `~/.config/ccgsl/data-dir`)。优先级:命令行 --data > 引导文件 > 默认 ./data。
package datadir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDir 是既没有 --data 也没有引导文件时使用的数据目录(与 config.Load 的默认一致,
// 相对当前工作目录)。
const DefaultDir = "data"

// Source 说明本次启动的数据目录是哪来的(前端/日志据此给出正确提示)。
type Source string

const (
	// SourceFlag 命令行 --data 显式指定。
	SourceFlag Source = "flag"
	// SourceBootstrap 引导文件里保存的选择。
	SourceBootstrap Source = "bootstrap"
	// SourceDefault 默认 ./data。
	SourceDefault Source = "default"
)

// ConfigDir 返回本程序的配置目录($XDG_CONFIG_HOME/ccgsl 或 ~/.config/ccgsl);
// 两者都拿不到时返回空串。
func ConfigDir() string {
	if x := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); x != "" {
		return filepath.Join(x, "ccgsl")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".config", "ccgsl")
}

// BootstrapPath 返回引导文件路径(取不到配置目录时为空串)。
func BootstrapPath() string {
	dir := ConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "data-dir")
}

// Read 读取引导文件里保存的数据目录。
// 文件不存在时返回 ("", false, nil);内容非法(非绝对路径)时返回可读错误。
func Read() (string, bool, error) {
	p := BootstrapPath()
	if p == "" {
		return "", false, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("读取引导文件 %s 失败: %w", p, err)
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return "", false, nil
	}
	if !filepath.IsAbs(value) {
		return "", false, fmt.Errorf("引导文件 %s 里不是绝对路径: %q(请删除该文件或改成绝对路径)", p, value)
	}
	return filepath.Clean(value), true, nil
}

// Write 把选定的数据目录写入引导文件(0600,先写临时文件再改名,避免半截文件)。
// 返回实际写入的路径。
func Write(dir string) (string, error) {
	p := BootstrapPath()
	if p == "" {
		return "", errors.New("取不到配置目录(HOME 与 XDG_CONFIG_HOME 都为空),无法保存数据目录选择")
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("数据目录必须是绝对路径: %q", dir)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", fmt.Errorf("创建配置目录失败:%w", err)
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(filepath.Clean(dir)+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("写入引导文件失败:%w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("保存引导文件失败:%w", err)
	}
	return p, nil
}

// Resolve 决定本次启动使用的数据目录。
//
// flagValue/flagSet 来自 main 的命令行解析(flagSet 表示用户**显式**传了 --data,
// 哪怕值是空串)。返回:数据目录、来源、以及一句可读说明(note 非空时应当打进日志)。
func Resolve(flagValue string, flagSet bool) (string, Source, string) {
	flagValue = strings.TrimSpace(flagValue)
	saved, hasSaved, err := Read()
	if flagSet && flagValue != "" {
		// 显式 --data 优先。若与引导文件里的值不同,说明清楚:界面上的选择被启动参数覆盖了。
		if err != nil {
			return flagValue, SourceFlag, fmt.Sprintf("数据目录由启动参数 --data 指定;引导文件无法读取(%v)", err)
		}
		if hasSaved && saved != filepath.Clean(flagValue) {
			return flagValue, SourceFlag, fmt.Sprintf("数据目录由启动参数 --data 指定:%s;"+
				"引导文件里保存的是 %s —— 显式传参优先,界面里的选择不会生效(要让它生效请去掉 --data)", flagValue, saved)
		}
		return flagValue, SourceFlag, ""
	}
	if err != nil {
		return DefaultDir, SourceDefault, fmt.Sprintf("数据目录:引导文件不可用(%v),已回退到默认数据目录 %s", err, DefaultDir)
	}
	if hasSaved {
		if err := os.MkdirAll(saved, 0o755); err != nil {
			return DefaultDir, SourceDefault,
				fmt.Sprintf("数据目录:引导文件里的 %s 不可用(%v),已回退到默认数据目录 %s", saved, err, DefaultDir)
		}
		return saved, SourceBootstrap, ""
	}
	return DefaultDir, SourceDefault, ""
}

// deniedSystemDirs 是禁止作为数据目录的系统目录(含其子目录)。
// 按「目录边界」匹配(/etc 与 /etc/x 命中,/etcfoo 不命中),并在解析符号链接后再判一次。
var deniedSystemDirs = []string{
	"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32",
	"/boot", "/proc", "/sys", "/dev", "/run", "/var/run", "/snap", "/sysroot",
	"/lost+found", "/root",
}

// maxPathLen 路径长度上限(超过基本是误粘或构造的攻击串)。
const maxPathLen = 1024

// Validate 校验用户提交的数据目录,返回可直接使用的绝对路径或中文错误。
//
// 校验项:非空 / 绝对路径 / 无控制字符与换行 / 无 .. 穿越段 /
// 不是系统目录 / 存在或是可创建的目录 / 真的可写(真写一个临时文件再删掉)。
func Validate(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("请填写数据目录(必须是服务器主机上的绝对路径,例如 /srv/ccgsl-data)")
	}
	if len(value) > maxPathLen {
		return "", fmt.Errorf("路径过长(%d 字符),请填写真实存在的目录", len(value))
	}
	if strings.ContainsRune(value, 0) || strings.ContainsAny(value, "\r\n\t") {
		return "", errors.New("路径里不能包含控制字符或换行")
	}
	// "~" 展开(服务以 root 运行时即 /root)。
	if value == "~" || strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", errors.New("无法展开 ~:取不到当前用户主目录,请填写绝对路径")
		}
		if value == "~" {
			value = home
		} else {
			value = filepath.Join(home, value[2:])
		}
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("数据目录必须是绝对路径:%q(相对路径会随启动的工作目录变化,不能用来保存数据)", raw)
	}
	// 显式拒绝带 .. 段的输入(路径穿越)。
	for _, seg := range strings.Split(filepath.ToSlash(value), "/") {
		if seg == ".." {
			return "", fmt.Errorf("路径里不能包含 .. 段(路径穿越):%q", raw)
		}
	}
	target := filepath.Clean(value)
	if target == string(filepath.Separator) {
		return "", errors.New("不能把根目录 / 当作数据目录")
	}
	if isSystemDir(target) {
		return "", systemDirError(target)
	}
	// 解析一次符号链接,确保最终落点也不是系统目录(如 /opt/mc -> /etc)。
	if resolved, err := filepath.EvalSymlinks(target); err == nil && resolved != "" {
		target = resolved
	} else if !os.IsNotExist(err) && err != nil {
		// EvalSymlinks 对不存在的路径也会报错,这里只拦真正的解析失败(如坏链接)。
		if _, statErr := os.Lstat(target); statErr == nil {
			return "", fmt.Errorf("无法解析路径 %s:%v", target, err)
		}
	}
	if isSystemDir(target) {
		return "", systemDirError(target)
	}
	if st, err := os.Stat(target); err == nil {
		if !st.IsDir() {
			return "", fmt.Errorf("%s 是一个文件,不是目录", target)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("无法访问 %s:%v", target, err)
	} else if err := os.MkdirAll(target, 0o755); err != nil {
		return "", fmt.Errorf("无法创建目录 %s:%v(请检查路径与权限)", target, err)
	}
	// 真实写测试:能建目录不等于能写文件(只读挂载、ACL、SELinux 都会挡)。
	f, err := os.CreateTemp(target, ".ccgsl-datadir-writetest-")
	if err != nil {
		return "", fmt.Errorf("目录不可写 %s:%v", target, err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return target, nil
}

// SameDir 判断两个路径是否指向**同一个目录**(比较前先解析符号链接)。
func SameDir(a, b string) bool {
	return resolveForCompare(a) == resolveForCompare(b)
}

// resolveForCompare 尽量解析成真实路径(解析不了就退回 Clean 后的值)。
func resolveForCompare(p string) string {
	p = filepath.Clean(strings.TrimSpace(p))
	if p == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil && r != "" {
		return filepath.Clean(r)
	}
	return p
}

// isSystemDir 判断路径是否落在禁止的系统目录里(按目录边界匹配)。
func isSystemDir(p string) bool {
	p = filepath.Clean(p)
	for _, d := range effectiveDeniedDirs() {
		if p == d || strings.HasPrefix(p, d+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func systemDirError(p string) error {
	return fmt.Errorf("不能把系统目录当作数据目录:%s(请改用 /srv、/opt、/var/lib 下的独立目录)", p)
}

// effectiveDeniedDirs 返回拒绝清单,并附带每个目录解析符号链接后的真实路径
// (补齐别名路径,判据仍只有 deniedSystemDirs 一份)。
func effectiveDeniedDirs() []string {
	out := make([]string, 0, len(deniedSystemDirs)*2)
	for _, d := range deniedSystemDirs {
		out = append(out, d)
		if r, err := filepath.EvalSymlinks(d); err == nil && r != "" && r != d {
			out = append(out, filepath.Clean(r))
		}
	}
	return out
}
