//go:build !linux

package cloudsave

import (
	"fmt"
	"os"
	"path/filepath"
)

// The shipped Linux implementation publishes relative to the open directory
// descriptor. Keep development platforms compatible with Go 1.24.
func renameRestoreFile(parent *os.Root, old, new string) error {
	st, err := parent.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Stat(parent.Name())
	if err != nil || !os.SameFile(st, current) {
		return fmt.Errorf("恢复目标父目录已变化")
	}
	return os.Rename(filepath.Join(parent.Name(), old), filepath.Join(parent.Name(), new))
}
