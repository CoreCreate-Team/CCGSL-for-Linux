package cloudsave

import (
	"os"
	"syscall"
)

func renameRestoreFile(parent *os.Root, old, new string) error {
	fd, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer fd.Close()
	return syscall.Renameat(int(fd.Fd()), old, int(fd.Fd()), new)
}
