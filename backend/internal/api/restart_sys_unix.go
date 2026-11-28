//go:build unix

package api

// restart_sys_unix.go —— restart.go 里真正碰内核的那几件小事(execve / dup / setsid)。
//
// 单独放一个文件是为了让"重启"的决策逻辑(restart.go)保持可读:这里只有系统调用包装。

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// xOK 是 access(2) 的"可执行"模式位(1);syscall 包没导出 X_OK,这里显式写一次。
const xOK = 1

// execImage 用 execve(2) 把当前进程映像换成 target —— 重启的首选动作(restart.go 策略①)。
//
// 成功时**不会返回**(映像已经被换掉);失败时返回可读原因(路径不可执行/不存在/
// 文本文件被占用等),调用方据此降级到别的策略并把原因写进状态。
func execImage(target string, argv, env []string) error {
	//nolint:staticcheck // 这里要的就是"用 argv/env 直接替换映像",Exec 是唯一手段。
	err := syscall.Exec(target, argv, env)
	if err == nil {
		return errors.New("syscall.Exec 意外返回(映像没有被替换)")
	}
	return fmt.Errorf("syscall.Exec %s 失败:%w", target, err)
}

// checkExecutable 判定重启目标是不是"真的能执行":存在、不是目录、有可执行位,
// 并且当前进程确实有权限执行它(access(2))。提前判定能避免"先回 200 再留下一具尸体"。
func checkExecutable(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return errors.New("这是一个目录")
	}
	if st.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("没有可执行位(权限 %s)", st.Mode().Perm())
	}
	if err := syscall.Access(path, xOK); err != nil {
		return fmt.Errorf("access(X_OK) 失败: %w", err)
	}
	return nil
}

// currentRestartListener 返回由 main 注入的主服务监听器(没有则为 nil)。
func currentRestartListener() net.Listener {
	listenerMu.Lock()
	defer listenerMu.Unlock()
	return restartLn
}

// supportsHandoff 判断监听器能否交接给新映像(需要能拿到原始 fd)。
func supportsHandoff(ln net.Listener) bool {
	if ln == nil {
		return false
	}
	_, ok := ln.(syscall.Conn)
	return ok
}

// handoffListenerFD 复制一个**不带 FD_CLOEXEC** 的监听 socket fd。
//
// dup(2) 出来的 fd 与监听 socket 共享同一份 file description(也就共享端口绑定),
// 因此 execve 之后新映像仍持有这个监听 —— 端口全程不断开(这就是"停机接近 0"的来源)。
// 上一个交接 fd(如果有)会被关掉,避免反复重启时积压 fd。
func handoffListenerFD() (int, error) {
	ln := currentRestartListener()
	if ln == nil {
		return 0, errors.New("本进程没有可交接的监听 socket")
	}
	sc, ok := ln.(syscall.Conn)
	if !ok {
		return 0, fmt.Errorf("监听类型 %T 不支持交接", ln)
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var (
		nfd    int
		dupErr error
	)
	if err := raw.Control(func(fd uintptr) {
		nfd, dupErr = syscall.Dup(int(fd))
	}); err != nil {
		return 0, err
	}
	if dupErr != nil {
		return 0, dupErr
	}
	if err := clearCloexec(nfd); err != nil {
		_ = syscall.Close(nfd)
		return 0, err
	}
	listenerMu.Lock()
	if handoffFD > 0 {
		_ = syscall.Close(handoffFD)
	}
	handoffFD = nfd
	listenerMu.Unlock()
	return nfd, nil
}

// clearCloexec 清掉 fd 上的 FD_CLOEXEC:execve 之后它仍留在新映像里。
// dup(2) 本来就不设这个位,但不同平台/实现的细节不值得赌,这里显式清一次。
func clearCloexec(fd int) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), uintptr(syscall.F_SETFD), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// cloexecFlag 读回 fd 的 FD_CLOEXEC 位(0 = 会被新映像继承)。单测用它钉住交接契约。
func cloexecFlag(fd int) (int, error) {
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), uintptr(syscall.F_GETFD), 0)
	if errno != 0 {
		return 0, errno
	}
	return int(flags) & syscall.FD_CLOEXEC, nil
}

// socketAddr 返回 socket fd 的本端地址(形如 127.0.0.1:9027)。单测用它证明
// 交接的 fd 就是那个监听 socket(同一端口),而不是别的什么东西。
func socketAddr(fd int) (string, error) {
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		return "", err
	}
	switch a := sa.(type) {
	case *syscall.SockaddrInet4:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port)), nil
	case *syscall.SockaddrInet6:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port)), nil
	}
	return "", fmt.Errorf("fd %d 不是 TCP socket(%T)", fd, sa)
}

// detachSysProcAttr 让派生的子进程进入新的会话(setsid):
// 父进程退出、SSH 连接断开、终端关闭都不会把它带走。
func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// processAlive 判断进程是否还活着(信号 0 探测;进程已退出/不存在时返回 false)。
func processAlive(p *os.Process) bool {
	return p != nil && p.Signal(syscall.Signal(0)) == nil
}
