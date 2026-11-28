//go:build !unix

package api

// restart_sys_other.go —— 非 Unix 平台(Windows 等)的占位实现。
//
// CCGSL for Linux 的发行目标只有 Linux;这里存在只是为了让 `go build` 在任何平台上
// 都能编过(仓库里其它平台相关的文件也是这样处理的)。重启相关的动作在非 Unix 上
// 一律回可读错误,绝不假装成功。

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

var errRestartNotUnix = errors.New("当前平台不支持自我重执行(syscall.Exec):请用服务管理器重启")

func execImage(target string, argv, env []string) error { return errRestartNotUnix }

func checkExecutable(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return errors.New("这是一个目录")
	}
	return nil
}

func currentRestartListener() net.Listener { return restartLn }

func supportsHandoff(ln net.Listener) bool { return false }

func handoffListenerFD() (int, error) { return 0, errRestartNotUnix }

func cloexecFlag(fd int) (int, error) { return 0, fmt.Errorf("当前平台没有 FD_CLOEXEC 语义") }

func socketAddr(fd int) (string, error) {
	return "", fmt.Errorf("当前平台不支持读取 socket 地址")
}

func detachSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }

func processAlive(p *os.Process) bool { return p != nil }
