//go:build !windows

package steam

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// setProcessGroup 让子进程成为新进程组的组长:steamcmd.sh 会 spawn 真正的
// steamcmd 本体,不放进独立进程组时只给脚本发信号会留下继续下载的孤儿进程。
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// CommandContext invokes Cancel only after Start has installed Process. Binding
	// cancellation to this command also covers cancellation during Start without
	// retaining a numeric PGID in Manager for a later deployment to reuse.
	var once sync.Once
	var cancelErr error
	cmd.Cancel = func() error {
		once.Do(func() {
			if cmd.Process == nil || cmd.Process.Pid <= 1 {
				cancelErr = os.ErrProcessDone
				return
			}
			// os.Process remembers Wait completion, so a late cancellation never
			// signals a completed command's possibly reused numeric PID.
			if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
				cancelErr = err
				return
			}
			cancelErr = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(cancelErr, syscall.ESRCH) {
				cancelErr = os.ErrProcessDone
			}
		})
		// Signal once, then let cmd.Wait reap the owned process. Polling here made
		// cancellation wait for Linux to reap unrelated adopted grandchildren.
		return cancelErr
	}
}
