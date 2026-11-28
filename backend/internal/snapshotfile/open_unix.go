//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package snapshotfile

import (
	"os"
	"syscall"
)

func openRegularCandidate(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
