package coreyun

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// 打开系统浏览器(B2 §9 #23):桌面端是 ShellExecuteW(worker 线程 + MTA 公寓,
// 冷启动可能阻塞数秒);Linux 用 xdg-open。
//
// **打不开不是致命错误**(桌面端也有 browserOpened=false 分支):监听继续等待
// 180 秒不变,同时把登录 URL 交给调用方展示,用户可以手工复制到任意浏览器/设备。
// 无头服务器(headless Linux)没有 $DISPLAY/$WAYLAND_DISPLAY,这条回退是**常规路径**,
// 不是异常路径。

// BrowserOpener 是可注入的"打开浏览器"实现(测试用它模拟用户浏览器)。
type BrowserOpener func(url string) error

// OpenInSystemBrowser 用平台约定打开 URL。
//
// 顺序:xdg-open → gio open(Linux 桌面无 xdg-open 时的常见替代)→ macOS 的 open。
// 无图形环境($DISPLAY 与 $WAYLAND_DISPLAY 都为空)时**不尝试**并直接返回错误
// (返回的错误只用于"browserOpened=false"这一个布尔判定,不进日志正文)。
//
// 实现用 Start() 而不是 Run():绝不阻塞登录流程,也不等待浏览器退出。
func OpenInSystemBrowser(url string) error {
	if strings.TrimSpace(url) == "" {
		return errors.New("登录 URL 为空")
	}
	candidates := browserCommands()
	if len(candidates) == 0 {
		return errors.New("当前环境没有可用的浏览器打开命令")
	}
	var lastErr error
	for _, c := range candidates {
		path, err := exec.LookPath(c)
		if err != nil {
			lastErr = err
			continue
		}
		args := []string{url}
		if c == "gio" {
			args = []string{"open", url} // gio 需要子命令:`gio open <url>`
		}
		cmd := exec.Command(path, args...)
		// 脱离父进程:不继承 stdin,避免某些 opener 在无 tty 时卡住。
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		if err := cmd.Start(); err != nil {
			lastErr = err
			continue
		}
		_ = cmd.Process.Release() // 不等它,也不留 zombie
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的浏览器打开命令")
	}
	return lastErr
}

// browserCommands 按平台给出候选命令。无图形环境时返回空列表(直接走手工复制回退)。
func browserCommands() []string {
	if runtime.GOOS == "linux" {
		if !hasGraphicalSession() {
			return nil
		}
		return []string{"xdg-open", "gio"}
	}
	if runtime.GOOS == "darwin" {
		return []string{"open"}
	}
	if runtime.GOOS == "windows" {
		return []string{"rundll32"}
	}
	return nil
}

// hasGraphicalSession 判断是否存在图形会话(无头服务器上没有 ⇒ 直接回退手工复制)。
func hasGraphicalSession() bool {
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		return true
	}
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		return true
	}
	return false
}
